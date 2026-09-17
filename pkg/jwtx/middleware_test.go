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
	s, err := jwtx.GenerateAccessToken("valid", "customer", "test_secret")
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"user": ctx.MustGet("user_id").(string),
			"role": ctx.MustGet("role").(string),
		})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+s)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"user":"valid","role":"customer"}`, w.Body.String())
}

func TestJWTAuthMiddleware_MissingHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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
	expiredStr := GenerateExpiredToken("test_secret", "access")

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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
	s, err := jwtx.GenerateAccessToken("valid", "customer", "correct_secret")
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware("wrong_secret"))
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

func TestJWTAuthMiddleware_RefreshTokenAsAccessToken(t *testing.T) {
	refreshStr, err := jwtx.GenerateRefreshToken("valid", "customer", "test_secret")
	require.NoError(t, err)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(jwtx.JWTAuthMiddleware("test_secret"))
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

// fakeRevocationChecker 固定返回 (revokedAt, err)，用于 M4 吊销检查用例。
type fakeRevocationChecker struct {
	revokedAt time.Time
	err       error
}

func (f fakeRevocationChecker) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	return f.revokedAt, f.err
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
		r.Use(jwtx.JWTAuthMiddlewareWithRevocation("test_secret", store))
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

	tok, err := jwtx.GenerateAccessToken("valid", "customer", "test_secret")
	require.NoError(t, err)

	t.Run("未吊销 → 200", func(t *testing.T) {
		w := do(t, newRouter(fakeRevocationChecker{revokedAt: time.Now().Add(-time.Hour)}), tok)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("token 早于吊销时刻 → 401", func(t *testing.T) {
		w := do(t, newRouter(fakeRevocationChecker{revokedAt: time.Now().Add(time.Hour)}), tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "token has been revoked")
	})

	t.Run("store 不可用 → 降级放行 + 指标递增", func(t *testing.T) {
		before := testutil.ToFloat64(jwtx.AuthRevocationCheckUnavailableTotal)
		w := do(t, newRouter(fakeRevocationChecker{err: errors.New("redis down")}), tok)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, before+1, testutil.ToFloat64(jwtx.AuthRevocationCheckUnavailableTotal))
	})
}
