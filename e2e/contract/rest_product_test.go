package contract

import (
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §9.2 product-svc（含优惠券）的 PR 可达 operation 真实功能用例。
// DELETE 产品 / DELETE 券模板属 204 清单，由 restSuccessCodes 承担。

func restProductOps(t *testing.T, s *contractSetup) {
	t.Run("public_read", func(t *testing.T) {
		resp := s.doAnon(t, http.MethodGet, "/api/v1/products?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PUB", http.MethodGet, "/api/v1/products")

		resp = s.doAnon(t, http.MethodGet, "/api/v1/products/"+s.res.product.ProductID, nil, s.res.product.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PUB", http.MethodGet, "/api/v1/products/{id}")

		resp = s.doAnon(t, http.MethodGet, "/api/v1/categories", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		cats := arrayOf(t, resp)
		if len(cats) != 5 {
			t.Fatalf("categories 固定 5 个 L1 材质, got %d", len(cats))
		}
		for _, c := range cats {
			testkit.ExpectExactKeys(t, c.(map[string]any), "id", "code", "name")
		}
		s.bind(t, "E2E-CT-REST-PUB", http.MethodGet, "/api/v1/categories")

		resp = s.doAnon(t, http.MethodGet, "/api/v1/promotions", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PUB", http.MethodGet, "/api/v1/promotions")
	})

	t.Run("coupons_available", func(t *testing.T) {
		resp := s.do(t, s.fx.CustomerA, http.MethodGet, "/api/v1/coupons/available", nil, s.fx.CustomerA.UserID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// 全量返回（不分页），本轮发放的券必须在列。
		items := arrayOf(t, resp)
		found := false
		for _, it := range items {
			row := it.(map[string]any)
			if row["coupon_id"] == s.res.couponID {
				found = true
			}
		}
		if !found {
			t.Fatal("本轮发放的券应在可用券列表（按本轮 ID 定位，纪律 3）")
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/coupons/available")
	})

	t.Run("admin_products", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/products?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/products")

		pid := s.res.product.ProductID
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/admin/products/"+pid, nil, pid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/products/{id}")

		// 创建（天然非幂等，§九⑧ 例外）。
		pf, err := testkit.CreateProductFlow(s.ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
			Category: "stoneware", Pattern: "ct-new-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "30.00", Moq: 2}},
		})
		if err != nil {
			t.Fatalf("创建产品: %v", err)
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/products")

		// 编辑：skus[] 全量覆盖（PUT 覆盖语义）。读回须恰为提交的那一个 SKU，基本信息列不变。
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/products/"+pf.ProductID, map[string]any{
			"name": pf.Name, "description": "", "category": "stoneware", "pattern": pf.Pattern,
			"featured": false,
			"skus": []map[string]any{
				{"shape_code": "bowls", "size_label": "7in", "base_price": "35.00", "moq": 3},
			},
		}, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		edited, err := testkit.GetAdminProduct(s.ctx, s.kit, s.admin, pf.ProductID)
		if err != nil {
			t.Fatalf("编辑后读回: %v", err)
		}
		if edited.Name != pf.Name || edited.Category != "stoneware" || edited.Pattern != pf.Pattern || edited.Featured {
			t.Fatalf("产品基本信息被编辑请求改写: name=%q category=%q pattern=%q featured=%t",
				edited.Name, edited.Category, edited.Pattern, edited.Featured)
		}
		if len(edited.Skus) != 1 {
			t.Fatalf("skus[] 应为全量覆盖后的 1 个, got %d", len(edited.Skus))
		}
		if sk := edited.Skus[0]; sk.ShapeCode != "bowls" || sk.SizeLabel != "7in" || sk.BasePrice != "35.00" || sk.Moq != 3 {
			t.Fatalf("SKU 编辑未生效: %+v", sk)
		}
		if edited.Status != pf.Status {
			t.Fatalf("编辑不得改变上架状态: before=%q after=%q", pf.Status, edited.Status)
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPut, "/api/v1/admin/products/{id}")

		// 上下架（/status 覆盖语义，枚举 on_sale/off_shelf；draft 为创建默认态不可由本端点设置）。
		// 每次切换后读回 status，确认落库态与请求一致。
		for _, status := range []string{"on_sale", "off_shelf"} {
			resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status",
				map[string]string{"status": status}, pf.ProductID)
			testkit.ExpectStatus(t, resp, http.StatusOK)
			got, err := testkit.GetAdminProduct(s.ctx, s.kit, s.admin, pf.ProductID)
			if err != nil {
				t.Fatalf("切换 %s 后读回: %v", status, err)
			}
			if got.Status != status {
				t.Fatalf("上架状态未生效: want %q got %q", status, got.Status)
			}
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/products/{id}/status")
	})

	t.Run("admin_media", func(t *testing.T) {
		// 宣传位图：预签名 → 直传 → 回流（公开读，/promotions 数据源）。
		pr, err := testkit.PresignMedia(s.ctx, s.kit, s.admin, "promotion-media", "", "gallery", "image/jpeg")
		if err != nil {
			t.Fatalf("宣传位预签名: %v", err)
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/media/presign")
		data, err := testkit.ReadAsset(s.kit, "promo-ok-1.jpg")
		if err != nil {
			t.Fatalf("读资产: %v", err)
		}
		putStatus, err := testkit.PutPresigned(s.ctx, pr.UploadURL, "image/jpeg", data)
		if err != nil || putStatus != http.StatusOK {
			t.Fatalf("直传: status=%d err=%v", putStatus, err)
		}
		resp, err := testkit.SubmitMedia(s.ctx, s.kit, s.admin, "promotion-media", "", "gallery", pr.ObjectKey)
		if err != nil {
			t.Fatalf("回流: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// §9.2 回流响应（封闭清单，按 kind 二选一）：gallery → 4 键；promotion-media 仅 gallery。
		mr := mapOf(t, resp)
		testkit.ExpectExactKeys(t, mr, "object_key", "thumbnail_object_key", "thumbnail_url", "usable")
		if mr["usable"] != true {
			t.Fatalf("合规回流应 usable=true: %v", mr["usable"])
		}
		if err := testkit.ReleasePresign(s.kit.Budget, s.admin.UserID); err != nil {
			t.Fatalf("释放预签名预算: %v", err)
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/media")
	})

	t.Run("admin_coupons", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/coupon-templates?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/coupon-templates")

		tplID := s.createCouponTemplate(t, "ct-tpl2-"+s.f.ClientMsgID())
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/coupon-templates")

		// 编辑（PUT 覆盖语义）后经列表读回：名称与折扣率须是提交值。
		newName := "ct-tpl2-upd-" + s.f.ClientMsgID()
		now := time.Now().UTC()
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/coupon-templates/"+tplID, map[string]any{
			"name": newName, "discount_rate": "0.20",
			"category_scope": []string{"bone-china"},
			"valid_from":     now.Add(-1 * time.Hour).Format(time.RFC3339),
			"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope":   "all_customer",
		}, tplID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		tpl := s.readBackCouponTemplate(t, tplID)
		if tpl["name"] != newName || tpl["target_scope"] != "all_customer" {
			t.Fatalf("券模板编辑未生效: name=%v target_scope=%v", tpl["name"], tpl["target_scope"])
		}
		// discount_rate 是 DECIMAL(4,3)（PR12）：提交 "0.20"、列表读回 "0.200"，须按数值比较。
		rate, _ := tpl["discount_rate"].(string)
		testkit.ExpectRatioEqual(t, rate, "0.20")
		if err := s.kit.VerifyL18Audit(s.ctx, "券模板编辑审计", tplID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "product-svc", "action": "coupon_template_update", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("coupon_template_update 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPut, "/api/v1/admin/coupon-templates/{id}")

		// 发放（无幂等键，按新发放处理，§九⑧ 例外）。
		cid := s.issueCoupon(t, tplID, s.fx.CustomerB.UserID)
		if cid == "" {
			t.Fatal("发券缺 coupon_id")
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/coupons/issue")

		// 区域缺省发放必须经过 user ListUserIDsByRole 的真实目录解析；按模板与本轮客户定位。
		regionTpl := s.createCouponTemplateScoped(t, "ct-region-"+s.f.ClientMsgID(), []string{"bone-china"})
		now = time.Now().UTC()
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/coupon-templates/"+regionTpl, map[string]any{
			"name": "ct-region-target-" + s.f.ClientMsgID(), "discount_rate": "0.10", "category_scope": []string{"bone-china"},
			"valid_from": now.Add(-time.Hour).Format(time.RFC3339), "valid_to": now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope": "region", "region_scope": []int{s.fx.CustomerA.RegionID},
		}, regionTpl)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupons/issue", map[string]any{
			"template_id": regionTpl,
		}, s.fx.CustomerA.UserID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// §9.2 发券响应（封闭清单）：{issued_count, coupon_ids[]}。
		regionMap := mapOf(t, resp)
		testkit.ExpectExactKeys(t, regionMap, "issued_count", "coupon_ids")
		var regionReceipt struct {
			IssuedCount int      `json:"issued_count"`
			CouponIDs   []string `json:"coupon_ids"`
		}
		testkit.DecodeJSON(t, resp, &regionReceipt)
		if regionReceipt.IssuedCount != len(regionReceipt.CouponIDs) {
			t.Fatalf("issued_count=%d 与 coupon_ids 长度 %d 不一致", regionReceipt.IssuedCount, len(regionReceipt.CouponIDs))
		}
		issued := map[string]bool{}
		for _, id := range regionReceipt.CouponIDs {
			issued[id] = true
		}
		if err := s.kit.Eventually(s.ctx, "区域发券目录解析", s.fx.CustomerA.UserID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			available := s.do(t, s.fx.CustomerA, http.MethodGet, "/api/v1/coupons/available", nil, s.fx.CustomerA.UserID)
			testkit.ExpectStatus(t, available, http.StatusOK)
			for _, item := range arrayOf(t, available) {
				row := item.(map[string]any)
				couponID, _ := row["coupon_id"].(string)
				if row["template_id"] == regionTpl && issued[couponID] {
					return true, "本轮客户在区域发放回执内", nil
				}
			}
			return false, "目标客户的区域券未到达", nil
		}); err != nil {
			t.Fatalf("区域发券: %v", err)
		}

		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/admin/coupons/stats", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// §9.2 coupons/stats 响应（封闭清单）：{items:[{template_id, issued_count, used_count, expired_count}], total, page, page_size}。
		statsMap := mapOf(t, resp)
		testkit.ExpectExactKeys(t, statsMap, "items", "total", "page", "page_size")
		statItems := itemsOf(t, resp)
		if len(statItems) == 0 {
			t.Fatal("本轮已建券模板并发放，券统计 items 不应为空（否则精确键集合断言空转）")
		}
		for _, it := range statItems {
			testkit.ExpectExactKeys(t, it.(map[string]any),
				"template_id", "issued_count", "used_count", "expired_count")
		}
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/coupons/stats")

		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/admin/coupons/usages?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/coupons/usages")
	})

	t.Run("sales_coupons", func(t *testing.T) {
		resp := s.do(t, s.fx.SalesA, http.MethodGet, "/api/v1/sales/coupon-templates?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/sales/coupon-templates")

		// 销售定向发券给本人绑定客户（CustomerA 归 SalesA）：单发 {template_id, customer_id} → {coupon_id}。
		tplID := s.createCouponTemplate(t, "ct-sales-tpl-"+s.f.ClientMsgID())
		body := map[string]any{"template_id": tplID, "customer_id": s.fx.CustomerA.UserID}
		resp = s.do(t, s.fx.SalesA, http.MethodPost, "/api/v1/sales/coupons/issue", body, s.fx.CustomerA.UserID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectExactKeys(t, mapOf(t, resp), "coupon_id")
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/sales/coupons/issue")
	})
}
