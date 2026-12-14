package testkit

import (
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// 诱签面常量与 pkg/jwtx.GenerateAccessToken 同口径（ iss/aud/token_type/kid）。
const (
	forgeIssuer     = "ceramic-trade"
	forgeAudience   = "ceramic-trade-web"
	forgeTokenType  = "access"
	forgeKidCurrent = "k1"
	forgeKidPrev    = "k0"
)

type forgeClaims struct {
	jwt.RegisteredClaims
	Role      string `json:"role"`
	RegionID  int8   `json:"region_id"`
	TokenType string `json:"token_type"`
}

// TokenForger 用 E2E_JWT_SECRET（[]byte(secret) 原始字节，HS256）自造 token（安全基线①）。
type TokenForger struct {
	secret []byte
}

// NewTokenForger 密钥缺失即返回错误（调用方 Fatal，不 Skip）。
func NewTokenForger(secret string) (*TokenForger, error) {
	if secret == "" {
		return nil, fmt.Errorf("E2E_JWT_SECRET 缺失：安全基线①自造 token 须 dev 密钥")
	}
	return &TokenForger{secret: []byte(secret)}, nil
}

func (f *TokenForger) claims(userID, role string, regionID int8, now time.Time, ttl time.Duration) forgeClaims {
	return forgeClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			Issuer:    forgeIssuer,
			Audience:  jwt.ClaimStrings{forgeAudience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
		Role:      role,
		RegionID:  regionID,
		TokenType: forgeTokenType,
	}
}

func (f *TokenForger) sign(c forgeClaims, method jwt.SigningMethod, kid string, key []byte) (string, error) {
	tok := jwt.NewWithClaims(method, c)
	tok.Header["kid"] = kid
	return tok.SignedString(key)
}

// Legit 合法 HS256 token（kid=k1，claims 全集同 jwtx）；ttl 可短至数秒供 N2 到期 4401。
func (f *TokenForger) Legit(userID, role string, regionID int8, ttl time.Duration) (string, error) {
	return f.sign(f.claims(userID, role, regionID, time.Now(), ttl), jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// AlgNone alg=none 无签名向量。
func (f *TokenForger) AlgNone(userID string) (string, error) {
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, f.claims(userID, "customer", 1, time.Now(), 15*time.Minute))
	tok.Header["kid"] = forgeKidCurrent
	return tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
}

// WrongAlg 非 HS256（HS384）向量。
func (f *TokenForger) WrongAlg(userID string) (string, error) {
	return f.sign(f.claims(userID, "customer", 1, time.Now(), 15*time.Minute), jwt.SigningMethodHS384, forgeKidCurrent, f.secret)
}

// WrongSignature HS256 但错误密钥签名向量。
func (f *TokenForger) WrongSignature(userID string) (string, error) {
	return f.sign(f.claims(userID, "customer", 1, time.Now(), 15*time.Minute), jwt.SigningMethodHS256, forgeKidCurrent, []byte("wrong-secret-not-the-real-one"))
}

// Expired 已过期向量（exp 在过去）。
func (f *TokenForger) Expired(userID string) (string, error) {
	return f.sign(f.claims(userID, "customer", 1, time.Now().Add(-2*time.Hour), time.Hour), jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// WrongIssuer iss 不符向量。
func (f *TokenForger) WrongIssuer(userID string) (string, error) {
	c := f.claims(userID, "customer", 1, time.Now(), 15*time.Minute)
	c.Issuer = "evil-issuer"
	return f.sign(c, jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// WrongAudience aud 不符向量。
func (f *TokenForger) WrongAudience(userID string) (string, error) {
	c := f.claims(userID, "customer", 1, time.Now(), 15*time.Minute)
	c.Audience = jwt.ClaimStrings{"evil-audience"}
	return f.sign(c, jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// WrongTokenType token_type 非 access 向量。
func (f *TokenForger) WrongTokenType(userID string) (string, error) {
	c := f.claims(userID, "customer", 1, time.Now(), 15*time.Minute)
	c.TokenType = "refresh"
	return f.sign(c, jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// FutureIat iat 在未来向量。
func (f *TokenForger) FutureIat(userID string) (string, error) {
	c := f.claims(userID, "customer", 1, time.Now().Add(time.Hour), 2*time.Hour)
	return f.sign(c, jwt.SigningMethodHS256, forgeKidCurrent, f.secret)
}

// KidPrev kid=k0（前驱密钥路由）向量，仍用当前密钥签名。
func (f *TokenForger) KidPrev(userID string) (string, error) {
	return f.sign(f.claims(userID, "customer", 1, time.Now(), 15*time.Minute), jwt.SigningMethodHS256, forgeKidPrev, f.secret)
}
