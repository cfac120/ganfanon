package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/db"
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
	if err := config.Load(".env"); err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: config.Load: %s", err.Error()))
	}
	cfg, err := config.UnmarshalBaseConfig()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: UnmarshalBaseConfig: %s", err.Error()))
	}
	svcCfg := loadSvcConfig(cfg)

	//3. observability（otelx 统一 bootstrap；seed-admin 为独立 binary，见 cmd/seedadmin）
	ctx := context.Background()
	traceProvider, tracerShutdown, err := otelx.InitTracer(ctx, "user-svc")
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: otelx.InitTracer: %s", err.Error()))
	}
	defer tracerShutdown()

	//4.
	if _, meterShutdown, err := otelx.InitMeter(); err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: otelx.InitMeter: %s", err.Error()))
	} else {
		defer meterShutdown()
	}

	//5. DB 名经 DB_NAME env 逐服务注入（pkg/config 约定，deployments.yaml 下发）
	dsn := db.MySQLDSN(cfg.DB.User, cfg.DB.Password, cfg.DB.Host, cfg.DB.Port, svcCfg.DBName)
	database, err := db.NewMySQL(dsn)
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
	validator, err := protovalidate.New()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: protovalidate.New: %s", err.Error()))
	}
	// grpc cleanup 独立命名：避免覆盖 L37 的 logger cleanup（defer 求值虽各自
	// 捕获正确函数值，同名遮蔽易误读）
	grpcServer, grpcCleanup := usvcgrpc.NewServer(userStore, database, validator)
	defer grpcCleanup()
	httpHandler := handler.NewServer(router, grpcServer)
	httpServer := http.Server{Handler: httpHandler}
	httpServer.Protocols = new(http.Protocols)
	httpServer.Protocols.SetUnencryptedHTTP2(true)

	//10. metrics 独立端口（otelx 托管 goroutine + 关停）
	metricsStop := otelx.StartMetricsServer(svcCfg.MetricsAddr)

	//11. outbox worker（Kafka 事件异步投递）
	workerCfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(strings.Split(cfg.Kafka.Brokers, ",")...),
		outbox.WithTableName("outbox"),
	)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: outbox.NewWorkerConfig: %s", err.Error()))
	}
	serializer := outbox.NewDefaultSerializer("user-events", service.EventTypeMap)
	serializer.SetTraceInjector(outbox.InjectTraceHeader)
	worker, err := outbox.NewWorker(database, serializer, *workerCfg)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: outbox.NewWorker: %s", err.Error()))
	}
	workerShutdown := worker.Start(ctx)
	defer workerShutdown(30 * time.Second)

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
		// workerShutdown 内部 sync.Once，与退出时的 defer 重复调用无害（先触发的 0 超时生效）
		grpcServer.Stop()
		workerShutdown(0)
		<-gracefulDone
	}
	userLogger.Info("user-svc: http/grpc server stopped")

	//13. metrics 最后停（关停窗口保留可观测性）
	metricsStop()
	userLogger.Info("user-svc: shutdown complete")
}
