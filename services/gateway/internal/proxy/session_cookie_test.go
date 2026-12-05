package proxy

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newSession(t *testing.T) *auth.SessionManager {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte(cookieTestKey))
	m, err := auth.NewSessionManager(cookieTestSecret, "", noRevocation{}, key)
	require.NoError(t, err)
	return m
}

// authUpstream 返回一个按 path 决定状态与 body 的 user-svc 替身。
//
// **handler 必须读完请求体**（2026-12-05 实测修 flaky）：`postTo` 发的 POST 带 body，而本替身原先
// 忽略请求（`func(w, _ *http.Request)`）→ 连接关闭时接收缓冲仍有未读数据 → Linux 发 **RST** 而非
// FIN，客户端（反代）正在读的 1 MiB 响应被丢弃，报
// `read tcp ...: read: connection reset by peer` → `applySessionCookie` 的 `io.ReadAll` 返回 error
// → ReverseProxy 写 502，使 `TestProxy_AuthResponseOverLimitPreservesBody` 的「恰好上限」与
// 「超限且仍有剩余流」随机失败（CI -race 下稳定复现，本地偶发通过）。
// 同源防护已有先例：`rest_client_test.go` 的 `testRESTClientEOFAfterHeaders` 注释
// 「接收缓冲留有未读数据时 Close 会发 RST，可能丢弃已写出的响应头」。
func authUpstream(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 排空请求体：避免关闭连接时因未读数据发 RST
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

	t.Run("改密 400 失败不清除 cookie", func(t *testing.T) {
		srv := authUpstream(t, http.StatusBadRequest, `{"code":40001,"message":"invalid old password","trace_id":""}`)
		p := cookieProxy(t, srv.URL)
		w := postTo(t, p, "/api/v1/auth/change-password")
		require.Equal(t, http.StatusBadRequest, w.Code)
		assert.Empty(t, w.Result().Cookies(), "改密失败未吊销会话，不得清除 ssr_session cookie")
	})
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

func TestProxy_LoginIssueFailureLogsWarnAndPreservesBody(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	const body = `{"access_token":"not-a-valid-jwt","refresh_token":"opaque"}`
	srv := authUpstream(t, http.StatusOK, body)
	p := cookieProxy(t, srv.URL)

	w := postTo(t, p, "/api/v1/auth/login")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String(), "cookie 签发失败不得改写上游成功响应")
	assert.Empty(t, w.Result().Cookies())
	warns := obs.FilterMessage("proxy: issue SSR cookie failed").All()
	require.Len(t, warns, 1)
	assert.NotContains(t, warns[0].Message, "not-a-valid-jwt")
}

// TestProxy_AuthResponseOverLimitPreservesBody 覆盖 applySessionCookie 的缓冲上限分支：
// 恰好 1MiB 走正常路径；+1 与「超限且上游仍有剩余流」走 MultiReader 拼接并跳过签发。
func TestProxy_AuthResponseOverLimitPreservesBody(t *testing.T) {
	for _, tc := range []struct {
		name     string
		size     int
		wantWarn bool
	}{
		{"恰好上限", maxAuthResponseBytes, false},
		{"上限加一", maxAuthResponseBytes + 1, true},
		{"超限且仍有剩余流", maxAuthResponseBytes + 4096, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			body := strings.Repeat("x", tc.size)
			srv := authUpstream(t, http.StatusOK, body)
			p := cookieProxy(t, srv.URL)

			w := postTo(t, p, "/api/v1/auth/login")
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, body, w.Body.String(), "响应体必须逐字节不变")
			assert.Len(t, w.Body.String(), tc.size, "长度与上游一致（上游 chunked 时无 Content-Length 头）")
			assert.Empty(t, w.Result().Cookies(), "超限跳过 cookie 签发；恰好上限时 body 非 JSON 亦不签发")
			warns := obs.FilterMessage("proxy: auth response body exceeds cookie inspection limit").All()
			if tc.wantWarn {
				assert.Len(t, warns, 1)
			} else {
				assert.Empty(t, warns)
			}
		})
	}
}
