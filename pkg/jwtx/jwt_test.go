// Package jwtx 提供 JWT access/refresh token 的生成、验证及中间件。
package jwtx_test

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateAccessToken(t *testing.T) {
	tests := []struct {
		name   string
		userID string
		role   string
		secret string
		wantOK bool
	}{
		{"valid", "user123", "customer", "test_secret", true},
		{"emptyUserID", "", "customer", "test_secret", true},
		{"emptyRole", "user123", "", "test_secret", true},
		{"emptySecret", "user123", "customer", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := jwtx.GenerateAccessToken(tt.userID, tt.role, tt.secret)
			if !tt.wantOK {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			token, err := jwt.ParseWithClaims(s, &jwtx.CustomClaims{}, func(t *jwt.Token) (any, error) {
				return []byte(tt.secret), nil
			})
			require.NoError(t, err)
			assert.Equal(t, jwt.SigningMethodHS256, token.Method)
			claims, ok := token.Claims.(*jwtx.CustomClaims)
			require.True(t, ok)
			assert.Equal(t, tt.userID, claims.UserID)
			assert.Equal(t, tt.role, claims.Role)
			assert.Equal(t, "access", claims.TokenType)
			assert.NotEmpty(t, claims.ID)
			assert.Equal(t, "ceramic-trade", claims.Issuer)
			assert.WithinDuration(t, time.Now(), claims.IssuedAt.Time, time.Second)
			assert.WithinDuration(t, time.Now().Add(15*time.Minute), claims.ExpiresAt.Time, time.Second)
		})
	}
}

func TestValidateAccessToken(t *testing.T) {
	validStr, err := jwtx.GenerateAccessToken("valid_user", "customer", "test_secret")
	require.NoError(t, err)

	refreshStr, err := jwtx.GenerateRefreshToken("valid_user", "customer", "test_secret")
	require.NoError(t, err)

	tests := []struct {
		name     string
		tokenStr string
		secret   string
		wantErr  error
	}{
		{"valid", validStr, "test_secret", nil},
		{"expired", GenerateExpiredToken("test_secret", "access"), "test_secret", jwtx.ErrTokenExpired},
		{"invalidSignature", validStr, "invalid_secret", jwtx.ErrTokenInvalidSignature},
		{"malformed", "invalid.token.here", "test_secret", jwtx.ErrTokenMalformed},
		{"wrongTokenType", refreshStr, "test_secret", jwtx.ErrTokenTypeMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims, err := jwtx.ValidateAccessToken(tt.tokenStr, tt.secret)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, claims)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, claims)
				assert.Equal(t, "access", claims.TokenType)
			}
		})
	}
}

// TestValidateAccessToken_RejectsNoneAlgorithm 验证 D-17 修复：
// 即使攻击者手工构造 alg=none 的 token，validator 必须拒绝（防 algorithm confusion 攻击）。
func TestValidateAccessToken_RejectsNoneAlgorithm(t *testing.T) {
	// 手工构造 alg=none 的 token（无签名段，标准 jwt.io 格式）
	// header: {"alg":"none","typ":"JWT"} → base64url
	// claims: {"user_id":"attacker","role":"admin","exp":<future>,"token_type":"access"}
	// signature: 空
	const noneHeader = "eyJhbGciOiJub25lIiwidHlwIjoiSldUIn0" // {"alg":"none","typ":"JWT"}
	// payload 包含未来过期时间和 access type
	payload := `{"user_id":"attacker","role":"admin","exp":4070908800,"token_type":"access","user_id":"attacker","role":"admin","token_id":"x","iss":"ceramic-trade"}`
	encodedPayload := base64.RawURLEncoding.EncodeToString([]byte(payload))
	maliciousToken := noneHeader + "." + encodedPayload + "."

	_, err := jwtx.ValidateAccessToken(maliciousToken, "any_secret")
	require.Error(t, err, "alg=none token must be rejected")
	assert.ErrorIs(t, err, jwtx.ErrTokenMalformed,
		"算法不匹配应归入 ErrTokenMalformed 哨兵（客户端伪造输入 → 调用方映射 401，不得落入 503 分支）")
}

func GenerateExpiredToken(secret, tokenType string) string {
	claims := jwtx.CustomClaims{
		UserID:    "expired_user",
		Role:      "customer",
		TokenType: tokenType,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-1 * time.Second)),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("GenerateExpiredToken: " + err.Error())
	}
	return s
}

func TestGenerateRefreshToken(t *testing.T) {
	tests := []struct {
		name   string
		userID string
		role   string
		secret string
		wantOK bool
	}{
		{"valid", "user123", "customer", "test_secret", true},
		{"emptyUserID", "", "customer", "test_secret", true},
		{"emptyRole", "user123", "", "test_secret", true},
		{"emptySecret", "user123", "customer", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := jwtx.GenerateRefreshToken(tt.userID, tt.role, tt.secret)
			if !tt.wantOK {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			token, err := jwt.ParseWithClaims(s, &jwtx.CustomClaims{}, func(t *jwt.Token) (any, error) {
				return []byte(tt.secret), nil
			})
			require.NoError(t, err)
			assert.Equal(t, jwt.SigningMethodHS256, token.Method)
			claims, ok := token.Claims.(*jwtx.CustomClaims)
			require.True(t, ok)
			assert.Equal(t, tt.userID, claims.UserID)
			assert.Equal(t, tt.role, claims.Role)
			assert.Equal(t, "refresh", claims.TokenType)
			assert.NotEmpty(t, claims.ID)
			assert.WithinDuration(t, time.Now().Add(7*24*time.Hour), claims.ExpiresAt.Time, time.Second)
		})
	}
}

func TestValidateRefreshToken(t *testing.T) {
	validStr, err := jwtx.GenerateRefreshToken("valid_user", "customer", "test_secret")
	require.NoError(t, err)

	accessStr, err := jwtx.GenerateAccessToken("valid_user", "customer", "test_secret")
	require.NoError(t, err)

	tests := []struct {
		name     string
		tokenStr string
		secret   string
		wantErr  error
	}{
		{"valid", validStr, "test_secret", nil},
		{"expired", GenerateExpiredToken("test_secret", "refresh"), "test_secret", jwtx.ErrTokenExpired},
		{"invalidSignature", validStr, "invalid_secret", jwtx.ErrTokenInvalidSignature},
		{"malformed", "invalid.token.here", "test_secret", jwtx.ErrTokenMalformed},
		{"wrongTokenType", accessStr, "test_secret", jwtx.ErrTokenTypeMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims, err := jwtx.ValidateRefreshToken(tt.tokenStr, tt.secret)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, claims)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, claims)
				assert.Equal(t, "refresh", claims.TokenType)
			}
		})
	}
}
