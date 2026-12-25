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

		// 编辑：skus[] 全量覆盖（PUT 覆盖语义）。
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/products/"+pf.ProductID, map[string]any{
			"name": pf.Name, "description": "", "category": "stoneware", "pattern": pf.Pattern,
			"featured": false,
			"skus": []map[string]any{
				{"shape_code": "bowls", "size_label": "7in", "base_price": "35.00", "moq": 3},
			},
		}, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPut, "/api/v1/admin/products/{id}")

		// 上下架（/status 覆盖语义，枚举 on_sale/off_shelf；draft 为创建默认态不可由本端点设置）。
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status",
			map[string]string{"status": "on_sale"}, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status",
			map[string]string{"status": "off_shelf"}, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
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
		_ = testkit.ReleasePresign(s.kit.Budget, s.admin.UserID)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/media")
	})

	t.Run("admin_coupons", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/coupon-templates?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-PROD", http.MethodGet, "/api/v1/admin/coupon-templates")

		tplID := s.createCouponTemplate(t, "ct-tpl2-"+s.f.ClientMsgID())
		s.bind(t, "E2E-CT-REST-PROD", http.MethodPost, "/api/v1/admin/coupon-templates")

		now := time.Now().UTC()
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/coupon-templates/"+tplID, map[string]any{
			"name": "ct-tpl2-upd-" + s.f.ClientMsgID(), "discount_rate": "0.20",
			"category_scope": []string{"bone-china"},
			"valid_from":     now.Add(-1 * time.Hour).Format(time.RFC3339),
			"valid_to":       now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope":   "all_customer",
		}, tplID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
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
		var regionReceipt struct {
			CouponIDs []string `json:"coupon_ids"`
		}
		testkit.DecodeJSON(t, resp, &regionReceipt)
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
