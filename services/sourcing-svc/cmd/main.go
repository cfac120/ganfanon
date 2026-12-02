// sourcing-svc :8084 REST + gRPC h2c 混合端口寻源竞价服务（ST8/ST9：main 只显式
// 组装依赖与生命周期，不上 DI 框架；专项配置收 cmd/config.go）。
package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/consumer"
	sourcinggrpc "github.com/cfac120/ganfanon/services/sourcing-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// maxRequestBodyBytes REST 请求体上限 1MB（gRPC 帧由 MaxRecvMsgSize 独立限制）。
const maxRequestBodyBytes = 1 << 20

func main() {
	//1. logger 首步（GC46 / L13：其余组件一律经 logger 输出）。
	cleanupLogger := logger.MustNewFromEnv()
	defer cleanupLogger()
	userLogger := logger.L()

	//2. 配置（GC43 / C8：必需键经中央目录校验；专项绑定收 cmd/config.go）。
	config.MustLoad(".env")
	base, err := config.UnmarshalBaseConfig()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg, err := loadSvcConfig(base)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: config: %s", err.Error()))
	}

	//3. 链路追踪与指标（tracer 失败降级 noop；meter 失败按 OT7 启动失败；/metrics 随业务 HTTP 停止，meter provider 由 defer 释放）。
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	traceProvider, tracerShutdown := otelx.InitTracer(ctx, svcCfg.ServiceName)
	defer tracerShutdown()
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	//4. MySQL / Redis 探活（启动期 fail-fast）。
	database, err := db.NewMySQL(ctx, db.MySQLDSN(
		base.DB.User, base.DB.Password, base.DB.Host, base.DB.Port, svcCfg.DBName))
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: mysql: %s", err.Error()))
	}
	defer func() { _ = database.Close() }()
	rdb := redis.NewClient(&redis.Options{
		Addr: base.Redis.Addr, Username: base.Redis.Username, Password: base.Redis.Password,
	})
	if err := rdb.Ping(ctx).Err(); err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: redis: %s", err.Error()))
	}
	defer func() { _ = rdb.Close() }()

	//5. store / service / 单例 ProcessedEvents（claim + 两 consumer + worker 共用，
	//    不得建两份；消费端指标挂 DefaultRegisterer）。
	st := store.NewMySQLStore(database)
	pe, err := outbox.NewProcessedEvents(database,
		outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(prometheus.DefaultRegisterer)))
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: processed events: %s", err.Error()))
	}
	metrics := service.NewMetrics()
	svc := service.New(service.Deps{
		Store: st, Processed: pe, Clock: clockFunc(time.Now),
		QuoteWindow: svcCfg.QuoteWindow, SourcingTopic: svcCfg.KafkaTopicSourcing,
		Metrics: metrics,
		Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			return db.WithTx(ctx, database, fn)
		},
	})

	//6. gRPC server（Stats = Service.GetSourcingStats；JWT 双密钥注入）。
	validator, err := grpcx.NewValidator()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: grpcx.NewValidator: %s", err.Error()))
	}
	grpcServer, grpcCleanup := sourcinggrpc.NewServer(sourcinggrpc.ServerDeps{
		Stats: svc, Validator: validator,
		JWTSecret: base.JWT.Secret, JWTSecretPrev: base.JWT.SecretPrev,
	})

	//7. REST router + 同端口 h2c 分流（/metrics 同端口，不调 otelx.StartMetricsServer；
	//    HTTP/2 + application/grpc → grpcServer、其余 → Gin——S18/S20 GetSourcingStats 经 :8084 可达）。
	router := handler.NewRouter(handler.Deps{
		TracerProvider: traceProvider,
		ServiceName:    svcCfg.ServiceName,
		DB:             database,
		JWTSecret:      base.JWT.Secret,
		JWTSecretPrev:  base.JWT.SecretPrev,
		Revocation:     store.NewRevocationStore(rdb),
		SourcingSvc:    svc, SupplierSvc: svc, OpsSvc: svc,
	})
	h2cHandler := handler.NewServer(router, grpcServer)

	//8. Kafka 消费者与 Outbox worker（topic 取注入值，不硬编码）。
	brokers := strings.Split(base.Kafka.Brokers, ",")
	orderC, err := consumer.NewOrderConsumer(brokers, svcCfg.KafkaTopicOrder, pe, consumer.OrderHandlers{
		Confirmed: svc.HandleOrderConfirmed,
		Cancelled: svc.HandleOrderCancelled,
	})
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: order consumer: %s", err.Error()))
	}
	userC, err := consumer.NewUserConsumer(brokers, svcCfg.KafkaTopicUser, pe, consumer.UserHandlers{
		SupplierChanged: svc.HandleSupplierChanged,
		TagChanged:      svc.HandleSupplierTagChanged,
	})
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: user consumer: %s", err.Error()))
	}
	worker, err := service.NewOutboxWorker(database, svcCfg.KafkaTopicSourcing, brokers,
		svcCfg.OutboxPollInterval, svcCfg.OutboxBatchSize)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: outbox worker: %s", err.Error()))
	}
	cron := service.NewDeadlineCron(rdb, svc, metrics)

	//9. 指标注册接线（组件⑦：DefaultRegisterer 显式注册）。
	if err := prometheus.Register(metrics.RankingFailed); err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: register ranking metric: %s", err.Error()))
	}
	if err := prometheus.Register(metrics.RedisWriteFailed); err != nil {
		userLogger.Fatal(fmt.Sprintf("sourcing-svc: register redis metric: %s", err.Error()))
	}
	metrics.InitSeries()

	//10. 启动与关停（run 抽离：测试注入假组件验证顺序）。
	if err := run(ctx, svcCfg, runtimeDeps{
		router:    h2cHandler,
		grpc:      grpcServer,
		grpcClean: grpcCleanup,
		worker:    worker,
		orderC:    orderC,
		userC:     userC,
		cron:      cron,
		database:  database,
		rdb:       rdb,
	}); err != nil {
		userLogger.Error(fmt.Sprintf("sourcing-svc: run: %s", err.Error()))
		os.Exit(1)
	}
}

// clockFunc 适配 time.Now 到 service.Clock。
type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// runtimeDeps run() 的生命周期组件（测试以假实现注入验证关停顺序与超时）。
type runtimeDeps struct {
	router    http.Handler
	grpc      grpcServerIface
	grpcClean func()
	worker    workerIface
	orderC    consumerIface
	userC     consumerIface
	cron      cronIface
	database  *sql.DB
	rdb       *redis.Client

	// 测试注入点：HTTP 监听故障与短 watchdog；生产 nil / 0 使用 net.Listen 与 grace+5s。
	listen          func(network, address string) (net.Listener, error)
	shutdownTimeout time.Duration
}

// grpcServerIface run() 需要的 gRPC 生命周期面（*grpc.Server 满足）。
type grpcServerIface interface {
	GracefulStop()
	Stop()
}

// workerIface Outbox worker 生命周期面（*outbox.Worker 满足）。
type workerIface interface {
	Start(ctx context.Context) func(timeout time.Duration)
}

// consumerIface 消费组生命周期面（*consumer.OrderConsumer / *UserConsumer 满足）。
type consumerIface interface {
	Run(ctx context.Context) error
	Close() error
}

// cronIface 定时器生命周期面（*service.DeadlineCron 满足）。
type cronIface interface {
	Start(ctx context.Context) func()
}

// run 组装 HTTP 监听与生命周期。后台组件使用独立 context，SIGTERM 只启动关停序列；
// 消费与 HTTP Serve 错误进入同一监督出口并非零退出。GC53 顺序：readyGate 503 → HTTP/gRPC 排空 →
// consumer 处理完已拉取消息并 commit → Outbox 当前批次 → cronStop 释放 leader。
func run(ctx context.Context, svcCfg svcConfig, d runtimeDeps) error {
	var shuttingDown atomic.Bool
	httpServer := newHTTPServer(readyGateHandler(&shuttingDown, d.router))

	// 先绑定端口但不接流量；绑定失败时尚未启动任何后台组件，无需无界清理。
	listen := d.listen
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("sourcing-svc: listen %s: %w", svcCfg.HTTPAddr, err)
	}

	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	consumerCtx, consumerCancel := context.WithCancel(context.Background())
	defer consumerCancel()
	cronCtx, cronCancel := context.WithCancel(context.Background())
	defer cronCancel()

	// 启动顺序：Outbox worker → 两 consumer → cron → HTTP 最后接流量。
	workerShutdown := d.worker.Start(workerCtx)
	consumerErrs := make(chan error, 2)
	runConsumer := func(name string, c consumerIface) {
		go func() {
			err := c.Run(consumerCtx)
			if err == nil && consumerCtx.Err() == nil {
				err = errors.New("consumer stopped unexpectedly")
			}
			if err != nil {
				consumerErrs <- fmt.Errorf("sourcing-svc: %s consumer: %w", name, err)
			}
		}()
	}
	runConsumer("order", d.orderC)
	runConsumer("user", d.userC)
	cronStop := d.cron.Start(cronCtx)

	stopConsumers := func() {
		consumerCancel()
		_ = d.orderC.Close()
		_ = d.userC.Close()
	}
	stopBackground := func() {
		workerShutdown(svcCfg.ShutdownGrace)
		cronStop()
	}

	httpErrs := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrs <- fmt.Errorf("sourcing-svc: http serve: %w", err)
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-consumerErrs:
		runErr = err
	case err := <-httpErrs:
		runErr = err
	}
	shuttingDown.Store(true) // GC53 ①：/ready 立即 503

	// 完整关停序列只运行在一个 goroutine 中；同一 watchdog 覆盖 HTTP/gRPC、consumer 与后台组件。
	shutdownDone := make(chan struct{})
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), svcCfg.ShutdownGrace)
		defer cancel()
		if err := httpServer.Shutdown(sctx); err != nil {
			logger.L().Warn("sourcing-svc: http shutdown", zap.Error(err))
		}
		d.grpcClean()
		d.grpc.GracefulStop()
		stopConsumers()
		stopBackground()
		close(shutdownDone)
	}()

	shutdownTimeout := d.shutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = svcCfg.ShutdownGrace + 5*time.Second
	}
	timer := time.NewTimer(shutdownTimeout)
	defer timer.Stop()
	select {
	case <-shutdownDone:
		return runErr
	case <-timer.C:
		logger.L().Warn("sourcing-svc: graceful stop timeout, forcing stop")
		_ = httpServer.Close()
		d.grpc.Stop()
		consumerCancel()
		workerCancel()
		cronCancel()
		// GC53 ⑦：超时后不再无界等待 shutdownDone；main 收 error 后 os.Exit(1)。
		return errors.Join(runErr, fmt.Errorf("sourcing-svc: forced shutdown after grace timeout"))
	}
}

// newHTTPServer HTTP 参数硬化（GC53：ReadHeaderTimeout 5s / Read/Write 30s / Idle 120s）
// + HTTP1/h2c 双协议（Go 1.24+ 原生 UnencryptedHTTP2，替代已废弃的 x/net/http2/h2c）。
func newHTTPServer(handler http.Handler) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	srv.Protocols = new(http.Protocols)
	// product 同款双开关（GC53 / 计划⑨）：显式 HTTP/1 + h2c（Go 1.24+ 原生）。
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	return srv
}

// readyGateHandler GC53 ①：SIGTERM 后 /ready 立即 503；请求体上限经 limitRequestBody
// 闸门（gRPC 帧不受此限）。
func readyGateHandler(shuttingDown *atomic.Bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shuttingDown.Load() && r.URL.Path == "/ready" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if !limitRequestBody(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitRequestBody REST 请求体上限 1MB（GC53：超限 413、响应体为空、不进 handler，
// 照 user-svc / product-svc cmd/main.go 同款）。gRPC 请求不过本闸；返回 false 表示已写出响应。
func limitRequestBody(w http.ResponseWriter, r *http.Request) bool {
	isGRPC := r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")
	if isGRPC || r.Body == nil {
		return true
	}
	if r.ContentLength > maxRequestBodyBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return false
	}
	limited := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if r.ContentLength >= 0 {
		r.Body = limited
		return true
	}
	// 未知长度（chunked）：一次读完才能判定 413；读完回填以便下游重复读。
	body, err := io.ReadAll(limited)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}
