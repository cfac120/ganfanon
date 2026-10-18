// Package jwtx 提供 JWT access token 的生成与验证、
// refresh token 的算法原语——不透明串生成 / SHA-256 哈希 / AES-GCM 密文封装
// （见 refresh.go），以及 6 角色常量（见 roles.go）。
//
// **身份中间件不在本包**：JWTAuth / JWTAuthWithRevocation 实现落在 pkg/middleware，
// 本包只提供它们背后的验签面。
//
// refresh token **不是 JWT**：rotation 状态机、复用判定与 `RevokeAll` 编排属 user-svc，
// 本包不导出 rotation 编排 API。
package jwtx

import (
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/golang-jwt/jwt/v5"
)

const (
	tokenTypeAccess = "access"

	// tokenIssuer / tokenAudience 为固定的签发方与受众标识，验签侧逐项校验
	// （不校验则同一对称密钥签出的任何 JWT 都会被认作有效访问凭证）。
	tokenIssuer   = "ceramic-trade"
	tokenAudience = "ceramic-trade-web"

	// kid 头值（双密钥轮换）：当前密钥 k1 / 前驱密钥 k0。签发只用当前密钥，
	// 正常链路只产 k1；k0 供显式标注「该 token 由前驱密钥签发」时使用。
	kidCurrent = "k1"
	kidPrev    = "k0"

	// accessTokenTTL = 15min。refresh token 的 7d 寿命由
	// user-svc 的 Redis TTL 承载，不属本包。
	accessTokenTTL = 15 * time.Minute
)

// CustomClaims 扩展 [jwt.RegisteredClaims]，携带角色、区域与 token 类型。
// 用户标识落在注册声明 `sub`（不设第二载体）；claims 全集固定为 8 项，
// **不签发 `jti` / `nbf`**。调用方通过 [ValidateAccessToken] 获取解析后的 claims。
type CustomClaims struct {
	jwt.RegisteredClaims
	Role      string `json:"role"`
	RegionID  int8   `json:"region_id"`
	TokenType string `json:"token_type"`
}

// Token 生成与验证相关的哨兵错误。
var (
	// ErrEmptySecret 在 secret 为空时返回（签发与验签两侧同口径）。
	ErrEmptySecret = errors.New("jwt secret must not be empty")
	// ErrEmptySubject 在签发时 userID 为空时返回——空 user_id 的"登录态"会让
	// self 组端点拿到匿名身份，签发侧一律拒绝（调用方映射 500/400，不得签出）。
	ErrEmptySubject = errors.New("token subject (user_id) must not be empty")
	// ErrInvalidRole 在签发时 role 不在 6 角色白名单内时返回（role claim 词汇
	// 以 [ValidRole] 为唯一校验，禁止散落自定义角色串）。
	ErrInvalidRole = errors.New("token role is not a valid role")
	// ErrInvalidRegion 在签发时 regionID 不在 1–9 区域范围内时返回（`region_id`
	// 为用户所属区域；值域唯一判据 = pkg/locale.ValidRegionID）。
	ErrInvalidRegion = errors.New("token region_id is not a valid region")
	// ErrTokenExpired 在 token 已过期时返回，等价于 [jwt.ErrTokenExpired]。
	ErrTokenExpired = jwt.ErrTokenExpired
	// ErrTokenInvalidSignature 在签名验证失败时返回，等价于 [jwt.ErrTokenSignatureInvalid]。
	ErrTokenInvalidSignature = jwt.ErrTokenSignatureInvalid
	// ErrTokenMalformed 在 token 格式不正确时返回，等价于 [jwt.ErrTokenMalformed]。
	ErrTokenMalformed = jwt.ErrTokenMalformed
	// ErrTokenTypeMismatch 在 `token_type` 非 access 时返回（refresh token 已不是 JWT，
	// 此检查防持有共享密钥的一方签出 token_type 非 access 的 token 混入访问态）。
	ErrTokenTypeMismatch = errors.New("token type mismatch")
)

// GenerateAccessToken 生成有效期 15 分钟的 HS256 access token。
// claims 集固定为 8 项：`sub`(userID) / `role` / `region_id` / `token_type` /
// `iat` / `exp` / `iss` / `aud`（**不签发 `jti` / `nbf`**）；regionID 为用户所属区域
// （浏览态计价的区域来源）。
// secret 为空返回 [ErrEmptySecret]，userID 为空返回 [ErrEmptySubject]，role 非白名单
// 返回 [ErrInvalidRole]，regionID 不在 1–9 返回 [ErrInvalidRegion]（均为服务端/装配错误，
// 调用方不得归 4xx 用户输入）。
func GenerateAccessToken(userID, role string, regionID int8, secret string) (string, error) {
	if secret == "" {
		return "", ErrEmptySecret
	}
	if userID == "" {
		return "", ErrEmptySubject
	}
	if !ValidRole(role) {
		return "", ErrInvalidRole
	}
	if !locale.ValidRegionID(regionID) {
		return "", ErrInvalidRegion
	}
	now := time.Now()
	claims := CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(now.Add(accessTokenTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    tokenIssuer,
			Audience:  jwt.ClaimStrings{tokenAudience},
		},
		Role:      role,
		RegionID:  regionID,
		TokenType: tokenTypeAccess,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	// kid 标注本 token 由哪一把密钥签发（签发只用当前密钥）。
	token.Header["kid"] = kidCurrent
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("generate access token failed: %w", err)
	}
	return s, nil
}

// ValidateAccessToken 验证 access token 字符串，成功时返回解析后的 claims。
// `token_type` 非 access 时返回 [ErrTokenTypeMismatch]；secret 为空返回 [ErrEmptySecret]。
//
// prevSecret 为轮换期的前驱密钥（双密钥轮换，可省略）：验签先当前后 prev。
// 本入口按单次调用构建 keyfunc；每请求高频场景（中间件）走 [NewTokenValidator]
// 复用构造期预建的 keyfunc。
//
// 验签口径与 [NewTokenValidator] **完全同源**：两者共用 [keyfuncFor]（空密钥哨兵 +
// prev 提取 + keyfunc 构造）与 [parseAccessToken]（逐项验签校验 + token_type 判定），
// 不存在第二份判定实现。
func ValidateAccessToken(tokenString, secret string, prevSecret ...string) (*CustomClaims, error) {
	keyfunc, err := keyfuncFor(secret, prevSecret)
	if err != nil {
		return nil, err
	}
	return parseAccessToken(tokenString, keyfunc)
}

// TokenValidator 为 [NewTokenValidator] 预构建的 access token 校验函数——验签面的
// 热路径入口，供中间件在构造期取一次、每请求复用。
type TokenValidator func(tokenString string) (*CustomClaims, error)

// NewTokenValidator 按 secret / prevSecret 预建 access token 校验函数（双密钥轮换：
// 验签先当前后 prev），keyfunc 在构造期经 [newKeyfunc] 预建一次、每请求复用，避免逐请求
// 重建闭包与密钥字节切片。
//
// secret 为空返回 [ErrEmptySecret]：调用方（中间件）须按装配错误 fail-fast
// ——[]byte("") 是合法 HMAC 密钥，静默装配会让空密钥自签的伪造 token 通过全部验签。
//
// 与 [ValidateAccessToken] 共用 [keyfuncFor] 与 [parseAccessToken]，验签口径零差异。
func NewTokenValidator(secret string, prevSecret ...string) (TokenValidator, error) {
	keyfunc, err := keyfuncFor(secret, prevSecret)
	if err != nil {
		return nil, err
	}
	return func(tokenString string) (*CustomClaims, error) {
		return parseAccessToken(tokenString, keyfunc)
	}, nil
}

// parseAccessToken 用预构建的 keyfunc 完成验签 + token_type 判定——
// 热路径（[NewTokenValidator] 返回的校验函数）经此执行。
func parseAccessToken(tokenString string, keyfunc jwt.Keyfunc) (*CustomClaims, error) {
	claims, err := validateTokenWithKeyfunc(tokenString, keyfunc)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != tokenTypeAccess {
		return nil, ErrTokenTypeMismatch
	}
	return claims, nil
}

// keyfuncFor 是两条验签入口（[ValidateAccessToken] / [NewTokenValidator]）共用的
// 参数装配点：空密钥哨兵 + prev 提取 + keyfunc 构造。收敛在此是为了让验签口径
// 只有一份实现——两处各写一遍时，任一侧漏改就会让「预建校验器」与
// 「对外导出的 ValidateAccessToken」对同一 token 给出不同结论。
//
// secret 为空即拒：[]byte("") 是合法 HMAC 密钥，静默放行会让空密钥自签的伪造 token
// 通过全部验签。
func keyfuncFor(secret string, prevSecret []string) (jwt.Keyfunc, error) {
	if secret == "" {
		return nil, ErrEmptySecret
	}
	var prev string
	if len(prevSecret) > 0 {
		prev = prevSecret[0]
	}
	return newKeyfunc(secret, prev), nil
}

// validateTokenWithKeyfunc 用预构建 keyfunc 解析并验证 JWT token 字符串，返回 claims。
// 逐项校验范围：算法固定 HS256、iss / aud / exp / iat 必需（`iat` 缺失或晚于
// 当前时刻一律拒绝——吊销比较以 iat 为唯一时间基）、`region_id` 值域 1–9、
// token_type 由外层判定。
// 错误分类约定：一切"客户端可构造的无效输入"（格式错/签名错/算法不符/iss、aud、exp
// 不符/claims 类型不符）均归入 ErrTokenMalformed / ErrTokenExpired /
// ErrTokenInvalidSignature 哨兵——调用方据此映射 401；不得返回裸 error 让
// 调用方误判为服务端故障（503）。
func validateTokenWithKeyfunc(tokenString string, keyfunc jwt.Keyfunc) (*CustomClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &CustomClaims{}, keyfunc,
		jwt.WithIssuer(tokenIssuer),
		jwt.WithAudience(tokenAudience),
		jwt.WithExpirationRequired(),
		// iat：存在则不得晚于当前时刻（拒未来签发）。注意该选项**不强制 iat 存在**
		// （jwt/v5 以 required=false 调 verifyIssuedAt），必需性由下方显式判空兜住。
		jwt.WithIssuedAt(),
	)
	if err != nil {
		switch {
		case errors.Is(err, jwt.ErrTokenExpired):
			return nil, ErrTokenExpired
		case errors.Is(err, jwt.ErrTokenSignatureInvalid):
			return nil, ErrTokenInvalidSignature
		case errors.Is(err, jwt.ErrTokenMalformed):
			return nil, ErrTokenMalformed
		default:
			// 余下均为客户端可构造输入（iss / aud 不符、缺 exp、算法不符、claims 类型不符）
			return nil, fmt.Errorf("invalid token: %w", ErrTokenMalformed)
		}
	}

	claims, ok := token.Claims.(*CustomClaims)
	if !ok {
		return nil, fmt.Errorf("unexpected claims type in token: %w", ErrTokenMalformed)
	}
	// 逐项校验的必需性（库只管「存在则校验」）：iat 缺失必须拒绝——吊销
	// 比较以 iat 为唯一时间基，放行缺 iat 的 token 会让吊销检查静默跳过（fail-open）。
	// region_id 值域同在此判定（越界值会让浏览态计价拿到非法区域）。
	// sub / role 与签发侧同口径：空 sub（含缺失，RegisteredClaims 的 omitempty 使二者
	// 同为 JSON 缺字段）会让吊销检查查 `user:revoked_at:` 空键、self 组归属校验拿到
	// 匿名身份；role 非 6 角色白名单破坏角色词汇（[ValidRole]）。
	// 以上均为客户端可构造输入，归 ErrTokenMalformed（调用方映射 401）。
	if claims.IssuedAt == nil {
		return nil, fmt.Errorf("token missing iat claim: %w", ErrTokenMalformed)
	}
	if !locale.ValidRegionID(claims.RegionID) {
		return nil, fmt.Errorf("token region_id out of range: %w", ErrTokenMalformed)
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("token missing or empty sub claim: %w", ErrTokenMalformed)
	}
	if !ValidRole(claims.Role) {
		return nil, fmt.Errorf("token role not in whitelist: %w", ErrTokenMalformed)
	}
	return claims, nil
}

// newKeyfunc 预构建验签 keyfunc（算法白名单 + 双密钥 kid 路由）：只接受 HS256
// （拒 alg=none / RS256 / ES256 与同族的 HS384 / HS512），标 k0 的只认前驱密钥，
// 否则先当前后前驱（[jwt.VerificationKeySet] 由库按序尝试、首个命中即过）。
// secret/prev 在服务进程生命周期内固定：调用方（中间件）在构造期预建一次、
// 每请求复用——密钥字节切片与候选集合不再逐请求重建。secret 为空时
// 调用方已按 [ErrEmptySecret] 提前拒绝，本函数不再判空。
func newKeyfunc(secret, prev string) jwt.Keyfunc {
	if prev == "" {
		// 单密钥：直接返回密钥字节（免去 VerificationKeySet 装箱）；k0 无前驱可认 → 拒绝。
		key := []byte(secret)
		return func(t *jwt.Token) (any, error) {
			if t.Method == nil || t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
				return nil, fmt.Errorf("unexpected signing method %v: %w", t.Header["alg"], ErrTokenMalformed)
			}
			kid, _ := t.Header["kid"].(string)
			if kid == kidPrev {
				return nil, fmt.Errorf("token marked kid=%s but no previous secret configured: %w", kidPrev, ErrTokenMalformed)
			}
			return key, nil
		}
	}
	currentKeys := jwt.VerificationKeySet{Keys: []jwt.VerificationKey{[]byte(secret), []byte(prev)}}
	prevKeys := jwt.VerificationKeySet{Keys: []jwt.VerificationKey{[]byte(prev)}}
	return func(t *jwt.Token) (any, error) {
		if t.Method == nil || t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method %v: %w", t.Header["alg"], ErrTokenMalformed)
		}
		kid, _ := t.Header["kid"].(string)
		if kid == kidPrev {
			return prevKeys, nil
		}
		return currentKeys, nil
	}
}
