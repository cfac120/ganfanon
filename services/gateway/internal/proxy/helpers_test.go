package proxy

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// defaultTestTimeout 是测试用的单请求上游预算（生产默认 25s，GC43）。
const defaultTestTimeout = 25 * time.Second

// newTestProxy 构造一个只填必要字段的 Proxy。
func newTestProxy(t *testing.T, cfg ProxyConfig) *Proxy {
	t.Helper()
	if cfg.Targets == nil {
		cfg.Targets = restTargets("localhost:8081")
	}
	if cfg.UpstreamTimeout == 0 {
		cfg.UpstreamTimeout = defaultTestTimeout
	}
	p, err := NewProxy(cfg)
	require.NoError(t, err)
	disableKeepAlives(p.rest)
	return p
}

// disableKeepAlives 关闭测试客户端的 keep-alive（2026-12-05 实测）。
//
// 背景：newRESTTransport() 带空闲连接池（restMaxIdleConns / restMaxIdleConnsPerHost /
// restIdleConnTimeout），而 rawServer 只 Accept 一条连接；关闭 keep-alive 让每次请求独立建连，
// 消除「裸服务把响应写到 Transport 复用的空闲连接上」的干扰（CI 日志曾出现
// `Unsolicited response received on idle HTTP channel starting with "HTTP/1.1 200 OK ..."`）。
//
// ⚠️ 它**不是** TestProxy_HeadersThenUpstreamBreakTruncates 的根因修复——真正的根因是
// rawServer 不读请求导致 conn.Close() 发 RST（见 drainRequest）；本项作为连接隔离保留。
func disableKeepAlives(c *RESTClient) {
	if tr, ok := c.httpClient.Transport.(*http.Transport); ok {
		tr.DisableKeepAlives = true
	}
}

// restTargets 构造五个合法 REST 目标（键取自 RESTServices），供各用例按需覆写单个键。
func restTargets(addr string) map[string]string {
	targets := make(map[string]string, len(RESTServices))
	for _, svc := range RESTServices {
		targets[svc] = addr
	}
	return targets
}

// closedLocalAddr 返回一个已关闭的本地监听地址：后续 dial 必得 connection refused，
// 不依赖外部网络，分类用例因此可确定性复现。
func closedLocalAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

// drainRequest 读完一个 HTTP 请求（头 + body），避免 conn.Close() 时接收缓冲留有未读数据
// 导致 Linux 发 **RST** 而非 FIN —— 已写出的响应会被丢弃，客户端读到
// `read tcp ...: read: connection reset by peer`，使「响应头后断开」的用例退化成 502。
//
// 同源防护已有先例：rest_client_test.go 的 testRESTClientEOFAfterHeaders 注释
// 「接收缓冲留有未读数据时 Close 会发 RST，可能丢弃已写出的响应头」。
//
// **不在 rawServer 内统一调用**：testRESTClientEOFAfterHeaders 的 fn 自己要读请求头，
// 统一 drain 会让它读不到；故由需要「响应头后断开」语义的用例显式调用。
func drainRequest(conn net.Conn) {
	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
}

// rawServer 起一个只处理一条连接的裸 TCP 服务，由 fn 决定写什么字节。
// 用于构造「响应头前 EOF」「响应头后 EOF」这类 net/http 客户端无法用 httptest 表达的场景。
func rawServer(t *testing.T, fn func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		conn, acceptErr := l.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		fn(conn)
	}()
	return l.Addr().String()
}

// SSR cookie 测试密钥：cookieTestSecret 供测试 JWT 签发与验签，cookieTestKey 经 base64 后作 cookie HMAC 密钥（32B）。
const (
	cookieTestSecret = "0123456789abcdef0123456789abcdef"
	cookieTestKey    = "0123456789abcdef0123456789abcdef"
)

// noRevocation 是 gateway 侧测试用的吊销检查替身（恒未吊销）。
type noRevocation struct{}

func (noRevocation) RevokedAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

// serveProxy 用根 catch-all 挂载 Handler，让 ResolveRoute 的优先级判据成为唯一匹配面。
// 不用 NoRoute：gin 的 serveErrorWithStatus 会在 handler 未写响应时补默认 "404 page not found"
// 纯文本体，污染「客户端取消不写响应」的断言。
func serveProxy(t *testing.T, p *Proxy, req *http.Request, pre ...gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Any("/*path", append(pre, p.Handler())...)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}
