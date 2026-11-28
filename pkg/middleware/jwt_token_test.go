package middleware_test

// jwt_token_test.go 为 token 级认证入口的测试（M4 的函数式入口：NewTokenAuthenticator /
// AuthenticateToken），供 token 无法放在 Authorization 头的入站使用——notify-svc WebSocket
// 握手（token 在查询参数，浏览器不能自定义请求头）。
//
// 断言面：① 与 REST 中间件同一口径（验签 → 吊销检查 → store 不可用降级）；② 失败原因到
// E10 ⑦ 契约文案的映射；③ 构造期约束（空 secret / nil store 一律 error）；④ 与中间件的
// 判定及响应体一致性（M4：不得各写一套）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTokenAuthenticator(t *testing.T, store middleware.RevocationChecker) *middleware.TokenAuthenticator {
	t.Helper()
	a, err := middleware.NewTokenAuthenticator(testSecret, store)
	require.NoError(t, err)
	return a
}

// TestNewTokenAuthenticator_Config 锁构造期约束：空 secret / nil store 一律 error，
// 由调用方 fail-fast（与中间件入口的装配期 panic 同义——GC37 校验侧不得被静默绕过）。
func TestNewTokenAuthenticator_Config(t *testing.T) {
	_, err := middleware.NewTokenAuthenticator("", &fakeRevocationChecker{})
	require.Error(t, err, "空 secret 必须构造期失败")

	_, err = middleware.NewTokenAuthenticator(testSecret, nil)
	require.Error(t, err, "nil store 会把完整口径静默降级为无吊销检查，必须构造期失败")

	_, err = middleware.NewTokenAuthenticator(testSecret, &fakeRevocationChecker{})
	require.NoError(t, err)
}

// TestAuthenticateToken_Valid 合法 token 返回 claims，且吊销检查带 2s 预算。
func TestAuthenticateToken_Valid(t *testing.T) {
	tok, err := jwtx.GenerateAccessToken("user-1", jwtx.RoleCustomer, 3, testSecret)
	require.NoError(t, err)
	store := &fakeRevocationChecker{}

	claims, err := newTokenAuthenticator(t, store).AuthenticateToken(context.Background(), tok)
	require.NoError(t, err)
	assert.Equal(t, "user-1", claims.Subject)
	assert.Equal(t, jwtx.RoleCustomer, claims.Role)
	assert.Equal(t, int8(3), claims.RegionID)

	require.NotNil(t, store.gotCtx, "验签通过后必须执行吊销检查")
	deadline, ok := store.gotCtx.Deadline()
	require.True(t, ok, "吊销检查必须带超时预算（M4：store 调用预算 2s）")
	assert.Greater(t, time.Until(deadline), time.Duration(0))
	assert.LessOrEqual(t, time.Until(deadline), 2*time.Second)
}

// TestAuthenticateToken_Invalid 验签失败的四类输入一律 ErrTokenInvalid（空串为
// ErrTokenMissing），且不得触达 store。
func TestAuthenticateToken_Invalid(t *testing.T) {
	store := &fakeRevocationChecker{}
	a := newTokenAuthenticator(t, store)
	ctx := context.Background()

	t.Run("空 token", func(t *testing.T) {
		_, err := a.AuthenticateToken(ctx, "")
		require.ErrorIs(t, err, middleware.ErrTokenMissing)
	})
	t.Run("伪造签名", func(t *testing.T) {
		_, err := a.AuthenticateToken(ctx, signedTokenWith(testWrongSecret, nil))
		require.ErrorIs(t, err, middleware.ErrTokenInvalid)
	})
	t.Run("已过期", func(t *testing.T) {
		_, err := a.AuthenticateToken(ctx, makeExpiredToken(testSecret))
		require.ErrorIs(t, err, middleware.ErrTokenInvalid)
	})
	t.Run("非 token 串", func(t *testing.T) {
		_, err := a.AuthenticateToken(ctx, "not-a-jwt")
		require.ErrorIs(t, err, middleware.ErrTokenInvalid)
	})

	assert.Zero(t, store.calls, "验签失败的 token 不得触达 store")
}

// TestAuthenticateToken_Revoked 覆盖吊销校验侧：token 不晚于吊销时刻即拒绝，
// 含同一秒（fail-closed 从严，GC37）。
func TestAuthenticateToken_Revoked(t *testing.T) {
	tok, err := jwtx.GenerateAccessToken("user-1", jwtx.RoleCustomer, 1, testSecret)
	require.NoError(t, err)
	claims, err := jwtx.ValidateAccessToken(tok, testSecret)
	require.NoError(t, err)

	revokedAfterIssue := &fakeRevocationChecker{revokedAt: claims.IssuedAt.Add(time.Second)}
	_, err = newTokenAuthenticator(t, revokedAfterIssue).AuthenticateToken(context.Background(), tok)
	require.ErrorIs(t, err, middleware.ErrTokenRevoked)

	sameSecond := &fakeRevocationChecker{revokedAt: claims.IssuedAt.Time}
	_, err = newTokenAuthenticator(t, sameSecond).AuthenticateToken(context.Background(), tok)
	require.ErrorIs(t, err, middleware.ErrTokenRevoked, "含同一秒同样拒绝")
}

// TestAuthenticateToken_StoreUnavailable store 不可用降级为仅校验 exp（放行）并计数告警。
func TestAuthenticateToken_StoreUnavailable(t *testing.T) {
	initTestLogger(t) // 降级分支写 WARN

	tok, err := jwtx.GenerateAccessToken("user-1", jwtx.RoleCustomer, 1, testSecret)
	require.NoError(t, err)
	before := promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)

	claims, err := newTokenAuthenticator(t, &fakeRevocationChecker{err: errors.New("redis down")}).
		AuthenticateToken(context.Background(), tok)
	require.NoError(t, err, "store 不可用时降级放行")
	assert.Equal(t, "user-1", claims.Subject)
	assert.Equal(t, before+1, promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal))
}

// TestAuthenticateToken_MalformedRevocationTime 值损坏不是 store 不可用：
// 包装后的 *time.ParseError 必须 fail-closed 拒绝，且不得增加降级指标。
func TestAuthenticateToken_MalformedRevocationTime(t *testing.T) {
	initTestLogger(t) // 解析失败分支写 WARN

	tok, err := jwtx.GenerateAccessToken("user-1", jwtx.RoleCustomer, 1, testSecret)
	require.NoError(t, err)
	_, parseErr := time.Parse(time.RFC3339Nano, "not-a-time")
	require.Error(t, parseErr)
	before := promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal)

	_, err = newTokenAuthenticator(t, &fakeRevocationChecker{
		err: fmt.Errorf("store: parse revoked at: %w", parseErr),
	}).AuthenticateToken(context.Background(), tok)
	require.ErrorIs(t, err, middleware.ErrTokenRevoked)
	assert.Equal(t, before, promtest.ToFloat64(middleware.AuthRevocationCheckUnavailableTotal))
}

// TestAuthenticateToken_RotationPrevSecret 双密钥轮换：前驱密钥签发的 token 在传入
// prevSecret 后仍可认证，不传则拒绝（J12）。
func TestAuthenticateToken_RotationPrevSecret(t *testing.T) {
	oldKey := "rotation_prev_secret_0123456789_abcd"
	newKey := "rotation_current_secret_0123456789_abcd"
	tok, err := jwtx.GenerateAccessToken("valid", "customer", 1, oldKey)
	require.NoError(t, err)

	withPrev, err := middleware.NewTokenAuthenticator(newKey, &fakeRevocationChecker{}, oldKey)
	require.NoError(t, err)
	claims, err := withPrev.AuthenticateToken(context.Background(), tok)
	require.NoError(t, err, "轮换后前驱密钥签发的会话不得被强制下线")
	assert.Equal(t, "valid", claims.Subject)

	onlyCurrent := newTokenAuthenticator(t, &fakeRevocationChecker{})
	_, err = onlyCurrent.AuthenticateToken(context.Background(), tok)
	require.ErrorIs(t, err, middleware.ErrTokenInvalid)
}

// TestUnauthorizedAppError 认证失败原因 → ErrUnauthorized + E10 ⑦ 的 M4 契约文案；
// 未分类错误兜底为验签失败文案，nil 返回 nil。
func TestUnauthorizedAppError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"空 token", middleware.ErrTokenMissing, "authorization token required"},
		{"缺头", middleware.ErrAuthHeaderMissing, "authorization token required"},
		{"头格式错", middleware.ErrAuthHeaderMalformed, "invalid authorization header format"},
		{"验签失败", middleware.ErrTokenInvalid, "invalid or expired token"},
		{"命中吊销", middleware.ErrTokenRevoked, "token has been revoked"},
		{"非认证错误兜底", errors.New("boom"), "invalid or expired token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			appErr := middleware.UnauthorizedAppError(tc.err)
			require.NotNil(t, appErr)
			assert.Equal(t, 40100, appErr.Code)
			assert.Equal(t, http.StatusUnauthorized, appErr.HTTPStatus)
			assert.Equal(t, tc.want, appErr.Message)
		})
	}

	assert.Nil(t, middleware.UnauthorizedAppError(nil))
}

// TestTokenAuthenticator_ParityWithMiddleware 同一枚已吊销 token、同一 store：token 级入口
// 经 UnauthorizedAppError 构造的 401 响应体必须与 REST 中间件逐字段一致。
func TestTokenAuthenticator_ParityWithMiddleware(t *testing.T) {
	testutil.PinGinTestMode()

	tok, err := jwtx.GenerateAccessToken("user-1", jwtx.RoleCustomer, 1, testSecret)
	require.NoError(t, err)
	claims, err := jwtx.ValidateAccessToken(tok, testSecret)
	require.NoError(t, err)
	store := &fakeRevocationChecker{revokedAt: claims.IssuedAt.Add(time.Second)}

	router := gin.New()
	router.Use(middleware.JWTAuthWithRevocation(testSecret, store))
	router.GET("/test", func(ctx *gin.Context) { ctx.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code)

	_, tokenErr := newTokenAuthenticator(t, store).AuthenticateToken(context.Background(), tok)
	body, err := json.Marshal(apperr.NewErrorResponse(middleware.UnauthorizedAppError(tokenErr), ""))
	require.NoError(t, err)
	assert.JSONEq(t, w.Body.String(), string(body), "token 级入口与中间件必须给出同一 401 契约")
}
