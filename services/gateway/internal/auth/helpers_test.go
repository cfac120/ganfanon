package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

// 测试专用密钥：非生产值，仅用于本包单元测试构造真实 jwtx token。
const (
	testSecret     = "0123456789abcdef0123456789abcdef"
	testPrevSecret = "fedcba9876543210fedcba9876543210"
)

// testCookieKey 是 32 字节密钥的 base64 形态（GC55 下限）。
var testCookieKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))

// fakeChecker 是 middleware.RevocationChecker 的可控替身：
// 覆盖未吊销 / 命中 / 不可用降级 / 坏时间戳 fail-closed 四类分支。
type fakeChecker struct {
	at    time.Time
	err   error
	calls int
}

func (f *fakeChecker) RevokedAt(_ context.Context, _ string) (time.Time, error) {
	f.calls++
	return f.at, f.err
}

// mintToken 用真实 jwtx 签发 access token（不绕开验签面）。
func mintToken(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testSecret)
	require.NoError(t, err)
	return tok
}

// mintExpiredToken 构造一枚已过期但其余 claims 合法的 token，用于「exp 过去」分支。
// 这是测试夹具构造，不是第二套验签入口：验签仍全部走 middleware.TokenAuthenticator。
func mintExpiredToken(t *testing.T, userID, role string) string {
	t.Helper()
	return mintTokenWithTTL(t, userID, role, -time.Minute)
}

// mintTokenWithTTL 按指定寿命签发 token（负值 = 已过期），claims 集与 jwtx 签发面一致。
func mintTokenWithTTL(t *testing.T, userID, role string, ttl time.Duration) string {
	t.Helper()
	now := time.Now()
	iat := now
	if ttl < 0 {
		iat = now.Add(ttl - time.Minute)
	}
	claims := jwtx.CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(iat),
			Issuer:    "ceramic-trade",
			Audience:  jwt.ClaimStrings{"ceramic-trade-web"},
		},
		Role:      role,
		RegionID:  1,
		TokenType: "access",
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString([]byte(testSecret))
	require.NoError(t, err)
	return s
}

// signCookieValue 独立于实现构造 cookie 值：JSON payload → raw URL base64，
// HMAC-SHA256 → raw URL base64，以 "." 连接。篡改用例在此基础上改字节。
func signCookieValue(t *testing.T, key []byte, accessToken string, exp int64) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"access_token": accessToken, "exp": exp})
	require.NoError(t, err)
	enc := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(enc))
	return enc + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// cookieKeyBytes 解出测试密钥字节。
func cookieKeyBytes(t *testing.T) []byte {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(testCookieKey)
	require.NoError(t, err)
	return key
}

// newTestManager 构造一个使用 fake checker 的 SessionManager。
func newTestManager(t *testing.T, store middleware.RevocationChecker) *SessionManager {
	t.Helper()
	m, err := NewSessionManager(testSecret, "", store, testCookieKey)
	require.NoError(t, err)
	return m
}

// ginCtxWithCookie 构造带 ssr_session cookie 的测试 gin.Context。
func ginCtxWithCookie(t *testing.T, value string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/orders", nil)
	if value != "" {
		c.Request.AddCookie(&http.Cookie{Name: CookieName, Value: value})
	}
	return c, w
}

// flipChar 改动串中指定位置的字符，用于「改一个字符」篡改用例。
func flipChar(s string, idx int) string {
	b := []byte(s)
	if b[idx] == 'A' {
		b[idx] = 'B'
	} else {
		b[idx] = 'A'
	}
	return string(b)
}

// partsOf 按 "." 切分 cookie 值。
func partsOf(t *testing.T, value string) []string {
	t.Helper()
	parts := strings.Split(value, ".")
	require.Len(t, parts, 2)
	return parts
}
