// Package jwtx 提供 JWT access/refresh token 的生成、验证及中间件。
package jwtx

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/hashicorp/go-uuid"
)

const (
	tokenTypeAccess  = "access"
	tokenTypeRefresh = "refresh"
)

// CustomClaims 扩展 [jwt.RegisteredClaims]，携带业务所需的用户标识、角色
// 和 token 类型（access / refresh）。调用方通过 [ValidateAccessToken] 或
// [ValidateRefreshToken] 获取解析后的 claims。
type CustomClaims struct {
	jwt.RegisteredClaims
	UserID    string `json:"user_id"`
	Role      string `json:"role"`
	TokenType string `json:"token_type"`
}

// Token 生成与验证相关的哨兵错误。
var (
	// ErrEmptySecret 在 secret 为空时返回。
	ErrEmptySecret = errors.New("jwt secret must not be empty")
	// ErrTokenExpired 在 token 已过期时返回，等价于 [jwt.ErrTokenExpired]。
	ErrTokenExpired = jwt.ErrTokenExpired
	// ErrTokenInvalidSignature 在签名验证失败时返回，等价于 [jwt.ErrTokenSignatureInvalid]。
	ErrTokenInvalidSignature = jwt.ErrTokenSignatureInvalid
	// ErrTokenMalformed 在 token 格式不正确时返回，等价于 [jwt.ErrTokenMalformed]。
	ErrTokenMalformed = jwt.ErrTokenMalformed
	// ErrTokenTypeMismatch 在 token 类型不匹配时返回（如用 refresh token 调用 ValidateAccessToken）。
	ErrTokenTypeMismatch = errors.New("token type mismatch")
)

// GenerateAccessToken 生成有效期 15 分钟的 HS256 access token。
// secret 为空时返回 [ErrEmptySecret]。
func GenerateAccessToken(userID, role, secret string) (string, error) {
	return generateToken(userID, role, secret, 15*time.Minute, tokenTypeAccess)
}

// GenerateRefreshToken 生成有效期 7 天的 HS256 refresh token。
// secret 为空时返回 [ErrEmptySecret]。
func GenerateRefreshToken(userID, role, secret string) (string, error) {
	return generateToken(userID, role, secret, 7*24*time.Hour, tokenTypeRefresh)
}

func generateToken(userID, role, secret string, ttl time.Duration, tokenType string) (string, error) {
	if secret == "" {
		return "", ErrEmptySecret
	}
	uid, err := uuid.GenerateUUID()
	if err != nil {
		return "", fmt.Errorf("generate UUID failed: %w", err)
	}
	now := time.Now()
	claims := CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "ceramic-trade",
			ID:        uid,
		},
		UserID:    userID,
		Role:      role,
		TokenType: tokenType,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("generate %s token failed: %w", tokenType, err)
	}
	return s, nil
}

// ValidateAccessToken 验证 access token 字符串，成功时返回解析后的 claims。
// token 类型非 access 时返回 [ErrTokenTypeMismatch]。
func ValidateAccessToken(tokenString, secret string) (*CustomClaims, error) {
	claims, err := validateToken(tokenString, secret)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != tokenTypeAccess {
		return nil, ErrTokenTypeMismatch
	}
	return claims, nil
}

// ValidateRefreshToken 验证 refresh token 字符串，成功时返回解析后的 claims。
// token 类型非 refresh 时返回 [ErrTokenTypeMismatch]。
func ValidateRefreshToken(tokenString, secret string) (*CustomClaims, error) {
	claims, err := validateToken(tokenString, secret)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != tokenTypeRefresh {
		return nil, ErrTokenTypeMismatch
	}
	return claims, nil
}

// validateToken 解析并验证 JWT token 字符串，返回 claims。
// 内置 algorithm confusion 防护：仅接受 HMAC 系列签名算法，拒绝 alg=none / RS256 / ES256。
// 错误分类约定：一切"客户端可构造的无效输入"（格式错/签名错/算法不符/claims 类型不符）
// 均归入 ErrTokenMalformed/ErrTokenInvalidSignature 哨兵——调用方据此映射 401；
// 不得返回裸 error 让调用方误判为服务端故障（503）。
func validateToken(tokenString, secret string) (*CustomClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &CustomClaims{}, func(t *jwt.Token) (any, error) {
		// 拒绝 algorithm confusion 攻击：必须使用 HMAC 系列签名方法。
		// 不接受 alg=none / RS256 / ES256 等非对称算法。
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method %v: %w", t.Header["alg"], ErrTokenMalformed)
		}
		return []byte(secret), nil
	})
	if err != nil {
		switch {
		case errors.Is(err, jwt.ErrTokenExpired):
			return nil, ErrTokenExpired
		case errors.Is(err, jwt.ErrTokenSignatureInvalid):
			return nil, ErrTokenInvalidSignature
		case errors.Is(err, jwt.ErrTokenMalformed):
			return nil, ErrTokenMalformed
		default:
			return nil, err
		}
	}

	claims, ok := token.Claims.(*CustomClaims)
	if !ok {
		return nil, fmt.Errorf("unexpected claims type in token: %w", ErrTokenMalformed)
	}
	return claims, nil
}
