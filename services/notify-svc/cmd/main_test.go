package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/handler"
)

// TestMongoChecker — GC1 / H4：readiness 唯一 checker 名为 mongodb，
// 经注入的 ping 函数可测成功 / 失败两分支与响应体形态。
func TestMongoChecker(t *testing.T) {
	require.Equal(t, "mongodb", mongoChecker{}.Name())

	gin.SetMode(gin.TestMode)
	cases := []struct {
		name     string
		pingErr  error
		wantCode int
		wantBody string
	}{
		{"healthy", nil, http.StatusOK, ""},
		{"unhealthy", errors.New("connection refused"), http.StatusServiceUnavailable, "mongodb: connection refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := gin.New()
			var shut atomic.Bool
			r.GET("/ready", handler.ReadyGateHandler(&shut, health.ReadyHandler(mongoChecker{
				ping: func(context.Context) error { return c.pingErr },
			})))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
			require.Equal(t, c.wantCode, w.Code)
			if c.wantBody != "" {
				require.Contains(t, w.Body.String(), `"status":"not ready"`)
				require.Contains(t, w.Body.String(), c.wantBody)
			}
		})
	}
}

// TestReadyGateHandler — GC53 ①：门闸置位后 /ready 立即 503，其余透传。
func TestReadyGateHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var shut atomic.Bool
	var passed atomic.Bool
	r := gin.New()
	r.GET("/ready", handler.ReadyGateHandler(&shut, func(c *gin.Context) {
		passed.Store(true)
		c.Status(http.StatusOK)
	}))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.True(t, passed.Load())

	shut.Store(true)
	passed.Store(false)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.False(t, passed.Load(), "门闸置位后不得透传")
}

// TestNewHTTPServer — GC53：四项超时 5s / 30s / 30s / 120s。
func TestNewHTTPServer(t *testing.T) {
	srv := newHTTPServer(":8089", http.NotFoundHandler())
	// Addr 必须落到 server 上：缺省时 ListenAndServe 会绑 :80（D8 真实起服曾暴露）。
	require.Equal(t, ":8089", srv.Addr)
	require.Equal(t, 5*time.Second, srv.ReadHeaderTimeout)
	require.Equal(t, 30*time.Second, srv.ReadTimeout)
	require.Equal(t, 30*time.Second, srv.WriteTimeout)
	require.Equal(t, 120*time.Second, srv.IdleTimeout)
}

// recordingStopper / recordingCloser 记录停机步骤顺序。
type recordingStopper struct{ order *[]string }

func (r recordingStopper) Stop()  { *r.order = append(*r.order, "consumer") }
func (r recordingStopper) Abort() {}

type recordingCloser struct{ order *[]string }

func (r recordingCloser) CloseAll(code int, reason string) {
	*r.order = append(*r.order, "ws")
	if code != 1001 || reason != "going away" {
		panic("unexpected close args")
	}
}

// TestGracefulShutdownOrder — GC53：/ready 503 → HTTP 排空 → consumer 排空并 commit →
// WS 关闭帧 1001 going away。顺序不可颠倒；链在硬超时内完成即无错误。
func TestGracefulShutdownOrder(t *testing.T) {
	var order []string
	var shut atomic.Bool
	srv := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	base := "http://" + ln.Addr().String()
	r, err := http.Get(base + "/x")
	require.NoError(t, err)
	_ = r.Body.Close()

	require.NoError(t, gracefulShutdown(&shut, srv, recordingStopper{&order}, recordingCloser{&order}, 2*time.Second))

	require.True(t, shut.Load(), "门闸须先置位（/ready 立即 503）")
	require.Equal(t, []string{"consumer", "ws"}, order, "HTTP 排空后才停 consumer，最后才关 WS")
	_, err = http.Get(base + "/x")
	require.Error(t, err, "Shutdown 后不再接受新连接")
}

// blockingStopper 模拟消费端排空卡死，直到硬超时 Abort 取消在途处理。
type blockingStopper struct{ release chan struct{} }

func (b blockingStopper) Stop()  { <-b.release }
func (b blockingStopper) Abort() { close(b.release) }

// TestGracefulShutdown_ForcedTimeout — GC53 ⑦：整条关停链套硬超时。消费端排空卡死时
// 到点 Abort 在途处理，HTTP 立即关闭；仍须等 Stop 返回与 WS 关闭帧 1001 完成后才能返回，
// 证明调用方返回后释放依赖不会与后台排空并发。排空预算给足 1h，排除 grace 到点的干扰。
func TestGracefulShutdown_ForcedTimeout(t *testing.T) {
	testutil.ObserverLogger(t) // 强制收尾路径落 WARN
	orig := shutdownHardTimeout
	shutdownHardTimeout = func(time.Duration) time.Duration { return 50 * time.Millisecond }
	t.Cleanup(func() { shutdownHardTimeout = orig })

	var order []string
	var shut atomic.Bool
	srv := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	base := "http://" + ln.Addr().String()

	err = gracefulShutdown(&shut, srv, blockingStopper{release: make(chan struct{})}, recordingCloser{&order}, time.Hour)
	require.Error(t, err)
	require.Contains(t, err.Error(), "forced shutdown after grace timeout")
	require.True(t, shut.Load(), "门闸须先置位")

	require.Equal(t, []string{"ws"}, order, "Abort 后仍须完成 WS 关闭帧 1001")
	_, err = http.Get(base + "/x")
	require.Error(t, err, "强制收尾后 HTTP 已关闭")
}

// TestShutdownHardTimeoutFitsPodGrace — 硬超时默认值须留在 Pod 的 grace 之内：
// helm values 为 preStop 5s + terminationGracePeriodSeconds 65s，SHUTDOWN_GRACE 默认 25s。
func TestShutdownHardTimeoutFitsPodGrace(t *testing.T) {
	const preStop, podGrace = 5 * time.Second, 65 * time.Second
	got := shutdownHardTimeout(25 * time.Second)
	require.Equal(t, 55*time.Second, got)
	require.Less(t, preStop+got, podGrace, "preStop + 硬超时须 < terminationGracePeriodSeconds")
}

// TestRequestLimitHandler_WSUpgradeUnaffected — 请求体上限包装挂在根 handler 上，会一并经过
// `/ws/chat` 的升级请求：握手、Hijack 与升级后的帧读写不得受影响（上限只约束 HTTP 请求体，
// 不覆盖 WS 帧，N30 ①）。
func TestRequestLimitHandler_WSUpgradeUnaffected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	r := gin.New()
	r.GET("/ws/chat", func(c *gin.Context) {
		ws, err := up.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		ws.SetReadLimit(64 << 10)
		mt, msg, err := ws.ReadMessage()
		if err != nil {
			return
		}
		_ = ws.WriteMessage(mt, msg) // 回显
	})
	srv := httptest.NewServer(requestLimitHandler(r))
	defer srv.Close()

	ws, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/chat", nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err, "经包装后的 WS 握手须成功")
	defer func() { _ = ws.Close() }()

	require.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte("ping")))
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, got, err := ws.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, "ping", string(got), "升级后的帧读写不受影响")
}

// TestLimitRequestBody — GC53 413 口径（R280-2）：超限由 HTTP 层拦下——**空体 413、
// 不进 handler、不产生业务 code**。已知长度直接拒绝；未知长度（chunked）读完判定；
// 未超限正常进入 handler 且 body 回填后可读。
func TestLimitRequestBody(t *testing.T) {
	var hits atomic.Int64
	var lastLen atomic.Int64
	// handler 跑在服务端 goroutine：读错误经 channel 带回测试 goroutine 再断言（require 的 FailNow
	// 只能在测试 goroutine 调用，否则得不到清晰的失败）。
	handlerErrs := make(chan error, 8)
	h := requestLimitHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			select {
			case handlerErrs <- err:
			default:
			}
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
		lastLen.Store(int64(len(body)))
		_, _ = w.Write([]byte("ok"))
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()

	post := func(t *testing.T, body io.Reader) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL, body)
		require.NoError(t, err)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(raw)
	}
	exact := bytes.Repeat([]byte("a"), maxRequestBody)

	cases := []struct {
		name       string
		body       io.Reader
		wantStatus int
		wantHits   int64
		wantLen    int64 // 进入 handler 时下游读到的 body 长度（验证回填完整）
	}{
		{"known_length_over", bytes.NewReader(bytes.Repeat([]byte("a"), maxRequestBody+1)), http.StatusRequestEntityTooLarge, 0, 0},
		{"unknown_length_over", struct{ io.Reader }{bytes.NewReader(bytes.Repeat([]byte("a"), maxRequestBody+1))}, http.StatusRequestEntityTooLarge, 0, 0},
		{"known_length_exact_limit", bytes.NewReader(exact), http.StatusOK, 1, int64(maxRequestBody)},
		{"unknown_length_under", struct{ io.Reader }{bytes.NewReader([]byte("small"))}, http.StatusOK, 1, int64(len("small"))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := hits.Load()
			status, body := post(t, c.body)
			require.Equal(t, c.wantStatus, status)
			require.Equal(t, c.wantHits, hits.Load()-before, "超限不得进入 handler")
			if c.wantStatus == http.StatusRequestEntityTooLarge {
				require.Empty(t, body, "413 响应体为空、无业务 code")
			} else {
				require.Equal(t, "ok", body)
				require.Equal(t, c.wantLen, lastLen.Load(), "未超限的 body 完整回填，下游可读")
			}
			select {
			case err := <-handlerErrs:
				t.Fatalf("handler 读 body 失败: %v", err)
			default:
			}
		})
	}
}

// TestDatabaseFromURI — GC43：库名取自 MONGO_URI 本身（单主机 / 多主机 / SRV 均可）；
// 解析失败时错误文本不得回显 URI 及其任何片段——URI 内嵌数据库口令，上层以 zap.Error 落盘（GC46）。
func TestDatabaseFromURI(t *testing.T) {
	const pw = "PLACEHOLDER_PW_NOT_A_REAL_SECRET" // 占位串：仅用于断言错误文本不回显
	t.Run("database_name_from_uri", func(t *testing.T) {
		for _, c := range []struct{ name, uri, want string }{
			{"single_host", "mongodb://app:" + pw + "@mongo:27017/notify_db?authSource=notify_db", "notify_db"},
			{"multi_host", "mongodb://app:" + pw + "@mongo-1:27017,mongo-2:27017/notify_db?replicaSet=rs0", "notify_db"},
			{"srv", "mongodb+srv://app:" + pw + "@cluster.example.net/notify_db", "notify_db"},
			{"no_auth", "mongodb://mongo:27017/notify_db", "notify_db"},
		} {
			t.Run(c.name, func(t *testing.T) {
				got, err := databaseFromURI(c.uri)
				require.NoError(t, err)
				require.Equal(t, c.want, got)
			})
		}
	})

	t.Run("missing_database_name", func(t *testing.T) {
		_, err := databaseFromURI("mongodb://app:" + pw + "@mongo:27017")
		require.Error(t, err)
		require.NotContains(t, err.Error(), pw)
	})

	// 畸形 URI 的各类解析失败：*url.Error 回显完整 URL，net/url 的三类原因还会把出错片段写进双引号。
	t.Run("malformed_error_has_no_uri_fragment", func(t *testing.T) {
		for _, uri := range []string{
			"mongodb://app:" + pw + "@mongo:27017/notify_db%\x7f", // 控制字符
			"mongodb://app:" + pw + "@mongo:27017/notify%zz_db",   // 非法转义（库名段）
			"mongodb://app:" + pw + "%zz@mongo:27017/notify_db",   // 非法转义落在口令段
			"mongodb://app:" + pw + "@[fe80::1:27017/notify_db",   // IPv6 括号不闭合
			"mongodb://app:pa/ss" + pw + "@mongo:27017/notify_db", // 非法端口串落在口令段
			"mongodb://app:" + pw + "@mo ngo:27017/notify_db",     // 非法主机字符
		} {
			_, err := databaseFromURI(uri)
			require.Error(t, err, "uri=%q", uri)
			for _, fragment := range []string{pw, "pa/ss", "PLACEHOLDER", "mongodb://"} {
				require.NotContains(t, err.Error(), fragment, "错误文本不得含 URI 片段: %q", err.Error())
			}
		}
	})
}

// TestPrebuildDLQSeries — GC52：五个消费组的 kafka_dlq_total 序列启动即预建零值。
func TestPrebuildDLQSeries(t *testing.T) {
	reg := prometheus.NewRegistry()
	cm := outbox.NewConsumerMetrics(reg)
	specs := consumer.GroupSpecs(consumer.Topics{
		Order: "t-order", Sourcing: "t-sourcing", User: "t-user", Coupon: "t-coupon",
	})
	prebuildDLQSeries(cm, specs)

	families, err := reg.Gather()
	require.NoError(t, err)
	var series int
	for _, f := range families {
		if f.GetName() == "kafka_dlq_total" {
			series = len(f.GetMetric())
		}
	}
	require.Equal(t, 5, series, "五组序列启动即暴露")
	for _, s := range specs {
		require.Equal(t, float64(0), promtest.ToFloat64(cm.KafkaDLQTotal.WithLabelValues(s.Group, s.Topic)))
	}
}
