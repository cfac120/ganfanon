package proxy

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// localWSException 是本地无 Ingress 拓扑（TRUSTED_PROXY_CIDRS 为空）下 notify-svc
// WebSocket 的直连地址；K8s 拓扑由 Ingress 以 wss://<host> 承载，不加本项。
const localWSException = "ws://localhost:8089"

// SecurityHeaders 下发 GC49 登记的 CSP 与三个安全头，由 cmd 显式挂入业务链，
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
func (p *Proxy) contentSecurityPolicy(requestHost string) string {
	s3 := p.s3Origin

	img := "'self'"
	media := "'self'"
	if s3 != "" {
		img += " " + s3
		media = s3
	}
	img += " data:"

	connect := []string{"'self'"}
	if host := sanitizeHost(requestHost); host != "" {
		connect = append(connect, "wss://"+host)
	}
	if s3 != "" {
		connect = append(connect, s3)
	}
	if len(p.trustedCIDRs) == 0 {
		connect = append(connect, localWSException)
	}

	return strings.Join([]string{
		"default-src 'self'",
		"script-src 'self' 'unsafe-inline'",
		"style-src 'self' 'unsafe-inline'",
		"img-src " + img,
		"media-src " + media,
		"connect-src " + strings.Join(connect, " "),
		"frame-ancestors 'none'",
		"base-uri 'self'",
	}, "; ")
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