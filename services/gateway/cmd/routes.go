package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/webrender"
	"github.com/cfac120/ganfanon/web"
	"github.com/gin-gonic/gin"
)

// routeDeps 是组合根的显式依赖（ST9：超过 4 个参数用 Deps，不引入 wire/fx）。
type routeDeps struct {
	Proxy       *proxy.Proxy
	Session     *auth.SessionManager
	Bearer      auth.BearerDeps
	IPOnly      gin.HandlerFunc
	RoleOnly    gin.HandlerFunc
	Aggregator  *dashboard.Aggregator
	Audit       *auditlog.Handler
	REST        *proxy.RESTClient
	Templates   fs.FS
	Timeout     time.Duration
	DocsEnabled bool
	DocsHandler http.Handler
}

// buildBusinessRouter 组装业务 :8080 的路由与中间件链。
//
// 顺序是安全契约（GW3 ⑤ / GW15 / GW16①）：
//
//	HTTPMetrics → Recovery → OTel → NormalizeIP → CORSHeaders → SecurityHeaders
//	  → ipOnly → CORS 预检 → auth → roleOnly → gate/markPassed → 本地 handler 或反代
//
// 静态资源、/metrics 与 docs 走独立 Group，先于业务链注册且不进任何桶。
func buildBusinessRouter(d routeDeps, otelMiddleware gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	outer := []gin.HandlerFunc{middleware.HTTPMetrics(), gin.Recovery()}
	if otelMiddleware != nil {
		outer = append(outer, otelMiddleware)
	}
	outer = append(outer, d.Proxy.NormalizeClientIP(), d.Proxy.CORSHeaders(), d.Proxy.SecurityHeaders())

	// 豁免面：静态文件不鉴权、不限流、不列目录。
	r.GET("/static/vendor/*filepath", gin.WrapH(proxy.NewStaticHandler(web.FS, "/static/vendor")))
	r.GET("/static/app/*filepath", gin.WrapH(proxy.NewStaticHandler(web.FS, "/static/app")))

	// /metrics 独立 Group：无鉴权、无限流；GW17 的受信代理拒绝在 NormalizeClientIP 内。
	metricsChain := []gin.HandlerFunc{middleware.HTTPMetrics(), d.Proxy.NormalizeClientIP()}
	r.GET("/metrics", append(metricsChain, gin.WrapH(proxy.NewBusinessMetricsHandler()))...)
	if d.DocsEnabled && d.DocsHandler != nil {
		docsChain := append(append([]gin.HandlerFunc{}, metricsChain...), d.Proxy.SecurityHeaders())
		r.GET("/api/docs", append(docsChain, gin.WrapH(d.DocsHandler))...)
		r.GET("/api/docs/openapi.json", append(docsChain, gin.WrapH(d.DocsHandler))...)
	}

	chain := append(append([]gin.HandlerFunc{}, outer...), d.IPOnly, d.Proxy.CORS())

	// 轮询豁免组（GW3c / FE4）：IP 限流与认证照常，不挂 roleOnly。
	polling := r.Group("", chain...)
	for _, path := range pollingPaths {
		polling.GET(path, auth.AuditBearer(d.Bearer.Required), d.Proxy.Handler())
	}

	full := append(append([]gin.HandlerFunc{}, chain...), bearerOrCookie(d), d.RoleOnly)
	terminal := localOrProxy(d)
	r.NoRoute(append(full, FullNavigationRoleErrors(terminal, d.Templates))...)
	return r
}

var pollingPaths = []string{
	"/api/v1/notifications/unread-count",
	"/api/v1/conversations/unread-count",
}

// bearerOrCookie 按请求形态选择 Bearer 必验 / 公开 M7 / SSR cookie 通道（GW1 / GC55）。
func bearerOrCookie(d routeDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok {
			c.Next()
			return
		}
		if !route.RequireAuth {
			auth.AuditBearer(d.Bearer.Optional)(c)
			return
		}
		if c.GetHeader("Authorization") != "" {
			auth.AuditBearer(d.Bearer.Required)(c)
			return
		}
		// 完整导航：cookie 经同一 M4 token 入口验签 + 吊销检查后写入身份 ctx，
		// 再进入 roleOnly / M5；失败或匿名不在此写 401，由终端按 GW9 分流。
		bearer, _, err := d.Session.AuthenticateGin(c)
		if err == nil && bearer != "" {
			c.Request.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.Next()
	}
}

// FullNavigationRoleErrors 只转换**带 auth.RoleRejected 标记的本层 M5 403**：
// 丢弃捕获的 JSON，以其既有 code/message/trace_id 填 ErrorPageData，保持 403 并渲染错误页。
// M5 放行、下游或业务 403 原样通过；HTMX/JSON 不经过此转换；审计不重复。
func FullNavigationRoleErrors(next gin.HandlerFunc, templates fs.FS) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok || !isFullNavigationHTML(c, route) {
			next(c)
			return
		}
		orig := c.Writer
		cap := &roleErrorWriter{ResponseWriter: orig}
		c.Writer = cap
		next(c)
		c.Writer = orig

		if !cap.capturing {
			return // 正常响应已直写
		}
		if !auth.RoleRejected(c) {
			// 下游 / 业务 403：原样回放，不改写。
			orig.WriteHeader(cap.status)
			_, _ = orig.Write(cap.buf.Bytes())
			return
		}
		data := errorDataFromJSON(cap.buf.Bytes())
		orig.WriteHeader(http.StatusForbidden)
		pc := webrender.PageContext{
			Request: c.Request, Templates: templates,
			Role: middleware.CtxUserRole(c), UserID: middleware.CtxUserID(c),
			Pattern: route.Pattern, Error: data,
		}
		_ = webrender.RenderPage(c.Request.Context(), orig, pc)
	}
}

// roleErrorWriter 只在写出 403 时开始捕获，其余状态直写（不缓冲正常 SSR 页面）。
// Status() 必须如实报告被捕获的状态码：AuditRoles 以 c.Writer.Status()==403 判定本层拒绝。
type roleErrorWriter struct {
	gin.ResponseWriter
	capturing bool
	status    int
	buf       bytes.Buffer
}

func (w *roleErrorWriter) WriteHeader(code int) {
	if code == http.StatusForbidden {
		w.capturing = true
		w.status = code
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *roleErrorWriter) Status() int {
	if w.capturing {
		return w.status
	}
	return w.ResponseWriter.Status()
}

func (w *roleErrorWriter) Write(b []byte) (int, error) {
	if w.capturing {
		return w.buf.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *roleErrorWriter) WriteString(s string) (int, error) {
	if w.capturing {
		return w.buf.WriteString(s)
	}
	return w.ResponseWriter.WriteString(s)
}

func errorDataFromJSON(raw []byte) *webrender.ErrorPageData {
	var env struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Code == 0 {
		return &webrender.ErrorPageData{Code: apperr.ErrForbidden.Code, Message: apperr.ErrForbidden.Message}
	}
	return &webrender.ErrorPageData{Code: env.Code, Message: env.Message, TraceID: env.TraceID}
}

func isFullNavigationHTML(c *gin.Context, route proxy.Route) bool {
	if !route.Page || c.Request.Method != http.MethodGet {
		return false
	}
	if strings.EqualFold(c.GetHeader("HX-Request"), "true") {
		return false
	}
	return strings.Contains(c.GetHeader("Accept"), "text/html")
}

func wantsHTML(c *gin.Context, route proxy.Route) bool {
	if !route.Page || c.Request.Method != http.MethodGet {
		return false
	}
	return strings.EqualFold(c.GetHeader("HX-Request"), "true") ||
		strings.Contains(c.GetHeader("Accept"), "text/html")
}

// localOrProxy 是业务链终端：角色门禁 + 本地/反代分流 + SSR 渲染。
// 业务逻辑不在此处——聚合与查询一律委托 dashboard / auditlog / webrender。
func localOrProxy(d routeDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok {
			d.Proxy.Handler()(c) // 未命中 → 404 envelope
			return
		}
		if !d.DocsEnabled && (route.Pattern == "/api/docs" || route.Pattern == "/api/docs/openapi.json") {
			abortEnvelope(c, apperr.ErrNotFound)
			return
		}
		if route.Pattern == "/health" || route.Pattern == "/ready" {
			abortEnvelope(c, apperr.ErrNotFound) // 探针只在 admin 端口（GW17）
			return
		}

		// GW9：受保护路由无有效身份时，JSON/HTMX 一律 401 标准信封（不是角色 403）；
		// 完整导航 HTML 交 webrender 渲染登录引导占位。复用 M4 + AuditBearer，
		// 保证 401 文案与审计只有单一实现。
		if route.RequireAuth && middleware.CtxUserID(c) == "" && len(route.Roles) > 0 &&
			(route.Page || route.Target == proxy.TargetGateway) && !isFullNavigationHTML(c, route) {
			auth.AuditBearer(d.Bearer.Required)(c)
			return
		}

		// GW16①：仅页面表路径与自有端点过 M5；Roles 为空表示「登录」，不得用空允许集。
		// 完整导航且无身份：跳过门禁，交 webrender 渲染登录引导占位（不取数、不跳转）。
		skipGateForPlaceholder := route.RequireAuth && middleware.CtxUserID(c) == "" && isFullNavigationHTML(c, route)
		if (route.Page || route.Target == proxy.TargetGateway) && len(route.Roles) > 0 && !skipGateForPlaceholder {
			gate, markPassed := auth.AuditRoles(route.Roles...)
			gate(c)
			if c.IsAborted() {
				return
			}
			markPassed(c)
		}

		if route.Target == proxy.TargetGateway {
			// 收银台页的 JSON 表示 = OR19 取数端点原样透传（GW12）。
			if route.Pattern == "/api/v1/cashier/{payment_no}" && !wantsHTML(c, route) {
				d.Proxy.CashierJSON(c)
				return
			}
			// GW12③：外壳页没有 JSON 表示——未命中 HTML 协商、或该端未登记该页，一律 404 envelope。
			if !skipGateForPlaceholder && proxy.IsShellPage(route.Pattern) &&
				(!wantsHTML(c, route) || !pageRegisteredFor(c, route)) {
				abortEnvelope(c, apperr.ErrNotFound)
				return
			}
			serveLocal(c, d, route)
			return
		}
		// GW12②③：业务路由未命中 HTML 协商、或（端, 路径）不在页面总览内，一律反代 JSON
		//（经 Forward 绕过 Handler 的二次协商）。
		if !skipGateForPlaceholder && (!wantsHTML(c, route) || !pageRegisteredFor(c, route)) {
			d.Proxy.Forward(c, route)
			return
		}
		serveLocal(c, d, route)
	}
}

// pageRegisteredFor 报告（端, 路径模板）是否在页面总览内（GW12②③ 的判据）：
// 端由 JWT 角色选定，匿名按 client。
func pageRegisteredFor(c *gin.Context, route proxy.Route) bool {
	_, ok := webrender.PartialName(webrender.PortalForRole(middleware.CtxUserRole(c)), route.Pattern)
	return ok
}

// serveLocal 处理 gateway 自有端点与三端 SSR 页面。
// 每个本地 SSR 请求只在入口派生**一次**页面级 deadline，全部主动取数共享其剩余预算。
func serveLocal(c *gin.Context, d routeDeps, route proxy.Route) {
	switch route.Pattern {
	case "/admin":
		if middleware.CtxUserID(c) == "" {
			c.Redirect(http.StatusFound, "/login")
			return
		}
		c.Redirect(http.StatusFound, "/api/v1/dashboard")
		return
	}

	// GW9：受保护页完整导航无有效身份 → 登录引导占位，**零主动取数**、不跳转。
	if route.RequireAuth && middleware.CtxUserID(c) == "" && isFullNavigationHTML(c, route) {
		pc := pageContextOf(c, d, route)
		pc.LoginRequired = true
		renderPage(c, d, pc, route)
		return
	}

	pageCtx, cancel := context.WithTimeout(c.Request.Context(), d.Timeout)
	defer cancel()
	pageCtx = auth.WithActor(pageCtx, middleware.CtxUserID(c))
	c.Request = c.Request.WithContext(pageCtx)
	bearer := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")

	switch route.Pattern {
	case "/api/v1/dashboard":
		q, appErr := dashboard.ParseQuery(c.Request.URL.Query())
		if appErr != nil {
			abortEnvelope(c, *appErr)
			return
		}
		cards := d.Aggregator.Aggregate(pageCtx, bearer, q)
		if !wantsHTML(c, route) {
			c.JSON(http.StatusOK, cards)
			return
		}
		view := d.Aggregator.EnrichForSSR(pageCtx, bearer, cards)
		pc := pageContextOf(c, d, route)
		pc.Dashboard = adminViewToDTO(view)
		renderPage(c, d, pc, route)
		return

	case "/supplier":
		view := d.Aggregator.Supplier(pageCtx, bearer)
		pc := pageContextOf(c, d, route)
		pc.SupplierDashboard = &webrender.SupplierPageData{
			PendingQuotes: view.PendingQuotes, WonAuctions: view.WonAuctions, ActiveOrders: view.ActiveOrders,
			SourcingDegraded: view.SourcingError != nil, OrderDegraded: view.OrderError != nil,
		}
		renderPage(c, d, pc, route)
		return

	case "/api/v1/admin/audit-logs":
		mode := auditlog.PageModeJSON
		if wantsHTML(c, route) {
			mode = auditlog.PageModeFull
			if strings.EqualFold(c.GetHeader("HX-Request"), "true") {
				mode = auditlog.PageModePartial
			}
		}
		d.Audit.Query(c, mode)
		if mode == auditlog.PageModeJSON || c.IsAborted() {
			return
		}
		page, _ := auditlog.CtxPage(c)
		pc := pageContextOf(c, d, route)
		pc.Audit = auditPageToDTO(page)
		renderPage(c, d, pc, route)
		return
	}

	renderPage(c, d, pageContextOf(c, d, route), route)
}

func pageContextOf(c *gin.Context, d routeDeps, route proxy.Route) webrender.PageContext {
	return webrender.PageContext{
		Request: c.Request, Templates: d.Templates, Fetch: d.REST,
		AccessToken: strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "),
		Role:        middleware.CtxUserRole(c), UserID: middleware.CtxUserID(c),
		Pattern: route.Pattern, Query: c.Request.URL.Query(),
	}
}

func renderPage(c *gin.Context, d routeDeps, pc webrender.PageContext, route proxy.Route) {
	// gin NoRoute 预置 status=404；webrender 直写 io.Writer 不设状态，故显式置 200。
	c.Status(http.StatusOK)
	var err error
	if strings.EqualFold(c.GetHeader("HX-Request"), "true") {
		err = webrender.RenderPartial(c.Request.Context(), c.Writer, pc)
	} else {
		err = webrender.RenderPage(c.Request.Context(), c.Writer, pc)
	}
	if err == nil {
		return
	}
	if ae, ok := err.(*apperr.AppError); ok {
		abortEnvelope(c, *ae)
		return
	}
	if errors.Is(err, apperr.ErrUnauthorized) {
		abortEnvelope(c, *middleware.UnauthorizedAppError(err))
		return
	}
	abortEnvelope(c, apperr.ErrInternal)
}

func abortEnvelope(c *gin.Context, e apperr.AppError) {
	resp := apperr.NewErrorResponse(&e, apperr.TraceIDFromCtx(c.Request.Context()))
	c.AbortWithStatusJSON(apperr.HTTPStatus(resp.Code), resp)
}

// adminViewToDTO / auditPageToDTO 是 cmd 的轻量展示适配（不搬业务逻辑）。
func adminViewToDTO(v dashboard.AdminView) *webrender.DashboardPageData {
	out := &webrender.DashboardPageData{}
	for _, name := range []string{"order", "user", "product", "payment", "sourcing"} {
		out.Cards = append(out.Cards, webrender.DashboardCard{Name: name, Degraded: v.Degraded[name]})
	}
	for _, r := range v.Regions {
		out.Regions = append(out.Regions, webrender.DashboardRegionRow{
			RegionID: r.RegionID, RegionName: r.RegionName, OrderCount: r.OrderCount,
			TotalAmount: r.TotalAmount, Currency: r.CurrencyCode,
		})
	}
	for _, c := range v.OrderCategories {
		out.Categories = append(out.Categories, webrender.DashboardCategoryRow{
			Code: c.Code, Name: c.Name, OrderCount: c.OrderCount, TotalAmount: c.TotalAmount, Currency: c.CurrencyCode,
		})
	}
	for _, c := range v.ProductCategories {
		out.Categories = append(out.Categories, webrender.DashboardCategoryRow{Code: c.Code, Name: c.Name, Count: c.Count})
	}
	return out
}

func auditPageToDTO(p auditlog.Page) *webrender.AuditPageData {
	out := &webrender.AuditPageData{Total: p.Total, Page: p.Page, PageSize: p.PageSize}
	for _, it := range p.Items {
		out.Items = append(out.Items, webrender.AuditRow{
			Timestamp: it.Timestamp, Service: it.Service, UserID: it.UserID, Action: it.Action,
			Resource: it.Resource, Result: it.Result, TraceID: it.TraceID,
		})
	}
	return out
}