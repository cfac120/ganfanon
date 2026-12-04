package proxy

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveRoute_StaticSegmentsWinOverPlaceholders(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		path        string
		wantPattern string
		wantTarget  string
		wantRoles   []string
	}{
		{
			name: "员工选项不被 employees/{id} 抢占", method: http.MethodGet,
			path: "/api/v1/admin/employees/options", wantPattern: "/api/v1/admin/employees/options",
			wantTarget: "user-svc", wantRoles: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin},
		},
		{
			name: "员工详情仍命中 {id}", method: http.MethodGet,
			path: "/api/v1/admin/employees/abc", wantPattern: "/api/v1/admin/employees/{id}",
			wantTarget: "user-svc", wantRoles: []string{jwtx.RoleSeniorAdmin},
		},
		{
			name: "我的历史报价不被 sourcing/{id} 抢占", method: http.MethodGet,
			path: "/api/v1/sourcing/bids", wantPattern: "/api/v1/sourcing/bids",
			wantTarget: "sourcing-svc", wantRoles: []string{jwtx.RoleSupplier},
		},
		{
			name: "寻源详情仍命中 {id}", method: http.MethodGet,
			path: "/api/v1/sourcing/abc", wantPattern: "/api/v1/sourcing/{id}",
			wantTarget: "sourcing-svc",
			wantRoles:  []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleSales, jwtx.RoleSupplier},
		},
		{
			name: "manual 名录不被 sourcing/{id} 抢占", method: http.MethodGet,
			path: "/api/v1/sourcing/suppliers", wantPattern: "/api/v1/sourcing/suppliers",
			wantTarget: "sourcing-svc", wantRoles: []string{jwtx.RoleSeniorAdmin},
		},
		{
			name: "名录统计不被 suppliers 或 {id} 抢占", method: http.MethodGet,
			path: "/api/v1/sourcing/suppliers/stats", wantPattern: "/api/v1/sourcing/suppliers/stats",
			wantTarget: "sourcing-svc", wantRoles: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin},
		},
		{
			name: "提交报价仍命中 {id}/bids", method: http.MethodPost,
			path: "/api/v1/sourcing/abc/bids", wantPattern: "/api/v1/sourcing/{id}/bids",
			wantTarget: "sourcing-svc", wantRoles: []string{jwtx.RoleSupplier},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, ok := ResolveRoute(tt.method, tt.path)
			require.True(t, ok, "未命中路由")
			assert.Equal(t, tt.wantPattern, r.Pattern)
			assert.Equal(t, tt.wantTarget, r.Target)
			assert.Equal(t, tt.wantRoles, r.Roles)
			assert.True(t, r.RequireAuth)
		})
	}
}

func TestResolveRoute_DeadLetterDisambiguation(t *testing.T) {
	for _, svc := range deadLetterServices {
		t.Run("GET_"+svc, func(t *testing.T) {
			r, ok := ResolveRoute(http.MethodGet, "/api/v1/admin/ops/"+svc+"/dead-letters")
			require.True(t, ok)
			assert.Equal(t, svc, r.Target)
			assert.Equal(t, []string{jwtx.RoleSeniorAdmin}, r.Roles)
			assert.False(t, r.Page, "死信列表不是页面表路径，角色不符由下游判定")
		})
		t.Run("POST_replay_"+svc, func(t *testing.T) {
			r, ok := ResolveRoute(http.MethodPost, "/api/v1/admin/ops/"+svc+"/dead-letters/evt-1/replay")
			require.True(t, ok)
			assert.Equal(t, svc, r.Target)
			assert.Equal(t, []string{jwtx.RoleSeniorAdmin}, r.Roles)
		})
	}

	t.Run("非法 service 命中但目标为空", func(t *testing.T) {
		for _, svc := range []string{"ca-svc", "payment-svc", "gateway", "", "order-svc%2F"} {
			r, ok := ResolveRoute(http.MethodGet, "/api/v1/admin/ops/"+svc+"/dead-letters")
			require.True(t, ok, "dead-letters 形态须命中以便回 400 而非 404")
			assert.Empty(t, r.Target, "非法 {service} 不得推断归属")

			r2, ok2 := ResolveRoute(http.MethodPost, "/api/v1/admin/ops/"+svc+"/dead-letters/evt-1/replay")
			require.True(t, ok2, "dead-letters replay 形态须命中以便回 400 而非 404")
			assert.Empty(t, r2.Target)
		}
		// 方法与路径段数不配对必须未命中（404），不得误判为 dead-letters 400。
		for _, bad := range []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/admin/ops/ca-svc/dead-letters"},
			{http.MethodPost, "/api/v1/admin/ops/ca-svc/dead-letters"},
			{http.MethodGet, "/api/v1/admin/ops/ca-svc/dead-letters/evt-1/replay"},
		} {
			_, ok := ResolveRoute(bad.method, bad.path)
			assert.False(t, ok, "%s %s 不得命中 dead-letters", bad.method, bad.path)
		}
	})

	t.Run("order-only ops 前缀归 order-svc", func(t *testing.T) {
		ops := []struct {
			method, path, pattern string
		}{
			{http.MethodGet, "/api/v1/admin/ops/saga-compensations", "/api/v1/admin/ops/saga-compensations"},
			{http.MethodPost, "/api/v1/admin/ops/saga-compensations/x/replay", "/api/v1/admin/ops/saga-compensations/{id}/replay"},
			{http.MethodGet, "/api/v1/admin/ops/payment-reopen-exhausted", "/api/v1/admin/ops/payment-reopen-exhausted"},
			{http.MethodGet, "/api/v1/admin/ops/stuck-orders", "/api/v1/admin/ops/stuck-orders"},
			{http.MethodPost, "/api/v1/admin/ops/stuck-orders/x/finish", "/api/v1/admin/ops/stuck-orders/{id}/finish"},
		}
		for _, o := range ops {
			r, ok := ResolveRoute(o.method, o.path)
			require.True(t, ok, o.path)
			assert.Equal(t, o.pattern, r.Pattern)
			assert.Equal(t, "order-svc", r.Target)
			assert.Equal(t, []string{jwtx.RoleSeniorAdmin}, r.Roles)
		}
	})
}

func TestResolveRoute_RoleClasses(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		wantAuth   bool
		wantRoles  []string
		wantTarget string
	}{
		{name: "公开产品列表", method: http.MethodGet, path: "/api/v1/products",
			wantAuth: false, wantRoles: nil, wantTarget: "product-svc"},
		{name: "公开注册", method: http.MethodPost, path: "/api/v1/auth/register",
			wantAuth: false, wantRoles: nil, wantTarget: "user-svc"},
		{name: "登录态订单列表", method: http.MethodGet, path: "/api/v1/orders",
			wantAuth: true, wantRoles: nil, wantTarget: "order-svc"},
		{name: "登录态 users/me", method: http.MethodGet, path: "/api/v1/users/me",
			wantAuth: true, wantRoles: nil, wantTarget: "user-svc"},
		{name: "客户下单", method: http.MethodPost, path: "/api/v1/orders",
			wantAuth: true, wantRoles: []string{jwtx.RoleCustomer}, wantTarget: "order-svc"},
		{name: "销售发券", method: http.MethodPost, path: "/api/v1/sales/coupons/issue",
			wantAuth: true, wantRoles: []string{jwtx.RoleSales}, wantTarget: "product-svc"},
		{name: "驻场监造生产", method: http.MethodPost, path: "/api/v1/orders/x/production",
			wantAuth: true, wantRoles: []string{jwtx.RoleInspector}, wantTarget: "order-svc"},
		{name: "管理证书列表", method: http.MethodGet, path: "/api/v1/admin/certificates",
			wantAuth: true, wantRoles: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}, wantTarget: "user-svc"},
		{name: "SA 独占员工列表", method: http.MethodGet, path: "/api/v1/admin/employees",
			wantAuth: true, wantRoles: []string{jwtx.RoleSeniorAdmin}, wantTarget: "user-svc"},
		{name: "供应商报价", method: http.MethodPost, path: "/api/v1/sourcing/x/bids",
			wantAuth: true, wantRoles: []string{jwtx.RoleSupplier}, wantTarget: "sourcing-svc"},
		{name: "订单详情六角色", method: http.MethodGet, path: "/api/v1/orders/x",
			wantAuth: true, wantRoles: []string{jwtx.RoleCustomer, jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleSupplier, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin},
			wantTarget: "order-svc"},
		{name: "媒体预签名四角色", method: http.MethodPost, path: "/api/v1/orders/x/media/presign",
			wantAuth: true, wantRoles: []string{jwtx.RoleInspector, jwtx.RoleSales, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin},
			wantTarget: "order-svc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, ok := ResolveRoute(tt.method, tt.path)
			require.True(t, ok)
			assert.Equal(t, tt.wantAuth, r.RequireAuth)
			assert.Equal(t, tt.wantRoles, r.Roles)
			assert.Equal(t, tt.wantTarget, r.Target)
		})
	}
}

// TestResolveRoute_GatewayLocalOverridesWildcard 守住 §9.6：gateway 本地特殊路由
// 优先于业务归属推断（GET cashier 本地 SSR，POST cashier/{confirm,cancel} 反代 order-svc）。
func TestResolveRoute_GatewayLocalOverridesWildcard(t *testing.T) {
	t.Run("GET cashier 本地", func(t *testing.T) {
		r, ok := ResolveRoute(http.MethodGet, "/api/v1/cashier/PAY123")
		require.True(t, ok)
		assert.Equal(t, "gateway", r.Target)
		assert.True(t, r.Page)
		assert.Equal(t, []string{jwtx.RoleCustomer}, r.Roles)
	})
	for _, action := range []string{"confirm", "cancel"} {
		t.Run("POST cashier "+action+" 反代", func(t *testing.T) {
			r, ok := ResolveRoute(http.MethodPost, "/api/v1/cashier/PAY123/"+action)
			require.True(t, ok)
			assert.Equal(t, "order-svc", r.Target)
			assert.False(t, r.Page)
		})
	}
	t.Run("GET payments 反代 order-svc", func(t *testing.T) {
		r, ok := ResolveRoute(http.MethodGet, "/api/v1/payments/PAY123")
		require.True(t, ok)
		assert.Equal(t, "order-svc", r.Target)
		assert.False(t, r.Page)
	})
	t.Run("dashboard 与 audit-logs 本地", func(t *testing.T) {
		for _, p := range []string{"/api/v1/dashboard", "/api/v1/admin/audit-logs"} {
			r, ok := ResolveRoute(http.MethodGet, p)
			require.True(t, ok)
			assert.Equal(t, "gateway", r.Target)
			assert.True(t, r.Page)
		}
	})
}

func TestResolveRoute_UnknownPath(t *testing.T) {
	for _, p := range []string{
		"/api/v1/unknown",
		"/api/v1/orders/x/unknown",
		"/api/v1/admin/ops/ca-svc/unknown",
		"/api/v2/orders",
		"/nope",
	} {
		_, ok := ResolveRoute(http.MethodGet, p)
		assert.False(t, ok, "%s 不得命中（通配 — 不是匿名放行）", p)
	}
	// 方法不匹配同样不命中。
	_, ok := ResolveRoute(http.MethodDelete, "/api/v1/products")
	assert.False(t, ok)
}

// TestRouteTable_PageFlags 逐项核对页面表（Page 标记）。§9.6 例外表各页的具体 partial 名
// 由 webrender registry 登记并在该包测试，路由表不再携带。
func TestRouteTable_PageFlags(t *testing.T) {
	pages := []string{
		// §9.6 例外表：HTMX 请求返回专属 partial。
		"/", "/api/v1/products", "/api/v1/orders", "/api/v1/sourcing", "/api/v1/sourcing/bids",
		"/api/v1/conversations", "/api/v1/notifications", "/api/v1/admin/audit-logs",
		"/api/v1/orders/{id}/contract",
		// 其余页面表路径默认主内容区。
		"/login", "/register", "/cart", "/supplier",
		"/api/v1/dashboard", "/api/v1/cashier/{payment_no}",
		"/api/v1/users/me", "/api/v1/products/{id}", "/api/v1/orders/{id}",
		"/api/v1/sourcing/{id}", "/api/v1/admin/products", "/api/v1/admin/products/{id}",
		"/api/v1/admin/customers", "/api/v1/admin/customers/{id}",
		"/api/v1/admin/suppliers", "/api/v1/admin/suppliers/{id}",
		"/api/v1/admin/coupon-templates", "/api/v1/admin/employees",
		"/api/v1/admin/certificates", "/api/v1/admin/ops/saga-compensations",
	}
	for _, pattern := range pages {
		r, ok := ResolveRoute(http.MethodGet, concretePath(pattern))
		require.True(t, ok, pattern)
		assert.True(t, r.Page, "%s 必须在页面表内", pattern)
	}

	// 非页面表路径一律 Page=false（角色门禁不挂，由下游判定）。
	nonPages := []string{
		"/api/v1/categories", "/api/v1/promotions", "/api/v1/coupons/available",
		"/api/v1/orders/{id}/payments/latest", "/api/v1/payments/{payment_no}",
		"/api/v1/notifications/unread-count", "/api/v1/conversations/unread-count",
		"/api/v1/conversations/{id}/messages", "/api/v1/admin/employees/options",
		"/api/v1/sourcing/suppliers", "/api/v1/sourcing/suppliers/stats",
		"/api/v1/admin/coupons/stats", "/api/v1/admin/coupons/usages",
		"/api/v1/sales/coupon-templates", "/api/v1/admin/ops/stuck-orders",
		"/api/v1/admin/ops/payment-reopen-exhausted",
	}
	for _, pattern := range nonPages {
		r, ok := ResolveRoute(http.MethodGet, concretePath(pattern))
		require.True(t, ok, pattern)
		assert.False(t, r.Page, "%s 不在页面表内", pattern)
	}

	// /admin 是纯跳转路由，不渲染页面。
	r, ok := ResolveRoute(http.MethodGet, "/admin")
	require.True(t, ok)
	assert.False(t, r.Page)
	assert.True(t, r.RequireAuth)
	assert.Empty(t, r.Roles, "登录态用独立标记，不与公混淆")
}

// TestRouteTable_ProbeAndStaticRoutes 核对探针 / 静态 / 文档行的登记形态。
func TestRouteTable_ProbeAndStaticRoutes(t *testing.T) {
	for _, p := range []string{"/health", "/ready", "/metrics"} {
		r, ok := ResolveRoute(http.MethodGet, p)
		require.True(t, ok, p)
		assert.Equal(t, "gateway", r.Target)
		assert.False(t, r.RequireAuth)
		assert.False(t, r.Page)
	}
	for _, p := range []string{"/static/vendor/htmx.min.js", "/static/app/ws.js"} {
		r, ok := ResolveRoute(http.MethodGet, p)
		require.True(t, ok, p)
		assert.Equal(t, "gateway", r.Target)
		assert.False(t, r.RequireAuth)
	}
	for _, p := range []string{"/api/docs", "/api/docs/openapi.json"} {
		r, ok := ResolveRoute(http.MethodGet, p)
		require.True(t, ok, p)
		assert.Equal(t, "gateway", r.Target)
		assert.False(t, r.RequireAuth)
	}
}

// concretePath 把模板占位段换成样例值，供 ResolveRoute 命中。
func concretePath(pattern string) string {
	segs := strings.Split(pattern, "/")
	for i, s := range segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			segs[i] = "sample"
		}
	}
	return strings.Join(segs, "/")
}
