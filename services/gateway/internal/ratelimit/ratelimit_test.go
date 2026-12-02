package ratelimit

import (
	"context"
	"net/http"
	"net/http/httptest"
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

const (
	testUserID  = "55555555-5555-4555-8555-555555555555"
	testUserID2 = "66666666-6666-4666-8666-666666666666"
)

// identity 注入已验身份。组件 03 只测「双维度装配是否正确」，
// 真实 jwtx → M4 → 限流完整链归组件 10（GW3e）；此处用 M3 登记的 ctx key 常量，
// key 名变更会随常量传播，不会静默失效。
func identity(userID, role string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(middleware.CtxKeyUserID, userID)
		c.Set(middleware.CtxKeyRole, role)
		c.Next()
	}
}

func okHandler(c *gin.Context) { c.Status(http.StatusOK) }

// countCodes 对同一路由连发 n 个请求，统计 200 / 429，并回带最后一个响应。
func countCodes(t *testing.T, r *gin.Engine, n int, path, remoteAddr string, mutate func(*http.Request)) (ok, limited int, last *httptest.ResponseRecorder) {
	t.Helper()
	for range n {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = remoteAddr
		if mutate != nil {
			mutate(req)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		switch w.Code {
		case http.StatusOK:
			ok++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("意外状态码 %d: %s", w.Code, w.Body.String())
		}
		last = w
	}
	return ok, limited, last
}

func routerWith(handlers ...gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/orders", handlers...)
	return r
}

func mustPair(t *testing.T, ctx context.Context, opts Options) (gin.HandlerFunc, gin.HandlerFunc) {
	t.Helper()
	ipOnly, roleOnly, err := NewPair(ctx, opts)
	require.NoError(t, err)
	require.NotNil(t, ipOnly)
	require.NotNil(t, roleOnly)
	return ipOnly, roleOnly
}

// TestNewPair_IPOnlyIgnoresRole 证明第一个实例不读角色：即便该角色配额极高，
// 同 IP 仍按 IP 桶触顶。
func TestNewPair_IPOnlyIgnoresRole(t *testing.T) {
	testutil.ObserverLogger(t)
	ipOnly, _ := mustPair(t, context.Background(), Options{
		IPRPS: 1, IPBurst: 2,
		RoleRPS: map[string]int{jwtx.RoleAdmin: 1000},
	})
	r := routerWith(ipOnly, identity(testUserID, jwtx.RoleAdmin), okHandler)
	ok, limited, _ := countCodes(t, r, 5, "/api/v1/orders", "10.0.0.1:1111", nil)
	assert.Equal(t, 2, ok)
	assert.Equal(t, 3, limited, "ipOnly 不得因角色配额高而放宽 IP 桶")
}

// TestNewPair_RoleOnlyHasNoIPBucket 证明第二个实例不创建 IP 桶（方案 A：显式 WithIPLimit(0,0)）。
// 无身份请求角色维度必然跳过，若仍出现 429 即说明 IP 默认桶未被禁用。
func TestNewPair_RoleOnlyHasNoIPBucket(t *testing.T) {
	testutil.ObserverLogger(t)
	_, roleOnly := mustPair(t, context.Background(), Options{
		IPRPS: 1, IPBurst: 2,
		RoleRPS: map[string]int{jwtx.RoleCustomer: 1000},
	})

	t.Run("无身份同 IP 洪水不被 IP 桶拦", func(t *testing.T) {
		r := routerWith(roleOnly, okHandler)
		ok, limited, _ := countCodes(t, r, 60, "/api/v1/orders", "10.0.0.2:1111", nil)
		assert.Equal(t, 60, ok)
		assert.Zero(t, limited, "roleOnly 不得残留 M3 的 IP 默认 10/20")
	})

	t.Run("高角色配额同用户不被 IP 桶拦", func(t *testing.T) {
		r := routerWith(identity(testUserID, jwtx.RoleCustomer), roleOnly, okHandler)
		ok, limited, _ := countCodes(t, r, 60, "/api/v1/orders", "10.0.0.3:1111", nil)
		assert.Equal(t, 60, ok)
		assert.Zero(t, limited)
	})
}

// TestNewPair_RoleBucketIsPerUser 守住 M2：桶粒度 per-user（key=user_id），
// 不是同角色共享一桶。
func TestNewPair_RoleBucketIsPerUser(t *testing.T) {
	testutil.ObserverLogger(t)
	_, roleOnly := mustPair(t, context.Background(), Options{
		RoleRPS:   map[string]int{jwtx.RoleCustomer: 1},
		RoleBurst: map[string]int{jwtx.RoleCustomer: 2},
	})
	gin.SetMode(gin.TestMode)
	users := []string{testUserID, testUserID2, "u3", "u4", "u5"}
	// 逐请求切换身份：同一角色不同用户各自独立桶。
	r := gin.New()
	r.GET("/api/v1/orders", func(c *gin.Context) {
		c.Set(middleware.CtxKeyUserID, c.GetHeader("X-Test-User"))
		c.Set(middleware.CtxKeyRole, jwtx.RoleCustomer)
		c.Next()
	}, roleOnly, okHandler)

	for _, u := range users {
		ok, limited, _ := countCodes(t, r, 2, "/api/v1/orders", "10.0.0.4:1111", func(req *http.Request) {
			req.Header.Set("X-Test-User", u)
		})
		assert.Equal(t, 2, ok, "用户 %s 应独享 burst=2", u)
		assert.Zero(t, limited)
	}
	// 第一个用户的第三次请求触顶，证明桶确实按 user_id 分开而非全局共享。
	ok, limited, _ := countCodes(t, r, 1, "/api/v1/orders", "10.0.0.4:1111", func(req *http.Request) {
		req.Header.Set("X-Test-User", testUserID)
	})
	assert.Zero(t, ok)
	assert.Equal(t, 1, limited)
}

func TestNewPair_DimensionsIndependent(t *testing.T) {
	testutil.ObserverLogger(t)
	t.Run("IP 触顶而角色宽松", func(t *testing.T) {
		ipOnly, roleOnly := mustPair(t, context.Background(), Options{
			IPRPS: 1, IPBurst: 2,
			RoleRPS: map[string]int{jwtx.RoleCustomer: 1000},
		})
		r := routerWith(ipOnly, identity(testUserID, jwtx.RoleCustomer), roleOnly, okHandler)
		ok, limited, _ := countCodes(t, r, 5, "/api/v1/orders", "10.0.1.1:1111", nil)
		assert.Equal(t, 2, ok)
		assert.Equal(t, 3, limited)
	})

	t.Run("角色触顶而 IP 宽松", func(t *testing.T) {
		ipOnly, roleOnly := mustPair(t, context.Background(), Options{
			IPRPS: 1000, IPBurst: 2000,
			RoleRPS:   map[string]int{jwtx.RoleCustomer: 1},
			RoleBurst: map[string]int{jwtx.RoleCustomer: 2},
		})
		r := routerWith(ipOnly, identity(testUserID, jwtx.RoleCustomer), roleOnly, okHandler)
		ok, limited, _ := countCodes(t, r, 5, "/api/v1/orders", "10.0.1.2:1111", nil)
		assert.Equal(t, 2, ok)
		assert.Equal(t, 3, limited)
	})
}

func TestNewPair_429Contract(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	ipOnly, _ := mustPair(t, context.Background(), Options{IPRPS: 1, IPBurst: 2})
	r := routerWith(ipOnly, okHandler)
	_, limited, last := countCodes(t, r, 4, "/api/v1/orders", "10.0.2.1:1111", nil)
	require.Positive(t, limited)
	require.NotNil(t, last)

	assert.Equal(t, http.StatusTooManyRequests, last.Code)
	assert.Equal(t, "1", last.Header().Get("Retry-After"))
	assert.JSONEq(t, `{"code":42900,"message":"too many requests, please try again later","trace_id":""}`, last.Body.String())
	body := last.Body.String()
	assert.NotContains(t, body, "10.0.2.1", "429 body 不得泄露 IP")
	assert.NotContains(t, body, "ip:", "429 body 不得泄露桶键")
	assert.NotContains(t, body, jwtx.RoleCustomer, "429 body 不得泄露角色")

	entries := obs.FilterMessage("audit_failure").
		FilterField(zap.String("action", "ratelimit_exceeded")).All()
	require.Len(t, entries, limited, "每次触顶恰一条审计")
	for _, e := range entries {
		assert.Equal(t, zap.WarnLevel, e.Level)
		assert.Equal(t, "quota_exceeded", auditField(e, "result"))
		assert.Equal(t, "-", auditField(e, "resource"))
		assert.Equal(t, "-", auditField(e, "user_id"), "未认证取 -")
	}
}

func TestNewPair_429AuditAuthenticated(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	_, roleOnly := mustPair(t, context.Background(), Options{
		RoleRPS:   map[string]int{jwtx.RoleCustomer: 1},
		RoleBurst: map[string]int{jwtx.RoleCustomer: 2},
	})
	r := routerWith(identity(testUserID, jwtx.RoleCustomer), roleOnly, okHandler)
	_, limited, last := countCodes(t, r, 4, "/api/v1/orders", "10.0.2.2:1111", nil)
	require.Positive(t, limited)
	assert.NotContains(t, last.Body.String(), testUserID, "429 body 不得泄露 user_id")

	entries := obs.FilterMessage("audit_failure").
		FilterField(zap.String("action", "ratelimit_exceeded")).All()
	require.Len(t, entries, limited)
	for _, e := range entries {
		assert.Equal(t, testUserID, auditField(e, "user_id"), "已认证取 UUID")
		assert.Equal(t, "-", auditField(e, "resource"))
	}
}

func TestNewPair_UnconfiguredRoleUnlimited(t *testing.T) {
	testutil.ObserverLogger(t)
	_, roleOnly := mustPair(t, context.Background(), Options{
		RoleRPS:   map[string]int{jwtx.RoleCustomer: 1},
		RoleBurst: map[string]int{jwtx.RoleCustomer: 2},
	})
	r := routerWith(identity(testUserID, jwtx.RoleSales), roleOnly, okHandler)
	ok, limited, _ := countCodes(t, r, 30, "/api/v1/orders", "10.0.2.3:1111", nil)
	assert.Equal(t, 30, ok, "GW3b：未注入 env 的角色不限流，代码无角色默认值")
	assert.Zero(t, limited)
}

func TestNewPair_CanceledContext(t *testing.T) {
	testutil.ObserverLogger(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ipOnly, roleOnly := mustPair(t, ctx, Options{
		IPRPS: 1, IPBurst: 2,
		RoleRPS: map[string]int{jwtx.RoleCustomer: 1000},
	})
	require.NotNil(t, roleOnly)
	r := routerWith(ipOnly, identity(testUserID, jwtx.RoleCustomer), okHandler)
	ok, limited, _ := countCodes(t, r, 5, "/api/v1/orders", "10.0.3.1:1111", nil)
	assert.Equal(t, 2, ok, "ctx 已取消不影响限流本身生效（M3 ③）")
	assert.Equal(t, 3, limited)
}

func TestNewPair_NilContext(t *testing.T) {
	ipOnly, roleOnly, err := NewPair(nil, Options{IPRPS: 10, IPBurst: 20}) //nolint:staticcheck // 故意传 nil 验证 fail-fast
	require.Error(t, err)
	assert.Nil(t, ipOnly)
	assert.Nil(t, roleOnly)
}

func TestNewPair_InvalidOptions(t *testing.T) {
	ipOnly, roleOnly, err := NewPair(context.Background(), Options{IPRPS: -1, IPBurst: 20})
	require.Error(t, err)
	assert.Nil(t, ipOnly)
	assert.Nil(t, roleOnly)
}

func TestIsPollingPath(t *testing.T) {
	tests := []struct {
		method, path string
		want         bool
	}{
		{http.MethodGet, "/api/v1/notifications/unread-count", true},
		{http.MethodGet, "/api/v1/conversations/unread-count", true},
		{http.MethodPost, "/api/v1/notifications/unread-count", false},
		{http.MethodGet, "/api/v1/notifications/unread-count/", false},
		{http.MethodGet, "/api/v1/notifications/unread-count/extra", false},
		{http.MethodGet, "/api/v1/notifications", false},
		{http.MethodGet, "/api/v1/conversations", false},
		{http.MethodGet, "/api/v1/orders", false},
		{http.MethodGet, "/api/v1/notifications/unread-count?x=1", false},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			assert.Equal(t, tt.want, IsPollingPath(tt.method, tt.path))
		})
	}
}

// TestRegisterPollingGroup_ExemptsRoleOnly 守住 GW3c / FE4：两个轮询端点独立 Group、
// 豁免角色限流（IP 限流与认证照常），普通业务 API 仍受角色限制。
func TestRegisterPollingGroup_ExemptsRoleOnly(t *testing.T) {
	testutil.ObserverLogger(t)
	ipOnly, roleOnly := mustPair(t, context.Background(), Options{
		IPRPS: 1000, IPBurst: 2000,
		RoleRPS:   map[string]int{jwtx.RoleCustomer: 1},
		RoleBurst: map[string]int{jwtx.RoleCustomer: 2},
	})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	outer := []gin.HandlerFunc{ipOnly, identity(testUserID, jwtx.RoleCustomer)}
	// 业务 API：外层链 + roleOnly
	r.GET("/api/v1/orders", append(append([]gin.HandlerFunc{}, outer...), roleOnly, okHandler)...)
	// 轮询组：同一外层链，不挂 roleOnly
	RegisterPollingGroup(r, outer, okHandler)

	ok, limited, _ := countCodes(t, r, 6, "/api/v1/orders", "10.0.4.1:1111", nil)
	assert.Equal(t, 2, ok)
	assert.Equal(t, 4, limited, "普通 API 仍受角色限流")

	for _, path := range PollingPaths {
		ok, limited, _ := countCodes(t, r, 20, path, "10.0.4.1:1111", nil)
		assert.Equal(t, 20, ok, "%s 必须豁免角色限流", path)
		assert.Zero(t, limited)
	}
}

func TestRegisterPollingGroup_MethodAndPathExact(t *testing.T) {
	testutil.ObserverLogger(t)
	ipOnly, _ := mustPair(t, context.Background(), Options{IPRPS: 1000, IPBurst: 2000})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterPollingGroup(r, []gin.HandlerFunc{ipOnly}, okHandler)

	for _, path := range PollingPaths {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "POST %s 不得被注册", path)
	}
	for _, path := range []string{"/api/v1/notifications", "/api/v1/conversations", "/api/v1/notifications/unread-count/extra"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusNotFound, w.Code, "GET %s 不得被误豁免", path)
	}
}

// auditField 取审计字段的字符串值。
func auditField(e observer.LoggedEntry, key string) string {
	for _, f := range e.Context {
		if f.Key == key {
			return f.String
		}
	}
	return ""
}
// TestNewPair_ConfiguredIPQuotaIsEffective 是 IM100 的回归守卫：
// M3 未配置 IP 时落到固定默认 10/20，若 roleOnly 不显式禁用，串联后的有效 IP 配额
// 会被静默钉回 10，使 RATELIMIT_IP_RPS=50 失效。本用例锁住「配置值真实生效」。
func TestNewPair_ConfiguredIPQuotaIsEffective(t *testing.T) {
	testutil.ObserverLogger(t)
	ipOnly, roleOnly := mustPair(t, context.Background(), Options{
		IPRPS: 50, IPBurst: 100,
		RoleRPS: map[string]int{jwtx.RoleCustomer: 100},
	})
	r := routerWith(ipOnly, roleOnly, okHandler)
	ok, limited, _ := countCodes(t, r, 120, "/api/v1/orders", "10.0.5.1:1111", nil)
	assert.Equal(t, 100, ok, "有效 IP 配额必须等于配置的 burst=100，而非 M3 默认 20")
	assert.Equal(t, 20, limited)
}
