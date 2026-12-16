package testkit

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// testSecret 每次进程启动随机生成（crypto/rand）：仓库不写死密钥形态字面量（阶段 3 第 3 条），
// 签发与验签两侧同用该值。
var testSecret = func() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("jwtforgery test secret: " + err.Error())
	}
	return hex.EncodeToString(b)
}()

var (
	errTestTokenType = errors.New("test token type mismatch")
	errTestKidRoute  = errors.New("test kid route rejected")
)

func parseForged(tok, secret string, at time.Time) (*forgeClaims, *jwt.Token, error) {
	c := &forgeClaims{}
	t, err := jwt.ParseWithClaims(tok, c, func(token *jwt.Token) (any, error) {
		if token.Header["kid"] == forgeKidPrev {
			return nil, errTestKidRoute
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(forgeIssuer), jwt.WithAudience(forgeAudience),
		jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return at }))
	if err == nil && c.TokenType != forgeTokenType {
		err = errTestTokenType
	}
	return c, t, err
}

func TestNewTokenForger_EmptySecretFails(t *testing.T) {
	if _, err := NewTokenForger(""); err == nil {
		t.Error("空密钥应报错（调用方 Fatal）")
	}
}

func TestForger_LegitShortExpValidThenExpired(t *testing.T) {
	f, err := NewTokenForger(testSecret)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.Legit("u1", "customer", 1, 2*time.Second)
	if err != nil {
		t.Fatalf("Legit: %v", err)
	}
	now := time.Now()
	// 同密钥验签 + claims 通过
	c, _, err := parseForged(tok, testSecret, now)
	if err != nil {
		t.Fatalf("合法 token 应验签通过: %v", err)
	}
	if c.Subject != "u1" || c.Role != "customer" || c.TokenType != "access" || c.RegionID != 1 {
		t.Errorf("claims 不符: %+v", c)
	}
	// 到期后失效（用时间函数模拟，不真实 sleep）
	if _, _, err := parseForged(tok, testSecret, now.Add(3*time.Second)); err == nil {
		t.Error("短 exp token 到期后应失效")
	}
}

// TestForger_IllegalVectorsRejectedByReason 各非法向量须按**各自原因**被拒（阶段 4.6 判据），
// 不只是「报错即可」。此处用标准库同口径校验器验证向量构造正确；服务端拒绝口径由阶段 8 的
// REST/WS 握手用例承接（e2e 为独立 module，不得 import pkg/jwtx）。
func TestForger_IllegalVectorsRejectedByReason(t *testing.T) {
	f, _ := NewTokenForger(testSecret)
	now := time.Now()
	for _, vec := range []struct {
		name string
		gen  func() (string, error)
		want error
	}{
		{"alg=none", func() (string, error) { return f.AlgNone("u1") }, jwt.ErrTokenSignatureInvalid},
		{"non-HS256", func() (string, error) { return f.WrongAlg("u1") }, jwt.ErrTokenSignatureInvalid},
		{"wrong-signature", func() (string, error) { return f.WrongSignature("u1") }, jwt.ErrTokenSignatureInvalid},
		{"expired", func() (string, error) { return f.Expired("u1") }, jwt.ErrTokenExpired},
		{"wrong-iss", func() (string, error) { return f.WrongIssuer("u1") }, jwt.ErrTokenInvalidIssuer},
		{"wrong-aud", func() (string, error) { return f.WrongAudience("u1") }, jwt.ErrTokenInvalidAudience},
		{"wrong-token-type", func() (string, error) { return f.WrongTokenType("u1") }, errTestTokenType},
		{"future-iat", func() (string, error) { return f.FutureIat("u1") }, jwt.ErrTokenUsedBeforeIssued},
		{"kid-k0-without-prev", func() (string, error) { return f.KidPrev("u1") }, errTestKidRoute},
	} {
		tok, err := vec.gen()
		if err != nil {
			t.Fatalf("%s gen: %v", vec.name, err)
		}
		if _, _, err := parseForged(tok, testSecret, now); !errors.Is(err, vec.want) {
			t.Errorf("向量 %s err = %v, want %v（须按各自原因拒绝）", vec.name, err, vec.want)
		}
	}
}

// TestForger_TokenTypeIatKidVectorsConstructed 同时核对 token_type / iat / kid 的构造值与拒绝原因；
// token_type 由业务层判定，kid 路由按无前驱密钥配置处理。服务端拒绝口径仍由阶段 8 用例承接。
func TestForger_TokenTypeIatKidVectorsConstructed(t *testing.T) {
	f, _ := NewTokenForger(testSecret)
	now := time.Now()
	// token_type 非 access：验签通过但 token_type 判定拒。
	tok, _ := f.WrongTokenType("u1")
	c, _, err := parseForged(tok, testSecret, now)
	if !errors.Is(err, errTestTokenType) {
		t.Fatalf("wrong-token-type 应命中 token_type 拒绝原因: %v", err)
	}
	if c.TokenType == "access" {
		t.Error("wrong-token-type 向量 token_type 应非 access")
	}
	// iat 在未来：验签通过但 iat>now 拒。
	tok2, _ := f.FutureIat("u1")
	c2, _, err := parseForged(tok2, testSecret, now)
	if !errors.Is(err, jwt.ErrTokenUsedBeforeIssued) {
		t.Fatalf("future-iat 应命中未来签发拒绝原因: %v", err)
	}
	if !c2.IssuedAt.After(now) {
		t.Error("future-iat 向量 iat 应在未来")
	}
	// kid=k0：验签通过但 kid 路由不符。
	tok3, _ := f.KidPrev("u1")
	_, tk3, err := parseForged(tok3, testSecret, now)
	if !errors.Is(err, errTestKidRoute) {
		t.Fatalf("kid-prev 无前驱密钥时应命中 kid 路由拒绝原因: %v", err)
	}
	if tk3 == nil {
		t.Fatal("kid-prev 解析应保留 token 头部供断言")
	}
	if tk3.Header["kid"] != forgeKidPrev {
		t.Errorf("kid-prev 向量 kid 应 k0, got %v", tk3.Header["kid"])
	}
}
