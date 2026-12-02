package proxy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restTargets 构造五个合法 REST 目标，供各用例按需覆写单个键。
func restTargets(addr string) map[string]string {
	return map[string]string{
		"user-svc":     addr,
		"product-svc":  addr,
		"order-svc":    addr,
		"sourcing-svc": addr,
		"notify-svc":   addr,
	}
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

func TestNewRESTClient_TargetKeys(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(map[string]string)
		wantErr bool
	}{
		{name: "五个键齐备", mutate: func(map[string]string) {}},
		{name: "缺 notify-svc", mutate: func(m map[string]string) { delete(m, "notify-svc") }, wantErr: true},
		{name: "缺 user-svc", mutate: func(m map[string]string) { delete(m, "user-svc") }, wantErr: true},
		{name: "多出 ca-svc", mutate: func(m map[string]string) { m["ca-svc"] = "localhost:8086" }, wantErr: true},
		{name: "空 map", mutate: func(m map[string]string) { clear(m) }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			targets := restTargets("localhost:8081")
			tt.mutate(targets)
			c, err := NewRESTClient(targets)
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, c)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, c)
		})
	}
}

func TestNewRESTClient_NilTargets(t *testing.T) {
	c, err := NewRESTClient(nil)
	require.Error(t, err)
	assert.Nil(t, c)
}

func TestRESTClient_BaseURLNormalization(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		want    string
		wantErr bool
	}{
		{name: "host:port 补 http", addr: "localhost:8081", want: "http://localhost:8081"},
		{name: "显式 http 保留", addr: "http://localhost:8081", want: "http://localhost:8081"},
		{name: "显式 https 保留", addr: "https://user-svc:8081", want: "https://user-svc:8081"},
		{name: "非法 scheme", addr: "ftp://localhost:8081", wantErr: true},
		{name: "含路径 base", addr: "http://localhost:8081/api", wantErr: true},
		{name: "含 query base", addr: "http://localhost:8081?x=1", wantErr: true},
		{name: "含 fragment base", addr: "http://localhost:8081#f", wantErr: true},
		{name: "含 userinfo base", addr: "http://u:p@localhost:8081", wantErr: true},
		{name: "根路径 base 归一为 origin", addr: "http://localhost:8081/", want: "http://localhost:8081"},
		{name: "空地址", addr: "", wantErr: true},
		{name: "只有 scheme", addr: "http://", wantErr: true},
		{name: "空白地址", addr: "   ", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			targets := restTargets("localhost:8081")
			targets["user-svc"] = tt.addr
			c, err := NewRESTClient(targets)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, c.base("user-svc").String())
		})
	}
}

// TestRESTClient_NoSecondTotalTimeout 守住「页面预算唯一」：出站客户端不得自带
// http.Client.Timeout，否则 SSR 的 UpstreamTimeout 之外会出现第二份不可见预算。
func TestRESTClient_NoSecondTotalTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c, err := NewRESTClient(restTargets(srv.URL))
	require.NoError(t, err)
	require.Zero(t, c.httpClient.Timeout, "RESTClient 不得设置与页面预算无关的总超时")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := c.Fetch(ctx, "user-svc", http.MethodGet, "/api/v1/users/me", "", nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestRESTClient_ErrorClassification(t *testing.T) {
	t.Run("连接拒绝映射 50200", func(t *testing.T) {
		c, err := NewRESTClient(restTargets(closedLocalAddr(t)))
		require.NoError(t, err)
		resp, err := c.Fetch(context.Background(), "order-svc", http.MethodGet, "/api/v1/orders", "", nil)
		require.Error(t, err)
		assert.Nil(t, resp)
		assert.True(t, errors.Is(err, apperr.ErrUpstreamUnavailable), "got %v", err)
		assert.Equal(t, 50200, appErrCode(t, err))
	})

	t.Run("DNS 失败映射 50200", func(t *testing.T) {
		// .invalid 为 RFC 2606 保留 TLD，解析必失败；即便本机 DNS 被拦截也仍是连接类错误。
		c, err := NewRESTClient(restTargets("http://gateway-nonexistent.invalid"))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err = c.Fetch(ctx, "user-svc", http.MethodGet, "/api/v1/users/me", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrUpstreamUnavailable), "got %v", err)
	})

	t.Run("TLS 握手失败映射 50200", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		// 客户端用默认根证书池，不信任 httptest 自签证书 → 握手必失败。
		c, err := NewRESTClient(restTargets(srv.URL))
		require.NoError(t, err)
		_, err = c.Fetch(context.Background(), "product-svc", http.MethodGet, "/api/v1/categories", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrUpstreamUnavailable), "got %v", err)
	})

	t.Run("响应头前 EOF 映射 50200", func(t *testing.T) {
		addr := rawServer(t, func(conn net.Conn) { _ = conn.Close() })
		c, err := NewRESTClient(restTargets(addr))
		require.NoError(t, err)
		_, err = c.Fetch(context.Background(), "sourcing-svc", http.MethodGet, "/api/v1/sourcing", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrUpstreamUnavailable), "got %v", err)
	})

	t.Run("响应头后 EOF 不改写为反代 envelope", func(t *testing.T) {
		addr := rawServer(t, func(conn net.Conn) {
			// 先读完请求头再响应：接收缓冲留有未读数据时 Close 会发 RST，
			// 可能丢弃已写出的响应头，使本用例偶发退化成「头前 EOF」。
			br := bufio.NewReader(conn)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if line == "\r\n" || line == "\n" {
					break
				}
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort")
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.CloseWrite() // 半关闭：客户端读到 headers + 截断 body 后得到干净 EOF
			}
			_ = conn.Close()
		})
		c, err := NewRESTClient(restTargets(addr))
		require.NoError(t, err)
		resp, err := c.Fetch(context.Background(), "notify-svc", http.MethodGet, "/api/v1/notifications", "", nil)
		require.NoError(t, err, "已收到响应头即视为成功取数")
		require.NotNil(t, resp)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		_, readErr := io.ReadAll(resp.Body)
		require.Error(t, readErr)
		assert.False(t, errors.Is(readErr, apperr.ErrUpstreamUnavailable), "头后 body 错误不得归 50200")
		assert.False(t, errors.Is(readErr, apperr.ErrStatusGatewayTimeout), "头后 body 错误不得归 50400")
	})

	t.Run("调用方取消原样返回", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(2 * time.Second)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		c, err := NewRESTClient(restTargets(srv.URL))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()
		_, err = c.Fetch(ctx, "order-svc", http.MethodGet, "/api/v1/orders", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, context.Canceled), "got %v", err)
		assert.False(t, errors.Is(err, apperr.ErrUpstreamUnavailable))
		assert.False(t, errors.Is(err, apperr.ErrStatusGatewayTimeout))
	})

	t.Run("父 deadline 到期映射 50400", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(2 * time.Second)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		c, err := NewRESTClient(restTargets(srv.URL))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err = c.Fetch(ctx, "order-svc", http.MethodGet, "/api/v1/orders", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrStatusGatewayTimeout), "got %v", err)
		assert.Equal(t, 50400, appErrCode(t, err))
	})

	t.Run("未知服务不发起请求", func(t *testing.T) {
		c, err := NewRESTClient(restTargets(closedLocalAddr(t)))
		require.NoError(t, err)
		_, err = c.Fetch(context.Background(), "ca-svc", http.MethodGet, "/api/v1/contracts", "", nil)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrInvalidParam), "got %v", err)
	})
}

func TestRESTClient_FetchPassthrough(t *testing.T) {
	var gotAuth, gotPath, gotQuery, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotMethod = r.Method
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":40400,"message":"not found"}`)
	}))
	t.Cleanup(srv.Close)

	c, err := NewRESTClient(restTargets(srv.URL))
	require.NoError(t, err)
	q := url.Values{"page": {"2"}, "page_size": {"20"}}
	resp, err := c.Fetch(context.Background(), "order-svc", http.MethodGet, "/api/v1/orders", "raw-token", q)
	require.NoError(t, err, "下游自返 4xx 不是出站错误")
	require.NotNil(t, resp)
	defer func() { _ = resp.Body.Close() }()

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"code":40400,"message":"not found"}`, string(body))
	assert.Equal(t, "Bearer raw-token", gotAuth, "出站适配器统一加 Bearer 前缀")
	assert.Equal(t, "/api/v1/orders", gotPath)
	assert.Equal(t, "page=2&page_size=20", gotQuery)
	assert.Equal(t, http.MethodGet, gotMethod)
}

func TestRESTClient_EmptyBearerOmitsAuthorization(t *testing.T) {
	var hasAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasAuth = r.Header["Authorization"]
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c, err := NewRESTClient(restTargets(srv.URL))
	require.NoError(t, err)
	resp, err := c.Fetch(context.Background(), "product-svc", http.MethodGet, "/api/v1/categories", "", nil)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.False(t, hasAuth, "匿名取数不得注入空 Bearer 头")
}

// appErrCode 取出错误链上的业务码；非 AppError 返回 0 以便断言失败时可见差异。
func appErrCode(t *testing.T, err error) int {
	t.Helper()
	if ae, ok := errors.AsType[apperr.AppError](err); ok {
		return ae.Code
	}
	return 0
}