// product-svc 启动入口：main 只做显式组装与生命周期（ST9：main 只组装、无 DI 框架）。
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
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/cfac120/ganfanon/services/product-svc/internal/client"
	"github.com/cfac120/ganfanon/services/product-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	couponstore "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/event"
	internalgrpc "github.com/cfac120/ganfanon/services/product-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/product-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	productstore "github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
	svcstore "github.com/cfac120/ganfanon/services/product-svc/internal/store"
)

// maxRequestBodyBytes REST 请求体上限（GC53：1MB，超限 413——HTTP 层拦下，
// 不进 handler、不产生业务 code，响应体为空，FE7 已登记例外）。
const maxRequestBodyBytes = 1 << 20

// runDeps 是 run 的可替换依赖（测试注入假实现锁启动与关停顺序，GC53）。
type runDeps struct {
	NewListener func() (net.Listener, error)
	HTTP        interface {
		Serve(net.Listener) error
		Shutdown(context.Context) error
		Close() error
	}
	GRPC interface {
		GracefulStop()
		Stop()
	}
	Consumer interface {
		Run(context.Context) error
		Close() error
	}
	StartCron    func(context.Context) func()
	Publisher    interface{ Close() error }
	ShuttingDown *atomic.Bool
	ForceExit    func(int)
}

type mainPublisher interface {
	coupon.EventPublisher
	Close() error
}

type mainConsumer interface {
	Run(context.Context) error
	Close() error
}

// 仅外部连接与最终运行点可替换；生产默认值保持原构造器，测试可覆盖完整成功装配。
var (
	newMainMySQL     = db.NewMySQL
	newMainPublisher = func(brokers []string, topic string) (mainPublisher, error) {
		return event.NewPublisher(brokers, topic)
	}
	newMainConsumer = func(brokers []string, groupID, topic string, pe *outbox.ProcessedEvents, handler consumer.OrderCompletedHandler, publisher coupon.EventPublisher) (mainConsumer, error) {
		return consumer.NewOrderConsumer(brokers, groupID, topic, pe, handler, publisher)
	}
	runMainService = run
)

func main() {
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	l := logger.L()

	config.MustLoad(".env")
	base, err := config.UnmarshalBaseConfig()
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg, err := loadSvcConfig(base)
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: loadSvcConfig: %s", err.Error()))
	}

	ctx := context.Background()
	// OT1：InitTracer 失败自行 WARN + 降级 noop，不返回错误、不阻断启动。
	// 返回的 provider 必须传给 router（OT2 / OT3：HTTP server 拦截器由装配层挂载）——
	// 丢成 nil 会让 otelgin 恒不挂载：REST 面无 server span、gateway 传来的 traceparent
	// 不被提取，错误响应（E5 / FE7）与审计（L12）的 trace_id 在 REST 面恒为空串。
	traceProvider, tracerShutdown := otelx.InitTracer(ctx, svcCfg.ServiceName)
	defer tracerShutdown()
	// OT7：InitMeter **失败返回 error、调用方 Fatal**（与 OT1 的 tracer 降级不对称属有意：
	// otelprom 失败即注册冲突类编程错误，fail-fast 暴露），不得丢弃 err 带病启动。
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		l.Fatal(fmt.Sprintf("product-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	database, err := newMainMySQL(ctx, db.MySQLDSN(base.DB.User, base.DB.Password, base.DB.Host, base.DB.Port, base.DB.Name))
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewMySQL: %s", err.Error()))
	}
	rdb := redis.NewClient(&redis.Options{
		Addr: base.Redis.Addr, Username: base.Redis.Username, Password: base.Redis.Password,
	})

	// stores
	prodStore := productstore.NewMySQLStore(database)
	cpnStore := couponstore.NewMySQLStore(database)
	revocation := svcstore.NewRevocationStore(rdb)

	// client / publisher / media
	userConn, err := client.NewUserConn(svcCfg.UserSvcAddr)
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewUserConn: %s", err.Error()))
	}
	defer func() { _ = userConn.Close() }()
	userClient := client.NewUserClient(userConn)

	publisher, err := newMainPublisher(strings.Split(base.Kafka.Brokers, ","), svcCfg.KafkaTopicCoupon)
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewPublisher: %s", err.Error()))
	}
	mediaClient, err := product.NewMediaClient(base.S3)
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewMediaClient: %s", err.Error()))
	}

	// 单一 ProcessedEvents 实例：既是 coupon.EventClaimer（行内认领）又是消费者 Process 入口
	//（OB7：不得建两份，WithTable 可调会致认领行与 MarkProcessed 落到不同表名）。
	pe, err := outbox.NewProcessedEvents(database,
		outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(prometheus.DefaultRegisterer)))
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewProcessedEvents: %s", err.Error()))
	}

	bizLoc := service.ShanghaiLocation()
	txRunner := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}

	prodSvc := product.NewService(product.Deps{
		Store: prodStore, UserClient: userClient, RDB: rdb, S3: mediaClient,
		Tx: txRunner, RegionDefault: svcCfg.RegionDefaultID, Loc: bizLoc,
	})
	cpnSvc := coupon.NewService(coupon.Deps{
		Store: cpnStore, User: userClient, RDB: rdb, Publisher: publisher,
		Catalog: prodSvc, Claim: pe, Tx: txRunner, Loc: bizLoc,
	})
	// 回填回环依赖：coupon.Service 需要 Catalog=prodSvc，故 prodSvc 的计数端口只能在其后注入。
	// 不接则 §9.2 GET /products/{id} 的 available_coupon_count 在 customer 登录态恒 null。
	prodSvc.SetCouponCounter(cpnSvc)

	router := handler.NewRouter(handler.Deps{
		ServiceName: svcCfg.ServiceName, TracerProvider: traceProvider,
		DB: database, RDB: rdb,
		JWTSecret: base.JWT.Secret, JWTSecretPrev: base.JWT.SecretPrev,
		Revocation: revocation,
		ProductSvc: prodSvc, CouponSvc: cpnSvc,
	})

	validator, err := grpcx.NewValidator()
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewValidator: %s", err.Error()))
	}
	grpcServer, _ := internalgrpc.NewServer(internalgrpc.ServerDeps{
		ProdSvc: prodSvc, CouponSvc: cpnSvc, Validator: validator,
		JWTSecret: base.JWT.Secret, JWTSecretPrev: base.JWT.SecretPrev,
	})

	orderConsumer, err := newMainConsumer(
		strings.Split(base.Kafka.Brokers, ","), consumer.GroupID, svcCfg.KafkaTopicOrder,
		pe, cpnSvc.IssueByOrderCompleted, publisher)
	if err != nil {
		l.Fatal(fmt.Sprintf("product-svc: NewOrderConsumer: %s", err.Error()))
	}
	// 任务 C（PR5 24h 未回流媒体清理）经 mediaReaper 窄端口注入 prodSvc：
	// product 包 import coupon（CouponCounter），反向 import 会成环，故此处按接口注入。
	cron := coupon.NewCron(rdb, cpnSvc, prodSvc, bizLoc)

	shuttingDown := &atomic.Bool{}
	httpHandler := handler.NewServer(router, grpcServer)
	httpServer := newHTTPServer(svcCfg.HTTPAddr, shuttingDown, httpHandler)

	deps := runDeps{
		NewListener:  func() (net.Listener, error) { return net.Listen("tcp", svcCfg.HTTPAddr) },
		HTTP:         httpServer,
		GRPC:         grpcServer,
		Consumer:     orderConsumer,
		StartCron:    cron.Start,
		Publisher:    publisher,
		ShuttingDown: shuttingDown,
		ForceExit:    func(code int) { os.Exit(code) },
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if err := runMainService(sigCtx, svcCfg, deps); err != nil {
		l.Error("product-svc: run: " + err.Error())
		os.Exit(1)
	}
}

// newHTTPServer 装配同端口 HTTP/1.1 + h2c；Protocols 必须显式初始化并同时启用两者。
func newHTTPServer(addr string, shuttingDown *atomic.Bool, next http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr:              addr,
		Handler:           readyGateHandler(shuttingDown, next),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		Protocols:         protocols,
	}
}

// run 启动后台依赖与 HTTP 并执行 GC53 关停序列（启动顺序：cron → consumer → HTTP；
// 关停顺序：ShuttingDown=true → Shutdown+GracefulStop → consumer.Close → cronStop →
// publisher.Close；监听或后台组件启动失败也先释放 cron leader 锁；watchdog grace+5s 兜底超时强制退出）。
func run(ctx context.Context, svcCfg svcConfig, deps runDeps) error {
	cronStop := deps.StartCron(ctx)
	defer cronStop()
	errCh := make(chan error, 2)
	go func() { errCh <- deps.Consumer.Run(ctx) }()
	ln, err := deps.NewListener()
	if err != nil {
		return fmt.Errorf("product-svc: listen: %w", err)
	}
	go func() { errCh <- deps.HTTP.Serve(ln) }()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}

	// GC53 ①：/ready 立即非 200。
	deps.ShuttingDown.Store(true)
	done := make(chan error, 1)
	go func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), svcCfg.ShutdownGrace)
		defer cancel()
		var closeErrors []error
		if err := deps.HTTP.Shutdown(shutdownCtx); err != nil {
			closeErrors = append(closeErrors, fmt.Errorf("http shutdown: %w", err))
		}
		deps.GRPC.GracefulStop()
		if err := deps.Consumer.Close(); err != nil {
			closeErrors = append(closeErrors, fmt.Errorf("consumer close: %w", err))
		}
		cronStop()
		if err := deps.Publisher.Close(); err != nil {
			closeErrors = append(closeErrors, fmt.Errorf("publisher close: %w", err))
		}
		done <- errors.Join(closeErrors...)
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("product-svc: shutdown: %w", err)
		}
		return nil
	case <-time.After(svcCfg.ShutdownGrace + 5*time.Second):
		closeErr := deps.HTTP.Close()
		deps.GRPC.Stop()
		deps.ForceExit(1)
		if closeErr != nil {
			return fmt.Errorf("product-svc: http force close: %w", closeErr)
		}
		return nil
	}
}

// readyGateHandler GC53 ①：SIGTERM 后 /ready 立即返回 503；其余请求先过请求体上限再交下游。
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
// 照 user-svc cmd/main.go 同款）。gRPC 请求不过本闸；返回 false 表示已写出响应。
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
