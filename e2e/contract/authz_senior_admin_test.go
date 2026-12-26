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

	if _, err := testkit.CreateEmployee(s.ctx, s.kit, sa, s.f, roleInspector, "ctsaemp", testkit.IdentitySpec{}); err != nil {
		t.Fatalf("SA 创建员工: %v", err)
	}
	mark(http.MethodPost, "/api/v1/admin/employees")
	do(http.MethodPut, "/api/v1/admin/employees/"+s.res.dispEmployee.UserID, "/api/v1/admin/employees/{id}",
		map[string]any{"name": "E2E SA Edited " + s.kit.RunID, "language": "fr"}, http.StatusOK)
	do(http.MethodPost, "/api/v1/admin/employees/"+s.res.dispEmployee.UserID+"/reset-password",
		"/api/v1/admin/employees/{id}/reset-password", nil, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/admin/employees/"+s.res.dispEmployee.UserID+"/status",
		"/api/v1/admin/employees/{id}/status", map[string]string{"status": "disabled"}, http.StatusOK)
	do(http.MethodPost, "/api/v1/admin/employees/"+s.res.dispEmployee.UserID+"/status",
		"/api/v1/admin/employees/{id}/status", map[string]string{"status": "active"}, http.StatusOK)

	do(http.MethodPut, "/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID, "/api/v1/admin/suppliers/{id}",
		map[string]any{"name": "E2E SA Supplier " + s.kit.RunID}, http.StatusOK)
	pendingApprove := s.registerPendingSupplier(t)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+pendingApprove.userID+"/approve",
		"/api/v1/admin/suppliers/{id}/approve", nil, http.StatusNoContent)
	pendingReject := s.registerPendingSupplier(t)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+pendingReject.userID+"/reject",
		"/api/v1/admin/suppliers/{id}/reject", map[string]string{"reason": "SA reject " + s.kit.RunID}, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID+"/status",
		"/api/v1/admin/suppliers/{id}/status", map[string]string{"status": "disabled"}, http.StatusNoContent)
	do(http.MethodPost, "/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID+"/status",
		"/api/v1/admin/suppliers/{id}/status", map[string]string{"status": "active"}, http.StatusNoContent)
	do(http.MethodPut, "/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID+"/tags",
		"/api/v1/admin/suppliers/{id}/tags", map[string]any{"category": "glass", "quality_standard": 2}, http.StatusOK)
	do(http.MethodDelete, "/api/v1/admin/suppliers/"+s.res.dispSupplier.UserID+"/tags/glass",
		"/api/v1/admin/suppliers/{id}/tags/{category}", nil, http.StatusOK)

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
	do(http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status", "/api/v1/admin/products/{id}/status",
		map[string]string{"status": "on_sale"}, http.StatusOK)
	do(http.MethodPost, "/api/v1/admin/products/"+pf.ProductID+"/status", "/api/v1/admin/products/{id}/status",
		map[string]string{"status": "off_shelf"}, http.StatusOK)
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
