// Package integration 承载 gateway 的进程内端到端必测集合（plan 组件 10）。
//
// 拓扑：真实 jwtx → 真实 pkg/middleware（M3/M4/M5）→ 真实 gateway 路由装配；
// 上游用 httptest.Server，gRPC 用 bufconn + 真实 grpcx 标准 server 链，
// Redis 用 miniredis，ES 用 fake HTTP handler。无 -tags=integration，随 go test ./... 执行。
package integration

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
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
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
)

const (
	jwtSecret  = "0123456789abcdef0123456789abcdef"
	jwtPrev    = "fedcba9876543210fedcba9876543210"
	cookieKey  = "0123456789abcdef0123456789abcdef"
	upstreamTO = 2 * time.Second
)

// gateway 是一次装配好的被测实例与其边界替身。
type gateway struct {
	business http.Handler
	admin    http.Handler

	redis      *redis.Client
	miniredis  interface{ Set(string, string) error }
	session    *auth.SessionManager
	bearer     auth.BearerDeps
	aggregator *dashboard.Aggregator
	audit      *auditlog.Service
	rest       *proxy.RESTClient
	stats      *dashboard.StatsClients
	proxy      *proxy.Proxy
	obs        *observer.ObservedLogs

	upstream   *upstreamMux
	es         *esFake
	shutdown   atomic.Bool
	ipRPS      int
	ipBurst    int
	roleRPS    map[string]int
	roleBurst  map[string]int
	trusted    []netip.Prefix
	cors       []string
	docsEnabled bool
}

type options struct {
	ipRPS, ipBurst int
	roleRPS        map[string]int
	roleBurst      map[string]int
	trusted        []netip.Prefix
	cors           []string
	docsEnabled    bool
	openapiPath    string
	targets        map[string]string
	statsDialer    grpc.DialOption
	statsTargets   map[dashboard.StatsService]string
}

func defaultOptions() options {
	return options{
		ipRPS: 1000, ipBurst: 2000,
		roleRPS: map[string]int{
			jwtx.RoleCustomer: 1000, jwtx.RoleSupplier: 1000, jwtx.RoleSales: 1000,
			jwtx.RoleInspector: 1000, jwtx.RoleAdmin: 1000, jwtx.RoleSeniorAdmin: 1000,
		},
	}
}

// newTestGateway 组装真实路由与 fake 边界。所有中间件均为生产实现，
// 只有下游（REST/gRPC/Redis/ES）是替身。
func newTestGateway(t *testing.T, opt options) *gateway {
	t.Helper()
	obs := testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)

	mr := newMiniRedis(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	revocation := auth.NewRedisRevocation(rdb)

	session, err := auth.NewSessionManager(jwtSecret, jwtPrev, revocation, base64.StdEncoding.EncodeToString([]byte(cookieKey)))
	require.NoError(t, err)

	up := newUpstreamMux(t)
	restTargets := opt.targets
	if restTargets == nil {
		restTargets = map[string]string{
			"user-svc": up.server.URL, "product-svc": up.server.URL, "order-svc": up.server.URL,
			"sourcing-svc": up.server.URL, "notify-svc": up.server.URL,
		}
	}
	rest, err := proxy.NewRESTClient(restTargets)
	require.NoError(t, err)

	// 五条长连接恒装配（grpc.NewClient 惰性建连，不调用 Stats 的用例不会发起连接）。
	targets := opt.statsTargets
	if targets == nil {
		targets = map[dashboard.StatsService]string{
			dashboard.StatsOrder: "127.0.0.1:18083", dashboard.StatsUser: "127.0.0.1:18081",
			dashboard.StatsProduct: "127.0.0.1:18082", dashboard.StatsPayment: "127.0.0.1:18085",
			dashboard.StatsSourcing: "127.0.0.1:18084",
		}
	}
	var extra []grpc.DialOption
	if opt.statsDialer != nil {
		extra = append(extra, opt.statsDialer)
	}
	stats, err := dashboard.NewStatsClients(targets, extra...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stats.Close() })
	agg, err := dashboard.NewAggregator(stats, rest)
	require.NoError(t, err)

	es := newESFake(t)
	auditSvc := auditlog.NewService(es.client(t))

	p, err := proxy.NewProxy(proxy.ProxyConfig{
		Targets:         restTargets,
		UpstreamTimeout: upstreamTO,
		TrustedCIDRs:    opt.trusted,
		CORSOrigins:     opt.cors,
		S3Origin:        "https://s3.example.com",
		Session:         session,
	})
	require.NoError(t, err)

	ipOnly, roleOnly, err := ratelimit.NewPair(t.Context(), ratelimit.Options{
		IPRPS: opt.ipRPS, IPBurst: opt.ipBurst, RoleRPS: opt.roleRPS, RoleBurst: opt.roleBurst,
	})
	require.NoError(t, err)

	deps := auth.NewBearerDeps(jwtSecret, jwtPrev, revocation)
	g := &gateway{
		redis: rdb, miniredis: mr, session: session, bearer: deps, aggregator: agg, audit: auditSvc,
		rest: rest, stats: stats, proxy: p, upstream: up, es: es,
		ipRPS: opt.ipRPS, ipBurst: opt.ipBurst, roleRPS: opt.roleRPS, roleBurst: opt.roleBurst,
		trusted: opt.trusted, cors: opt.cors, docsEnabled: opt.docsEnabled, obs: obs,
	}

	auditHandler := auditlog.NewHandler(auditSvc, upstreamTO)
	chain := []gin.HandlerFunc{
		middleware.HTTPMetrics(), gin.Recovery(), p.NormalizeClientIP(),
		p.CORSHeaders(), p.SecurityHeaders(), ipOnly, p.CORS(),
	}

	r := gin.New()
	// 豁免面：静态资源与 metrics 独立 Group，不进任何桶、不鉴权。
	r.GET("/static/vendor/*filepath", gin.WrapH(proxy.NewStaticHandler(web.FS, "/static/vendor")))
	r.GET("/static/app/*filepath", gin.WrapH(proxy.NewStaticHandler(web.FS, "/static/app")))
	metricsChain := append([]gin.HandlerFunc{}, middleware.HTTPMetrics(), p.NormalizeClientIP())
	r.GET("/metrics", append(metricsChain, gin.WrapH(proxy.NewBusinessMetricsHandler()))...)
	if opt.docsEnabled {
		docs, derr := proxy.NewDocsHandler(opt.openapiPath)
		require.NoError(t, derr)
		// /api/docs 是 HTML 表示，必须带完整 CSP 与安全头（GC49）。
		docsChain := append(append([]gin.HandlerFunc{}, metricsChain...), p.SecurityHeaders())
		r.GET("/api/docs", append(docsChain, gin.WrapH(docs))...)
		r.GET("/api/docs/openapi.json", append(docsChain, gin.WrapH(docs))...)
	}

	// 轮询豁免组：IP 限流与认证照常，不挂 roleOnly（GW3c / FE4）。
	polling := r.Group("", chain...)
	polling.GET("/api/v1/notifications/unread-count", auth.AuditBearer(deps.Required), g.proxyHandler())
	polling.GET("/api/v1/conversations/unread-count", auth.AuditBearer(deps.Required), g.proxyHandler())

	// 业务链：认证 → 角色限流 → 门禁 → 终端。
	full := append(append([]gin.HandlerFunc{}, chain...), g.authMiddleware(deps), roleOnly)
	r.NoRoute(append(full, g.dispatch(auditHandler))...)

	g.business = proxy.BodyLimit(r)
	g.admin = proxy.ReadyGate(&g.shutdown, proxy.NewAdminRouter())
	return g
}

// authMiddleware 按请求形态选择 Bearer 或 SSR cookie 通道（GW1 / GC55）。
func (g *gateway) authMiddleware(deps auth.BearerDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok {
			c.Next()
			return
		}
		if !route.RequireAuth {
			// 公开路由：M7 可选身份（携带 token 必须验签通过）。
			auth.AuditBearer(deps.Optional)(c)
			return
		}
		if c.GetHeader("Authorization") != "" {
			auth.AuditBearer(g.bearer.Required)(c)
			return
		}
		// 完整导航走 SSR cookie；失败/匿名不在此写 401，由 dispatch 按 GW9 分流。
		bearer, _, err := g.session.AuthenticateGin(c)
		if err == nil && bearer != "" {
			c.Request.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.Next()
	}
}

// proxyHandler 是轮询组的终端：直接反代。
func (g *gateway) proxyHandler() gin.HandlerFunc { return g.proxy.Handler() }

// dispatch 是业务链终端：角色门禁 + 本地/反代分流 + SSR 渲染。
func (g *gateway) dispatch(auditHandler *auditlog.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok {
			g.proxy.Handler()(c) // 未命中 → 404 envelope
			return
		}
		c.Set("gateway_route", route)

		// docs 关闭时两路径均 404，且不读取/注册文档（GC45 / P8）。
		if !g.docsEnabled && (route.Pattern == "/api/docs" || route.Pattern == "/api/docs/openapi.json") {
			e := apperr.ErrNotFound
			abortJSON(c, &e)
			return
		}

		// 探针只注册在 admin 端口：业务端口一律 404（GW17）。
		if route.Pattern == "/health" || route.Pattern == "/ready" {
			e := apperr.ErrNotFound
			abortJSON(c, &e)
			return
		}

		// GW9：受保护路由无有效身份 → JSON/HTMX 401（不是角色 403）；完整导航 HTML 走登录占位。
		if route.RequireAuth && middleware.CtxUserID(c) == "" && len(route.Roles) > 0 &&
			(route.Page || route.Target == proxy.TargetGateway) && !isFullNavHTML(c, route) {
			auth.AuditBearer(g.bearer.Required)(c)
			return
		}

		// GW16①：只有页面表路径与 gateway 自有端点在本层过 M5。
		// Roles 为空表示「登录」（任意已认证用户），不得用空允许集调 RequireRole。
		skipGateForPlaceholder := route.RequireAuth && middleware.CtxUserID(c) == "" && isFullNavHTML(c, route)
		if (route.Page || route.Target == proxy.TargetGateway) && len(route.Roles) > 0 && !skipGateForPlaceholder {
			gate, markPassed := auth.AuditRoles(route.Roles...)
			// 完整导航 HTML：先抑制 M5 的 JSON 写出，拒绝后改渲染 403 HTML 错误页。
			fullHTML := wantsHTML(c, route) && !strings.EqualFold(c.GetHeader("HX-Request"), "true")
			var orig gin.ResponseWriter
			if fullHTML {
				orig = c.Writer
				c.Writer = &discardWriter{ResponseWriter: orig}
			}
			gate(c)
			if fullHTML {
				c.Writer = orig
			}
			if c.IsAborted() {
				g.renderRoleRejection(c, route)
				return
			}
			markPassed(c)
		}

		if route.Target == proxy.TargetGateway {
			// 收银台页的 JSON 表示 = OR19 取数端点原样透传（GW12）。
			if route.Pattern == "/api/v1/cashier/{payment_no}" && !wantsHTML(c, route) {
				g.proxy.CashierJSON(c)
				return
			}
			// GW12③：外壳页没有 JSON 表示——未命中 HTML 协商、或该端未登记该页，一律 404 envelope。
			if !skipGateForPlaceholder && proxy.IsShellPage(route.Pattern) &&
				(!wantsHTML(c, route) || !pageRegisteredFor(c, route)) {
				e := apperr.ErrNotFound
				abortJSON(c, &e)
				return
			}
			g.local(c, route, auditHandler)
			return
		}
		// GW12②③：业务路由未命中 HTML 协商、或（端, 路径）不在页面总览内，一律反代 JSON。
		if !skipGateForPlaceholder && (!wantsHTML(c, route) || !pageRegisteredFor(c, route)) {
			g.proxy.Forward(c, route)
			return
		}
		g.local(c, route, auditHandler)
	}
}

// pageRegisteredFor 报告（端, 路径模板）是否在页面总览内（GW12②③ 的判据，与 cmd 同款）。
func pageRegisteredFor(c *gin.Context, route proxy.Route) bool {
	_, ok := webrender.PartialName(webrender.PortalForRole(middleware.CtxUserRole(c)), route.Pattern)
	return ok
}

// discardWriter 吞掉 M5 的 JSON 响应写出，供完整导航改渲染 HTML 错误页。
// 必须如实报告被吞下的状态码：AuditRoles 以 c.Writer.Status()==403 判定本层拒绝，
// 若仍透传底层预置的 404，拒绝标记与审计都不会产生。
type discardWriter struct {
	gin.ResponseWriter
	status int
}

func (w *discardWriter) WriteHeader(code int) { w.status = code }
func (w *discardWriter) Status() int {
	if w.status != 0 {
		return w.status
	}
	return w.ResponseWriter.Status()
}
func (w *discardWriter) Write(b []byte) (int, error)         { return len(b), nil }
func (w *discardWriter) WriteString(s string) (int, error)   { return len(s), nil }

// renderRoleRejection 是 cmd 的完整导航适配：本层 M5 403 在 HTML 协商下渲染 403 错误页，
// 状态仍 403、保留安全头；HTMX/JSON 保持标准 envelope（已由 M5 写出）。
func (g *gateway) renderRoleRejection(c *gin.Context, route proxy.Route) {
	if !auth.RoleRejected(c) || !wantsHTML(c, route) || strings.EqualFold(c.GetHeader("HX-Request"), "true") {
		return
	}
	c.Writer.WriteHeader(http.StatusForbidden)
	pc := g.pageContext(c, route)
	pc.Error = &webrender.ErrorPageData{Code: 40300, Message: "role not allowed"}
	_ = webrender.RenderPage(c.Request.Context(), c.Writer, pc)
}

// isFullNavHTML 判定完整导航 HTML（非 HX-Request 且 Accept 含 text/html）。
func isFullNavHTML(c *gin.Context, route proxy.Route) bool {
	return route.Page && c.Request.Method == http.MethodGet &&
		!strings.EqualFold(c.GetHeader("HX-Request"), "true") &&
		strings.Contains(c.GetHeader("Accept"), "text/html")
}

func wantsHTML(c *gin.Context, route proxy.Route) bool {
	if !route.Page || c.Request.Method != http.MethodGet {
		return false
	}
	return strings.EqualFold(c.GetHeader("HX-Request"), "true") ||
		strings.Contains(c.GetHeader("Accept"), "text/html")
}

// local 处理 gateway 自有端点与三端 SSR 页面。
func (g *gateway) local(c *gin.Context, route proxy.Route, auditHandler *auditlog.Handler) {
	ctx := c.Request.Context()
	// GW9：受保护页完整导航无身份 → 登录占位，零取数、不跳转。
	if route.RequireAuth && middleware.CtxUserID(c) == "" && isFullNavHTML(c, route) {
		pc := g.pageContext(c, route)
		pc.LoginRequired = true
		g.render(c, pc, route)
		return
	}

	pageCtx, cancel := context.WithTimeout(ctx, upstreamTO)
	defer cancel()
	pageCtx = auth.WithActor(pageCtx, middleware.CtxUserID(c))

	switch route.Pattern {
	case "/admin":
		if middleware.CtxUserID(c) == "" {
			c.Redirect(http.StatusFound, "/login")
			return
		}
		c.Redirect(http.StatusFound, "/api/v1/dashboard")
		return
	case "/api/v1/dashboard":
		if !wantsHTML(c, route) {
			q, appErr := dashboard.ParseQuery(c.Request.URL.Query())
			if appErr != nil {
				abortJSON(c, appErr)
				return
			}
			c.JSON(http.StatusOK, g.aggregator.Aggregate(pageCtx, bearerOf(c), q))
			return
		}
		q, appErr := dashboard.ParseQuery(c.Request.URL.Query())
		if appErr != nil {
			abortJSON(c, appErr)
			return
		}
		cards := g.aggregator.Aggregate(pageCtx, bearerOf(c), q)
		view := g.aggregator.EnrichForSSR(pageCtx, bearerOf(c), cards)
		pc := g.pageContext(c, route)
		pc.Dashboard = adminViewToDTO(view)
		g.render(c, pc, route)
		return
	case "/supplier":
		view := g.aggregator.Supplier(pageCtx, bearerOf(c))
		pc := g.pageContext(c, route)
		pc.SupplierDashboard = &webrender.SupplierPageData{
			PendingQuotes: view.PendingQuotes, WonAuctions: view.WonAuctions, ActiveOrders: view.ActiveOrders,
			SourcingDegraded: view.SourcingError != nil, OrderDegraded: view.OrderError != nil,
		}
		g.render(c, pc, route)
		return
	case "/api/v1/admin/audit-logs":
		mode := auditlog.PageModeJSON
		if wantsHTML(c, route) {
			mode = auditlog.PageModeFull
			if strings.EqualFold(c.GetHeader("HX-Request"), "true") {
				mode = auditlog.PageModePartial
			}
		}
		auditHandler.Query(c, mode)
		if mode == auditlog.PageModeJSON || c.IsAborted() {
			return
		}
		page, _ := auditlog.CtxPage(c)
		pc := g.pageContext(c, route)
		pc.Audit = auditPageToDTO(page)
		g.render(c, pc, route)
		return
	}

	pc := g.pageContext(c, route)
	g.render(c, pc, route)
}

func (g *gateway) render(c *gin.Context, pc webrender.PageContext, route proxy.Route) {
	// gin 的 NoRoute 会预置 status=404；webrender 直接写 io.Writer 不设状态，
	// 故渲染前必须显式置 200，否则页面正确但状态码是 404。
	c.Status(http.StatusOK)
	partial := strings.EqualFold(c.GetHeader("HX-Request"), "true")
	var err error
	if partial {
		err = webrender.RenderPartial(c.Request.Context(), c.Writer, pc)
	} else {
		err = webrender.RenderPage(c.Request.Context(), c.Writer, pc)
	}
	if err != nil {
		if errors.Is(err, apperr.ErrUnauthorized) {
			abortJSON(c, middleware.UnauthorizedAppError(err))
			return
		}
		e := apperr.ErrInternal
		abortJSON(c, &e)
	}
}

func (g *gateway) pageContext(c *gin.Context, route proxy.Route) webrender.PageContext {
	return webrender.PageContext{
		Request: c.Request, Templates: web.FS, Fetch: g.rest,
		AccessToken: bearerOf(c), Role: middleware.CtxUserRole(c), UserID: middleware.CtxUserID(c),
		Pattern: route.Pattern, Query: c.Request.URL.Query(),
	}
}

func bearerOf(c *gin.Context) string {
	return strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
}

func abortJSON(c *gin.Context, e *apperr.AppError) {
	resp := apperr.NewErrorResponse(e, apperr.TraceIDFromCtx(c.Request.Context()))
	c.AbortWithStatusJSON(apperr.HTTPStatus(resp.Code), resp)
}

// do 发起一次业务请求。
func (g *gateway) do(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	if req.RemoteAddr == "" {
		req.RemoteAddr = "203.0.113.9:1234"
	}
	w := httptest.NewRecorder()
	g.business.ServeHTTP(w, req)
	return w
}

func (g *gateway) doAdmin(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "10.0.0.1:1"
	w := httptest.NewRecorder()
	g.admin.ServeHTTP(w, req)
	return w
}

func request(method, target string) *http.Request {
	return httptest.NewRequest(method, target, nil)
}

func withBearer(req *http.Request, token string) *http.Request {
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func token(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, jwtSecret)
	require.NoError(t, err)
	return tok
}