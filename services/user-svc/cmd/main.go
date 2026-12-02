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
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	usvcgrpc "github.com/cfac120/ganfanon/services/user-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
)

// maxRequestBodyBytes REST 请求体上限（GC53：1MB，超限 413——HTTP 层拦下，
// 不进 handler、不产生业务 code，响应体为空，FE7 已登记例外）。
const maxRequestBodyBytes = 1 << 20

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
	// 下游长连接由装配层持有并 defer Close（§4.1 gRPC 调用方连接管理）：注册于业务
	// 关停之前，LIFO 下排在 HTTP/gRPC 排空、outbox worker 停摆之后，关停窗口内的在途
	// 调用先排空再断连接（避免 ca-svc 侧看到 RST 而非 GOAWAY）。
	defer func() { _ = caConn.Close() }()
	smtpMailer := client.NewSMTPMailer(
		svcCfg.SMTPHost,
		svcCfg.SMTPPort,
		svcCfg.SMTPFrom,
		svcCfg.SMTPUsername,
		svcCfg.SMTPPassword,
	)

	//8. service 层依赖组装（显式注入，模板约定：不上 DI 框架）
	// 业务时区 Asia/Shanghai（GC17 附表 A「次日零点」TTL 族 / GC28 ④ 每日任务时刻）；
	// 容器默认 UTC，缺省会令解锁时刻系统性偏移 8 小时。
	bizLoc := service.ShanghaiLocation()
	otpSvc := service.NewOTPService(rdb, smtpMailer, bizLoc)
	challengeSvc := service.NewChallengeService(rdb)
	assigner := service.NewAssigner(userStore)
	tokenStore := store.NewRedisTokenStore(rdb)
	txFunc := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	// JWT_SECRET_PREV 只用于验签侧（M4 中间件 / gRPC GetUserStats 透传验签），
	// 签发侧不注入
	authSvc := service.NewAuthService(userStore, tokenStore, rdb, cfg.JWT.Secret, otpSvc, txFunc, bizLoc)
	registerSvc := service.NewRegisterService(userStore, caClient, otpSvc, assigner, challengeSvc, smtpMailer, txFunc)
	certAdminSvc := service.NewCertAdminService(userStore, caClient, challengeSvc)
	supplierSvc := service.NewSupplierService(userStore, tokenStore, txFunc)
	customerSvc := service.NewCustomerService(userStore, txFunc)
	staffSvc := service.NewStaffService(userStore, tokenStore, smtpMailer, txFunc)
	deadLetterSvc := service.NewDeadLetterService(userStore, txFunc, svcCfg.KafkaTopicUser)

	//9. REST router + gRPC server（同端口 h2c 复用）
	router := handler.NewRouter(handler.Deps{
		TracerProvider:    traceProvider,
		ServiceName:       os.Getenv("SERVICE_NAME"),
		DB:                database,
		RDB:               rdb,
		JWTSecret:         cfg.JWT.Secret,
		JWTSecretPrev:     cfg.JWT.SecretPrev,
		Revocation:        tokenStore,
		TrustedProxyCIDRs: svcCfg.TrustedProxyCIDRs,
		Store:             userStore,
		AuthSvc:           authSvc,
		RegisterSvc:       registerSvc,
		ChallengeSvc:      challengeSvc,
		CertAdminSvc:      certAdminSvc,
		CertReissueSvc:    certAdminSvc,
		CustomerSvc:       customerSvc,
		SupplierSvc:       supplierSvc,
		StaffSvc:          staffSvc,
		DeadLetterSvc:     deadLetterSvc,
	})
	validator, err := grpcx.NewValidator()
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: grpcx.NewValidator: %s", err.Error()))
	}
	// grpc cleanup 独立命名：避免覆盖 L37 的 logger cleanup（defer 求值虽各自
	// 捕获正确函数值，同名遮蔽易误读）
	grpcServer, grpcCleanup := usvcgrpc.NewServer(userStore, database, validator, cfg.JWT.Secret, cfg.JWT.SecretPrev)
	defer grpcCleanup()

	// GC53 ③：SIGTERM 后 /ready 立即非 200（摘流量先于停连接）
	var shuttingDown atomic.Bool
	httpHandler := handler.NewServer(router, grpcServer)
	rootHandler := readyGateHandler(&shuttingDown, httpHandler)

	httpServer := newHTTPServer(rootHandler)

	//10. metrics 独立端口（otelx 托管；同步 bind，绑定失败 fail-fast）。
	//    ST9：metrics 最后停——defer 注册于下方 outbox workerShutdown 之前，
	//    LIFO 保证 worker 排空先于 metrics 下线（关停窗口保留可观测性）。
	metricsStop, err := otelx.StartMetricsServer(svcCfg.MetricsAddr)
	if err != nil {
		userLogger.Fatal(fmt.Sprintf("user-svc: otelx.StartMetricsServer: %s", err.Error()))
	}
	defer metricsStop()

	//11. 每日供应商全量快照定时器（U22 / GC28）：00:00 Asia/Shanghai 发布
	//     full_snapshot=true 的 user.supplier.changed；多副本经 leader 锁选举。
	//     GC53 ⑥：stop 主动释放 leader 锁（Lua 校验 holder）。defer 注册必须早于下方
	//     workerShutdown——LIFO 才能做到「④ outbox 排空先于⑥ 释锁」（释锁过早会让其
	//     他副本在本副本仍在投递时接管 leadership）。
	snapshotCron := service.NewSupplierSnapshotCron(userStore, rdb, txFunc)
	cronStop := snapshotCron.Start(ctx)
	defer cronStop()

	//12. outbox worker（Kafka 事件异步投递）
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

	//13. 监听 + graceful shutdown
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

	// GC53 ①：先摘流量——/ready 立即非 200，再进入停连接 / 排空
	shuttingDown.Store(true)

	// 排空预算取 SHUTDOWN_GRACE（GC53 ②；配置修订项 #3 落地——不再硬编码 10s/15s）。
	// 外层预算 = grace + 5s：须大于内层 Shutdown 超时，避免 http 耗满预算时
	// GracefulStop 未获得任何宽限即被硬 Stop 覆盖的边界竞态。
	gracefulDone := make(chan struct{})
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), svcCfg.ShutdownGrace)
		defer cancel()
		if err := httpServer.Shutdown(sctx); err != nil {
			userLogger.Warn(fmt.Sprintf("user-svc: http shutdown: %s", err.Error()))
		}
		// GC53 ①：先让 gRPC readiness 转为 NOT_SERVING 并结束健康 Watch，再排空 RPC。
		// cleanup 幂等，defer 保留为异常路径兜底。
		grpcCleanup()
		grpcServer.GracefulStop()
		close(gracefulDone)
	}()
	select {
	case <-gracefulDone:
	case <-time.After(svcCfg.ShutdownGrace + 5*time.Second):
		// GracefulStop 无超时参数，超时后必须硬 Stop 兜底，否则下方 <-gracefulDone 永久阻塞；
		// workerShutdown 内部 sync.Once，与退出时的 defer 重复调用无害（先触发的先生效）。
		// worker 侧只跳过新投递，仍等当前批次结束（GC53 ④）。
		userLogger.Warn("user-svc: graceful stop timeout, forcing stop")
		_ = httpServer.Close()
		grpcServer.Stop()
		workerShutdown(svcCfg.ShutdownGrace)
		<-gracefulDone
		// GC53 ⑦：优雅排空被超时打断属异常停机，必须以非零码退出（K8s 据此
		// 区分「优雅排空成功」与「被强制打断」），跳过 defers 与强制退出语义一致。
		userLogger.Error("user-svc: forced shutdown after grace timeout")
		os.Exit(1)
	}
	userLogger.Info("user-svc: http/grpc server stopped")

	//14. metrics 由第 10 步的 defer 最后停（ST9：worker 排空 → 释锁 → metrics 下线）
	userLogger.Info("user-svc: shutdown complete")
}

// readyGateHandler GC53 ①：SIGTERM 后 /ready 立即返回 503（新请求摘流量），
// 其余路径原样分发。REST 请求体上限 1MB（MaxBytesReader，超限 413、响应体为空）。
// newHTTPServer 构造业务端口的 http.Server（GC53 四项超时 + HTTP1/h2c 双协议）。
//
// Protocols 是位掩码：非 nil 时服务端**完全按用户位集**判定（net/http server.go
// protocols()），零值不含 HTTP1。只置 UnencryptedHTTP2 会让 HTTP/1.1 请求在
// `if !protos.HTTP1() { return }` 处被直接关连接（表现为 Connection reset by peer），
// REST 与 compose healthcheck 全部失效——故必须显式同时开启 HTTP1。
func newHTTPServer(h http.Handler) *http.Server {
	srv := &http.Server{
		Handler:           h,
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

func readyGateHandler(shuttingDown *atomic.Bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shuttingDown.Load() && r.URL.Path == "/ready" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		isGRPC := r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")
		if !isGRPC && r.Body != nil && r.ContentLength > maxRequestBodyBytes {
			// 仅已知长度超限时直接 413；未知长度（chunked）交由下方 MaxBytesReader
			// 流式限制，h2c REST 同样适用，gRPC 帧由 MaxRecvMsgSize 独立限制。
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if !isGRPC && r.Body != nil {
			limited := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
			if r.ContentLength < 0 {
				// 未知长度无法在进入 handler 前判断；在中间件内按上限流式读取，
				// 小请求回填 body，超限统一 413（而不是落成绑定 400）。
				body, err := io.ReadAll(limited)
				if err != nil {
					if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
						w.WriteHeader(http.StatusRequestEntityTooLarge)
					} else {
						w.WriteHeader(http.StatusBadRequest)
					}
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			} else {
				r.Body = limited
			}
		}
		next.ServeHTTP(w, r)
	})
}
