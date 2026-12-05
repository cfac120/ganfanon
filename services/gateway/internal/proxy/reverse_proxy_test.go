package proxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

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
	assert.Equal(t, ResultFailed, testutil.AuditField(entries[0], "result"))
	assert.Equal(t, "-", testutil.AuditField(entries[0], "resource"))
	assert.Equal(t, "-", testutil.AuditField(entries[0], "user_id"))
	assert.NotContains(t, entries[0].ContextMap(), "error")
}

func TestProxy_UpstreamTimeoutIs504(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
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
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	p := proxyTo(t, srv.URL, 5*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil).WithContext(ctx)
	req.RemoteAddr = "203.0.113.9:1"
	go func() {
		<-entered
		cancel()
	}()
	w := serveProxy(t, p, req)
	assert.Empty(t, w.Body.String(), "客户端取消不得写 502/504 envelope")
	assert.Empty(t, obs.FilterField(zap.String("action", ActionProxyUpstreamError)).All())
}

func TestProxy_HeadersThenUpstreamBreakTruncates(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	addr := rawServer(t, func(conn net.Conn) {
		// 先排空请求：conn.Close() 时接收缓冲若留未读数据，Linux 发 RST 而非 FIN，
		// 反代读到 connection reset by peer → 502（期望 200 + 截断 body）。
		drainRequest(conn)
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
	assert.Equal(t, ResultFailed, testutil.AuditField(entries[0], "result"))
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

// phaseRoundTripper 让上游在传输阶段返回受控错误，不依赖真实网络。
type phaseRoundTripper struct{ err error }

func (rt phaseRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, rt.err
}

// TestProxy_PhaseTimeoutIs502Not504 锁住 GW2 ①：非整体预算驱动的阶段超时
// 属「上游不可达」，不得因 err 实现 net.Error.Timeout() 而升格为 504。
func TestProxy_PhaseTimeoutIs502Not504(t *testing.T) {
	testutil.ObserverLogger(t)
	p := proxyTo(t, "http://127.0.0.1:1", defaultTestTimeout)
	p.rest.httpClient.Transport = phaseRoundTripper{err: phaseTimeoutError{}}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.RemoteAddr = "203.0.113.9:1"
	w := serveProxy(t, p, req)
	require.Equal(t, http.StatusBadGateway, w.Code)
	assert.JSONEq(t, `{"code":50200,"message":"upstream unavailable","trace_id":""}`, w.Body.String())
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

// TestProxy_CashierJSONRejectsUnsafePaymentNo 守住 GR108：路径段在入口收紧，
// ".." / 编码变体 / 超长 / 非法字符一律本地 404，绝不发起跨服务转发。
func TestProxy_CashierJSONRejectsUnsafePaymentNo(t *testing.T) {
	testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	var cap upstreamCapture
	srv := newUpstream(t, http.StatusOK, `{}`, &cap)
	p := proxyTo(t, srv.URL, defaultTestTimeout)
	serve := func(rawPath string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Any("/*path", p.CashierJSON)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, rawPath, nil))
		return w
	}

	for _, tc := range []struct {
		name, path string
	}{
		{"dotdot", "/api/v1/cashier/.."},
		{"encoded-dotdot", "/api/v1/cashier/%2e%2e"},
		{"encoded-slash-traversal", "/api/v1/cashier/PAY%2F..%2F..%2Fadmin%2Fusers"},
		{"oversized", "/api/v1/cashier/" + strings.Repeat("A", maxCashierPaymentNoLen+1)},
		{"illegal-char", "/api/v1/cashier/PAY.20261203"},
		{"empty", "/api/v1/cashier/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cap = upstreamCapture{}
			w := serve(tc.path)
			require.Equal(t, http.StatusNotFound, w.Code)
			assert.Contains(t, w.Body.String(), `"code":40400`)
			assert.Empty(t, cap.path, "非法段不得产生上游请求")
		})
	}

	// 合法 PAY1 单号（21 字符）与既有测试夹具的短单号仍透传。
	for _, no := range []string{"PAY20261203ABCDEFGHIJ", "PAY1"} {
		cap = upstreamCapture{}
		w := serve("/api/v1/cashier/" + no)
		require.Equal(t, http.StatusOK, w.Code, no)
		assert.Equal(t, "/api/v1/payments/"+no, cap.path)
	}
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
