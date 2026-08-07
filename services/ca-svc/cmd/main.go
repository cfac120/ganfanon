package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
	validateInterceptor "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
	"github.com/spf13/viper"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc"
)

func main() {
	// =========================================================================
	// 1. Logger — 结构化日志（zap），dev 模式同时输出控制台 + JSON 旋转文件
	//    MustNewFromEnv 从环境变量读取全部配置（SERVICE_NAME / LOG_MODE / LOG_LEVEL
	//    / LOG_DIR / LOG_MAX_*），失败 panics（启动阶段无 logger 可用）。
	//    cleanup 在进程退出前 Sync 缓冲区，确保日志不丢。
	// =========================================================================
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	CALogger := logger.L()

	// =========================================================================
	// 2. Config — viper 加载 .env + 环境变量，统一配置入口
	//    config.Load 内部已绑定 BaseConfig 全部字段到环境变量（含 ca.master_key）。
	//    K8s 无 .env 时自动降级为纯环境变量模式。
	// =========================================================================
	if err := config.Load(".env"); err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: config.Load: %s", err.Error()))
	}
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: UnmarshalBaseConfig: %s", err.Error()))
	}

	// =========================================================================
	// 3. Master Key — CA 根证书私钥加密主密钥（32 字节 AES-256-GCM）
	//    缺失或长度非法 → fail-fast：无主密钥无法解密已持久化的根证书。
	//    ca-svc 专属环境变量在自身 main 中显式 BindEnv + viper.GetString，
	//    不污染公用的 pkg/config.BaseConfig。
	// =========================================================================
	_ = viper.BindEnv("ca.master_key", "CA_MASTER_KEY")
	masterKey, err := base64.StdEncoding.DecodeString(viper.GetString("ca.master_key"))
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: decode CA_MASTER_KEY: %s", err.Error()))
	}

	// =========================================================================
	// 4. OpenTelemetry Tracing — OTLP HTTP exporter → Jaeger / Grafana Tempo
	//    每个 gRPC 请求自动注入 W3C trace context，调用链不断。
	//    defer Shutdown 用 Error 替代 Fatal —— defer 内 Fatal 会阻止其他 defers 执行。
	// =========================================================================
	ctx := context.Background()
	traceExp, err := otlptracehttp.New(ctx)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otlptracehttp.New: %s", err.Error()))
	}
	tracerProvider := trace.NewTracerProvider(trace.WithBatcher(traceExp))
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tracerProvider.Shutdown(shutdownCtx); err != nil {
			CALogger.Error(fmt.Sprintf("ca-svc: tracerProvider.Shutdown: %s", err.Error()))
		}
	}()
	otel.SetTracerProvider(tracerProvider)

	// =========================================================================
	// 5. OpenTelemetry Metrics — Prometheus exporter
	//    exporter 实现 metric.Reader 接口，收集 OTel 指标转为 Prometheus 格式。
	//    otel.SetMeterProvider 注册为全局——缺失则所有 OTel 指标静默丢弃。
	// =========================================================================
	promExporter, err := otelprom.New()
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: otelprom.New: %s", err.Error()))
	}
	meterProvider := metric.NewMeterProvider(metric.WithReader(promExporter))
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := meterProvider.Shutdown(shutdownCtx); err != nil {
			CALogger.Error(fmt.Sprintf("ca-svc: meterProvider.Shutdown: %s", err.Error()))
		}
	}()
	otel.SetMeterProvider(meterProvider)

	// =========================================================================
	// 6. MySQL — 连接池（25 open / 5 idle / 1min idle timeout / 5min lifetime）
	//    ca_db 独立数据库，遵守"每服务一库、禁止跨库 JOIN"架构规则。
	//    变量名用 database 避免 shadow pkg/db import。
	// =========================================================================
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, "ca_db")
	database, err := db.NewMySQL(dsn)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: db.NewMySQL: %s", err.Error()))
	}
	defer func() { _ = database.Close() }()

	// =========================================================================
	// 7. Redis — CRL Set 缓存（SADD/SISMEMBER）
	//    ca-svc 仅使用 ca:crl 一个 key，遵守项目 Redis key 前缀规则。
	//    不设 TTL（CRL 是持久集合，不应过期）。
	// =========================================================================
	rdb := redis.NewClient(&redis.Options{Addr: cfg.Redis.Addr()})
	if _, err := rdb.Ping(ctx).Result(); err != nil {
		_ = rdb.Close()
		CALogger.Fatal(fmt.Sprintf("ca-svc: redis ping: %s", err.Error()))
	}
	defer func() { _ = rdb.Close() }()

	// =========================================================================
	// 8. Store & Cache — 注入持久层和缓存层
	//    Store（MySQL）：certificates 表 CRUD + ca_root 表根证书存取
	//    Cache（Redis）：CRL Set（吊销证书序列号的集合，快速判吊销）
	// =========================================================================
	store := certificate.NewMySQLStore(database)
	cache := certificate.NewRedisCache(rdb)

	// =========================================================================
	// 9. InitCA — 根 CA 自举（幂等 + 并发安全）
	//    首次启动：生成 RSA 2048 自签 CA 证书，AES-256-GCM 加密私钥后写入 ca_root
	//    重启恢复：从 ca_root 解密加载已有根证书
	//    多副本并发：INSERT IGNORE 竞赛，败者回读胜出者记录
	//    返回 (根证书, 私钥)，供签发终端实体证书使用。
	// =========================================================================
	rootCert, rootKey, err := certificate.InitCA(ctx, store, masterKey)
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: InitCA: %s", err.Error()))
	}

	// =========================================================================
	// 10. gRPC Server — 注册拦截器链 + 服务实现
//     拦截器执行顺序（认证先于校验：未授权请求不消耗校验资源、不泄露格式合法性信息）：
//       recovery.UnaryServerInterceptor            — panic recovery，防单请求崩溃拖垮进程
//       grpcx.ServiceAuthInterceptor                — 服务间认证（x-caller-service 白名单）
//       protovalidate.UnaryServerInterceptor        — proto 消息校验（buf.validate 注解）
//     otelgrpc.NewServerHandler()                   — StatsHandler，自动创建 span
// =========================================================================
validator, err := protovalidate.New()
if err != nil {
	CALogger.Fatal(fmt.Sprintf("ca-svc: protovalidate.New: %s", err.Error()))
}

server := grpc.NewServer(
	grpc.StatsHandler(otelgrpc.NewServerHandler()),
	grpc.ChainUnaryInterceptor(
		recovery.UnaryServerInterceptor(),
		grpcx.ServiceAuthInterceptor([]string{"user-svc", "contract-svc"}),
		validateInterceptor.UnaryServerInterceptor(validator),
	),
)

	ca.RegisterCAServiceServer(server, certificate.NewService(store, cache, rootCert, rootKey))

	// gRPC Health Checking Protocol — K8s gRPC 健康探针（liveness + readiness 共用）。
	// 仅 MySQL 为硬依赖：CA5 允许 Redis 故障时降级为纯 MySQL status 检查继续服务，
	// 若将 Redis 纳入健康状态，Redis 故障会导致 Pod 被摘除甚至重启，与降级模型矛盾。
	_, healthCleanup := health.RegisterGRPCHealth(server,
		health.NewMySQLChecker(database),
	)
	defer healthCleanup()

	// =========================================================================
	// 11. Metrics HTTP Server — /metrics 端点（Prometheus scrape）
	//     端口 :9086，与 gRPC :8086 独立。
	//     goroutine 运行，主 goroutine 等待信号优雅关闭。
	// =========================================================================
	metricsServer := &http.Server{
		Addr:              ":9086",
		Handler:           promhttp.Handler(),
		ReadHeaderTimeout: 5 * time.Second, // 防 slowloris
	}

	go func() {
		CALogger.Info("metrics server listening on :9086")
		// 用 Error 而非 Fatal：goroutine 内 Fatal 会 os.Exit 跳过全部 defer
		//（logger Sync / tracer flush / DB close），且指标端点失效不致命
		if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			CALogger.Error(fmt.Sprintf("ca-svc: metrics server: %s", err.Error()))
		}
	}()

	// =========================================================================
	// 12. Graceful Shutdown — signal → GracefulStop → 清理
	//     gRPC goroutine 运行在 :8086，主 goroutine 阻塞在 signal。
	//     SIGINT/SIGTERM → ctx.Done() → GracefulStop 拒新请求、等待进行中请求完成。
	//     最后独立关闭 metrics HTTP server。
	// =========================================================================
	listener, err := net.Listen("tcp", ":8086")
	if err != nil {
		CALogger.Fatal(fmt.Sprintf("ca-svc: listen :8086: %v", err))
	}

	go func() {
		CALogger.Info("gRPC server listening on :8086")
		// ErrServerClosed 属正常关闭路径（GracefulStop/Stop 触发），不能 Fatal
		if err := server.Serve(listener); err != nil && err != grpc.ErrServerStopped {
			CALogger.Fatal(fmt.Sprintf("ca-svc: gRPC serve: %v", err))
		}
	}()

	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-shutdownCtx.Done()
	CALogger.Info("ca-svc: received shutdown signal, gracefully stopping...")

	// GracefulStop 无内置超时：挂死请求会阻塞关闭流程。
	// 10s 内未完成则强制 Stop（拒新请求 + 取消进行中 RPC），
	// 避免耗尽 K8s 默认 30s terminationGracePeriodSeconds 后被 SIGKILL。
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

	metricsShutdownCtx, metricsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer metricsCancel()
	if err := metricsServer.Shutdown(metricsShutdownCtx); err != nil {
		CALogger.Error(fmt.Sprintf("ca-svc: metrics server shutdown: %s", err.Error()))
	}
	CALogger.Info("ca-svc: shutdown complete")
}
