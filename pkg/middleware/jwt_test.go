package middleware_test

// jwt_test.go 为身份中间件测试。

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testWrongSecret 为"与签发密钥不符"的对照密钥（不得复用真实值）。
const testWrongSecret = "unit_test_wrong_secret_0123456789abcd"

// signedTokenWith 用给定密钥签出一枚结构合法的 access token（伪造样本用）：
// 不由 jwtx 签发，缺 kid 头（验签侧对缺省 kid 走"先当前后 prev"）。
func signedTokenWith(secret string, mutate func(*jwtx.CustomClaims)) string {
	now := time.Now()
	claims := &jwtx.CustomClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "forged",
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(15 * time.Minute)),
			Issuer:    "ceramic-trade",
			Audience:  jwt.ClaimStrings{"ceramic-trade-web"},
		},
		Role:      "customer",
		RegionID:  1,
		TokenType: "access",
	}
	if mutate != nil {
		mutate(claims)
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("signedTokenWith: " + err.Error())
	}
	return s
}

// makeExpiredToken 生成一枚已过期的 access token。
func makeExpiredToken(secret string) string {
	return signedTokenWith(secret, func(c *jwtx.CustomClaims) {
		c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Second))
	})
}

func TestJWTAuth_ValidToken(t *testing.T) {
	s, err := jwtx.GenerateAccessToken("valid", "customer", 3, testSecret)
	require.NoError(t, err)

	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
	router.GET("/test", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, gin.H{
			"user":      middleware.CtxUserID(ctx),
			"role":      middleware.CtxUserRole(ctx),
			"region_id": middleware.CtxRegionID(ctx),
		})
	})

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Add("Authorization", "Bearer "+s)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	// 验证通过后 user_id / role / region_id（claim 的服务端取用面）入 ctx
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"user":"valid","role":"customer","region_id":3}`, w.Body.String())
}

// TestCtxRegionID_NotAuthenticated 断言未认证时 region_id 取用返回 0
// （0 不是合法区域 ID，区域为 1–9，见 pkg/locale）。
func TestCtxRegionID_NotAuthenticated(t *testing.T) {
	c, _ := testutil.QueryContext(t, http.MethodGet, "/test")
	assert.Equal(t, int8(0), middleware.CtxRegionID(c))
}

// TestJWTAuth_RotationPrevSecret 锁双密钥轮换在中间件侧的落地：
// 前驱密钥签发的 access token 在传入 prevSecret 后仍放行，不传则 401。
func TestJWTAuth_RotationPrevSecret(t *testing.T) {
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
	withPrev.Use(middleware.JWTAuth(newKey, oldKey))
	withPrev.GET("/test", handler)
	assert.Equal(t, http.StatusOK, r(withPrev).Code, "轮换后前驱密钥签发的会话不得被强制下线")

	onlyCurrent := gin.New()
	onlyCurrent.Use(middleware.JWTAuth(newKey))
	onlyCurrent.GET("/test", handler)
	assert.Equal(t, http.StatusUnauthorized, r(onlyCurrent).Code)
}

func TestJWTAuth_MissingHeader(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

func TestJWTAuth_InvalidToken(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

func TestJWTAuth_NoBearerPrefix(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

func TestJWTAuth_EmptyBearerPrefix(t *testing.T) {
	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

func TestJWTAuth_ExpiredToken(t *testing.T) {
	expiredStr := makeExpiredToken(testSecret)

	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

func TestJWTAuth_WrongSecret(t *testing.T) {
	s, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)

	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testWrongSecret))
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

// TestJWTAuth_RefreshTokenAsAccessToken 断言不透明 refresh token 不可能
// 被当作访问凭证使用：它不是 JWT，验签即失败 → 401。
func TestJWTAuth_RefreshTokenAsAccessToken(t *testing.T) {
	refreshStr, err := jwtx.GenerateRefreshToken()
	require.NoError(t, err)

	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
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

// fakeRevocationChecker 固定返回 (revokedAt, err)，用于吊销检查用例；
// 同时记录收到的 ctx（断言本包确实下传了超时预算）与调用次数
// （断言无效 token 不得触达 store）。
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

// TestJWTAuthWithRevocation_StoreDeadline 断言中间件给 store 的 ctx 带超时预算：
// 降级只在 error 时生效，Redis 半死（不报错但不响应）时必须由预算兼为降级。
func TestJWTAuthWithRevocation_StoreDeadline(t *testing.T) {
	initTestLogger(t)

	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(middleware.JWTAuthWithRevocation(testSecret, store))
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

// TestJWTAuthWithRevocation 覆盖吊销校验侧的三个分支：
// 未吊销放行、token 早于吊销时刻 401、store 不可用降级（仅 exp）并计数。
func TestJWTAuthWithRevocation(t *testing.T) {
	initTestLogger(t) // store 不可用分支会写 WARN

	newRouter := func(store middleware.RevocationChecker) *gin.Engine {
		r := gin.New()
		r.Use(middleware.JWTAuthWithRevocation(testSecret, store))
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
		before := promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)
		w := do(t, newRouter(&fakeRevocationChecker{err: errors.New("redis down")}), tok)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, before+1, promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal))
	})

	t.Run("token 与吊销同一秒 → 401（含同一秒 fail-closed）", func(t *testing.T) {
		claims, err := jwtx.ValidateAccessToken(tok, testSecret)
		require.NoError(t, err)
		w := do(t, newRouter(&fakeRevocationChecker{revokedAt: claims.IssuedAt.Time}), tok)
		require.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "token has been revoked")
	})
}

// TestJWTAuthWithRevocation_NilStorePanics 锁 fail-fast 装配约束：
// nil store 会把完整口径静默降级为无吊销检查，必须装配期 panic 而非请求期失效。
func TestJWTAuthWithRevocation_NilStorePanics(t *testing.T) {
	require.Panics(t, func() {
		middleware.JWTAuthWithRevocation(testSecret, nil)
	}, "nil store 必须装配期 fail-fast（GC37 校验侧不得被静默绕过）")
}

// TestJWTAuth_EmptySecretPanics 锁空 secret 的装配期 fail-fast：
// []byte("") 是合法 HMAC 密钥，静默装配会让空密钥自签的伪造 token 通过全部验签
// （验签原语侧的空密钥拒绝不覆盖中间件入口），必须装配期 panic 而非请求期放行。
func TestJWTAuth_EmptySecretPanics(t *testing.T) {
	require.Panics(t, func() {
		middleware.JWTAuth("")
	}, "空 secret 必须装配期 fail-fast（不得静默降级为验空密钥）")

	require.Panics(t, func() {
		middleware.JWTAuthWithRevocation("", &fakeRevocationChecker{})
	}, "带吊销检查入口同样不得以空 secret 装配")
}

// TestJWTAuth_EmptyKeyForgedTokenRejected 反向断言：空密钥签出的伪造
// token 不得通过配置了非空 secret 的中间件（锁定验签确系使用配置密钥，
// 不存在任何"空密钥回退"路径）。
func TestJWTAuth_EmptyKeyForgedTokenRejected(t *testing.T) {
	forged := signedTokenWith("", nil)

	testutil.PinGinTestMode()
	router := gin.New()
	router.Use(middleware.JWTAuth(testSecret))
	router.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+forged)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code, "空密钥伪造 token 必须 401")
}

// TestJWTAuthWithRevocation_InvalidTokenSkipsStore 锁「验签先于吊销查询」的
// 顺序保证：无效 token 不得触达 store——该顺序是防未认证垃圾流量打到
// Redis 吊销查询的结构性防线，回归为反序时本用例即红。
func TestJWTAuthWithRevocation_InvalidTokenSkipsStore(t *testing.T) {
	store := &fakeRevocationChecker{}
	r := gin.New()
	r.Use(middleware.JWTAuthWithRevocation(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer invalid.token.here")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Zero(t, store.calls, "验签失败不得触达 store（防未认证流量打 Redis）")
}

// TestJWTAuth_RevocationWarnWithoutLogger 断言降级分支在 logger 未初始化时不再拖垮请求：
// pkg/logger 已回退为 no-op（不再 panic），日志失败不得替掉一个本应放行的请求。
// jwtAuth 直连 logger.LFromContext，无须任何兜底包装。
func TestJWTAuth_RevocationWarnWithoutLogger(t *testing.T) {
	logger.Reset() // 故意不初始化
	t.Cleanup(logger.Reset)

	store := &fakeRevocationChecker{err: errors.New("redis down")}
	r := gin.New()
	r.Use(middleware.JWTAuthWithRevocation(testSecret, store))
	r.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })

	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()

	require.NotPanics(t, func() { r.ServeHTTP(w, req) })
	assert.Equal(t, http.StatusOK, w.Code, "logger 未初始化时降级仍须放行（仅 exp）")
}
