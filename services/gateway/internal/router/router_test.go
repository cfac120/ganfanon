package router

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/services/gateway/internal/webrender"
	"github.com/cfac120/ganfanon/web"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const testSecret = "0123456789abcdef0123456789abcdef"

type nopRevocation struct{}

func (nopRevocation) RevokedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }

// routerFixture 用真实组件装配业务路由，上游指向 httptest 替身。
type routerFixture struct {
	router *gin.Engine
	deps   Deps

	mu   sync.Mutex
	hits []string // 上游实际收到的 "METHOD path"
}

// upstreamHits 返回上游至今收到的请求快照。
func (f *routerFixture) upstreamHits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.hits...)
}

func newRouterFixture(t *testing.T, ipRPS, ipBurst int, roleRPS map[string]int, corsOrigins ...string) *routerFixture {
	t.Helper()
	testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)

	f := &routerFixture{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 上游必须先读完请求体再响应，否则响应会早于 body 计数上限到达。
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.hits = append(f.hits, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/products/slow" {
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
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
	for _, svc := range proxy.RESTServices {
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
		CORSOrigins: corsOrigins,
	})
	require.NoError(t, err)

	d := Deps{
		Proxy: p, Session: session, Bearer: auth.NewBearerDeps(testSecret, "", store),
		IPOnly: ipOnly, RoleOnly: roleOnly, Aggregator: agg,
		Audit: auditlog.NewHandler(auditlog.NewService(es), 2*time.Second),
		REST:  rest, Templates: web.FS, Timeout: 2 * time.Second,
	}
	f.router, f.deps = BuildBusinessRouter(d, nil), d
	return f
}

func (f *routerFixture) do(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.RemoteAddr == "" {
		req.RemoteAddr = "203.0.113.9:1"
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func tok(t *testing.T, role string) string {
	t.Helper()
	s, err := jwtx.GenerateAccessToken("u1", role, 1, testSecret)
	require.NoError(t, err)
	return s
}

func TestPublicSSRNavigationUsesSessionCookie(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	cookie, err := f.deps.Session.Issue(t.Context(), tok(t, jwtx.RoleCustomer))
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.AddCookie(cookie)
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="header-user"`)
	assert.Contains(t, w.Body.String(), "张三")
	assert.Contains(t, f.upstreamHits(), "GET /api/v1/users/me")
}

// TestBusinessChain_OrderAndExemptions 断言链顺序、豁免面与探针隔离。
func TestBusinessChain_OrderAndExemptions(t *testing.T) {
	f := newRouterFixture(t, 1, 1, map[string]int{jwtx.RoleCustomer: 1000})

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

func TestBusinessChain_DocsUseIPLimit(t *testing.T) {
	f := newRouterFixture(t, 1, 1, nil)
	f.deps.DocsEnabled = true
	f.deps.DocsHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	f.router = BuildBusinessRouter(f.deps, nil)

	for i, path := range []string{"/api/docs", "/api/docs/openapi.json"} {
		for attempt := 0; attempt < 2; attempt++ {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.RemoteAddr = "198.51.100." + string(rune('1'+i)) + ":1"
			w := f.do(t, req)
			if attempt == 0 {
				require.Equal(t, http.StatusOK, w.Code, path)
				continue
			}
			require.Equal(t, http.StatusTooManyRequests, w.Code, path)
			assert.Equal(t, "1", w.Header().Get("Retry-After"))
			assert.Contains(t, w.Body.String(), `"code":42900`)
		}
	}
}

// TestBusinessChain_PreflightBeforeAuth 预检在 IP 限流后、鉴权前本地终结 204。
func TestBusinessChain_PreflightBeforeAuth(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/orders", nil)
	req.Header.Set("Origin", "https://app.example.com")
	// 空配置仍终结预检，但不下发 CORS 头。
	w := f.do(t, req)
	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

// TestBusinessChain_UnreadHasNoRoleLimiter 轮询组不挂 roleOnly。
func TestBusinessChain_UnreadHasNoRoleLimiter(t *testing.T) {
	f2 := newRouterFixtureWithRoleBurst(t, 1000, 2000, map[string]int{jwtx.RoleCustomer: 1}, map[string]int{jwtx.RoleCustomer: 1})
	tk := tok(t, jwtx.RoleCustomer)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	require.Equal(t, http.StatusOK, f2.do(t, req).Code)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	require.Equal(t, http.StatusTooManyRequests, f2.do(t, req).Code)

	for _, p := range ratelimit.PollingPaths {
		for range 4 {
			req = httptest.NewRequest(http.MethodGet, p, nil)
			req.Header.Set("Authorization", "Bearer "+tk)
			require.Equal(t, http.StatusOK, f2.do(t, req).Code, p)
		}
	}
}

func newRouterFixtureWithRoleBurst(t *testing.T, ipRPS, ipBurst int, roleRPS, roleBurst map[string]int) *routerFixture {
	t.Helper()
	f := newRouterFixture(t, ipRPS, ipBurst, roleRPS)
	ipOnly, roleOnly, err := ratelimit.NewPair(t.Context(), ratelimit.Options{
		IPRPS: ipRPS, IPBurst: ipBurst, RoleRPS: roleRPS, RoleBurst: roleBurst,
	})
	require.NoError(t, err)
	f.deps.IPOnly, f.deps.RoleOnly = ipOnly, roleOnly
	f.router = BuildBusinessRouter(f.deps, nil)
	return f
}

// TestFullNavigationRoleErrors 只转换本层 M5 403；HTMX 与下游 403 原样。
func TestFullNavigationRoleErrors(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	tk := tok(t, jwtx.RoleCustomer)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/employees", nil)
	req.Header.Set("Authorization", "Bearer "+tk)
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html", "403 错误页 Content-Type 必须为 text/html")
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
	f := newRouterFixture(t, 1000, 2000, nil)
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
	f := newRouterFixture(t, 1000, 2000, nil)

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
	f := newRouterFixture(t, 1000, 2000, nil)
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

// TestBodyLimit_ChainWrapping 已知长度与 chunked 两种 >1MB 均 413 空 body、零审计。
func TestBodyLimit_ChainWrapping(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	f := newRouterFixture(t, 1000, 2000, nil)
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

func TestBodyLimit_CORSAndHTTPMetrics(t *testing.T) {
	const origin = "https://app.example.com"
	f := newRouterFixture(t, 1000, 2000, nil, origin)
	middleware.HTTPRequestDurationSeconds.Reset()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders", nil)
	req.Header.Set("Origin", origin)
	req.ContentLength = (1 << 20) + 1
	w := f.do(t, req)
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"))

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	found := false
	for _, mf := range families {
		if mf.GetName() != "http_request_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			labels := map[string]string{}
			for _, lp := range m.GetLabel() {
				labels[lp.GetName()] = lp.GetValue()
			}
			if labels["method"] == http.MethodPost && labels["path"] == "/api/v1/orders" && labels["status"] == "413" {
				found = true
			}
		}
	}
	assert.True(t, found, "413 必须产生规范路由模板的 HTTP 指标")
}

func TestSSRBodyReadTimeoutUses50400(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/products/slow", nil)
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "50400")
	assert.NotContains(t, w.Body.String(), "50000")
}

func TestAdminViewToDTOIncludesStatsFields(t *testing.T) {
	view := dashboard.AdminView{
		Cards:    dashboard.CardSet{Order: []byte(`{"total_orders":"12","by_region":[{"region_id":1}]}`)},
		Degraded: map[string]bool{"payment": true},
	}
	dto := AdminViewToDTO(view)
	require.Len(t, dto.Cards, 5)
	require.Len(t, dto.Cards[0].Fields, 2)
	assert.Equal(t, webrender.DashboardField{Label: "by_region", Value: `[{"region_id":1}]`}, dto.Cards[0].Fields[0])
	assert.Equal(t, webrender.DashboardField{Label: "total_orders", Value: "12"}, dto.Cards[0].Fields[1])
	assert.Empty(t, dto.Cards[3].Fields)

	var rendered strings.Builder
	err := webrender.RenderPage(t.Context(), &rendered, webrender.PageContext{
		Templates: web.FS, AccessToken: "token", Role: jwtx.RoleSales,
		CurrentUser: &webrender.CurrentUserPageData{}, Dashboard: dto,
		Pattern: "/api/v1/dashboard",
	})
	require.NoError(t, err)
	assert.Contains(t, rendered.String(), "total_orders")
	assert.Contains(t, rendered.String(), ">12</dd>")
}

// TestRouteRegistration_Complete 路由表与 §九 一致（契约测试在 proxy 包，此处断言组合根未漏注册豁免面）。
func TestRouteRegistration_Complete(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	registered := map[string]bool{}
	for _, ri := range f.router.Routes() {
		registered[ri.Method+" "+ri.Path] = true
	}
	for _, want := range []string{
		"GET /static/vendor/*filepath", "GET /static/app/*filepath", "GET /metrics",
		"GET /api/v1/notifications/unread-count", "GET /api/v1/conversations/unread-count",
	} {
		assert.True(t, registered[want], "组合根未注册 %s", want)
	}
	assert.Len(t, proxy.AllRoutes(), 121)
}

// TestBusinessChain_SC100ToSC103Regressions 锁定 SC100–SC103 组合根回归：
// 受保护路由未认证 401 + 禁 SSR cookie 越权；非法 dead-letters service 400；
// HTTPMetrics 对已命中路由记录规范模板、未命中落 "-"；renderPage 显式 text/html。
func TestBusinessChain_SC100ToSC103Regressions(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)
	obs := testutil.ObserverLogger(t)
	cookie, err := f.deps.Session.Issue(t.Context(), tok(t, jwtx.RoleCustomer))
	require.NoError(t, err)

	// SC100：受保护非页面 API / 登录页 JSON / 登录页 HTMX 仅带 SSR cookie 均必须 401 且零穿透。
	for _, tc := range []struct{ method, path, hx string }{
		{http.MethodPost, "/api/v1/orders", ""},
		{http.MethodPost, "/api/v1/auth/logout", ""},
		{http.MethodGet, "/api/v1/coupons/available", ""},
		{http.MethodGet, "/api/v1/orders", ""},
		{http.MethodGet, "/api/v1/orders", "true"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.AddCookie(cookie)
		if tc.hx != "" {
			req.Header.Set("HX-Request", tc.hx)
		}
		w := f.do(t, req)
		require.Equal(t, http.StatusUnauthorized, w.Code, "%s %s hx=%q", tc.method, tc.path, tc.hx)
		assert.Contains(t, w.Body.String(), "authorization token required")
	}
	assert.Empty(t, f.upstreamHits())
	assert.Len(t, obs.FilterField(zap.String("action", "auth_failed")).All(), 5)

	// SC101：非法 dead-letters {service} 返回 400 ErrInvalidParam。
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/ca-svc/dead-letters", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleSeniorAdmin))
	w := f.do(t, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40001`)

	// SC102：已命中业务路由记录路由模板，未命中路由落 "-"。
	middleware.HTTPRequestDurationSeconds.Reset()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/orders/ord-123", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleCustomer))
	require.Equal(t, http.StatusOK, f.do(t, req).Code)
	require.Equal(t, http.StatusNotFound, f.do(t, httptest.NewRequest(http.MethodGet, "/api/v1/nope/999", nil)).Code)

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	seenPaths := map[string]bool{}
	for _, mf := range families {
		if mf.GetName() != "http_request_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "path" {
					seenPaths[lp.GetValue()] = true
				}
			}
		}
	}
	assert.True(t, seenPaths["/api/v1/orders/:id"], "已命中路由应记录模板 path，got %v", seenPaths)
	assert.True(t, seenPaths["-"], "未命中路由应落 -，got %v", seenPaths)

	// SC103：SSR HTML / partial 显式返回 text/html; charset=utf-8。
	req = httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.Header.Set("HX-Request", "true")
	w = f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
}

// TestBuildRoleGates 门禁只为「页面表路径或 gateway 自有端点」且 Roles 非空的路由预建：
// 非页面业务路由由下游判定、Roles 为空的公 / 登录路由不得用空允许集（GW16①）。
func TestBuildRoleGates(t *testing.T) {
	gates := buildRoleGates(proxy.AllRoutes())
	cases := []struct {
		name, method, pattern string
		wantGate              bool
	}{
		{"页面表 + 角色枚举", http.MethodGet, "/api/v1/admin/employees", true},
		{"自有端点 + 角色枚举", http.MethodGet, "/api/v1/dashboard", true},
		{"页面表 + 登录", http.MethodGet, "/api/v1/orders", false},
		{"页面表 + 公开", http.MethodGet, "/login", false},
		{"自有端点 + 登录", http.MethodGet, "/admin", false},
		{"非页面业务路由 + 角色枚举", http.MethodPost, "/api/v1/admin/certificates/{cert_id}/revoke", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route, ok := proxy.ResolveRoute(tc.method, tc.pattern)
			require.True(t, ok, tc.pattern)
			_, has := gates[routeGateKey{method: route.Method, pattern: route.Pattern}]
			assert.Equal(t, tc.wantGate, has)
		})
	}

	// 全表不变量：键集合恰等于上述判据，且每个门禁的两个 handler 均非空。
	want := map[routeGateKey]bool{}
	for _, route := range proxy.AllRoutes() {
		if (route.Page || route.Target == proxy.TargetGateway) && len(route.Roles) > 0 {
			want[routeGateKey{method: route.Method, pattern: route.Pattern}] = true
		}
	}
	assert.Len(t, gates, len(want))
	for key := range want {
		pair, has := gates[key]
		require.True(t, has, "%s %s", key.method, key.pattern)
		assert.NotNil(t, pair.gate)
		assert.NotNil(t, pair.markPassed)
	}
}

// TestAdminOpsPage_DeadLettersFollowRouteTable 运维页的死信服务清单由组合根从路由表注入
// （webrender 不持有拓扑，GW14 / ST3）：路由表登记的每个 REST 下游各拉一次死信。
func TestAdminOpsPage_DeadLettersFollowRouteTable(t *testing.T) {
	f := newRouterFixture(t, 1000, 2000, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/saga-compensations", nil)
	req.Header.Set("Authorization", "Bearer "+tok(t, jwtx.RoleSeniorAdmin))
	req.Header.Set("Accept", "text/html")
	w := f.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)

	hits := f.upstreamHits()
	for _, svc := range proxy.RESTServices {
		assert.Contains(t, hits, "GET /api/v1/admin/ops/"+svc+"/dead-letters", svc)
	}
}
