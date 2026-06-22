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

type CustomClaims struct {
	jwt.RegisteredClaims
	UserID    string `json:"user_id"`
	Role      string `json:"role"`
	TokenID   string `json:"token_id"`
	TokenType string `json:"token_type"`
}

var (
	ErrTokenExpired          = jwt.ErrTokenExpired
	ErrTokenInvalidSignature = jwt.ErrTokenSignatureInvalid
	ErrTokenMalformed        = jwt.ErrTokenMalformed
	ErrTokenTypeMismatch     = errors.New("token type mismatch")
)

func GenerateAccessToken(userID, role, secret string) (string, error) {
	return generateToken(userID, role, secret, 15*time.Minute, tokenTypeAccess)
}

func GenerateRefreshToken(userID, role, secret string) (string, error) {
	return generateToken(userID, role, secret, 7*24*time.Hour, tokenTypeRefresh)
}

func generateToken(userID, role, secret string, ttl time.Duration, tokenType string) (string, error) {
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
		TokenID:   uid,
		TokenType: tokenType,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("generate %s token failed: %w", tokenType, err)
	}
	return s, nil
}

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

func validateToken(tokenString, secret string) (*CustomClaims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &CustomClaims{}, func(t *jwt.Token) (any, error) {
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
		return nil, fmt.Errorf("unexpected claims type in token")
	}
	return claims, nil
}
