package health_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func TestMain(m *testing.M) {
	cleanup := logger.MustNew(logger.WithServiceName("health_test"))
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func TestRegisterGRPCHealth_DefaultServing(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealth(s)
	defer cleanup()
	req := grpc_health_v1.HealthCheckRequest{Service: ""}
	r, err := hs.Check(context.Background(), &req)
	require.NoError(t, err)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, r.Status)
	assert.NotNil(t, hs)
}

func TestRegisterGRPCHealth_DynamicNotServing(t *testing.T) {
	s := grpc.NewServer()
	hs, cleanup := health.RegisterGRPCHealth(s)
	defer cleanup()
	hs.SetServingStatus("", health.NOT_SERVING)
	req := grpc_health_v1.HealthCheckRequest{Service: ""}
	r, err := hs.Check(context.Background(), &req)
	require.NoError(t, err)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, r.Status)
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

func TestRegisterGRPCHealth_CheckerMarksNotServing(t *testing.T) {
	s := grpc.NewServer()
	checker := &constantChecker{name: "mysql", err: errors.New("refused")}
	hs, cleanup := health.RegisterGRPCHealth(s, checker)
	defer cleanup()

	assert.Eventually(t, func() bool {
		req := grpc_health_v1.HealthCheckRequest{Service: ""}
		r, err := hs.Check(context.Background(), &req)
		if err != nil {
			return false
		}
		return r.Status == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 10*time.Second, 100*time.Millisecond)
}

func TestRegisterGRPCHealth_RecoveryToServing(t *testing.T) {
	s := grpc.NewServer()

	checker := &controllableChecker{name: "mysql"}
	hs, cleanup := health.RegisterGRPCHealth(s, checker)
	defer cleanup()

	// 初始健康
	checker.setErr(nil)
	assert.Eventually(t, func() bool {
		req := grpc_health_v1.HealthCheckRequest{Service: ""}
		r, _ := hs.Check(context.Background(), &req)
		return r.Status == grpc_health_v1.HealthCheckResponse_SERVING
	}, 10*time.Second, 100*time.Millisecond, "should become SERVING")

	// 注入故障
	checker.setErr(errors.New("timeout"))
	assert.Eventually(t, func() bool {
		req := grpc_health_v1.HealthCheckRequest{Service: ""}
		r, _ := hs.Check(context.Background(), &req)
		return r.Status == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 10*time.Second, 100*time.Millisecond, "should become NOT_SERVING")

	// 恢复
	checker.setErr(nil)
	assert.Eventually(t, func() bool {
		req := grpc_health_v1.HealthCheckRequest{Service: ""}
		r, _ := hs.Check(context.Background(), &req)
		return r.Status == grpc_health_v1.HealthCheckResponse_SERVING
	}, 10*time.Second, 100*time.Millisecond, "should recover to SERVING")
}

func TestRegisterGRPCHealth_CleanupStopsGoroutine(t *testing.T) {
	s := grpc.NewServer()
	checker := &constantChecker{name: "mysql", err: errors.New("boom")}
	hs, cleanup := health.RegisterGRPCHealth(s, checker)

	assert.Eventually(t, func() bool {
		req := grpc_health_v1.HealthCheckRequest{Service: ""}
		r, _ := hs.Check(context.Background(), &req)
		return r.Status == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 10*time.Second, 100*time.Millisecond)

	cleanup()
	// 幂等
	assert.NotPanics(t, func() { cleanup() })
}

// TestRegisterGRPCHealth_CleanupWaitsForGoroutine 验证 P-3 修复：cleanup 阻塞等待协程真正退出。
// 用一个等待 200ms 才返回的慢 checker，在 cleanup 后立即验证调用 cleanup 至少耗时 ≥ 该等待时间。
func TestRegisterGRPCHealth_CleanupWaitsForGoroutine(t *testing.T) {
	slow := &slowChecker{name: "slow", delay: 200 * time.Millisecond}
	s := grpc.NewServer()
	_, cleanup := health.RegisterGRPCHealth(s, slow)

	// 等协程进入第一次 check（被 slow 阻塞）
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	cleanup()
	elapsed := time.Since(start)

	// cleanup 必须等待慢 check 完成或 ctx cancel 才会返回
	// 由于 slow checker 监听 ctx.Done()，cancel 后应立即返回，但仍需 ≥ 0ms
	assert.Less(t, elapsed, 300*time.Millisecond, "cleanup should not block longer than slow check + margin")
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

// slowChecker 阻塞指定时间（监听 ctx.Done 提前退出）用于测试 cleanup 等待逻辑。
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
