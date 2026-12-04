package auditlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestHandler_NonSeniorAdminNeverTouchesES(t *testing.T) {
	for _, role := range []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleCustomer, jwtx.RoleSupplier, ""} {
		t.Run("role_"+role, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
			h := NewHandler(NewService(es), 5*time.Second)
			c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs")
			c.Set(middleware.CtxKeyUserID, "u1")
			c.Set(middleware.CtxKeyRole, role)

			h.Query(c, PageModeJSON)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, w.Body.String(), `"code":40300`)
			assert.Empty(t, es.recorded(), "非 SA 不得触 ES")
			assert.Empty(t, obs.FilterField(zap.String("action", "audit_query")).All())
			entries := obs.FilterField(zap.String("action", "auth_failed")).All()
			require.Len(t, entries, 1)
			assert.Equal(t, "rejected", testutil.AuditField(entries[0], "result"))
			assert.Equal(t, "403", testutil.AuditField(entries[0], "http_status"))
		})
	}
}

func TestHandler_SeniorAdminJSON(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20")
	c.Set(middleware.CtxKeyUserID, "u1")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)

	h.Query(c, PageModeJSON)
	require.Equal(t, http.StatusOK, w.Code)
	var page Page
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	assert.Equal(t, int64(2), page.Total)
	assert.Len(t, es.recorded(), 1)
	assert.True(t, es.recorded()[0].deadline, "Handler 必须以 UPSTREAM_TIMEOUT 派生 deadline")
	assert.Len(t, obs.FilterField(zap.String("action", "audit_query")).All(), 1)
}

func TestHandler_HTMLModesHandOffLocally(t *testing.T) {
	for _, mode := range []PageMode{PageModeFull, PageModePartial} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			testutil.ObserverLogger(t)
			es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
			h := NewHandler(NewService(es), 5*time.Second)
			gin.SetMode(gin.TestMode)
			r := gin.New()
			var handedOff, gotPage bool
			var total int64
			r.GET("/api/v1/admin/audit-logs",
				func(c *gin.Context) { c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin); c.Next() },
				func(c *gin.Context) { h.Query(c, mode) },
				func(c *gin.Context) {
					handedOff = true
					page, ok := CtxPage(c)
					gotPage = ok
					total = page.Total
					c.Status(http.StatusOK)
				})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs", nil))
			assert.True(t, handedOff, "HTML 模式必须交本地渲染器")
			assert.True(t, gotPage, "Page 必须经上下文交出")
			assert.Equal(t, int64(2), total)
			assert.Empty(t, w.Body.String(), "Handler 自身不写 HTML")
		})
	}
}

func TestHandler_InvalidQueryIs400BeforeES(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs?page_size=101")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)
	h.Query(c, PageModeJSON)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40001`)
	assert.Empty(t, es.recorded())
}

func TestHandler_ESFailureIs503Envelope(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{err: errors.New("es down")}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)
	h.Query(c, PageModeJSON)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"code":50300,"message":"service unavailable","trace_id":""}`, w.Body.String())
}
