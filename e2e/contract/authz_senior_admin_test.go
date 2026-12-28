package contract

import (
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

func testSeniorAdminAllowedOperations(t *testing.T, s *contractSetup) {
	sa := s.fx.SeniorAdmin
	seen := map[string]bool{}
	mark := func(method, tmpl string) { seen[method+" "+tmpl] = true }
	do := func(method, path, tmpl string, body any, want int) {
		t.Helper()
		resp := s.do(t, sa, method, path, body, "")
		testkit.ExpectStatus(t, resp, want)
		if want == http.StatusNoContent {
			testkit.ExpectNoBody(t, resp)
		}
		mark(method, tmpl)
	}
	get := func(path, tmpl string) { do(http.MethodGet, path, tmpl, nil, http.StatusOK) }

	get("/api/v1/admin/certificates?page=1&page_size=20", "/api/v1/admin/certificates")
	get("/api/v1/admin/customers?page=1&page_size=20", "/api/v1/admin/customers")
	get("/api/v1/admin/customers/"+s.fx.CustomerA.UserID, "/api/v1/admin/customers/{id}")
	get("/api/v1/admin/employees?page=1&page_size=20", "/api/v1/admin/employees")
	get("/api/v1/admin/employees/options?role=inspector", "/api/v1/admin/employees/options")
	get("/api/v1/admin/employees/"+s.res.dispEmployee.UserID, "/api/v1/admin/employees/{id}")
	get("/api/v1/admin/suppliers?page=1&page_size=20", "/api/v1/admin/suppliers")
	// SA 探针同口径：列表项封闭清单逐行精确断言（§8.1 硬判据）。
	assertSupplierListItems(t, s.do(t, sa, http.MethodGet, "/api/v1/admin/suppliers?page=1&page_size=20", nil, ""))
	get("/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID, "/api/v1/admin/suppliers/{id}")

	cv, err := s.res.orderA.GetContract(s.ctx)
	if err != nil {
		t.Fatalf("SA 验签前置合同: %v", err)
	}
	sig, err := testkit.ContractSign(s.fx.CustomerA.RSAKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("SA 验签前置签名: %v", err)
	}
	do(http.MethodPost, "/api/v1/admin/certificates/verify", "/api/v1/admin/certificates/verify", map[string]string{
		"cert_id": s.fx.CustomerA.CertID, "document_hash": cv.DocumentHash, "signature": sig,
	}, http.StatusOK)
	do(http.MethodPost, "/api/v1/admin/certificates/"+s.res.dispCustomer.CertID+"/revoke",
		"/api/v1/admin/certificates/{cert_id}/revoke", nil, http.StatusNoContent)
	do(http.MethodPut, "/api/v1/admin/customers/"+s.res.dispCustomer2.UserID+"/sales",
		"/api/v1/admin/customers/{id}/sales", map[string]string{"sales_id": s.fx.SalesB.UserID}, http.StatusOK)
	if got := s.readBackCustomer(t, sa, s.res.dispCustomer2.UserID); got.SalesID == nil || *got.SalesID != s.fx.SalesB.UserID {
		t.Fatalf("SA 换绑未生效: sales_id=%v", got.SalesID)
	}

	newEmp, err := testkit.CreateEmployee(s.ctx, s.kit, sa, s.f, roleInspector, "ctsaemp", testkit.IdentitySpec{})
	if err != nil {
		t.Fatalf("SA 创建员工: %v", err)
	}
	mark(http.MethodPost, "/api/v1/admin/employees")
	if got := s.readBackEmployee(t, newEmp.UserID); got.Role != roleInspector || got.Status != "active" {
		t.Fatalf("SA 新建员工读回不符: role=%q status=%q", got.Role, got.Status)
	}
	empID := s.res.dispEmployee.UserID
	empName := "E2E SA Edited " + s.kit.RunID
	do(http.MethodPut, "/api/v1/admin/employees/"+empID, "/api/v1/admin/employees/{id}",
		map[string]any{"name": empName, "language": "fr"}, http.StatusOK)
	if got := s.readBackEmployee(t, empID); got.Name != empName || got.Language != "fr" {
		t.Fatalf("SA 编辑员工未生效: name=%q language=%q", got.Name, got.Language)
	}
	do(http.MethodPost, "/api/v1/admin/employees/"+empID+"/reset-password",
		"/api/v1/admin/employees/{id}/reset-password", nil, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/admin/employees/"+empID+"/status",
		"/api/v1/admin/employees/{id}/status", map[string]string{"status": "disabled"}, http.StatusOK)
	if got := s.readBackEmployee(t, empID); got.Status != "disabled" || got.DisabledAt == nil {
		t.Fatalf("SA 禁用员工未生效: status=%q disabled_at=%v", got.Status, got.DisabledAt)
	}
	do(http.MethodPost, "/api/v1/admin/employees/"+empID+"/status",
		"/api/v1/admin/employees/{id}/status", map[string]string{"status": "active"}, http.StatusOK)
	if got := s.readBackEmployee(t, empID); got.Status != "active" || got.DisabledAt != nil {
		t.Fatalf("SA 启用员工未生效: status=%q disabled_at=%v", got.Status, got.DisabledAt)
	}

	supID := s.res.dispSupplier.UserID
	supName := "E2E SA Supplier " + s.kit.RunID
	do(http.MethodPut, "/api/v1/admin/suppliers/"+supID, "/api/v1/admin/suppliers/{id}",
		map[string]any{"name": supName}, http.StatusOK)
	if got := s.readBackSupplier(t, supID); got.Name != supName {
		t.Fatalf("SA 供应商改名未生效: name=%q", got.Name)
	}
	pendingApprove := s.registerPendingSupplier(t)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+pendingApprove.userID+"/approve",
		"/api/v1/admin/suppliers/{id}/approve", nil, http.StatusNoContent)
	pendingReject := s.registerPendingSupplier(t)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+pendingReject.userID+"/reject",
		"/api/v1/admin/suppliers/{id}/reject", map[string]string{"reason": "SA reject " + s.kit.RunID}, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+supID+"/status",
		"/api/v1/admin/suppliers/{id}/status", map[string]string{"status": "disabled"}, http.StatusNoContent)
	if got := s.readBackSupplier(t, supID); got.Status != "disabled" {
		t.Fatalf("SA 停用供应商未生效: status=%q", got.Status)
	}
	do(http.MethodPost, "/api/v1/admin/suppliers/"+supID+"/status",
		"/api/v1/admin/suppliers/{id}/status", map[string]string{"status": "active"}, http.StatusNoContent)
	if got := s.readBackSupplier(t, supID); got.Status != "active" {
		t.Fatalf("SA 启用供应商未生效: status=%q", got.Status)
	}
	glass := testkit.Tag{Category: "glass", QualityStandard: 2}
	do(http.MethodPut, "/api/v1/admin/suppliers/"+supID+"/tags",
		"/api/v1/admin/suppliers/{id}/tags", map[string]any{"category": "glass", "quality_standard": 2}, http.StatusOK)
	if got := s.readBackSupplier(t, supID); !hasSupplierTag(got.Tags, glass) {
		t.Fatalf("SA 供应商标签 upsert 未生效: %v", got.Tags)
	}
	do(http.MethodDelete, "/api/v1/admin/suppliers/"+supID+"/tags/glass",
		"/api/v1/admin/suppliers/{id}/tags/{category}", nil, http.StatusOK)
	if got := s.readBackSupplier(t, supID); hasSupplierTag(got.Tags, glass) {
		t.Fatalf("SA 供应商标签删除未生效: %v", got.Tags)
	}

	get("/api/v1/admin/products?page=1&page_size=20", "/api/v1/admin/products")
	get("/api/v1/admin/products/"+s.res.product.ProductID, "/api/v1/admin/products/{id}")
	pf, err := testkit.CreateProductFlow(s.ctx, s.kit, sa, s.f, testkit.ProductSpec{
		Category: "stoneware", Pattern: "ct-sa-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "bowls", SizeLabel: "6in", BasePrice: "30.00", Moq: 2}},
	})
	if err != nil {
		t.Fatalf("SA 创建产品: %v", err)
	}
	mark(http.MethodPost, "/api/v1/admin/products")
	do(http.MethodPut, "/api/v1/admin/products/"+pf.ProductID, "/api/v1/admin/products/{id}", map[string]any{
		"name": pf.Name, "description": "", "category": "stoneware", "pattern": pf.Pattern, "featured": false,
		"skus": []map[string]any{{"shape_code": "bowls", "size_label": "7in", "base_price": "35.00", "moq": 3}},
	}, http.StatusOK)
	edited, err := testkit.GetAdminProduct(s.ctx, s.kit, sa, pf.ProductID)
	if err != nil {
		t.Fatalf("SA 编辑产品后读回: %v", err)
	}
	if len(edited.Skus) != 1 || edited.Skus[0].SizeLabel != "7in" || edited.Skus[0].BasePrice != "35.00" || edited.Skus[0].Moq != 3 {
		t.Fatalf("SA 编辑产品未生效: skus=%+v", edited.Skus)
	}
	for _, status := range []string{"on_sale", "off_shelf"} {
		do(http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status", "/api/v1/admin/products/{id}/status",
			map[string]string{"status": status}, http.StatusOK)
		got, err := testkit.GetAdminProduct(s.ctx, s.kit, sa, pf.ProductID)
		if err != nil {
			t.Fatalf("SA 切换 %s 后读回: %v", status, err)
		}
		if got.Status != status {
			t.Fatalf("SA 切换上架状态未生效: want %q got %q", status, got.Status)
		}
	}
	do(http.MethodDelete, "/api/v1/admin/products/"+pf.ProductID, "/api/v1/admin/products/{id}", nil, http.StatusNoContent)
	if _, err := testkit.UploadMediaOK(s.ctx, s.kit, sa, "product-media", s.res.product.ProductID,
		"gallery", "gallery-ok-2.jpg", "image/jpeg"); err != nil {
		t.Fatalf("SA 媒体链路: %v", err)
	}
	mark(http.MethodPost, "/api/v1/admin/media/presign")
	mark(http.MethodPost, "/api/v1/admin/media")

	newTemplate := func(label string) string {
		t.Helper()
		now := time.Now().UTC()
		resp := s.do(t, sa, http.MethodPost, "/api/v1/admin/coupon-templates", map[string]any{
			"name": label + s.f.ClientMsgID(), "discount_rate": "0.10", "category_scope": []string{"bone-china"},
			"valid_from": now.Add(-time.Hour).Format(time.RFC3339), "valid_to": now.Add(24 * time.Hour).Format(time.RFC3339),
			"target_scope": "all_customer",
		}, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		id, _ := mapOf(t, resp)["id"].(string)
		if id == "" {
			t.Fatal("SA 券模板响应缺 id")
		}
		mark(http.MethodPost, "/api/v1/admin/coupon-templates")
		return id
	}
	get("/api/v1/admin/coupon-templates?page=1&page_size=20", "/api/v1/admin/coupon-templates")
	tplID := newTemplate("ct-sa-tpl-")
	do(http.MethodPut, "/api/v1/admin/coupon-templates/"+tplID, "/api/v1/admin/coupon-templates/{id}", map[string]any{
		"name": "ct-sa-tpl-updated-" + s.f.ClientMsgID(), "discount_rate": "0.20", "category_scope": []string{"bone-china"},
		"valid_from": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"valid_to":   time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "target_scope": "all_customer",
	}, http.StatusOK)
	tpl := s.readBackCouponTemplate(t, tplID)
	// discount_rate 是 DECIMAL(4,3)（PR12）：提交 "0.20"、读回 "0.200"，须按数值比较。
	rate, _ := tpl["discount_rate"].(string)
	testkit.ExpectRatioEqual(t, rate, "0.20")
	do(http.MethodPost, "/api/v1/admin/coupons/issue", "/api/v1/admin/coupons/issue", map[string]any{
		"template_id": tplID, "customer_ids": []string{s.fx.CustomerA.UserID},
	}, http.StatusOK)
	get("/api/v1/admin/coupons/stats", "/api/v1/admin/coupons/stats")
	get("/api/v1/admin/coupons/usages?page=1&page_size=20", "/api/v1/admin/coupons/usages")
	deleteTpl := newTemplate("ct-sa-delete-")
	do(http.MethodDelete, "/api/v1/admin/coupon-templates/"+deleteTpl, "/api/v1/admin/coupon-templates/{id}", nil, http.StatusNoContent)

	get("/api/v1/orders?page=1&page_size=20", "/api/v1/orders")
	get("/api/v1/orders/"+s.res.orderA.OrderID, "/api/v1/orders/{id}")
	get("/api/v1/orders/"+s.res.orderA.OrderID+"/payments/latest", "/api/v1/orders/{id}/payments/latest")
	s.ensureSourcing(t)
	do(http.MethodPut, "/api/v1/orders/"+s.res.sourcingOf.OrderID+"/assignment", "/api/v1/orders/{id}/assignment",
		map[string]string{"inspector_id": s.fx.Inspector.UserID}, http.StatusOK)
	cancelOrder := s.newOrder(t, s.fx.CustomerA, s.res.product)
	do(http.MethodPost, "/api/v1/orders/"+cancelOrder.OrderID+"/cancel", "/api/v1/orders/{id}/cancel", nil, http.StatusOK)

	get("/api/v1/sourcing?page=1&page_size=20", "/api/v1/sourcing")
	get("/api/v1/sourcing/"+s.res.sourcingID, "/api/v1/sourcing/{id}")
	get("/api/v1/sourcing/suppliers?page=1&page_size=20", "/api/v1/sourcing/suppliers")
	get("/api/v1/sourcing/suppliers/stats", "/api/v1/sourcing/suppliers/stats")
	get("/api/v1/admin/audit-logs?page=1&page_size=20", "/api/v1/admin/audit-logs")
	get("/api/v1/dashboard", "/api/v1/dashboard")
	get("/api/v1/admin/ops/payment-reopen-exhausted?page=1&page_size=20", "/api/v1/admin/ops/payment-reopen-exhausted")
	get("/api/v1/admin/ops/saga-compensations?page=1&page_size=20", "/api/v1/admin/ops/saga-compensations")
	get("/api/v1/admin/ops/stuck-orders?page=1&page_size=20", "/api/v1/admin/ops/stuck-orders")
	for _, svc := range deadLetterServices {
		get("/api/v1/admin/ops/"+svc+"/dead-letters?page=1&page_size=20", "/api/v1/admin/ops/"+svc+"/dead-letters")
	}

	blocked := map[string]bool{
		"POST /api/v1/admin/ops/saga-compensations/{id}/replay": true,
		"POST /api/v1/admin/ops/stuck-orders/{id}/finish":       true,
		"POST /api/v1/orders/{id}/shipment":                     true,
		"POST /api/v1/orders/{id}/shipment/bl":                  true,
		"POST /api/v1/orders/{id}/media/presign":                true,
		"GET /api/v1/orders/{id}/media/download":                true,
		"POST /api/v1/sourcing/{id}/select":                     true,
	}
	for _, svc := range deadLetterServices {
		blocked["POST /api/v1/admin/ops/"+svc+"/dead-letters/{id}/replay"] = true
	}
	for _, op := range allOpRoles() {
		hasAdmin := false
		for _, role := range op.roles {
			hasAdmin = hasAdmin || role == roleAdmin
		}
		if !hasAdmin || op.isPublic() {
			continue
		}
		key := op.method + " " + op.tmpl
		if !seen[key] && !blocked[key] {
			t.Errorf("senior_admin 未执行真实成功探针: %s", key)
		}
	}
}
