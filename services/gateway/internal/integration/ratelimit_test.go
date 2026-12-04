package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const rateLimitBody = `{"code":42900,"message":"too many requests, please try again later","trace_id":""}`

// TestRateLimit_IPIndependent 必测①：未认证请求以同一归一 IP 连发，按 burst 放行后 429。
func TestRateLimit_IPIndependent(t *testing.T) {
	opt := defaultOptions()
	opt.ipRPS, opt.ipBurst = 1, 2
	g := newTestGateway(t, opt)

	var ok, limited int
	var last *httptest.ResponseRecorder
	for range 5 {
		w := g.do(t, request(http.MethodGet, "/api/v1/products"))
		if w.Code == http.StatusTooManyRequests {
			limited++
		} else {
			ok++
		}
		last = w
	}
	assert.Equal(t, 2, ok)
	assert.Equal(t, 3, limited)
	require.NotNil(t, last)
	assert.Equal(t, "1", last.Header().Get("Retry-After"))
	assert.JSONEq(t, rateLimitBody, last.Body.String())
	assert.NotContains(t, last.Body.String(), "203.0.113")
	assert.NotContains(t, last.Body.String(), "role")

	entries := g.obs.FilterField(zap.String("action", "ratelimit_exceeded")).All()
	require.Len(t, entries, 3)
	for _, e := range entries {
		assert.Equal(t, "quota_exceeded", e.ContextMap()["result"])
		assert.Equal(t, "-", e.ContextMap()["resource"])
		assert.Equal(t, "-", e.ContextMap()["user_id"], "未认证取 -")
	}
}

// TestRateLimit_RoleIndependent 必测②：角色 burst=1，同 user 第二次 429，另一用户不受影响。
func TestRateLimit_RoleIndependent(t *testing.T) {
	opt := defaultOptions()
	opt.roleRPS = map[string]int{jwtx.RoleCustomer: 1}
	opt.roleBurst = map[string]int{jwtx.RoleCustomer: 1}
	g := newTestGateway(t, opt)

	tokA := token(t, "user-a", jwtx.RoleCustomer)
	tokB := token(t, "user-b", jwtx.RoleCustomer)

	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tokA))
	require.Equal(t, http.StatusOK, w.Code)
	w = g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tokA))
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.JSONEq(t, rateLimitBody, w.Body.String(), "角色 429 文案与 IP 完全相同")
	assert.Equal(t, "1", w.Header().Get("Retry-After"))

	w = g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tokB))
	assert.Equal(t, http.StatusOK, w.Code, "per-user 桶：另一用户不受影响")

	entries := g.obs.FilterField(zap.String("action", "ratelimit_exceeded")).All()
	require.Len(t, entries, 1)
	assert.Equal(t, "user-a", entries[0].ContextMap()["user_id"], "已认证取 UUID")
}

// TestRateLimit_JwtxFullChain 必测③：真实签发 token 驱动角色限流，不手设 CtxKeyRole。
func TestRateLimit_JwtxFullChain(t *testing.T) {
	opt := defaultOptions()
	opt.roleRPS = map[string]int{jwtx.RoleSales: 1}
	opt.roleBurst = map[string]int{jwtx.RoleSales: 1}
	g := newTestGateway(t, opt)

	tok := token(t, "sales-1", jwtx.RoleSales)
	require.Equal(t, http.StatusOK, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok)).Code)
	require.Equal(t, http.StatusTooManyRequests, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok)).Code)

	// 未配置的角色不受角色限流（GW3b：代码无角色默认）。
	inspector := token(t, "insp-1", jwtx.RoleInspector)
	for range 5 {
		require.Equal(t, http.StatusOK, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), inspector)).Code)
	}
}

// TestRateLimit_UnreadBoundary 必测④：轮询端点耗尽角色桶后仍 200，但 IP burst=1 时仍 429。
func TestRateLimit_UnreadBoundary(t *testing.T) {
	opt := defaultOptions()
	opt.roleRPS = map[string]int{jwtx.RoleCustomer: 1}
	opt.roleBurst = map[string]int{jwtx.RoleCustomer: 1}
	g := newTestGateway(t, opt)
	tok := token(t, "user-poll", jwtx.RoleCustomer)

	// 先耗尽角色桶。
	require.Equal(t, http.StatusOK, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok)).Code)
	require.Equal(t, http.StatusTooManyRequests, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok)).Code)

	for _, path := range []string{"/api/v1/notifications/unread-count", "/api/v1/conversations/unread-count"} {
		for range 5 {
			w := g.do(t, withBearer(request(http.MethodGet, path), tok))
			require.Equal(t, http.StatusOK, w.Code, "%s 必须豁免角色限流", path)
		}
	}
	// 普通 API 同样条件仍受角色限流。
	require.Equal(t, http.StatusTooManyRequests, g.do(t, withBearer(request(http.MethodGet, "/api/v1/orders"), tok)).Code)

	// IP burst=1 时轮询端点仍受 IP 限流。
	opt2 := defaultOptions()
	opt2.ipRPS, opt2.ipBurst = 1, 1
	g2 := newTestGateway(t, opt2)
	require.Equal(t, http.StatusOK, g2.do(t, withBearer(request(http.MethodGet, "/api/v1/notifications/unread-count"), tok)).Code)
	require.Equal(t, http.StatusTooManyRequests, g2.do(t, withBearer(request(http.MethodGet, "/api/v1/notifications/unread-count"), tok)).Code)
}

// TestExemptions_AndShutdownGate 必测⑤：豁免面高频不进桶；business 探针 404；关停门。
func TestExemptions_AndShutdownGate(t *testing.T) {
	opt := defaultOptions()
	opt.ipRPS, opt.ipBurst = 1, 1
	g := newTestGateway(t, opt)

	for range 30 {
		require.Equal(t, http.StatusOK, g.do(t, request(http.MethodGet, "/static/vendor/htmx.min.js")).Code)
		require.Equal(t, http.StatusOK, g.do(t, request(http.MethodGet, "/static/app/ws.js")).Code)
		require.Equal(t, http.StatusOK, g.do(t, request(http.MethodGet, "/metrics")).Code)
	}
	for i, p := range []string{"/health", "/ready"} {
		// 每个探针用独立源 IP：IP 桶在路由之前，burst=1 时同源第二次必 429。
		req := request(http.MethodGet, p)
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:5555", 77+i)
		require.Equal(t, http.StatusNotFound, g.do(t, req).Code, "business 端口禁止注册探针")
	}

	require.Equal(t, http.StatusOK, g.doAdmin(t, "/health").Code)
	require.Equal(t, http.StatusOK, g.doAdmin(t, "/ready").Code)
	g.shutdown.Store(true)
	w := g.doAdmin(t, "/ready")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, w.Body.String())
	require.Equal(t, http.StatusOK, g.doAdmin(t, "/health").Code)
}

// TestHTTPHardening_BodyLimit 必测⑰：已知长度与 chunked 的 >1MB 均 413 空 body、无审计。
func TestHTTPHardening_BodyLimit(t *testing.T) {
	g := newTestGateway(t, defaultOptions())
	obs := g.obs
	big := make([]byte, (1<<20)+1)
	for i := range big {
		big[i] = 'a'
	}

	t.Run("已知 Content-Length", func(t *testing.T) {
		req := request(http.MethodPost, "/api/v1/orders")
		req.Body = http.NoBody
		req.ContentLength = int64(len(big))
		w := g.do(t, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Empty(t, w.Body.String())
		assert.NotContains(t, w.Body.String(), "code")
	})

	t.Run("chunked", func(t *testing.T) {
		// chunked 需由反代实际读取 body 才触发计数上限，故走公开路由（受保护路由无 Bearer 会先 401）。
		req := request(http.MethodPost, "/api/v1/auth/login")
		req.Body = io.NopCloser(strings.NewReader(string(big)))
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
		w := g.do(t, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		assert.Empty(t, w.Body.String())
	})

	t.Run("1MB 边界内仍按原路由处理", func(t *testing.T) {
		req := request(http.MethodPost, "/api/v1/auth/login")
		req.Body = io.NopCloser(strings.NewReader(strings.Repeat("a", 1<<20)))
		req.ContentLength = 1 << 20
		w := g.do(t, req)
		assert.NotEqual(t, http.StatusRequestEntityTooLarge, w.Code)
	})

	assert.Empty(t, obs.FilterMessage("audit").All())
	assert.Empty(t, obs.FilterMessage("audit_failure").All())
}
