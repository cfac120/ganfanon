package health

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// SERVING 服务健康状态常量，类型别名为 grpc_health_v1.HealthCheckResponse_ServingStatus。
// 表示服务依赖全部正常，可接收流量。
const SERVING = grpc_health_v1.HealthCheckResponse_SERVING

// NOT_SERVING 服务不健康状态常量。表示至少一个依赖检查失败，
// 服务应被负载均衡器剔除。
const NOT_SERVING = grpc_health_v1.HealthCheckResponse_NOT_SERVING

// LivenessServiceName 是 liveness 所用的 gRPC Health service 名——Health Checking Protocol
// 规范默认的空服务名，恒为 SERVING（仅证明进程存活），不受依赖状态影响。K8s liveness 探针
// 不带 service 字段即等价于此；依赖抖动只摘流量、不重启 Pod。
const LivenessServiceName = ""

// ReadinessServiceName 是 readiness 所用的 gRPC Health service 名，由依赖 checker 驱动。
// K8s readiness 探针必须显式带 service: ready（chart 的 ceramic.grpcProbe 已设置）。
const ReadinessServiceName = "ready"

// RegisterGRPCHealth 为 gRPC server 注册标准 Health Checking Protocol 端点，并登记两个
// service 名：
//   - LivenessServiceName（空服务名，规范默认）恒 SERVING，仅证明进程存活、不做依赖检查；
//   - ReadinessServiceName 由依赖状态驱动——传入 checkers 时后台协程按 defaultPollInterval
//     （5s）遍历所有 checker，任一失败即置 NOT_SERVING、全部恢复后切回 SERVING，启动后
//     立即执行首次检查，消除 0-5s 启动窗口期内假 SERVING 的问题；不传 checkers 时恒 SERVING。
//
// 两个 service 名都必须登记：health.Server 对未登记 service 的 Check 返回 NotFound，
// K8s 探针会直接失败。
//
// 返回值 cleanup 调用后取消内部 ctx、等待轮询协程退出（最多 shutdownWait），
// 然后调 hs.Shutdown() 广播 NOT_SERVING，避免服务快速启停时残留僵尸 goroutine 与
// ticker channel 引用；Shutdown 放在轮询退出之后，确保 grpc-go 内部 `shutdown=true`
// 门失效前无新状态写入。
//
// Shutdown 的语义：grpc-go v1.58+ 的 `health.Server.Shutdown()` 将所有 service 名
// （含 liveness 与 readiness）置 NOT_SERVING 并忽略后续 SetServingStatus，同时向
// 已开 Watch 的流式客户端推送最终状态，触发它们主动关闭——否则 `grpc.Server.GracefulStop()`
// 会等 Watch stream 自然断开，可能拖到 `terminationGracePeriodSeconds` 上限。
// 当前项目内探针（K8s 原生 gRPC probe / pkg/grpcx 客户端）均只用 unary Check，未用 Watch，
// 但 pkg/health 作为通用组件仍需实现 graceful shutdown 完整语义。
//
// 幂等：cleanup 可安全多次调用——`cancel()` 标准库幂等、`WaitGroup.Wait()` 对已结束
// 任务立即返回、`hs.Shutdown()` grpc-go 内部对已 shutdown 服务为安全 no-op。
//
// 如不传 checkers（纯 gRPC 服务无外部依赖），返回的 cleanup 仅调 hs.Shutdown()。
// 轮询间隔默认 defaultPollInterval（5s），需定制用 RegisterGRPCHealthInterval。
func RegisterGRPCHealth(server *grpc.Server, checkers ...NamedChecker) (*health.Server, func()) {
	return RegisterGRPCHealthInterval(server, defaultPollInterval, checkers...)
}

// defaultPollInterval 是 readiness 后台轮询的默认间隔。
const defaultPollInterval = 5 * time.Second

// shutdownWait 是 cleanup 等待在检 checker 返回的上界：忽略 ctx 的 checker 可能永久
// 阻塞，无上界的 Wait 会把关停流程整体拖到 terminationGracePeriodSeconds 到点被 SIGKILL，
// 并阻塞后续关停步骤。取值须远小于「grace 40s − preStop 5s −
// SHUTDOWN_GRACE 25s」的余量；超时后记 WARN 并继续 Shutdown。
const shutdownWait = 5 * time.Second

// RegisterGRPCHealthInterval 同 RegisterGRPCHealth，但轮询间隔可配置——测试与特殊环境
// 用短间隔避免真实等待默认 5s 周期。interval 必须为正，否则 panic（fail-fast，注册前校验）。
// checkers 切片在注册时克隆（slices.Clone）：调用方以 `slice...` 形式传入时与底层数组
// 解耦，注册后改写原切片不影响轮询协程，也消除与调用方的数据竞争。
func RegisterGRPCHealthInterval(server *grpc.Server, interval time.Duration, checkers ...NamedChecker) (*health.Server, func()) {
	if interval <= 0 {
		panic("health: poll interval must be positive")
	}
	checkers = slices.Clone(checkers)

	hs := health.NewServer()
	hs.SetServingStatus(LivenessServiceName, SERVING)
	hs.SetServingStatus(ReadinessServiceName, SERVING)
	grpc_health_v1.RegisterHealthServer(server, hs)

	if len(checkers) == 0 {
		return hs, func() { hs.Shutdown() }
	}

	ctx, cancel := context.WithCancel(context.Background())
	// WaitGroup.Go 替代 done channel 三件套：cancel() 触发 ctx.Done() →
	// goroutine 退出 → wg 计数归零 → Wait() 解除阻塞
	var wg sync.WaitGroup
	wg.Go(func() {
		// 启动后立即执行首次检查，消除 0-5s 启动窗口期的假 SERVING（异步、不阻塞主线程）
		runHealthCheck(ctx, hs, checkers)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runHealthCheck(ctx, hs, checkers)
			}
		}
	})

	// cleanupOnce 让幂等在「等待超时」分支下同样成立：Once 之外每次调用都会新建一个
	// 阻塞在 wg.Wait() 的辅助 goroutine，多次调用会累积；而 Once 同时保证
	// cancel → 等待 → Shutdown 三步只走一遍（cancel 与 hs.Shutdown 本身幂等，此处是
	// 对「辅助 goroutine 至多一个」的收口）。
	var cleanupOnce sync.Once
	return hs, func() {
		cleanupOnce.Do(func() {
			cancel()
			// 等待轮询协程退出，但设上界：忽略 ctx 的 checker 可能永久阻塞，
			// 无上界等待会把关停拖到 SIGKILL；超时则放弃等待，直接进入 Shutdown。
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(shutdownWait):
				logger.LFromContext(ctx).Warn("grpc health: cleanup timed out waiting for health poller",
					zap.Duration("wait", shutdownWait),
				)
			}
			hs.Shutdown() // 广播 NOT_SERVING 给已开 Watch 的客户端，触发主动关闭
		})
	}
}

// runHealthCheck 串行遍历所有 checker（fail-fast 策略）。每个 checker 独立 checkTimeout 超时，
// panic 由 checkWithRecover 收敛（不得逃逸终止进程）。
// 任一失败即设 readiness NOT_SERVING 并退出循环，记录 Warn 日志；全部通过则设 SERVING。
// liveness 状态不受依赖影响。注意：失败时仅设 NOT_SERVING 不退出进程，
// 由 K8s 探针决定摘流量（而非重启 Pod）。
func runHealthCheck(ctx context.Context, hs *health.Server, checkers []NamedChecker) {
	for _, checker := range checkers {
		c, cancel := context.WithTimeout(ctx, checkTimeout)
		name, err := checkWithRecover(c, checker)
		cancel() // 提前释放 timer 资源，不等 defer
		if err != nil {
			// 关停窗口：cleanup 的 cancel 与在检 checker 竞态时，checker 返回 context.Canceled，
			// 这是关停而非依赖故障——静默退出，避免每次在检时关停都打一条误导性 WARN。
			if ctx.Err() != nil {
				return
			}
			hs.SetServingStatus(ReadinessServiceName, NOT_SERVING)
			logger.LFromContext(ctx).Warn("grpc health: dependency check failed",
				zap.String("dependency", name),
				zap.Error(err),
			)
			return
		}
	}
	hs.SetServingStatus(ReadinessServiceName, SERVING)
}
