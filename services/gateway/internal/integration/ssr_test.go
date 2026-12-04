package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// loginCookie 走真实 login 反代取得 SSR cookie。
func loginCookie(t *testing.T, g *gateway, userID, role string) *http.Cookie {
	t.Helper()
	tok := token(t, userID, role)
	g.upstream.handle("POST /api/v1/auth/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"` + tok + `","refresh_token":"opaque","expires_in":900}`))
	})
	w := g.do(t, request(http.MethodPost, "/api/v1/auth/login"))
	require.Equal(t, http.StatusOK, w.Code)
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	return cookies[0]
}

func withCookie(req *http.Request, c *http.Cookie) *http.Request {
	req.AddCookie(c)
	return req
}

// TestSSRRevocation 必测⑩：cookie 签出后写吊销时刻，HTMX/JSON 401、导航只显登录占位且零取数。
func TestSSRRevocation(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	cookie := loginCookie(t, g, "user-revoke", jwtx.RoleCustomer)

	// 吊销前受保护页可访问。
	req := withCookie(request(http.MethodGet, "/api/v1/orders"), cookie)
	req.Header.Set("Accept", "text/html")
	require.Equal(t, http.StatusOK, g.do(t, req).Code)

	// iat <= revoked_at → 命中吊销。
	require.NoError(t, g.miniredis.Set("user:revoked_at:user-revoke", time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)))

	req = withCookie(request(http.MethodGet, "/api/v1/orders"), cookie)
	req.Header.Set("HX-Request", "true")
	w := g.do(t, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40100`)

	before := len(g.upstream.recorded())
	req = withCookie(request(http.MethodGet, "/api/v1/orders"), cookie)
	req.Header.Set("Accept", "text/html")
	w = g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="login-required"`, "受保护导航只显登录占位、不跳转")
	assert.Len(t, g.upstream.recorded(), before, "零取数")
	assert.Empty(t, g.obs.FilterMessage("audit").All(), "普通 SSR 页面访问无审计")
}

// TestSSRCookieIdentityAndCurrentUser 必测⑪：仅凭 cookie 驱动 roleOnly/M5，三端 base 收到 U23 字段。
func TestSSRCookieIdentityAndCurrentUser(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	cookie := loginCookie(t, g, "u1", jwtx.RoleCustomer)

	req := withCookie(request(http.MethodGet, "/api/v1/orders"), cookie)
	req.Header.Set("Accept", "text/html")
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "张三", "base Header 收到 U23 name")
	assert.Contains(t, w.Body.String(), "请先修改初始密码", "must_change_password 驱动 AD1")

	var meCalls int
	for _, c := range g.upstream.recorded() {
		if c.Path == "/api/v1/users/me" {
			meCalls++
		}
	}
	assert.Equal(t, 1, meCalls, "每请求恰一次公共 CurrentUser")

	// 账号安全页复用同一对象，不重调。
	g2 := newTestGateway(t, defaultOptions())
	cookie2 := loginCookie(t, g2, "u1", jwtx.RoleCustomer)
	req = withCookie(request(http.MethodGet, "/api/v1/users/me"), cookie2)
	req.Header.Set("Accept", "text/html")
	w = g2.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "c1", "证书字段到达模板")
	meCalls = 0
	for _, c := range g2.upstream.recorded() {
		if c.Path == "/api/v1/users/me" {
			meCalls++
		}
	}
	assert.Equal(t, 1, meCalls)
}

// TestFullNavigationRoleRejection 必测⑫：本层 M5 403 → HTML 错误页（仍 403 + 安全头 + 一条审计）；
// HTMX 保持 JSON envelope；下游 403 不被改写。
func TestFullNavigationRoleRejection(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	cookie := loginCookie(t, g, "u1", jwtx.RoleCustomer)

	req := withCookie(request(http.MethodGet, "/api/v1/admin/employees"), cookie)
	req.Header.Set("Accept", "text/html")
	w := g.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html", "完整导航 403 错误页必须为 text/html（配合 nosniff）")
	assert.Contains(t, w.Body.String(), `data-testid="error-page"`)
	assert.Contains(t, w.Body.String(), "40300")
	assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	entries := g.obs.FilterField(zap.String("action", "auth_failed")).All()
	require.Len(t, entries, 1)
	assert.Equal(t, int64(403), entries[0].ContextMap()["http_status"])

	// GC55：HTMX 局部请求走 Authorization，仅带 cookie 不参与鉴权 → 401。
	req = withCookie(request(http.MethodGet, "/api/v1/admin/employees"), cookie)
	req.Header.Set("HX-Request", "true")
	w = g.do(t, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40100`)

	// HTMX 携带 Bearer 同请求保持标准 403 JSON envelope。
	req = withBearer(request(http.MethodGet, "/api/v1/admin/employees"), token(t, "u1", jwtx.RoleCustomer))
	req.Header.Set("HX-Request", "true")
	w = g.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)
	assert.NotContains(t, w.Body.String(), "<!DOCTYPE html>")
}

// TestOutputSafety 必测⑭：攻击 description 被净化、正文保留；合同原文逐字节一致。
func TestOutputSafety(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	const attack = `<p>正文保留</p><script>alert(1)</script><img src="javascript:alert(2)" onerror="evil()" style="x" class="c"><a href="https://ok.example/p">链接</a>`
	g.upstream.json("GET /api/v1/products/p1", `{"product_id":"p1","name":"碗","description":`+jsonQuote(attack)+`,"skus":[]}`)

	req := request(http.MethodGet, "/api/v1/products/p1")
	req.Header.Set("Accept", "text/html")
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "正文保留")
	desc := body[strings.Index(body, `data-testid="description"`):]
	desc = desc[:strings.Index(desc, "</div>")]
	assert.Contains(t, desc, "<p>正文保留</p>", "净化后正文以 HTML 保留，不二次转义")
	assert.NotContains(t, desc, "<script")
	assert.NotContains(t, desc, "alert(")
	assert.NotContains(t, desc, "onerror")
	assert.NotContains(t, desc, "javascript:")
	assert.NotContains(t, desc, "style=")
	assert.Contains(t, desc, `rel="noopener noreferrer nofollow"`)

	const contract = `<!DOCTYPE html><html><body><script>var frozen=1;</script><p>合同 &amp; 条款</p></body></html>`
	g.upstream.json("GET /api/v1/orders/o1/contract", `{"html":`+jsonQuote(contract)+`}`)
	tok := token(t, "u1", jwtx.RoleCustomer)
	req = withBearer(request(http.MethodGet, "/api/v1/orders/o1/contract"), tok)
	req.Header.Set("Accept", "text/html")
	w = g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, contract, w.Body.String(), "合同原文逐字节一致，不过滤不套 base")
}

func jsonQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// TestCookieLifecycle 必测⑯：login/refresh body 不变并 Set-Cookie；logout/change-password 清除。
func TestCookieLifecycle(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	tok := token(t, "u1", jwtx.RoleCustomer)
	loginBody := `{"access_token":"` + tok + `","refresh_token":"opaque-refresh","expires_in":900,"must_change_password":false}`
	g.upstream.handle("POST /api/v1/auth/login", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(loginBody))
	})
	w := g.do(t, request(http.MethodPost, "/api/v1/auth/login"))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, loginBody, w.Body.String(), "body 逐字节不变")
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	c := cookies[0]
	assert.Equal(t, "ssr_session", c.Name)
	assert.Equal(t, "/", c.Path)
	assert.True(t, c.HttpOnly)
	assert.True(t, c.Secure)
	assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
	assert.Positive(t, c.MaxAge)
	assert.NotContains(t, c.Value, "opaque-refresh")

	for _, path := range []string{"/api/v1/auth/logout", "/api/v1/auth/change-password"} {
		g.upstream.handle("POST "+path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		// 受保护写端点仅凭 SSR cookie 不得放行（GC55 / GW1）。
		wCookie := g.do(t, withCookie(request(http.MethodPost, path), c))
		require.Equal(t, http.StatusUnauthorized, wCookie.Code, "%s 不得由 SSR cookie 鉴权", path)

		w := g.do(t, withBearer(request(http.MethodPost, path), tok))
		require.Equal(t, http.StatusNoContent, w.Code)
		cs := w.Result().Cookies()
		require.Len(t, cs, 1, path)
		assert.Equal(t, "ssr_session", cs[0].Name)
		assert.Empty(t, cs[0].Value)
		assert.LessOrEqual(t, cs[0].MaxAge, 0)
		assert.True(t, cs[0].HttpOnly)
		assert.True(t, cs[0].Secure)
	}

	// 无效 cookie：公开页匿名、HTMX 401。
	bad := &http.Cookie{Name: auth.CookieName, Value: "tampered.value"}
	req := withCookie(request(http.MethodGet, "/api/v1/products"), bad)
	req.Header.Set("Accept", "text/html")
	require.Equal(t, http.StatusOK, g.do(t, req).Code)
	req = withCookie(request(http.MethodGet, "/api/v1/orders"), bad)
	req.Header.Set("HX-Request", "true")
	require.Equal(t, http.StatusUnauthorized, g.do(t, req).Code)
}
