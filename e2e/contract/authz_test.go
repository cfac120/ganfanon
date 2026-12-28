package contract

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.2 六角色与归属矩阵。
// 角色级判据（无 token 401 / 明确拒绝角色 403 / admin 隐含放行 SA）按 §九 角色列逐端点执行；
// 资源归属（GC8）另建合法资源与正确前置后再发越权请求，不以任意 UUID 的 404 冒充 403。

// shellPages 是 gateway 自有外壳页（浏览器导航按 GW9 单独断言，不进 JSON 401 矩阵）。
var shellPages = map[string]bool{
	"/": true, "/login": true, "/register": true, "/cart": true, "/admin": true, "/supplier": true,
}

// jsonAccept 强制 JSON 表示：页面表内的业务路径在浏览器导航下按 GW9 渲染，
// 角色级 401/403 矩阵须以 JSON 请求发出（GW12 ②）。
func jsonAccept() http.Header {
	return http.Header{"Accept": []string{"application/json"}}
}

func TestContract_AuthzMatrix(t *testing.T) {
	s := setupContract(t)
	ctx, kit := s.ctx, s.kit

	// 无 token → 401（E10⑦ 缺头文案）。受保护 JSON/API operation 逐条。
	t.Run("no_token_401", func(t *testing.T) {
		for _, op := range allOpRoles() {
			if op.isPublic() || shellPages[op.tmpl] || op.tmpl == "/ws/chat" {
				continue
			}
			if op.tmpl == "/health" || op.tmpl == "/ready" {
				continue // :8080 不注册两者（GW17），由暴露边界用例断言 404
			}
			t.Run(op.method+"_"+op.tmpl, func(t *testing.T) {
				path := s.resolvePath(t, op.tmpl)
				resp := s.doAnonHdr(t, op.method, path, nil, "", jsonAccept())
				testkit.ExpectError(t, resp, testkit.ErrorWant{
					HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
				})
			})
		}
	})

	// 明确拒绝角色 → 403（M5 角色门禁）。公开 operation 不伪造拒绝角色。
	t.Run("denied_role_403", func(t *testing.T) {
		for _, op := range allOpRoles() {
			denied := op.deniedRoles()
			if op.isPublic() || len(denied) == 0 || shellPages[op.tmpl] || op.tmpl == "/ws/chat" {
				continue
			}
			if op.tmpl == "/health" || op.tmpl == "/ready" || op.tmpl == "/metrics" {
				continue
			}
			t.Run(op.method+"_"+op.tmpl, func(t *testing.T) {
				path := s.resolvePath(t, op.tmpl)
				// 取第一个拒绝角色；资源敏感端点另在 six_role_table 全角色展开。
				a := s.asRole(denied[0])
				resp := s.doHdr(t, a, op.method, path, nil, "", jsonAccept())
				testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			})
		}
	})

	// 资源敏感 / 路由复杂端点执行完整六角色表（允许角色不得被角色门禁拒绝，拒绝角色必 403）。
	// 订单类端点的 inspector 可见性须先合法指派（OR15 窗口 CONFIRMED~IN_PRODUCTION，SOURCING 在窗口内）；
	// supplier 可见性须 SUPPLIER_SELECTED（截止后选定）→ PR 线 BLOCKED，由 ./timetravel 回填。
	t.Run("six_role_table", func(t *testing.T) {
		s.ensureSourcing(t)
		of := s.res.sourcingOf
		assignBody := map[string]string{"inspector_id": s.fx.Inspector.UserID}
		assignResp := s.do(t, s.admin, http.MethodPut, "/api/v1/orders/"+of.OrderID+"/assignment", assignBody, of.OrderID)
		testkit.ExpectStatus(t, assignResp, http.StatusOK)
		s.bind(t, "E2E-CT-AUTHZ-ASSIGN", http.MethodPut, "/api/v1/orders/{id}/assignment")

		table := []struct {
			tmpl       string
			path       string
			orderScope bool // supplier 可见性依赖截止后选定
			// registryMissing：order_media 登记行在 PR 线不存在（qc_report 须 IN_PRODUCTION、
			// bl 须 QC_PASSED），允许角色一律 404（登记行缺失），用途/角色归属 403 分支须回拨后构造。
			registryMissing bool
		}{
			{"/api/v1/orders/{id}", "/api/v1/orders/" + of.OrderID, true, false},
			{"/api/v1/orders/{id}/payments/latest", "/api/v1/orders/" + of.OrderID + "/payments/latest", true, false},
			{"/api/v1/orders/{id}/media/download", "/api/v1/orders/" + of.OrderID + "/media/download?object_key=" + s.res.galleryKey, true, true},
			{"/api/v1/sourcing", "/api/v1/sourcing", false, false},
			{"/api/v1/sourcing/{id}", "/api/v1/sourcing/" + s.res.sourcingID, false, false},
			{"/api/v1/admin/employees", "/api/v1/admin/employees", false, false},
			{"/api/v1/admin/coupons/stats", "/api/v1/admin/coupons/stats", false, false},
			{"/api/v1/dashboard", "/api/v1/dashboard", false, false},
			{"/api/v1/admin/audit-logs", "/api/v1/admin/audit-logs", false, false},
		}
		for _, row := range table {
			op := findOp(t, http.MethodGet, row.tmpl)
			t.Run(strings.ReplaceAll(row.tmpl, "/", "_"), func(t *testing.T) {
				allowed := map[string]bool{}
				for _, r := range op.allowedRoles() {
					allowed[r] = true
				}
				if allowed[roleAdmin] {
					allowed[roleSeniorAdmin] = true
				}
				for _, role := range allRoles {
					t.Run(role, func(t *testing.T) {
						if row.orderScope && role == roleSupplier {
							// 角色允许但资源须截止后选定才归属本人：PR 线无该前置，
							// 只观察归属/登记行拒绝（非角色门禁），成功分支标 BLOCKED。
							resp := s.doHdr(t, s.asRole(role), http.MethodGet, row.path, nil, "", jsonAccept())
							want := http.StatusForbidden
							if row.registryMissing {
								want = http.StatusNotFound
							}
							testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: want, Code: wantCode(want)})
							s.bindBlocked(t, "E2E-CT-AUTHZ-6ROLE", http.MethodGet, row.tmpl,
								"./timetravel", "supplier 视角须订单 SUPPLIER_SELECTED 及之后（阶段 12 截止后选定）")
							return
						}
						resp := s.doHdr(t, s.asRole(role), http.MethodGet, row.path, nil, "", jsonAccept())
						if allowed[role] {
							if row.registryMissing {
								testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
							} else {
								testkit.ExpectStatus(t, resp, http.StatusOK)
							}
							return
						}
						testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
					})
				}
			})
		}
	})

	// §九 含 admin 即验 senior_admin 隐含放行（GC54）；其余角色两两互不包含。
	t.Run("admin_implies_senior_admin", func(t *testing.T) {
		testSeniorAdminAllowedOperations(t, s)
		// 反向互不包含：SA 专属端点 admin 必 403（admin ⊇ senior_admin 是单向放行，不是等价）。
		for _, op := range allOpRoles() {
			hasSA, hasAdmin := false, false
			for _, r := range op.roles {
				if r == roleSeniorAdmin {
					hasSA = true
				}
				if r == roleAdmin {
					hasAdmin = true
				}
			}
			if !hasSA || hasAdmin || op.isPublic() {
				continue
			}
			t.Run("sa_only_denies_admin_"+op.method+"_"+op.tmpl, func(t *testing.T) {
				path := s.resolvePath(t, op.tmpl)
				resp := s.doHdr(t, s.fx.Admin, op.method, path, nil, "", jsonAccept())
				testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			})
		}
	})

	// GC8 最小敏感操作集：角色对但资源不属于自己。先建合法资源与正确前置，再发越权请求。
	t.Run("ownership_gc8", func(t *testing.T) {
		s.ensureSourcing(t)
		fx := s.fx
		// 客户跨订单：CustomerB 访问 CustomerA 的订单详情 / 合同 / 收银台 / 支付单。
		t.Run("customer_cross_order", func(t *testing.T) {
			other := s.res.orderA.OrderID
			resp := s.do(t, fx.CustomerB, http.MethodGet, "/api/v1/orders/"+other, nil, other)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.do(t, fx.CustomerB, http.MethodGet, "/api/v1/orders/"+other+"/contract", nil, other)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.do(t, fx.CustomerB, http.MethodPost, "/api/v1/orders/"+other+"/cancel", nil, other)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-OWN", http.MethodGet, "/api/v1/orders/{id}")
			s.bind(t, "E2E-CT-AUTHZ-OWN", http.MethodGet, "/api/v1/orders/{id}/contract")
			s.bind(t, "E2E-CT-AUTHZ-OWN", http.MethodPost, "/api/v1/orders/{id}/cancel")
		})
		// 收银台跨归属保持 404 防探测（OR19 唯一登记例外，不统一写 403）。
		t.Run("cashier_cross_owner_404", func(t *testing.T) {
			pn := s.res.orderA.PaymentNo
			resp := s.do(t, fx.CustomerB, http.MethodGet, "/api/v1/payments/"+pn, nil, pn)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			resp = s.do(t, fx.CustomerB, http.MethodGet, "/api/v1/cashier/"+pn, nil, pn)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			resp = s.do(t, fx.CustomerB, http.MethodPost, "/api/v1/cashier/"+pn+"/confirm",
				map[string]string{"pay_token": "not-the-real-token"}, pn)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			resp = s.do(t, fx.CustomerB, http.MethodPost, "/api/v1/cashier/"+pn+"/cancel", nil, pn)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			s.bind(t, "E2E-CT-AUTHZ-CASHIER404", http.MethodGet, "/api/v1/payments/{payment_no}")
			s.bind(t, "E2E-CT-AUTHZ-CASHIER404", http.MethodGet, "/api/v1/cashier/{payment_no}")
			s.bind(t, "E2E-CT-AUTHZ-CASHIER404", http.MethodPost, "/api/v1/cashier/{payment_no}/confirm")
			s.bind(t, "E2E-CT-AUTHZ-CASHIER404", http.MethodPost, "/api/v1/cashier/{payment_no}/cancel")
		})
		// 销售只查本人绑定客户与订单：SalesB 访问 SalesA 名下客户 → 403。
		t.Run("sales_cross_customer", func(t *testing.T) {
			cid := fx.CustomerA.UserID
			resp := s.do(t, fx.SalesB, http.MethodGet, "/api/v1/admin/customers/"+cid, nil, cid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			// 列表按 customer_id 过滤他人客户同样 403（OR11 归属判定经 GetUser）。
			resp = s.do(t, fx.SalesB, http.MethodGet, "/api/v1/orders?customer_id="+cid, nil, cid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-SALES", http.MethodGet, "/api/v1/admin/customers/{id}")
			s.bind(t, "E2E-CT-AUTHZ-SALES", http.MethodGet, "/api/v1/orders")
		})
		// 供应商跨租户：SupplierF 访问只邀 A/B/C/D/F 的寻源单详情可见，但未受邀供应商 E → 403。
		t.Run("supplier_cross_sourcing", func(t *testing.T) {
			sid := s.res.sourcingID
			resp := s.do(t, fx.SupplierE, http.MethodGet, "/api/v1/sourcing/"+sid, nil, sid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			body := map[string]any{"quote_amount": "80.00", "quote_lead_days": 5}
			resp = s.do(t, fx.SupplierE, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-SUP", http.MethodGet, "/api/v1/sourcing/{id}")
			s.bind(t, "E2E-CT-AUTHZ-SUP", http.MethodPost, "/api/v1/sourcing/{id}/bids")
		})
		// 签章归属：他人证书 / 他人订单。
		t.Run("signature_cross_owner", func(t *testing.T) {
			of := s.res.orderA
			cv, err := of.GetContract(ctx)
			if err != nil {
				t.Fatalf("取合同: %v", err)
			}
			// CustomerB 用自己的证书签 CustomerA 的订单 → 归属拒绝。
			sig, err := testkit.ContractSign(fx.CustomerB.RSAKey, cv.DocumentHash)
			if err != nil {
				t.Fatalf("签名: %v", err)
			}
			resp := s.do(t, fx.CustomerB, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/contract/signatures",
				map[string]string{"cert_id": fx.CustomerB.CertID, "document_hash": cv.DocumentHash, "signature": sig}, of.OrderID)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-SIGN", http.MethodPost, "/api/v1/orders/{id}/contract/signatures")
		})
		// 员工 / 供应商账号管理：admin 不得管员工（SA 专属），SA 不得越归属改他人客户绑定以外的资源。
		t.Run("staff_and_supplier_admin", func(t *testing.T) {
			empID := s.res.dispEmployee.UserID
			resp := s.do(t, s.fx.Admin, http.MethodPut, "/api/v1/admin/employees/"+empID,
				map[string]string{"name": "should be denied"}, empID)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			supID := s.res.dispSupplier.UserID
			resp = s.do(t, s.fx.SalesA, http.MethodPut, "/api/v1/admin/suppliers/"+supID+"/tags",
				map[string]any{"category": "bone-china", "quality_standard": 2}, supID)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-STAFF", http.MethodPut, "/api/v1/admin/employees/{id}")
			s.bind(t, "E2E-CT-AUTHZ-STAFF", http.MethodPut, "/api/v1/admin/suppliers/{id}/tags")
		})
		// 媒体与预签名：客户不可申请 order-media 预签名（GC8）；他人订单媒体下载归属拒绝。
		t.Run("media_ownership", func(t *testing.T) {
			oid := s.res.orderA.OrderID
			resp := s.do(t, s.fx.CustomerA, http.MethodPost, "/api/v1/orders/"+oid+"/media/presign",
				map[string]string{"purpose": "qc_report", "content_type": "image/jpeg"}, oid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-MEDIA", http.MethodPost, "/api/v1/orders/{id}/media/presign")
		})
		// 会话归属：非参与者读他人会话 → 403。
		t.Run("conversation_ownership", func(t *testing.T) {
			cid := s.res.convID
			resp := s.do(t, s.fx.CustomerB, http.MethodGet, "/api/v1/conversations/"+cid+"/messages", nil, cid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.do(t, s.fx.CustomerB, http.MethodPost, "/api/v1/conversations/"+cid+"/read",
				map[string]any{"last_read_seq": 1}, cid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-CONV", http.MethodGet, "/api/v1/conversations/{id}/messages")
			s.bind(t, "E2E-CT-AUTHZ-CONV", http.MethodPost, "/api/v1/conversations/{id}/read")
		})
		// 监造归属：角色对但非本订单 inspector_id → 403（GC8 进度质检 / 出运提单最小集）。
		// inspector 用 ≥2 归属身份（fx.Inspector 已指派，另一名未指派）。
		t.Run("inspector_cross_order", func(t *testing.T) {
			other, err := testkit.CreateEmployee(ctx, kit, fx.SeniorAdmin, s.f, roleInspector, "ctinsp2", testkit.IdentitySpec{})
			if err != nil {
				t.Fatalf("建第二名监造: %v", err)
			}
			oid := s.res.sourcingOf.OrderID
			resp := s.do(t, other, http.MethodPost, "/api/v1/orders/"+oid+"/production", nil, oid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.do(t, other, http.MethodPost, "/api/v1/orders/"+oid+"/progress",
				map[string]any{"stage_name": "firing", "percent": 30, "remark": "not my order"}, oid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.do(t, other, http.MethodPost, "/api/v1/orders/"+oid+"/qc",
				map[string]any{"result": "passed", "report_object_keys": []string{"qc/e2e-placeholder.jpg"}}, oid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			// 对照：已指派的监造不得被归属拒绝——其失败是状态前置（SOURCING ≠ SUPPLIER_SELECTED）的
			// 409/40900，不是 403。只判「不是 403」会把 400/500 也当成对照成立。
			resp = s.do(t, fx.Inspector, http.MethodPost, "/api/v1/orders/"+oid+"/production", nil, oid)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
			s.bind(t, "E2E-CT-AUTHZ-INSP", http.MethodPost, "/api/v1/orders/{id}/production")
			s.bind(t, "E2E-CT-AUTHZ-INSP", http.MethodPost, "/api/v1/orders/{id}/progress")
			s.bind(t, "E2E-CT-AUTHZ-INSP", http.MethodPost, "/api/v1/orders/{id}/qc")
		})
		// 券模板与区域定价：销售不得给非本人绑定客户发券（GC8）。
		t.Run("sales_coupon_cross_customer", func(t *testing.T) {
			tpl := s.createCouponTemplate(t, "ct-own-"+s.f.ClientMsgID())
			resp := s.do(t, fx.SalesB, http.MethodPost, "/api/v1/sales/coupons/issue",
				map[string]any{"template_id": tpl, "customer_id": fx.CustomerA.UserID}, fx.CustomerA.UserID)
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			s.bind(t, "E2E-CT-AUTHZ-SALESCOUPON", http.MethodPost, "/api/v1/sales/coupons/issue")
		})
		// 审计查询跨角色：非 SA 一律 403（GW5）。
		t.Run("audit_query_role", func(t *testing.T) {
			for _, role := range []string{roleCustomer, roleSales, roleInspector, roleAdmin, roleSupplier} {
				resp := s.do(t, s.asRole(role), http.MethodGet, "/api/v1/admin/audit-logs", nil, "")
				testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			}
			s.bind(t, "E2E-CT-AUTHZ-AUDIT", http.MethodGet, "/api/v1/admin/audit-logs")
		})
	})

	// 供应商视角裁剪（OR11 / S12）：金额与客户身份字段不得泄露。
	t.Run("supplier_view_trim", func(t *testing.T) {
		s.ensureSourcing(t)
		fx := s.fx
		// 寻源详情 SUP 视角：剔除竞对报价与 Top3，仅白名单 + 自身 bid。
		sid := s.res.sourcingID
		resp := s.do(t, fx.SupplierA, http.MethodGet, "/api/v1/sourcing/"+sid, nil, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		for _, forbidden := range []string{"bids", "top3", "customer_id", "customer_name", "sales_id", "total_amount", "coupon_amount", "original_price"} {
			if _, ok := m[forbidden]; ok {
				t.Fatalf("供应商视角寻源详情泄露字段 %s", forbidden)
			}
		}
		// §9.4 详情 SUP 视角**正向白名单**：status / items / categories / quality_standard / deadline + bid
		//（自身报价对象，无报价时 bid=null；不平铺、不改为数组）。
		testkit.ExpectExactKeys(t, m, "status", "items", "categories", "quality_standard", "deadline", "bid")
		if bid, ok := m["bid"].(map[string]any); ok {
			testkit.ExpectExactKeys(t, bid, "sourcing_id", "quote_amount", "quote_lead_days", "created_at", "updated_at")
		}
		// 列表 SUP 视角显式白名单。
		resp = s.do(t, fx.SupplierA, http.MethodGet, "/api/v1/sourcing", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		for _, it := range itemsOf(t, resp) {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, "id", "status", "deadline", "categories", "quality_standard",
				"bid_submitted", "selected_at", "supplier_id")
		}
		s.bind(t, "E2E-CT-AUTHZ-SUPVIEW", http.MethodGet, "/api/v1/sourcing/{id}")
		s.bind(t, "E2E-CT-AUTHZ-SUPVIEW", http.MethodGet, "/api/v1/sourcing")
	})

	// 销售数据范围受身份限制（OR11 / GW6）：列表只含本人绑定客户的订单。
	t.Run("sales_scope", func(t *testing.T) {
		resp := s.do(t, s.fx.SalesA, http.MethodGet, "/api/v1/orders?page_size=100", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		items, _ := m["items"].([]any)
		if len(items) == 0 {
			t.Fatal("SalesA 名下本轮已有订单，列表不应为空（前置失败）")
		}
		for _, it := range items {
			row := it.(map[string]any)
			if row["sales_id"] != s.fx.SalesA.UserID {
				t.Fatalf("销售列表含非本人订单: sales_id=%v", row["sales_id"])
			}
		}
		s.bind(t, "E2E-CT-AUTHZ-SALESSCOPE", http.MethodGet, "/api/v1/orders")

		// 销售只查**本人绑定客户**：客户列表不得含他人名下客户（U16 归属过滤）。
		custResp := s.do(t, s.fx.SalesA, http.MethodGet, "/api/v1/admin/customers?page=1&page_size=100", nil, "")
		testkit.ExpectStatus(t, custResp, http.StatusOK)
		custItems, _ := mapOf(t, custResp)["items"].([]any)
		if len(custItems) == 0 {
			t.Fatal("SalesA 名下本轮已有绑定客户，列表不应为空（前置失败）")
		}
		for _, it := range custItems {
			row := it.(map[string]any)
			// JSON 解码到 map[string]any 后 sales_id 是 string（可为 nil），不是 *string。
			salesID, ok := row["sales_id"].(string)
			if !ok || salesID != s.fx.SalesA.UserID {
				t.Fatalf("销售客户列表含非本人绑定客户: sales_id=%v", row["sales_id"])
			}
		}
		// 对照：SalesB 名下客户不得出现在 SalesA 列表（按本轮 ID 定位）。
		for _, it := range custItems {
			if it.(map[string]any)["user_id"] == s.fx.CustomerC.UserID {
				t.Fatal("SalesA 客户列表含 SalesB 名下客户 C")
			}
		}
		s.bind(t, "E2E-CT-AUTHZ-SALESSCOPE", http.MethodGet, "/api/v1/admin/customers")
	})

	// 页面表浏览器导航按 GW9：无有效身份 → 登录引导占位、零认证取数、不跳转。
	t.Run("page_navigation_gw9", func(t *testing.T) {
		for _, page := range []string{"/", "/login", "/register", "/cart"} {
			t.Run("public_"+strings.ReplaceAll(page, "/", "_"), func(t *testing.T) {
				resp := s.doAnonHdr(t, http.MethodGet, page, nil, "",
					http.Header{"Accept": []string{"text/html"}})
				testkit.ExpectStatus(t, resp, http.StatusOK)
				if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
					t.Fatalf("公开页导航应返回 HTML, Content-Type=%q", ct)
				}
			})
		}
		// 受保护页面：/supplier 无身份 → 按未登录渲染（不跳转、不 401）。
		t.Run("protected_supplier_logged_out", func(t *testing.T) {
			resp := s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "",
				http.Header{"Accept": []string{"text/html"}})
			if resp.Status == http.StatusUnauthorized {
				t.Fatal("受保护页面浏览器导航不得机械返回 401（GW9 按未登录渲染）")
			}
			if resp.Status >= 300 && resp.Status < 400 {
				t.Fatalf("受保护页面未登录不得跳转, status=%d location=%q", resp.Status, resp.Header.Get("Location"))
			}
			testkit.ExpectStatus(t, resp, http.StatusOK)
			body := string(resp.Body)
			if !strings.Contains(body, `data-testid="login-required"`) {
				t.Fatal("未登录渲染应含登录引导占位（data-testid=login-required）")
			}
			// 零认证取数：数据卡片 testid 不得出现（GW9 跳过需认证的取数区块）。
			for _, testid := range []string{"pending-quotes", "won-auctions", "active-orders"} {
				if strings.Contains(body, `data-testid="`+testid+`"`) {
					t.Fatalf("未登录渲染不得取数并渲染数据卡片 %s", testid)
				}
			}
		})
		// 同路径 HTMX partial 与 JSON 请求无身份 → 401 envelope。
		t.Run("protected_supplier_partial_json_401", func(t *testing.T) {
			resp := s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "",
				http.Header{"HX-Request": []string{"true"}})
			testkit.ExpectError(t, resp, testkit.ErrorWant{
				HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
			})
			resp = s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "", jsonAccept())
			testkit.ExpectError(t, resp, testkit.ErrorWant{
				HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
			})
		})
		// 身份有效但角色不符 → 导航渲染 403 错误页、partial/JSON 返 403 envelope。
		t.Run("protected_supplier_wrong_role", func(t *testing.T) {
			resp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "",
				http.Header{"Accept": []string{"text/html"}})
			testkit.ExpectStatus(t, resp, http.StatusForbidden)
			resp = s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "",
				http.Header{"HX-Request": []string{"true"}})
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
			resp = s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "", jsonAccept())
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
		})
		// /admin 纯跳转：登录态 302 → /api/v1/dashboard；未登录 302 → /login。
		t.Run("admin_redirect", func(t *testing.T) {
			resp := s.doAnonNoFollow(t, http.MethodGet, "/admin", jsonAccept())
			testkit.ExpectStatus(t, resp, http.StatusFound)
			if loc := resp.Header.Get("Location"); loc != "/login" {
				t.Fatalf("未登录 /admin 应 302 → /login, got %q", loc)
			}
			resp = s.doActorNoFollow(t, s.fx.SalesA, http.MethodGet, "/admin", jsonAccept())
			testkit.ExpectStatus(t, resp, http.StatusFound)
			if loc := resp.Header.Get("Location"); loc != "/api/v1/dashboard" {
				t.Fatalf("登录态 /admin 应 302 → /api/v1/dashboard, got %q", loc)
			}
			s.bind(t, "E2E-CT-AUTHZ-ADMINREDIR", http.MethodGet, "/admin")
		})

		// 页面表 29 个路径模板中除 6 个公开页（/、/login、/register、/cart、/api/v1/products、
		// /api/v1/products/{id}）外的全部 23 条受保护页面路径：匿名导航 → 200 HTML 登录引导占位
		// （不跳转、不取数）；同路径 partial（HX-Request）与 JSON 请求 → 401 envelope（GW9 / GW12）。
		t.Run("protected_pages_matrix", func(t *testing.T) {
			s.ensureSourcing(t)
			of := s.res.orderA
			pages := []string{
				"/api/v1/users/me",
				"/api/v1/admin/certificates",
				"/api/v1/admin/customers",
				"/api/v1/admin/customers/" + s.fx.CustomerA.UserID,
				"/api/v1/admin/employees",
				"/api/v1/admin/suppliers",
				"/api/v1/admin/suppliers/" + s.res.dispSupplier.UserID,
				"/api/v1/admin/products",
				"/api/v1/admin/products/" + s.res.product.ProductID,
				"/api/v1/admin/coupon-templates",
				"/api/v1/orders",
				"/api/v1/orders/" + of.OrderID,
				"/api/v1/orders/" + of.OrderID + "/contract",
				"/api/v1/admin/ops/saga-compensations",
				"/api/v1/sourcing",
				"/api/v1/sourcing/" + s.res.sourcingID,
				"/api/v1/sourcing/bids",
				"/api/v1/notifications",
				"/api/v1/conversations",
				"/supplier",
				"/api/v1/dashboard",
				"/api/v1/admin/audit-logs",
				"/api/v1/cashier/" + of.PaymentNo,
			}
			if len(pages) != 23 {
				t.Fatalf("受保护页面路径应 23 条（29 模板 - 6 公开页）, got %d", len(pages))
			}
			for _, p := range pages {
				t.Run(strings.ReplaceAll(strings.Trim(p, "/"), "/", "_"), func(t *testing.T) {
					// 浏览器完整导航：按未登录渲染（不 401、不跳转、含登录引导占位）。用 NoFollow 保留 3xx 本身。
					resp := s.doAnonNoFollow(t, http.MethodGet, p,
						http.Header{"Accept": []string{"text/html"}})
					if resp.Status == http.StatusUnauthorized {
						t.Fatal("受保护页面浏览器导航不得返回 401（GW9 按未登录渲染）")
					}
					if resp.Status >= 300 && resp.Status < 400 {
						t.Fatalf("受保护页面未登录不得跳转, status=%d", resp.Status)
					}
					testkit.ExpectStatus(t, resp, http.StatusOK)
					if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
						t.Fatalf("未登录导航应 HTML, Content-Type=%q", ct)
					}
					if !strings.Contains(string(resp.Body), `data-testid="login-required"`) {
						t.Fatal("未登录渲染应含登录引导占位（data-testid=login-required）")
					}
					// 同路径 HTMX partial 与 JSON 请求无身份 → 401 envelope。
					part := s.doAnonHdr(t, http.MethodGet, p, nil, "",
						http.Header{"HX-Request": []string{"true"}})
					testkit.ExpectError(t, part, testkit.ErrorWant{
						HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
					})
					js := s.doAnonHdr(t, http.MethodGet, p, nil, "", jsonAccept())
					testkit.ExpectError(t, js, testkit.ErrorWant{
						HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
					})
				})
			}
		})
	})

	// 归属用例需要截止后资源者：PR 线 BLOCKED，由 ./timetravel 回填。
	t.Run("ownership_post_deadline_blocked", func(t *testing.T) {
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK", http.MethodGet, "/api/v1/orders/{id}",
			"./timetravel", "供应商中标可见性与履约/完成视图须截止后选定（阶段 12 回拨 deadline）")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK", http.MethodGet, "/api/v1/orders/{id}/media/download",
			"./timetravel", "purpose=qc_report 须 IN_PRODUCTION、bl 须 QC_PASSED 的用途/角色归属 403 分支")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK-QCKEYS", http.MethodGet, "/api/v1/orders/{id}",
			"./timetravel", "供应商视角订单详情不得泄露质检 report_object_keys（§8.2）；须 SUPPLIER_SELECTED 及之后且已录质检")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK-SELECT", http.MethodPost, "/api/v1/sourcing/{id}/select",
			"./timetravel", "GC8 选定供应商归属：须 UNDER_REVIEW 后分别验证非 SA 403、Top3/manual 归属与非法选定不写库")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK-SHIPMENT", http.MethodPost, "/api/v1/orders/{id}/shipment",
			"./timetravel", "GC8 出运归属：须 QC_PASSED 后验证非本订单销售不得出运，且状态与对象键不变")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK-BL", http.MethodPost, "/api/v1/orders/{id}/shipment/bl",
			"./timetravel", "GC8 提单归属：须出运后验证非本订单销售不得提交提单，且不产生媒体与通知")
		s.bindBlocked(t, "E2E-CT-AUTHZ-BLK-PAYTRIM", http.MethodGet, "/api/v1/orders/{id}/payments/latest",
			"./timetravel", "§8.2 供应商视角剔除支付单金额：须 SUPPLIER_SELECTED 及之后以供应商身份断言 amount 等支付单金额字段不暴露")
	})

	_ = ctx
	_ = kit
}

func findOp(t *testing.T, method, tmpl string) opRole {
	t.Helper()
	for _, op := range allOpRoles() {
		if op.method == method && op.tmpl == tmpl {
			return op
		}
	}
	t.Fatalf("角色矩阵缺 %s %s", method, tmpl)
	return opRole{}
}

// wantCode 把 HTTP 状态映射到 E2 落地码（403→40300 / 404→40400）。
func wantCode(status int) int {
	switch status {
	case http.StatusForbidden:
		return 40300
	case http.StatusNotFound:
		return 40400
	}
	return 0
}
