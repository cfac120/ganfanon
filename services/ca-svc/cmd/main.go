package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/contract"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
)

func main() {
	//1. Logger — MustNewFromEnv 从环境变量读取全部配置（SERVICE_NAME / LOG_MODE
	//   / LOG_LEVEL / LOG_DIR / LOG_MAX_*），失败 panics；cleanup 在退出前 Sync。
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	CALogger := logger.L()

	//2. Config — BaseConfig 公共项 + svcConfig 服务专项（cmd/config.go：
	//   HTTP_PORT/METRICS_PORT/DB_NAME/CA_MASTER_KEY，K8s 由 deployments.yaml 注入）。
	//   MustLoad：加载失败 panic（启动期无降级手段，堆栈直出根因，避免三行样板）
	config.MustLoad(".env")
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
	//   OT1：InitTracer 失败自行 WARN + 降级 noop，不返回错误、不阻断启动。
	//   服务名取注入值 SERVICE_NAME（GC43-A：与日志侧同源），不硬编码字面量。
	ctx := context.Background()
	_, tracerShutdown := otelx.InitTracer(ctx, os.Getenv("SERVICE_NAME"))
	defer tracerShutdown()

	//4.
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	//5. MySQL — 连接池；ca_db 独立数据库，遵守"每服务一库、禁止跨库 JOIN"架构规则。
	//   变量名用 database 避免 shadow pkg/db import。
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, svcCfg.DBName)
	database, err := db.NewMySQL(ctx, dsn)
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

	//9. gRPC Server — 拦截器链统一经 grpcx.NewServerUnaryInterceptors 装配点
	//     （recovery → metrics → auth → protovalidate 顺序由其内部固定，见 §3.9 P3）；
	//     otelgrpc StatsHandler 单独挂。
	//   调用方白名单为服务间拓扑契约（安全边界，非环境配置），保持代码内声明，
	//   与 user-svc 同风格，不进 env。
	validator, err := grpcx.NewValidator()
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: grpcx.NewValidator: %s", err.Error()))
	}

	server := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		// GC53：纯 gRPC 服务硬化——入站消息上限 1MB（与 REST 侧 http.MaxBytesReader 同额；
		// 只限入站，ContractRender 的 2MB 为出站响应、不受本项约束，CT2）；
		// Keepalive Time 30s / Timeout 10s / MinTime 5s（GC53 登记值）
		grpc.MaxRecvMsgSize(1024*1024),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: 5 * time.Second,
		}),
		grpc.ChainUnaryInterceptor(
			grpcx.NewServerUnaryInterceptors([]string{"order-svc", "user-svc"}, validator)...,
		),
	)

	certSvc := certificate.NewService(store, cache, rootCert, rootKey)
	ca.RegisterCertificateServiceServer(server, certSvc)

	// 合同模块与证书模块同 server 同拦截器链（§4.5 抬头）；零新 env / 零新指标 / 零 Kafka（CT9）。
	// 五参：合同 Store（新实例、同 *sql.DB）；证书 Store 作 CertFinder、*certificate.Service 作
	// SignatureVerifier（进程内本地调用，验签自动落 verify_cert 审计与指标，CT7）；
	// svcCfg.MasterKey 作 CT4 ③ 的 IP 摘要 HKDF 密钥源；withTx = pkg/db.WithTx 闭包
	// （签章状态迁移与签名插入同事务，CT3——PL100 事务注入，对齐 user-svc service 层惯例）。
	ca.RegisterContractServiceServer(server, contract.NewService(
		contract.NewMySQLStore(database),
		store,
		certSvc,
		svcCfg.MasterKey,
		func(ctx context.Context, fn func(*sql.Tx) error) error {
			return db.WithTx(ctx, database, fn)
		},
	))

	// gRPC Health Checking Protocol — K8s gRPC 健康探针（liveness + readiness 共用）。
	// 仅 MySQL 为硬依赖：CA5 允许 Redis 故障时降级为纯 MySQL status 检查继续服务，
	// 若将 Redis 纳入健康状态，Redis 故障会导致 Pod 被摘除甚至重启，与降级模型矛盾。
	_, healthCleanup := health.RegisterGRPCHealth(server,
		health.NewMySQLChecker(database),
	)
	defer healthCleanup()

	// 指标注册冲突 fail-fast（grpcx GR101）：同名收集器顶替时本包计数器
	// 采集端不可见，启动期显式校验（init 注册无法告警，链接顺序不确定）。
	if err := grpcx.ValidateRegistration(); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: grpcx metrics registration: %s", err.Error()))
	}

	//10. Metrics — 独立端口 /metrics（otelx 托管；同步 bind，绑定失败 fail-fast）。
	metricsStop, err := otelx.StartMetricsServer(svcCfg.MetricsAddr)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otelx.StartMetricsServer: %s", err.Error()))
	}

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
	case <-time.After(svcCfg.ShutdownGrace):
		CALogger.Warn("ca-svc: graceful stop timeout, forcing stop",
			zap.Duration("grace", svcCfg.ShutdownGrace))
		server.Stop()
		<-gracefulDone
	}
	CALogger.Info("ca-svc: gRPC server stopped")

	//12. metrics 最后停（关停窗口保留可观测性）
	metricsStop()
	CALogger.Info("ca-svc: shutdown complete")
}
