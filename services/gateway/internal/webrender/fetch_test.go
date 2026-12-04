package webrender

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errNoDeadline = errors.New("webrender test: fetch without page deadline")

// deadlineFetcher 断言每次取数都带 deadline（共享页面预算，不另开总预算）。
type deadlineFetcher struct{ inner *fakeFetcher }

func (d *deadlineFetcher) Fetch(ctx context.Context, service, method, path, bearer string, q url.Values) (*http.Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errNoDeadline
	}
	return d.inner.Fetch(ctx, service, method, path, bearer, q)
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

func TestSourcingDetail_ReadOnlyRolesSkipManualRoster(t *testing.T) {
	for _, role := range []string{jwtx.RoleAdmin, jwtx.RoleSales} {
		f := newFakeFetcher()
		f.bodies["user-svc /api/v1/users/me"] = meBody
		f.bodies["sourcing-svc /api/v1/sourcing/x"] = `{"id":"x","status":"UNDER_REVIEW","quote_count":2}`
		out := renderWith(t, "/api/v1/sourcing/{id}", role, "/api/v1/sourcing/x", f)
		assert.Contains(t, out, `data-testid="sourcing-detail"`)
		assert.Zero(t, f.countOf("sourcing-svc /api/v1/sourcing/suppliers"), role)
	}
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
	for _, svc := range testDeadLetterServices {
		f.bodies[svc+" /api/v1/admin/ops/"+svc+"/dead-letters"] = `{"items":[{"id":"d1","event_type":"OrderCreated","reason":"kafka down"}]}`
	}
	out := renderWith(t, "/api/v1/admin/ops/saga-compensations", jwtx.RoleSeniorAdmin, "", f)
	for _, svc := range testDeadLetterServices {
		assert.Contains(t, out, `data-service="`+svc+`"`)
		assert.Equal(t, 1, f.countOf(svc+" /api/v1/admin/ops/"+svc+"/dead-letters"))
	}
	assert.Contains(t, out, "Saga 补偿失败")
	assert.Contains(t, out, "支付重开超限")
	assert.Contains(t, out, "卡单滞留")
}

// TestAdminOps_DeadLetterServicesAreInjected 死信服务清单是入参而非本包常量（GW14 / ST3）：
// 注入什么就拉什么，为空则一组死信都不拉。
func TestAdminOps_DeadLetterServicesAreInjected(t *testing.T) {
	const pattern = "/api/v1/admin/ops/saga-compensations"
	newFetcher := func() *fakeFetcher {
		f := newFakeFetcher()
		f.bodies["user-svc /api/v1/users/me"] = meBody
		for _, p := range []string{
			"order-svc /api/v1/admin/ops/saga-compensations",
			"order-svc /api/v1/admin/ops/payment-reopen-exhausted",
			"order-svc /api/v1/admin/ops/stuck-orders",
		} {
			f.bodies[p] = `{"items":[]}`
		}
		return f
	}

	t.Run("只拉注入的服务", func(t *testing.T) {
		f := newFetcher()
		f.bodies["user-svc /api/v1/admin/ops/user-svc/dead-letters"] = `{"items":[{"id":"d1","event_type":"OrderCreated","reason":"kafka down"}]}`
		pc := pageCtx(pattern, jwtx.RoleSeniorAdmin, "tok", f)
		pc.DeadLetterServices = []string{"user-svc"}
		var buf bytes.Buffer
		require.NoError(t, RenderPage(context.Background(), &buf, pc))
		assert.Contains(t, buf.String(), `data-service="user-svc"`)
		assert.Equal(t, 1, f.countOf("user-svc /api/v1/admin/ops/user-svc/dead-letters"))
		for _, svc := range []string{"order-svc", "product-svc"} {
			assert.Zero(t, f.countOf(svc+" /api/v1/admin/ops/"+svc+"/dead-letters"), svc)
		}
	})

	t.Run("清单为空则不拉死信", func(t *testing.T) {
		f := newFetcher()
		pc := pageCtx(pattern, jwtx.RoleSeniorAdmin, "tok", f)
		pc.DeadLetterServices = nil
		var buf bytes.Buffer
		require.NoError(t, RenderPage(context.Background(), &buf, pc))
		assert.NotContains(t, buf.String(), "data-service=")
		assert.Contains(t, buf.String(), "Saga 补偿失败", "其余三组照常渲染")
		for _, svc := range testDeadLetterServices {
			assert.Zero(t, f.countOf(svc+" /api/v1/admin/ops/"+svc+"/dead-letters"), svc)
		}
	})
}

func TestAdminPages_RenderContractedFields(t *testing.T) {
	cases := []struct {
		pattern, concrete string
		bodies            map[string]string
		markers           []string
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
			"user-svc /api/v1/admin/employees": `{"items":[{"user_id":"e1","name":"监造甲","role":"inspector","employee_no":"E001"}]}`,
			// U18：options 响应为裸数组，不是 items 信封。
			"user-svc /api/v1/admin/employees/options": `[{"user_id":"e1","name":"监造甲","employee_no":"E001"}]`},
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

// TestFetchAdminEmployees_OptionsBareArray 守住 U18：员工选项响应为裸数组，不是 items 信封。
func TestFetchAdminEmployees_OptionsBareArray(t *testing.T) {
	f := newFakeFetcher()
	f.bodies["user-svc /api/v1/admin/employees"] = `{"items":[{"user_id":"e1","name":"监造甲","role":"inspector","employee_no":"E001"}]}`
	f.bodies["user-svc /api/v1/admin/employees/options"] = `[{"user_id":"e2","name":"监造乙","employee_no":"E002"}]`
	pc := pageCtx("/api/v1/admin/employees", jwtx.RoleSeniorAdmin, "tok", f)
	require.NoError(t, fetchAdminEmployees(context.Background(), &pc))
	data, ok := pc.Page.(EmployeeListData)
	require.True(t, ok)
	require.Len(t, data.Inspectors, 1)
	assert.Equal(t, "e2", data.Inspectors[0].UserID)
	assert.Equal(t, "监造乙", data.Inspectors[0].Name)
	assert.Equal(t, "E002", data.Inspectors[0].EmployeeNo)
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
