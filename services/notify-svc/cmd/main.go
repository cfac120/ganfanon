// Command notify-svc 是通知与实时通信服务：REST + WebSocket 同端口 :8089，
// Kafka 纯消费方（五组 / 18 条通知事件），唯一使用 MongoDB 的服务，无 gRPC server。
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/handler"
)

// maxRequestBody 是 HTTP 请求体上限（GC53）。只作用于 HTTP 请求，
// 不覆盖 WS 帧（帧上限由 SetReadLimit 承担，N30 ①）。
const maxRequestBody = 1 << 20

// main 是退出码的唯一裁决点：run 返回 error 即关停链被硬超时强制收尾（GC53 ⑦ 非零码）。
// 错误已在 run 内落盘——run 返回时 logger 已按 L11 清理并解绑，此处不可再写日志。
func main() {
	if err := run(); err != nil {
		os.Exit(1)
	}
}

// run 承载 bootstrap 与服务生命周期：全部 defer 在本函数内，正常返回时按逆序执行
// （logger cleanup 注册最早、退出时最后执行，L11），强制退出路径同样先走完这些 defer。
func run() error {
	// 1. logger（最先：后续各步的 WARN/Fatal 都要落盘）
	cleanup := logger.MustNewFromEnv()
	defer cleanup()

	// 2. config + signal context
	base, cfg := loadServiceConfig()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 3. 按阶段装配资源；清理函数仍在 run 内注册，保持原有逆序释放语义。
	a := bootstrap(ctx, base, cfg)
	defer a.tracerShutdown()
	defer a.meterShutdown()
	defer func() { _ = a.conn.Close() }()

	// 4. router（/health /ready /metrics 与 11 端点同端口）
	var shuttingDown atomic.Bool
	router := handler.NewRouter(handler.Deps{
		Svc: a.svc, Hub: a.hub, Authenticator: a.auth,
		JWTSecret: a.base.JWT.Secret, JWTSecretPrev: a.base.JWT.SecretPrev, Revocation: a.rs,
		ServiceName: a.cfg.ServiceName, TracerProvider: a.tp,
		MongoChecker: mongoChecker{ping: func(c context.Context) error { return a.mc.Ping(c, readpref.Primary()) }},
		ShuttingDown: &shuttingDown,
	})

	// 5. Kafka 五组（先预建 DLQ 零值序列，再起消费）
	runner := startConsumer(ctx, a)

	// 6. /metrics 随 router 走业务端口 8089（不调用 otelx.StartMetricsServer）
	srv := newHTTPServer(a.cfg.HTTPAddr, requestLimitHandler(router))
	go func() {
		logger.L().Info("notify-svc: listening", zap.String("addr", a.cfg.HTTPAddr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.L().Fatal("notify-svc: http server", zap.Error(err))
		}
	}()
	<-ctx.Done()
	shutErr := gracefulShutdown(&shuttingDown, srv, runner, a.hub, a.cfg.ShutdownGrace)

	// 7. 资源释放（/metrics 已随业务 HTTP Shutdown 停止；defer 逆序仅负责 meterShutdown → tracerShutdown → logger cleanup）
	_ = a.rdb.Close()
	_ = a.mc.Disconnect(context.Background())
	if shutErr != nil {
		// 关停链被硬超时强制收尾：错误必须在此落盘（本函数返回后 logger 已解绑）。
		logger.L().Error("notify-svc: forced shutdown after grace timeout", zap.Error(shutErr))
		return shutErr
	}
	logger.L().Info("notify-svc: stopped")
	return nil
}

// mongoChecker 是 readiness 的唯一 checker（GC1：Redis / Kafka / SMTP / user-svc 不进 /ready）。
type mongoChecker struct{ ping func(context.Context) error }

func (mongoChecker) Name() string                      { return "mongodb" }
func (m mongoChecker) Check(ctx context.Context) error { return m.ping(ctx) }

// newHTTPServer 固定 GC53 的四项超时。Hijack 后这些超时不作用于 WS 连接本身，
// 连接的读 / 写 deadline 由 service.Conn 承担（N8）。
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr, // 必须显式设：缺省 Addr 会让 ListenAndServe 绑到 :80
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// requestLimitHandler 在根 handler 执行请求体上限判定（见 limitRequestBody）。
func requestLimitHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limitRequestBody(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// limitRequestBody REST 请求体上限 1MB（GC53 413 口径 R280-2）：超限由 HTTP 层拦下——
// **不进 handler、不产生业务 code、响应体为空**，与其余 REST 服务同款。
// 已知长度超限直接拒绝；未知长度（chunked）须经 MaxBytesReader 读完才能判定，
// 未超限时回填 body 供下游重复读。只作用于 HTTP 请求，不覆盖 WS 帧
// （帧上限由 SetReadLimit 承担，N30 ①）。
func limitRequestBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	if r.ContentLength > maxRequestBody {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return false
	}
	limited := http.MaxBytesReader(w, r.Body, maxRequestBody)
	if r.ContentLength >= 0 {
		r.Body = limited
		return true
	}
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

type stopper interface {
	Stop()
	Abort()
}
type wsCloser interface{ CloseAll(code int, reason string) }

// shutdownHardTimeout 由 grace 推导关停链的硬超时（GC53 ⑦）：HTTP 排空最长 grace、
// 消费端排空最长 grace，再留 5s 发 WS 关闭帧。须 < Pod terminationGracePeriodSeconds
// （helm values：preStop 5s + 本值 55s < 65s）。包级变量供测试注入短超时。
var shutdownHardTimeout = func(grace time.Duration) time.Duration { return 2*grace + 5*time.Second }

// gracefulShutdown 顺序固定（GC53 / ST9）：
// /ready 503 摘流量 → HTTP 停止新连接并排空 → consumer 处理完已拉取批次并 commit →
// WS 关闭帧 1001 going away。
// 排空预算 SHUTDOWN_GRACE 只约束 HTTP；整条链另套硬超时——到点先 Abort 在途处理与重试，
// 等关停 goroutine 完整退出后才返回，调用方方可安全释放 MongoDB / Redis / SMTP 等依赖。
func gracefulShutdown(shut *atomic.Bool, srv *http.Server, runner stopper, hub wsCloser, grace time.Duration) error {
	shut.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			logger.L().Warn("notify-svc: http drain exceeded grace", zap.Error(err))
		}
		runner.Stop()
		hub.CloseAll(1001, "going away")
	}()

	timer := time.NewTimer(shutdownHardTimeout(grace))
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-timer.C:
		logger.L().Warn("notify-svc: graceful stop timeout, forcing stop")
		runner.Abort()
		_ = srv.Close()
		<-done // Abort 后仍须等 Stop 与 WS 关闭结束，不能在后台使用方存活时释放其依赖。
		return errors.New("forced shutdown after grace timeout")
	}
}

// databaseFromURI 取 MONGO_URI 内的库名（凭证与库名都在 URI 内，不设第二事实源）。
func databaseFromURI(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", fmt.Errorf("parse mongo uri: %w", urlParseReason(err))
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" {
		return "", errors.New("mongo uri must carry a database name")
	}
	return name, nil
}

// urlParseReason 把 *url.Error 收敛为不含 URI 片段的原因：*url.Error 的文本回显完整 URL
// （MONGO_URI 内嵌数据库口令，GC46 禁止入日志）；其底层原因有三类会把原始 URI 的片段写进双引号
// （出错的转义串、非法的主机字符、非法的端口串——畸形 URI 里它们可能落在口令段内）。
// 上层以 zap.Error 落盘，故只保留原因、截到首个双引号前。
func urlParseReason(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	if ue == nil || ue.Err == nil {
		return errors.New("invalid uri")
	}
	reason, _, _ := strings.Cut(ue.Err.Error(), `"`)
	return errors.New(strings.TrimSpace(reason))
}
