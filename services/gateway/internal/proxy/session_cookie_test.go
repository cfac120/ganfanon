package proxy

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cookieTestSecret = "0123456789abcdef0123456789abcdef"
	cookieTestKey    = "0123456789abcdef0123456789abcdef"
)

// noRevocation 是 gateway 侧测试用的吊销检查替身（恒未吊销）。
type noRevocation struct{}

func (noRevocation) RevokedAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

func newSession(t *testing.T) *auth.SessionManager {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte(cookieTestKey))
	m, err := auth.NewSessionManager(cookieTestSecret, "", noRevocation{}, key)
	require.NoError(t, err)
	return m
}

// authUpstream 返回一个按 path 决定状态与 body 的 user-svc 替身。
func authUpstream(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func cookieProxy(t *testing.T, srvURL string) *Proxy {
	t.Helper()
	return newTestProxy(t, ProxyConfig{
		Targets:         restTargets(srvURL),
		UpstreamTimeout: defaultTestTimeout,
		Session:         newSession(t),
	})
}

func postTo(t *testing.T, p *Proxy, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"email":"a@b.c"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:1"
	return serveProxy(t, p, req)
}

func TestProxy_LoginIssuesSSRCookieWithoutChangingBody(t *testing.T) {
	testutil.ObserverLogger(t)
	tok, err := jwtx.GenerateAccessToken("user-login", jwtx.RoleCustomer, 1, cookieTestSecret)
	require.NoError(t, err)
	body := `{"access_token":"` + tok + `","refresh_token":"opaque-refresh","expires_in":900,"must_change_password":false}`
	srv := authUpstream(t, http.StatusOK, body)
	p := cookieProxy(t, srv.URL)

	w := postTo(t, p, "/api/v1/auth/login")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String(), "响应体必须逐字节不变")

	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	c := cookies[0]
	assert.Equal(t, "ssr_session", c.Name)
	assert.Equal(t, "/", c.Path)
	assert.True(t, c.HttpOnly)
	assert.True(t, c.Secure)
	assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
	assert.Positive(t, c.MaxAge)
	assert.NotContains(t, c.Value, "refresh", "cookie 不得携带 refresh token")
}

func TestProxy_RefreshIssuesSSRCookie(t *testing.T) {
	testutil.ObserverLogger(t)
	tok, err := jwtx.GenerateAccessToken("user-refresh", jwtx.RoleSales, 1, cookieTestSecret)
	require.NoError(t, err)
	body := `{"access_token":"` + tok + `","refresh_token":"opaque-refresh","expires_in":900}`
	srv := authUpstream(t, http.StatusOK, body)
	p := cookieProxy(t, srv.URL)

	w := postTo(t, p, "/api/v1/auth/refresh")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String())
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.Equal(t, "ssr_session", cookies[0].Name)
}

func TestProxy_FailedLoginDoesNotIssueCookie(t *testing.T) {
	testutil.ObserverLogger(t)
	body := `{"code":40100,"message":"invalid or expired token","trace_id":""}`
	srv := authUpstream(t, http.StatusUnauthorized, body)
	p := cookieProxy(t, srv.URL)
	w := postTo(t, p, "/api/v1/auth/login")
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, body, w.Body.String())
	assert.Empty(t, w.Result().Cookies(), "仅成功响应才签发")
}

func TestProxy_LogoutAndChangePasswordClearCookie(t *testing.T) {
	testutil.ObserverLogger(t)
	for _, path := range []string{"/api/v1/auth/logout", "/api/v1/auth/change-password"} {
		t.Run(path, func(t *testing.T) {
			srv := authUpstream(t, http.StatusNoContent, "")
			p := cookieProxy(t, srv.URL)
			w := postTo(t, p, path)
			require.Equal(t, http.StatusNoContent, w.Code)
			assert.Empty(t, w.Body.String())
			cookies := w.Result().Cookies()
			require.Len(t, cookies, 1)
			c := cookies[0]
			assert.Equal(t, "ssr_session", c.Name)
			assert.Equal(t, "/", c.Path)
			assert.True(t, c.HttpOnly)
			assert.True(t, c.Secure)
			assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
			assert.Empty(t, c.Value)
			assert.LessOrEqual(t, c.MaxAge, 0, "清除必须立即过期")
		})
	}
}

func TestProxy_OtherEndpointsNeverTouchCookie(t *testing.T) {
	testutil.ObserverLogger(t)
	tok, err := jwtx.GenerateAccessToken("user-other", jwtx.RoleCustomer, 1, cookieTestSecret)
	require.NoError(t, err)
	// 即便 body 里带 access_token 字段，非四个 auth 端点也不得签发或清除 cookie。
	body := `{"access_token":"` + tok + `","order_no":"CT-1"}`
	srv := authUpstream(t, http.StatusOK, body)
	p := cookieProxy(t, srv.URL)
	for _, path := range []string{"/api/v1/orders", "/api/v1/users/me/certificate/reissue", "/api/v1/auth/password-reset"} {
		w := postTo(t, p, path)
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Equal(t, body, w.Body.String(), path)
		assert.Empty(t, w.Result().Cookies(), "%s 不得补 cookie", path)
	}
}

func TestProxy_CookieAndTokensNeverLogged(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	tok, err := jwtx.GenerateAccessToken("user-secret", jwtx.RoleCustomer, 1, cookieTestSecret)
	require.NoError(t, err)
	body := `{"access_token":"` + tok + `","refresh_token":"opaque-refresh"}`
	srv := authUpstream(t, http.StatusOK, body)
	p := cookieProxy(t, srv.URL)
	w := postTo(t, p, "/api/v1/auth/login")
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, w.Result().Cookies(), 1)

	for _, e := range obs.All() {
		line := e.Message
		for _, f := range e.Context {
			line += " " + f.Key + "=" + f.String
		}
		assert.NotContains(t, line, tok, "access token 不得入日志")
		assert.NotContains(t, line, "opaque-refresh", "refresh token 不得入日志")
		assert.NotContains(t, line, "ssr_session=", "cookie 值不得入日志")
		assert.NotContains(t, strings.ToLower(line), "set-cookie")
		assert.NotContains(t, strings.ToLower(line), "authorization")
	}
}