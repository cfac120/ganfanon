package health

import (
	"context"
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

// RegisterGRPCHealth 为 gRPC server 注册标准 Health Checking Protocol 端点，
// 并可选地启动后台轮询协程：每 5s 遍历所有 checker，任一失败即将整体状态
// 置为 NOT_SERVING；全部恢复后切回 SERVING。启动后立即执行首次检查，
// 消除 0-5s 启动窗口期内假 SERVING 的问题。
//
// 返回值 cleanup 调用后取消内部 ctx 并阻塞等待轮询协程退出，避免服务快速启停时
// 残留僵尸 goroutine 与 ticker channel 引用。
//
// 如不传 checkers（纯 gRPC 服务无外部依赖），返回的 cleanup 是空操作。
func RegisterGRPCHealth(server *grpc.Server, checkers ...NamedChecker) (*health.Server, func()) {
	hs := health.NewServer()
	hs.SetServingStatus("", SERVING)
	grpc_health_v1.RegisterHealthServer(server, hs)

	if len(checkers) == 0 {
		return hs, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	// done channel 用于 cleanup 函数等待轮询协程退出：
	// cancel() 触发 ctx.Done() → goroutine 退出 → close(done) → <-done 解除阻塞
	done := make(chan struct{})

	go func() {
		defer close(done) // 协程退出时关闭 done，解除 cleanup 的阻塞等待
		// 启动后立即执行首次检查，消除 0-5s 启动窗口期的假 SERVING
		runHealthCheck(ctx, hs, checkers)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runHealthCheck(ctx, hs, checkers)
			}
		}
	}()

	return hs, func() {
		cancel()
		<-done // 阻塞等待轮询协程完全退出后返回
	}
}

// runHealthCheck 串行遍历所有 checker（fail-fast 策略）。每个 checker 独立 2s 超时。
// 任一失败即设 NOT_SERVING 并退出循环，记录 Warn 日志；全部通过则设 SERVING。
// 注意：失败时仅设 NOT_SERVING 不退出进程，依赖外部探针决定是否重启。
func runHealthCheck(ctx context.Context, hs *health.Server, checkers []NamedChecker) {
	for _, checker := range checkers {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := checker.Check(c)
		cancel() // 提前释放 timer 资源，不等 defer
		if err != nil {
			hs.SetServingStatus("", NOT_SERVING)
			logger.L().Warn("grpc health: dependency check failed",
				zap.String("dependency", checker.Name()),
				zap.Error(err),
			)
			return
		}
	}
	hs.SetServingStatus("", SERVING)
}
