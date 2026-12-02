// Command gateway 是 CeramicTrade 唯一的浏览器入口：REST 反代、三端 SSR、
// 双维度限流、Dashboard 聚合与审计日志查询代理（GW1–GW17）。
//
// 无数据库、无 migrations、无 Kafka、无 gRPC server、无 DI 框架；
// 不处理 WebSocket（/ws/chat 经 Ingress 直连 notify-svc）、不配 TLS（仅在 Ingress 终止）。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"github.com/cfac120/ganfanon/services/gateway/internal/auditlog"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/cfac120/ganfanon/services/gateway/internal/ratelimit"
	"github.com/cfac120/ganfanon/web"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.uber.org/zap"
)

// HTTP 硬化参数（GC53）。
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 120 * time.Second
	redisPingTimeout  = 5 * time.Second
)

func main() {
	// ST8 第 1 步：logger 最先初始化，cleanup 最早 defer、最后执行。
	logCleanup := logger.MustNewFromEnv()
	defer logCleanup()

	if err := run(); err != nil {
		logger.L().Error("gateway: startup failed", zap.Error(err))
		os.Exit(1)
	}
}

func run() error {
	// 第 2 步：配置（必需键清单取自 GC43-B，不复制）。
	config.MustLoad(".env")
	base, err := config.UnmarshalBaseConfig()
	if err != nil {
		return fmt.Errorf("gateway: 装载基础配置: %w", err)
	}
	cfg, err := loadSvcConfig(base)
	if err != nil {
		return err
	}

	// 第 3 步：OTel（失败降级 noop、不阻断启动）+ gRPC 指标注册校验。
	serviceName := os.Getenv("SERVICE_NAME")
	if serviceName == "" {
		serviceName = "gateway"
	}
	_, tracerShutdown := otelx.InitTracer(context.Background(), serviceName)
	_, meterShutdown, err := otelx.InitMeter()
	if err != nil {
		return fmt.Errorf("gateway: 初始化 meter: %w", err)
	}
	if err := grpcx.ValidateRegistration(); err != nil {
		return fmt.Errorf("gateway: gRPC 指标注册: %w", err)
	}

	// 第 4 步：Redis（启动 Ping fail-fast；运行期吊销检查仍按 M4 降级）。
	rdb := redis.NewClient(&redis.Options{
		Addr:     base.Redis.Addr,
		Username: base.Redis.Username,
		Password: base.Redis.Password,
	})
	pingCtx, pingCancel := context.WithTimeout(context.Background(), redisPingTimeout)
	err = rdb.Ping(pingCtx).Err()
	pingCancel()
	if err != nil {
		_ = rdb.Close()
		return fmt.Errorf("gateway: Redis 初始 Ping 失败: %w", err)
	}

	// 第 5 步：出站 REST / gRPC clients。
	rest, err := proxy.NewRESTClient(cfg.RestTargets)
	if err != nil {
		_ = rdb.Close()
		return err
	}
	stats, err := dashboard.NewStatsClients(cfg.GRPCTargets)
	if err != nil {
		_ = rdb.Close()
		return err
	}

	// 第 6 步：认证入口（SSR cookie 与 Bearer 共用同一 M4 验签面）。
	store := auth.NewRedisRevocation(rdb)
	session, err := auth.NewSessionManager(base.JWT.Secret, base.JWT.SecretPrev, store, cfg.SSRCookieKey)
	if err != nil {
		_ = stats.Close()
		_ = rdb.Close()
		return err
	}
	bearer := auth.NewBearerDeps(base.JWT.Secret, base.JWT.SecretPrev, store)

	// 第 7 步：双维度限流（共享服务根 ctx，HTTP 排空后 cancel）。
	rootCtx, rootCancel := context.WithCancel(context.Background())
	ipOnly, roleOnly, err := ratelimit.NewPair(rootCtx, ratelimit.Options{
		IPRPS: cfg.IPRPS, IPBurst: cfg.IPBurst, RoleRPS: cfg.RoleRPS,
	})
	if err != nil {
		rootCancel()
		_ = stats.Close()
		_ = rdb.Close()
		return err
	}

	// 第 8 步：聚合 / 审计 / 反代。
	aggregator, err := dashboard.NewAggregator(stats, rest)
	if err != nil {
		rootCancel()
		_ = stats.Close()
		_ = rdb.Close()
		return err
	}
	esClient, err := auditlog.NewESSearchClient(cfg.ESURL, cfg.ESAPIKey)
	if err != nil {
		rootCancel()
		_ = stats.Close()
		_ = rdb.Close()
		return err
	}
	auditHandler := auditlog.NewHandler(auditlog.NewService(esClient), cfg.UpstreamTimeout)

	p, err := proxy.NewProxy(proxy.ProxyConfig{
		Targets:         cfg.RestTargets,
		UpstreamTimeout: cfg.UpstreamTimeout,
		TrustedCIDRs:    cfg.TrustedProxyCIDRs,
		CORSOrigins:     cfg.CORSOrigins,
		S3Origin:        cfg.S3Origin,
		Session:         session,
	})
	if err != nil {
		rootCancel()
		_ = stats.Close()
		_ = rdb.Close()
		return err
	}

	// 第 9 步：docs 开关（启用时才解析并校验生成物）。
	var docsHandler http.Handler
	if cfg.APIDocsEnabled {
		openAPIPath, rerr := proxy.ResolveOpenAPIPath()
		if rerr != nil {
			rootCancel()
			_ = stats.Close()
			_ = rdb.Close()
			return rerr
		}
		docsHandler, err = proxy.NewDocsHandler(openAPIPath)
		if err != nil {
			rootCancel()
			_ = stats.Close()
			_ = rdb.Close()
			return err
		}
	}

	// 第 10 步：双路由器。admin 的实际 handler 固定经 ReadyGate 包装。
	var shuttingDown atomic.Bool
	business := buildBusinessRouter(routeDeps{
		Proxy: p, Session: session, Bearer: bearer, IPOnly: ipOnly, RoleOnly: roleOnly,
		Aggregator: aggregator, Audit: auditHandler, REST: rest, Templates: web.FS,
		Timeout: cfg.UpstreamTimeout, DocsEnabled: cfg.APIDocsEnabled, DocsHandler: docsHandler,
	}, otelgin.Middleware(serviceName))
	adminHandler := proxy.ReadyGate(&shuttingDown, proxy.NewAdminRouter())

	businessSrv := newHTTPServer(cfg.HTTPAddr, proxy.BodyLimit(business))
	adminSrv := newHTTPServer(cfg.AdminAddr, adminHandler)

	return serve(rootCtx, rootCancel, businessSrv, adminSrv, &shuttingDown, cfg.ShutdownGrace,
		func() { _ = stats.Close() }, func() { _ = rdb.Close() }, tracerShutdown, meterShutdown)
}

func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}

// serve 启动双监听器并执行 ST9 的六步关停顺序。
func serve(
	rootCtx context.Context, rootCancel context.CancelFunc,
	business, admin *http.Server, shuttingDown *atomic.Bool, grace time.Duration,
	closeStats, closeRedis, tracerShutdown, meterShutdown func(),
) error {
	errCh := make(chan error, 2)
	go func() {
		logger.L().Info("gateway: business listening", zap.String("addr", business.Addr))
		if err := business.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("business listener: %w", err)
		}
	}()
	go func() {
		logger.L().Info("gateway: admin listening", zap.String("addr", admin.Addr))
		if err := admin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("admin listener: %w", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	select {
	case err := <-errCh:
		rootCancel()
		closeStats()
		closeRedis()
		return err
	case sig := <-sigCh:
		logger.L().Info("gateway: shutdown signal", zap.String("signal", sig.String()))
	}

	return drainAndClose(rootCtx, rootCancel, business, admin, shuttingDown, grace,
		closeStats, closeRedis, tracerShutdown, meterShutdown)
}

// drainAndClose 执行 ST9 的六步关停顺序（从 serve 抽出以便用 fake server 断言顺序）。
func drainAndClose(
	rootCtx context.Context, rootCancel context.CancelFunc,
	business, admin *http.Server, shuttingDown *atomic.Bool, grace time.Duration,
	closeStats, closeRedis, tracerShutdown, meterShutdown func(),
) error {
	// ① 先置位：admin /ready 立即 503 空 body，/health 仍 200。
	shuttingDown.Store(true)

	// ② 两个 server 在 grace 内并发 Shutdown，排空在途请求。
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var shutdownErr error
	for _, srv := range []*http.Server{business, admin} {
		wg.Go(func() {
			if err := srv.Shutdown(ctx); err != nil {
				mu.Lock()
				shutdownErr = errors.Join(shutdownErr, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	// ③ 排空后 cancel 服务根 ctx，收敛两个限流清理 goroutine。
	rootCancel()
	// ④ 关闭五条 gRPC 长连接、Redis 与 OTel provider。
	closeStats()
	closeRedis()
	if tracerShutdown != nil {
		tracerShutdown()
	}
	if meterShutdown != nil {
		meterShutdown()
	}
	// ⑤ metrics 随业务 server 同停（无独立 metrics 关停）；logger cleanup 由 main 的 defer 最后执行。
	// ⑥ 超时强制 Close 并非零退出。
	if shutdownErr != nil {
		_ = business.Close()
		_ = admin.Close()
		return fmt.Errorf("gateway: 优雅关停超时: %w", shutdownErr)
	}
	logger.L().Info("gateway: stopped")
	return nil
}
