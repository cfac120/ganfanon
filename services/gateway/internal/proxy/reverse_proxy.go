// Package proxy 承载 gateway 业务端口的反代面：§九 路由表与匹配、REST 反代、客户端 IP 归一、
// CORS、安全响应头、请求体上限、静态资源、admin 探针路由与本地错误信封出口
// （GW2 / GW15 / GW17 / GC49 / GC53）。内容协商与 SSR 渲染不在此处，在组合根 internal/router。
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

// MaxUpstreamTimeout 是 GC53 的 WriteTimeout（30s），cmd 的 http.Server.WriteTimeout 与
// UPSTREAM_TIMEOUT 上界校验都引用它：单请求上游预算必须严格小于 WriteTimeout，
// 否则 504 envelope 自身会写在已被服务端关闭的连接上。
// maxAuthResponseBytes 限制 login/refresh 响应回程签发 cookie 时的内存缓冲上限（1MiB）。
const (
	MaxUpstreamTimeout   = 30 * time.Second
	maxAuthResponseBytes = 1 << 20
)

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
// 也不做内容协商与 SSR 渲染（组件 07）：二者在组合根 internal/router 的本地分派器。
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
	if cfg.UpstreamTimeout >= MaxUpstreamTimeout {
		return nil, fmt.Errorf("proxy: UPSTREAM_TIMEOUT 必须小于 %s（GC53 WriteTimeout）", MaxUpstreamTimeout)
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

// ctxKeyResolvedRoute 是单请求内路由解析结果的唯一缓存键：
// ResolveRoute 的线性扫描在 CORS、角色门禁、本地分派等处共用一次结果。
const ctxKeyResolvedRoute = "gateway_resolved_route"

type cachedRoute struct {
	route Route
	ok    bool
}

// ResolveRouteCtx 解析当前请求路由并缓存于 gin.Context，避免单请求热路径重复切分与线性扫描。
func ResolveRouteCtx(c *gin.Context) (Route, bool) {
	if v, exists := c.Get(ctxKeyResolvedRoute); exists {
		if cr, ok := v.(cachedRoute); ok {
			return cr.route, cr.ok
		}
	}
	route, ok := ResolveRoute(c.Request.Method, c.Request.URL.Path)
	c.Set(ctxKeyResolvedRoute, cachedRoute{route: route, ok: ok})
	return route, ok
}

// Handler 是轮询豁免组与本地分派器共用的反代终端：路由解析得到即原样反代，
// 解析不到回 404 envelope。GW12 的内容协商（HTML 表示交本地 SSR）与 dead-letters
// 非法 {service} 的 400 都在组合根 internal/router 的本地分派器，不在此处。
func (p *Proxy) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		route, ok := ResolveRouteCtx(c)
		if !ok {
			AbortWithEnvelope(c, apperr.ErrNotFound)
			return
		}
		p.serveProxy(c, route)
	}
}

// Forward 无条件把当前请求反代到 route 的目标服务，不做内容协商：供组合根在页面表路径
// 对该端无 HTML 表示时输出 JSON（GW12③），或在未登记 HTML 表示时回退反代。
// gateway 自有路由与 dead-letters 形态（Target 为空）不在转发范围，回 404 envelope。
func (p *Proxy) Forward(c *gin.Context, route Route) {
	if route.Target == "" || route.Target == TargetGateway {
		AbortWithEnvelope(c, apperr.ErrNotFound)
		return
	}
	p.serveProxy(c, route)
}

// IsHXRequest 报告是否为 HTMX 请求：HX-Request 头为 true（大小写不敏感）。
func IsHXRequest(c *gin.Context) bool {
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

// maxCashierPaymentNoLen 是收银台路径段的长度上限：远宽于 PAY1 登记的 21 字符单号，
// 只用于挡住超长段，不在此复制 PAY1 的生成格式（格式是否前移校验属需求口径，交 code-review-prompt.md）。
const maxCashierPaymentNoLen = 64

// validCashierPaymentNo 只放行单段字母数字与 -/_：
// Go 的 http.Transport 与 gin 都不规范化 URL.Path，链上一旦引入路径规范化中间件，
// ".." / 编码斜杠等段就可能改变上游请求路径语义（GR108）。在入口显式收紧后，
// 不再依赖「下游不做路径规范化」这一隐含前提；归属校验仍由 OR19 负责。
func validCashierPaymentNo(s string) bool {
	if s == "" || len(s) > maxCashierPaymentNoLen {
		return false
	}
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// CashierJSON 以反代形态输出收银台页的 JSON 表示（GW12「直接返回 OR19 的取数字段集，不包 HTML」）：
// 状态码与 body 原样透传（归属拒绝的 404 等由下游决定），上游失败沿用 GW2 的 502 / 504 分流。
// 角色门禁（C）已由组合根在调用前完成。
func (p *Proxy) CashierJSON(c *gin.Context) {
	paymentNo := strings.TrimPrefix(c.Request.URL.Path, cashierPagePrefix)
	if !validCashierPaymentNo(paymentNo) {
		AbortWithEnvelope(c, apperr.ErrNotFound)
		return
	}
	p.forward(c, "order-svc", cashierUpstreamPrefix+paymentNo, func(*http.Response) error { return nil })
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
		AbortWithEnvelope(c, apperr.ErrNotFound)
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
			p.handleProxyError(c, cw, state, err, ctx)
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
// upstreamCtx 是单次反代派生的预算 ctx：504 只认它的 deadline 到期（或 err 链含
// context.DeadlineExceeded），不认 net.Error.Timeout() 型阶段超时（2026-12-02 收敛）。
func (p *Proxy) handleProxyError(c *gin.Context, cw *committedResponseWriter, state *proxyState, err error, upstreamCtx context.Context) {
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
	// ② 504 只认整体 UPSTREAM_TIMEOUT 预算到期（GW2）。
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(upstreamCtx.Err(), context.DeadlineExceeded) {
		AbortWithEnvelope(c, apperr.ErrStatusGatewayTimeout)
		return
	}
	// ① 连接被拒 / DNS / TLS / 响应头前 EOF，以及非预算驱动的阶段超时。
	AbortWithEnvelope(c, apperr.ErrUpstreamUnavailable)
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
		body, err := io.ReadAll(io.LimitReader(res.Body, maxAuthResponseBytes+1))
		if err != nil {
			_ = res.Body.Close()
			return fmt.Errorf("proxy: read auth response body: %w", err)
		}
		if int64(len(body)) > maxAuthResponseBytes {
			// 超出缓冲上限时不再继续吞入内存，拼接剩余流原样透传且跳过 cookie 签发。
			res.Body = struct {
				io.Reader
				io.Closer
			}{Reader: io.MultiReader(bytes.NewReader(body), res.Body), Closer: res.Body}
			logger.LFromContext(res.Request.Context()).Warn("proxy: auth response body exceeds cookie inspection limit")
			return nil
		}
		_ = res.Body.Close()
		// 原样恢复：字节与 Content-Length 均不变，客户端拿到的 body 与上游逐字一致。
		res.Body = io.NopCloser(bytes.NewReader(body))
		var payload struct {
			AccessToken string `json:"access_token"`
		}
		if json.Unmarshal(body, &payload) != nil || payload.AccessToken == "" {
			return nil
		}
		cookie, err := p.session.Issue(res.Request.Context(), payload.AccessToken)
		if err != nil {
			// 签发失败不得改写下游成功响应：记 WARN 后原样透传（GC46 不写 token）。
			logger.LFromContext(res.Request.Context()).Warn("proxy: issue SSR cookie failed")
			return nil
		}
		res.Header.Add("Set-Cookie", cookie.String())
	case "/api/v1/auth/logout", "/api/v1/auth/change-password":
		if res.StatusCode >= http.StatusOK && res.StatusCode < http.StatusMultipleChoices {
			res.Header.Add("Set-Cookie", p.session.Clear().String())
		}
	}
	return nil
}
