package contract

import (
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §9.1 user-svc 的 PR 可达 operation 真实功能用例（204 清单由 restSuccessCodes 承担）。
// 封闭清单字段集的精确断言由 ./journey IDN-008 承担（03 §8.1），此处只验功能与成功码。

func restUserOps(t *testing.T, s *contractSetup) {
	fx := s.fx

	t.Run("auth_login_refresh_me", func(t *testing.T) {
		// 登录（公开）：用一次性客户的已知口令。
		cust := s.res.dispCustomer
		loginResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": cust.Email, "password": cust.PasswordValue()}, "")
		testkit.ExpectStatus(t, loginResp, http.StatusOK)
		access, refresh, err := testkit.DecodeTokens(loginResp)
		if err != nil || access == "" || refresh == "" {
			t.Fatalf("登录响应缺双 token: %v", err)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/auth/login")

		// 刷新（公开）：rotation 后新双 token。
		refResp, err := testkit.RefreshRaw(s.ctx, s.kit, refresh)
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
		testkit.ExpectStatus(t, refResp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/auth/refresh")

		// users/me（登录）。
		meResp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/users/me", nil, fx.CustomerA.UserID)
		testkit.ExpectStatus(t, meResp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/users/me")

		// challenge（公开）。
		nonceID, nonce := s.challenge(t)
		if nonceID == "" || nonce == "" {
			t.Fatal("challenge 缺字段")
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/auth/challenge")
	})

	t.Run("me_name_and_reissue", func(t *testing.T) {
		cust := s.res.dispCustomer
		newName := "E2E Renamed " + s.kit.RunID
		resp := s.do(t, cust, http.MethodPut, "/api/v1/users/me/name", map[string]string{"name": newName}, cust.UserID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if err := s.kit.VerifyL18Audit(s.ctx, "本人改名审计", cust.UserID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "user-svc", "action": "user_name_changed", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("user_name_changed 审计未命中: %v", err)
		}
		me, err := cust.Me(s.ctx)
		if err != nil {
			t.Fatalf("改名后读回 users/me: %v", err)
		}
		if me.Name != newName || me.UserID != cust.UserID {
			t.Fatalf("改名未生效或改到了别人: name=%q user_id=%s", me.Name, me.UserID)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPut, "/api/v1/users/me/name")

		// 证书补发：新 RSA + 新 PoP（U4）。补发后旧证吊销，更新句柄供后续吊销用例。
		key, err := testkit.GenerateRSAKey(2048)
		if err != nil {
			t.Fatalf("RSA: %v", err)
		}
		pem, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
		if err != nil {
			t.Fatalf("PEM: %v", err)
		}
		nonceID, nonce := s.challenge(t)
		sig, err := testkit.PoPSign(key, cust.Email, pem, nonce)
		if err != nil {
			t.Fatalf("PoP: %v", err)
		}
		resp = s.do(t, cust, http.MethodPost, "/api/v1/users/me/certificate/reissue",
			map[string]string{"public_key_pem": pem, "nonce_id": nonceID, "pop_signature": sig}, cust.UserID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		var out struct {
			CertID string `json:"cert_id"`
		}
		testkit.DecodeJSON(t, resp, &out)
		if out.CertID == "" || out.CertID == cust.CertID {
			t.Fatalf("补发应返回新 cert_id: old=%s new=%s", cust.CertID, out.CertID)
		}
		cust.CertID = out.CertID
		cust.RSAKey = key
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/users/me/certificate/reissue")
	})

	t.Run("admin_certificates", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/certificates?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/certificates")

		// 调试验签：用本轮真实合同 hash + 客户私钥签名（U21②）。
		cv, err := s.res.orderA.GetContract(s.ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		sig, err := testkit.ContractSign(s.fx.CustomerA.RSAKey, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签名: %v", err)
		}
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/certificates/verify",
			map[string]string{"cert_id": s.fx.CustomerA.CertID, "document_hash": cv.DocumentHash, "signature": sig},
			s.fx.CustomerA.CertID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		if m["valid"] != true {
			t.Fatalf("调试验签应 valid=true, got %v", m["valid"])
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "管理调试验签审计", s.fx.CustomerA.CertID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "user-svc", "action": "verify_cert", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("verify_cert 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/admin/certificates/verify")
	})

	t.Run("admin_customers", func(t *testing.T) {
		resp := s.do(t, fx.SalesA, http.MethodGet, "/api/v1/admin/customers?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/customers")

		cid := fx.CustomerA.UserID
		resp = s.do(t, fx.SalesA, http.MethodGet, "/api/v1/admin/customers/"+cid, nil, cid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/customers/{id}")

		// 换绑：把一次性客户 2 绑到 SalesB（A/SA 专属，U17）。
		c2 := s.res.dispCustomer2.UserID
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/customers/"+c2+"/sales",
			map[string]string{"sales_id": fx.SalesB.UserID}, c2)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		bound := s.readBackCustomer(t, s.admin, c2)
		if bound.SalesID == nil || *bound.SalesID != fx.SalesB.UserID {
			t.Fatalf("换绑未生效: sales_id=%v, want %s", bound.SalesID, fx.SalesB.UserID)
		}
		if bound.SalesBoundAt == nil {
			t.Fatal("换绑成功应写 sales_bound_at（U17 / U8 业绩因子口径）")
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPut, "/api/v1/admin/customers/{id}/sales")
	})

	t.Run("admin_employees", func(t *testing.T) {
		resp := s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/employees?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/employees")

		// 创建员工（SA，200，must_change_password=true）。
		emp, err := testkit.CreateEmployee(s.ctx, s.kit, fx.SeniorAdmin, s.f, roleInspector, "ctemp2", testkit.IdentitySpec{})
		if err != nil {
			t.Fatalf("创建员工: %v", err)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/admin/employees")

		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/admin/employees/options?role=inspector", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/employees/options")

		empID := s.res.dispEmployee.UserID
		before := s.readBackEmployee(t, empID)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/employees/{id}")

		// 编辑白名单字段（U18）：只有 name / language 变化，其余列保持原值。
		newName := "E2E Emp Edited " + s.kit.RunID
		resp = s.do(t, fx.SeniorAdmin, http.MethodPut, "/api/v1/admin/employees/"+empID,
			map[string]any{"name": newName, "language": "fr"}, empID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		edited := s.readBackEmployee(t, empID)
		if edited.Name != newName || edited.Language != "fr" {
			t.Fatalf("编辑未生效: name=%q language=%q", edited.Name, edited.Language)
		}
		if edited.Role != before.Role || edited.EmployeeNo != before.EmployeeNo || edited.RegionID != before.RegionID ||
			edited.Country != before.Country || edited.Email != before.Email || edited.Status != before.Status {
			t.Fatalf("编辑越出白名单字段: before=%+v after=%+v", before, edited)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPut, "/api/v1/admin/employees/{id}")

		// 禁用 → 启用：读回 status 与 disabled_at（禁用时写入、恢复后清空）。
		resp = s.do(t, fx.SeniorAdmin, http.MethodPost, "/api/v1/admin/employees/"+empID+"/status",
			map[string]string{"status": "disabled"}, empID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if got := s.readBackEmployee(t, empID); got.Status != "disabled" || got.DisabledAt == nil {
			t.Fatalf("禁用未生效: status=%q disabled_at=%v", got.Status, got.DisabledAt)
		}
		resp = s.do(t, fx.SeniorAdmin, http.MethodPost, "/api/v1/admin/employees/"+empID+"/status",
			map[string]string{"status": "active"}, empID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if got := s.readBackEmployee(t, empID); got.Status != "active" || got.DisabledAt != nil {
			t.Fatalf("启用未生效或 disabled_at 未清空: status=%q disabled_at=%v", got.Status, got.DisabledAt)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPost, "/api/v1/admin/employees/{id}/status")

		// 新建员工读回：角色、工号与启用态与创建入参一致。
		created := s.readBackEmployee(t, emp.UserID)
		if created.Role != roleInspector || created.Status != "active" || created.EmployeeNo != emp.EmployeeNo {
			t.Fatalf("新建员工读回不符: role=%q status=%q employee_no=%q", created.Role, created.Status, created.EmployeeNo)
		}
	})

	t.Run("admin_suppliers", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/admin/suppliers?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// §九 该行登记的列表项封闭清单（与详情同 9 键 + tags 元素 2 键），逐行精确断言。
		assertSupplierListItems(t, resp)
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/suppliers")

		supID := s.res.dispSupplier.UserID
		orig := s.readBackSupplier(t, supID)
		origTag := testkit.Tag{Category: "bone-china", QualityStandard: 1}
		if !hasSupplierTag(orig.Tags, origTag) {
			t.Fatalf("前置失败：一次性供应商应带建号标签 %+v, got %v", origTag, orig.Tags)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodGet, "/api/v1/admin/suppliers/{id}")

		newName := "E2E Sup Edited " + s.kit.RunID
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/suppliers/"+supID,
			map[string]any{"name": newName}, supID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if got := s.readBackSupplier(t, supID); got.Name != newName {
			t.Fatalf("供应商改名未生效: name=%q", got.Name)
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "供应商主数据变更审计", supID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "user-svc", "action": "supplier_master_changed", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("supplier_master_changed 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPut, "/api/v1/admin/suppliers/{id}")

		// 标签 upsert 与删除均返回全量 {"tags":[...]}（U9）；读回须与写响应一致：
		// upsert 是追加/更新一条，不覆盖其它既有标签。
		glass := testkit.Tag{Category: "glass", QualityStandard: 2}
		resp = s.do(t, s.admin, http.MethodPut, "/api/v1/admin/suppliers/"+supID+"/tags",
			map[string]any{"category": "glass", "quality_standard": 2}, supID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		if _, ok := m["tags"].([]any); !ok {
			t.Fatalf("标签写响应应为 {\"tags\":[...]}: %v", m)
		}
		tags := s.readBackSupplier(t, supID).Tags
		if !hasSupplierTag(tags, glass) || !hasSupplierTag(tags, origTag) {
			t.Fatalf("标签 upsert 后应同时含新标签与既有标签: %v", tags)
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "供应商标签变更审计", supID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "user-svc", "action": "supplier_tag_changed", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("supplier_tag_changed 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodPut, "/api/v1/admin/suppliers/{id}/tags")

		resp = s.do(t, s.admin, http.MethodDelete, "/api/v1/admin/suppliers/"+supID+"/tags/glass", nil, supID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m = mapOf(t, resp)
		if _, ok := m["tags"].([]any); !ok {
			t.Fatalf("标签删除响应应为 {\"tags\":[...]}: %v", m)
		}
		tags = s.readBackSupplier(t, supID).Tags
		if hasSupplierTag(tags, glass) || !hasSupplierTag(tags, origTag) {
			t.Fatalf("删除 glass 后应只剩其它标签: %v", tags)
		}
		s.bind(t, "E2E-CT-REST-USER", http.MethodDelete, "/api/v1/admin/suppliers/{id}/tags/{category}")
	})
}
