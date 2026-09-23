package main

import (
	"context"
	"fmt"
	"net"
	"os/signal"
	"syscall"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	validateInterceptor "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

func main() {
	//1. Logger — MustNewFromEnv 从环境变量读取全部配置（SERVICE_NAME / LOG_MODE
	//   / LOG_LEVEL / LOG_DIR / LOG_MAX_*），失败 panics；cleanup 在退出前 Sync。
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	CALogger := logger.L()

	//2. Config — BaseConfig 公共项 + svcConfig 服务专项（cmd/config.go：
	//   HTTP_PORT/METRICS_PORT/DB_NAME/CA_MASTER_KEY，K8s 由 deployments.yaml 注入）。
	if err := config.Load(".env"); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: config.Load: %s", err.Error()))
	}
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg, err := loadSvcConfig(cfg)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: loadSvcConfig: %s", err.Error()))
	}

	//3. Observability — otelx 统一 bootstrap（tracer 全局注册，纯 gRPC 服务
	//   无需向下游传递 provider：otelgrpc StatsHandler 读全局）。
	ctx := context.Background()
	if _, tracerShutdown, err := otelx.InitTracer(ctx, "ca-svc"); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otelx.InitTracer: %s", err.Error()))
	} else {
		defer tracerShutdown()
	}

	//4.
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	//5. MySQL — 连接池；ca_db 独立数据库，遵守"每服务一库、禁止跨库 JOIN"架构规则。
	//   变量名用 database 避免 shadow pkg/db import。
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, svcCfg.DBName)
	database, err := db.NewMySQL(dsn)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: db.NewMySQL: %s", err.Error()))
	}
	defer func() { _ = database.Close() }()

	//6. Redis — CRL Set 缓存（SADD/SISMEMBER）。仅 ca:crl 一个 key（GC17 前缀规则），
	//   不设 TTL（CRL 是持久集合，不应过期）。
	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		Username: cfg.Redis.Username, // GC17 附表 B 的 ACL 账号名；为空 = default 账号
	})
	if _, err := rdb.Ping(ctx).Result(); err != nil {
		_ = rdb.Close()
		CALogger.Fatal(fmt.Sprintf("ca-svc: redis ping: %s", err.Error()))
	}
	defer func() { _ = rdb.Close() }()

	//7. Store & Cache — Store（MySQL）certificates/ca_root 表；Cache（Redis）CRL Set。
	store := certificate.NewMySQLStore(database)
	cache := certificate.NewRedisCache(rdb)

	//8. InitCA — 根 CA 自举（幂等 + 并发安全）：首启生成 RSA 2048 自签 CA，
	//   AES-256-GCM 加密私钥写入 ca_root；重启从 ca_root 解密加载；
	//   多副本并发 INSERT IGNORE 竞赛，败者回读胜出者记录。
	rootCert, rootKey, err := certificate.InitCA(ctx, store, svcCfg.MasterKey)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: InitCA: %s", err.Error()))
	}

	//9. gRPC Server — 拦截器链（认证先于校验：未授权请求不消耗校验资源）：
	//     recovery → ServiceAuthInterceptor → protovalidate；otelgrpc StatsHandler。
	//   调用方白名单为服务间拓扑契约（安全边界，非环境配置），保持代码内声明，
	//   与 user-svc 同风格，不进 env。
	validator, err := protovalidate.New()
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: protovalidate.New: %s", err.Error()))
	}

	server := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(
			recovery.UnaryServerInterceptor(),
			grpcx.ServiceAuthInterceptor([]string{"order-svc", "user-svc"}),
			validateInterceptor.UnaryServerInterceptor(validator),
		),
	)

	ca.RegisterCertificateServiceServer(server, certificate.NewService(store, cache, rootCert, rootKey))

	// gRPC Health Checking Protocol — K8s gRPC 健康探针（liveness + readiness 共用）。
	// 仅 MySQL 为硬依赖：CA5 允许 Redis 故障时降级为纯 MySQL status 检查继续服务，
	// 若将 Redis 纳入健康状态，Redis 故障会导致 Pod 被摘除甚至重启，与降级模型矛盾。
	_, healthCleanup := health.RegisterGRPCHealth(server,
		health.NewMySQLChecker(database),
	)
	defer healthCleanup()

	//10. Metrics — 独立端口 /metrics（otelx 托管 goroutine + 关停）。
	metricsStop := otelx.StartMetricsServer(svcCfg.MetricsAddr)

	//11. 监听 + Graceful Shutdown — SIGINT/SIGTERM → GracefulStop 拒新请求、
	//    等待进行中请求完成；10s 未完成强制 Stop（避免耗尽 K8s 30s 优雅期被 SIGKILL）。
	listener, err := net.Listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: listen %s: %v", svcCfg.HTTPAddr, err))
	}

	go func() {
		CALogger.Info(fmt.Sprintf("gRPC server listening on %s", svcCfg.HTTPAddr))
		// ErrServerStopped 属正常关闭路径（GracefulStop/Stop 触发），不能 Fatal
		if err := server.Serve(listener); err != nil && err != grpc.ErrServerStopped {
			CALogger.Fatal(fmt.Sprintf("ca-svc: gRPC serve: %v", err))
		}
	}()

	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-shutdownCtx.Done()
	CALogger.Info("ca-svc: received shutdown signal, gracefully stopping...")

	// GracefulStop 无内置超时：挂死请求会阻塞关闭流程。
	gracefulDone := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(gracefulDone)
	}()
	select {
	case <-gracefulDone:
	case <-time.After(10 * time.Second):
		CALogger.Warn("ca-svc: graceful stop timeout (10s), forcing stop")
		server.Stop()
		<-gracefulDone
	}
	CALogger.Info("ca-svc: gRPC server stopped")

	//12. metrics 最后停（关停窗口保留可观测性）
	metricsStop()
	CALogger.Info("ca-svc: shutdown complete")
}
