// Package middleware 提供 HTTP 中间件（令牌桶限流等）。
package middleware_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestIPRateLimit_AllowsUnderLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(10, 20))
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
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(2, 2))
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
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "操作过于频繁，请稍后再试")

}

func TestIPRateLimit_DifferentIPsIndependent(t *testing.T) {
	initTestLogger(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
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

func TestIPRateLimit_XRealIP(t *testing.T) {
	initTestLogger(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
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

	// 同一 X-Real-IP、不同 RemoteAddr → 命中同一桶（第二次 429）：
	// 证明按头计数而非 RemoteAddr（否则两个不同 RemoteAddr 会各自放行）。
	assert.Equal(t, http.StatusOK, do("192.0.2.1:1111", "10.0.0.1"))
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.2:2222", "10.0.0.1"))

	// 不同 X-Real-IP → 各自独立桶（均 200）。
	assert.Equal(t, http.StatusOK, do("192.0.2.3:3333", "10.0.0.2"))
}

// TestIPRateLimit_XForwardedForFirstSegment 锁 M1：多段 X-Forwarded-For 取**首段**
// （GW2：gateway 覆盖该头为 Ingress 已校验的客户端 IP）。
func TestIPRateLimit_XForwardedForFirstSegment(t *testing.T) {
	initTestLogger(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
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
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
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
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
	require.NoError(t, err)
	router.Use(handler)
	router.GET("/ip_limit", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{"realIP": ctx.ClientIP()})
	})

	req := httptest.NewRequest("GET", "/ip_limit", nil)
	req.RemoteAddr = "192.168.1.100:12345"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"realIP":"192.168.1.100"}`, w.Body.String())
}

func TestIPRateLimit_Concurrent_NoDataRace(t *testing.T) {
	initTestLogger(t)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(10, 20))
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
	s_customer, _ := jwtx.GenerateAccessToken("usr_c", "customer", 1, "test_secret")
	s_admin, _ := jwtx.GenerateAccessToken("usr_a", "admin", 1, "test_secret")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 5, 5),
		middleware.WithRoleLimit("admin", 20, 20),
	)
	require.NoError(t, err)
	router.Use(jwtx.JWTAuthMiddleware("test_secret"), handler)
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
	assert.Contains(t, wC.Body.String(), "操作过于频繁，请稍后再试")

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
	assert.Contains(t, wA.Body.String(), "操作过于频繁，请稍后再试")
}

func TestRoleRateLimit_SameRoleIndependentUsers(t *testing.T) {
	initTestLogger(t)
	s_a, _ := jwtx.GenerateAccessToken("usr_a", "customer", 1, "test_secret")
	s_b, _ := jwtx.GenerateAccessToken("usr_b", "customer", 1, "test_secret")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 3, 3),
	)
	require.NoError(t, err)
	router.Use(jwtx.JWTAuthMiddleware("test_secret"), handler)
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
	assert.Contains(t, wA.Body.String(), "操作过于频繁，请稍后再试")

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
	assert.Contains(t, wB.Body.String(), "操作过于频繁，请稍后再试")
}

func TestRoleRateLimit_NoRoleSkipsCheck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	// 角色限流配置极严（burst=1），但请求不带 JWT，role 不存在于 context。
	handler, err := middleware.RateLimitMiddleware(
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
	s_sales, _ := jwtx.GenerateAccessToken("usr_s", "sales", 1, "test_secret")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	// 仅配置 customer 和 admin，sales 不在其中。
	handler, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(10, 10),
		middleware.WithRoleLimit("customer", 1, 1),
		middleware.WithRoleLimit("admin", 1, 1),
	)
	require.NoError(t, err)
	router.Use(jwtx.JWTAuthMiddleware("test_secret"), handler)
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
	s_a, _ := jwtx.GenerateAccessToken("usr_a", "customer", 1, "test_secret")
	s_b, _ := jwtx.GenerateAccessToken("usr_b", "customer", 1, "test_secret")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(5, 6),
		middleware.WithRoleLimit("customer", 3, 3),
	)
	require.NoError(t, err)
	router.Use(jwtx.JWTAuthMiddleware("test_secret"), handler)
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
	assert.Contains(t, wA.Body.String(), "操作过于频繁，请稍后再试")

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
	assert.Contains(t, wB.Body.String(), "操作过于频繁，请稍后再试")
}

func TestConfig_InvalidIPLimit(t *testing.T) {
	// rps < 0 应报错。
	_, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(-1, 10))
	require.Error(t, err)

	// rps > 0 但 burst <= 0 应报错。
	_, err = middleware.RateLimitMiddleware(middleware.WithIPLimit(10, 0))
	require.Error(t, err)

	// rps=0 表示禁用 IP 限流，不应报错。
	_, err = middleware.RateLimitMiddleware(middleware.WithIPLimit(0, 0))
	require.NoError(t, err)

	// burst < rps 违反 GW3d，应报错。
	_, err = middleware.RateLimitMiddleware(middleware.WithIPLimit(10, 5))
	require.Error(t, err)
}

func TestConfig_InvalidRoleLimit(t *testing.T) {
	// rps <= 0 应报错。
	_, err := middleware.RateLimitMiddleware(middleware.WithRoleLimit("customer", 0, 0))
	require.Error(t, err)

	// rps < 0 应报错。
	_, err = middleware.RateLimitMiddleware(middleware.WithRoleLimit("admin", -1, 10))
	require.Error(t, err)

	// burst < rps 违反 GW3d，应报错。
	_, err = middleware.RateLimitMiddleware(middleware.WithRoleLimit("customer", 10, 5))
	require.Error(t, err)
}

// TestRateLimit_LogsAudit 验证限流触发时审计日志被正确记录。
// 分两个场景：① IP 限流触发（未认证请求），② 角色限流触发（已认证请求）。
func TestRateLimit_LogsAudit(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	_ = os.Setenv("LOG_DIR", dir)
	_ = os.Setenv("LOG_MODE", "development")
	_ = os.Setenv("SERVICE_NAME", "ratelimit-audit")
	t.Cleanup(func() {
		_ = os.Unsetenv("LOG_DIR")
		_ = os.Unsetenv("LOG_MODE")
		_ = os.Unsetenv("SERVICE_NAME")
		logger.Reset()
	})
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	defer cleanup()

	// ── 场景 ①：IP 限流触发审计日志 ──
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(middleware.WithIPLimit(1, 1))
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
	entries, _ := os.ReadDir(dir)
	require.NotEmpty(t, entries)
	foundIP := false
	for _, e := range entries {
		f, _ := os.Open(filepath.Join(dir, e.Name()))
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
	_ = os.Setenv("LOG_DIR", dir2)
	_ = os.Setenv("LOG_MODE", "development")
	cleanup2, err := logger.NewFromEnv()
	require.NoError(t, err)
	defer cleanup2()

	token, _ := jwtx.GenerateAccessToken("usr_test", "customer", 1, "test_secret")

	router2 := gin.New()
	handler2, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimit("customer", 1, 1),
	)
	require.NoError(t, err)
	router2.Use(jwtx.JWTAuthMiddleware("test_secret"), handler2)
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

	entries2, _ := os.ReadDir(dir2)
	require.NotEmpty(t, entries2)
	foundRole := false
	for _, e := range entries2 {
		f, _ := os.Open(filepath.Join(dir2, e.Name()))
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

// TestRoleLimitRPS_DefaultsBurstDouble 验证 WithRoleLimitRPS 的 burst = rps × 2（GW3d / R560-4）。
func TestRoleLimitRPS_DefaultsBurstDouble(t *testing.T) {
	initTestLogger(t)
	token, _ := jwtx.GenerateAccessToken("usr_burst", "customer", 1, "test_secret")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler, err := middleware.RateLimitMiddleware(
		middleware.WithIPLimit(100, 100),
		middleware.WithRoleLimitRPS("customer", 2), // burst = 4
	)
	require.NoError(t, err)
	router.Use(jwtx.JWTAuthMiddleware("test_secret"), handler)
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
