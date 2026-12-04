package webrender

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func jsonString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

func TestRenderPage_UnregisteredPage(t *testing.T) {
	pc := pageCtx("/api/v1/not-a-page", jwtx.RoleAdmin, "tok", newFakeFetcher())
	var buf bytes.Buffer
	err := RenderPage(context.Background(), &buf, pc)
	require.Error(t, err)
	assert.Equal(t, fs.ErrNotExist, err)
	assert.Empty(t, buf.String())
}

func TestRenderPage_ProductListFields(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["product-svc /api/v1/products"] = `{"total":1,"page":1,"page_size":20,"items":[{"product_id":"p1","name":"青花碗","pattern":"blue","category":"porcelain","thumbnail_url":"https://s3/x.png","price_from":"12.50"}]}`
	f.bodies["product-svc /api/v1/categories"] = `[{"id":"1","code":"porcelain","name":"Porcelain"}]`
	pc := pageCtx("/api/v1/products", "", "", f) // 匿名公开页
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	out := buf.String()
	assert.Contains(t, out, "青花碗")
	assert.Contains(t, out, "12.50", "金额保持字符串，不做换算")
	assert.Contains(t, out, "https://s3/x.png")
	assert.Contains(t, out, "<!DOCTYPE html>", "完整页套 base")
	assert.Equal(t, 0, f.countOf("user-svc /api/v1/users/me"), "匿名公开页跳过公共 CurrentUser")
}

func TestRenderPartial_RegisteredExceptions(t *testing.T) {
	cases := []struct {
		pattern, role, partial, marker string
	}{
		{"/", jwtx.RoleCustomer, "auth_blocks", `data-testid="auth-blocks"`},
		{"/api/v1/products", "", "product_list", `data-testid="product-list"`},
		{"/api/v1/orders", jwtx.RoleCustomer, "order_list", `data-testid="order-list"`},
		{"/api/v1/sourcing", jwtx.RoleAdmin, "sourcing_list", `data-testid="sourcing-list"`},
		{"/api/v1/sourcing/bids", jwtx.RoleSupplier, "bid_list", `data-testid="bid-list"`},
		{"/api/v1/conversations", jwtx.RoleSales, "conversation_list", `data-testid="conversation-list"`},
		{"/api/v1/notifications", jwtx.RoleCustomer, "notification_list", `data-testid="notification-list"`},
		{"/api/v1/admin/audit-logs", jwtx.RoleSeniorAdmin, "audit_list", `data-testid="audit-list"`},
	}
	for _, tc := range cases {
		t.Run(tc.partial, func(t *testing.T) {
			f := newFakeFetcher()
			f.bodies["user-svc /api/v1/users/me"] = meBody
			pc := pageCtx(tc.pattern, tc.role, "tok", f)
			if tc.pattern == "/api/v1/admin/audit-logs" {
				pc.Audit = &AuditPageData{Total: 1, Page: 1, PageSize: 20, Items: []AuditRow{{Action: "login"}}}
			}
			var buf bytes.Buffer
			require.NoError(t, RenderPartial(context.Background(), &buf, pc))
			out := buf.String()
			assert.Contains(t, out, tc.marker)
			assert.NotContains(t, out, "<!DOCTYPE html>", "partial 不套 base")
			name, ok := partialName(portalForRole(tc.role), tc.pattern)
			require.True(t, ok)
			assert.Equal(t, tc.partial, name)
		})
	}
}

func TestRenderPartial_DefaultContent(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	pc := pageCtx("/api/v1/users/me", jwtx.RoleCustomer, "tok", f)
	var buf bytes.Buffer
	require.NoError(t, RenderPartial(context.Background(), &buf, pc))
	assert.Contains(t, buf.String(), `data-testid="account"`)
	assert.NotContains(t, buf.String(), "<!DOCTYPE html>")
	name, ok := partialName(PortalClient, "/api/v1/users/me")
	require.True(t, ok)
	assert.Equal(t, defaultPartial, name)
}

func TestCurrentUser_ExactlyOncePerPage(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["product-svc /api/v1/products"] = `{"items":[]}`
	f.bodies["product-svc /api/v1/categories"] = `[]`
	pc := pageCtx("/api/v1/products", jwtx.RoleCustomer, "tok", f)
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	assert.Equal(t, 1, f.countOf("user-svc /api/v1/users/me"), "每请求恰一次")
	out := buf.String()
	assert.Contains(t, out, "张三", "Header 消费公共 CurrentUser 的 name")
	assert.Contains(t, out, "customer", "Header 消费 role")
	// PageContext 按值传入（计划签名），渲染内部的 CurrentUser 回填不外泄；
	// 「恰一次」的判据是单次渲染内的调用计数，以及 users/me 页面复用同一对象不重调。
}

func TestCurrentUser_Exemptions(t *testing.T) {
	for _, pattern := range []string{"/login", "/register", "/cart"} {
		t.Run(pattern, func(t *testing.T) {
			f := newFakeFetcher()
			pc := pageCtx(pattern, jwtx.RoleCustomer, "tok", f)
			var buf bytes.Buffer
			require.NoError(t, RenderPage(context.Background(), &buf, pc))
			assert.Zero(t, f.countOf("user-svc /api/v1/users/me"))
			assert.Empty(t, f.recorded(), "登记豁免页不做任何登录态取数")
		})
	}
	t.Run("匿名公开页", func(t *testing.T) {
		f := newFakeFetcher()
		f.bodies["product-svc /api/v1/products"] = `{"items":[]}`
		f.bodies["product-svc /api/v1/categories"] = `[]`
		pc := pageCtx("/api/v1/products", "", "", f)
		var buf bytes.Buffer
		require.NoError(t, RenderPage(context.Background(), &buf, pc))
		assert.Zero(t, f.countOf("user-svc /api/v1/users/me"))
	})
	t.Run("users/me 页面复用不重调", func(t *testing.T) {
		f := newFakeFetcher()
		f.bodies["user-svc /api/v1/users/me"] = meBody
		pc := pageCtx("/api/v1/users/me", jwtx.RoleCustomer, "tok", f)
		var buf bytes.Buffer
		require.NoError(t, RenderPage(context.Background(), &buf, pc))
		assert.Equal(t, 1, f.countOf("user-svc /api/v1/users/me"))
	})
}

func TestCurrentUser_FailureRendersErrorPage(t *testing.T) {
	f := newFakeFetcher()
	f.errs["user-svc /api/v1/users/me"] = apperr.ErrUpstreamUnavailable
	pc := pageCtx("/api/v1/products", jwtx.RoleCustomer, "tok", f)
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	out := buf.String()
	assert.Contains(t, out, `data-testid="error-page"`, "已登录页取数失败按 GW9 渲染错误页")
	assert.Contains(t, out, "50200")
	assert.NotContains(t, out, `data-testid="product-list"`)
}

func TestErrorPage_SkipsAllFetching(t *testing.T) {
	f := newFakeFetcher()
	pc := pageCtx("/api/v1/products", jwtx.RoleCustomer, "tok", f)
	pc.Error = &ErrorPageData{Code: 40300, Message: "role not allowed", TraceID: "tr1"}
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	assert.Empty(t, f.recorded(), "pc.Error != nil 时零主动取数")
	out := buf.String()
	assert.Contains(t, out, "40300")
	assert.Contains(t, out, "role not allowed")
	assert.Contains(t, out, "tr1")
}

func TestProtectedPage_NoIdentity(t *testing.T) {
	t.Run("完整导航输出登录占位且不跳转", func(t *testing.T) {
		f := newFakeFetcher()
		pc := pageCtx("/api/v1/orders", "", "", f)
		var buf bytes.Buffer
		require.NoError(t, RenderPage(context.Background(), &buf, pc))
		assert.Contains(t, buf.String(), `data-testid="login-required"`)
		assert.Empty(t, f.recorded(), "不取数")
	})
	t.Run("HTMX 返回 401 哨兵交 cmd 映射", func(t *testing.T) {
		f := newFakeFetcher()
		pc := pageCtx("/api/v1/orders", "", "", f)
		var buf bytes.Buffer
		err := RenderPartial(context.Background(), &buf, pc)
		require.Error(t, err)
		assert.True(t, errors.Is(err, apperr.ErrUnauthorized))
		assert.Empty(t, buf.String())
		assert.Empty(t, f.recorded())
	})
}

func TestContract_RawBytesNoBaseNoPartial(t *testing.T) {
	const raw = `<!DOCTYPE html><html><body><script>var x=1;</script><p>合同原文 &amp; 条款</p></body></html>`
	f := newFakeFetcher()
	f.bodies["order-svc /api/v1/orders/o1/contract"] = `{"html":` + jsonString(raw) + `}`
	pc := pageCtx("/api/v1/orders/{id}/contract", jwtx.RoleCustomer, "tok", f)
	pc.Request = httptest.NewRequest(http.MethodGet, "/api/v1/orders/o1/contract", nil)
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	assert.Equal(t, raw, buf.String(), "合同原文逐字节输出，不过滤、不套 base")
	assert.Zero(t, f.countOf("user-svc /api/v1/users/me"), "合同原文豁免公共 CurrentUser")

	buf.Reset()
	require.NoError(t, RenderPartial(context.Background(), &buf, pc))
	assert.Equal(t, raw, buf.String(), "HTMX 请求同样不得改写合同字节")
}

func TestPortalForRole(t *testing.T) {
	assert.Equal(t, PortalClient, portalForRole(jwtx.RoleCustomer))
	assert.Equal(t, PortalClient, portalForRole(""))
	assert.Equal(t, PortalSupplier, portalForRole(jwtx.RoleSupplier))
	for _, r := range []string{jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleAdmin, jwtx.RoleSeniorAdmin} {
		assert.Equal(t, PortalAdmin, portalForRole(r))
	}
}

func TestSupplierDashboard_DegradedGroup(t *testing.T) {
	pc := pageCtx("/supplier", jwtx.RoleSupplier, "tok", newFakeFetcher())
	pc.SupplierDashboard = &SupplierPageData{PendingQuotes: 7, WonAuctions: 3, ActiveOrders: 5, OrderDegraded: true}
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	out := buf.String()
	assert.Contains(t, out, `data-testid="pending-quotes">7`)
	assert.Contains(t, out, `data-testid="active-orders">—`)
}

func TestFetchFailureRendersErrorPageWithBusinessCode(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.status["order-svc /api/v1/orders"] = http.StatusForbidden
	f.bodies["order-svc /api/v1/orders"] = `{"code":40300,"message":"role not allowed"}`
	pc := pageCtx("/api/v1/orders", jwtx.RoleCustomer, "tok", f)
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	assert.Contains(t, buf.String(), "40300")
	assert.Contains(t, buf.String(), "role not allowed", "业务 envelope 的 code/message 保留")
}
