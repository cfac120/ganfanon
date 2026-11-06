package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/health/kafkacheck"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	paymentgrpc "github.com/cfac120/ganfanon/services/payment-svc/internal/grpc"
	payment "github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	paymentstore "github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
)

func main() {
	os.Exit(run())
}

// run 只持有最外层收尾（logger cleanup）；业务资源在 startup 内注册 defer，仅**正常关停**
// 路径按序执行。fatal 走 os.Exit（不执行任何 defer），启动期资源由进程退出回收——GC53 的
// 关停顺序只约束正常路径。
func run() int {
	baseCleanup := logger.MustNewFromEnv()
	defer baseCleanup()

	config.MustLoad(".env")
	return startup()
}

// startup 装配全部依赖与服务器并阻塞至关停，返回进程退出码（ST8 / ST9：main 只组装
// 与生命周期，无 DI 框架；专项配置收敛 cmd/config.go）。
func startup() int {
	lg := logger.L()

	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		fatal(lg, "payment-svc: UnmarshalBaseConfig", err)
	}
	svcCfg, err := loadSvcConfig(cfg)
	if err != nil {
		fatal(lg, "payment-svc: loadSvcConfig", err)
	}

	ctx := context.Background()

	//3. Observability — tracer 失败降级 noop、不阻断启动（OT1）。
	_, tracerShutdown := otelx.InitTracer(ctx, svcCfg.ServiceName)
	defer tracerShutdown()

	//4. Meter — 指标导出器；采集端口本体在步 10 启动。
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		fatal(lg, "payment-svc: otelx.InitMeter", err)
	} else {
		defer meterShutdown()
	}

	//5. MySQL — 独立 payment_db（GC20 每服务一库、禁跨库）。
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, cfg.DB.Name)
	database, err := db.NewMySQL(ctx, dsn)
	if err != nil {
		fatal(lg, "payment-svc: db.NewMySQL", err)
	}
	defer func() { _ = database.Close() }()

	//6. Redis — 只访问 pay:idem:*（GC17 附表 B 的 ACL 分账号，非 default 账号时用 cfg.Redis.Username）。
	rdb := newRedisClient(cfg.Redis)
	defer func() { _ = rdb.Close() }()

	//7. Sarama client + SyncProducer —— 单一 client 复用给 producer 与 kafkacheck
	//   （OB10：V4_2_0_0 / acks=all / 幂等 / Snappy / Return.Successes /
	//   MaxOpenRequests=1 / Producer.Timeout=5s）；不另建 consumer（PAY13）。
	kafkaClient, producer, err := newKafkaProducer(cfg.Kafka)
	if err != nil {
		fatal(lg, "payment-svc: newKafkaProducer", err)
	}

	//8. Store / Idempotency / Publisher / Metrics / Service 装配。
	st := paymentstore.NewMySQLStore(database)
	idem := payment.NewRedisIdempotency(rdb)
	publisher := payment.NewKafkaPublisher(producer, svcCfg.KafkaTopicPayment)
	metrics := payment.NewPromMetrics(prometheus.DefaultRegisterer)
	auth := grpcx.NewStatsAuthenticator("payment-svc", cfg.JWT.Secret, cfg.JWT.SecretPrev,
		grpcx.StatsViewerRoles()...)
	svc, err := payment.NewService(payment.Deps{
		Store:     st,
		Idem:      idem,
		Publisher: publisher,
		Metrics:   metrics,
		HMACKey:   svcCfg.HMACKey,
		Tx: func(ctx context.Context, fn func(*sql.Tx) error) error {
			return db.WithTx(ctx, database, fn)
		},
	})
	if err != nil {
		fatal(lg, "payment-svc: NewService", err)
	}

	//9. gRPC Server — 拦截器链统一经 grpcx.NewServerUnaryInterceptors（白名单
	//   [order-svc, gateway]，§二 2.5 / PAY10）；otelgrpc StatsHandler 单独挂；
	//   入站上限 1MB、Keepalive Time30s / Timeout10s / MinTime5s（GC53 登记值）。
	validator, err := grpcx.NewValidator()
	if err != nil {
		fatal(lg, "payment-svc: grpcx.NewValidator", err)
	}
	server := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.MaxRecvMsgSize(1024*1024),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: 5 * time.Second,
		}),
		grpc.ChainUnaryInterceptor(
			grpcx.NewServerUnaryInterceptors([]string{"order-svc", "gateway"}, validator)...,
		),
	)
	paymentv1.RegisterPaymentServiceServer(server, paymentgrpc.NewPaymentServer(svc, auth))

	// gRPC Health Checking Protocol —— 三 checker（MySQL / Redis / Kafka）；
	// Kafka checker 复用与 producer 同一 client（不得在 client 关闭后继续轮询，
	// 关停顺序见步 11）。
	_, healthCleanup := health.RegisterGRPCHealth(server,
		health.NewMySQLChecker(database),
		health.NewRedisChecker(rdb),
		kafkacheck.NewChecker(kafkaClient),
	)
	defer healthCleanup() // 幂等：fatal 路径兜底；正常关停路径在步 11 先行调用

	// 指标注册冲突 fail-fast（与 otelx 的 promhttp.Handler() 同表，OT7）。
	if err := grpcx.ValidateRegistration(); err != nil {
		fatal(lg, "payment-svc: grpcx metrics registration", err)
	}

	//10. Metrics — 独立端口 /metrics（otelx 托管；同步 bind，绑定失败 fail-fast）。
	metricsStop, err := otelx.StartMetricsServer(svcCfg.MetricsAddr)
	if err != nil {
		fatal(lg, "payment-svc: otelx.StartMetricsServer", err)
	}

	//11. 监听 + Graceful Shutdown —— 先停 gRPC 新请求并排空，再 healthCleanup →
	//    producer.Close → client.Close → metricsStop（metrics 保持到最后停，
	//    Kafka checker 不在 client 关闭后继续轮询，GC53 / 组件⑥）。
	listener, err := net.Listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		fatal(lg, fmt.Sprintf("payment-svc: listen %s", svcCfg.HTTPAddr), err)
	}

	serveErr := make(chan error, 1)
	go func() {
		lg.Info(fmt.Sprintf("gRPC server listening on %s", svcCfg.HTTPAddr))
		if err := server.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			serveErr <- err
			return
		}
		close(serveErr)
	}()

	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	exitCode := 0
	select {
	case <-shutdownCtx.Done():
		lg.Info("payment-svc: received shutdown signal, gracefully stopping...")
		if gracefulStop(server, lg, svcCfg.ShutdownGrace) {
			exitCode = 1
		}
	case err, ok := <-serveErr:
		if !ok {
			break // Serve 已按正常关闭路径返回
		}
		lg.Error("payment-svc: gRPC serve failed, shutting down", zap.Error(err))
		// 监听/accept 层故障属异常出口：与 GC53 ⑦ 的「排空超时非零码」同语义，
		// 让容器以非零退出被记为 CrashLoop，而不是静默 Completed。
		exitCode = 1
		server.Stop()
	}
	lg.Info("payment-svc: gRPC server stopped")

	// 关停顺序（组件⑥）：health 轮询先停（checker 不得在 client 关闭后继续轮询），
	// 再 producer / client，metrics 最后停。
	healthCleanup()
	if err := producer.Close(); err != nil {
		lg.Warn("payment-svc: producer close", zap.Error(err))
	}
	if err := kafkaClient.Close(); err != nil {
		lg.Warn("payment-svc: kafka client close", zap.Error(err))
	}
	metricsStop()

	if exitCode != 0 {
		lg.Error("payment-svc: shutdown incomplete")
		return exitCode
	}
	lg.Info("payment-svc: shutdown complete")
	return 0
}

// newKafkaProducer 以 OB10 参数创建单个 sarama.Client 与 SyncProducer；
// 装配失败 fail-fast（PAY13 发布失败只 WARN 是运行期口径，装配期必须显式失败）。
func newKafkaProducer(cfg config.KafkaConfig) (sarama.Client, sarama.SyncProducer, error) {
	saramaCfg := sarama.NewConfig()
	saramaCfg.Version = sarama.V4_2_0_0
	saramaCfg.Producer.RequiredAcks = sarama.WaitForAll // acks=all
	saramaCfg.Producer.Idempotent = true
	saramaCfg.Producer.Compression = sarama.CompressionSnappy
	saramaCfg.Producer.Return.Successes = true
	saramaCfg.Net.MaxOpenRequests = 1
	saramaCfg.Producer.Timeout = 5 * time.Second

	var brokers []string
	for _, b := range strings.Split(cfg.Brokers, ",") {
		if b = strings.TrimSpace(b); b != "" {
			brokers = append(brokers, b)
		}
	}
	client, err := sarama.NewClient(brokers, saramaCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("sarama.NewClient: %w", err)
	}
	producer, err := sarama.NewSyncProducerFromClient(client)
	if err != nil {
		// 装配失败随即 fatal(os.Exit)，不执行 startup 的 defer；client 所有权在调用方
		// （sarama 失败分支不关闭传入的 client），须显式关闭，不得把连接与后台 goroutine
		// 的回收完全推给进程退出（GR102）。
		if cerr := client.Close(); cerr != nil {
			logger.L().Warn("payment-svc: close kafka client after producer init failure", zap.Error(cerr))
		}
		return nil, nil, fmt.Errorf("sarama.NewSyncProducerFromClient: %w", err)
	}
	return client, producer, nil
}

// fatal 是启动/运行期 fail-fast 的统一出口：ERROR 落日志后 os.Exit(1)。
// os.Exit 不执行 defer，故启动期已注册的 Close / Shutdown 不会运行——连接由进程退出
// 回收，只有正常关停路径才按组件⑥的顺序释放。
func fatal(lg *zap.Logger, msg string, err error) {
	lg.Error(fmt.Sprintf("%s: %v", msg, err))
	os.Exit(1)
}

// gracefulStop 优雅排空进行中请求，预算耗尽即强制停（GC53 ②）；返回 true 表示预算
// 耗尽、调用方须以非零码退出（GC53 ⑦）。
func gracefulStop(server *grpc.Server, lg *zap.Logger, grace time.Duration) bool {
	gracefulDone := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(gracefulDone)
	}()
	select {
	case <-gracefulDone:
		return false
	case <-time.After(grace):
		lg.Warn("payment-svc: graceful stop timeout, forcing stop", zap.Duration("grace", grace))
		server.Stop()
		<-gracefulDone
		return true
	}
}

// newRedisClient 只构造延迟建连的客户端，不在启动期 PING（同 ca-svc 模板）。
func newRedisClient(cfg config.RedisConfig) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		Username: cfg.Username, // GC17 附表 B 的 ACL 账号名；为空 = default 账号
	})
}
