// Package router 承载 gateway 业务端口 :8080 的唯一路由与中间件链装配，
// 供 cmd 生产入口与 internal/integration 端到端测试共同调用，避免双份实现漂移。
package router

import (
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/web"
	"github.com/gin-gonic/gin"
)

// Deps 是业务路由组合根的显式依赖（ST9：不引入 wire/fx）。
type Deps struct {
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

// BuildBusinessRouter 组装业务 :8080 的路由与中间件链。
//
// 顺序是安全契约（GW3 ⑤ / GW15 / GW16①）：
//
//	HTTPMetrics → Recovery → OTel → NormalizeIP → CORSHeaders → SecurityHeaders
//	  → BodyLimit → ipOnly → CORS 预检 → auth → roleOnly → FullNavigationRoleErrors → 本地 handler 或反代
//
// 静态资源与 /metrics 使用豁免链；docs 使用公开链并保留 IP 限流。
func BuildBusinessRouter(d Deps, otelMiddleware gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	// GC52：HTTPMetrics 与 Recovery 挂引擎最外层，覆盖全部已注册路由与 NoRoute，
	// 保证 panic 请求仍计样本且不漏任何豁免路由的恢复保护。
	r.Use(middleware.HTTPMetrics(), Recovery())

	var outer []gin.HandlerFunc
	if otelMiddleware != nil {
		outer = append(outer, otelMiddleware)
	}
	outer = append(outer, d.Proxy.NormalizeClientIP(), d.Proxy.CORSHeaders(), d.Proxy.SecurityHeaders())

	// 豁免面：静态文件不鉴权、不限流、不列目录。
	r.GET(proxy.StaticVendorPrefix+"/*filepath", proxy.BodyLimit(), gin.WrapH(proxy.NewStaticHandler(web.FS, proxy.StaticVendorPrefix)))
	r.GET(proxy.StaticAppPrefix+"/*filepath", proxy.BodyLimit(), gin.WrapH(proxy.NewStaticHandler(web.FS, proxy.StaticAppPrefix)))

	// /metrics 独立路由：无鉴权、无限流；GW17 的受信代理拒绝在 NormalizeClientIP 内。
	r.GET(proxy.MetricsPath, d.Proxy.NormalizeClientIP(), proxy.BodyLimit(), gin.WrapH(proxy.NewBusinessMetricsHandler()))
	if d.DocsEnabled && d.DocsHandler != nil {
		docsChain := []gin.HandlerFunc{d.Proxy.NormalizeClientIP(), d.Proxy.SecurityHeaders(), proxy.BodyLimit(), d.IPOnly}
		r.GET(proxy.DocsPath, append(docsChain, gin.WrapH(d.DocsHandler))...)
		r.GET(proxy.DocsJSONPath, append(docsChain, gin.WrapH(d.DocsHandler))...)
	}

	chain := append(append([]gin.HandlerFunc{}, outer...), proxy.BodyLimit(), d.IPOnly, d.Proxy.CORS())

	// 轮询豁免组（GW3c / FE4）：注册收敛到 ratelimit.RegisterPollingGroup 单一实现，
	// IP 限流与认证照常，不挂 roleOnly。
	ratelimit.RegisterPollingGroup(r, chain, auth.AuditBearer(d.Bearer.Required), d.Proxy.Handler())

	routes := proxy.AllRoutes()
	roleGates := buildRoleGates(routes)

	full := append(append([]gin.HandlerFunc{}, chain...), bearerOrCookie(d), d.RoleOnly, FullNavigationRoleErrors(localOrProxy(d, roleGates), d.Templates))
	// GC52：将 §九 业务与 SSR 路由注册到 Gin 路由树，使合法路由产生规范模板 c.FullPath()，
	// 仅真正未命中路由（含 OPTIONS 预检、业务端口探针 404、非法 dead-letters service 400）落 NoRoute。
	for _, route := range routes {
		if skipBusinessRegistration(route.Pattern) {
			continue
		}
		r.Handle(route.Method, toGinPattern(route.Pattern), full...)
	}
	r.NoRoute(full...)
	return r
}

func skipBusinessRegistration(pattern string) bool {
	switch pattern {
	case proxy.HealthPath, proxy.ReadyPath, proxy.MetricsPath,
		proxy.StaticVendorPrefix + "/*", proxy.StaticAppPrefix + "/*",
		proxy.DocsPath, proxy.DocsJSONPath:
		return true
	}
	// 路由表里的轮询端点只有 GET 行，判定统一走 ratelimit.IsPollingPath，
	// 与 RegisterPollingGroup 共用同一份路径清单。
	return ratelimit.IsPollingPath(http.MethodGet, pattern)
}

// toGinPattern 将 §九 路径模板中的 `{param}` 转为 Gin 的 `:param`。
func toGinPattern(pattern string) string {
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		if len(s) > 2 && s[0] == '{' && s[len(s)-1] == '}' {
			segs[i] = ":" + s[1:len(s)-1]
		}
	}
	return strings.Join(segs, "/")
}
