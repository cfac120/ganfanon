package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// serve 在真实 gin 引擎上跑一条 handler 链，返回响应记录器。
func serve(t *testing.T, req *http.Request, handlers ...gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", handlers...)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// authFailures 取出本层 auth_failed 审计条目。
func authFailures(obs *observer.ObservedLogs) []observer.LoggedEntry {
	return obs.FilterMessage("audit_failure").
		FilterField(zap.String("action", "auth_failed")).All()
}

func TestNewBearerDeps_NilStoreFailFast(t *testing.T) {
	require.Panics(t, func() { NewBearerDeps(testSecret, "", nil) },
		"nil store 会把完整口径静默降级为无吊销检查，必须装配期 fail-fast")
}

func TestNewBearerDeps_EmptySecretFailFast(t *testing.T) {
	require.Panics(t, func() { NewBearerDeps("", "", &fakeChecker{}) })
}

func TestBearerDeps_Required(t *testing.T) {
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	tok := mintToken(t, "user-required", jwtx.RoleSales)

	t.Run("合法 token 放行并写身份", func(t *testing.T) {
		var gotUID, gotRole string
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := serve(t, req, deps.Required, func(c *gin.Context) {
			gotUID = middleware.CtxUserID(c)
			gotRole = middleware.CtxUserRole(c)
			c.Status(http.StatusOK)
		})
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "user-required", gotUID)
		assert.Equal(t, jwtx.RoleSales, gotRole)
	})

	t.Run("缺头 401 标准 envelope", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		w := serve(t, req, deps.Required, func(c *gin.Context) { c.Status(http.StatusOK) })
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.JSONEq(t, `{"code":40100,"message":"authorization token required","trace_id":""}`, w.Body.String())
	})

	t.Run("非法 token 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer not-a-jwt")
		w := serve(t, req, deps.Required, func(c *gin.Context) { c.Status(http.StatusOK) })
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), `"code":40100`)
		assert.Contains(t, w.Body.String(), "invalid or expired token")
	})
}

func TestBearerDeps_Optional(t *testing.T) {
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})

	t.Run("无头匿名放行", func(t *testing.T) {
		var reached bool
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		w := serve(t, req, deps.Optional, func(c *gin.Context) {
			reached = true
			assert.Empty(t, middleware.CtxUserID(c))
			c.Status(http.StatusOK)
		})
		assert.Equal(t, http.StatusOK, w.Code)
		assert.True(t, reached)
	})

	t.Run("携带非法 token 仍 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer garbage")
		w := serve(t, req, deps.Optional, func(c *gin.Context) { c.Status(http.StatusOK) })
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("携带合法 token 写身份", func(t *testing.T) {
		tok := mintToken(t, "user-optional", jwtx.RoleCustomer)
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		var uid string
		w := serve(t, req, deps.Optional, func(c *gin.Context) {
			uid = middleware.CtxUserID(c)
			c.Status(http.StatusOK)
		})
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "user-optional", uid)
	})
}

func TestBearerDeps_PrevSecretRotation(t *testing.T) {
	deps := NewBearerDeps(testSecret, testPrevSecret, &fakeChecker{})
	prevTok, err := jwtx.GenerateAccessToken("user-prev", jwtx.RoleCustomer, 1, testPrevSecret)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+prevTok)
	w := serve(t, req, deps.Required, func(c *gin.Context) { c.Status(http.StatusOK) })
	assert.Equal(t, http.StatusOK, w.Code, "轮换期前驱密钥签发的 token 必须仍可验签")
}

func TestStripAndInjectIdentity(t *testing.T) {
	t.Run("匿名请求伪造头全部剥离", func(t *testing.T) {
		c, _ := testutil.QueryContext(t, http.MethodGet, "/x")
		c.Request.Header.Set("X-User-ID", "attacker")
		c.Request.Header.Set("X-User-Role", jwtx.RoleSeniorAdmin)
		c.Request.Header["x-user-region"] = []string{"9"}
		c.Request.Header["X-USER-Extra"] = []string{"1"}

		StripAndInjectIdentity(c)
		for k := range c.Request.Header {
			assert.False(t, strings.HasPrefix(strings.ToLower(k), "x-user-"), "残留伪造头 %s", k)
		}
		assert.Empty(t, c.Request.Header.Get("X-User-ID"))
		assert.Empty(t, c.Request.Header.Get("X-User-Role"))
	})

	t.Run("已验 claims 才注入", func(t *testing.T) {
		c, _ := testutil.QueryContext(t, http.MethodGet, "/x")
		c.Request.Header.Set("X-User-ID", "attacker")
		c.Set(middleware.CtxKeyUserID, "real-user")
		c.Set(middleware.CtxKeyRole, jwtx.RoleInspector)

		StripAndInjectIdentity(c)
		assert.Equal(t, "real-user", c.Request.Header.Get("X-User-ID"))
		assert.Equal(t, jwtx.RoleInspector, c.Request.Header.Get("X-User-Role"))
		assert.Len(t, c.Request.Header.Values("X-User-ID"), 1, "不得追加，必须覆盖为单值")
	})

	t.Run("注入头不得反读进认证上下文", func(t *testing.T) {
		c, _ := testutil.QueryContext(t, http.MethodGet, "/x")
		c.Request.Header.Set("X-User-ID", "attacker")
		c.Request.Header.Set("X-User-Role", jwtx.RoleAdmin)
		StripAndInjectIdentity(c)
		assert.Empty(t, middleware.CtxUserID(c))
		assert.Empty(t, middleware.CtxUserRole(c))
	})
}

func TestAuditBearer(t *testing.T) {
	tok := mintToken(t, "33333333-3333-4333-8333-333333333333", jwtx.RoleCustomer)
	t.Run("M4 本层 401 恰一条审计", testAuditBearerM4LocalReject)
	t.Run("M4 缺头 401 也审计", testAuditBearerM4MissingToken)
	t.Run("M7 公开路由携带非法 Bearer 同样审计", testAuditBearerM7InvalidToken)
	t.Run("M4 通过零审计", func(t *testing.T) { testAuditBearerM4Pass(t, tok) })
	t.Run("M7 匿名放行零审计", testAuditBearerM7Anonymous)
	t.Run("下游透传 401 不冒充本层拒绝", func(t *testing.T) { testAuditBearerDownstreamUnauthorized(t, tok) })
	t.Run("已验签通过后下游 abort 401 不冒充本层拒绝", func(t *testing.T) {
		testAuditBearerDownstreamAbortUnauthorized(t, tok)
	})
	t.Run("下游 403 不写 auth_failed", func(t *testing.T) { testAuditBearerDownstreamForbidden(t, tok) })
	t.Run("普通成功请求不产生任何审计", func(t *testing.T) { testAuditBearerSuccessNoAudit(t, tok) })
}

func testAuditBearerM4LocalReject(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer garbage")
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) { c.Status(http.StatusOK) })

	require.Equal(t, http.StatusUnauthorized, w.Code)
	entries := authFailures(obs)
	require.Len(t, entries, 1, "本层 401 只写一次审计")
	e := entries[0]
	assert.Equal(t, zap.WarnLevel, e.Level)
	assert.Equal(t, "rejected", testutil.AuditField(e, "result"))
	assert.Equal(t, "-", testutil.AuditField(e, "resource"))
	assert.Equal(t, "-", testutil.AuditField(e, "user_id"))
	assert.Equal(t, "401", testutil.AuditField(e, "http_status"))
	assert.NotEmpty(t, testutil.AuditField(e, "audit_id"))
}

func testAuditBearerM4MissingToken(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) { c.Status(http.StatusOK) })
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Len(t, authFailures(obs), 1)
}

func testAuditBearerM7InvalidToken(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer garbage")
	w := serve(t, req, AuditBearer(deps.Optional), func(c *gin.Context) { c.Status(http.StatusOK) })
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Len(t, authFailures(obs), 1)
}

func testAuditBearerM4Pass(t *testing.T, tok string) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) { c.Status(http.StatusOK) })
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, authFailures(obs))
}

func testAuditBearerM7Anonymous(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := serve(t, req, AuditBearer(deps.Optional), func(c *gin.Context) { c.Status(http.StatusOK) })
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, authFailures(obs))
}

func testAuditBearerDownstreamUnauthorized(t *testing.T, tok string) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	// 反代形态：原样透传下游状态，不 abort。
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) {
		c.Data(http.StatusUnauthorized, "application/json", []byte(`{"code":40100}`))
	})
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, authFailures(obs))
}

func testAuditBearerDownstreamAbortUnauthorized(t *testing.T, tok string) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 40100})
	})
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Empty(t, authFailures(obs))
}

func testAuditBearerDownstreamForbidden(t *testing.T, tok string) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"code": 40300})
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Empty(t, authFailures(obs))
}

func testAuditBearerSuccessNoAudit(t *testing.T, tok string) {
	obs := testutil.ObserverLogger(t)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	serve(t, req, AuditBearer(deps.Required), func(c *gin.Context) { c.Status(http.StatusOK) })
	assert.Empty(t, obs.FilterMessage("audit").All(), "SSR page-view 严禁写审计")
	assert.Empty(t, obs.FilterMessage("audit_failure").All())
}
