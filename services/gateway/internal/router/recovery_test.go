package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecovery_RepanicsErrAbortHandlerWithoutLoggingCookie(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Recovery())
	r.GET("/abort", func(_ *gin.Context) {
		panic(http.ErrAbortHandler)
	})

	req := httptest.NewRequest(http.MethodGet, "/abort", nil)
	req.Header.Set("Cookie", "ssr_session=secret-jwt-payload.sig")
	req.Header.Set("Authorization", "Bearer secret-bearer-token")
	w := httptest.NewRecorder()

	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		r.ServeHTTP(w, req)
	}, "http.ErrAbortHandler 必须透传给 net/http.Server 强制断连")
	assert.Empty(t, obs.All(), "ErrAbortHandler 不应额外写 panic 日志或 dump 请求头")
}

// TestFullNavigationRoleErrors_FlushDuringCaptureKeeps403 复现 GR100：
// ReverseProxy 对 chunked / SSE 响应会经 http.NewResponseController(dst).Flush()
// 触发 Flush；捕获 403 期间该调用不得触达底层 writer，否则 gin 以默认 200
// 提交响应头，回放的 403 被丢弃。
func TestFullNavigationRoleErrors_FlushDuringCaptureKeeps403(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/products", FullNavigationRoleErrors(func(c *gin.Context) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"code": 40300})
		c.Writer.Flush()
		c.Writer.WriteHeaderNow()
	}, nil))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code, "捕获期间 Flush 不得提前提交 200")
	assert.Contains(t, w.Body.String(), `"code":40300`)
}

func TestRecovery_LogsStructuredErrorWithoutHeadersAndReturns500Envelope(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Recovery())
	r.GET("/boom", func(_ *gin.Context) {
		panic("unexpected failure")
	})

	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.Header.Set("Cookie", "ssr_session=secret-jwt-payload.sig")
	req.Header.Set("Authorization", "Bearer secret-bearer-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.JSONEq(t, `{"code":50000,"message":"internal error","trace_id":""}`, w.Body.String())

	entries := obs.FilterMessage("gateway: panic recovered").All()
	require.Len(t, entries, 1)
	for _, f := range entries[0].Context {
		assert.NotContains(t, f.String, "secret-jwt-payload")
		assert.NotContains(t, f.String, "secret-bearer-token")
		assert.NotContains(t, f.String, "ssr_session")
	}
}

func TestFullNavigationRoleErrors_RenderFailureFallsBackToJSONWithLog(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	gin.SetMode(gin.TestMode)
	gate, markPassed := auth.AuditRoles(jwtx.RoleSeniorAdmin)
	r := gin.New()
	r.GET("/api/v1/admin/employees", func(c *gin.Context) {
		c.Set(middleware.CtxKeyUserID, "u1")
		c.Set(middleware.CtxKeyRole, jwtx.RoleCustomer)
		c.Next()
	}, FullNavigationRoleErrors(func(c *gin.Context) {
		gate(c)
		if !c.IsAborted() {
			markPassed(c)
		}
	}, nil))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/employees", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`, "模板渲染失败时回退捕获的 403 JSON，不输出空体")
	assert.Len(t, obs.FilterMessage("router: render 403 error page failed, falling back to JSON").All(), 1)
}
