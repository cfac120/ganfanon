package proxy

import (
	"context"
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

// disableKeepAlives 关闭测试客户端的 keep-alive（flaky 修复，2026-12-05 实测）。
//
// 背景：rawServer 只 Accept 一条连接（本文件下方），而 newRESTTransport() 带空闲连接池
// （restMaxIdleConns / restMaxIdleConnsPerHost / restIdleConnTimeout）。一旦 Transport 在同一
// host:port 上留有空闲连接（或发起第二条连接），裸服务会把响应写到「不该写」的那条连接上，
// 被 Go 的 http.Transport 判为 unsolicited 丢弃 —— CI 日志实证：
//
//	Unsolicited response received on idle HTTP channel starting with
//	"HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n...\r\n{\"partial\":"
//
// 反代随即看到连接错误并改写 502 envelope，使 TestProxy_HeadersThenUpstreamBreakTruncates
// 在 CI（-race + 2 vCPU）下随机失败（本地连跑 5 次全过）。
//
// 只改测试辅助：**生产路径的 newRESTTransport() 连接池配置保持原样**。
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
