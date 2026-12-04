package proxy

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// localWSException 是本地无 Ingress 拓扑（TRUSTED_PROXY_CIDRS 为空）下 notify-svc
// WebSocket 的直连地址；K8s 拓扑由 Ingress 以 wss://<host> 承载，不加本项。
const localWSException = "ws://localhost:8089"

// SecurityHeaders 下发 GC49 登记的 CSP 与三个安全头，由 internal/router 显式挂入业务链，
// 覆盖完整页、partial、登录占位、403/取数错误页、合同独立原文与 /api/docs 等全部 HTML 表示。
// HSTS 由 Ingress 负责，gateway 不下发；script-src 只含已登记接受项 'unsafe-inline'，
// 禁 'unsafe-eval'、禁任何第三方 CDN。
func (p *Proxy) SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", p.contentSecurityPolicy(c.Request.Host))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

// contentSecurityPolicy 按请求 Host 与已派生的 S3 origin 拼装。
// S3 origin 为空（两个 env 都未注入）时退化为同源，不产生非法指令。
// SecurityHeaders 挂在所有业务请求最外层，用 Builder + Grow 一次性拼出，
// 避免每请求多次 += 中间字符串、切片 append 与两次 Join 的分配。
func (p *Proxy) contentSecurityPolicy(requestHost string) string {
	s3 := p.s3Origin
	var b strings.Builder
	b.Grow(256)

	b.WriteString("default-src 'self'; ")
	b.WriteString("script-src 'self' 'unsafe-inline'; ")
	b.WriteString("style-src 'self' 'unsafe-inline'; ")
	b.WriteString("img-src 'self'")
	if s3 != "" {
		b.WriteByte(' ')
		b.WriteString(s3)
	}
	b.WriteString(" data:; media-src ")
	if s3 != "" {
		b.WriteString(s3)
	} else {
		b.WriteString("'self'")
	}
	b.WriteString("; connect-src 'self'")
	if host := sanitizeHost(requestHost); host != "" {
		b.WriteString(" wss://")
		b.WriteString(host)
	}
	if s3 != "" {
		b.WriteByte(' ')
		b.WriteString(s3)
	}
	if len(p.trustedCIDRs) == 0 {
		b.WriteByte(' ')
		b.WriteString(localWSException)
	}
	b.WriteString("; frame-ancestors 'none'; base-uri 'self'")
	return b.String()
}

// sanitizeHost 合法化请求 Host：含控制字符、slash、引号或 CSP 分隔符一律判为非法并
// 返回空串（调用方据此省略 wss:// 项），避免把客户端可控值拼进响应头造成头注入。
func sanitizeHost(host string) string {
	if host == "" {
		return ""
	}
	for _, r := range host {
		switch {
		case r <= 0x20 || r == 0x7f:
			return ""
		case r == '/' || r == '\\' || r == ';' || r == ',' || r == '"' || r == '\'' || r == '<' || r == '>':
			return ""
		}
	}
	return host
}
