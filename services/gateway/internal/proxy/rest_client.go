package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/gateway/internal/urlx"
)

// 出站连接池上限。gateway 是所有浏览器流量的汇聚点，空闲连接不设上限会在
// 下游滚动发布时堆积大量半死连接；这里只限制池大小，不设任何与页面预算无关的超时。
const (
	restMaxIdleConns        = 100
	restMaxIdleConnsPerHost = 20
	restIdleConnTimeout     = 90 * time.Second
)

// RESTClient 是 gateway 全部出站 REST 取数的共享事实源：反代、Dashboard 品类补全、
// webrender 的公共 CurrentUser 与页面数据都经它发起（GW6 / GW9 / OR19）。
//
// 刻意不做的事：
//   - 不设 http.Client.Timeout——单请求预算由调用方传入的 ctx 唯一决定（页面侧为
//     UpstreamTimeout），第二份总超时会让 SSR 的共享 deadline 失去意义；
//   - 不自动重试——重试语义属 gRPC 幂等调用（grpcx.WithRetryable），REST 侧盲重试
//     会放大下游压力；
//   - 不读 env、不记录 Authorization（GC46）。
//
// response body 的关闭责任归调用方。
type RESTClient struct {
	bases      map[string]*url.URL
	httpClient *http.Client
}

// NewRESTClient 校验并归一五个下游地址。键必须恰为 RESTServices：多出或缺少都属
// 装配错误，启动期 fail-fast，避免运行期才发现某下游无目标。
func NewRESTClient(targets map[string]string) (*RESTClient, error) {
	bases := make(map[string]*url.URL, len(RESTServices))
	for _, svc := range RESTServices {
		raw, ok := targets[svc]
		if !ok {
			return nil, fmt.Errorf("rest client: missing target for %s", svc)
		}
		base, err := normalizeBaseURL(raw)
		if err != nil {
			return nil, fmt.Errorf("rest client: %s: %w", svc, err)
		}
		bases[svc] = base
	}
	for svc := range targets {
		if _, ok := bases[svc]; !ok {
			return nil, fmt.Errorf("rest client: unknown target %q (gateway 只调用五个 REST 下游)", svc)
		}
	}
	return &RESTClient{
		bases:      bases,
		httpClient: &http.Client{Transport: tracePropagatingTransport{base: newRESTTransport()}},
	}, nil
}

// base 返回已归一的下游 base URL；未知服务返回 nil。反代与 SSR 共用同一份归一结果。
func (c *RESTClient) base(service string) *url.URL {
	return c.bases[service]
}

// Fetch 以终端用户身份向下游发起一次取数，返回任何 HTTP 状态的真实 response。
//
// bearer 为**不带 "Bearer " 前缀的原 token**，前缀在此统一加；空串表示匿名取数，
// 不注入 Authorization 头。下游自返的 4xx/5xx 不是出站错误，原样交给调用方透传。
// 连接类故障映射 ErrUpstreamUnavailable（50200），未收到响应头前的 deadline 映射
// ErrStatusGatewayTimeout（50400），调用方取消原样返回 context.Canceled。
func (c *RESTClient) Fetch(ctx context.Context, service, method, path, bearer string, query url.Values) (*http.Response, error) {
	base := c.bases[service]
	if base == nil {
		return nil, apperr.ErrInvalidParam.WithMessage("unknown upstream service: " + service)
	}
	if path == "" {
		return nil, apperr.ErrInvalidParam.WithMessage("empty upstream path")
	}
	target := *base
	target.Path = ensureLeadingSlash(path)
	target.RawQuery = query.Encode()

	req, err := http.NewRequestWithContext(ctx, method, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("rest client: build request for %s: %w", service, err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Do 只在未拿到响应头时返回错误；头后的 body 读取错误由调用方处理，
		// 不在此改写成反代 envelope（GW2 ④）。
		return nil, classifyTransportError(err)
	}
	return resp, nil
}

// normalizeBaseURL 把 GC43 注入的地址归一为 scheme://host[:port] 形态的 origin。
// 无 scheme 补 http://（集群内明文）；只接受 http/https；拒绝带路径 / query /
// userinfo 的 base——反代必须原样保留请求路径，base 带路径会让拼接结果与 §九 不符。
func normalizeBaseURL(raw string) (*url.URL, error) {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return nil, errors.New("empty address")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := urlx.ParseHTTPURL(addr)
	if err != nil {
		switch {
		case errors.Is(err, urlx.ErrScheme):
			return nil, fmt.Errorf("unsupported scheme %q (只允许 http / https)", u.Scheme)
		case errors.Is(err, urlx.ErrNoHost):
			return nil, errors.New("missing host")
		default:
			return nil, fmt.Errorf("parse address: %w", err)
		}
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("base address must be an origin, got path %q", u.Path)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("base address must not contain a query")
	}
	if u.User != nil {
		return nil, errors.New("base address must not contain userinfo")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return nil, errors.New("base address must not contain a fragment")
	}
	u.Path = ""
	return u, nil
}

func ensureLeadingSlash(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	return "/" + path
}

// classifyTransportError 是 SSR / Dashboard 主动 REST 取数的连接错误分类点（GW9）。
// 顺序不可调换：取消优先；整体预算到期（context.DeadlineExceeded）才归 504；其余一律
// 归 502——连接被拒 / DNS / TLS 握手失败 / 响应头前断开，以及非预算驱动的 net.Error
// 阶段超时，按 GW2 ① 都属「上游不可达」，不得升格为 504（2026-12-02 收敛）。
// 原始 cause 以 %w 保留供日志定位，对外 envelope 只取 AppError 文案。
func classifyTransportError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", apperr.ErrStatusGatewayTimeout, err)
	}
	return fmt.Errorf("%w: %w", apperr.ErrUpstreamUnavailable, err)
}

// newRESTTransport 构造受限连接池。Proxy 保持 nil：下游是集群内服务，
// 不得继承宿主机 HTTP_PROXY；DialContext / TLSHandshakeTimeout / ResponseHeaderTimeout
// 一律不设，全部由调用方 ctx 的 deadline 驱动。
func newRESTTransport() *http.Transport {
	return &http.Transport{
		MaxIdleConns:        restMaxIdleConns,
		MaxIdleConnsPerHost: restMaxIdleConnsPerHost,
		IdleConnTimeout:     restIdleConnTimeout,
	}
}

// tracePropagatingTransport 按 OT2 / OT3 在出站 HTTP 请求头注入当前 span context 的
// W3C traceparent / tracestate：全局传播器由 pkg/otelx 固定为 TraceContext，与 otelgin /
// otelgrpc 同一口径，不自建 propagator 副本。入站 span 由 otelgin 建立并随 ctx 传到出站
// 请求（反代经 c.Request.WithContext、SSR / Dashboard 取数经 Fetch 的 ctx），故下游 REST 的
// server span 以 gateway 的 server span 为父节点。ctx 无有效 span（tracer 降级 noop 或
// 非请求路径）时 Inject 不写任何头，调用方原头原样保留。
type tracePropagatingTransport struct{ base http.RoundTripper }

func (t tracePropagatingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	otel.GetTextMapPropagator().Inject(r.Context(), propagation.HeaderCarrier(r.Header))
	return t.base.RoundTrip(r)
}
