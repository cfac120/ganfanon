package jwtx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJWTAuthMiddleware_ValidToken(t *testing.T) {
	s, err := jwtx.GenerateAccessToken("valid", "customer", 3, testSecret)
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"user":      jwtx.UserIDFromToken(ctx),
			"role":      jwtx.RoleFromToken(ctx),
			"region_id": jwtx.RegionIDFromToken(ctx),
		})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+s)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// J7：验证通过后 user_id / role / region_id（J12 claim 的服务端取用面）入 ctx
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"user":"valid","role":"customer","region_id":3}`, w.Body.String())
}

// TestJWTAuthMiddleware_RotationPrevSecret 锁 J12 双密钥轮换在 M4 侧的落地：
// 前驱密钥签发的 access token 在传入 prevSecret 后仍放行，不传则 401。
func TestJWTAuthMiddleware_RotationPrevSecret(t *testing.T) {
	oldKey := "rotation_prev_secret_0123456789_abcd"
	newKey := "rotation_current_secret_0123456789_abcd"
	s, err := jwtx.GenerateAccessToken("valid", "customer", 1, oldKey)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+s)

	r := func(router *gin.Engine) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	handler := func(ctx *gin.Context) { ctx.Status(http.StatusOK) }

	withPrev := gin.New()
	withPrev.Use(jwtx.JWTAuthMiddleware(newKey, oldKey))
	withPrev.GET("/test", handler)
	assert.Equal(t, http.StatusOK, r(withPrev).Code, "轮换后前驱密钥签发的会话不得被强制下线")

	onlyCurrent := gin.New()
	onlyCurrent.Use(jwtx.JWTAuthMiddleware(newKey))
	onlyCurrent.GET("/test", handler)
	assert.Equal(t, http.StatusUnauthorized, r(onlyCurrent).Code)
}

func TestJWTAuthMiddleware_MissingHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"user": ctx.MustGet("user_id").(string),
			"role": ctx.MustGet("role").(string),
		})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"authorization token required","trace_id":""}`, w.Body.String())
}

func TestJWTAuthMiddleware_InvalidToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"user": ctx.MustGet("user_id").(string),
			"role": ctx.MustGet("role").(string),
		})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer invalid.token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid or expired token","trace_id":""}`, w.Body.String())
}

func TestJWTAuthMiddleware_NoBearerPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "some-raw-token-without-bearer")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid authorization header format","trace_id":""}`, w.Body.String())
}

func TestJWTAuthMiddleware_EmptyBearerPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"authorization token required","trace_id":""}`, w.Body.String())
}

func TestJWTAuthMiddleware_ExpiredToken(t *testing.T) {
	expiredStr := makeExpiredToken(testSecret)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+expiredStr)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid or expired token","trace_id":""}`, w.Body.String())
}

func TestJWTAuthMiddleware_WrongSecret(t *testing.T) {
	s, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testWrongSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+s)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid or expired token","trace_id":""}`, w.Body.String())
}

// TestJWTAuthMiddleware_RefreshTokenAsAccessToken 断言不透明 refresh token（J3）不可能
// 被当作访问凭证使用：它不是 JWT，验签即失败 → 401。
func TestJWTAuthMiddleware_RefreshTokenAsAccessToken(t *testing.T) {
	refreshStr, err := jwtx.GenerateRefreshToken()
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+refreshStr)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid or expired token","trace_id":""}`, w.Body.String())
}

func TestUserIDFromToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("user_id", "user-123")

	got := jwtx.UserIDFromToken(c)
	assert.Equal(t, "user-123", got)
}

func TestUserIDFromToken_NotSet(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	got := jwtx.UserIDFromToken(c)
	assert.Empty(t, got)
}

func TestRoleFromToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("role", "admin")

	got := jwtx.RoleFromToken(c)
	assert.Equal(t, "admin", got)
}

func TestRoleFromToken_NotSet(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	got := jwtx.RoleFromToken(c)
	assert.Empty(t, got)
}

// fakeRevocationChecker 固定返回 (revokedAt, err)，用于 M4 吊销检查用例；
// 同时记录收到的 ctx（断言本包确实下传了超时预算，C114 / GC37）与调用次数
// （断言无效 token 不得触达 store，GR102）。
type fakeRevocationChecker struct {
	revokedAt time.Time
	err       error

	calls  int
	gotCtx context.Context
}

func (f *fakeRevocationChecker) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	f.calls++
	f.gotCtx = ctx
	return f.revokedAt, f.err
}

// TestJWTAuthMiddlewareWithRevocation_StoreDeadline 断言 M4 给 store 的 ctx 带超时预算：
// GC37 的降级只在 error 时生效，Redis 半死（不报错但不响应）时必须由预算兼为降级。
func TestJWTAuthMiddlewareWithRevocation_StoreDeadline(t *testing.T) {
	initTestLogger(t)

	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(jwtx.JWTAuthMiddlewareWithRevocation(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	require.NotNil(t, store.gotCtx, "store 必须收到 ctx（不得替换为 context.Background()）")
	deadline, ok := store.gotCtx.Deadline()
	require.True(t, ok, "吊销检查必须带超时预算（GC37 降级在 Redis 挂起时同样要生效）")
	assert.Greater(t, time.Until(deadline), time.Duration(0), "预算必须为正")
	assert.LessOrEqual(t, time.Until(deadline), 2*time.Second, "预算上限 2s（与 pkg/health H4 对齐）")
}

// initTestLogger 初始化全局 logger（降级分支会写 WARN；logger.L() 未初始化时按设计 panic）。
func initTestLogger(t *testing.T) {
	t.Helper()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithServiceName("test-jwtx"))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
}

// TestJWTAuthMiddlewareWithRevocation 覆盖 M4 / GC37 校验侧的三个分支：
// 未吊销放行、token 早于吊销时刻 401、store 不可用降级（仅 exp）并计数。
func TestJWTAuthMiddlewareWithRevocation(t *testing.T) {
	initTestLogger(t) // store 不可用分支会写 WARN

	newRouter := func(store jwtx.RevocationChecker) *gin.Engine {
		r := gin.New()
		r.Use(jwtx.JWTAuthMiddlewareWithRevocation(testSecret, store))
		r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })
		return r
	}
	do := func(t *testing.T, r *gin.Engine, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", "/test", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)

	t.Run("未吊销 → 200", func(t *testing.T) {
		w := do(t, newRouter(&fakeRevocationChecker{revokedAt: time.Now().Add(-time.Hour)}), tok)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("token 早于吊销时刻 → 401", func(t *testing.T) {
		w := do(t, newRouter(&fakeRevocationChecker{revokedAt: time.Now().Add(time.Hour)}), tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "token has been revoked")
	})

	t.Run("store 不可用 → 降级放行 + 指标递增", func(t *testing.T) {
		before := testutil.ToFloat64(jwtx.AuthRevocationCheckUnavailableTotal)
		w := do(t, newRouter(&fakeRevocationChecker{err: errors.New("redis down")}), tok)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, before+1, testutil.ToFloat64(jwtx.AuthRevocationCheckUnavailableTotal))
	})

	t.Run("token 与吊销同一秒 → 401（含同一秒 fail-closed）", func(t *testing.T) {
		claims, err := jwtx.ValidateAccessToken(tok, testSecret)
		require.NoError(t, err)
		w := do(t, newRouter(&fakeRevocationChecker{revokedAt: claims.IssuedAt.Time}), tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "token has been revoked")
	})
}

// TestJWTAuthMiddlewareWithRevocation_NilStorePanics 锁 C101 的 fail-fast 装配约束：
// nil store 会把完整口径静默降级为无吊销检查，必须装配期 panic 而非请求期失效。
func TestJWTAuthMiddlewareWithRevocation_NilStorePanics(t *testing.T) {
	require.Panics(t, func() {
		jwtx.JWTAuthMiddlewareWithRevocation(testSecret, nil)
	}, "nil store 必须装配期 fail-fast（GC37 校验侧不得被静默绕过）")
}

// TestJWTAuthMiddleware_EmptySecretPanics 锁空 secret 的装配期 fail-fast：
// []byte("") 是合法 HMAC 密钥，静默装配会让空密钥自签的伪造 token 通过全部验签
// （validateToken 侧的空密钥拒绝不覆盖中间件入口），必须装配期 panic 而非请求期放行。
func TestJWTAuthMiddleware_EmptySecretPanics(t *testing.T) {
	require.Panics(t, func() {
		jwtx.JWTAuthMiddleware("")
	}, "空 secret 必须装配期 fail-fast（不得静默降级为验空密钥）")

	require.Panics(t, func() {
		jwtx.JWTAuthMiddlewareWithRevocation("", &fakeRevocationChecker{})
	}, "带吊销检查入口同样不得以空 secret 装配")
}

// TestJWTAuthMiddleware_EmptyKeyForgedTokenRejected 反向断言：空密钥签出的伪造
// token 不得通过配置了非空 secret 的中间件（锁定验签确系使用配置密钥，
// 不存在任何"空密钥回退"路径）。
func TestJWTAuthMiddleware_EmptyKeyForgedTokenRejected(t *testing.T) {
	forged := signedTokenWith("", nil)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware(testSecret))
	router.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+forged)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code, "空密钥伪造 token 必须 401")
}

// TestJWTAuthMiddlewareWithRevocation_InvalidTokenSkipsStore 锁「验签先于吊销查询」的
// 顺序保证（GR102）：无效 token 不得触达 store——该顺序是防未认证垃圾流量打到
// Redis 吊销查询的结构性防线，回归为反序时本用例即红。
func TestJWTAuthMiddlewareWithRevocation_InvalidTokenSkipsStore(t *testing.T) {
	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(jwtx.JWTAuthMiddlewareWithRevocation(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer invalid.token.here")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Zero(t, store.calls, "验签失败不得触达 store（防未认证流量打 Redis）")
}

// TestJWTAuthMiddleware_RevocationWarnWithoutLogger 断言降级分支的 WARN 在 logger 未
// 初始化时被 logSafe 吸收（不变成请求 panic）：本包不假设调用方 bootstrap 顺序，
// 日志失败不得替掉一个本应放行的请求。
func TestJWTAuthMiddleware_RevocationWarnWithoutLogger(t *testing.T) {
	logger.Reset() // 故意不初始化
	t.Cleanup(logger.Reset)

	store := &fakeRevocationChecker{err: errors.New("redis down")}
	r := gin.New()
	r.Use(jwtx.JWTAuthMiddlewareWithRevocation(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() { r.ServeHTTP(w, req) })
	assert.Equal(t, http.StatusOK, w.Code, "logger 未初始化时降级仍须放行（仅 exp）")
}
