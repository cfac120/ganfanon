package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func serveEngine(t *testing.T, r http.Handler, method, path, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteAddr
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAdminRouter_OnlyProbes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := NewAdminRouter()

	w := serveEngine(t, r, http.MethodGet, "/health", "10.0.0.1:1")
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())

	// ReadyHandler() 空调用：无 Redis / ES checker 仍 200，且不回依赖错误文本。
	w = serveEngine(t, r, http.MethodGet, "/ready", "10.0.0.1:1")
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "redis")
	assert.NotContains(t, w.Body.String(), "elastic")

	for _, p := range []string{"/metrics", "/", "/api/v1/products", "/api/v1/dashboard", "/login"} {
		w = serveEngine(t, r, http.MethodGet, p, "10.0.0.1:1")
		assert.Equal(t, http.StatusNotFound, w.Code, "admin 端口不得注册 %s", p)
	}
}

func TestReadyGate_ShutdownMakesReady503EmptyBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var shuttingDown atomic.Bool
	admin := ReadyGate(&shuttingDown, NewAdminRouter())

	w := serveEngine(t, admin, http.MethodGet, "/ready", "10.0.0.1:1")
	require.Equal(t, http.StatusOK, w.Code)

	shuttingDown.Store(true)

	w = serveEngine(t, admin, http.MethodGet, "/ready", "10.0.0.1:1")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, w.Body.String(), "关停后 ready 必须是 503 空 body，不得带依赖错误文本")

	w = serveEngine(t, admin, http.MethodGet, "/health", "10.0.0.1:1")
	require.Equal(t, http.StatusOK, w.Code, "liveness 始终 200，避免重启风暴")
}

func TestReadyGate_NilFlagDelegates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	admin := ReadyGate(nil, NewAdminRouter())
	w := serveEngine(t, admin, http.MethodGet, "/ready", "10.0.0.1:1")
	assert.Equal(t, http.StatusOK, w.Code)
}

// businessEngine 复现 cmd 的业务端口装配：探针不注册，metrics 独立豁免 Group。
func businessEngine(t *testing.T, cidrs []netip.Prefix) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	p := newTestProxy(t, ProxyConfig{TrustedCIDRs: cidrs})
	r := gin.New()
	r.Use(middleware.HTTPMetrics(), gin.Recovery(), p.NormalizeClientIP())
	metrics := r.Group("/metrics")
	metrics.GET("", gin.WrapH(NewBusinessMetricsHandler()))
	r.NoRoute(p.Handler())
	return r
}

func TestBusinessPort_ProbesNotRegistered(t *testing.T) {
	testutil.ObserverLogger(t)
	r := businessEngine(t, nil)
	for _, path := range []string{"/health", "/ready"} {
		w := serveEngine(t, r, http.MethodGet, path, "203.0.113.9:1")
		assert.Equal(t, http.StatusNotFound, w.Code, "业务端口禁止注册 %s", path)
	}
}

func TestBusinessPort_MetricsDirectAllowedTrustedProxyRejected(t *testing.T) {
	testutil.ObserverLogger(t)
	cidrs := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	r := businessEngine(t, cidrs)

	w := serveEngine(t, r, http.MethodGet, "/metrics", "203.0.113.9:1")
	require.Equal(t, http.StatusOK, w.Code, "直连（Prometheus / kubelet）可达")
	assert.Contains(t, w.Header().Get("Content-Type"), "text/plain")
	assert.Contains(t, w.Body.String(), "go_goroutines")

	w = serveEngine(t, r, http.MethodGet, "/metrics", "10.0.0.1:1")
	require.Equal(t, http.StatusNotFound, w.Code, "受信 Ingress 转入一律 404")
	assert.JSONEq(t, `{"code":40400,"message":"not found","trace_id":""}`, w.Body.String())
}

func TestBusinessPort_MetricsNoRateLimitOrAuth(t *testing.T) {
	testutil.ObserverLogger(t)
	r := businessEngine(t, nil)
	for range 60 {
		w := serveEngine(t, r, http.MethodGet, "/metrics", "203.0.113.9:1")
		require.Equal(t, http.StatusOK, w.Code, "metrics 豁免 IP 限流与鉴权")
	}
}

func TestMetrics_PathLabelBounded(t *testing.T) {
	testutil.ObserverLogger(t)
	middleware.HTTPRequestDurationSeconds.Reset()
	r := businessEngine(t, nil)
	// 带真实 ID / 付款单号的未命中路径不得形成无界标签。
	for _, id := range []string{"o1", "o2", "PAY-9", "PAY-10"} {
		serveEngine(t, r, http.MethodGet, "/api/v1/unknown/"+id, "203.0.113.9:1")
	}
	assert.Equal(t, 1, promtest.CollectAndCount(middleware.HTTPRequestDurationSeconds),
		"四个不同 ID 只形成一个时间序列，标签基数有界")
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var found bool
	for _, mf := range families {
		if mf.GetName() != "http_request_duration_seconds" {
			continue
		}
		found = true
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "path" {
					assert.Equal(t, "-", lp.GetValue(), "未命中路由 path 必须是 -")
				}
			}
		}
	}
	assert.True(t, found, "指标未被采集")
}

func TestObservability_SSRPageViewWritesNoAudit(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	r := businessEngine(t, nil)
	for _, path := range []string{"/", "/login", "/api/v1/products", "/api/v1/orders"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.9:1"
		req.Header.Set("Accept", "text/html") // 完整导航 → 本地 SSR，不触上游
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	assert.Empty(t, obs.FilterMessage("audit").All(), "普通 SSR 页面访问严禁写审计")
	assert.Empty(t, obs.FilterMessage("audit_failure").All())
}

// newTestAuthDeps 构造真实 M4 装配（fake 吊销检查器）。
func newTestAuthDeps(t *testing.T) auth.BearerDeps {
	t.Helper()
	return auth.NewBearerDeps(cookieTestSecret, "", noRevocation{})
}

func TestObservability_OnlyRegisteredGatewayActions(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	deps := newTestAuthDeps(t)
	p := proxyTo(t, "http://"+closedLocalAddr(t), defaultTestTimeout)
	ip, err := middleware.RateLimitMiddleware(t.Context(), middleware.WithIPLimit(1, 2))
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.NoRoute(auth.AuditBearer(deps.Required), ip, p.Handler())

	fire := func(remoteAddr, authorization string) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
		req.RemoteAddr = remoteAddr
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		r.ServeHTTP(httptest.NewRecorder(), req)
	}

	// ① 认证拒绝：非法 Bearer 三次 → auth_failed
	for range 3 {
		fire("203.0.113.9:1", "Bearer garbage")
	}
	// ② 限流 + ③ 反代上游失败：有效 token 同 IP 四次（burst=2）
	tok, err := jwtx.GenerateAccessToken("user-obs", jwtx.RoleCustomer, 1, cookieTestSecret)
	require.NoError(t, err)
	for range 4 {
		fire("203.0.113.9:2", "Bearer "+tok)
	}

	allowed := map[string]struct{}{
		"auth_failed": {}, "ratelimit_exceeded": {}, "proxy_upstream_error": {},
		"audit_query": {}, "stats_fallback": {},
	}
	entries := append(obs.FilterMessage("audit").All(), obs.FilterMessage("audit_failure").All()...)
	require.NotEmpty(t, entries)
	seen := map[string]int{}
	for _, e := range entries {
		action, _ := e.ContextMap()["action"].(string)
		_, ok := allowed[action]
		assert.True(t, ok, "未登记的 gateway 审计 action: %s", action)
		seen[action]++
		resource, _ := e.ContextMap()["resource"].(string)
		assert.Equal(t, "-", resource, "五类 resource 恒 -")
		uid, _ := e.ContextMap()["user_id"].(string)
		assert.NotEmpty(t, uid, "user_id 不得留空")
		assert.NotContains(t, strings.ToLower(e.Message), "bearer")
	}
	assert.Equal(t, 3, seen["auth_failed"])
	assert.Equal(t, 2, seen["ratelimit_exceeded"])
	assert.Equal(t, 2, seen["proxy_upstream_error"])
}
