package main

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/web"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "0123456789abcdef0123456789abcdef"

type nopRevocation struct{}

func (nopRevocation) RevokedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }

// cmdFixture 用真实组件装配业务路由，上游指向 httptest 替身。
type cmdFixture struct {
	router   *gin.Engine
	upstream *httptest.Server
	deps     routeDeps

	mu   sync.Mutex
	hits []string // 上游实际收到的 "METHOD path"
}

// upstreamHits 返回上游至今收到的请求快照。
func (f *cmdFixture) upstreamHits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.hits...)
}

func newCmdFixture(t *testing.T, ipRPS, ipBurst int, roleRPS map[string]int) *cmdFixture {
	t.Helper()
	testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)

	f := &cmdFixture{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 上游必须先读完请求体再响应，否则响应会早于 body 计数上限到达。
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.hits = append(f.hits, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/users/me" {
			_, _ = io.WriteString(w, `{"user_id":"u1","name":"张三","role":"customer","region_id":1,"must_change_password":false}`)
			return
		}
		if r.URL.Path == "/api/v1/categories" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/payments/") {
			// OR19 收银台取数字段集（§9.3）。
			_, _ = io.WriteString(w, `{"payment_no":"PAY1","status":"PENDING","payment_type":"DEPOSIT","amount":"100.00","currency_code":"CNY","expire_at":"2026-01-01T00:00:00Z","pay_token":"pt","order_id":"o1"}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[],"total":0,"page":1,"page_size":20}`)
	}))
	t.Cleanup(up.Close)

	targets := map[string]string{}
	for _, svc := range restServices {
		targets[svc] = up.URL
	}
	rest, err := proxy.NewRESTClient(targets)
	require.NoError(t, err)
	stats, err := dashboard.NewStatsClients(map[dashboard.StatsService]string{
		dashboard.StatsOrder: "127.0.0.1:18083", dashboard.StatsUser: "127.0.0.1:18081",
		dashboard.StatsProduct: "127.0.0.1:18082", dashboard.StatsPayment: "127.0.0.1:18085",
		dashboard.StatsSourcing: "127.0.0.1:18084",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = stats.Close() })
	agg, err := dashboard.NewAggregator(stats, rest)
	require.NoError(t, err)

	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0"})
	t.Cleanup(func() { _ = rdb.Close() })
	store := nopRevocation{}
	session, err := auth.NewSessionManager(testSecret, "", store, base64.StdEncoding.EncodeToString([]byte(testSecret)))
	require.NoError(t, err)

	ipOnly, roleOnly, err := ratelimit.NewPair(t.Context(), ratelimit.Options{IPRPS: ipRPS, IPBurst: ipBurst, RoleRPS: roleRPS})
	require.NoError(t, err)

	es, err := auditlog.NewESSearchClient("http://127.0.0.1:1", "")
	require.NoError(t, err)
	p, err := proxy.NewProxy(proxy.ProxyConfig{
		Targets: targets, UpstreamTimeout: 2 * time.Second, Session: session, S3Origin: "https://s3.example.com",
	})
	require.NoError(t, err)

	d := routeDeps{
		Proxy: p, Session: session, Bearer: auth.NewBearerDeps(testSecret, "", store),
		IPOnly: ipOnly, RoleOnly: roleOnly, Aggregator: agg,
		Audit: auditlog.NewHandler(auditlog.NewService(es), 2*time.Second),
		REST:  rest, Templates: web.FS, Timeout: 2 * time.Second,
	}
	f.router, f.upstream, f.deps = buildBusinessRouter(d, nil), up, d
	return f
}

func (f *cmdFixture) do(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.RemoteAddr == "" {
		req.RemoteAddr = "203.0.113.9:1"
	}
	w := httptest.NewRecorder()
	proxy.BodyLimit(f.router).ServeHTTP(w, req)
	return w
}

func tok(t *testing.T, role string) string {
	t.Helper()
	s, err := jwtx.GenerateAccessToken("u1", role, 1, testSecret)
	require.NoError(t, err)
	return s
}

// TestAdminRouter_ReadyGateWiring 断言 admin 实际 handler 经 ReadyGate 包装且 ReadyHandler 空调用。
func TestAdminRouter_ReadyGateWiring(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	h := proxy.ReadyGate(&down, proxy.NewAdminRouter())
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}
	require.Equal(t, http.StatusOK, get("/ready").Code)
	require.Equal(t, http.StatusOK, get("/health").Code)
	down.Store(true)
	w := get("/ready")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, w.Body.String())
	require.Equal(t, http.StatusOK, get("/health").Code)
}

// TestBusinessChain_OrderAndExemptions 断言链顺序、豁免面与探针隔离。
func TestBusinessChain_OrderAndExemptions(t *testing.T) {
	f := newCmdFixture(t, 1, 1, map[string]int{jwtx.RoleCustomer: 1000})

	// 静态与 metrics 高频不进桶。
	for range 20 {
		require.Equal(t, http.StatusOK, f.do(t, httptest.NewRequest(http.MethodGet, "/static/vendor/htmx.min.js", nil)).Code)
		require.Equal(t, http.StatusOK, f.do(t, httptest.NewRequest(http.MethodGet, "/metrics", nil)).Code)
	}
	// 业务探针 404（换源 IP 避开 burst=1）。
	for i, p := range []string{"/health", "/ready"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "198.51.100." + string(rune('1'+i)) + ":1"
		require.Equal(t, http.StatusNotFound, f.do(t, req).Code)
	}
	// HTML 页面带完整安全头。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "198.51.100.9:1"
	w := f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
}

// TestBusinessChain_PreflightBeforeAuth 预检在 IP 限流后、鉴权前本地终结 204。
func TestBusinessChain_PreflightBeforeAuth(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/orders", nil)
	req.Header.Set("Origin", "https://app.example.com")
	// CORS 未配置 → 不终结、不下发；配置后才 204。此处验证未配置时不产生 CORS 头。
	w := f.do(t, req)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

// TestBusinessChain_UnreadHasNoRoleLimiter 轮询组不挂 roleOnly。
func TestBusinessChain_UnreadHasNoRoleLimiter(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, map[string]int{jwtx.RoleCustomer: 1})
	// 重建以应用 burst=1 的角色配额。
	f2 := newCmdFixtureWithRoleBurst(t, 1000, 2000, map[string]int{jwtx.RoleCustomer: 1}, map[string]int{jwtx.RoleCustomer: 1})
	_ = f
	tk := tok(t, jwtx.RoleCustomer)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	require.Equal(t, http.StatusOK, f2.do(t, req).Code)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	require.Equal(t, http.StatusTooManyRequests, f2.do(t, req).Code)

	for _, p := range pollingPaths {
		for range 4 {
			req = httptest.NewRequest(http.MethodGet, p, nil)
			req.Header.Set("Authorization", "Bearer "+tk)
			require.Equal(t, http.StatusOK, f2.do(t, req).Code, p)
		}
	}
}

func newCmdFixtureWithRoleBurst(t *testing.T, ipRPS, ipBurst int, roleRPS, roleBurst map[string]int) *cmdFixture {
	t.Helper()
	f := newCmdFixture(t, ipRPS, ipBurst, roleRPS)
	ipOnly, roleOnly, err := ratelimit.NewPair(t.Context(), ratelimit.Options{
		IPRPS: ipRPS, IPBurst: ipBurst, RoleRPS: roleRPS, RoleBurst: roleBurst,
	})
	require.NoError(t, err)
	f.deps.IPOnly, f.deps.RoleOnly = ipOnly, roleOnly
	f.router = buildBusinessRouter(f.deps, nil)
	return f
}

// TestFullNavigationRoleErrors 只转换本层 M5 403；HTMX 与下游 403 原样。
func TestFullNavigationRoleErrors(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)
	tk := tok(t, jwtx.RoleCustomer)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/employees", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="error-page"`)
	assert.Contains(t, w.Body.String(), "40300")
	assert.NotEmpty(t, w.Header().Get("Content-Security-Policy"))

	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/employees", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("HX-Request", "true")
	w = f.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)
	assert.NotContains(t, w.Body.String(), "<!DOCTYPE html>")
}

// TestCashierPage_JSONIsOR19PassThrough 收银台页 JSON 协商直接返回 OR19 取数字段集（不包 HTML），
// 取数落点为 order-svc GET /api/v1/payments/{payment_no}；HTML 协商仍走 SSR；门禁仍为 C。
func TestCashierPage_JSONIsOR19PassThrough(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)
	tk := tok(t, jwtx.RoleCustomer)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "application/json")
	w := f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
	assert.JSONEq(t, `{"payment_no":"PAY1","status":"PENDING","payment_type":"DEPOSIT","amount":"100.00","currency_code":"CNY","expire_at":"2026-01-01T00:00:00Z","pay_token":"pt","order_id":"o1"}`, w.Body.String())
	assert.Contains(t, f.upstreamHits(), "GET /api/v1/payments/PAY1")
	assert.NotContains(t, f.upstreamHits(), "GET /api/v1/cashier/PAY1", "页面路径不得原样打到下游")

	req = httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "text/html")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="cashier"`, "HTML 协商仍走 SSR")

	req = httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleSupplier))
	req.Header.Set("Accept", "application/json")
	w = f.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)

	req = httptest.NewRequest(http.MethodGet, "/api/v1/cashier/PAY1", nil)
	req.Header.Set("Accept", "application/json")
	w = f.do(t, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40100`)
}

// TestShellPages_NonHTMLIs404 外壳页没有 JSON 表示：未命中 HTML 协商（含无 Accept 的裸 GET）
// 一律 404 envelope 且零取数；受保护的 /supplier 先经 GW9（匿名 401）与角色门禁（非 SUP 403）。
func TestShellPages_NonHTMLIs404(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)

	for _, path := range []string{"/", "/login", "/register", "/cart"} {
		for _, accept := range []string{"application/json", ""} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if accept != "" {
				req.Header.Set("Accept", accept)
			}
			w := f.do(t, req)
			require.Equal(t, http.StatusNotFound, w.Code, "%s accept=%q", path, accept)
			assert.Contains(t, w.Body.String(), `"code":40400`, "%s accept=%q", path, accept)
			assert.NotContains(t, w.Body.String(), "<!DOCTYPE html>", path)
		}
	}
	assert.Empty(t, f.upstreamHits(), "外壳页 404 不触发任何取数")

	req := httptest.NewRequest(http.MethodGet, "/supplier", nil)
	req.Header.Set("Accept", "application/json")
	w := f.do(t, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40100`)

	req = httptest.NewRequest(http.MethodGet, "/supplier", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleCustomer))
	req.Header.Set("Accept", "application/json")
	w = f.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)

	req = httptest.NewRequest(http.MethodGet, "/supplier", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleSupplier))
	req.Header.Set("Accept", "application/json")
	w = f.do(t, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40400`)

	// HTML 协商照常渲染：SUP 的 /supplier 与匿名首页均 200。
	req = httptest.NewRequest(http.MethodGet, "/supplier", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleSupplier))
	req.Header.Set("Accept", "text/html")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "<!DOCTYPE html>")

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "<!DOCTYPE html>")
}

// TestUnregisteredPortalPage_FallsBackToContract （端, 路径）不在页面总览内时不渲染 HTML：
// 业务路径反代 JSON、gateway 自有外壳页 404 envelope，均不再是 500；
// 已登记组合照常渲染，匿名受保护页仍是登录引导占位（零取数）。
func TestUnregisteredPortalPage_FallsBackToContract(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)
	tk := tok(t, jwtx.RoleAdmin) // admin 端未登记 /api/v1/products 与 /

	for _, tc := range []struct{ name, hx, accept string }{
		{"完整导航", "", "text/html"},
		{"HTMX partial", "true", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
		req.Header.Set("Authorization", "Bearer "+tk)
		if tc.hx != "" {
			req.Header.Set("HX-Request", tc.hx)
		}
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		w := f.do(t, req)
		require.Equal(t, http.StatusOK, w.Code, tc.name)
		assert.Contains(t, w.Header().Get("Content-Type"), "application/json", tc.name)
		assert.NotContains(t, w.Body.String(), "<!DOCTYPE html>", tc.name)
	}
	assert.Contains(t, f.upstreamHits(), "GET /api/v1/products")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40400`)

	// 已登记的（端, 路径）照常渲染 HTML。
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "text/html")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "<!DOCTYPE html>")

	// 匿名完整导航受保护业务页：仍为登录引导占位（不取数、不跳转）。
	before := len(f.upstreamHits())
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/customers", nil)
	req.Header.Set("Accept", "text/html")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="login-required"`)
	assert.Len(t, f.upstreamHits(), before, "占位零取数")
}

// TestBodyLimit_CmdWrapping 已知长度与 chunked 两种 >1MB 均 413 空 body、零审计。
func TestBodyLimit_CmdWrapping(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	f := newCmdFixture(t, 1000, 2000, nil)
	big := strings.Repeat("a", (1<<20)+1)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders", nil)
	req.ContentLength = int64(len(big))
	w := f.do(t, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Empty(t, w.Body.String())

	// chunked 需由 handler 实际读取 body 才触发计数上限，故走公开反代路由。
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(big))
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	w = f.do(t, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Empty(t, w.Body.String())

	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(strings.Repeat("a", 1<<20)))
	req.ContentLength = 1 << 20
	w = f.do(t, req)
	assert.NotEqual(t, http.StatusRequestEntityTooLarge, w.Code)

	assert.Empty(t, obs.FilterMessage("audit").All())
	assert.Empty(t, obs.FilterMessage("audit_failure").All())
}

// TestRouteRegistration_Complete 路由表与 §九 一致（契约测试在 proxy 包，此处断言 cmd 未漏注册豁免面）。
func TestRouteRegistration_Complete(t *testing.T) {
	f := newCmdFixture(t, 1000, 2000, nil)
	registered := map[string]bool{}
	for _, ri := range f.router.Routes() {
		registered[ri.Method+" "+ri.Path] = true
	}
	for _, want := range []string{
		"GET /static/vendor/*filepath", "GET /static/app/*filepath", "GET /metrics",
		"GET /api/v1/notifications/unread-count", "GET /api/v1/conversations/unread-count",
	} {
		assert.True(t, registered[want], "cmd 未注册 %s", want)
	}
	assert.Len(t, proxy.RegisterRoutes(), 121)
}

// TestShutdown_Order 关停六步顺序：ready 先失败 → 在途排空 → root ctx cancel → 连接关闭。
func TestShutdown_Order(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	var mu sync.Mutex
	var events []string
	record := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }

	var inflight atomic.Int32
	entered := make(chan struct{})
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		time.Sleep(120 * time.Millisecond)
		inflight.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(business.Close)
	admin := httptest.NewServer(proxy.ReadyGate(&down, proxy.NewAdminRouter()))
	t.Cleanup(admin.Close)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		resp, err := http.Get(business.URL + "/x")
		if err == nil {
			_ = resp.Body.Close()
			record("inflight-done")
		}
	}()
	<-entered // 确保请求已在途，再触发关停
	go func() {
		done <- drainAndClose(rootCtx, rootCancel, business.Config, admin.Config, &down, 3*time.Second,
			func() { record("stats") }, func() { record("redis") },
			func() { record("tracer") }, func() { record("meter") })
	}()

	require.NoError(t, <-done)
	assert.True(t, down.Load(), "① 先置 shuttingDown")
	assert.Equal(t, int32(1), inflight.Load(), "② 在途请求完成")
	assert.Error(t, rootCtx.Err(), "③ 排空后 cancel 根 ctx")

	mu.Lock()
	defer mu.Unlock()
	idx := map[string]int{}
	for i, e := range events {
		idx[e] = i
	}
	require.Contains(t, idx, "inflight-done")
	require.Contains(t, idx, "stats")
	assert.Less(t, idx["inflight-done"], idx["stats"], "④ 连接在排空后关闭")
	assert.Less(t, idx["stats"], idx["redis"])
	assert.Less(t, idx["redis"], idx["tracer"])
	assert.Less(t, idx["tracer"], idx["meter"])
}

// TestShutdown_GraceTimeoutForcesClose 短 grace 触发强制退出分支（非零语义）。
func TestShutdown_GraceTimeoutForcesClose(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	block := make(chan struct{})
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() { close(block); business.Close() })
	admin := httptest.NewServer(proxy.NewAdminRouter())
	t.Cleanup(admin.Close)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	req, _ := http.NewRequest(http.MethodGet, business.URL+"/x", nil)
	go func() { _, _ = http.DefaultClient.Do(req) }()
	time.Sleep(30 * time.Millisecond)

	err := drainAndClose(rootCtx, rootCancel, business.Config, admin.Config, &down, 50*time.Millisecond,
		func() {}, func() {}, nil, nil)
	require.Error(t, err, "超时必须返回错误供非零退出")
	assert.Contains(t, err.Error(), "优雅关停超时")
}
