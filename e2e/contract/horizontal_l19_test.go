package contract

import (
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.4 C.6「L19 result 逐项」：23 个登记取值逐条给结论。
// PR 线可构造者真实触发并按 trace_id 在 ES logs-audit-* 核对 result；
// 不可构造者显式登记归属与原因（不以「整行 PASS」概括）。

func TestContract_HorizontalAuditL19(t *testing.T) {
	s := setupContract(t)
	s.ensureSourcing(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	since := time.Now().Add(-10 * time.Minute)

	// assertResult 按本轮请求注入的 trace ID 精确检索，并钉 service+action+result（不只 HTTP；
	// 同一 trace 可能落多条审计，如签章在 ca-svc 与 order-svc 各一条，故必须同时钉服务与动作）。
	assertResult := func(t *testing.T, what, traceID, want, service, action string) {
		t.Helper()
		docs, err := kit.WaitAuditLog(ctx, what, traceID, map[string]string{
			"trace_id": traceID, "result": want, "service": service, "action": action,
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("L19 %s/%s result=%s 未落审计（%s）: %v", service, action, want, what, err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		if err := kit.RecordL18Retrieval(docs, service, action, want, map[string]string{
			"trace_id": traceID, "service": service, "action": action, "result": want,
		}); err != nil {
			t.Fatalf("登记 L18 %s/%s: %v", service, action, err)
		}
	}

	t.Run("success", func(t *testing.T) {
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupon-templates", map[string]any{
			"name": "l19-success-" + s.f.ClientMsgID(), "discount_rate": "0.10",
			"category_scope": []string{"bone-china"},
			"valid_from":     time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
			"valid_to":       time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
			"target_scope":   "all_customer",
		}, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		assertResult(t, "券模板创建", resp.RequestTraceID, "success", "product-svc", "coupon_template_create")
	})

	t.Run("passed_media_submit", func(t *testing.T) {
		mr, err := testkit.UploadMediaOK(ctx, kit, s.admin, "product-media", s.res.product.ProductID, "gallery", "gallery-ok-2.jpg", "image/jpeg")
		if err != nil {
			t.Fatalf("合规回流: %v", err)
		}
		if !mr.Usable {
			t.Fatal("合规回流应 usable=1")
		}
		// 回流请求的 trace 由 UploadMediaOK 内部发出，取本测试最近一条请求证据定位。
		last, ok := kit.LastRequestTrace()
		if !ok {
			t.Fatal("无请求证据可定位回流 trace")
		}
		assertResult(t, "媒体回流校验通过", last, "passed", "product-svc", "media_upload")
	})

	t.Run("approved_and_recovered_from_rejected", func(t *testing.T) {
		pending := s.registerPendingSupplier(t)
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+pending.userID+"/approve", nil, pending.userID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		assertResult(t, "供应商审核通过", resp.RequestTraceID, "approved", "user-svc", "supplier_review_approved")

		// reject → 再 enable：recovered_from_rejected。
		p2 := s.registerPendingSupplier(t)
		rej := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+p2.userID+"/reject",
			map[string]string{"reason": "l19 reject " + kit.RunID}, p2.userID)
		testkit.ExpectStatus(t, rej, http.StatusNoContent)
		en := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/suppliers/"+p2.userID+"/status",
			map[string]string{"status": "active"}, p2.userID)
		testkit.ExpectStatus(t, en, http.StatusNoContent)
		assertResult(t, "拒绝后启用", en.RequestTraceID, "recovered_from_rejected", "user-svc", "supplier_enabled")
	})

	t.Run("signed", func(t *testing.T) {
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		resp, err := of.SignContract(ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		assertResult(t, "合同签章", resp.RequestTraceID, "signed", "ca-svc", "sign_contract")
	})

	t.Run("unassigned_sales_fallback", func(t *testing.T) {
		// 无效工号只触发「回退自动分配」，自动分配命中仍记 sales_assign/success（实测）。
		resp := s.registerRaw(t, s.f.Email("l19unassign"), s.f.Password(), roleCustomer, "NO-SUCH-EMP-"+kit.RunID)
		testkit.ExpectStatus(t, resp, http.StatusCreated)
		if mapOf(t, resp)["sales_bind_fallback"] != true {
			t.Fatal("无效工号应回退自动分配")
		}
		// unassigned = 自动分配**未命中**：fixture 的客户 D 以未被任何 active 销售覆盖的语言注册，
		// 该次 sales_assign 落 unassigned。注册时用户尚未落库，审计 user_id/resource 用掩码邮箱
		// （掩码抹掉 RunID 与序号，非本轮唯一），故以该注册请求的 trace_id 作本轮精确定位键；
		// resource 仅作辅助断言（前置：AUDIT_PSEUDO_PEPPER 为空时 resource=user:<掩码邮箱>，见 .env.example）。
		masked := testkit.MaskEmailInString(fx.CustomerD.Email)
		docs, err := kit.WaitAuditLog(ctx, "销售分配未命中", fx.CustomerD.UserID, map[string]string{
			"trace_id": fx.CustomerD.RegisterTraceID, "result": "unassigned",
			"service": "user-svc", "action": "sales_assign",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("L19 unassigned: %v", err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		if got, _ := docs[0]["resource"].(string); got != "user:"+masked {
			t.Fatalf("unassigned resource = %q, want user:<掩码邮箱>（AUDIT_PSEUDO_PEPPER 为空前置）", got)
		}
	})

	t.Run("rejected_gateway_role", func(t *testing.T) {
		resp := s.doHdr(t, fx.CustomerA, http.MethodGet, "/supplier", nil, "", jsonAccept())
		testkit.ExpectStatus(t, resp, http.StatusForbidden)
		assertResult(t, "gateway 角色拒绝", resp.RequestTraceID, "rejected", "gateway", "auth_failed")
	})

	t.Run("revoked_certificate", func(t *testing.T) {
		cust := s.res.dispCustomer
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/certificates/"+cust.CertID+"/revoke", nil, cust.CertID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		assertResult(t, "证书吊销", resp.RequestTraceID, "revoked", "user-svc", "revoke_cert")
	})

	t.Run("price_mismatch", func(t *testing.T) {
		items := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		items[0].SnapshotPrice = "0.02"
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil, "l19 price "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40002})
		assertResult(t, "价格复核失败", resp.RequestTraceID, "price_mismatch", "order-svc", "readonly_reject")
	})

	t.Run("coupon_invalid", func(t *testing.T) {
		tpl := s.createCouponTemplateScoped(t, "l19-glass-"+s.f.ClientMsgID(), []string{"glass"})
		cid := s.issueCoupon(t, tpl, fx.CustomerA.UserID)
		items := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, &cid, nil, "l19 coupon "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40004})
		assertResult(t, "券核验失败", resp.RequestTraceID, "coupon_invalid", "order-svc", "readonly_reject")
	})

	t.Run("moq_not_met", func(t *testing.T) {
		pf, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
			Category: "bone-china", Pattern: "l19-moq-" + s.f.ClientMsgID(),
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "11in", BasePrice: "25.00", Moq: 60}},
		})
		if err != nil {
			t.Fatalf("建产品: %v", err)
		}
		if err := testkit.SetProductStatus(ctx, kit, s.admin, pf.ProductID, "on_sale"); err != nil {
			t.Fatalf("上架: %v", err)
		}
		price, err := testkit.RoundPrice2("25.00", s.region[fx.CustomerA.RegionID], s.quality[1])
		if err != nil {
			t.Fatalf("重算价: %v", err)
		}
		items := []testkit.OrderItemInput{{SkuID: pf.Skus[0].SKUID, Qty: 1, SnapshotPrice: price}}
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil, "l19 moq "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40003})
		assertResult(t, "起订量不足", resp.RequestTraceID, "moq_not_met", "order-svc", "readonly_reject")
	})

	t.Run("hash_mismatch", func(t *testing.T) {
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		// 提交与合同不一致的 document_hash（64 位 hex 但非合同值）。
		wrong := "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
		resp, err := of.SignContractWithSig(ctx, fx.CustomerA.CertID, wrong, "AAAA")
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		assertResult(t, "合同 hash 比对失败", resp.RequestTraceID, "hash_mismatch", "ca-svc", "sign_contract")
		_ = cv
	})

	t.Run("cert_owner_mismatch", func(t *testing.T) {
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		sig, err := testkit.ContractSign(fx.CustomerB.RSAKey, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签名: %v", err)
		}
		// 本人订单 + 他人证书 → 证书归属不符。
		resp, err := of.SignContractWithSig(ctx, fx.CustomerB.CertID, cv.DocumentHash, sig)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
		assertResult(t, "证书归属不符", resp.RequestTraceID, "cert_owner_mismatch", "ca-svc", "sign_contract")
	})

	t.Run("signature_invalid", func(t *testing.T) {
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		// hash 比对/状态前置/证书归属三步均通过，但签名是对**另一个** hash 签的 → VerifySignature valid=false。
		other := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		sig, err := testkit.ContractSign(fx.CustomerA.RSAKey, other)
		if err != nil {
			t.Fatalf("签名: %v", err)
		}
		resp, err := of.SignContractWithSig(ctx, fx.CustomerA.CertID, cv.DocumentHash, sig)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		// §9.3 签章未通过分支（封闭清单）：{verified:false, reason_code}。
		testkit.ExpectExactKeys(t, m, "verified", "reason_code")
		if m["verified"] != false {
			t.Fatalf("应 verified=false: %v", m["verified"])
		}
		assertResult(t, "验签不通过", resp.RequestTraceID, "signature_invalid", "order-svc", "submit_signature")
	})

	t.Run("cross_bound_rejected", func(t *testing.T) {
		tpl := s.createCouponTemplate(t, "l19-cross-"+s.f.ClientMsgID())
		resp := s.do(t, fx.SalesB, http.MethodPost, "/api/v1/sales/coupons/issue",
			map[string]any{"template_id": tpl, "customer_id": fx.CustomerA.UserID}, fx.CustomerA.UserID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
		assertResult(t, "越权发券", resp.RequestTraceID, "cross_bound_rejected", "product-svc", "issue_coupon")
	})

	t.Run("pop_invalid", func(t *testing.T) {
		email := s.f.Email("l19pop")
		s.sendRegistrationOTP(t, email)
		code := s.registrationOTP(t, email)
		nonceID, nonce := s.challenge(t)
		key, err := testkit.GenerateRSAKey(2048)
		if err != nil {
			t.Fatalf("RSA: %v", err)
		}
		pem, err := testkit.PublicKeySPKIPEM(&key.PublicKey)
		if err != nil {
			t.Fatalf("PEM: %v", err)
		}
		// 用**另一把**密钥签 PoP → 验签失败。
		other, err := testkit.GenerateRSAKey(2048)
		if err != nil {
			t.Fatalf("RSA2: %v", err)
		}
		sig, err := testkit.PoPSign(other, email, pem, nonce)
		if err != nil {
			t.Fatalf("PoP: %v", err)
		}
		resp := s.doAnon(t, http.MethodPost, "/api/v1/auth/register", map[string]any{
			"email": email, "password": s.f.Password(), "name": "E2E L19 PoP",
			"country": "CN", "region_id": 1, "language": "zh", "role": roleCustomer,
			"public_key_pem": pem, "code": code, "nonce_id": nonceID, "pop_signature": sig,
		}, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		assertResult(t, "PoP 验签失败", resp.RequestTraceID, "pop_invalid", "user-svc", "register")
	})

	t.Run("reset_by_admin", func(t *testing.T) {
		empID := s.res.dispEmployee.UserID
		resp := s.do(t, fx.SeniorAdmin, http.MethodPost, "/api/v1/admin/employees/"+empID+"/reset-password", nil, empID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		assertResult(t, "管理员重置口令", resp.RequestTraceID, "reset_by_admin", "user-svc", "employee_password_reset")
	})

	t.Run("sales_unbound", func(t *testing.T) {
		// sales_unbound 属 **order-svc 下单只读校验**（CR2①：无绑定销售即阻断创建，
		// action=readonly_reject），不是 notify WS 握手拒绝——后者只回 403 文案、不落该 result。
		items := s.itemsFor(t, s.res.product, fx.CustomerD.RegionID)
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerD, items, nil, nil,
			"l19 unbound "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		assertResult(t, "无绑定销售下单阻断", resp.RequestTraceID, "sales_unbound", "order-svc", "readonly_reject")
	})

	// 其余取值的归属与原因（不在本用例伪造触发）。
	t.Run("other_values_ownership", func(t *testing.T) {
		notes := []struct{ value, owner, reason string }{
			{"quota_exceeded", "contract TestContract_RateLimitContract", "限流触发已在该用例内按 GW16② 检索 result=quota_exceeded（本用例不重复击穿共享桶）"},
			{"failed", "./disruptive", "通用失败需真实上游/对象存储故障（阶段 12）；PR 线不注入故障"},
			// url_expired 只由 notify-svc 的 #16 提单附件路径落审计（email_attachment_failed）：
			// 预签名 PUT 过期由对象存储直接拒绝，product-svc presign 不落该 result，PR 线无触发路径。
			{"url_expired", "./timetravel", "#16 提单生成事件携带已过期的下载 URL 且非人工重放（阶段 12 时间回拨）"},
			{"reuse_detected", "journey TestJourney_IDN006", "refresh >60s 复用触发 RevokeAll，该用例按 trace 检索 result=reuse_detected"},
			{"download_failed", "./timetravel", "#16 提单附件下载失败须截止后提单链路（阶段 12）"},
		}
		for _, n := range notes {
			t.Logf("L19 %s → %s：%s", n.value, n.owner, n.reason)
		}
		if err := kit.BindBlocked("E2E-CT-H-L19-DL", http.MethodGet, "/api/v1/orders/{id}/media/download",
			"./timetravel", "L19 download_failed 须 #16 提单附件下载失败（截止后链路，阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
		if err := kit.BindBlocked("E2E-CT-H-L19-URL-EXPIRED", http.MethodGet, "/api/v1/orders/{id}/media/download",
			"./timetravel", "L19 url_expired 须 #16 提单生成事件携带已过期的下载 URL 且非人工重放（notify-svc email_attachment_failed，阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
		if err := kit.BindBlocked("E2E-CT-H-L19-FAILED", http.MethodGet, "/api/v1/dashboard",
			"./disruptive", "L19 failed（通用失败）须真实上游/对象存储故障（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
	})
}
