// Package health 提供 /health 和 /ready Gin handler，用于 K8s 探针。
package health_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

type MockNamedChecker struct {
	svc   string
	err   string
	delay time.Duration
}

func (c *MockNamedChecker) Check(ctx context.Context) error {
	if c.delay > 0 {
		select {
		case <-time.After(c.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if c.err != "" {
		return errors.New(c.err)
	}
	return nil
}
func (c *MockNamedChecker) Name() string {
	return c.svc
}

func TestHealthHandler_ReturnsOK(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/health", health.HealthHandler())

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

func TestNamedChecker_ImplementsChecker(t *testing.T) {
	c := MockNamedChecker{svc: "test_svc"}
	assert.Implements(t, (*health.NamedChecker)(nil), &c)
}

func TestReadyHandler_AllPass(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", err: ""}
	c2 := MockNamedChecker{svc: "redis", err: ""}

	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String())
}

// TestReadyHandler_ClonesCheckers 锁定 ReadyHandler 的切片克隆：调用方以 `slice...` 传入后
// 改写原切片（追加复用底层数组 / 原地覆盖元素），不得改变此后请求的检查集合——
// handler 每请求都读该切片，未克隆时会读到被替换后的 checker（并与写入方形成数据竞争）。
func TestReadyHandler_ClonesCheckers(t *testing.T) {
	first := MockNamedChecker{svc: "mysql", err: ""}
	checkers := []health.NamedChecker{&first}

	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(checkers...))

	// 注册后覆盖原切片元素：未克隆时 handler 每请求读到的都是被替换的 checker
	checkers[0] = &MockNamedChecker{svc: "injected", err: "injected"}

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 200, w.Code, "ReadyHandler 必须使用注册时的克隆切片，不受调用方改写影响")
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String(),
		"注入的失败 checker 不得进入检查集合（未克隆时会得到 503 + errors）")
}

func TestReadyHandler_OneFails(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", err: ""}
	c2 := MockNamedChecker{svc: "redis", err: "timeout"}

	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 503, w.Code)
	assert.JSONEq(t, `{"status":"not ready","errors":["redis: timeout"]}`, w.Body.String())
}

// TestReadyHandler_Timeout 用 synctest 虚拟时钟验证 2s 超时：真实时钟下本用例要等
// 2s；气泡内时钟只在所有协程持久阻塞时推进，阻塞点一到即跳到超时时刻——断言确定性、耗时归零。
// （checkers_test.go 走 miniredis / sarama mock broker 真实网络，不适用 synctest。）
func TestReadyHandler_Timeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := MockNamedChecker{svc: "redis", delay: 3 * time.Second}

		testutil.PinGinTestMode()
		router := gin.New()
		router.GET("/ready", health.ReadyHandler(&c))

		req := httptest.NewRequest("GET", "/ready", nil)
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)
		assert.Equal(t, 503, w.Code)
		// 验证错误格式 "redis: context deadline exceeded"
		assert.Contains(t, w.Body.String(), `"redis: context deadline exceeded"`,
			"expected error format: redis: context deadline exceeded")
	})
}

// startBarrier 验证 ReadyHandler 并行语义：所有 checker 到齐才放行——串行执行时第一个
// checker 会阻塞至 2s 超时返回 503；只有真正并行才能全部到齐并返回 200。
type startBarrier struct {
	mu      sync.Mutex
	arrived int
	total   int
	started chan struct{}
}

func newStartBarrier(total int) *startBarrier {
	return &startBarrier{total: total, started: make(chan struct{})}
}

func (b *startBarrier) wait(ctx context.Context) error {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.total {
		close(b.started)
	}
	b.mu.Unlock()
	select {
	case <-b.started:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type barrierChecker struct {
	name string
	b    *startBarrier
}

func (c *barrierChecker) Check(ctx context.Context) error { return c.b.wait(ctx) }
func (c *barrierChecker) Name() string                    { return c.name }

// TestReadyHandler_Parallel 验证 checker 并行执行：用 startBarrier 做确定性证明。
// 三个 checker 共享栅栏，全部到齐才放行；串行执行会卡在 2s 超时返回 503，只有并行才 200。
func TestReadyHandler_Parallel(t *testing.T) {
	b := newStartBarrier(3)
	c1 := &barrierChecker{name: "mysql", b: b}
	c2 := &barrierChecker{name: "redis", b: b}
	c3 := &barrierChecker{name: "kafka", b: b}

	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(c1, c2, c3))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String())
}

// TestReadyHandler_ParallelCollectsAllErrors 验证并行时多个 checker 失败的错误都被收集（不仅首个）。
func TestReadyHandler_ParallelCollectsAllErrors(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", err: "mysql down"}
	c2 := MockNamedChecker{svc: "redis", err: "redis down"}
	c3 := MockNamedChecker{svc: "kafka", err: "kafka down"}

	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2, &c3))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, 503, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "mysql: mysql down")
	assert.Contains(t, body, "redis: redis down")
	assert.Contains(t, body, "kafka: kafka down")
}

// panicChecker 在 Check 内恒 panic，用于回归「checker panic 不得逃逸终止进程」
// （errgroup / 轮询协程没有 gin.Recovery 兜底；gRPC 侧用例见 grpc_health_test.go）。
type panicChecker struct{ name string }

func (c *panicChecker) Name() string                { return c.name }
func (c *panicChecker) Check(context.Context) error { panic("checker exploded") }

// TestReadyHandler_CheckerPanicReturns503 回归防护：checker 在 errgroup 协程内 panic 时
// 必须收敛为 503 错误条目，而不是让整个进程崩溃（gin.Recovery 只覆盖请求协程）。
func TestReadyHandler_CheckerPanicReturns503(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(gin.Recovery()) // 反证：请求级 recovery 兜不住 errgroup 协程内的 panic
	router.GET("/ready", health.ReadyHandler(&panicChecker{name: "mysql"}))

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))

	assert.Equal(t, 503, w.Code)
	assert.Contains(t, w.Body.String(), "mysql: panic: checker exploded")
}

// TestReadyHandler_NoCheckers 锁定边界契约：`ReadyHandler()` 不传 checker 时
// 直接返 200 ready（errgroup 循环不进入、errors slice 为空），与 K8s readiness 无依赖
// 服务的预期行为对齐。
func TestReadyHandler_NoCheckers(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler())

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))

	assert.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String())
}

// TestReadyHandler_NilChecker 锁定 nil checker 入 REST 路径后的行为：
// `checker.Name()` 对 nil 接口触发 panic，checkWithRecover 必须收敛为「unknown: panic:」
// 错误条目，进程存活。
func TestReadyHandler_NilChecker(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(nil))

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))

	assert.Equal(t, 503, w.Code)
	assert.Contains(t, w.Body.String(), "unknown: panic:",
		"nil checker 应被 checkWithRecover 收敛为 unknown panic 错误条目")
}
