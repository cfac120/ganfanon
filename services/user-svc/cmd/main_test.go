package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadyGateHandler_RequestBodyLimit(t *testing.T) {
	var nextCalls int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&nextCalls, 1)
		w.WriteHeader(http.StatusOK)
	})
	handler := readyGateHandler(&atomic.Bool{}, next)

	t.Run("HTTP/1.1 超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("未知长度小请求放行", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ContentLength = -1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, int32(1), atomic.LoadInt32(&nextCalls),
			"chunked/未知长度请求必须交由 MaxBytesReader 流式限制")
	})

	t.Run("未知长度超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register",
			strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)))
		req.ContentLength = -1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("h2c REST 超限 413", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader("x"))
		req.ProtoMajor, req.ProtoMinor = 2, 0
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Zero(t, atomic.LoadInt32(&nextCalls))
	})

	t.Run("h2c gRPC 由 MaxRecvMsgSize 限制", func(t *testing.T) {
		atomic.StoreInt32(&nextCalls, 0)
		req := httptest.NewRequest(http.MethodPost, "/ceramic_trade.user.v1.UserService/GetUser", strings.NewReader("x"))
		req.ProtoMajor, req.ProtoMinor = 2, 0
		req.Header.Set("Content-Type", "application/grpc")
		req.ContentLength = maxRequestBodyBytes + 1
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, int32(1), atomic.LoadInt32(&nextCalls))
	})
}

func setupUserSvcConfigTest(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	envs := map[string]string{
		"MYSQL_HOST": "127.0.0.1", "MYSQL_PORT": "3306", "MYSQL_USER": "root",
		"MYSQL_PASSWORD": "pw", "DB_NAME": "user_db", "REDIS_ADDR": "127.0.0.1:6379",
		"JWT_SECRET": "0123456789012345678901234567890123456789012", "KAFKA_BROKERS": "127.0.0.1:9094",
	}
	for env, value := range envs {
		t.Setenv(env, value)
	}
	for _, binding := range [][2]string{
		{"mysql.host", "MYSQL_HOST"}, {"mysql.port", "MYSQL_PORT"},
		{"mysql.user", "MYSQL_USER"}, {"mysql.password", "MYSQL_PASSWORD"},
		{"mysql.name", "DB_NAME"}, {"redis.addr", "REDIS_ADDR"},
		{"jwt.secret", "JWT_SECRET"}, {"kafka.brokers", "KAFKA_BROKERS"},
	} {
		require.NoError(t, config.BindEnv(binding[0], binding[1]))
	}
}

func TestLoadSvcConfig_TrustedProxyCIDRs(t *testing.T) {
	base := &config.BaseConfig{DB: config.DBConfig{Name: "user_db"}}
	t.Run("默认仅信任回环地址", func(t *testing.T) {
		setupUserSvcConfigTest(t)
		cfg, err := loadSvcConfig(base)
		require.NoError(t, err)
		require.Len(t, cfg.TrustedProxyCIDRs, 2)
		assert.Equal(t, "127.0.0.1/32", cfg.TrustedProxyCIDRs[0].String())
		assert.Equal(t, "::1/128", cfg.TrustedProxyCIDRs[1].String())
	})
	t.Run("覆盖 IPv4 与 IPv6 网段", func(t *testing.T) {
		setupUserSvcConfigTest(t)
		t.Setenv("TRUSTED_PROXY_CIDRS", "10.20.0.0/16, 2001:db8::/32")
		cfg, err := loadSvcConfig(base)
		require.NoError(t, err)
		require.Len(t, cfg.TrustedProxyCIDRs, 2)
		assert.True(t, cfg.TrustedProxyCIDRs[0].Contains(netip.MustParseAddr("10.20.3.4")))
		assert.True(t, cfg.TrustedProxyCIDRs[1].Contains(netip.MustParseAddr("2001:db8::1")))
	})
	for _, raw := range []string{"not-a-cidr", "10.0.0.0/24, bad"} {
		t.Run("非法配置 "+raw, func(t *testing.T) {
			setupUserSvcConfigTest(t)
			t.Setenv("TRUSTED_PROXY_CIDRS", raw)
			_, err := loadSvcConfig(base)
			require.ErrorContains(t, err, "TRUSTED_PROXY_CIDRS")
		})
	}
	t.Run("空白配置解析为不信任任何代理", func(t *testing.T) {
		prefixes, err := parseTrustedProxyCIDRs(" ")
		require.NoError(t, err)
		assert.Empty(t, prefixes)
	})
}

// TestNewHTTPServer_Protocols — HTTP1 + h2c 双协议与四项超时（GC53）。
// 回归守卫：Protocols 是位掩码，非 nil 时服务端完全按用户位集判定，
// 零值不含 HTTP1；只置 UnencryptedHTTP2 会让 HTTP/1.1 被直接关连接。
func TestNewHTTPServer_Protocols(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	require.NotNil(t, srv.Protocols)
	assert.True(t, srv.Protocols.HTTP1(), "REST 与 compose healthcheck 走 HTTP/1.1，必须开启")
	assert.True(t, srv.Protocols.UnencryptedHTTP2(), "同端口 gRPC 需要 h2c")
	assert.Equal(t, 5*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 30*time.Second, srv.ReadTimeout)
	assert.Equal(t, 30*time.Second, srv.WriteTimeout)
	assert.Equal(t, 120*time.Second, srv.IdleTimeout)
}

// TestNewHTTPServer_ServesHTTP1 端到端证明 HTTP/1.1 不被 reset（位断言之外的行为守卫）。
func TestNewHTTPServer_ServesHTTP1(t *testing.T) {
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	client := &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: false,
		TLSClientConfig:   nil,
	}}
	resp, err := client.Get("http://" + ln.Addr().String() + "/health")
	require.NoError(t, err, "HTTP/1.1 请求不得被 connection reset")
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/1.1", resp.Proto)
}
