package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/gin-gonic/gin"
)

// maxUpstreamTimeout 是 GC53 的 WriteTimeout（30s）：单请求上游预算必须严格小于它，
// 否则 504 envelope 自身会写在已被服务端关闭的连接上。
const maxUpstreamTimeout = 30 * time.Second

// ProxyConfig 是 cmd 注入的反代装配参数（env 解析归 cmd/config.go，ST8）。
type ProxyConfig struct {
	Targets         map[string]string
	UpstreamTimeout time.Duration
	TrustedCIDRs    []netip.Prefix
	CORSOrigins     []string
	S3Origin        string
	Session         *auth.SessionManager
}

// Proxy 承载反代、客户端 IP 归一、CORS 与安全响应头。
// 不接管静态文件与 API 文档（组件 08 产出、组件 11 在组合根注册），
// 也不实现 SSR 渲染（组件 07）：本地表示经 c.Next() 交给 cmd 的本地分派器。
type Proxy struct {
	rest            *RESTClient
	upstreamTimeout time.Duration
	trustedCIDRs    []netip.Prefix
	corsOrigins     []string
	s3Origin        string
	session         *auth.SessionManager
}

// NewProxy 校验预算与目标并预建共享出站客户端。非法配置一律返回 error 供 cmd fail-fast。
func NewProxy(cfg ProxyConfig) (*Proxy, error) {
	if cfg.UpstreamTimeout <= 0 {
		return nil, errors.New("proxy: UPSTREAM_TIMEOUT 必须为正")
	}
	if cfg.UpstreamTimeout >= maxUpstreamTimeout {
		return nil, fmt.Errorf("proxy: UPSTREAM_TIMEOUT 必须小于 %s（GC53 WriteTimeout）", maxUpstreamTimeout)
	}
	rest, err := NewRESTClient(cfg.Targets)
	if err != nil {
		return nil, err
	}
	for _, origin := range cfg.CORSOrigins {
		if origin == "*" {
			continue
		}
		if err := validateOrigin(origin); err != nil {
			return nil, fmt.Errorf("proxy: CORS_ORIGINS 含非法 origin %q: %w", origin, err)
		}
	}
	if cfg.S3Origin != "" {
		if err := validateOrigin(cfg.S3Origin); err != nil {
			return nil, fmt.Errorf("proxy: 非法 S3 origin %q: %w", cfg.S3Origin, err)
		}
	}
	cidrs := make([]netip.Prefix, 0, len(cfg.TrustedCIDRs))
	for _, prefix := range cfg.TrustedCIDRs {
		cidrs = append(cidrs, prefix.Masked())
	}
	return &Proxy{
		rest:            rest,
		upstreamTimeout: cfg.UpstreamTimeout,
		trustedCIDRs:    cidrs,
		corsOrigins:     cfg.CORSOrigins,
		s3Origin:        cfg.S3Origin,
		session:         cfg.Session,
	}, nil
}

// 本地分派所需的上下文键：Handler 只负责判定与标注，渲染/聚合由后续组件消费。
const (
	ctxKeyRoute     = "gateway_route"
	ctxKeyWantsHTML = "gateway_wants_html"
	ctxKeyIsPartial = "gateway_is_partial"
)

// CtxRoute 取 Handler 解析出的路由登记；未解析时返回 false。
func CtxRoute(c *gin.Context) (Route, bool) {
	v, ok := c.Get(ctxKeyRoute)
	if !ok {
		return Route{}, false
	}
	r, ok := v.(Route)
	return r, ok
}

// CtxWantsHTML 报告 GW12② 的 HTML 协商是否命中（页面表路径 + HX-Request 或 Accept: text/html）。
func CtxWantsHTML(c *gin.Context) bool {
	v, _ := c.Get(ctxKeyWantsHTML)
	b, _ := v.(bool)
	return b
}

// CtxIsPartial 报告请求是否带 HX-Request: true（决定完整页还是登记 partial）。
func CtxIsPartial(c *gin.Context) bool {
	v, _ := c.Get(ctxKeyIsPartial)
	b, _ := v.(bool)
	return b
}

// Handler 是业务链的终端：按 GW12 三步内容协商决定反代还是交本地处理。
//
//	① 非 GET（CORS 预检已在更外层终结）恒反代，带 HX-Request 也不渲染；
//	② 页面表路径且协商命中 HTML → 交本地 SSR（c.Next()）；
//	③ 其余：gateway 自有路由交本地分派器，业务路由反代；未命中路由 404 envelope。
//
// 自有外壳页（/ /login /register /cart /supplier）不承诺 JSON 表示，非 HTML 协商 404。
func (p *Proxy) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := ResolveRoute(c.Request.Method, c.Request.URL.Path)
		if !ok {
			abortWithEnvelope(c, apperr.ErrNotFound)
			return
		}
		if route.Target == "" {
			// dead-letters 形态命中但 {service} 不在五服务白名单内（§九 通用约定 ⑥）。
			abortWithEnvelope(c, *apperr.ErrInvalidParam.WithMessage("invalid dead-letter service"))
			return
		}
		c.Set(ctxKeyRoute, route)

		if c.Request.Method != http.MethodGet {
			p.serveProxy(c, route)
			return
		}

		hx := isHXRequest(c)
		wantsHTML := wantsHTMLFor(route, c)
		c.Set(ctxKeyIsPartial, hx)
		c.Set(ctxKeyWantsHTML, wantsHTML)

		if route.Target == TargetGateway {
			if route.Page && !wantsHTML && IsShellPage(route.Pattern) {
				abortWithEnvelope(c, apperr.ErrNotFound)
				return
			}
			c.Next()
			return
		}
		if wantsHTML {
			c.Next()
			return
		}
		p.serveProxy(c, route)
	}
}

// Forward 无条件把当前请求反代到 route 的目标服务，不做内容协商：供组合根在页面表路径
// 对该端无 HTML 表示时输出 JSON（GW12③）。Handler 对页面表路径的 HTML 协商会 c.Next()
// 交回本地，故此处绕过协商直接转发。
func (p *Proxy) Forward(c *gin.Context, route Route) {
	if route.Target == "" || route.Target == TargetGateway {
		abortWithEnvelope(c, apperr.ErrNotFound)
		return
	}
	c.Set(ctxKeyRoute, route)
	p.serveProxy(c, route)
}

func isHXRequest(c *gin.Context) bool {
	return strings.EqualFold(c.GetHeader("HX-Request"), "true")
}

// errUpstreamBodyInterrupted 是响应头已写出后上游断开的审计 cause：
// httputil.ReverseProxy 在该路径直接 panic(http.ErrAbortHandler)，不回传底层错误。
var errUpstreamBodyInterrupted = errors.New("proxy: upstream interrupted after response headers were sent")

// proxyState 记录单次反代的提交与审计状态，保证 GW16③ 的审计恰一次。
type proxyState struct {
	audited  bool
	canceled bool
}

// 收银台页 JSON 表示的取数映射（GW12 / OR19）：页面路径 /api/v1/cashier/{payment_no}
// → order-svc GET /api/v1/payments/{payment_no}。路由表保证 {payment_no} 为单个路径段。
const (
	cashierPagePrefix     = "/api/v1/cashier/"
	cashierUpstreamPrefix = "/api/v1/payments/"
)

// CashierJSON 以反代形态输出收银台页的 JSON 表示（GW12「直接返回 OR19 的取数字段集，不包 HTML」）：
// 状态码与 body 原样透传（归属拒绝的 404 等由下游决定），上游失败沿用 GW2 的 502 / 504 分流。
// 角色门禁（C）已由组合根在调用前完成。
func (p *Proxy) CashierJSON(c *gin.Context) {
	upstream := cashierUpstreamPrefix + strings.TrimPrefix(c.Request.URL.Path, cashierPagePrefix)
	p.forward(c, "order-svc", upstream, func(*http.Response) error { return nil })
}

// serveProxy 以 UPSTREAM_TIMEOUT 覆盖整个响应（含 body 复制）转发到目标服务。
// 不改路径 / query / 请求体 / 响应体；只叠加 CORS、SSR Set-Cookie 与登记安全头。
func (p *Proxy) serveProxy(c *gin.Context, route Route) {
	p.forward(c, route.Target, "", func(res *http.Response) error {
		return p.applySessionCookie(route, res)
	})
}

// forward 是反代核心：转发到 service，upstreamPath 非空时改写上游路径（仅收银台页
// JSON 表示使用），modify 为响应回程钩子。
func (p *Proxy) forward(c *gin.Context, service, upstreamPath string, modify func(*http.Response) error) {
	target := p.rest.base(service)
	if target == nil {
		abortWithEnvelope(c, apperr.ErrNotFound)
		return
	}
	// GW1：转发前剥离客户端伪造的 X-User-*，只在 claims 已验后注入。
	auth.StripAndInjectIdentity(c)

	ctx, cancel := context.WithTimeout(c.Request.Context(), p.upstreamTimeout)
	defer cancel()
	req := c.Request.WithContext(ctx)

	cw := &committedResponseWriter{ResponseWriter: c.Writer}
	c.Writer = cw
	state := &proxyState{}

	rp := &httputil.ReverseProxy{
		// GW2②：下游必须只看到归一后的单 IP。httputil.ReverseProxy 在使用 Director 时
		// 会把 TCP RemoteAddr 追加到 X-Forwarded-For，故在传输面收敛回首段
		//（gateway 已在 NormalizeClientIP 保证入站为单 IP）。
		Transport: singleXFFTransport{base: p.rest.httpClient.Transport},
		Director: func(out *http.Request) {
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			if upstreamPath != "" {
				// 仅收银台页 JSON 表示：映射到 OR19 取数端点（RawPath 清空，由 Path 重新转义）。
				out.URL.Path, out.URL.RawPath = upstreamPath, ""
			}
			// 其余路径、query、body 与 Authorization 一律原样保留。
		},
		ModifyResponse: func(res *http.Response) error {
			if err := modify(res); err != nil {
				return err
			}
			// 响应头已写出后的上游断开必须审计（GW16③）。不能只靠 recover：
			// httputil.ReverseProxy 的 shouldPanicOnCopyError 在无 http.ServerContextKey
			// 的上下文里会**抑制** panic 并静默返回，审计随之丢失。故在 body 读取面
			// 直接记录错误——仍是流式转发，不做缓冲拷贝。
			res.Body = &upstreamBody{ReadCloser: res.Body, c: c, state: state}
			return nil
		},
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
			p.handleProxyError(c, cw, state, err)
		},
	}

	defer func() {
		rec := recover()
		if rec == nil {
			return
		}
		// ReverseProxy 在 body 复制失败时自行 panic(http.ErrAbortHandler)：
		// 此处补一次审计后继续上抛，由 gin Recovery 按 broken pipe 中止（不写 500）。
		if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			if !state.audited && !state.canceled && cw.committed &&
				!errors.Is(c.Request.Context().Err(), context.Canceled) {
				auditUpstreamError(c, errUpstreamBodyInterrupted)
			}
		}
		panic(rec)
	}()

	rp.ServeHTTP(cw, req)
}

// singleXFFTransport 把 X-Forwarded-For 收敛为单 IP，抵消 ReverseProxy 的自动追加。
type singleXFFTransport struct{ base http.RoundTripper }

func (t singleXFFTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		if i := strings.IndexByte(v, ','); i >= 0 {
			v = v[:i]
		}
		r.Header.Set("X-Forwarded-For", strings.TrimSpace(v))
	}
	return t.base.RoundTrip(r)
}

// handleProxyError 是 GW2 上游失败四分判定表的落点，顺序不可调换。
func (p *Proxy) handleProxyError(c *gin.Context, cw *committedResponseWriter, state *proxyState, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(c.Request.Context().Err(), context.Canceled) {
		// ③ 客户端取消：不写响应、不审计。
		state.canceled = true
		return
	}
	if cw.committed {
		// ④ 响应头已写出：无法再回 envelope，审计后截断。
		state.audited = true
		auditUpstreamError(c, err)
		panic(http.ErrAbortHandler)
	}
	state.audited = true
	auditUpstreamError(c, err)
	if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		// ② 单请求上游预算到期。
		abortWithEnvelope(c, apperr.ErrStatusGatewayTimeout)
		return
	}
	// ① 连接被拒 / DNS / TLS / 响应头前 EOF。
	abortWithEnvelope(c, apperr.ErrUpstreamUnavailable)
}

func isTimeoutError(err error) bool {
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) && ne.Timeout()
}

// applySessionCookie 是 GC55 的响应回程接线，**只**对四个 auth 端点生效：
// login / refresh 成功响应读取并原样恢复 body 后签发 SSR cookie；
// logout / change-password 响应清除 cookie。其余端点零拷贝流式转发。
func (p *Proxy) applySessionCookie(route Route, res *http.Response) error {
	if p.session == nil || route.Method != http.MethodPost {
		return nil
	}
	switch route.Pattern {
	case "/api/v1/auth/login", "/api/v1/auth/refresh":
		if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
			return nil // 仅成功响应才签发
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			return fmt.Errorf("proxy: read auth response body: %w", err)
		}
		// 原样恢复：字节与 Content-Length 均不变，客户端拿到的 body 与上游逐字一致。
		res.Body = io.NopCloser(bytes.NewReader(body))
		var payload struct {
			AccessToken string `json:"access_token"`
		}
		if json.Unmarshal(body, &payload) != nil || payload.AccessToken == "" {
			return nil
		}
		cookie, err := p.session.Issue(payload.AccessToken)
		if err != nil {
			// 签发失败不得改写下游成功响应：记 WARN 后原样透传（GC46 不写 token）。
			logger.LFromContext(res.Request.Context()).Warn("proxy: issue SSR cookie failed")
			return nil
		}
		res.Header.Add("Set-Cookie", cookie.String())
	case "/api/v1/auth/logout", "/api/v1/auth/change-password":
		res.Header.Add("Set-Cookie", p.session.Clear().String())
	}
	return nil
}