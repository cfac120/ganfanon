package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cfac120/ganfanon/services/gateway/internal/urlx"
	"github.com/gin-gonic/gin"
)

// apiV1Prefix 界定 GW15 的 CORS 作用域：只有 /api/v1/** 的非 HTML 表示下发 CORS，
// HTML 页面路由与自有外壳页一律不下发。
const apiV1Prefix = "/api/v1/"

// corsAllowMethods 取 §九 登记的方法集合 + 预检自身。
const corsAllowMethods = "GET, POST, PUT, DELETE, OPTIONS"

// corsAllowHeaders 是 GC6 / FW2 与 HTMX 契约所需的请求头白名单。
const corsAllowHeaders = "Authorization, Content-Type, Idempotency-Key, " +
	"HX-Request, HX-Target, HX-Current-URL, HX-Trigger, HX-Trigger-Name, " +
	"HX-Prompt, HX-Boosted, HX-History-Restore-Request"

const ctxKeyCORSApplied = "gateway_cors_applied"

// CORSHeaders 是 CORS 的**响应头写入位**，必须包在 IP 限流外层，
// 使 IP 限流的 429 也带 CORS 头（GW15）。预检终结由 CORS 负责。
func (p *Proxy) CORSHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		p.writeCORS(c)
		c.Next()
	}
}

// CORS 在 IP 限流之后、鉴权之前只终结 OPTIONS 预检：204 空 body，
// 头按与 CORSHeaders 同一规则写入。非预检请求原样放行。
func (p *Proxy) CORS() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodOptions ||
			!strings.HasPrefix(c.Request.URL.Path, apiV1Prefix) || c.GetHeader("Origin") == "" {
			c.Next()
			return
		}
		p.writeCORS(c)
		c.AbortWithStatus(http.StatusNoContent)
	}
}

// corsEligible 是两段共用的唯一判定：配置非空、路径属 /api/v1/**、带 Origin、
// 按 GW12② 不产出 HTML、且 origin 命中白名单。
func (p *Proxy) corsEligible(c *gin.Context) bool {
	if len(p.corsOrigins) == 0 {
		return false
	}
	if !strings.HasPrefix(c.Request.URL.Path, apiV1Prefix) {
		return false
	}
	if c.GetHeader("Origin") == "" {
		return false
	}
	if producesHTML(c) {
		return false
	}
	return p.matchOrigin(c.GetHeader("Origin")) != ""
}

// producesHTML 是 CORS 侧的协商判定：GET 且命中 WantsHTML（未命中路由恒 false）。
func producesHTML(c *gin.Context) bool {
	if c.Request.Method != http.MethodGet {
		return false
	}
	route, ok := ResolveRouteCtx(c)
	if !ok {
		return false
	}
	return WantsHTML(route, c)
}

// WantsHTML 是 GW12② HTML 协商判据的单一实现（CORS 与组合根 localOrProxy 共用）：
// 页面表路径（Page）且为 HTMX 请求（HX-Request: true）或 Accept 含 text/html。
// 不判方法，GET 前提由调用方把守。
func WantsHTML(route Route, c *gin.Context) bool {
	if !route.Page {
		return false
	}
	return IsHXRequest(c) || strings.Contains(c.GetHeader("Accept"), "text/html")
}

// validateOrigin 校验 origin 为纯 scheme://host[:port]：禁路径 / query / userinfo /
// fragment，只允许 http / https。装配期拒绝，避免运行期把畸形值回写进响应头。
func validateOrigin(raw string) error {
	u, err := urlx.ParseHTTPURL(raw)
	if err != nil {
		switch {
		case errors.Is(err, urlx.ErrScheme):
			return errors.New("scheme 必须是 http 或 https")
		case errors.Is(err, urlx.ErrNoHost):
			return errors.New("缺少 host")
		default:
			return fmt.Errorf("parse: %w", err)
		}
	}
	if u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.User != nil || u.Fragment != "" {
		return errors.New("origin 不得含路径 / query / userinfo / fragment")
	}
	return nil
}

// matchOrigin 逐字相等匹配（不做后缀/子串匹配，避免 https://app.example.com.evil.com 命中）。
func (p *Proxy) matchOrigin(origin string) string {
	for _, allowed := range p.corsOrigins {
		if allowed == "*" || allowed == origin {
			return allowed
		}
	}
	return ""
}

// writeCORS 幂等写入（一律 Set，不 Add）：GW15 明确不启用凭据模式（凭据走
// Authorization 头而非 cookie），无论显式 origin 或 "*" 均不下发 Access-Control-Allow-Credentials。
// 预检额外下发允许方法/头。
func (p *Proxy) writeCORS(c *gin.Context) {
	if !p.corsEligible(c) {
		return
	}
	matched := p.matchOrigin(c.GetHeader("Origin"))
	h := c.Writer.Header()
	h.Set("Access-Control-Allow-Origin", matched)
	// 回写具体 origin 必须带 Vary，否则共享缓存会把某一 origin 的响应喂给其他 origin。
	if !c.GetBool(ctxKeyCORSApplied) {
		h.Add("Vary", "Origin")
	}
	if c.Request.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", corsAllowMethods)
		h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
	}
	c.Set(ctxKeyCORSApplied, true)
}
