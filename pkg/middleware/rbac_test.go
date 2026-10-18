package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "unit_test_secret_0123456789_abcde"

func TestMain(m *testing.M) {
	testutil.PinGinTestMode()
	os.Exit(m.Run())
}

// authHeader 为测试签发 access token（服务端自行验签，不接受 X-User-* 头）。
func authHeader(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testSecret)
	require.NoError(t, err)
	return "Bearer " + tok
}

// newProtectedRouter 挂认证中间件 + 待测 RequireRole。
func newProtectedRouter(roles ...string) *gin.Engine {
	r := gin.New()
	r.Use(middleware.JWTAuth(testSecret))
	r.GET("/protected", middleware.RequireRole(roles...), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"user_id": middleware.CtxUserID(c),
			"role":    middleware.CtxUserRole(c),
		})
	})
	return r
}

func doProtected(t *testing.T, r *gin.Engine, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestRequireRole 断言角色门禁：允许列表内放行（身份取自 JWT），其余（含身份缺失）拒绝。
func TestRequireRole(t *testing.T) {
	r := newProtectedRouter(jwtx.RoleAdmin, jwtx.RoleSeniorAdmin)

	t.Run("Allowed: admin 200 且 ctx 身份来自 JWT", func(t *testing.T) {
		w := doProtected(t, r, authHeader(t, "user-1", jwtx.RoleAdmin))
		require.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, `{"user_id":"user-1","role":"admin"}`, w.Body.String())
	})

	t.Run("Denied: customer 403（ErrForbidden）", func(t *testing.T) {
		w := doProtected(t, r, authHeader(t, "user-2", jwtx.RoleCustomer))
		require.Equal(t, http.StatusForbidden, w.Code)
		var body struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, apperr.ErrForbidden.Code, body.Code)
	})

	t.Run("未认证（无 Authorization）→ 401", func(t *testing.T) {
		w := doProtected(t, r, "")
		require.Equal(t, http.StatusUnauthorized, w.Code)
		var body struct {
			Code int `json:"code"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, apperr.ErrUnauthorized.Code, body.Code)
	})

	t.Run("门禁不认 X-User-* 头（M4 / GW1：注入头不参与鉴权）", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Header.Set("X-User-ID", "spoof-1")
		req.Header.Set("X-User-Role", jwtx.RoleAdmin)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "无 JWT 时必须 401，不得信任 X-User-* 头")
	})

	t.Run("no role in ctx → 403", func(t *testing.T) {
		// 仅挂 RequireRole 不挂认证中间件：角色缺失也必须 403，不能放行。
		only := gin.New()
		only.GET("/protected", middleware.RequireRole(jwtx.RoleAdmin), func(c *gin.Context) {
			c.Status(http.StatusOK)
		})
		w := doProtected(t, only, "")
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

// TestRequireRole_AdminImpliesSeniorAdmin 锁唯一包含关系（内置 admin ⇒ senior_admin）。
func TestRequireRole_AdminImpliesSeniorAdmin(t *testing.T) {
	t.Run("声明 admin ⇒ senior_admin 放行", func(t *testing.T) {
		w := doProtected(t, newProtectedRouter(jwtx.RoleAdmin), authHeader(t, "sa-1", jwtx.RoleSeniorAdmin))
		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("SA 不向下包含：声明 senior_admin ⇒ admin 403", func(t *testing.T) {
		w := doProtected(t, newProtectedRouter(jwtx.RoleSeniorAdmin), authHeader(t, "a-1", jwtx.RoleAdmin))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}
