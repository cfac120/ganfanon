package health_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc"
	grpchealth "google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func TestMain(m *testing.M) {
	cleanup := logger.MustNew(logger.WithServiceName("health_test"))
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// testPollInterval 测试用短轮询间隔：恢复类用例若用默认 5s 需真实等待一个周期，
// 短间隔把整包测试从 ~25s 压到毫秒级（GR102）。
const testPollInterval = 25 * time.Millisecond

// checkStatus 以探针视角（Check RPC）读取指定 service 名的健康状态；未知 service 返回 SERVICE_UNKNOWN。
func checkStatus(hs *grpchealth.Server, service string) grpc_health_v1.HealthCheckResponse_ServingStatus {
	r, err := hs.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{Service: service})
	if err != nil {
		return grpc_health_v1.HealthCheckResponse_SERVICE_UNKNOWN
	}
	return r.Status
}

// TestRegisterGRPCHealth_DefaultServing 无 checker 时两个 service 名都必须是 SERVING：
// readiness 若不预登记，Check 返回 NotFound（grpc-go health.Server 对未登记 service 的行为），K8s 探针会失败。
func TestRegisterGRPCHealth_DefaultServing(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealth(s)
	defer cleanup()

	assert.NotNil(t, hs)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName))
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.ReadinessServiceName))
}

// TestRegisterGRPCHealth_DynamicNotServing readiness 状态可被外部手动改写（透传 health.Server）。
func TestRegisterGRPCHealth_DynamicNotServing(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealth(s)
	defer cleanup()

	hs.SetServingStatus(health.ReadinessServiceName, health.NOT_SERVING)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, checkStatus(hs, health.ReadinessServiceName))
	// liveness 不受 readiness 状态影响
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName))
}

func TestRegisterGRPCHealth_NoCheckersReturnsNoopCleanup(t *testing.T) {
	s := grpc.NewServer()
	_, cleanup := health.RegisterGRPCHealth(s)
	assert.NotPanics(t, func() { cleanup() })
}

type constantChecker struct {
	name string
	err  error
}

func (c *constantChecker) Check(ctx context.Context) error { return c.err }
func (c *constantChecker) Name() string                    { return c.name }

// TestRegisterGRPCHealth_DependencyFailureMarksReadinessOnly 依赖失败只影响 readiness——
// liveness 恒 SERVING，依赖抖动只摘流量、不重启 Pod（GC1 / H6 契约）。
func TestRegisterGRPCHealth_DependencyFailureMarksReadinessOnly(t *testing.T) {
	s := grpc.NewServer()
	checker := &constantChecker{name: "mysql", err: errors.New("refused")}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, checker)
	defer cleanup()

	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName),
		"liveness 不得随依赖失败转为 NOT_SERVING（否则 Pod 会被重启）")
}

// TestRegisterGRPCHealth_FirstCheckRunsImmediately 回归防护 H6「启动时立即首检」：
// 恒失败 checker 必须在 1s 内把 readiness 置为 NOT_SERVING——首检若推迟到第一个 5s tick，本用例超时失败。
func TestRegisterGRPCHealth_FirstCheckRunsImmediately(t *testing.T) {
	s := grpc.NewServer()
	checker := &constantChecker{name: "mysql", err: errors.New("refused")}
	hs, cleanup := health.RegisterGRPCHealth(s, checker)
	defer cleanup()

	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, time.Second, 20*time.Millisecond, "首检应立即执行，不得等到第一个 5s 轮询")
}

// TestRegisterGRPCHealth_RecoveryToServing 故障注入 → readiness NOT_SERVING；恢复 → 切回 SERVING。
func TestRegisterGRPCHealth_RecoveryToServing(t *testing.T) {
	s := grpc.NewServer()

	checker := &controllableChecker{name: "mysql"}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, checker)
	defer cleanup()

	// 初始健康
	checker.setErr(nil)
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond, "should become SERVING")

	// 注入故障
	checker.setErr(errors.New("timeout"))
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond, "should become NOT_SERVING")

	// 恢复
	checker.setErr(nil)
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond, "should recover to SERVING")
}

// TestRegisterGRPCHealth_CheckerPanicKeepsProcessAlive 回归防护：轮询协程内 checker panic
// 必须被收敛为 readiness NOT_SERVING（panic 逃逸会终止整个进程），liveness 不受影响。
func TestRegisterGRPCHealth_CheckerPanicKeepsProcessAlive(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, &panicChecker{name: "mysql"})
	defer cleanup()

	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName))
}

// TestRegisterGRPCHealth_CleanupStopsGoroutine cleanup 后轮询协程退出，且可重复调用。
func TestRegisterGRPCHealth_CleanupStopsGoroutine(t *testing.T) {
	s := grpc.NewServer()
	checker := &constantChecker{name: "mysql", err: errors.New("boom")}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, checker)

	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond)

	cleanup()
	// 幂等
	assert.NotPanics(t, func() { cleanup() })
}

// TestRegisterGRPCHealth_CleanupWaitsForInFlightCheck 回归防护 H6「cleanup 阻塞等待轮询协程退出」：
// 忽略 ctx 的慢 checker 会把轮询协程卡在首次 Check 内，cleanup 必须等它返回才解除阻塞
// （若去掉 <-done，elapsed ≈ 0ms，本用例失败）。
func TestRegisterGRPCHealth_CleanupWaitsForInFlightCheck(t *testing.T) {
	// synctest 虚拟时钟（GR107）：真实时钟下要等 300ms；气泡内时钟随持久阻塞推进，
	// 语义等价且耗时归零，也去掉了 Sleep(50ms) 这个调度时序依赖。
	synctest.Test(t, func(t *testing.T) {
		slow := &ctxIgnoringChecker{name: "slow", delay: 300 * time.Millisecond}
		s := grpc.NewServer()
		_, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, slow)

		time.Sleep(50 * time.Millisecond) // 等轮询协程进入首次 Check（该 checker 忽略 ctx，cancel 无法中断它）

		start := time.Now()
		cleanup()
		elapsed := time.Since(start)

		assert.GreaterOrEqual(t, elapsed, 100*time.Millisecond,
			"cleanup 必须等待正在执行的检查结束，elapsed=%v", elapsed)
	})
}

// TestRegisterGRPCHealth_CleanupNotBlockedByCtxAwareChecker cleanup 取消 ctx 后，
// 监听 ctx.Done() 的 checker 应立即返回，cleanup 不应被轮询周期拖长。
func TestRegisterGRPCHealth_CleanupNotBlockedByCtxAwareChecker(t *testing.T) {
	// synctest 虚拟时钟（GR107）：同 CleanupWaitsForInFlightCheck，去掉 Sleep(50ms) 的
	// 调度时序依赖；elapsed 由气泡内时钟度量，cancel 后应立即返回。
	synctest.Test(t, func(t *testing.T) {
		slow := &slowChecker{name: "slow", delay: 200 * time.Millisecond}
		s := grpc.NewServer()
		_, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, slow)

		// 等协程进入第一次 check（被 slow 阻塞）
		time.Sleep(50 * time.Millisecond)

		start := time.Now()
		cleanup()
		elapsed := time.Since(start)

		assert.Less(t, elapsed, 300*time.Millisecond, "cancel 后 ctx-aware checker 应立即返回，cleanup 不应阻塞")
	})
}

// controllableChecker 允许运行时切换返回值，用于测试恢复路径。
type controllableChecker struct {
	mu   sync.Mutex
	name string
	err  error
}

func (c *controllableChecker) Check(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}
func (c *controllableChecker) Name() string { return c.name }
func (c *controllableChecker) setErr(e error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = e
}

// slowChecker 阻塞指定时间（监听 ctx.Done 提前退出）。
type slowChecker struct {
	name  string
	delay time.Duration
}

func (c *slowChecker) Check(ctx context.Context) error {
	select {
	case <-time.After(c.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *slowChecker) Name() string { return c.name }

// ctxIgnoringChecker 忽略 ctx、固定阻塞 delay，用于验证 cleanup 的等待语义。
type ctxIgnoringChecker struct {
	name  string
	delay time.Duration
}

func (c *ctxIgnoringChecker) Check(ctx context.Context) error {
	time.Sleep(c.delay)
	return nil
}
func (c *ctxIgnoringChecker) Name() string { return c.name }

// TestRegisterGRPCHealth_NilChecker 锁定 nil checker 入 gRPC 轮询路径后的行为（C103 / C107）：
// `RegisterGRPCHealth(s, nil)` 时 `checker.Name()` 对 nil 接口 panic → checkWithRecover 收敛
// → readiness 置 NOT_SERVING、liveness 不受影响。若将来重构将 recover 内缩或提前判 nil，
// 本用例会失败提示契约变更。
func TestRegisterGRPCHealth_NilChecker(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, nil)
	defer cleanup()

	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond, "nil checker 应被 recover 收敛为 NOT_SERVING")
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName),
		"liveness 不受 nil checker 影响")
}

// TestRegisterGRPCHealth_MultipleCheckers 验证多 checker 聚合语义（C104）：
// c1/c3 恒通、c2 可控失败 → 任一失败即 readiness NOT_SERVING、c2 恢复后下一周期切回 SERVING。
// 锁住 H6「任一失败置 NOT_SERVING、全部恢复切回 SERVING」在 >1 checker 时的行为；
// 当前已有用例只测单 checker（TestRegisterGRPCHealth_DependencyFailure / Recovery），不锁定多
// checker 的 fail-fast 短路语义。
func TestRegisterGRPCHealth_MultipleCheckers(t *testing.T) {
	s := grpc.NewServer()
	c1 := &controllableChecker{name: "c1"}
	c2 := &controllableChecker{name: "c2"}
	c3 := &controllableChecker{name: "c3"}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, c1, c2, c3)
	defer cleanup()

	// 初始全部通 → 首检后 SERVING
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond, "初始全部 checker 通 → readiness SERVING")

	// c2 失败 → 下一周期置 NOT_SERVING（runHealthCheck 串行 fail-fast；测试用短轮询间隔）
	c2.setErr(errors.New("c2 down"))
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 2*time.Second, 20*time.Millisecond, "任一 checker 失败应置 NOT_SERVING")

	// c2 恢复 → 下一周期切回 SERVING
	c2.setErr(nil)
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond, "全部恢复应切回 SERVING")
}

// TestRegisterGRPCHealth_CleanupCallsHSShutdown 回归防护 C101：cleanup 内应调 hs.Shutdown()。
// grpc-go v1.58+ 的 Shutdown 会把所有已登记 service 翻为 NOT_SERVING（含 liveness）并忽略
// 后续 SetServingStatus；同时向已开 Watch 的流式客户端推送最终状态，触发主动关闭，避免
// GracefulStop 等 Watch stream 自然断开拖到 terminationGracePeriodSeconds。
func TestRegisterGRPCHealth_CleanupCallsHSShutdown(t *testing.T) {
	s := grpc.NewServer()
	checker := &controllableChecker{name: "c1"}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, checker)

	// 先确保 checker 健康 → 首检后 readiness SERVING（以反证 cleanup 前与后状态差异）
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond)

	cleanup()

	// cleanup 后 hs.Shutdown() 已将两个 service 名都翻为 NOT_SERVING
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING,
		checkStatus(hs, health.ReadinessServiceName),
		"cleanup 后 hs.Shutdown 应置 readiness NOT_SERVING")
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING,
		checkStatus(hs, health.LivenessServiceName),
		"hs.Shutdown 广播语义涵盖所有登记 service名，含 liveness（gRPC 协议优雅收尾）")

	// 幂等（C106）：二次调 cleanup 不 panic
	assert.NotPanics(t, func() { cleanup() }, "cleanup 应可安全多次调用")
}

// TestRegisterGRPCHealth_NoCheckersCleanupCallsShutdown 锁定无 checker 分支的 cleanup
// 也能广播 NOT_SERVING（与有 checker 分支行为对齐，H6 补录）。旧实现无 checker 时
// cleanup 为空操作，hs.Shutdown 不会触发，K8s 探针无影响但 Watch stream 会挂。
func TestRegisterGRPCHealth_NoCheckersCleanupCallsShutdown(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealth(s)

	// 初始两个 service 都预置 SERVING
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.LivenessServiceName))
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, checkStatus(hs, health.ReadinessServiceName))

	cleanup()

	// cleanup 后 hs.Shutdown() 广播 → 两个 service 名都翻为 NOT_SERVING
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, checkStatus(hs, health.LivenessServiceName))
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, checkStatus(hs, health.ReadinessServiceName))
}

// countingGateChecker 在 release 前阻塞 Check，并统计调用次数——供 Clone 回归用例
// 确定性同步「首检已开始 / 第二个轮询周期已开始」两个时点（不依赖无序竞态）。
type countingGateChecker struct {
	mu      sync.Mutex
	checks  int
	release chan struct{}
}

func (g *countingGateChecker) Check(ctx context.Context) error {
	g.mu.Lock()
	g.checks++
	g.mu.Unlock()
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (g *countingGateChecker) Name() string { return "gate" }
func (g *countingGateChecker) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checks
}

// TestRegisterGRPCHealthInterval_ClonesCheckers 回归防护 NR-3：注册时克隆 checkers 切片，
// 注册后改写原切片（覆盖元素）不得影响轮询协程——未克隆时第二个轮询周期会读到被替换
// 的恒失败 checker（gate 不再被调用，count 恒为 1，「等待第二周期」处超时失败）。
func TestRegisterGRPCHealthInterval_ClonesCheckers(t *testing.T) {
	s := grpc.NewServer()
	gate := &countingGateChecker{release: make(chan struct{})}
	checkers := []health.NamedChecker{gate, &constantChecker{name: "ok"}}
	hs, cleanup := health.RegisterGRPCHealthInterval(s, testPollInterval, checkers...)
	defer cleanup()

	// 首检已进入 gate（阻塞在 release 上）
	assert.Eventually(t, func() bool { return gate.count() >= 1 }, 2*time.Second, 20*time.Millisecond)

	checkers[0] = &constantChecker{name: "injected", err: errors.New("injected")}
	close(gate.release)

	// 第二周期必须仍调用 gate（克隆生效）；未克隆会调用 injected 且 count 恒为 1，此处超时。
	assert.Eventually(t, func() bool { return gate.count() >= 2 }, 2*time.Second, 20*time.Millisecond)

	// 两个周期都通过 → SERVING
	assert.Eventually(t, func() bool {
		return checkStatus(hs, health.ReadinessServiceName) == grpc_health_v1.HealthCheckResponse_SERVING
	}, 2*time.Second, 20*time.Millisecond)
}

// TestRegisterGRPCHealthInterval_NonPositiveIntervalPanics 锁定 interval 校验：非正间隔
// fail-fast panic（time.NewTicker 对非正间隔同样 panic，但注册前校验更早、栈更清晰）。
func TestRegisterGRPCHealthInterval_NonPositiveIntervalPanics(t *testing.T) {
	s := grpc.NewServer()
	assert.Panics(t, func() { health.RegisterGRPCHealthInterval(s, 0) })
	assert.Panics(t, func() { health.RegisterGRPCHealthInterval(s, -time.Second) })
}
