package webrender

import (
	"bytes"
	"context"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegistryCoversPageTable 逐项核对三端页面总览（plan 组件 07 的契约表）。
func TestRegistryCoversPageTable(t *testing.T) {
	want := map[Portal][]string{
		PortalClient: {
			"/", "/login", "/register", "/cart", "/api/v1/users/me", "/api/v1/products",
			"/api/v1/products/{id}", "/api/v1/orders", "/api/v1/orders/{id}",
			"/api/v1/orders/{id}/contract", "/api/v1/cashier/{payment_no}", "/api/v1/notifications",
		},
		PortalAdmin: {
			"/login", "/api/v1/users/me", "/api/v1/dashboard", "/api/v1/conversations",
			"/api/v1/orders", "/api/v1/orders/{id}", "/api/v1/sourcing", "/api/v1/sourcing/{id}",
			"/api/v1/admin/products", "/api/v1/admin/products/{id}",
			"/api/v1/admin/customers", "/api/v1/admin/customers/{id}",
			"/api/v1/admin/suppliers", "/api/v1/admin/suppliers/{id}",
			"/api/v1/admin/coupon-templates", "/api/v1/admin/employees",
			"/api/v1/admin/audit-logs", "/api/v1/admin/certificates",
			"/api/v1/admin/ops/saga-compensations", "/api/v1/notifications",
		},
		PortalSupplier: {
			"/login", "/api/v1/users/me", "/supplier", "/api/v1/sourcing", "/api/v1/sourcing/{id}",
			"/api/v1/sourcing/bids", "/api/v1/orders", "/api/v1/orders/{id}", "/api/v1/notifications",
		},
	}
	for portal, paths := range want {
		got := RegisteredPages(portal)
		for _, p := range paths {
			assert.True(t, slices.Contains(got, p), "%s 端缺登记 %s", portal, p)
		}
		assert.Len(t, got, len(paths), "%s 端登记数与页面总览不符", portal)
	}
}

// TestNoReverseDependencies 守住 GW14 / ST12：webrender 只依赖标准库、web 与 pkg。
func TestNoReverseDependencies(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(e.Name()), nil, parser.ImportsOnly)
		require.NoError(t, err)
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(path, "github.com/cfac120/ganfanon/") {
				assert.False(t, strings.HasPrefix(path, "github.com/cfac120/ganfanon/services/"),
					"%s 不得 import 其他 gateway internal 包：%s", e.Name(), path)
			}
		}
	}
}

// TestEveryRegisteredPageHasTemplate 保证 registry 的每一格都有可解析模板。
func TestEveryRegisteredPageHasTemplate(t *testing.T) {
	for portal, pages := range registry {
		for pattern, spec := range pages {
			if spec.rawContract {
				continue
			}
			t.Run(string(portal)+pattern, func(t *testing.T) {
				pc := pageCtx(pattern, roleForPortal(portal), "tok", newFakeFetcher())
				pc.Error = &ErrorPageData{Code: 40300, Message: "probe"}
				var buf bytes.Buffer
				require.NoError(t, RenderPage(context.Background(), &buf, pc))
				assert.Contains(t, buf.String(), "40300")
			})
		}
	}
}

func roleForPortal(p Portal) string {
	switch p {
	case PortalAdmin:
		return jwtx.RoleSeniorAdmin
	case PortalSupplier:
		return jwtx.RoleSupplier
	default:
		return jwtx.RoleCustomer
	}
}

func renderWith(t *testing.T, pattern, role, concretePath string, f *fakeFetcher) string {
	t.Helper()
	pc := pageCtx(pattern, role, "tok", f)
	if concretePath != "" {
		pc.Request = httptest.NewRequest(http.MethodGet, concretePath, nil)
	}
	var buf bytes.Buffer
	require.NoError(t, RenderPage(context.Background(), &buf, pc))
	return buf.String()
}

func TestOrderList_SupplierTrimsMoneyAndCustomer(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["order-svc /api/v1/orders"] = `{"total":1,"items":[{"order_id":"o1","order_no":"CT-1","status":"SHIPPED","customer_id":"c1","customer_name":"客户甲","sales_id":"s1","total_amount":"999.00","coupon_amount":"9.00","created_at":"2026-01-01T00:00:00Z"}]}`
	out := renderWith(t, "/api/v1/orders", jwtx.RoleSupplier, "", f)
	assert.Contains(t, out, "CT-1")
	assert.NotContains(t, out, "999.00", "供应商视角剔除金额")
	assert.NotContains(t, out, "9.00")
	assert.NotContains(t, out, "客户甲", "供应商视角剔除客户身份")
	assert.Contains(t, out, "—", "不显示金额占位以外的数值")
}

func TestOrderList_CustomerMergesInternalStatuses(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["order-svc /api/v1/orders"] = `{"items":[{"order_id":"o1","order_no":"CT-1","status":"SOURCING_REVIEW","total_amount":"1.00"}]}`
	out := renderWith(t, "/api/v1/orders", jwtx.RoleCustomer, "", f)
	assert.Contains(t, out, "寻源排产中", "CL42 / OR3 客户视角映射")
	assert.Contains(t, out, "1.00")
}

func TestAdminCustomerDetail_TenStatusCounts(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["user-svc /api/v1/admin/customers/c1"] = `{"user_id":"c1","name":"客户甲","email":"a@b.c"}`
	f.bodies["order-svc /api/v1/orders"] = `{"total":4}`
	out := renderWith(t, "/api/v1/admin/customers/{id}", jwtx.RoleAdmin, "/api/v1/admin/customers/c1", f)
	assert.Equal(t, 10, f.countOf("order-svc /api/v1/orders"), "AD52：逐十状态各调一次，不新增统计端点")
	assert.Contains(t, out, `data-status="PENDING"`)
	assert.Contains(t, out, `data-status="CANCELLED"`)
	assert.Contains(t, out, "客户甲")
}

func TestAdminSuppliers_StatsZeroFillAndFailure(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["user-svc /api/v1/admin/suppliers"] = `{"items":[{"user_id":"s1","name":"供甲"},{"user_id":"s2","name":"供乙"}]}`
	f.bodies["sourcing-svc /api/v1/sourcing/suppliers/stats"] = `{"items":[{"supplier_id":"s1","total_bids":10,"wins":4,"win_rate":0.4}]}`
	out := renderWith(t, "/api/v1/admin/suppliers", jwtx.RoleAdmin, "", f)
	assert.Contains(t, out, "10 / 4 / 0.4")
	assert.Contains(t, out, "0 / 0 /", "副本中无有效报价的供应商保留全零行")

	f2 := newFakeFetcher()
	f2.bodies["user-svc /api/v1/users/me"] = meBody
	f2.bodies["user-svc /api/v1/admin/suppliers"] = `{"items":[{"user_id":"s1","name":"供甲"}]}`
	f2.errs["sourcing-svc /api/v1/sourcing/suppliers/stats"] = context.DeadlineExceeded
	out2 := renderWith(t, "/api/v1/admin/suppliers", jwtx.RoleAdmin, "", f2)
	assert.Contains(t, out2, "加载失败", "只有 stats 请求失败才显示加载失败")
	assert.Contains(t, out2, "供甲", "供应商列表本身不受影响")
}

func TestSourcingDetail_QuoteCountBranch(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["sourcing-svc /api/v1/sourcing/x"] = `{"id":"x","status":"UNDER_REVIEW","quote_count":3,"top3":[{"supplier_id":"s1","quote_amount":"1.00"}]}`
	out := renderWith(t, "/api/v1/sourcing/{id}", jwtx.RoleSeniorAdmin, "/api/v1/sourcing/x", f)
	assert.Contains(t, out, `data-testid="top3-selector"`)
	assert.NotContains(t, out, `data-testid="manual-roster"`)
	assert.Zero(t, f.countOf("sourcing-svc /api/v1/sourcing/suppliers"))

	f2 := newFakeFetcher()
	f2.bodies["user-svc /api/v1/users/me"] = meBody
	f2.bodies["sourcing-svc /api/v1/sourcing/x"] = `{"id":"x","status":"UNDER_REVIEW","quote_count":2}`
	f2.bodies["sourcing-svc /api/v1/sourcing/suppliers"] = `{"items":[{"supplier_id":"s9","supplier_name":"供壬","status":"active"}]}`
	out2 := renderWith(t, "/api/v1/sourcing/{id}", jwtx.RoleSeniorAdmin, "/api/v1/sourcing/x", f2)
	assert.Contains(t, out2, `data-testid="manual-roster"`)
	assert.Contains(t, out2, "供壬")
	assert.NotContains(t, out2, `data-testid="top3-selector"`)
}

func TestSourcingList_SupplierWhitelist(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["sourcing-svc /api/v1/sourcing"] = `{"items":[{"id":"x","status":"OPEN","deadline":"2026-02-01T00:00:00Z","categories":["porcelain"],"quality_standard":1,"bid_submitted":false,"sales_id":"s1","order_id":"o1","created_at":"2026-01-01T00:00:00Z"}]}`
	out := renderWith(t, "/api/v1/sourcing", jwtx.RoleSupplier, "", f)
	assert.Contains(t, out, "待报价")
	assert.NotContains(t, out, "s1", "supplier 视角不返回 sales_id")
	assert.NotContains(t, out, "o1", "supplier 视角不返回 order_id")
}

func TestAdminOps_FourGroupsAndFiveDeadLetterServices(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	for _, p := range []string{
		"order-svc /api/v1/admin/ops/saga-compensations",
		"order-svc /api/v1/admin/ops/payment-reopen-exhausted",
		"order-svc /api/v1/admin/ops/stuck-orders",
	} {
		f.bodies[p] = `{"items":[{"id":"r1","order_no":"CT-1","reason":"boom"}]}`
	}
	for _, svc := range deadLetterServices {
		f.bodies[svc+" /api/v1/admin/ops/"+svc+"/dead-letters"] = `{"items":[{"id":"d1","event_type":"OrderCreated","reason":"kafka down"}]}`
	}
	out := renderWith(t, "/api/v1/admin/ops/saga-compensations", jwtx.RoleSeniorAdmin, "", f)
	for _, svc := range deadLetterServices {
		assert.Contains(t, out, `data-service="`+svc+`"`)
		assert.Equal(t, 1, f.countOf(svc+" /api/v1/admin/ops/"+svc+"/dead-letters"))
	}
	assert.Contains(t, out, "Saga 补偿失败")
	assert.Contains(t, out, "支付重开超限")
	assert.Contains(t, out, "卡单滞留")
}

func TestAdminPages_RenderContractedFields(t *testing.T) {
	cases := []struct {
		pattern, concrete string
		bodies          map[string]string
		markers         []string
	}{
		{"/api/v1/admin/products", "", map[string]string{
			"product-svc /api/v1/admin/products": `{"items":[{"product_id":"p1","name":"碗","status":"draft","price_from":"1.00","featured":true}]}`},
			[]string{"碗", "draft", "置顶"}},
		{"/api/v1/admin/products/{id}", "/api/v1/admin/products/p1", map[string]string{
			"product-svc /api/v1/admin/products/p1": `{"product_id":"p1","name":"碗","status":"on_sale","skus":[{"sku_id":"k1","base_price":"2.00","price":"3.00","moq":10}]}`},
			[]string{"2.00", "3.00", "k1"}},
		{"/api/v1/admin/coupon-templates", "", map[string]string{
			"product-svc /api/v1/admin/coupon-templates": `{"items":[{"id":"t1","name":"九折","discount_rate":"0.10","enabled":true}]}`,
			"product-svc /api/v1/admin/coupons/stats":    `{"items":[{"template_id":"t1","issued_count":5,"used_count":2,"expired_count":1}]}`,
			"product-svc /api/v1/admin/coupons/usages":   `{"items":[{"order_id":"o1","customer_id":"c1","redeemed_at":"2026-01-01T00:00:00Z"}]}`},
			[]string{"九折", "0.10", "启用", "t1", "o1"}},
		{"/api/v1/admin/employees", "", map[string]string{
			"user-svc /api/v1/admin/employees":         `{"items":[{"user_id":"e1","name":"监造甲","role":"inspector","employee_no":"E001"}]}`,
			"user-svc /api/v1/admin/employees/options": `{"items":[{"user_id":"e1","name":"监造甲","employee_no":"E001"}]}`},
			[]string{"监造甲", "E001", "inspector"}},
		{"/api/v1/admin/certificates", "", map[string]string{
			"user-svc /api/v1/admin/certificates": `{"items":[{"cert_id":"c1","cert_status":"active","cert_issued_at":"2026-01-01T00:00:00Z","email":"a@b.c","name":"张三"}]}`},
			[]string{"c1", "有效", "张三"}},
		{"/api/v1/admin/suppliers/{id}", "/api/v1/admin/suppliers/s1", map[string]string{
			"user-svc /api/v1/admin/suppliers/s1": `{"user_id":"s1","name":"供甲","status":"active","tags":[{"category":"porcelain","quality_standard":1}]}`},
			[]string{"供甲", "porcelain"}},
		{"/api/v1/conversations", "", map[string]string{
			"notify-svc /api/v1/conversations": `{"items":[{"conversation_id":"cv1","peer_name":"客户甲","peer_role":"customer","last_message":"你好","unread_count":2}],"next_cursor":"c2"}`},
			[]string{"客户甲", "你好", "c2"}},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			f := newFakeFetcher()
			f.bodies["user-svc /api/v1/users/me"] = meBody
			for k, v := range tc.bodies {
				f.bodies[k] = v
			}
			out := renderWith(t, tc.pattern, jwtx.RoleSeniorAdmin, tc.concrete, f)
			for _, m := range tc.markers {
				assert.Contains(t, out, m)
			}
		})
	}
}

func TestCashier_AndBidList(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["order-svc /api/v1/payments/PAY1"] = `{"payment_no":"PAY1","status":"INIT","payment_type":"DEPOSIT","amount":"100.00","currency_code":"USD","expire_at":"2026-01-01T00:30:00Z","pay_token":"tok","order_id":"o1"}`
	out := renderWith(t, "/api/v1/cashier/{payment_no}", jwtx.RoleCustomer, "/api/v1/cashier/PAY1", f)
	assert.Contains(t, out, "PAY1")
	assert.Contains(t, out, "100.00")
	assert.Contains(t, out, "2026-01-01T00:30:00Z")
	assert.NotContains(t, out, "tok\"", "pay_token 不渲染进页面文本")

	f2 := newFakeFetcher()
	f2.bodies["user-svc /api/v1/users/me"] = meBody
	f2.bodies["sourcing-svc /api/v1/sourcing/bids"] = `{"total":1,"items":[{"sourcing_id":"x","status":"SUPPLIER_SELECTED","quote_amount":"5.00","quote_lead_days":30,"win":true}]}`
	out2 := renderWith(t, "/api/v1/sourcing/bids", jwtx.RoleSupplier, "", f2)
	assert.Contains(t, out2, "5.00")
	assert.Contains(t, out2, "中标")
}

func TestAllFetchesSharePageDeadline(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/users/me"] = meBody
	f.bodies["product-svc /api/v1/admin/coupon-templates"] = `{"items":[]}`
	f.bodies["product-svc /api/v1/admin/coupons/stats"] = `{"items":[]}`
	f.bodies["product-svc /api/v1/admin/coupons/usages"] = `{"items":[]}`
	pc := pageCtx("/api/v1/admin/coupon-templates", jwtx.RoleAdmin, "tok", &deadlineFetcher{inner: f})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var buf bytes.Buffer
	require.NoError(t, RenderPage(ctx, &buf, pc))
	assert.Positive(t, f.countOf("product-svc /api/v1/admin/coupons/usages"))
}

var errNoDeadline = errors.New("webrender test: fetch without page deadline")

// deadlineFetcher 断言每次取数都带 deadline（共享页面预算，不另开总预算）。
type deadlineFetcher struct{ inner *fakeFetcher }

func (d *deadlineFetcher) Fetch(ctx context.Context, service, method, path, bearer string, q url.Values) (*http.Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errNoDeadline
	}
	return d.inner.Fetch(ctx, service, method, path, bearer, q)
}