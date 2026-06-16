// Package health 提供 /health 和 /ready Gin handler，用于 K8s 探针。
package health_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/health"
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
	gin.SetMode(gin.TestMode)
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

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String())
}

func TestReadyHandler_OneFails(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", err: ""}
	c2 := MockNamedChecker{svc: "redis", err: "timeout"}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 503, w.Code)
	assert.JSONEq(t, `{"status":"not ready","errors":["redis: timeout"]}`, w.Body.String())
}

func TestReadyHandler_Timeout(t *testing.T) {
	c := MockNamedChecker{svc: "redis", delay: 3 * time.Second}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)
	assert.Equal(t, 503, w.Code)
	assert.Contains(t, w.Body.String(), "context deadline exceeded")
	// 验证错误格式 "redis: context deadline exceeded"
	assert.True(t, strings.Contains(w.Body.String(), `"redis: context deadline exceeded"`),
		"expected error format: redis: context deadline exceeded")
}

// TestReadyHandler_Parallel 验证 C-4 修复：3 个 checker 并行执行，总耗时 ≈ max 而非 sum。
// 串行版本理论耗时 600ms（3×200ms），并行应 < 350ms。
func TestReadyHandler_Parallel(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", delay: 200 * time.Millisecond}
	c2 := MockNamedChecker{svc: "redis", delay: 200 * time.Millisecond}
	c3 := MockNamedChecker{svc: "kafka", delay: 200 * time.Millisecond}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/ready", health.ReadyHandler(&c1, &c2, &c3))

	req := httptest.NewRequest("GET", "/ready", nil)
	w := httptest.NewRecorder()

	start := time.Now()
	router.ServeHTTP(w, req)
	elapsed := time.Since(start)

	assert.Equal(t, 200, w.Code)
	// 串行需 600ms；并行应接近单个 checker 的 200ms
	// 留 100ms 余量给 goroutine 调度和 JSON 编码
	assert.Less(t, elapsed, 350*time.Millisecond,
		"ready handler should run checkers in parallel, elapsed=%v", elapsed)
}

// TestReadyHandler_ParallelCollectsAllErrors 验证并行时多个 checker 失败的错误都被收集（不仅首个）。
func TestReadyHandler_ParallelCollectsAllErrors(t *testing.T) {
	c1 := MockNamedChecker{svc: "mysql", err: "mysql down"}
	c2 := MockNamedChecker{svc: "redis", err: "redis down"}
	c3 := MockNamedChecker{svc: "kafka", err: "kafka down"}

	gin.SetMode(gin.TestMode)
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
