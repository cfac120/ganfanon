package smoke

import (
	"context"
	"math"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// pr3MaterialCodes 是 PR3 固定的 5 个 L1 材质 code（分类仅 L1 单层，器型下沉为 SKU 维度）。
var pr3MaterialCodes = []string{"bone-china", "porcelain", "stoneware", "earthenware", "glass"}

// TestSmoke_StaticVendorPublic 自托管 vendor 脚本匿名可达（FE6 / ST12 / §9.6：不挂鉴权与限流，
// 禁 CDN）。前端未完成，只断言可达与有内容，不断言最终页面内容。
func TestSmoke_StaticVendorPublic(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodGet, Path: "/static/vendor/htmx.min.js",
	})
	if err != nil {
		t.Fatalf("GET /static/vendor/htmx.min.js 失败（Gateway 是否已启动？base=%s）: %v", kit.Cfg.BaseURL, err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	if len(resp.Body) == 0 {
		t.Error("vendor 脚本响应体为空（embed 未生效？）")
	}
}

// TestSmoke_PublicCategories 匿名公开分类读：扁平 {id, code, name} 列表，无 children/level；
// PR3 固定 5 个 L1 材质 code 全部在列，且不出现第 6 个 code（分类仅 L1 单层）。
// 种子数据是固定 5 行、非跨轮累积业务数据，故按 code 集合断言，不做「列表共 N 条」式全局计数。
func TestSmoke_PublicCategories(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/categories",
	})
	if err != nil {
		t.Fatalf("GET /api/v1/categories 失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)

	var items []map[string]any
	testkit.DecodeJSON(t, resp, &items)
	allowed := make(map[string]bool, len(pr3MaterialCodes))
	for _, c := range pr3MaterialCodes {
		allowed[c] = true
	}
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		testkit.ExpectExactKeys(t, item, "id", "code", "name")
		id, _ := item["id"].(string)
		code, _ := item["code"].(string)
		name, _ := item["name"].(string)
		if id == "" || name == "" {
			t.Errorf("categories[%d] id/name 为空: id=%q name=%q", i, id, name)
		}
		if !allowed[code] {
			t.Errorf("categories[%d] code = %q，不在 PR3 固定 5 个 L1 材质 code 内", i, code)
		}
		seen[code] = true
	}
	for _, c := range pr3MaterialCodes {
		if !seen[c] {
			t.Errorf("分类缺 PR3 固定 L1 材质 code %q（迁移种子未生效？）", c)
		}
	}
}

// TestSmoke_PublicPromotionsShape 宣传图只验响应形态（PR22 / CL7a）：items[]{object_key, public_url}、
// ≤5 条。**不断言非空或具体条数**——非空形态依赖本轮已回流 promotion-media，属 journey 7.2，
// smoke 不得为此造业务数据（总述 §4.3 纪律 3）。
func TestSmoke_PublicPromotionsShape(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/promotions",
	})
	if err != nil {
		t.Fatalf("GET /api/v1/promotions 失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)

	var body map[string]any
	testkit.DecodeJSON(t, resp, &body)
	rawItems, ok := body["items"]
	if !ok {
		t.Fatal("promotions 响应缺 items 字段")
	}
	items, ok := rawItems.([]any)
	if !ok {
		t.Fatalf("promotions items 非数组: %T", rawItems)
	}
	const maxPromotions = 5 // PR22：默认 ≤5 条
	if len(items) > maxPromotions {
		t.Errorf("promotions items = %d 条, want ≤%d", len(items), maxPromotions)
	}
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("promotions items[%d] 非对象: %T", i, raw)
			continue
		}
		testkit.ExpectExactKeys(t, item, "object_key", "public_url")
		key, _ := item["object_key"].(string)
		url, _ := item["public_url"].(string)
		if key == "" || url == "" {
			t.Errorf("promotions items[%d] object_key/public_url 为空", i)
		}
	}
}

// TestSmoke_PublicProducts 匿名公开产品列表读：GC23 分页信封 {items, total, page, page_size}，
// 缺省 page=1 / page_size=20（§九②）。列表项键集与 price_from 的 GC26 规范十进制字符串形态；
// **不断言 total 数值或条数**（历史数据累积，纪律 3）。独立计价比对属 journey 7.2（需 SKU 与系数种子）。
func TestSmoke_PublicProducts(t *testing.T) {
	kit := testkit.New(t)
	resp, err := kit.HTTP.Do(context.Background(), testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/products",
	})
	if err != nil {
		t.Fatalf("GET /api/v1/products 失败: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	expectProductListShape(t, resp)
}

// expectProductListShape 断言 GC23 分页信封与列表项形态（匿名与登录态公开产品读共用）。
// 缺省 page=1 / page_size=20；**不断言 total 数值或条数**（历史数据累积，纪律 3）。
func expectProductListShape(t *testing.T, resp *testkit.RawResponse) {
	t.Helper()
	var body map[string]any
	testkit.DecodeJSON(t, resp, &body)
	testkit.ExpectExactKeys(t, body, "items", "total", "page", "page_size")
	if page, _ := body["page"].(float64); page != 1 {
		t.Errorf("缺省 page = %v, want 1", body["page"])
	}
	if size, _ := body["page_size"].(float64); size != 20 {
		t.Errorf("缺省 page_size = %v, want 20", body["page_size"])
	}
	total, ok := body["total"].(float64)
	if !ok || total < 0 || total != math.Trunc(total) {
		t.Errorf("total 须为非负整数, got %v (%T)", body["total"], body["total"])
	}
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("items 非数组: %T", body["items"])
	}
	allowed := make(map[string]bool, len(pr3MaterialCodes))
	for _, c := range pr3MaterialCodes {
		allowed[c] = true
	}
	for i, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Errorf("products items[%d] 非对象: %T", i, raw)
			continue
		}
		testkit.ExpectExactKeys(t, item, "product_id", "name", "pattern", "category", "thumbnail_url", "price_from")
		if id, _ := item["product_id"].(string); id == "" {
			t.Errorf("products items[%d] product_id 为空", i)
		}
		if code, _ := item["category"].(string); !allowed[code] {
			t.Errorf("products items[%d] category = %q，不在 PR3 L1 材质 code 内", i, code)
		}
		price, ok := item["price_from"].(string)
		if !ok {
			t.Errorf("products items[%d] price_from 非十进制字符串: %T", i, item["price_from"])
			continue
		}
		// 只验 GC26 规范形（整数位/小数位/前导零），不独立计价——那需要 SKU 与系数种子。
		testkit.ExpectDecimalString(t, price)
	}
}
