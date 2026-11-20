package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/product-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	svchandler "github.com/cfac120/ganfanon/services/product-svc/internal/handler"
	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// --- config ---

func resetViper(t *testing.T) {
	t.Helper()
	testutil.ObserverLogger(t) // config.Validate 路径写日志
	viper.Reset()
	// 必需键经 .env 文件装载（config.Validate 读 viper 键而非 os env）。
	envFile := t.TempDir() + "/.env"
	content := `MYSQL_HOST=127.0.0.1
MYSQL_PORT=3306
MYSQL_USER=product_svc
MYSQL_PASSWORD=x
DB_NAME=product_db
REDIS_ADDR=127.0.0.1:6379
JWT_SECRET=s
KAFKA_BROKERS=127.0.0.1:9092
KAFKA_TOPIC_COUPON=coupon-events
KAFKA_TOPIC_ORDER=order-events
S3_ENDPOINT=rustfs:9000
S3_REGION=us-east-1
S3_ACCESS_KEY=ak
S3_SECRET_KEY=sk
`
	require.NoError(t, os.WriteFile(envFile, []byte(content), 0o600))
	config.MustLoad(envFile)
}

// TestLoadSvcConfig_Defaults 锁默认值：端口 8082、region 1；topic 来自注入值。
func TestLoadSvcConfig_Defaults(t *testing.T) {
	resetViper(t)
	cfg, err := loadSvcConfig(nil)
	require.NoError(t, err)
	require.Equal(t, ":8082", cfg.HTTPAddr)
	require.Equal(t, int8(1), cfg.RegionDefaultID)
	require.Equal(t, "coupon-events", cfg.KafkaTopicCoupon)
	require.Equal(t, "order-events", cfg.KafkaTopicOrder)
	require.Equal(t, 25*time.Second, cfg.ShutdownGrace)
}

// TestLoadSvcConfig_TopicEnvOverride 锁 topic 按显式 env 注入。
func TestLoadSvcConfig_TopicEnvOverride(t *testing.T) {
	resetViper(t)
	t.Setenv("KAFKA_TOPIC_COUPON", "my-coupons")
	t.Setenv("KAFKA_TOPIC_ORDER", "my-orders")
	t.Setenv("HTTP_PORT", "9090")
	t.Setenv("SERVICE_NAME", "product-test")
	cfg, err := loadSvcConfig(nil)
	require.NoError(t, err)
	require.Equal(t, "my-coupons", cfg.KafkaTopicCoupon)
	require.Equal(t, "my-orders", cfg.KafkaTopicOrder)
	require.Equal(t, ":9090", cfg.HTTPAddr)
	require.Equal(t, "product-test", cfg.ServiceName)
}

// TestLoadSvcConfig_TopicRequired 锁 GC19：topic 无注入值时必须启动失败，不得回退字面量。
func TestLoadSvcConfig_TopicRequired(t *testing.T) {
	resetViper(t)
	viper.Set("kafka.topic_coupon", "")
	_, err := loadSvcConfig(nil)
	require.ErrorContains(t, err, "kafka topic")
}

// TestLoadSvcConfig_InvalidRegionFails 锁 LO1：DEFAULT_REGION_ID=264 → error（int 值域先校验）。
func TestLoadSvcConfig_InvalidRegionFails(t *testing.T) {
	resetViper(t)
	t.Setenv("DEFAULT_REGION_ID", "264")
	_, err := loadSvcConfig(nil)
	require.ErrorContains(t, err, "DEFAULT_REGION_ID")
}

// --- run 顺序 ---

type fakeHTTP struct {
	served        atomic.Bool
	shutdown      bool
	closed        bool
	releaseCh     chan struct{}
	shutdownBlock chan struct{}
	shutdownErr   error
	closeErr      error
}

func (f *fakeHTTP) Serve(ln net.Listener) error {
	f.served.Store(true)
	<-f.releaseCh // 阻塞直至 Shutdown（真实 Serve 语义）
	return nil
}
func (f *fakeHTTP) Shutdown(ctx context.Context) error {
	f.shutdown = true
	if f.shutdownBlock != nil {
		<-f.shutdownBlock
	}
	close(f.releaseCh)
	return f.shutdownErr
}
func (f *fakeHTTP) Close() error { f.closed = true; return f.closeErr }

type fakeGRPC struct{ graceful, stopped bool }

func (f *fakeGRPC) GracefulStop() { f.graceful = true }
func (f *fakeGRPC) Stop()         { f.stopped = true }

type fakeConsumer struct {
	ran      atomic.Bool
	closed   bool
	closeErr error
	runErr   error
}

func (f *fakeConsumer) Run(ctx context.Context) error {
	f.ran.Store(true)
	if f.runErr != nil {
		return f.runErr
	}
	<-ctx.Done()
	return nil
}
func (f *fakeConsumer) Close() error { f.closed = true; return f.closeErr }

type fakePublisher struct {
	closed   bool
	closeErr error
}

func (f *fakePublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	return nil
}
func (f *fakePublisher) Close() error { f.closed = true; return f.closeErr }

// TestRun_StartsAllAndShutdownOrder 锁 GC53：启动 cron/consumer/HTTP；
// 关停序列 ShuttingDown=true → Shutdown+GracefulStop → consumer.Close → cronStop → publisher.Close。
func TestRun_StartsAllAndShutdownOrder(t *testing.T) {
	httpSrv := &fakeHTTP{releaseCh: make(chan struct{})}
	grpcSrv := &fakeGRPC{}
	consumerFake := &fakeConsumer{}
	pub := &fakePublisher{}
	shutting := &atomic.Bool{}

	cronStopped := false
	deps := runDeps{
		NewListener: func() (net.Listener, error) { return &fakeListener{}, nil },
		HTTP:        httpSrv,
		GRPC:        grpcSrv,
		Consumer:    consumerFake,
		StartCron: func(ctx context.Context) func() {
			return func() { cronStopped = true }
		},
		Publisher:    pub,
		ShuttingDown: shutting,
		ForceExit:    func(int) {},
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx, svcConfig{ShutdownGrace: time.Second}, deps) }()

	// 等 HTTP 与 consumer 均开始运行，避免不同 goroutine 的调度竞态。
	require.Eventually(t, func() bool {
		return httpSrv.served.Load() && consumerFake.ran.Load()
	}, 2*time.Second, 10*time.Millisecond)

	cancel()
	select {
	case err := <-runDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("run 未退出")
	}
	require.True(t, shutting.Load(), "GC53 ① /ready 摘流量")
	require.True(t, httpSrv.shutdown)
	require.True(t, grpcSrv.graceful)
	require.True(t, consumerFake.closed, "③ 消费批次排空后才退出")
	require.True(t, cronStopped, "⑥ 释放 leader 锁")
	require.True(t, pub.closed)
}

func TestRun_ShutdownErrorsAreReturned(t *testing.T) {
	httpSrv := &fakeHTTP{releaseCh: make(chan struct{}), shutdownErr: errors.New("http shutdown failed")}
	consumerFake := &fakeConsumer{closeErr: errors.New("consumer close failed")}
	pub := &fakePublisher{closeErr: errors.New("publisher close failed")}
	deps := runDeps{
		NewListener: func() (net.Listener, error) { return &fakeListener{}, nil },
		HTTP:        httpSrv, GRPC: &fakeGRPC{}, Consumer: consumerFake,
		StartCron: func(ctx context.Context) func() { return func() {} },
		Publisher: pub, ShuttingDown: &atomic.Bool{}, ForceExit: func(int) {},
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- run(ctx, svcConfig{ShutdownGrace: time.Second}, deps) }()
	require.Eventually(t, func() bool { return httpSrv.served.Load() && consumerFake.ran.Load() }, time.Second, 5*time.Millisecond)
	cancel()

	select {
	case err := <-runDone:
		require.ErrorContains(t, err, "http shutdown failed")
		require.ErrorContains(t, err, "consumer close failed")
		require.ErrorContains(t, err, "publisher close failed")
	case <-time.After(3 * time.Second):
		t.Fatal("run 未退出")
	}
}

func TestRun_ListenerErrorReleasesCronLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumerFake := &fakeConsumer{}
	httpSrv := &fakeHTTP{releaseCh: make(chan struct{})}
	cronStopped := false
	deps := runDeps{
		NewListener: func() (net.Listener, error) { return nil, errors.New("port busy") },
		HTTP:        httpSrv, GRPC: &fakeGRPC{}, Consumer: consumerFake,
		StartCron: func(context.Context) func() { return func() { cronStopped = true } },
		Publisher: &fakePublisher{}, ShuttingDown: &atomic.Bool{}, ForceExit: func(int) {},
	}

	err := run(ctx, svcConfig{ShutdownGrace: time.Second}, deps)
	require.ErrorContains(t, err, "port busy")
	require.True(t, cronStopped, "GC53 ⑥：启动监听失败仍须主动释放 leader 锁")
}

func TestRun_ConsumerErrorReleasesCronLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpSrv := &fakeHTTP{releaseCh: make(chan struct{})}
	defer close(httpSrv.releaseCh)
	consumerFake := &fakeConsumer{runErr: errors.New("consumer down")}
	cronStopped := false
	deps := runDeps{
		NewListener: func() (net.Listener, error) { return &fakeListener{}, nil },
		HTTP:        httpSrv, GRPC: &fakeGRPC{}, Consumer: consumerFake,
		StartCron: func(context.Context) func() { return func() { cronStopped = true } },
		Publisher: &fakePublisher{}, ShuttingDown: &atomic.Bool{}, ForceExit: func(int) {},
	}

	err := run(ctx, svcConfig{ShutdownGrace: time.Second}, deps)
	require.ErrorContains(t, err, "consumer down")
	require.True(t, cronStopped, "GC53 ⑥：后台组件提前失败仍须主动释放 leader 锁")
}

func TestRun_WatchdogReturnsForceCloseError(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	httpSrv := &fakeHTTP{releaseCh: make(chan struct{}), shutdownBlock: block, closeErr: errors.New("force close failed")}
	consumerFake := &fakeConsumer{}
	forced := 0
	deps := runDeps{
		NewListener: func() (net.Listener, error) { return &fakeListener{}, nil },
		HTTP:        httpSrv, GRPC: &fakeGRPC{}, Consumer: consumerFake,
		StartCron: func(ctx context.Context) func() { return func() {} },
		Publisher: &fakePublisher{}, ShuttingDown: &atomic.Bool{}, ForceExit: func(code int) { forced = code },
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	// 将 watchdog 缩短到 50ms；假 HTTP 的 Shutdown 阻塞与真实超时路径一致。
	grace := -5*time.Second + 50*time.Millisecond
	go func() { runDone <- run(ctx, svcConfig{ShutdownGrace: grace}, deps) }()
	require.Eventually(t, func() bool { return httpSrv.served.Load() && consumerFake.ran.Load() }, time.Second, 5*time.Millisecond)
	cancel()

	select {
	case err := <-runDone:
		require.ErrorContains(t, err, "force close failed")
		require.Equal(t, 1, forced)
	case <-time.After(3 * time.Second):
		t.Fatal("watchdog 未触发")
	}
}

type fakeListener struct{}

func (fakeListener) Accept() (net.Conn, error) { return nil, io.EOF }
func (fakeListener) Close() error              { return nil }
func (fakeListener) Addr() net.Addr            { return fakeAddr{} }

type fakeAddr struct{}

func (fakeAddr) Network() string { return "tcp" }
func (fakeAddr) String() string  { return "127.0.0.1:0" }

// --- readyGate ---

// TestReadyGate_ShuttingDownReady503 锁 GC53 ①：SIGTERM 后 /ready 503。
func TestReadyGate_ShuttingDownReady503(t *testing.T) {
	shutting := &atomic.Bool{}
	shutting.Store(true)
	nextCalled := false
	h := readyGateHandler(shutting, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { nextCalled = true }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
	require.Equal(t, 503, w.Code)
	require.False(t, nextCalled)
}

// TestReadyGate_BodyTooLargeKnownLength 锁 413 例外：已知超限 → 空体 413、不进 handler。
func TestReadyGate_BodyTooLargeKnownLength(t *testing.T) {
	nextCalled := false
	h := readyGateHandler(&atomic.Bool{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { nextCalled = true }))
	big := bytes.Repeat([]byte("a"), maxRequestBodyBytes+1)
	req := httptest.NewRequest("POST", "/api/v1/admin/products", bytes.NewReader(big))
	req.ContentLength = int64(len(big))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, 413, w.Code)
	require.Empty(t, w.Body.String(), "413 响应体为空")
	require.False(t, nextCalled)
	require.NotContains(t, w.Body.String(), "trace_id", "无业务 envelope")
}

// TestReadyGate_BodyTooLargeChunked 锁 chunked 超限：MaxBytesReader 命中 → 空体 413。
func TestReadyGate_BodyTooLargeChunked(t *testing.T) {
	nextCalled := false
	h := readyGateHandler(&atomic.Bool{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { nextCalled = true }))
	req := httptest.NewRequest("POST", "/api/v1/admin/products", io.NopCloser(strings.NewReader(strings.Repeat("a", maxRequestBodyBytes+1))))
	req.ContentLength = -1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, 413, w.Code)
	require.Empty(t, w.Body.String())
	require.False(t, nextCalled)
}

// TestReadyGate_SmallChunkedPasses 锁小 chunked 请求回填 body 后放行。
func TestReadyGate_SmallChunkedPasses(t *testing.T) {
	nextCalled := false
	h := readyGateHandler(&atomic.Bool{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		b, _ := io.ReadAll(r.Body)
		require.Equal(t, "hello", string(b))
	}))
	req := httptest.NewRequest("POST", "/x", io.NopCloser(strings.NewReader("hello")))
	req.ContentLength = -1
	h.ServeHTTP(httptest.NewRecorder(), req)
	require.True(t, nextCalled)
}

func TestNewHTTPServer_ServesHTTP1AndH2C(t *testing.T) {
	grpcServer := grpc.NewServer()
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(grpcServer, healthServer)
	engine := gin.New()
	engine.GET("/health", func(c *gin.Context) { c.Status(http.StatusOK) })
	srv := newHTTPServer("127.0.0.1:0", &atomic.Bool{}, svchandler.NewServer(engine, grpcServer))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		grpcServer.Stop()
	})

	resp, err := http.Get("http://" + ln.Addr().String() + "/health")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "HTTP/1.1", resp.Proto)
	require.NoError(t, resp.Body.Close())

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	healthResp, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err, "同一监听端口必须接受原生 h2c gRPC")
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthResp.Status)
	require.NoError(t, conn.Close())

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutdownCancel()
	require.NoError(t, srv.Shutdown(shutdownCtx))
	require.ErrorIs(t, <-serveDone, http.ErrServerClosed)
	grpcServer.GracefulStop()
}

func TestMainAssemblySuccess(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	dir := t.TempDir()
	envContent := `MYSQL_HOST=127.0.0.1
MYSQL_PORT=3306
MYSQL_USER=product_svc
MYSQL_PASSWORD=x
DB_NAME=product_db
REDIS_ADDR=127.0.0.1:6379
JWT_SECRET=s
KAFKA_BROKERS=127.0.0.1:9092
KAFKA_TOPIC_COUPON=coupon-events
KAFKA_TOPIC_ORDER=order-events
S3_ENDPOINT=rustfs:9000
S3_REGION=us-east-1
S3_ACCESS_KEY=ak
S3_SECRET_KEY=sk
USER_SVC_GRPC_ADDR=passthrough:///unused
`
	require.NoError(t, os.WriteFile(dir+"/.env", []byte(envContent), 0o600))
	t.Chdir(dir)
	t.Setenv("SERVICE_NAME", "product-main-test")

	database, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	pub := &fakePublisher{}
	consumerFake := &fakeConsumer{}
	oldMySQL, oldPublisher, oldConsumer, oldRun := newMainMySQL, newMainPublisher, newMainConsumer, runMainService
	t.Cleanup(func() {
		newMainMySQL, newMainPublisher, newMainConsumer, runMainService = oldMySQL, oldPublisher, oldConsumer, oldRun
	})
	newMainMySQL = func(ctx context.Context, dsn string) (*sql.DB, error) { return database, nil }
	newMainPublisher = func(brokers []string, topic string) (mainPublisher, error) { return pub, nil }
	newMainConsumer = func(brokers []string, groupID, topic string, pe *outbox.ProcessedEvents, handler consumer.OrderCompletedHandler, publisher coupon.EventPublisher) (mainConsumer, error) {
		return consumerFake, nil
	}
	called := false
	runMainService = func(ctx context.Context, cfg svcConfig, deps runDeps) error {
		called = true
		require.Equal(t, "product-main-test", cfg.ServiceName)
		require.Same(t, pub, deps.Publisher)
		require.Same(t, consumerFake, deps.Consumer)
		return nil
	}

	main()
	require.True(t, called)
}
