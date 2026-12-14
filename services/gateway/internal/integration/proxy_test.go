package integration

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// closedTargets 把五个下游全部指向同一地址（用于连接失败 / 超时用例）。
func closedTargets(addr string) map[string]string {
	return map[string]string{
		"user-svc": addr, "product-svc": addr, "order-svc": addr,
		"sourcing-svc": addr, "notify-svc": addr,
	}
}

// TestProxy_UpstreamFailures 必测⑥：连不上 50200、上游超时 50400，以及 GW2④ 的写头后截断。
func TestProxy_UpstreamFailures(t *testing.T) {
	t.Run("连接失败 50200", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := l.Addr().String()
		require.NoError(t, l.Close())
		opt := defaultOptions()
		opt.targets = closedTargets("http://" + addr)
		g := newTestGateway(t, opt)
		tok := token(t, "u1", jwtx.RoleCustomer)
		w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok))
		require.Equal(t, http.StatusBadGateway, w.Code)
		assert.JSONEq(t, `{"code":50200,"message":"upstream unavailable","trace_id":""}`, w.Body.String())
		assert.Len(t, g.obs.FilterField(zap.String("action", "proxy_upstream_error")).All(), 1)
	})

	t.Run("上游超时 50400", func(t *testing.T) {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(slow.Close)
		opt := defaultOptions()
		opt.targets = closedTargets(slow.URL)
		g := newTestGateway(t, opt)
		tok := token(t, "u1", jwtx.RoleCustomer)
		w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok))
		require.Equal(t, http.StatusGatewayTimeout, w.Code)
		assert.JSONEq(t, `{"code":50400,"message":"service gateway timeout","trace_id":""}`, w.Body.String())
	})

	t.Run("响应头写出后断开 → 截断且审计", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			// 先读请求再写响应：未读请求就 close 会触发 RST，且响应可能早于客户端登记请求到达
			// （"Unsolicited response received on idle HTTP channel"）——CI 时序下网关先收到
			// RST/乱序响应 → 502 而非 200 截断。读请求确保请求/响应有序并排空接收缓冲（close 走 FIN）。
			if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"ok\":true}"))
		}()

		opt := defaultOptions()
		opt.targets = closedTargets("http://" + listener.Addr().String())
		g := newTestGateway(t, opt)
		tok := token(t, "u1", jwtx.RoleCustomer)
		w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok))
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "100", w.Header().Get("Content-Length"))
		assert.Less(t, w.Body.Len(), 100)
		assert.Equal(t, `{"ok":true}`, w.Body.String(), "保留已写入的截断 body，不改写为错误 envelope")
		assert.NotContains(t, w.Body.String(), `"code":50200`)
		assert.NotContains(t, w.Body.String(), `"code":50400`)
		assert.NotContains(t, w.Body.String(), `"trace_id"`)
		entries := g.obs.FilterField(zap.String("action", "proxy_upstream_error")).All()
		require.Len(t, entries, 1)
		assert.Equal(t, "failed", entries[0].ContextMap()["result"])
		assert.Equal(t, "-", entries[0].ContextMap()["resource"])
		<-done
	})
}

// TestProxy_XFFNormalization 必测⑥：伪造 XFF 不能换桶；受信多段丢弃并 WARN；下游见单 IP。
func TestProxy_XFFNormalization(t *testing.T) {
	opt := defaultOptions()
	opt.ipRPS, opt.ipBurst = 1, 1
	opt.trusted = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	g := newTestGateway(t, opt)

	t.Run("非受信对端伪造 XFF 不换桶", func(t *testing.T) {
		for i := range 3 {
			req := request(http.MethodGet, "/api/v1/products")
			req.RemoteAddr = "203.0.113.9:1000"
			req.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
			req.Header.Set("X-Real-IP", "198.51.100.99")
			w := g.do(t, req)
			if i == 0 {
				require.Equal(t, http.StatusOK, w.Code)
			} else {
				require.Equal(t, http.StatusTooManyRequests, w.Code, "伪造 XFF/X-Real-IP 不得换桶")
			}
		}
	})

	t.Run("受信对端多段 XFF 丢弃并 WARN", func(t *testing.T) {
		req := request(http.MethodGet, "/api/v1/products")
		req.RemoteAddr = "10.0.0.1:1000"
		req.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.2")
		w := g.do(t, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.NotEmpty(t, g.obs.FilterLevelExact(zap.WarnLevel).All())
		var seen string
		for _, c := range g.upstream.recorded() {
			if c.Path == "/api/v1/products" {
				seen = c.XFF
			}
		}
		assert.Equal(t, "10.0.0.1", seen, "下游看到覆盖后的单 IP")
	})

	t.Run("受信对端单段合法 XFF 采信", func(t *testing.T) {
		req := request(http.MethodGet, "/api/v1/products")
		req.RemoteAddr = "10.0.0.1:1000"
		req.Header.Set("X-Forwarded-For", "198.51.100.200")
		require.Equal(t, http.StatusOK, g.do(t, req).Code)
		var seen string
		for _, c := range g.upstream.recorded() {
			if c.Path == "/api/v1/products" {
				seen = c.XFF
			}
		}
		assert.Equal(t, "198.51.100.200", seen)
	})
}

// TestProxy_DownstreamForbiddenPassthrough 必测⑥：非页面表业务路由角色不符由下游 403 原样透传。
func TestProxy_DownstreamForbiddenPassthrough(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	g.upstream.handle("GET /api/v1/coupons/available", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"code":40300,"message":"role not allowed","trace_id":"down"}`)
	})
	tok := token(t, "u1", jwtx.RoleSales) // 该端点要求 customer
	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/coupons/available"), tok))
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.JSONEq(t, `{"code":40300,"message":"role not allowed","trace_id":"down"}`, w.Body.String())
	assert.Empty(t, g.obs.FilterField(zap.String("action", "auth_failed")).All(), "下游 403 不写 gateway 本层审计")
}

// TestM7_PublicRouteRejectionAudit 必测⑦：公开 M7 路由携带非法 Bearer → 401 + 恰一条审计。
func TestM7_PublicRouteRejectionAudit(t *testing.T) {
	g := newTestGateway(t, defaultOptions())

	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/products"), "garbage"))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40100`)
	entries := g.obs.FilterField(zap.String("action", "auth_failed")).All()
	require.Len(t, entries, 1)
	assert.Equal(t, "rejected", entries[0].ContextMap()["result"])
	assert.Equal(t, "-", entries[0].ContextMap()["resource"])
	assert.Equal(t, int64(401), entries[0].ContextMap()["http_status"])

	// 无头匿名请求不写该审计。
	before := len(g.obs.FilterField(zap.String("action", "auth_failed")).All())
	require.Equal(t, http.StatusOK, g.do(t, request(http.MethodGet, "/api/v1/products")).Code)
	assert.Len(t, g.obs.FilterField(zap.String("action", "auth_failed")).All(), before)

	// 下游自返 401 不重复写。
	g.upstream.handle("GET /api/v1/categories", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":40100,"message":"invalid or expired token","trace_id":"d"}`)
	})
	w = g.do(t, request(http.MethodGet, "/api/v1/categories"))
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Len(t, g.obs.FilterField(zap.String("action", "auth_failed")).All(), before)
}

// TestProxy_BodyAndHeaderPassthrough 反代不改写请求体/响应体与上游头。
func TestProxy_BodyAndHeaderPassthrough(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	const respBody = `{"order_no":"CT-9","total_amount":"1234.56"}`
	g.upstream.handle("POST /api/v1/orders", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Upstream", "keep")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, respBody)
	})
	tok := token(t, "u1", jwtx.RoleCustomer)
	req := withBearer(request(http.MethodPost, "/api/v1/orders?x=1"), tok)
	const reqBody = `{"items":[{"sku_id":"k1","qty":10}]}`
	req.Body = io.NopCloser(strings.NewReader(reqBody))
	req.ContentLength = int64(len(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "key-1")
	req.Header.Set("X-User-ID", "attacker")
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, respBody, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "keep", w.Header().Get("X-Upstream"))

	var got upstreamCall
	for _, c := range g.upstream.recorded() {
		if c.Method == http.MethodPost && c.Path == "/api/v1/orders" {
			got = c
		}
	}
	assert.Equal(t, reqBody, got.Body)
	assert.Equal(t, "x=1", got.RawQuery)
	assert.Equal(t, "Bearer "+tok, got.Authorization)
	assert.Equal(t, "u1", got.XUserID, "伪造 X-User-ID 被剥离并注入已验身份")
}

// TestProxy_AuthAndDeadLetterDisambiguation 回归 SC100/SC101：
// 受保护非页面反代与登录路由无 Bearer 一律 401 + auth_failed；非法 dead-letters service 返回 400。
func TestProxy_AuthAndDeadLetterDisambiguation(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	for _, tc := range []struct{ method, path, hx string }{
		{http.MethodPost, "/api/v1/orders", ""},
		{http.MethodGet, "/api/v1/coupons/available", ""},
		{http.MethodGet, "/api/v1/orders", ""},
		{http.MethodGet, "/api/v1/orders", "true"},
	} {
		req := request(tc.method, tc.path)
		if tc.hx != "" {
			req.Header.Set("HX-Request", tc.hx)
		}
		w := g.do(t, req)
		require.Equal(t, http.StatusUnauthorized, w.Code, "%s %s hx=%q", tc.method, tc.path, tc.hx)
		assert.Contains(t, w.Body.String(), "authorization token required")
	}
	assert.Empty(t, g.upstream.recorded(), "未认证请求不得穿透至下游")
	assert.Len(t, g.obs.FilterField(zap.String("action", "auth_failed")).All(), 4)

	sa := token(t, "sa-1", jwtx.RoleSeniorAdmin)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/admin/ops/ca-svc/dead-letters"},
		{http.MethodPost, "/api/v1/admin/ops/ca-svc/dead-letters/evt-1/replay"},
	} {
		w := g.do(t, withBearer(request(tc.method, tc.path), sa))
		require.Equal(t, http.StatusBadRequest, w.Code, "%s %s", tc.method, tc.path)
		assert.Contains(t, w.Body.String(), `"code":40001`)
	}
}
