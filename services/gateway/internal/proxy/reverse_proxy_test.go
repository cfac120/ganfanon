package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// serveProxy 用根 catch-all 挂载 Handler，让 ResolveRoute 的优先级判据成为唯一匹配面。
// 不用 NoRoute：gin 的 serveErrorWithStatus 会在 handler 未写响应时补默认 "404 page not found"
// 纯文本体，污染「客户端取消不写响应」的断言。
func serveProxy(t *testing.T, p *Proxy, req *http.Request, pre ...gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Any("/*path", append(pre, p.Handler())...)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// upstreamCapture 记录上游实际收到的请求要素。
type upstreamCapture struct {
	method, path, rawQuery, auth, xUserID, xUserRole, body string
}

func newUpstream(t *testing.T, status int, body string, capture *upstreamCapture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if capture != nil {
			b, _ := io.ReadAll(r.Body)
			*capture = upstreamCapture{
				method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery,
				auth: r.Header.Get("Authorization"), xUserID: r.Header.Get("X-User-ID"),
				xUserRole: r.Header.Get("X-User-Role"), body: string(b),
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Upstream-Marker", "keep-me")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func proxyTo(t *testing.T, srvURL string, timeout time.Duration) *Proxy {
	t.Helper()
	return newTestProxy(t, ProxyConfig{Targets: restTargets(srvURL), UpstreamTimeout: timeout})
}

func TestProxy_PassthroughBytesAndHeaders(t *testing.T) {
	testutil.ObserverLogger(t)
	const body = `{"order_no":"CT-1","total_amount":"1234.56","currency_code":"USD"}`
	var cap upstreamCapture
	srv := newUpstream(t, http.StatusOK, body, &cap)
	p := proxyTo(t, srv.URL, defaultTestTimeout)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders?dry_run=1&page=2", strings.NewReader(`{"items":[{"sku_id":"s1","qty":10}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer terminal-token")
	req.Header.Set("Idempotency-Key", "key-1")
	req.Header.Set("X-User-ID", "attacker")
	req.Header.Set("X-User-Role", jwtx.RoleSeniorAdmin)
	req.RemoteAddr = "203.0.113.9:1234"

	// 身份由真实 M4 写入（此处用已验 claims 的 ctx 注入面，完整链归组件 10）。
	inject := func(c *gin.Context) {
		c.Set(middleware.CtxKeyUserID, "real-user")
		c.Set(middleware.CtxKeyRole, jwtx.RoleCustomer)
		c.Next()
	}
	w := serveProxy(t, p, req, inject)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String(), "响应体必须逐字节一致")
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "keep-me", w.Header().Get("X-Upstream-Marker"))
	assert.Equal(t, http.MethodPost, cap.method)
	assert.Equal(t, "/api/v1/orders", cap.path, "不得改写路径")
	assert.Equal(t, "dry_run=1&page=2", cap.rawQuery, "不得改写 query")
	assert.Equal(t, `{"items":[{"sku_id":"s1","qty":10}]}`, cap.body, "不得做表单→JSON 转换")
	assert.Equal(t, "Bearer terminal-token", cap.auth, "保留原始 Authorization")
	assert.Equal(t, "real-user", cap.xUserID)
	assert.Equal(t, jwtx.RoleCustomer, cap.xUserRole)
}

func TestProxy_DownstreamErrorStatusPassthrough(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	srv := newUpstream(t, http.StatusForbidden, `{"code":40300,"message":"forbidden","trace_id":""}`, nil)
	p := proxyTo(t, srv.URL, defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.JSONEq(t, `{"code":40300,"message":"forbidden","trace_id":""}`, w.Body.String())
	assert.Empty(t, obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All(),
		"下游自返 4xx 不记 proxy_upstream_error")
}

func TestProxy_ConnectionFailureIs502(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	p := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.JSONEq(t, `{"code":50200,"message":"upstream unavailable","trace_id":""}`, w.Body.String())
	entries := obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All()
	require.Len(t, entries, 1)
	assert.Equal(t, ResultFailed, auditString(entries[0], "result"))
	assert.Equal(t, "-", auditString(entries[0], "resource"))
	assert.Equal(t, "-", auditString(entries[0], "user_id"))
}

func TestProxy_UpstreamTimeoutIs504(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	p := proxyTo(t, srv.URL, 80*time.Millisecond)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusGatewayTimeout, w.Code, "502 与 504 不得混用")
	assert.JSONEq(t, `{"code":50400,"message":"service gateway timeout","trace_id":""}`, w.Body.String())
	assert.Len(t, obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All(), 1)
}

func TestProxy_ClientCancelNoResponseNoAudit(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	p := proxyTo(t, srv.URL, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil).WithContext(ctx)
	req.RemoteAddr = "203.0.113.9:1"
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	w := serveProxy(t, p, req)
	assert.Empty(t, w.Body.String(), "客户端取消不得写 502/504 envelope")
	assert.Empty(t, obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All())
}

func TestProxy_HeadersThenUpstreamBreakTruncates(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	addr := rawServer(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 1000\r\nContent-Type: application/json\r\n\r\n{\"partial\":")
		_ = conn.Close()
	})
	p := proxyTo(t, "http://"+addr, defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)

	assert.Equal(t, http.StatusOK, w.Code, "已写出的状态不得被改写")
	assert.Equal(t, `{"partial":`, w.Body.String(), "客户端得到截断响应")
	assert.NotContains(t, w.Body.String(), `"code"`, "不得追加第二份 envelope")
	entries := obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All()
	require.Len(t, entries, 1, "响应头后断开恰一条审计")
	assert.Equal(t, ResultFailed, auditString(entries[0], "result"))
}

func TestProxy_EOFBeforeHeadersIs502(t *testing.T) {
	testutil.ObserverLogger(t)
	addr := rawServer(t, func(conn net.Conn) { _ = conn.Close() })
	p := proxyTo(t, "http://"+addr, defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), `"code":50200`)
}

func TestProxy_UnknownRouteIs404Envelope(t *testing.T) {
	testutil.ObserverLogger(t)
	p := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/not-registered", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.JSONEq(t, `{"code":40400,"message":"not found","trace_id":""}`, w.Body.String())
}

func TestProxy_InvalidDeadLetterServiceIs400(t *testing.T) {
	testutil.ObserverLogger(t)
	p := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/ca-svc/dead-letters", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40001`)
}

func TestProxy_NonGETWithHXRequestStillProxies(t *testing.T) {
	testutil.ObserverLogger(t)
	var cap upstreamCapture
	srv := newUpstream(t, http.StatusOK, `{"ok":true}`, &cap)
	p := proxyTo(t, srv.URL, defaultTestTimeout)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders", strings.NewReader(`{}`))
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, `{"ok":true}`, w.Body.String(), "非 GET 即使带 HX-Request 也恒反代")
	assert.Equal(t, http.MethodPost, cap.method)
}

func TestProxy_ShellPageNonHTMLIs404(t *testing.T) {
	testutil.ObserverLogger(t)
	p := newTestProxy(t, ProxyConfig{})
	for _, path := range []string{"/", "/login", "/register", "/cart", "/supplier"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "application/json")
		req.RemoteAddr = "203.0.113.9:1"
		w := serveProxy(t, p, req)
		assert.Equal(t, http.StatusNotFound, w.Code, path)
		assert.Contains(t, w.Body.String(), `"code":40400`, path)
	}
}

// TestProxy_CashierJSONForwardsToOR19 收银台页 JSON 表示：路径映射到 order-svc 的 OR19 取数端点，
// 状态码与 body 原样透传（含归属拒绝的 404），query 与 Authorization 照常携带、客户端 X-User-* 仍被剥离。
func TestProxy_CashierJSONForwardsToOR19(t *testing.T) {
	testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	const body = `{"payment_no":"PAY1","status":"PENDING","payment_type":"DEPOSIT","amount":"100.00","currency_code":"CNY","expire_at":"2026-01-01T00:00:00Z","pay_token":"pt","order_id":"o1"}`
	serve := func(p *Proxy, req *http.Request) *httptest.ResponseRecorder {
		r := gin.New()
		r.GET("/api/v1/cashier/:payment_no", p.CashierJSON)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	var cap upstreamCapture
	srv := newUpstream(t, http.StatusOK, body, &cap)
	p := proxyTo(t, srv.URL, defaultTestTimeout)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1?x=1", nil)
	req.Header.Set("Authorization", "Bearer terminal-token")
	req.Header.Set("X-User-ID", "attacker")
	req.RemoteAddr = "203.0.113.9:1"
	w := serve(p, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String(), "body 原样透传")
	assert.Equal(t, http.MethodGet, cap.method)
	assert.Equal(t, "/api/v1/payments/PAY1", cap.path, "映射到 OR19 取数端点")
	assert.Equal(t, "x=1", cap.rawQuery, "query 原样保留")
	assert.Equal(t, "Bearer terminal-token", cap.auth)
	assert.Empty(t, cap.xUserID, "无已验身份时客户端 X-User-* 被剥离")

	missing := newUpstream(t, http.StatusNotFound, body, &cap)
	w = serve(proxyTo(t, missing.URL, defaultTestTimeout), httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY404", nil))
	require.Equal(t, http.StatusNotFound, w.Code, "下游状态码原样透传")
	assert.Equal(t, body, w.Body.String())
	assert.Equal(t, "/api/v1/payments/PAY404", cap.path)

	// 上游连不通 → 502 标准 envelope（GW2 ①）。
	down := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	w = serve(down, httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1", nil))
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.Contains(t, w.Body.String(), `"code":50200`)
}

// TestProxy_ForwardSkipsNegotiation Forward 不做内容协商：页面表路径即便带 HX-Request / Accept: text/html
// 也直接反代（GW12③，该端无 HTML 表示时的 JSON 出口）；非业务目标一律 404 envelope。
func TestProxy_ForwardSkipsNegotiation(t *testing.T) {
	testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	const body = `{"items":[],"total":0}`
	var cap upstreamCapture
	srv := newUpstream(t, http.StatusOK, body, &cap)
	p := proxyTo(t, srv.URL, defaultTestTimeout)

	route, ok := ResolveRoute(http.MethodGet, "/api/v1/products")
	require.True(t, ok)
	r := gin.New()
	r.GET("/api/v1/products", func(c *gin.Context) { p.Forward(c, route) })

	req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "203.0.113.9:1"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, body, w.Body.String())
	assert.Equal(t, "/api/v1/products", cap.path)

	for _, target := range []string{"", TargetGateway} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
		p.Forward(c, Route{Target: target})
		assert.Equal(t, http.StatusNotFound, w.Code, "target=%q", target)
		assert.Contains(t, w.Body.String(), `"code":40400`, target)
	}
}

func TestProxy_PageHTMLNegotiationHandsOffLocally(t *testing.T) {
	testutil.ObserverLogger(t)
	p := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	tests := []struct {
		name       string
		path       string
		hx         string
		accept     string
		wantHTML   bool
		wantPart   bool
	}{
		{name: "完整导航", path: "/api/v1/products", accept: "text/html", wantHTML: true},
		{name: "HTMX partial", path: "/api/v1/products", hx: "true", wantHTML: true, wantPart: true},
		{name: "JSON 协商反代", path: "/api/v1/products", accept: "application/json"},
		{name: "非页面表路径即便 Accept HTML 也反代", path: "/api/v1/categories", accept: "text/html"},
		{name: "非页面表路径带 HX-Request 也反代", path: "/api/v1/categories", hx: "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.RemoteAddr = "203.0.113.9:1"
			if tt.hx != "" {
				req.Header.Set("HX-Request", tt.hx)
			}
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			var localCalled, gotHTML, gotPartial bool
			w := serveProxyLocal(t, p, req, func(c *gin.Context) {
				localCalled = true
				gotHTML = CtxWantsHTML(c)
				gotPartial = CtxIsPartial(c)
				r, ok := CtxRoute(c)
				require.True(t, ok)
				assert.NotEmpty(t, r.Pattern)
				c.Status(http.StatusOK)
			})
			assert.Equal(t, tt.wantHTML, localCalled, "本地/反代分流")
			if tt.wantHTML {
				require.Equal(t, http.StatusOK, w.Code)
				assert.True(t, gotHTML)
				assert.Equal(t, tt.wantPart, gotPartial)
				return
			}
			require.Equal(t, http.StatusBadGateway, w.Code, "未交本地即走上游（此处上游已关闭）")
		})
	}
}

// auditString 取审计字段值的字符串形态（http_status 为 int，统一转字符串便于逐项断言）。
func auditString(e observer.LoggedEntry, key string) string {
	for _, f := range e.Context {
		if f.Key != key {
			continue
		}
		switch f.Type {
		case zapcore.StringType:
			return f.String
		case zapcore.Int64Type, zapcore.Int32Type, zapcore.Int16Type, zapcore.Int8Type:
			return strconv.FormatInt(f.Integer, 10)
		default:
			return ""
		}
	}
	return ""
}

// serveProxyLocal 在 Handler 之后挂本地分派器占位，用于区分「交本地」与「反代」。
func serveProxyLocal(t *testing.T, p *Proxy, req *http.Request, local gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Any("/*path", p.Handler(), local)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}
// gateFor 复现 cmd 的门禁挂载判据（GW16①）：仅 Page==true 或 Target==gateway 的路由
// 在 gateway 过 RequireRole，其余反代业务路由不挂。
func gateFor(route Route) (gin.HandlerFunc, gin.HandlerFunc) {
	if !route.Page && route.Target != TargetGateway {
		return nil, nil
	}
	return auth.AuditRoles(route.Roles...)
}

// TestProxy_RoleGateScope 守住 GW16①：非页面表业务路由角色不符由下游判定并审计，
// gateway 不拦截、不写本层 403 审计；页面表路径与自有端点角色不符在 gateway 得 403 并审计。
func TestProxy_RoleGateScope(t *testing.T) {
	tok, err := jwtx.GenerateAccessToken("user-scope", jwtx.RoleCustomer, 1, cookieTestSecret)
	require.NoError(t, err)
	deps := auth.NewBearerDeps(cookieTestSecret, "", noRevocation{})

	t.Run("非页面表业务路由原样反代不拦", func(t *testing.T) {
		obs := testutil.ObserverLogger(t)
		var upstreamCalled bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstreamCalled = true
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"code":40300,"message":"forbidden","trace_id":""}`)
		}))
		t.Cleanup(srv.Close)
		p := proxyTo(t, srv.URL, defaultTestTimeout)

		route, ok := ResolveRoute(http.MethodGet, "/api/v1/coupons/available")
		require.True(t, ok)
		gate, markPassed := gateFor(route)
		require.Nil(t, gate, "非页面表业务路由不得挂 gateway 门禁")

		req := httptest.NewRequest(http.MethodGet, "/api/v1/coupons/available", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.RemoteAddr = "203.0.113.9:1"
		chain := []gin.HandlerFunc{deps.Required}
		if gate != nil {
			chain = append(chain, gate, markPassed)
		}
		w := serveProxy(t, p, req, chain...)
		require.Equal(t, http.StatusForbidden, w.Code)
		assert.True(t, upstreamCalled, "必须原样反代交下游判定")
		assert.JSONEq(t, `{"code":40300,"message":"forbidden","trace_id":""}`, w.Body.String())
		assert.Empty(t, obs.FilterField(zap.String("action", "auth_failed")).All(),
			"下游 403 不得写 gateway 本层审计")
	})

	for _, path := range []string{"/api/v1/admin/employees", "/api/v1/dashboard"} {
		t.Run("页面表或自有端点_"+path, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			var upstreamCalled bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				upstreamCalled = true
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)
			p := proxyTo(t, srv.URL, defaultTestTimeout)

			route, ok := ResolveRoute(http.MethodGet, path)
			require.True(t, ok)
			gate, markPassed := gateFor(route)
			require.NotNil(t, gate, "页面表路径与自有端点必须挂门禁")

			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			req.RemoteAddr = "203.0.113.9:1"
			var rejected bool
			w := serveProxy(t, p, req, deps.Required,
				func(c *gin.Context) { c.Next(); rejected = auth.RoleRejected(c) },
				gate, markPassed)
			require.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, w.Body.String(), `"code":40300`)
			assert.False(t, upstreamCalled, "本层拒绝后不得反代")
			assert.True(t, rejected, "RoleRejected 只识别本层 M5 拒绝")
			entries := obs.FilterField(zap.String("action", "auth_failed")).All()
			require.Len(t, entries, 1)
			assert.Equal(t, "403", auditString(entries[0], "http_status"))
		})
	}
}
