package resilience

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 11 类 product-svc：券模板/发放、媒体、产品。

func behaviorProduct(t *testing.T, s *rsSetup) {
	ctx, kit, obs := s.ctx, s.kit, s.obs
	admin := s.admin
	now := time.Now().UTC()
	tplFields := func(name string) map[string]any {
		return map[string]any{
			"name": name, "discount_rate": "0.5", "category_scope": []string{"bone-china"},
			"valid_from": now.Add(-time.Hour).Format(time.RFC3339), "valid_to": now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope": "all_customer",
		}
	}
	createTpl := func(name string) string {
		body, _ := json.Marshal(tplFields(name))
		r, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r, http.StatusOK)
		var v struct {
			ID string `json:"id"`
		}
		testkit.DecodeJSON(t, r, &v)
		return v.ID
	}

	// ① 券模板 name 唯一：重名 409，不新增行。
	// 「不重复发事件与通知」为空要求：product-svc 无任何 outbox 发布调用点（internal/event/publisher.go
	// 的 EventPublisher 未被业务代码调用），建模板也不发通知——核对：
	// grep -rn "event\.[A-Z][A-Za-z]*(" services/product-svc/internal/ --include=*.go（无业务调用点）。
	t.Run("post_admin_coupon_templates", func(t *testing.T) {
		name := "rsb-tpl-" + s.f.ClientMsgID()
		createTpl(name)
		body, _ := json.Marshal(tplFields(name))
		r2, err := admin.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/coupon-templates", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}})
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if count, err := obs.CouponTemplateCountByName(ctx, name); err != nil || count != 1 {
			t.Fatalf("重名重放后模板行数应恰 1: count=%d err=%v", count, err)
		}
	})

	// ② 券模板 PUT 全量覆盖：同值重放 200。
	t.Run("put_admin_coupon_templates_id", func(t *testing.T) {
		id := createTpl("rsb-tplput-" + s.f.ClientMsgID())
		wantName := "rsb-tplput-renamed-" + s.f.ClientMsgID()
		body, _ := json.Marshal(tplFields(wantName))
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/coupon-templates/" + id, Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(tplFields("rsb-tplput-audit-" + s.f.ClientMsgID()))
		positive, err := admin.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, id, replay, positive)
		if gotName, err := obs.CouponTemplateNameByID(ctx, id); err != nil || gotName != wantName {
			t.Fatalf("同值券模板编辑重放后读回名称不符: got=%q want=%q err=%v", gotName, wantName, err)
		}
	})

	// ③ 券模板软删：重复删除按状态机核对。
	t.Run("delete_admin_coupon_templates_id", func(t *testing.T) {
		id := createTpl("rsb-tpldel-" + s.f.ClientMsgID())
		spec := testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/coupon-templates/" + id, BusinessID: id}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		// 已软删再删 → 204 幂等 no-op（软删覆盖语义）。
		testkit.ExpectStatus(t, r2, http.StatusNoContent)
	})

	// 声明：admin 发券无幂等键，每次按新发放处理。
	t.Run("post_admin_coupons_issue", func(t *testing.T) {
		cust := s.customer(t, "rsb-ci", "")
		id := createTpl("rsb-issue-" + s.f.ClientMsgID())
		body, _ := json.Marshal(map[string]any{"template_id": id, "customer_ids": []string{cust.UserID}})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/coupons/issue", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id}
		ids := map[string]bool{}
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			var v struct {
				CouponIDs []string `json:"coupon_ids"`
			}
			testkit.DecodeJSON(t, r, &v)
			for _, c := range v.CouponIDs {
				ids[c] = true
			}
		}
		if len(ids) != 2 {
			t.Fatalf("两次发放应产生 2 张不同券（无幂等键）: %d", len(ids))
		}
		if count, err := obs.CouponInstanceCountByTemplate(ctx, id); err != nil || count != 2 {
			t.Fatalf("admin 重复发放后模板实例应恰 2 张: count=%d err=%v", count, err)
		}
	})

	// 声明：sales 发券无幂等键，按新发放处理。
	t.Run("post_sales_coupons_issue", func(t *testing.T) {
		sales := s.sales(t, "rsb-si-sales")
		cust := s.customer(t, "rsb-si", sales.EmployeeNo)
		id := createTpl("rsb-sissue-" + s.f.ClientMsgID())
		body, _ := json.Marshal(map[string]any{"template_id": id, "customer_id": cust.UserID})
		ids := map[string]bool{}
		for i := 0; i < 2; i++ {
			r, err := sales.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/sales/coupons/issue", Body: body,
				Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: id})
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			var v struct {
				CouponID string `json:"coupon_id"`
			}
			testkit.DecodeJSON(t, r, &v)
			if v.CouponID == "" {
				t.Fatalf("sales 发券应返回 coupon_id")
			}
			ids[v.CouponID] = true
		}
		if len(ids) != 2 {
			t.Fatalf("sales 同体重复试发应产生 2 张不同券: %d", len(ids))
		}
		if count, err := obs.CouponInstanceCountByTemplate(ctx, id); err != nil || count != 2 {
			t.Fatalf("sales 重复试发后模板实例应恰 2 张: count=%d err=%v", count, err)
		}
	})

	// 声明：admin 预签名天然非幂等，每次新 object_key。
	t.Run("post_admin_media_presign", func(t *testing.T) {
		pf := s.newProduct(t, "100.00", 1)
		keys := map[string]bool{}
		for i := 0; i < 2; i++ {
			pr, err := testkit.PresignMedia(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "image/jpeg")
			if err != nil {
				t.Fatal(err)
			}
			keys[pr.ObjectKey] = true
			if err := testkit.ReleasePresign(kit.Budget, admin.UserID); err != nil {
				t.Fatalf("释放预签名在飞配额: %v", err)
			}
		}
		if len(keys) != 2 {
			t.Fatalf("两次预签名应不同 object_key（天然非幂等）: %d", len(keys))
		}
	})

	// ① media object_key PK：同 key 重复回流不新增行。
	// 「不重复发事件与通知」为空要求：product-svc 无任何 outbox 发布调用点（同上）。
	t.Run("post_admin_media", func(t *testing.T) {
		pf := s.newProduct(t, "100.00", 1)
		mr, err := testkit.UploadMediaOK(ctx, kit, admin, "product-media", pf.ProductID, "gallery", "gallery-ok-1.jpg", "image/jpeg")
		if err != nil {
			t.Fatal(err)
		}
		// 同 object_key 再次回流 → 200 返回既有对象且不新增行（PK 兜底）。
		r2, err := testkit.SubmitMedia(ctx, kit, admin, "product-media", pf.ProductID, "gallery", mr.ObjectKey)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		var replay struct {
			ObjectKey string `json:"object_key"`
		}
		testkit.DecodeJSON(t, r2, &replay)
		if replay.ObjectKey != mr.ObjectKey {
			t.Fatalf("重复回流应返回同一 object_key: got=%s want=%s", replay.ObjectKey, mr.ObjectKey)
		}
		if count, err := obs.MediaCountByObjectKey(ctx, mr.ObjectKey); err != nil || count != 1 {
			t.Fatalf("重复回流后媒体行应恰 1: count=%d err=%v", count, err)
		}
	})

	// 声明：admin 建产品无幂等键，重复提交按新建处理。
	t.Run("post_admin_products", func(t *testing.T) {
		spec := testkit.ProductSpec{
			Category: "bone-china", Pattern: "rsb-prod-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "100.00", Moq: 1}},
		}
		ids := map[string]bool{}
		for i := 0; i < 2; i++ {
			pf, err := testkit.CreateProductFlow(ctx, kit, admin, s.f, spec)
			if err != nil {
				t.Fatal(err)
			}
			ids[pf.ProductID] = true
		}
		if len(ids) != 2 {
			t.Fatalf("同体重复建产品应 2 个不同 product_id（无幂等键）: %d", len(ids))
		}
		if count, err := obs.ProductCountByPattern(ctx, spec.Pattern); err != nil || count != 2 {
			t.Fatalf("同体重复建产品后花色行数应恰 2: count=%d err=%v", count, err)
		}
	})

	// ② 产品 PUT 全量覆盖：同值重放 200。
	t.Run("put_admin_products_id", func(t *testing.T) {
		pf := s.newProduct(t, "100.00", 1)
		body, _ := json.Marshal(map[string]any{
			"name": "rsb prod renamed", "description": "d", "category": "bone-china", "pattern": pf.Pattern,
			"skus": []map[string]any{{"sku_id": pf.Skus[0].SKUID, "shape_code": "plates", "size_label": "10in", "base_price": "100.00", "moq": 1}},
		})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/admin/products/" + pf.ProductID, Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: pf.ProductID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]any{
			"name": "rsb product audit marker", "description": "d", "category": "bone-china", "pattern": pf.Pattern,
			"skus": []map[string]any{{"sku_id": pf.Skus[0].SKUID, "shape_code": "plates", "size_label": "10in", "base_price": "100.00", "moq": 1}},
		})
		positive, err := admin.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, pf.ProductID, replay, positive)
		got, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID)
		if err != nil || got.Name != "rsb prod renamed" {
			t.Fatalf("同值产品编辑重放后读回名称不符: got=%q err=%v", got.Name, err)
		}
	})

	// ③ 产品删除：重复删除按状态机核对。
	t.Run("delete_admin_products_id", func(t *testing.T) {
		pf, err := testkit.CreateProductFlow(ctx, kit, admin, s.f, testkit.ProductSpec{
			Category: "bone-china", Pattern: "rsb-pdel-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "10in", BasePrice: "100.00", Moq: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		spec := testkit.RequestSpec{Method: http.MethodDelete, Path: "/api/v1/admin/products/" + pf.ProductID, BusinessID: pf.ProductID}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusNoContent)
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		// 已删除再删 → 404（资源不存在）。
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	})

	// ② 产品 /status 覆盖：同值重放 200。
	t.Run("post_admin_products_id_status", func(t *testing.T) {
		pf := s.newProduct(t, "100.00", 1)
		body, _ := json.Marshal(map[string]string{"status": "off_shelf"})
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/products/" + pf.ProductID + "/status", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: pf.ProductID}
		var replay *testkit.RawResponse
		for i := 0; i < 2; i++ {
			r, err := admin.Do(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
			replay = r
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"status": "on_sale"})
		positive, err := admin.Do(ctx, changedSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, positive, http.StatusOK)
		restored, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, restored, http.StatusOK)
		s.expectNoAuditForReplay(t, pf.ProductID, replay, positive)
		got, err := testkit.GetAdminProduct(ctx, kit, admin, pf.ProductID)
		if err != nil || got.Status != "off_shelf" {
			t.Fatalf("同值 /status 重放后应 off_shelf: %+v err=%v", got, err)
		}
	})
}
