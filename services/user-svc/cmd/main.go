package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	usvcgrpc "github.com/cfac120/ganfanon/services/user-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
)

func main() {
	//1. logger
	cleanup := logger.MustNewFromEnv()
	defer cleanup()
	userLogger := logger.L()

	//2. config（BaseConfig 公共项 + svcConfig 服务专项，见 cmd/config.go）
	//   MustLoad：加载失败 panic（启动期无降级手段，堆栈直出根因，避免三行样板）
	config.MustLoad(".env")
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg, err := loadSvcConfig(cfg)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: loadSvcConfig: %s", err.Error()))
	}

	//3. observability（otelx 统一 bootstrap；seed-admin 为独立 binary，见 cmd/seedadmin）
	//   OT1：InitTracer 失败自行 WARN + 降级 noop，不返回错误、不阻断启动。
	//   服务名取注入值 SERVICE_NAME（GC43-A：日志 / 指标 / 追踪的 service.name 标签
	//   同一来源；logger 侧已 fail-fast 保证必填），不硬编码字面量。
	ctx := context.Background()
	traceProvider, tracerShutdown := otelx.InitTracer(ctx, os.Getenv("SERVICE_NAME"))
	defer tracerShutdown()

	//4.
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	//5. DB 名经 DB_NAME env 逐服务注入（pkg/config 约定，deployments.yaml 下发）
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, svcCfg.DBName)
	database, err := db.NewMySQL(ctx, dsn)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: db.NewMySQL: %s", err.Error()))
	}
	defer func() { _ = database.Close() }()

	//6.
	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		Username: cfg.Redis.Username, // GC17 附表 B 的 ACL 账号名；为空 = default 账号
	})
	if _, err := rdb.Ping(ctx).Result(); err != nil {
		_ = rdb.Close()
		userLogger.Fatal(fmt.Sprintf("user-svc: redis ping: %s", err.Error()))
	}
	defer func() { _ = rdb.Close() }()

	//7. store + 出站 client
	// 变量命名 userStore：不遮蔽 store 包名（tokenStore 构造需引用 store 包）
	userStore := store.NewMySQLStore(database)
	caConn, err := client.NewCAConn(svcCfg.CASvcAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: client.NewCAConn: %s", err.Error()))
	}
	caClient := client.NewClient(caConn)
	smtpSender := client.NewSMTPMailer(
		svcCfg.SMTPHost,
		svcCfg.SMTPPort,
		svcCfg.SMTPFrom,
		svcCfg.SMTPUsername,
		svcCfg.SMTPPassword,
	)

	//8. service 层依赖组装（显式注入，模板约定：不上 DI 框架）
	otpSvc := service.NewOTPService(rdb, smtpSender)
	assigner := service.NewAssigner(userStore)
	tokenStore := store.NewRedisTokenStore(rdb)
	txFunc := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	// JWT_SECRET_PREV 只用于验签侧（M4 中间件，见下方 Deps.JWTSecretPrev），签发侧不注入
	authSvc := service.NewAuthService(userStore, tokenStore, rdb, cfg.JWT.Secret, txFunc)
	registerSvc := service.NewRegisterService(userStore, caClient, otpSvc, assigner, txFunc)
	certAdminSvc := service.NewCertAdminService(userStore, caClient)
	supplierSvc := service.NewSupplierService(userStore, txFunc)
	customerSvc := service.NewCustomerService(userStore, txFunc)
	staffSvc := service.NewStaffService(userStore, tokenStore, txFunc)

	//9. REST router + gRPC server（同端口 h2c 复用）
	router := handler.NewRouter(handler.Deps{
		TracerProvider: traceProvider,
		ServiceName:    os.Getenv("SERVICE_NAME"),
		DB:             database,
		RDB:            rdb,
		JWTSecret:      cfg.JWT.Secret,
		JWTSecretPrev:  cfg.JWT.SecretPrev,
		Revocation:     tokenStore,
		AuthSvc:        authSvc,
		RegisterSvc:    registerSvc,
		OTPSvc:         otpSvc,
		CertAdminSvc:   certAdminSvc,
		CertReissueSvc: certAdminSvc,
		CustomerSvc:    customerSvc,
		SupplierSvc:    supplierSvc,
		StaffSvc:       staffSvc,
	})
	validator, err := grpcx.NewValidator()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: grpcx.NewValidator: %s", err.Error()))
	}
	// grpc cleanup 独立命名：避免覆盖 L37 的 logger cleanup（defer 求值虽各自
	// 捕获正确函数值，同名遮蔽易误读）
	grpcServer, grpcCleanup := usvcgrpc.NewServer(userStore, database, validator)
	defer grpcCleanup()
	httpHandler := handler.NewServer(router, grpcServer)
	httpServer := http.Server{Handler: httpHandler}
	httpServer.Protocols = new(http.Protocols)
	httpServer.Protocols.SetUnencryptedHTTP2(true)

	//10. metrics 独立端口（otelx 托管；同步 bind，绑定失败 fail-fast）。
	//    ST9：metrics 最后停——defer 注册于下方 outbox workerShutdown 之前，
	//    LIFO 保证 worker 排空先于 metrics 下线（关停窗口保留可观测性）。
	metricsStop, err := otelx.StartMetricsServer(svcCfg.MetricsAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: otelx.StartMetricsServer: %s", err.Error()))
	}
	defer metricsStop()

	//11. outbox worker（Kafka 事件异步投递）
	//    OB3：轮询间隔与批量取 OUTBOX_POLL_INTERVAL / OUTBOX_BATCH_SIZE 注入值，
	//    不得以 pkg/outbox 默认值代替。
	//    GC19：topic 取 KAFKA_TOPIC_USER 注入值，不得硬编码字面量。
	if svcCfg.KafkaTopicUser == "" {
		userLogger.Fatal("user-svc: KAFKA_TOPIC_USER is required (GC19: topic 名必须注入)")
	}
	workerCfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(strings.Split(cfg.Kafka.Brokers, ",")...),
		outbox.WithTableName("outbox"),
		outbox.WithPollInterval(svcCfg.OutboxPollInterval),
		outbox.WithBatchSize(svcCfg.OutboxBatchSize),
	)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: outbox.NewWorkerConfig: %s", err.Error()))
	}
	serializer := outbox.NewDefaultSerializer(svcCfg.KafkaTopicUser, service.EventTypeMap)
	serializer.SetTraceInjector(outbox.InjectTraceHeader)
	worker, err := outbox.NewWorker(database, serializer, *workerCfg)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: outbox.NewWorker: %s", err.Error()))
	}
	workerShutdown := worker.Start(ctx)
	defer workerShutdown(svcCfg.ShutdownGrace)

	//12. 监听 + graceful shutdown
	listener, err := net.Listen("tcp", svcCfg.HTTPAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: listen %s: %v", svcCfg.HTTPAddr, err))
	}
	go func() {
		userLogger.Info(fmt.Sprintf("http/grpc server listening on %s", svcCfg.HTTPAddr))
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			userLogger.Fatal(fmt.Sprintf("user-svc: http/grpc serve: %v", err))
		}
	}()
	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-shutdownCtx.Done()
	userLogger.Info("user-svc: received shutdown signal, gracefully stopping...")

	gracefulDone := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			userLogger.Warn(fmt.Sprintf("user-svc: http shutdown: %s", err.Error()))
		}
		grpcServer.GracefulStop()
		close(gracefulDone)
	}()
	select {
	case <-gracefulDone:
	case <-time.After(15 * time.Second):
		// 外层须大于内层 Shutdown 超时（10s）：等同时会边界竞态，
		// http 耗满预算时 GracefulStop 未获得任何宽限即被硬 Stop 覆盖
		userLogger.Warn("user-svc: graceful stop timeout (15s), forcing stop")
		_ = httpServer.Close()
		// GracefulStop 无超时参数，超时后必须硬 Stop 兜底，否则下方 <-gracefulDone 永久阻塞；
		// workerShutdown 内部 sync.Once，与退出时的 defer 重复调用无害（先触发的先生效）。
		// 预算取 SHUTDOWN_GRACE（GC53 ②）：worker 侧只跳过新投递，仍等当前批次结束。
		grpcServer.Stop()
		workerShutdown(svcCfg.ShutdownGrace)
		<-gracefulDone
	}
	userLogger.Info("user-svc: http/grpc server stopped")

	//13. metrics 由第 10 步的 defer 最后停（ST9：worker 排空 → metrics 下线）
	userLogger.Info("user-svc: shutdown complete")
}
