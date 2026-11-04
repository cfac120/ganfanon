package main

import (
	"context"
	"database/sql"
	"errors"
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
	os.Exit(run())
}

// run 只持有最外层收尾（logger cleanup）；全部业务资源在 startup 内注册 defer。
// N1：zap 的 Fatal 走 os.Exit，defer 无论注册在哪一层都不会执行——fail-fast 统一经
// fatal 助手在 startup 作用域退出，配合 startup 入口的显式 cleanup（见其注释），
// 已导出未导出的 span / 已打开的 DB / Redis 连接才有确定的收尾路径。
func run() int {
	//1. Logger — MustNewFromEnv 从环境变量读取全部配置（SERVICE_NAME / LOG_MODE
	//   / LOG_LEVEL / LOG_DIR / LOG_MAX_*），失败 panics；cleanup 在退出前 Sync。
	baseCleanup := logger.MustNewFromEnv()
	defer baseCleanup()

	config.MustLoad(".env")
	return startup(baseCleanup)
}

// startup 装配全部依赖与服务器并阻塞至关停，返回进程退出码（资源 defer 在本作用域收尾）。
func startup(baseCleanup func()) int {
	lg := logger.L()

	//2. Config — svcConfig 服务专项在 cmd/config.go 加载（HTTP_PORT/METRICS_PORT/
	//   DB_NAME/CA_MASTER_KEY，K8s 由 deployments.yaml 注入）；BaseConfig 公共项已由
	//   run 内 MustLoad 载入。baseCleanup 与 run 的 defer 重复注册幂等（lumberjack
	//   Sync 二次为空操作），形参保留是「fail 路径先经本作用域」的编译期证据。
	_ = baseCleanup
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		fatal(lg, "ca-svc: UnmarshalBaseConfig", err)
	}
	svcCfg, err := loadSvcConfig(cfg)
	if err != nil {
		fatal(lg, "ca-svc: loadSvcConfig", err)
	}

	//3. Observability — otelx 统一 bootstrap（tracer 全局注册，纯 gRPC 服务
	//   无需向下游传递 provider：otelgrpc StatsHandler 读全局）。
	//   OT1：InitTracer 失败自行 WARN + 降级 noop，不返回错误、不阻断启动。
	//   服务名取注入值 SERVICE_NAME（GC43-A：与日志侧同源），不硬编码字面量。
	ctx := context.Background()

	// 启动链统一超时：MySQL 连接 / InitCA 全部走 startupCtx，
	// 依赖挂起时启动 fail-fast（30s，caStartupTimeout），不无限卡在启动阶段等探针兜底。
	// 超时即退出、交由 K8s 重启策略处置；InitCA 结果为纯返回值、无 ctx 滞留，可安全 cancel。
	startupCtx, cancelStartup := context.WithTimeout(ctx, caStartupTimeout)
	defer cancelStartup()

	_, tracerShutdown := otelx.InitTracer(ctx, os.Getenv("SERVICE_NAME"))
	defer tracerShutdown()

	//4. Meter — otelx.InitMeter 初始化指标导出器（注册冲突由紧随其后的
	//   ValidateRegistration 显式校验，采集端口本体在步 10 启动）。
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		fatal(lg, "ca-svc: otelx.InitMeter", err)
	} else {
		defer meterShutdown()
	}

	//5. MySQL — 连接池；ca_db 独立数据库，遵守"每服务一库、禁止跨库 JOIN"架构规则。
	//   变量名用 database 避免 shadow pkg/db import。
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, svcCfg.DBName)
	database, err := db.NewMySQL(startupCtx, dsn)
	if err != nil {
		fatal(lg, "ca-svc: db.NewMySQL", err)
	}
	defer func() { _ = database.Close() }()

	//6. Redis — CRL Set 缓存（SADD/SISMEMBER）。仅 ca:crl 一个 key（GC17 前缀规则），
	//   不设 TTL（CRL 是持久集合，不应过期）。Redis 不是启动硬依赖：go-redis 延迟建连，
	//   首次操作才拨号；不可用时验签按 CA5 降级到 MySQL status，吊销写 CRL 失败仅 WARN。
	rdb := newRedisClient(cfg.Redis)
	defer func() { _ = rdb.Close() }()

	//7. Store & Cache — Store（MySQL）certificates/ca_root 表；Cache（Redis）CRL Set。
	store := certificate.NewMySQLStore(database)
	cache := certificate.NewRedisCache(rdb)

	//8. InitCA — 根 CA 自举（幂等 + 并发安全）：首启生成 RSA 2048 自签 CA，
	//   AES-256-GCM 加密私钥写入 ca_root；重启从 ca_root 解密加载；
	//   多副本并发 INSERT IGNORE 竞赛，败者回读胜出者记录。
	rootCert, rootKey, err := certificate.InitCA(startupCtx, store, svcCfg.MasterKey)
	if err != nil {
		fatal(lg, "ca-svc: InitCA", err)
	}

	//9. gRPC Server — 拦截器链统一经 grpcx.NewServerUnaryInterceptors 装配点
	//     （recovery → metrics → auth → protovalidate 顺序由其内部固定，见 §3.9 P3）；
	//     otelgrpc StatsHandler 单独挂。
	//   调用方白名单为服务间拓扑契约（安全边界，非环境配置），保持代码内声明，
	//   与 user-svc 同风格，不进 env。
	validator, err := grpcx.NewValidator()
	if err != nil {
		fatal(lg, "ca-svc: grpcx.NewValidator", err)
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
	// （签章状态迁移与签名插入同事务，CT3——事务注入点，对齐 user-svc service 层惯例）。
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

	// 指标注册冲突 fail-fast：同名收集器顶替时本包计数器采集端不可见，
	// 启动期显式校验（init 注册无法告警，链接顺序不确定）。
	if err := grpcx.ValidateRegistration(); err != nil {
		fatal(lg, "ca-svc: grpcx metrics registration", err)
	}

	//10. Metrics — 独立端口 /metrics（otelx 托管；同步 bind，绑定失败 fail-fast）。
	metricsStop, err := otelx.StartMetricsServer(svcCfg.MetricsAddr)
	if err != nil {
		fatal(lg, "ca-svc: otelx.StartMetricsServer", err)
	}

	//11. 监听 + Graceful Shutdown — SIGINT/SIGTERM → GracefulStop 拒新请求、
	//    等待进行中请求完成；排空预算耗尽强制 Stop（避免耗尽 K8s 30s 优雅期被 SIGKILL）。
	listener, err := net.Listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		fatal(lg, fmt.Sprintf("ca-svc: listen %s", svcCfg.HTTPAddr), err)
	}

	// Serve 失败不得在子 goroutine 内调 fatal：os.Exit 发生在哪个作用域，只有该作用域之前
	// 注册的 defer 会执行——子 goroutine 里退出会跳过 startup 的全部收尾。
	// 改经 channel 回主 goroutine，与信号关停共用同一收尾路径。
	serveErr := make(chan error, 1)
	go func() {
		lg.Info(fmt.Sprintf("gRPC server listening on %s", svcCfg.HTTPAddr))
		// ErrServerStopped 属正常关闭路径（GracefulStop/Stop 触发），不是故障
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
		lg.Info("ca-svc: received shutdown signal, gracefully stopping...")
		if gracefulStop(server, lg, svcCfg.ShutdownGrace) {
			exitCode = 1
		}
	case err, ok := <-serveErr:
		if !ok {
			break // Serve 已按正常关闭路径返回
		}
		lg.Error("ca-svc: gRPC serve failed, shutting down", zap.Error(err))
		server.Stop()
	}
	lg.Info("ca-svc: gRPC server stopped")

	//12. metrics 最后停（关停窗口保留可观测性）
	metricsStop()
	if exitCode != 0 {
		lg.Error("ca-svc: shutdown incomplete")
		return exitCode
	}
	lg.Info("ca-svc: shutdown complete")
	return 0
}

// fatal 启动/运行期 fail-fast 统一出口：ERROR 落文本后在**当前作用域**退出——
// zap 的 Fatal 即 os.Exit(1)，startup 内先于此注册的 defer 得以执行（N1）；
// 消息格式与原 lg.Fatal(fmt.Sprintf("%s: %s", msg, err)) 逐字一致（MR101）。
func fatal(lg *zap.Logger, msg string, err error) {
	lg.Error(fmt.Sprintf("%s: %v", msg, err))
	os.Exit(1)
}

// gracefulStop 优雅排空进行中请求，预算耗尽即强制停（GC53 ②）；返回 true 表示预算
// 耗尽、调用方须以非零码退出（GC53 ⑦）。GracefulStop 无内置超时：挂死请求会永久
// 阻塞关闭流程，故另起 goroutine 并以 channel 判定。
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
		lg.Warn("ca-svc: graceful stop timeout, forcing stop", zap.Duration("grace", grace))
		server.Stop()
		<-gracefulDone
		return true
	}
}

// newRedisClient 只构造延迟建连的客户端，不在启动期 PING。
// Redis 不可用不得阻断进程启动（CA5：MySQL 为唯一硬依赖）。
func newRedisClient(cfg config.RedisConfig) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     cfg.Addr,
		Password: cfg.Password,
		Username: cfg.Username, // GC17 附表 B 的 ACL 账号名；为空 = default 账号
	})
}
