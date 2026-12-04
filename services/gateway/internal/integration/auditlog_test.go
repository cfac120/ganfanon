package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestAuditQueryAndRole 必测⑬：非 SA 403 且零 ES 调用；SA 成功验时间/分页/精确 resource/七字段；ES 失败 50300。
func TestAuditQueryAndRole(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	g.es.set(http.StatusOK, `{"hits":{"total":{"value":1},"hits":[{"_source":{"ts":1767225600123,"service":"order-svc","user_id":"u1","action":"create_order","resource":"order:1","result":"success","trace_id":"tr1","audit_id":"a1","secret":"leak"}}]}}`)

	for _, role := range []string{jwtx.RoleCustomer, jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleSupplier} {
		w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/admin/audit-logs"), token(t, "u-"+role, role)))
		require.Equal(t, http.StatusForbidden, w.Code, role)
		assert.Contains(t, w.Body.String(), `"code":40300`)
	}
	assert.Zero(t, g.es.callCount(), "非 SA 不得触 ES")

	sa := token(t, "sa-1", jwtx.RoleSeniorAdmin)
	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/admin/audit-logs?resource=order:1&page=2&page_size=50"), sa))
	require.Equal(t, http.StatusOK, w.Code)
	body := jsonBody(t, w.Body.Bytes())
	assert.Equal(t, float64(1), body["total"])
	assert.Equal(t, float64(2), body["page"])
	assert.Equal(t, float64(50), body["page_size"])
	items, ok := body["items"].([]any)
	require.True(t, ok)
	require.Len(t, items, 1)
	item := items[0].(map[string]any)
	assert.Len(t, item, 7, "AD67 恰七字段")
	assert.Equal(t, "2026-01-01T00:00:00.123Z", item["timestamp"])
	assert.NotContains(t, item, "audit_id")
	assert.NotContains(t, item, "secret")
	require.Len(t, g.es.recordedBodies(), 1)
	assert.Contains(t, string(g.es.recordedBodies()[0]), `"term":{"resource":"order:1"}`)
	assert.Contains(t, string(g.es.recordedBodies()[0]), `"from":50`)

	// ES 失败 → 50300。
	g.es.set(http.StatusServiceUnavailable, `{"error":"down"}`)
	w = g.do(t, withBearer(request(http.MethodGet, "/api/v1/admin/audit-logs"), sa))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"code":50300,"message":"service unavailable","trace_id":""}`, w.Body.String())

	// HTML 与 partial 表示。
	req := withBearer(request(http.MethodGet, "/api/v1/admin/audit-logs"), sa)
	req.Header.Set("Accept", "text/html")
	g.es.set(http.StatusOK, `{"hits":{"total":{"value":0},"hits":[]}}`)
	w = g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="audit-list"`)
	assert.Contains(t, w.Body.String(), "<!DOCTYPE html>")

	req = withBearer(request(http.MethodGet, "/api/v1/admin/audit-logs"), sa)
	req.Header.Set("HX-Request", "true")
	w = g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="audit-list"`)
	assert.NotContains(t, w.Body.String(), "<!DOCTYPE html>")
}

const corsTestOrigin = "https://app.example.com"

func newCORSGateway(t *testing.T) *gateway {
	t.Helper()
	opt := defaultOptions()
	opt.cors = []string{corsTestOrigin}
	opt.ipRPS, opt.ipBurst = 1, 1
	return newTestGateway(t, opt)
}

func TestCORS_PreflightAfterIPBeforeAuth(t *testing.T) {
	g := newCORSGateway(t)
	req := request(http.MethodOptions, "/api/v1/orders")
	req.Header.Set("Origin", corsTestOrigin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.RemoteAddr = "198.51.100.10:1"
	w := g.do(t, req)
	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String())
	assert.Equal(t, corsTestOrigin, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestCORS_RateLimit429CarriesOrigin(t *testing.T) {
	g := newCORSGateway(t)
	for i := range 3 {
		req := request(http.MethodGet, "/api/v1/products")
		req.Header.Set("Origin", corsTestOrigin)
		req.RemoteAddr = "198.51.100.11:1"
		w := g.do(t, req)
		if i > 0 {
			require.Equal(t, http.StatusTooManyRequests, w.Code)
			assert.Equal(t, corsTestOrigin, w.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

func TestCORS_HTMLResponseHasNoCORSButSecurityHeaders(t *testing.T) {
	g := newCORSGateway(t)
	req := request(http.MethodGet, "/api/v1/products")
	req.Header.Set("Origin", corsTestOrigin)
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "198.51.100.12:1"
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	assertSecurityHeaders(t, w)
}

func TestSecurityHeaders_LoginPlaceholder(t *testing.T) {
	g := newCORSGateway(t)
	req := request(http.MethodGet, "/api/v1/orders")
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "198.51.100.13:1"
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="login-required"`)
	assertSecurityHeaders(t, w)
}

func TestAPIDocs_Disabled(t *testing.T) {
	g := newCORSGateway(t)
	for i, p := range []string{"/api/docs", "/api/docs/openapi.json"} {
		req := request(http.MethodGet, p)
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:1", 14+i)
		assert.Equal(t, http.StatusNotFound, g.do(t, req).Code, p)
	}
}

func TestAPIDocs_Enabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "openapi.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"openapi":"3.1.0","paths":{"/api/v1/products":{"get":{"responses":{"200":{"description":"ok"}}}}}}`), 0o600))
	opt := defaultOptions()
	opt.docsEnabled, opt.openapiPath = true, path
	g := newTestGateway(t, opt)

	req := request(http.MethodGet, "/api/docs")
	req.RemoteAddr = "198.51.100.15:1"
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assertSecurityHeaders(t, w)
	for _, forbidden := range []string{"petstore", "https://", "http://", "cdn."} {
		assert.NotContains(t, w.Body.String(), forbidden)
	}
	for _, asset := range []string{"swagger-ui.css", "swagger-ui-bundle.js", "swagger-ui-standalone-preset.js"} {
		assert.Contains(t, w.Body.String(), "/static/vendor/"+asset)
		r := request(http.MethodGet, "/static/vendor/"+asset)
		r.RemoteAddr = "198.51.100.16:1"
		require.Equal(t, http.StatusOK, g.do(t, r).Code, asset)
	}
	r := request(http.MethodGet, "/api/docs/openapi.json")
	r.RemoteAddr = "198.51.100.17:1"
	w = g.do(t, r)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "3.1.0", jsonBody(t, w.Body.Bytes())["openapi"])
}

func assertSecurityHeaders(t *testing.T, w interface{ Header() http.Header }) {
	t.Helper()
	h := w.Header()
	csp := h.Get("Content-Security-Policy")
	assert.NotEmpty(t, csp)
	for _, directive := range []string{"default-src 'self'", "script-src 'self' 'unsafe-inline'",
		"style-src 'self' 'unsafe-inline'", "img-src", "media-src", "connect-src",
		"frame-ancestors 'none'", "base-uri 'self'"} {
		assert.Contains(t, csp, directive)
	}
	assert.NotContains(t, csp, "'unsafe-eval'")
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", h.Get("X-Frame-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", h.Get("Referrer-Policy"))
	assert.Empty(t, h.Get("Strict-Transport-Security"))
}

// TestProtectedRoute_NoIdentityIs401 守住 GW9 / DoD 8：受保护路由无 token 无 cookie 时，
// JSON 与 HTMX 均得 401 标准信封（不是角色 403），且恰一条 auth_failed。
func TestProtectedRoute_NoIdentityIs401(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	for _, path := range []string{"/api/v1/dashboard", "/api/v1/admin/audit-logs", "/supplier"} {
		for _, hx := range []string{"", "true"} {
			req := request(http.MethodGet, path)
			if hx != "" {
				req.Header.Set("HX-Request", hx)
			}
			req.RemoteAddr = "198.51.100.200:1"
			w := g.do(t, req)
			require.Equal(t, http.StatusUnauthorized, w.Code, "%s hx=%q", path, hx)
			assert.Contains(t, w.Body.String(), `"code":40100`)
			assert.Contains(t, w.Body.String(), "authorization token required")
		}
	}
	entries := g.obs.FilterField(zap.String("action", "auth_failed")).All()
	require.Len(t, entries, 6, "每次本层 401 恰一条审计")
	for _, e := range entries {
		assert.Equal(t, int64(401), e.ContextMap()["http_status"])
		assert.Equal(t, "-", e.ContextMap()["resource"])
	}
	// 完整导航 HTML 仍是登录占位、不跳转、零取数。
	req := request(http.MethodGet, "/api/v1/dashboard")
	req.Header.Set("Accept", "text/html")
	req.RemoteAddr = "198.51.100.201:1"
	w := g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-testid="login-required"`)
}
