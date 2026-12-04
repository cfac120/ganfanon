package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleRequest 构造一枚已认证请求：token 由真实 jwtx 签发，身份仍由真实 M4 写入，
// 不手设 CtxKeyRole 绕过验签。
func roleRequest(t *testing.T, role string) *http.Request {
	t.Helper()
	tok := mintToken(t, "44444444-4444-4444-8444-444444444444", role)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	return req
}

func TestAuditRoles_Allowed(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gate, markPassed := AuditRoles(jwtx.RoleSales, jwtx.RoleInspector)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	var reached, marked bool
	req := roleRequest(t, jwtx.RoleSales)

	w := serve(t, req, deps.Required, gate, markPassed, func(c *gin.Context) {
		reached = true
		marked = roleGatePassed(c)
		assert.False(t, RoleRejected(c))
		c.Status(http.StatusOK)
	})
	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, reached)
	assert.True(t, marked, "markPassed 必须在 gate 放行后设置通过标记")
	assert.Empty(t, authFailures(obs))
}

func TestAuditRoles_Rejected(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gate, markPassed := AuditRoles(jwtx.RoleSales)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	var reached, marked, rejected bool
	req := roleRequest(t, jwtx.RoleCustomer)

	// 外层观察者在 c.Next() 返回后读标记：gate 拒绝会中止后续 handler，
	// 但已执行的前置中间件仍能在返回路径上读到本层拒绝标记（cmd 完整导航适配同款形态）。
	w := serve(t, req, deps.Required,
		func(c *gin.Context) {
			c.Next()
			rejected = RoleRejected(c)
			marked = roleGatePassed(c)
		},
		gate, markPassed,
		func(c *gin.Context) { reached = true; c.Status(http.StatusOK) },
	)
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)
	assert.False(t, reached, "gate 拒绝后不得进入业务 handler")
	assert.False(t, marked, "markPassed 只在放行后执行")
	assert.True(t, rejected, "RoleRejected 必须识别本层 M5 拒绝")

	entries := authFailures(obs)
	require.Len(t, entries, 1, "本层 403 只写一次审计")
	e := entries[0]
	assert.Equal(t, "rejected", testutil.AuditField(e, "result"))
	assert.Equal(t, "-", testutil.AuditField(e, "resource"))
	assert.Equal(t, "44444444-4444-4444-8444-444444444444", testutil.AuditField(e, "user_id"))
	assert.Equal(t, "403", testutil.AuditField(e, "http_status"))
}

func TestAuditRoles_AdminImpliesSeniorAdmin(t *testing.T) {
	gate, markPassed := AuditRoles(jwtx.RoleAdmin)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := roleRequest(t, jwtx.RoleSeniorAdmin)
	var reached bool
	w := serve(t, req, deps.Required, gate, markPassed, func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	})
	require.Equal(t, http.StatusOK, w.Code, "admin 必须隐含放行 senior_admin（复用 M5，不另写角色表）")
	assert.True(t, reached)
}

func TestAuditRoles_DownstreamForbiddenNotImpersonated(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gate, markPassed := AuditRoles(jwtx.RoleSales)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := roleRequest(t, jwtx.RoleSales)

	var rejected bool
	w := serve(t, req, deps.Required, gate, markPassed, func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"code": 40300, "message": "resource not owned"})
		rejected = RoleRejected(c)
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, rejected, "下游/业务 handler 的 403 不得被标成本层角色拒绝")
	assert.Empty(t, authFailures(obs), "下游 403 不得写本层 auth_failed")
}

func TestAuditRoles_DownstreamPassthroughForbidden(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gate, markPassed := AuditRoles(jwtx.RoleSales)
	deps := NewBearerDeps(testSecret, "", &fakeChecker{})
	req := roleRequest(t, jwtx.RoleSales)

	w := serve(t, req, deps.Required, gate, markPassed, func(c *gin.Context) {
		c.Data(http.StatusForbidden, "application/json", []byte(`{"code":40300}`))
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Empty(t, authFailures(obs))
}

func TestRoleRejected_DefaultFalse(t *testing.T) {
	c, _ := testutil.QueryContext(t, http.MethodGet, "/x")
	c.Set("role", jwtx.RoleCustomer)
	assert.False(t, RoleRejected(c))
	assert.False(t, roleGatePassed(c))
}
