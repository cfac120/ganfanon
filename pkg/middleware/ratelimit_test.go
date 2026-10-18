// Package middleware 提供 HTTP 中间件（令牌桶限流等）。
package middleware_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	pkgtestutil "github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newCancelCtx 返回一个在测试结束（t.Cleanup）时取消的 context。
//
// 必须用它而非 context.Background() 装配限流中间件：RateLimitMiddleware 在首个请求时
// 经 sync.Once 启动后台清理 goroutine，其唯一退出条件是 ctx.Done()——用
// context.Background() 装配的中间件会在整个测试二进制存活期内留下一个永不退出的
// goroutine，并抬高 runtime.NumGoroutine() 的基线，使
// TestRateLimit_CleanupStopsOnContextCancel / ..._AllDimensionsDisabled_Passthrough
// 这两个按进程级 goroutine 计数断言的用例互相耦合、掩盖真实泄漏。
func newCancelCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return ctx
}

// initTestLogger 初始化全局 logger，供触发限流的测试使用。
// AuditFailure 依赖 logger.LFromContext，logger 未初始化时会 panic。
func initTestLogger(t *testing.T) {
	t.Helper()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithServiceName("test-middleware"))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
}

// assertRateLimitEnvelope 断言 429 响应体为三字段 envelope（锁定结构，
// 防手拼 gin.H / 文案漂移）：code=42900、message=契约文案、
// trace_id 无 span 时空串。Retry-After 头由调用处另行断言。
func assertRateLimitEnvelope(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, apperr.ErrRateLimitExceeded.Code, body.Code)
	assert.Equal(t, "too many requests, please try again later", body.Message)
	assert.Empty(t, body.TraceID)
}

func TestIPRateLimit_AllowsUnderLimit(t *testing.T) {
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(10, 20))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})
	ok := true
	for range 10 {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			ok = false
		}
	}

	assert.True(t, ok)
}

func TestIPRateLimit_BlocksOverLimit(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(2, 2))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})
	ok := true
	for range 2 {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			ok = false
		}
	}
	require.True(t, ok)

	req := httptest.NewRequest("GET", "/ip_limit", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))
	assertRateLimitEnvelope(t, w)

}

func TestIPRateLimit_DifferentIPsIndependent(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// IP-A 用完配额
	req := httptest.NewRequest("GET", "/ip_limit", nil)
	req.RemoteAddr = "192.168.1.1:12345"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	// IP-A 应该被限
	reqA := httptest.NewRequest("GET", "/ip_limit", nil)
	reqA.RemoteAddr = "192.168.1.1:12345"
	wA := httptest.NewRecorder()
	router.ServeHTTP(wA, reqA)
	assert.Equal(t, http.StatusTooManyRequests, wA.Code)

	// IP-B 不受影响
	reqB := httptest.NewRequest("GET", "/ip_limit", nil)
	reqB.RemoteAddr = "10.0.0.2:54321"
	wB := httptest.NewRecorder()
	router.ServeHTTP(wB, reqB)
	assert.Equal(t, http.StatusOK, wB.Code)
}

// TestIPRateLimit_XRealIPNotTrusted 锁限流 IP 只取 XFF 首段或（无 XFF 时）
// RemoteAddr 两个来源——X-Real-IP 不参与（未登记口径），伪造该头不得换桶。
func TestIPRateLimit_XRealIPNotTrusted(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	do := func(remoteAddr, realIP string) int {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Real-IP", realIP)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	// 同一 X-Real-IP、不同 RemoteAddr（无 XFF）→ 按 RemoteAddr 各自独立桶，均放行。
	assert.Equal(t, http.StatusOK, do("192.0.2.1:1111", "10.0.0.1"))
	assert.Equal(t, http.StatusOK, do("192.0.2.2:2222", "10.0.0.1"))

	// 同一 RemoteAddr 第二次 → 429：X-Real-IP 不同也不得换桶。
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.1:1111", "10.0.0.9"))
}

// TestIPRateLimit_XForwardedForFirstSegment 锁多段 X-Forwarded-For 取**首段**
// （gateway 覆盖该头为 Ingress 已校验的客户端 IP）。
func TestIPRateLimit_XForwardedForFirstSegment(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	do := func(remoteAddr, xff string) int {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	// 首段相同、第二段不同 → 同一桶：第二次 429（取首段）。
	assert.Equal(t, http.StatusOK, do("192.0.2.9:9999", "1.2.3.4, 10.0.0.1"))
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.9:9999", "1.2.3.4, 10.0.0.2"))

	// 首段不同 → 独立桶（200）。
	assert.Equal(t, http.StatusOK, do("192.0.2.9:9999", "5.6.7.8, 10.0.0.1"))
}

func TestIPRateLimit_IPv6Address(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// IPv6 地址首次请求通过
	req1 := httptest.NewRequest("GET", "/ip_limit", nil)
	req1.RemoteAddr = "[::1]:12345"
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	assert.Equal(t, http.StatusOK, w1.Code)

	// 同一 IPv6 地址第二次请求被限
	req2 := httptest.NewRequest("GET", "/ip_limit", nil)
	req2.RemoteAddr = "[::1]:12345"
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusTooManyRequests, w2.Code)
}

func TestIPRateLimit_NoProxyHeaders_FallsBackToRemoteAddr(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// 无 XFF（直连 / 本地调试与单测）→ 回退 RemoteAddr，同地址第二次 429。
	do := func() int {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		req.RemoteAddr = "192.168.1.100:12345"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	assert.Equal(t, http.StatusOK, do())
	assert.Equal(t, http.StatusTooManyRequests, do())
	assertRateLimitEnvelope(t, func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		req.RemoteAddr = "192.168.1.100:12345"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}())
}

func TestIPRateLimit_Concurrent_NoDataRace(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(10, 20))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 20 {
				req := httptest.NewRequest("GET", "/ip_limit", nil)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
			}
		})
	}
	wg.Wait()
}

func TestRoleRateLimit_DifferentRolesDifferentRates(t *testing.T) {
	initTestLogger(t)
	s_customer, err := jwtx.GenerateAccessToken("usr_c", "customer", 1, testSecret)
	require.NoError(t, err)
	s_admin, err := jwtx.GenerateAccessToken("usr_a", "admin", 1, testSecret)
	require.NoError(t, err)

	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 5, 5),
		middleware.WithRoleLimit("admin", 20, 20),
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/role_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// customer: burst=5，前 5 个通过，第 6 个触发角色限流。
	for range 5 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_customer)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqC := httptest.NewRequest("GET", "/role_limit", nil)
	reqC.Header.Add("Authorization", "Bearer "+s_customer)
	wC := httptest.NewRecorder()
	router.ServeHTTP(wC, reqC)
	assert.Equal(t, http.StatusTooManyRequests, wC.Code)
	assertRateLimitEnvelope(t, wC)

	// admin: burst=20，前 20 个通过，第 21 个触发角色限流。
	for range 20 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_admin)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqA := httptest.NewRequest("GET", "/role_limit", nil)
	reqA.Header.Add("Authorization", "Bearer "+s_admin)
	wA := httptest.NewRecorder()
	router.ServeHTTP(wA, reqA)
	assert.Equal(t, http.StatusTooManyRequests, wA.Code)
	assertRateLimitEnvelope(t, wA)
}

func TestRoleRateLimit_SameRoleIndependentUsers(t *testing.T) {
	initTestLogger(t)
	s_a, err := jwtx.GenerateAccessToken("usr_a", "customer", 1, testSecret)
	require.NoError(t, err)
	s_b, err := jwtx.GenerateAccessToken("usr_b", "customer", 1, testSecret)
	require.NoError(t, err)

	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 3, 3),
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/role_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// 用户 A 消耗完 3 次限额。
	for range 3 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_a)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqA := httptest.NewRequest("GET", "/role_limit", nil)
	reqA.Header.Add("Authorization", "Bearer "+s_a)
	wA := httptest.NewRecorder()
	router.ServeHTTP(wA, reqA)
	assert.Equal(t, http.StatusTooManyRequests, wA.Code)
	assertRateLimitEnvelope(t, wA)

	// 用户 B（同角色 customer，不同 user_id）仍可发 3 次请求。
	for range 3 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_b)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqB := httptest.NewRequest("GET", "/role_limit", nil)
	reqB.Header.Add("Authorization", "Bearer "+s_b)
	wB := httptest.NewRecorder()
	router.ServeHTTP(wB, reqB)
	assert.Equal(t, http.StatusTooManyRequests, wB.Code)
	assertRateLimitEnvelope(t, wB)
}

func TestRoleRateLimit_NoRoleSkipsCheck(t *testing.T) {
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	// 角色限流配置极严（burst=1），但请求不带 JWT，role 不存在于 context。
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithRoleLimit("customer", 1, 1),
	)
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/public", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// 无 Authorization header → context 中无 role 和 user_id → 角色检查跳过。
	for range 5 {
		req := httptest.NewRequest("GET", "/public", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}
}

func TestRoleRateLimit_UnknownRoleSkipsCheck(t *testing.T) {
	s_sales, err := jwtx.GenerateAccessToken("usr_s", "sales", 1, testSecret)
	require.NoError(t, err)

	pkgtestutil.PinGinTestMode()
	router := gin.New()
	// 仅配置 customer 和 admin，sales 不在其中。
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(10, 10),
		middleware.WithRoleLimit("customer", 1, 1),
		middleware.WithRoleLimit("admin", 1, 1),
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/role_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// sales 角色未配置限流 → 角色检查跳过，IP 维度仍生效。
	for range 5 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_sales)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "unconfigured role should skip role check")
	}
}

func TestRoleRateLimit_IPAndRoleBothLimited(t *testing.T) {
	initTestLogger(t)
	s_a, err := jwtx.GenerateAccessToken("usr_a", "customer", 1, testSecret)
	require.NoError(t, err)
	s_b, err := jwtx.GenerateAccessToken("usr_b", "customer", 1, testSecret)
	require.NoError(t, err)

	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(5, 6),
		middleware.WithRoleLimit("customer", 3, 3),
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/role_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// Phase 1: 用户 A（customer），默认 IP。
	// 角色 burst=3 < IP burst=6，角色桶先耗尽（3 成功 + 1 被拒消耗 4 IP token）。
	for range 3 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_a)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqA := httptest.NewRequest("GET", "/role_limit", nil)
	reqA.Header.Add("Authorization", "Bearer "+s_a)
	wA := httptest.NewRecorder()
	router.ServeHTTP(wA, reqA)
	assert.Equal(t, http.StatusTooManyRequests, wA.Code)
	assertRateLimitEnvelope(t, wA)

	// Phase 2: 用户 B（customer，不同 user_id），同一默认 IP。
	// IP 桶剩余 6-4=2（IP 跨用户共享），角色桶全新（key=usr_b，burst=3）。
	// IP 剩余 2 < 角色 burst=3，IP 先耗尽，第 3 个请求触及 IP 限流。
	for range 2 {
		req := httptest.NewRequest("GET", "/role_limit", nil)
		req.Header.Add("Authorization", "Bearer "+s_b)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}

	reqB := httptest.NewRequest("GET", "/role_limit", nil)
	reqB.Header.Add("Authorization", "Bearer "+s_b)
	wB := httptest.NewRecorder()
	router.ServeHTTP(wB, reqB)
	assert.Equal(t, http.StatusTooManyRequests, wB.Code)
	assertRateLimitEnvelope(t, wB)
}

func TestConfig_InvalidIPLimit(t *testing.T) {
	// rps < 0 应报错。
	_, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(-1, 10))
	require.Error(t, err)

	// rps > 0 但 burst <= 0 应报错。
	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(10, 0))
	require.Error(t, err)

	// rps=0 表示禁用 IP 限流，不应报错。
	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(0, 0))
	require.NoError(t, err)

	// burst < rps 违反约束，应报错。
	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(10, 5))
	require.Error(t, err)
}

func TestConfig_InvalidRoleLimit(t *testing.T) {
	// rps <= 0 应报错。
	_, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithRoleLimit("customer", 0, 0))
	require.Error(t, err)

	// rps < 0 应报错。
	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithRoleLimit("admin", -1, 10))
	require.Error(t, err)

	// burst < rps 违反约束，应报错。
	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithRoleLimit("customer", 10, 5))
	require.Error(t, err)
}

// TestRateLimit_LogsAudit 验证限流触发时审计日志被正确记录。
// 分两个场景：① IP 限流触发（未认证请求），② 角色限流触发（已认证请求）。
func TestRateLimit_LogsAudit(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_DIR", dir)
	t.Setenv("LOG_MODE", "development")
	t.Setenv("SERVICE_NAME", "ratelimit-audit")
	t.Cleanup(logger.Reset)
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	defer cleanup()

	// ── 场景 ①：IP 限流触发审计日志 ──
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// 第一次通过，第二次触发 IP 限流。
	for range 2 {
		req := httptest.NewRequest("GET", "/ip", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
	}
	_ = logger.L().Sync()

	// 验证 IP 审计日志。
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	foundIP := false
	for _, e := range entries {
		f, err := os.Open(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var m map[string]any
			_ = json.Unmarshal(scanner.Bytes(), &m)
			if m["msg"] == "audit_failure" && m["action"] == "ratelimit_exceeded" {
				assert.Equal(t, "warn", m["level"])
				assert.Equal(t, "quota_exceeded", m["result"])
				if res, ok := m["resource"].(string); ok && res == "-" {
					foundIP = true
					assert.Equal(t, "", m["user_id"])
				}
			}
		}
		_ = f.Close()
		assert.NoError(t, scanner.Err())
	}
	assert.True(t, foundIP, "IP audit log entry not found")

	// ── 场景 ②：角色限流触发审计日志 ──
	// 重建 logger（场景 ① 的日志保留在旧文件中，避免混淆）。
	logger.Reset()
	dir2 := t.TempDir()
	t.Setenv("LOG_DIR", dir2)
	t.Setenv("LOG_MODE", "development")
	cleanup2, err := logger.NewFromEnv()
	require.NoError(t, err)
	defer cleanup2()

	token, err := jwtx.GenerateAccessToken("usr_test", "customer", 1, testSecret)
	require.NoError(t, err)

	router2 := gin.New()
	handler2, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 1, 1),
	)
	require.NoError(t, err)
	router2.Use(middleware.JWTAuth(testSecret), handler2)
	router2.GET("/role", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	// 第一次通过，第二次触发角色限流。
	for range 2 {
		req := httptest.NewRequest("GET", "/role", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router2.ServeHTTP(w, req)
	}
	_ = logger.L().Sync()

	entries2, err := os.ReadDir(dir2)
	require.NoError(t, err)
	require.NotEmpty(t, entries2)
	foundRole := false
	for _, e := range entries2 {
		f, err := os.Open(filepath.Join(dir2, e.Name()))
		require.NoError(t, err)
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var m map[string]any
			_ = json.Unmarshal(scanner.Bytes(), &m)
			if m["msg"] == "audit_failure" && m["action"] == "ratelimit_exceeded" {
				assert.Equal(t, "warn", m["level"])
				assert.Equal(t, "quota_exceeded", m["result"])
				if res, ok := m["resource"].(string); ok && res == "-" {
					foundRole = true
					assert.Equal(t, "usr_test", m["user_id"])
				}
			}
		}
		_ = f.Close()
		assert.NoError(t, scanner.Err())
	}
	assert.True(t, foundRole, "role audit log entry not found")
}

// TestRoleLimitRPS_DefaultsBurstDouble 验证 WithRoleLimitRPS 的 burst = rps × 2。
func TestRoleLimitRPS_DefaultsBurstDouble(t *testing.T) {
	initTestLogger(t)
	token, err := jwtx.GenerateAccessToken("usr_burst", "customer", 1, testSecret)
	require.NoError(t, err)

	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimitRPS("customer", 2), // burst = 4
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/burst", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

	// burst=4：前 4 个立即通过，第 5 个触发角色限流。
	statuses := make([]int, 0, 5)
	for range 5 {
		req := httptest.NewRequest("GET", "/burst", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		statuses = append(statuses, w.Code)
	}
	require.Equal(t, []int{200, 200, 200, 200, 429}, statuses)
}

// TestRoleRateLimit_Concurrent_NoDataRace 压 -race 下的角色限流并发插入路径：
// 多个不同 user_id 并发首次命中同一角色，验证 getRoleLimiter 的 RLock→Lock
// 双检锁与 limiterEntry.lastAccess 并发读写无数据竞争（现仅 IP 路径有并发用例）。
func TestRoleRateLimit_Concurrent_NoDataRace(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		middleware.WithIPLimit(100000, 100000),
		middleware.WithRoleLimit("customer", 5000, 5000),
	)
	require.NoError(t, err)
	router.Use(middleware.JWTAuth(testSecret), handler)
	router.GET("/role", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

	const users = 40
	tokens := make([]string, users)
	for i := range tokens {
		tokens[i], err = jwtx.GenerateAccessToken(fmt.Sprintf("usr_%d", i), "customer", 1, testSecret)
		require.NoError(t, err)
	}

	var wg sync.WaitGroup
	for i := range users {
		wg.Go(func() {
			for range 10 {
				req := httptest.NewRequest("GET", "/role", nil)
				req.Header.Add("Authorization", "Bearer "+tokens[i])
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
			}
		})
	}
	wg.Wait()
}

// newIPTestRouter 起一个只开 IP 维度（1 req/s、burst=1）的路由，返回按
// (RemoteAddr, XFF) 发请求的闭包。
func newIPTestRouter(t *testing.T, opts ...middleware.Option) func(remoteAddr, xff string) int {
	t.Helper()
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t),
		append([]middleware.Option{middleware.WithIPLimit(1, 1)}, opts...)...)
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

	return func(remoteAddr, xff string) int {
		req := httptest.NewRequest("GET", "/ip_limit", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
}

// TestRateLimit_AllDimensionsDisabled_Passthrough 锁全维度禁用分支：无任何限流
// 状态时返回纯转发 handler——burst 不生效，连打 20 次全部 200。
//
// 「不得启动后台清理 goroutine」这一半由内部测试
// TestCleanupLoop_NeverStartedWhenAllDisabled 以synctest 假时钟 + 桶表计数
// 确定性断言（此处无法用 runtime.NumGoroutine()：进程级 goroutine 计数会被其他用例
// 的残留 goroutine 抬高，既可能掩盖真实泄漏也可能误报）。
func TestRateLimit_AllDimensionsDisabled_Passthrough(t *testing.T) {
	pkgtestutil.PinGinTestMode()
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(0, 0))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/open", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

	// burst 未生效的纯转发：连打 20 次全 200。
	for range 20 {
		req := httptest.NewRequest("GET", "/open", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	}
}

// TestIPRateLimit_XForwardedForBlankFirstSegment_FallsBackToRemoteAddr 锁首段为
// 空白时的回退：不得把空白串当桶键（否则全部回退请求共用一个
// "" 桶），而应按 RemoteAddr 各自独立成桶。
func TestIPRateLimit_XForwardedForBlankFirstSegment_FallsBackToRemoteAddr(t *testing.T) {
	initTestLogger(t)
	do := newIPTestRouter(t)

	// 首段空白 → 回退 RemoteAddr：两个不同来源各自独立桶，均放行。
	assert.Equal(t, http.StatusOK, do("192.0.2.1:1111", " , 1.2.3.4"))
	assert.Equal(t, http.StatusOK, do("192.0.2.2:2222", " , 1.2.3.4"))
	// 同一来源第二次 → 429：证明桶键确为回退后的 RemoteAddr。
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.1:1111", " , 1.2.3.4"))
}

// TestIPRateLimit_XForwardedForNormalizedToOneBucket 锁 IP 归一化：同一客户端的
// 多种文本写法必须归为一桶，否则换写法即重置配额，IP 限流可被绕过。
func TestIPRateLimit_XForwardedForNormalizedToOneBucket(t *testing.T) {
	initTestLogger(t)
	do := newIPTestRouter(t)

	// 不同 RemoteAddr、同一 IPv6 的两种文本形式 → 同一桶：第二次 429。
	assert.Equal(t, http.StatusOK, do("203.0.113.9:1111", "0:0:0:0:0:0:0:1"))
	assert.Equal(t, http.StatusTooManyRequests, do("203.0.113.10:2222", "::1"))

	// IPv4-mapped 形式同样归一到 ::ffff:1.2.3.4 所在桶。
	assert.Equal(t, http.StatusOK, do("203.0.113.11:3333", "::ffff:1.2.3.4"))
	assert.Equal(t, http.StatusTooManyRequests, do("203.0.113.12:4444", "::ffff:0102:0304"))
}

// TestIPRateLimit_XForwardedForInvalidFallsBackToRemoteAddr 锁非法首段：非 IP 串
// 与超长串都不得成为桶键（客户端可控头值直接入表会造成桶表膨胀），一律回退
// RemoteAddr。
func TestIPRateLimit_XForwardedForInvalidFallsBackToRemoteAddr(t *testing.T) {
	initTestLogger(t)
	do := newIPTestRouter(t)

	assert.Equal(t, http.StatusOK, do("203.0.113.20:1111", "not-an-ip"))
	// 超长串同样回退：与上一请求同桶（burst=1）→ 429，证明它未另立一桶。
	assert.Equal(t, http.StatusTooManyRequests, do("203.0.113.20:1111", strings.Repeat("a", 128)))
	// 换 RemoteAddr 即换桶 → 200：非法首段本身从不参与桶键。
	assert.Equal(t, http.StatusOK, do("203.0.113.21:2222", "not-an-ip"))
}

// TestRateLimit_CleanupStopsOnContextCancel 锁**公开构造函数**把 ctx 透传到清理循环
// （RateLimitMiddleware → cfg.ctx → buildHandler → cleanupLoop）这一条装配链。
//
// 断言不按 runtime.NumGoroutine() 计数（进程级goroutine 计数会被其他用例的残留
// goroutine 抬高基线，互相耦合且可能掩盖真实泄漏），而是交给 testing/synctest 的
// 气泡 teardown 判定：cancel 后若清理 goroutine 仍在运行，主测试 goroutine 退出时
// 气泡内仍有存活 goroutine，synctest.Test 会直接 panic（deadlock）。
//
// 清理循环本身的**效果断言**（陈旧条目删/不删，两个方向都验）在内部测试
// TestCleanupLoop_StopsOnContextCancel 中——外部包无法访问桶表，故只能验接线。
func TestRateLimit_CleanupStopsOnContextCancel(t *testing.T) {
	initTestLogger(t)
	pkgtestutil.PinGinTestMode()

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		handler, err := middleware.RateLimitMiddleware(ctx,
			middleware.WithIPLimit(10, 10),
			middleware.WithCleanupInterval(time.Minute),
		)
		require.NoError(t, err)
		router := gin.New()
		router.Use(handler)
		router.GET("/ip_limit", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

		// 首个请求经 sync.Once 惰性启动清理 goroutine，随后阻塞在气泡假时钟的 ticker 上
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ip_limit", nil))
		synctest.Wait()

		cancel()
		synctest.Wait() // 循环若未退出，此处不会返回且teardown panic
	})
}

// TestConfig_InvalidLifecycleOptions 锁 Option 的校验：清理周期非正一律报错
// （time.NewTicker 不接受），时钟为 nil 回落到 time.Now 而非 panic。
func TestConfig_InvalidLifecycleOptions(t *testing.T) {
	_, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithCleanupInterval(0))
	require.Error(t, err)

	_, err = middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithCleanupInterval(-time.Second))
	require.Error(t, err)

	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithNow(nil))
	require.NoError(t, err)
	require.NotNil(t, handler)
}

// TestRateLimit_AuditWithoutLogger 锁「429 出口不依赖 logger 就绪」：pkg/logger 未初始化
// 时 logger.LFromContext 回退为 no-op，限流仍须返回 429 + Retry-After: 1，AuditFailure
// 不得让请求 panic（即便 router 未装 gin Recovery）。
func TestRateLimit_AuditWithoutLogger(t *testing.T) {
	logger.Reset() // 故意不初始化；本包不得假设调用方 bootstrap 顺序
	t.Cleanup(logger.Reset)

	pkgtestutil.PinGinTestMode()
	router := gin.New() // 刻意不加 Recovery：回退为 no-op 后本就不该有 panic 冒出
	handler, err := middleware.RateLimitMiddleware(newCancelCtx(t), middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip", func(ctx *gin.Context) { ctx.JSON(http.StatusOK, gin.H{}) })

	// 第 1 次放行，第 2 次触发 IP 限流 → 审计日志写向 no-op logger，不得 panic。
	require.NotPanics(t, func() {
		for range 2 {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("GET", "/ip", nil))
			if w.Code == http.StatusTooManyRequests {
				assert.Equal(t, "1", w.Header().Get("Retry-After"), "429 必须带 Retry-After: 1")
				assert.Equal(t, 42900, readErrorCode(t, w), "429 信封须为 ErrRateLimitExceeded=42900")
			}
		}
	})
}

// readErrorCode 从错误信封中取 code（唯一出口 NewErrorResponse）。
func readErrorCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var resp struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp.Code
}

// TestIPRateLimit_NoRemoteAddrAnywhere_UsesFixedPlaceholderKey 覆盖 clientIP 的
// 最后一级退化：无 XFF、RemoteAddr 也不是 host:port 形式（故 gin的 RemoteIP() 返回空串）、
// 且 RemoteAddr 本身为空 → 必须退化为固定占位键 unknownIPKey。
//
// 锁两件事：① 不得返回空串——否则所有此类请求共用一个 "" 桶、互相牵连 429；
// ② 占位键不得与合法 IP 归一化后的键混淆。此分支在真实net/http 服务端不可达
// （r.RemoteAddr 恒由 listener 填充），属防御性代码，但正因不可达才必须用测试盯住。
func TestIPRateLimit_NoRemoteAddrAnywhere_UsesFixedPlaceholderKey(t *testing.T) {
	initTestLogger(t)
	do := newIPTestRouter(t)

	// 第 1 次占用 unknown 桶的唯一令牌（burst=1），第 2 次必须 429：
	// 证明两者确实落进了**同一个**桶，而非各自独立。
	assert.Equal(t, http.StatusOK, do("", ""))
	assert.Equal(t, http.StatusTooManyRequests, do("", ""),
		"RemoteAddr 全空的所有请求必须共用固定占位桶（不得退化为空串桶各自独立）")

	// 反向断言：占位键不得与真实 IP 混淆——来自正常 RemoteAddr 的请求不受该桶影响
	assert.Equal(t, http.StatusOK, do("192.0.2.1:1111", ""))
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.1:1111", ""))
}
