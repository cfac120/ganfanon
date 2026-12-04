package router

import (
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/gin-gonic/gin"
)

type roleGatePair struct {
	gate       gin.HandlerFunc
	markPassed gin.HandlerFunc
}

// routeGateKey 用值类型做 map key：原先每请求拼 "method + ' ' + pattern" 字符串
// 会产生一次堆分配与哈希，改为结构体后查表零分配。
type routeGateKey struct {
	method  string
	pattern string
}

// buildRoleGates 启动期为页面表路径与自有端点预建 M5 门禁，避免热路径每请求重建允许集 map 与闭包。
func buildRoleGates(routes []proxy.Route) map[routeGateKey]roleGatePair {
	gates := make(map[routeGateKey]roleGatePair, len(routes))
	for _, route := range routes {
		if (!route.Page && route.Target != proxy.TargetGateway) || len(route.Roles) == 0 {
			continue
		}
		gate, markPassed := auth.AuditRoles(route.Roles...)
		gates[routeGateKey{method: route.Method, pattern: route.Pattern}] = roleGatePair{gate: gate, markPassed: markPassed}
	}
	return gates
}

// bearerOrCookie 按请求形态选择 Bearer 必验 / 公开 M7 / SSR cookie 通道（GW1 / GC55）。
func bearerOrCookie(d Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := proxy.ResolveRouteCtx(c)
		if !ok {
			c.Next()
			return
		}
		if !route.RequireAuth {
			if c.GetHeader("Authorization") == "" && isFullNavigationHTML(c, route) && ssrCookieAsBearer(d, c) {
				c.Next()
				return
			}
			auth.AuditBearer(d.Bearer.Optional)(c)
			return
		}
		// 受保护路由：仅完整浏览器导航 HTML 与 /admin 跳转路由允许走 SSR cookie 通道（GC55）；
		// 其余所有请求（非 GET / JSON / HTMX / 非页面反代）一律强制 Bearer 鉴权（GW1 / GC55）。
		if isFullNavigationHTML(c, route) || route.Pattern == "/admin" {
			if c.GetHeader("Authorization") != "" {
				auth.AuditBearer(d.Bearer.Required)(c)
				return
			}
			// 完整导航：cookie 经同一 M4 token 入口验签 + 吊销检查后写入身份 ctx，
			// 再进入 roleOnly / M5；失败或匿名不在此写 401，由终端按 GW9 分流。
			ssrCookieAsBearer(d, c)
			c.Next()
			return
		}
		auth.AuditBearer(d.Bearer.Required)(c)
	}
}

// isFullNavigationHTML 判定完整浏览器导航：页面表路径的 GET、非 HTMX、Accept 含 text/html。
func isFullNavigationHTML(c *gin.Context, route proxy.Route) bool {
	if !route.Page || c.Request.Method != http.MethodGet {
		return false
	}
	if proxy.IsHXRequest(c) {
		return false
	}
	return strings.Contains(c.GetHeader("Accept"), "text/html")
}

// wantsHTML 判定是否输出 HTML 表示（完整页或 partial）：GET 且命中 proxy.WantsHTML。
func wantsHTML(c *gin.Context, route proxy.Route) bool {
	return c.Request.Method == http.MethodGet && proxy.WantsHTML(route, c)
}

// needsLoginPlaceholder 判定「受保护页完整导航且无有效身份」：跳过角色门禁，
// 改渲染登录引导占位（GW9：零取数、不跳转）。
func needsLoginPlaceholder(c *gin.Context, route proxy.Route) bool {
	return route.RequireAuth && middleware.CtxUserID(c) == "" && isFullNavigationHTML(c, route)
}

// bearerToken 取 Authorization 头里不带 "Bearer " 前缀的原 token；
// 无该头时为空串，非 Bearer 形态时原样返回。
func bearerToken(c *gin.Context) string {
	return strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
}

// ssrCookieAsBearer 经 SSR cookie 通道验签取 access token 并写入 Authorization 头；
// cookie 缺失 / 验签失败 / 已吊销时不写头并返回 false（不在此写 401，由终端按 GW9 分流）。
func ssrCookieAsBearer(d Deps, c *gin.Context) bool {
	bearer, err := d.Session.AuthenticateGin(c)
	if err != nil || bearer == "" {
		return false
	}
	c.Request.Header.Set("Authorization", "Bearer "+bearer)
	return true
}
