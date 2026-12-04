package router

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/webrender"
	"github.com/gin-gonic/gin"
)

// localOrProxy 是业务链终端：角色门禁 + 本地/反代分流 + SSR 渲染。
// 业务逻辑不在此处——聚合与查询一律委托 dashboard / auditlog / webrender。
func localOrProxy(d Deps, roleGates map[routeGateKey]roleGatePair) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRouteCtx(c)
		if !ok {
			d.Proxy.Handler()(c) // 未命中 → 404 envelope
			return
		}
		if !d.DocsEnabled && (route.Pattern == proxy.DocsPath || route.Pattern == proxy.DocsJSONPath) {
			proxy.AbortWithEnvelope(c, apperr.ErrNotFound)
			return
		}
		if route.Pattern == proxy.HealthPath || route.Pattern == proxy.ReadyPath {
			proxy.AbortWithEnvelope(c, apperr.ErrNotFound) // 探针只在 admin 端口（GW17）
			return
		}
		if route.Target == "" {
			// dead-letters 形态命中但 {service} 不在五服务白名单内（§九 通用约定 ⑥ / GW2）。
			proxy.AbortWithEnvelope(c, *apperr.ErrInvalidParam.WithMessage("invalid dead-letter service"))
			return
		}

		// GW16①：仅页面表路径与自有端点过 M5；Roles 为空表示「登录」，不得用空允许集。
		// 完整导航且无身份：跳过门禁，交 webrender 渲染登录引导占位（不取数、不跳转）。
		skipGateForPlaceholder := needsLoginPlaceholder(c, route)
		if !skipGateForPlaceholder {
			if pair, hasGate := roleGates[routeGateKey{method: route.Method, pattern: route.Pattern}]; hasGate {
				pair.gate(c)
				if c.IsAborted() {
					return
				}
				pair.markPassed(c)
			}
		}

		if route.Target == proxy.TargetGateway {
			// 收银台页的 JSON 表示 = OR19 取数端点原样透传（GW12）。
			if route.Pattern == "/api/v1/cashier/{payment_no}" && !wantsHTML(c, route) {
				d.Proxy.CashierJSON(c)
				return
			}
			// GW12③：外壳页没有 JSON 表示；未登记 HTML 表示由渲染错误回退为 404。
			if !skipGateForPlaceholder && proxy.IsShellPage(route.Pattern) && !wantsHTML(c, route) {
				proxy.AbortWithEnvelope(c, apperr.ErrNotFound)
				return
			}
			serveLocal(c, d, route)
			return
		}
		// GW12②③：未命中 HTML 协商一律反代；未登记 HTML 表示由渲染错误回退反代。
		if !skipGateForPlaceholder && !wantsHTML(c, route) {
			d.Proxy.Forward(c, route)
			return
		}
		serveLocal(c, d, route)
	}
}

// serveLocal 处理 gateway 自有端点与三端 SSR 页面。
// 每个本地 SSR 请求只在入口派生**一次**页面级 deadline，全部主动取数共享其剩余预算。
func serveLocal(c *gin.Context, d Deps, route proxy.Route) {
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
	if needsLoginPlaceholder(c, route) {
		pc := pageContextOf(c, d, route)
		pc.LoginRequired = true
		renderPage(c, d, pc, route)
		return
	}

	pageCtx, cancel := context.WithTimeout(c.Request.Context(), d.Timeout)
	defer cancel()
	pageCtx = auth.WithActor(pageCtx, middleware.CtxUserID(c))
	c.Request = c.Request.WithContext(pageCtx)
	bearer := bearerToken(c)

	// 自有数据页各自处理；其余登记页面不取数，直接渲染。
	switch route.Pattern {
	case "/api/v1/dashboard":
		serveDashboard(c, d, route, pageCtx, bearer)
	case "/supplier":
		serveSupplier(c, d, route, pageCtx, bearer)
	case "/api/v1/admin/audit-logs":
		serveAudit(c, d, route)
	default:
		renderPage(c, d, pageContextOf(c, d, route), route)
	}
}

// serveDashboard 输出管理后台 Dashboard：JSON 表示直接写信封，HTML 表示经 SSR 展示适配后渲染。
// pageCtx 是 serveLocal 派生的页面级 ctx，bearer 为不带前缀的原 token。
func serveDashboard(c *gin.Context, d Deps, route proxy.Route, pageCtx context.Context, bearer string) {
	q, appErr := dashboard.ParseQuery(c.Request.URL.Query())
	if appErr != nil {
		proxy.AbortWithEnvelope(c, *appErr)
		return
	}
	cards := d.Aggregator.Aggregate(pageCtx, bearer, q)
	if !wantsHTML(c, route) {
		c.JSON(http.StatusOK, cards)
		return
	}
	view := d.Aggregator.EnrichForSSR(pageCtx, bearer, cards)
	pc := pageContextOf(c, d, route)
	pc.Dashboard = AdminViewToDTO(view)
	renderPage(c, d, pc, route)
}

// serveSupplier 输出供应商 Dashboard 的 SSR 页；两路降级标记只驱动页面上的 "—"。
func serveSupplier(c *gin.Context, d Deps, route proxy.Route, pageCtx context.Context, bearer string) {
	view := d.Aggregator.Supplier(pageCtx, bearer)
	pc := pageContextOf(c, d, route)
	pc.SupplierDashboard = &webrender.SupplierPageData{
		PendingQuotes: view.PendingQuotes, WonAuctions: view.WonAuctions, ActiveOrders: view.ActiveOrders,
		SourcingDegraded: view.SourcingError != nil, OrderDegraded: view.OrderError != nil,
	}
	renderPage(c, d, pc, route)
}

// serveAudit 按协商结果选择审计查询的表示：JSON 直接写信封，完整页 / HTMX partial 取数后渲染。
func serveAudit(c *gin.Context, d Deps, route proxy.Route) {
	mode := auditlog.PageModeJSON
	if wantsHTML(c, route) {
		mode = auditlog.PageModeFull
		if proxy.IsHXRequest(c) {
			mode = auditlog.PageModePartial
		}
	}
	d.Audit.Query(c, mode)
	if mode == auditlog.PageModeJSON || c.IsAborted() {
		return
	}
	page, _ := auditlog.CtxPage(c)
	pc := pageContextOf(c, d, route)
	pc.Audit = AuditPageToDTO(page)
	renderPage(c, d, pc, route)
}

func pageContextOf(c *gin.Context, d Deps, route proxy.Route) webrender.PageContext {
	return webrender.PageContext{
		Request: c.Request, Templates: d.Templates, Fetch: d.REST,
		AccessToken: bearerToken(c),
		Role:        middleware.CtxUserRole(c), UserID: middleware.CtxUserID(c),
		Pattern: route.Pattern, Query: c.Request.URL.Query(),
		DeadLetterServices: proxy.DeadLetterServices,
	}
}

func renderPage(c *gin.Context, d Deps, pc webrender.PageContext, route proxy.Route) {
	var buf bytes.Buffer
	var err error
	if proxy.IsHXRequest(c) {
		err = webrender.RenderPartial(c.Request.Context(), &buf, pc)
	} else {
		err = webrender.RenderPage(c.Request.Context(), &buf, pc)
	}
	if err == nil {
		c.Data(http.StatusOK, "text/html; charset=utf-8", buf.Bytes())
		return
	}
	if errors.Is(err, fs.ErrNotExist) {
		if route.Target == proxy.TargetGateway {
			proxy.AbortWithEnvelope(c, apperr.ErrNotFound)
		} else {
			d.Proxy.Forward(c, route)
		}
		return
	}
	if errors.Is(err, apperr.ErrUnauthorized) {
		proxy.AbortWithEnvelope(c, *middleware.UnauthorizedAppError(err))
		return
	}
	if ae, ok := apperr.As(err); ok {
		proxy.AbortWithEnvelope(c, ae)
		return
	}
	proxy.AbortWithEnvelope(c, apperr.ErrInternal)
}
