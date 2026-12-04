package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSessionManager_CookieKeyValidation(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{name: "32B 合法", key: testCookieKey},
		{name: "64B 合法", key: base64.StdEncoding.EncodeToString(make([]byte, 64))},
		{name: "31B 过短", key: base64.StdEncoding.EncodeToString(make([]byte, 31)), wantErr: true},
		{name: "空串", key: "", wantErr: true},
		{name: "非法 base64", key: "!!!not-base64!!!", wantErr: true},
		{name: "未编码的 32 字符串解码后不足 32B", key: "0123456789abcdef0123456789abcdef", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := NewSessionManager(testSecret, "", &fakeChecker{}, tt.key)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, m)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, m)
		})
	}
}

func TestNewSessionManager_FailFast(t *testing.T) {
	t.Run("nil store", func(t *testing.T) {
		m, err := NewSessionManager(testSecret, "", nil, testCookieKey)
		require.Error(t, err)
		assert.Nil(t, m)
	})
	t.Run("空 JWT secret", func(t *testing.T) {
		m, err := NewSessionManager("", "", &fakeChecker{}, testCookieKey)
		require.Error(t, err)
		assert.Nil(t, m)
	})
}

func TestSessionManager_IssueAuthenticateRoundTrip(t *testing.T) {
	checker := &fakeChecker{}
	m := newTestManager(t, checker)
	tok := mintToken(t, "11111111-1111-4111-8111-111111111111", jwtx.RoleCustomer)

	cookie, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)
	require.NotNil(t, cookie)

	claims, bearer, present, err := m.Authenticate(context.Background(), cookie.Value)
	require.NoError(t, err)
	assert.True(t, present)
	assert.Equal(t, tok, bearer, "bearer 必须是不带 Bearer 前缀的原 token")
	require.NotNil(t, claims)
	assert.Equal(t, "11111111-1111-4111-8111-111111111111", claims.Subject)
	assert.Equal(t, jwtx.RoleCustomer, claims.Role)
	assert.Positive(t, checker.calls, "Issue 与 Authenticate 都必须经 M4 查吊销")
}

func TestSessionManager_CookieAttributes(t *testing.T) {
	m := newTestManager(t, &fakeChecker{})
	tok := mintToken(t, "user-attr", jwtx.RoleSales)
	cookie, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)

	assert.Equal(t, "ssr_session", cookie.Name)
	assert.Equal(t, CookieName, cookie.Name)
	assert.Equal(t, "/", cookie.Path)
	assert.True(t, cookie.HttpOnly)
	assert.True(t, cookie.Secure)
	assert.Equal(t, http.SameSiteLaxMode, cookie.SameSite)
	assert.Positive(t, cookie.MaxAge)
	assert.LessOrEqual(t, cookie.MaxAge, 900, "Max-Age 不得超过 access token 的 15min 寿命")

	raw := cookie.String()
	assert.Contains(t, raw, "HttpOnly")
	assert.Contains(t, raw, "Secure")
	assert.Contains(t, raw, "SameSite=Lax")
	assert.Contains(t, raw, "Path=/")

	// payload 只含终端 access token 与 exp：无 refresh token、无加密扩展字段。
	parts := partsOf(t, cookie.Value)
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(payload, &fields))
	assert.Len(t, fields, 2)
	assert.Contains(t, fields, "access_token")
	assert.Contains(t, fields, "exp")
	assert.NotContains(t, string(payload), "refresh")
	assert.Equal(t, tok, fields["access_token"])
}

// TestSessionManager_MaxAgeMatchesTokenRemaining Max-Age 必须等于 token 剩余秒数，
// 不得写死常量、也不得超过 token 寿命。
func TestSessionManager_MaxAgeMatchesTokenRemaining(t *testing.T) {
	m := newTestManager(t, &fakeChecker{})
	tok := mintTokenWithTTL(t, "user-ttl", jwtx.RoleCustomer, 120*time.Second)
	cookie, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)
	assert.InDelta(t, 120, cookie.MaxAge, 1)
}

func TestSessionManager_TamperedCookie(t *testing.T) {
	m := newTestManager(t, &fakeChecker{})
	tok := mintToken(t, "user-tamper", jwtx.RoleCustomer)
	valid, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)
	parts := partsOf(t, valid.Value)

	tests := []struct {
		name  string
		value string
	}{
		{name: "改 payload 一个字符", value: flipChar(valid.Value, 3) + "." + parts[1]},
		{name: "改签名一个字符", value: parts[0] + "." + flipChar(parts[1], 2)},
		{name: "payload 非 base64", value: "!!!." + parts[1]},
		{name: "签名非 base64", value: parts[0] + ".!!!"},
		{name: "无点号", value: parts[0] + parts[1]},
		{name: "两个点号", value: parts[0] + "." + parts[1] + ".x"},
		{name: "只有点号", value: "."},
		{name: "换一把密钥签名", value: signCookieValue(t, []byte("another-32-byte-key-another-32-byte!!"), tok, time.Now().Add(15*time.Minute).Unix())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims, bearer, present, err := m.Authenticate(context.Background(), tt.value)
			assert.True(t, present, "有 cookie 即 present=true，即便无效")
			assert.Nil(t, claims)
			assert.Empty(t, bearer)
			require.Error(t, err)
			assert.True(t, errors.Is(err, middleware.ErrTokenInvalid), "格式/HMAC 类失效统一 ErrTokenInvalid，got %v", err)
		})
	}
}

// TestSessionManager_CannotBypassM4 守住「任何情况下都不能绕过 M4」：
// 攻击者即便持有 cookie 密钥、把 HMAC 与 exp 都签对，token 本身仍须过验签与吊销。
func TestSessionManager_CannotBypassM4(t *testing.T) {
	key := cookieKeyBytes(t)
	m := newTestManager(t, &fakeChecker{})

	t.Run("非本 JWT 密钥签发的 token", func(t *testing.T) {
		otherTok, err := jwtx.GenerateAccessToken("attacker", jwtx.RoleAdmin, 1, testPrevSecret)
		require.NoError(t, err)
		value := signCookieValue(t, key, otherTok, time.Now().Add(15*time.Minute).Unix())
		claims, bearer, present, authErr := m.Authenticate(context.Background(), value)
		assert.True(t, present)
		assert.Nil(t, claims)
		assert.Empty(t, bearer)
		require.Error(t, authErr)
		assert.True(t, errors.Is(authErr, middleware.ErrTokenInvalid))
	})

	t.Run("命中吊销的 token", func(t *testing.T) {
		tok := mintToken(t, "user-revoked", jwtx.RoleAdmin)
		value := signCookieValue(t, key, tok, time.Now().Add(15*time.Minute).Unix())
		revoked := newTestManager(t, &fakeChecker{at: time.Now()})
		claims, _, present, authErr := revoked.Authenticate(context.Background(), value)
		assert.True(t, present)
		assert.Nil(t, claims)
		require.Error(t, authErr)
		assert.True(t, errors.Is(authErr, middleware.ErrTokenRevoked))
	})

	t.Run("空 token 串", func(t *testing.T) {
		value := signCookieValue(t, key, "", time.Now().Add(15*time.Minute).Unix())
		_, _, present, authErr := m.Authenticate(context.Background(), value)
		assert.True(t, present)
		require.Error(t, authErr)
	})
}

func TestSessionManager_ExpiredAndMismatchedExp(t *testing.T) {
	key := cookieKeyBytes(t)
	m := newTestManager(t, &fakeChecker{})
	validator, err := middleware.NewTokenAuthenticator(testSecret, &fakeChecker{})
	require.NoError(t, err)

	t.Run("exp 过去", func(t *testing.T) {
		expired := mintExpiredToken(t, "user-expired", jwtx.RoleCustomer)
		_, issueErr := m.Issue(t.Context(), expired)
		require.Error(t, issueErr, "过期 token 不得签发 cookie")

		value := signCookieValue(t, key, expired, time.Now().Add(-time.Minute).Unix())
		claims, _, present, authErr := m.Authenticate(context.Background(), value)
		assert.True(t, present)
		assert.Nil(t, claims)
		require.Error(t, authErr)
		assert.True(t, errors.Is(authErr, middleware.ErrTokenInvalid))
	})

	t.Run("exp 与 JWT 不一致", func(t *testing.T) {
		tok := mintToken(t, "user-mismatch", jwtx.RoleCustomer)
		claims, claimsErr := validator.AuthenticateToken(context.Background(), tok)
		require.NoError(t, claimsErr)
		value := signCookieValue(t, key, tok, claims.ExpiresAt.Unix()+1)
		got, _, present, authErr := m.Authenticate(context.Background(), value)
		assert.True(t, present)
		assert.Nil(t, got)
		require.Error(t, authErr)
		assert.True(t, errors.Is(authErr, middleware.ErrTokenInvalid))
	})
}

func TestSessionManager_RevocationBranches(t *testing.T) {
	tok := mintToken(t, "user-revoke", jwtx.RoleCustomer)
	validator, err := middleware.NewTokenAuthenticator(testSecret, &fakeChecker{})
	require.NoError(t, err)
	claims, err := validator.AuthenticateToken(context.Background(), tok)
	require.NoError(t, err)

	t.Run("未吊销放行", func(t *testing.T) {
		m := newTestManager(t, &fakeChecker{})
		cookie, issueErr := m.Issue(t.Context(), tok)
		require.NoError(t, issueErr)
		_, _, _, authErr := m.Authenticate(context.Background(), cookie.Value)
		assert.NoError(t, authErr)
	})

	t.Run("iat 等于 revoked_at 拒绝", func(t *testing.T) {
		m := newTestManager(t, &fakeChecker{at: claims.IssuedAt.Time})
		_, issueErr := m.Issue(t.Context(), tok)
		require.Error(t, issueErr)
		assert.True(t, errors.Is(issueErr, middleware.ErrTokenRevoked))
	})

	t.Run("checker 不可用按 M4 降级放行", func(t *testing.T) {
		// M4 降级分支会写 WARN，需先装全局 observer logger。
		testutil.ObserverLogger(t)
		m := newTestManager(t, &fakeChecker{err: errors.New("redis: connection refused")})
		cookie, issueErr := m.Issue(t.Context(), tok)
		require.NoError(t, issueErr)
		_, bearer, present, authErr := m.Authenticate(context.Background(), cookie.Value)
		require.NoError(t, authErr)
		assert.True(t, present)
		assert.Equal(t, tok, bearer)
	})

	t.Run("坏时间戳 fail-closed", func(t *testing.T) {
		testutil.ObserverLogger(t)
		_, parseErr := time.Parse(time.RFC3339Nano, "not-a-timestamp")
		require.Error(t, parseErr)
		m := newTestManager(t, &fakeChecker{err: parseErr})
		_, issueErr := m.Issue(t.Context(), tok)
		require.Error(t, issueErr)
		assert.True(t, errors.Is(issueErr, middleware.ErrTokenRevoked), "坏时间戳不得走降级")
	})
}

func TestSessionManager_Clear(t *testing.T) {
	m := newTestManager(t, &fakeChecker{})
	tok := mintToken(t, "user-clear", jwtx.RoleCustomer)
	issued, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)

	cleared := m.Clear()
	assert.Equal(t, issued.Name, cleared.Name)
	assert.Equal(t, issued.Path, cleared.Path)
	assert.True(t, cleared.HttpOnly)
	assert.True(t, cleared.Secure)
	assert.Equal(t, http.SameSiteLaxMode, cleared.SameSite)
	assert.Negative(t, cleared.MaxAge, "清除必须立即过期")
	assert.Empty(t, cleared.Value)
	assert.NotContains(t, cleared.String(), tok)
}

func TestSessionManager_AuthenticateNoCookie(t *testing.T) {
	m := newTestManager(t, &fakeChecker{})
	claims, bearer, present, err := m.Authenticate(context.Background(), "")
	assert.NoError(t, err)
	assert.False(t, present)
	assert.Nil(t, claims)
	assert.Empty(t, bearer)
}

func TestSessionManager_AuthenticateGinIdentity(t *testing.T) {
	const uid = "22222222-2222-4222-8222-222222222222"
	m := newTestManager(t, &fakeChecker{})
	tok := mintToken(t, uid, jwtx.RoleInspector)
	cookie, err := m.Issue(t.Context(), tok)
	require.NoError(t, err)

	t.Run("成功写入身份", func(t *testing.T) {
		c, _ := ginCtxWithCookie(t, cookie.Value)
		bearer, authErr := m.AuthenticateGin(c)
		require.NoError(t, authErr)
		assert.Equal(t, tok, bearer)
		assert.Equal(t, uid, c.GetString(middleware.CtxKeyUserID))
		assert.Equal(t, jwtx.RoleInspector, c.GetString(middleware.CtxKeyRole))
		assert.Equal(t, uid, middleware.CtxUserID(c))
		assert.Equal(t, jwtx.RoleInspector, middleware.CtxUserRole(c))
	})

	t.Run("无效 cookie 不残留身份", func(t *testing.T) {
		c, _ := ginCtxWithCookie(t, flipChar(cookie.Value, 5))
		bearer, authErr := m.AuthenticateGin(c)
		require.Error(t, authErr)
		assert.Empty(t, bearer)
		assert.Empty(t, middleware.CtxUserID(c))
		assert.Empty(t, middleware.CtxUserRole(c))
	})

	t.Run("无 cookie 匿名不写身份", func(t *testing.T) {
		c, _ := ginCtxWithCookie(t, "")
		bearer, authErr := m.AuthenticateGin(c)
		require.NoError(t, authErr)
		assert.Empty(t, bearer)
		assert.Empty(t, middleware.CtxUserID(c))
		assert.Empty(t, middleware.CtxUserRole(c))
	})

	t.Run("伪造 X-User 头不得成为身份", func(t *testing.T) {
		c, _ := ginCtxWithCookie(t, "")
		c.Request.Header.Set("X-User-ID", "attacker")
		c.Request.Header.Set("X-User-Role", jwtx.RoleSeniorAdmin)
		_, authErr := m.AuthenticateGin(c)
		require.NoError(t, authErr)
		assert.Empty(t, middleware.CtxUserID(c))
		assert.Empty(t, middleware.CtxUserRole(c))
	})
}
