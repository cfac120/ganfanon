package jwtx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/gin-gonic/gin"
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
