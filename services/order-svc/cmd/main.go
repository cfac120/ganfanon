// order-svc :8083 REST + gRPC h2c 混合端口订单编排服务（ST8/ST9：main 只显式组装
// 依赖与生命周期，不上 DI 框架；专项配置收 cmd/config.go）。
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
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	ordergrpc "github.com/cfac120/ganfanon/services/order-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/order-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const maxRequestBodyBytes = 1 << 20

func main() {
	// 1. logger 首步（GC46 / L13）。
	cleanupLogger := logger.MustNewFromEnv()
	defer cleanupLogger()
	userLogger := logger.L()

	// 2. 配置（GC43：必需键中央目录校验；专项绑定收 cmd/config.go）。
	config.MustLoad(".env")
	base, err := config.UnmarshalBaseConfig()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg, err := loadSvcConfig(base)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: config: %s", err.Error()))
	}

	// 3. 链路追踪与指标（tracer 失败降级 noop；meter 失败启动失败；/metrics 随业务 HTTP 停止，meter provider 由 defer 释放）。
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	traceProvider, tracerShutdown := otelx.InitTracer(ctx, svcCfg.ServiceName)
	defer tracerShutdown()
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	// 4. MySQL / Redis 探活（启动期 fail-fast）。
	database, err := db.NewMySQL(ctx, db.MySQLDSN(base.DB.User, base.DB.Password, base.DB.Host, base.DB.Port, svcCfg.DBName))
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: mysql: %s", err.Error()))
	}
	defer func() { _ = database.Close() }()
	rdb := redis.NewClient(&redis.Options{Addr: base.Redis.Addr, Username: base.Redis.Username, Password: base.Redis.Password})
	if err := rdb.Ping(ctx).Err(); err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: redis: %s", err.Error()))
	}
	defer func() { _ = rdb.Close() }()

	// 5. store / 单例 ProcessedEvents（Claimer + 两 consumer 共用，不得建两份）。
	st := store.NewMySQLStore(database)
	pe, err := outbox.NewProcessedEvents(database, outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(prometheus.DefaultRegisterer)))
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: processed events: %s", err.Error()))
	}
	metrics := order.NewPromMetrics(prometheus.DefaultRegisterer)

	// 6. 四条独立下游 gRPC 连接（G14：各链配置在 client 包；ca 独立 breaker 构造一次）。
	payConn, err := client.NewPaymentConn(svcCfg.PaymentAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: payment conn: %s", err.Error()))
	}
	defer func() { _ = payConn.Close() }()
	prodConn, err := client.NewProductConn(svcCfg.ProductAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: product conn: %s", err.Error()))
	}
	defer func() { _ = prodConn.Close() }()
	caConn, err := client.NewCAConn(svcCfg.CAAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: ca conn: %s", err.Error()))
	}
	defer func() { _ = caConn.Close() }()
	userConn, err := client.NewUserConn(svcCfg.UserAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: user conn: %s", err.Error()))
	}
	defer func() { _ = userConn.Close() }()

	mediaClient, err := client.NewS3MediaClient(ctx, base.S3)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: media client: %s", err.Error()))
	}

	// 7. 服务组装（显式依赖注入；UploadCounter / ReplayConsumeHandler 回接）。
	// 环：EV1 / EV2 handler 需 OrderService，而 Deps.ReplayConsumeHandler 又需持有该
	// handler 的 ReplayRouter。以延迟绑定闭包解环（闭包捕获变量而非值，调用时已赋值），
	// 使四个 service 均由**完整 deps** 构造、全进程只有一个 OrderService 实例（ST8）。
	deps := order.Deps{
		Store: st, Tx: store.NewTxFunc(database),
		Users: client.NewUserClient(userConn), Catalog: client.NewProductCatalogClient(prodConn),
		Coupons: client.NewCouponClient(prodConn), Contracts: client.NewContractClient(caConn),
		Payments: client.NewPaymentClient(payConn), Media: mediaClient,
		Seq:     order.NewRedisSequenceAllocator(rdb, st, order.RealClock{}),
		Claimer: pe, Clock: order.RealClock{}, Metrics: metrics,
		QuoteWindow: svcCfg.QuoteWindow, KafkaTopicOrder: svcCfg.KafkaTopicOrder,
	}
	media := order.NewMediaService(deps, rdb)
	deps.UploadCounter = media

	var orders *order.OrderService
	var pay *order.PaymentCoordinator
	sourcingHandlers := consumer.SourcingHandlers{
		ReviewStarted: func(ctx context.Context, tx *sql.Tx, ev model.SourcingReviewStartedEvent) error {
			return orders.HandleSourcingReviewStarted(ctx, tx, ev)
		},
		SupplierSelected: func(ctx context.Context, tx *sql.Tx, ev model.SourcingSupplierSelectedEvent) error {
			return orders.HandleSourcingSupplierSelected(ctx, tx, ev)
		},
	}
	replayRouter := &consumer.ReplayRouter{
		PE: pe, Sourcing: sourcingHandlers,
		Payment: func(ctx context.Context, ev model.PaymentEvent, eventType string) error {
			return pay.HandlePaymentEvent(ctx, ev, eventType)
		},
		SourcingTopic: svcCfg.KafkaTopicSourcing, PaymentTopic: svcCfg.KafkaTopicPayment,
	}
	deps.ReplayConsumeHandler = replayRouter.Replay

	orders = order.NewOrderService(deps)
	pay = order.NewPaymentCoordinator(deps)
	ful := fulfillment.NewService(deps)
	saga := order.NewSagaService(deps, orders, pay)

	// 8. gRPC server（唯一 RPC GetOrderStats；JWT 双密钥）。
	validator, err := grpcx.NewValidator()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: grpcx.NewValidator: %s", err.Error()))
	}
	if err := grpcx.ValidateRegistration(); err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: grpcx.ValidateRegistration: %s", err.Error()))
	}
	grpcServer, grpcCleanup := ordergrpc.NewServer(ordergrpc.ServerDeps{
		Stats: orders, Validator: validator, JWTSecret: base.JWT.Secret, JWTSecretPrev: base.JWT.SecretPrev,
	})

	// 9. REST router + 同端口 h2c 分流（/metrics 同端口，不调 otelx.StartMetricsServer）。
	router := handler.NewRouter(handler.Deps{
		TracerProvider: traceProvider, ServiceName: svcCfg.ServiceName, DB: database,
		JWTSecret: base.JWT.Secret, JWTSecretPrev: base.JWT.SecretPrev,
		Revocation: store.NewRevocationStore(rdb), TrustedProxyCIDRs: svcCfg.TrustedProxyCIDRs,
		Orders: orders, Payments: pay, Fulfillment: ful, Media: media,
		Ops: &opsAdapter{orders: orders, saga: saga, pay: pay},
	})
	h2cHandler := handler.NewServer(router, grpcServer)

	// 10. Kafka 两消费组 + 单例 processed 清理 + Outbox worker + leader。
	brokers := strings.Split(base.Kafka.Brokers, ",")
	sourcingC, err := consumer.NewSourcingConsumer(brokers, svcCfg.KafkaTopicSourcing, pe, sourcingHandlers)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: sourcing consumer: %s", err.Error()))
	}
	paymentC, err := consumer.NewPaymentConsumer(brokers, svcCfg.KafkaTopicPayment, pe, pay.HandlePaymentEvent)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: payment consumer: %s", err.Error()))
	}
	worker, err := event.NewOutboxWorker(database, svcCfg.KafkaTopicOrder, brokers, svcCfg.OutboxPollInterval, svcCfg.OutboxBatchSize)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("order-svc: outbox worker: %s", err.Error()))
	}
	leader := order.NewLeaderWorker(deps, rdb, uuid.NewString(), saga, media)
	cleaner := consumer.NewCleanupWorker(pe)

	// 11. 启动与关停（run 抽离：测试注入假组件验证顺序）。
	if err := run(ctx, svcCfg, runtimeDeps{
		router: h2cHandler, grpc: grpcServer, grpcClean: grpcCleanup,
		worker: worker, sourcingC: sourcingC, paymentC: paymentC, leader: leader, cleaner: cleaner,
	}); err != nil {
		userLogger.Error(fmt.Sprintf("order-svc: run: %s", err.Error()))
		os.Exit(1)
	}
}

// opsAdapter 组合 OpsPort（OrderService 列表 / SagaService 重放 / PaymentCoordinator 完结）。
type opsAdapter struct {
	orders *order.OrderService
	saga   *order.SagaService
	pay    *order.PaymentCoordinator
}

func (a *opsAdapter) ListSagaOps(ctx context.Context, p, ps int, st string) ([]model.SagaOpsItem, int64, error) {
	return a.orders.ListSagaOps(ctx, p, ps, st)
}
func (a *opsAdapter) ReplaySaga(ctx context.Context, id, actorID string) error {
	return a.saga.ReplaySaga(ctx, id, actorID)
}
func (a *opsAdapter) ListReopenExhausted(ctx context.Context, p, ps int) ([]model.ReopenExhaustedItem, int64, error) {
	return a.orders.ListReopenExhausted(ctx, p, ps)
}
func (a *opsAdapter) ListStuckOrders(ctx context.Context, p, ps int) ([]model.StuckOrder, int64, error) {
	return a.orders.ListStuckOrders(ctx, p, ps)
}
func (a *opsAdapter) ListDeadLetters(ctx context.Context, p, ps int) ([]model.DeadLetterItem, int64, error) {
	return a.orders.ListDeadLetters(ctx, p, ps)
}
func (a *opsAdapter) ReplayDeadLetter(ctx context.Context, svc, id string, actor model.Actor) (*order.ReplayResult, error) {
	return a.orders.ReplayDeadLetter(ctx, svc, id, actor)
}

// runtimeDeps run() 生命周期组件（测试以假实现注入验证关停顺序与超时）。
type runtimeDeps struct {
	router    http.Handler
	grpc      grpcServerIface
	grpcClean func()
	worker    workerIface
	sourcingC consumerIface
	paymentC  consumerIface
	leader    leaderIface
	cleaner   leaderIface

	listen          func(network, address string) (net.Listener, error)
	shutdownTimeout time.Duration
}

type grpcServerIface interface {
	GracefulStop()
	Stop()
}
type workerIface interface {
	Start(ctx context.Context) func(timeout time.Duration)
}
type consumerIface interface {
	Run(ctx context.Context) error
	Close() error
}
type leaderIface interface {
	Start(ctx context.Context) func()
}

// run 组装 HTTP 监听与生命周期。GC53 顺序：readyGate 503 → HTTP/gRPC 排空 →
// consumer 处理完已拉取并 commit → Outbox 当前批次 → leader 释放锁。
func run(ctx context.Context, svcCfg svcConfig, d runtimeDeps) error {
	var shuttingDown atomic.Bool
	httpServer := newHTTPServer(readyGateHandler(&shuttingDown, d.router))

	listen := d.listen
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("order-svc: listen %s: %w", svcCfg.HTTPAddr, err)
	}

	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	consumerCtx, consumerCancel := context.WithCancel(context.Background())
	defer consumerCancel()
	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()

	// 启动顺序：Outbox worker → 单例 processed 清理 → 两 consumer → leader → HTTP。
	workerShutdown := d.worker.Start(workerCtx)
	cleanupStop := func() {}
	if d.cleaner != nil {
		cleanupStop = d.cleaner.Start(consumerCtx)
	}
	consumerErrs := make(chan error, 2)
	runConsumer := func(name string, c consumerIface) {
		go func() {
			err := c.Run(consumerCtx)
			if err == nil && consumerCtx.Err() == nil {
				err = errors.New("consumer stopped unexpectedly")
			}
			if err != nil {
				consumerErrs <- fmt.Errorf("order-svc: %s consumer: %w", name, err)
			}
		}()
	}
	runConsumer("sourcing", d.sourcingC)
	runConsumer("payment", d.paymentC)
	leaderStop := d.leader.Start(leaderCtx)

	stopConsumers := func() {
		consumerCancel()
		if err := errors.Join(d.sourcingC.Close(), d.paymentC.Close()); err != nil {
			logger.L().Warn("order-svc: consumer close", zap.Error(err))
		}
		cleanupStop()
	}
	stopBackground := func() {
		workerShutdown(svcCfg.ShutdownGrace)
		leaderStop()
	}

	httpErrs := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrs <- fmt.Errorf("order-svc: http serve: %w", err)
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

	shutdownDone := make(chan struct{})
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), svcCfg.ShutdownGrace)
		defer cancel()
		if err := httpServer.Shutdown(sctx); err != nil {
			logger.L().Warn("order-svc: http shutdown", zap.Error(err))
		}
		d.grpcClean()
		d.grpc.GracefulStop()
		stopConsumers()
		stopBackground()
		close(shutdownDone)
	}()

	shutdownTimeout := d.shutdownTimeout
	// 硬超时覆盖整条关停链（GC53 ①–⑦）：HTTP 排空最长 grace、Outbox worker 排空最长 grace，
	// 再留 5s 给消费者 commit / leader 锁释放；须 < Pod terminationGracePeriodSeconds（helm 注释预算）。
	if shutdownTimeout <= 0 {
		shutdownTimeout = 2*svcCfg.ShutdownGrace + 5*time.Second
	}
	timer := time.NewTimer(shutdownTimeout)
	defer timer.Stop()
	select {
	case <-shutdownDone:
		return runErr
	case <-timer.C:
		logger.L().Warn("order-svc: graceful stop timeout, forcing stop")
		_ = httpServer.Close()
		d.grpc.Stop()
		consumerCancel()
		workerCancel()
		leaderCancel()
		return errors.Join(runErr, fmt.Errorf("order-svc: forced shutdown after grace timeout"))
	}
}

// newHTTPServer GC53 参数硬化 + HTTP1/h2c 双协议（Go 1.24+ 原生）。
func newHTTPServer(handler http.Handler) *http.Server {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	return srv
}

// readyGateHandler GC53 ①：SIGTERM 后 /ready 立即 503；请求体 1MB 闸门。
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

// limitRequestBody REST 请求体上限 1MB（超限 413 空体不进 handler；gRPC 帧不受此限）。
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
