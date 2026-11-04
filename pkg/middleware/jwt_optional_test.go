package middleware_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOptionalJWTAuth_NoHeader 匿名放行：无 Authorization 头 → 200，
// 身份 ctx 为空、region 为 0，且不得触达吊销 store（无 token 无吊销检查）。
func TestOptionalJWTAuth_NoHeader(t *testing.T) {
	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) {
		assert.Empty(t, middleware.CtxUserID(ctx))
		assert.Empty(t, middleware.CtxUserRole(ctx))
		assert.Equal(t, int8(0), middleware.CtxRegionID(ctx))
		ctx.Status(http.StatusOK)
	})

	req := httptest.NewRequest("GET", "/test", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Zero(t, store.calls, "匿名请求不得触达吊销 store")
}

// TestOptionalJWTAuth_ValidToken 有有效 token → 200 且身份写入 ctx。
func TestOptionalJWTAuth_ValidToken(t *testing.T) {
	store := &fakeRevocationChecker{revokedAt: time.Now().Add(-time.Hour)}
	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) {
		assert.Equal(t, "valid", middleware.CtxUserID(ctx))
		assert.Equal(t, "customer", middleware.CtxUserRole(ctx))
		assert.Equal(t, int8(1), middleware.CtxRegionID(ctx))
		ctx.Status(http.StatusOK)
	})

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 1, store.calls)
}

// TestOptionalJWTAuth_InvalidToken 携带非法 token → 401（不得静默降级为匿名）。
func TestOptionalJWTAuth_InvalidToken(t *testing.T) {
	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer not-a-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"code":40100,"message":"invalid or expired token","trace_id":""}`, w.Body.String())
	assert.Zero(t, store.calls, "验签失败不得触达吊销 store")
}

// TestOptionalJWTAuth_NoBearerPrefix 携带非 Bearer 头 → 401（头存在即须过完整口径）。
func TestOptionalJWTAuth_NoBearerPrefix(t *testing.T) {
	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, &fakeRevocationChecker{}))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// TestOptionalJWTAuth_Revoked token 早于吊销时刻 → 401（完整口径同 M4）。
func TestOptionalJWTAuth_Revoked(t *testing.T) {
	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, &fakeRevocationChecker{revokedAt: time.Now().Add(time.Hour)}))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "token has been revoked")
}

// TestOptionalJWTAuth_StoreUnavailable store 不可用 → 降级放行（仅 exp）+ 指标递增。
func TestOptionalJWTAuth_StoreUnavailable(t *testing.T) {
	initTestLogger(t)

	r := gin.New()
	r.Use(middleware.OptionalJWTAuth(testSecret, &fakeRevocationChecker{err: errors.New("redis down")}))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	before := testutil.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, before+1, testutil.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal))
}

// TestOptionalJWTAuth_NilStorePanics nil store 装配期 fail-fast（不得静默失去吊销检查）。
func TestOptionalJWTAuth_NilStorePanics(t *testing.T) {
	require.Panics(t, func() {
		middleware.OptionalJWTAuth(testSecret, nil)
	})
}

// TestOptionalJWTAuth_EmptySecretPanics 空 secret 装配期 fail-fast。
func TestOptionalJWTAuth_EmptySecretPanics(t *testing.T) {
	require.Panics(t, func() {
		middleware.OptionalJWTAuth("", &fakeRevocationChecker{})
	})
}

// 确保 fakeRevocationChecker 满足 middleware.RevocationChecker（编译期契约锁定）。
var _ middleware.RevocationChecker = (*fakeRevocationChecker)(nil)
