package contract

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §9.3 order-svc 的 PR 可达 operation 真实功能用例。
// 截止后才可达的分支（履约/质检/出运/提单/验收/尾款/媒体成功分支/卡单命中行与人工完结）
// 由 restPRUnreachableBlocked 逐条标 BLOCKED，本文件只执行截止前分支。

func restOrderOps(t *testing.T, s *contractSetup) {
	fx := s.fx

	t.Run("create_list_detail", func(t *testing.T) {
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/orders")

		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-ORD", http.MethodGet, "/api/v1/orders")

		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID, nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectNoStore(t, resp)
		m := mapOf(t, resp)
		if m["order_id"] != of.OrderID || m["status"] != "PENDING" {
			t.Fatalf("订单详情不符: %v", m)
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodGet, "/api/v1/orders/{id}")
		s.res.orderLifecycle = of
	})

	t.Run("contract_and_signature", func(t *testing.T) {
		of := s.res.orderLifecycle
		cv, err := of.GetContract(s.ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		if cv.Status != "generated" || len(cv.DocumentHash) != 64 {
			t.Fatalf("合同应 generated 且 hash 64 位 hex: %+v", cv)
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodGet, "/api/v1/orders/{id}/contract")

		resp, err := of.SignContract(s.ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// §9.3 签章响应（封闭清单）：{verified:true, signature_id, signed_at}。
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "verified", "signature_id", "signed_at")
		if m["verified"] != true {
			t.Fatalf("签章应 verified=true: %v", m["verified"])
		}
		testkit.ExpectUTCFields(t, m, "signed_at")
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/orders/{id}/contract/signatures")
	})

	t.Run("payment_lifecycle", func(t *testing.T) {
		of := s.res.orderLifecycle
		if err := s.kit.VerifyL18Audit(s.ctx, "支付单创建审计", of.PaymentNo, map[string]string{
			"resource": "payment:" + of.PaymentNo, "service": "payment-svc", "action": "create_payment", "result": "success",
		}, time.Now().Add(-10*time.Minute), "success"); err != nil {
			t.Fatalf("payment-svc create_payment 审计未命中: %v", err)
		}
		// 收银台取数（唯一 pay_token REST 出口，no-store）。
		cv, raw, err := of.CashierGet(s.ctx, of.PaymentNo)
		if err != nil {
			t.Fatalf("收银台取数: %v", err)
		}
		testkit.ExpectNoStore(t, raw)
		if cv.PaymentNo != of.PaymentNo || cv.OrderID != of.OrderID {
			t.Fatalf("收银台取数身份不符: payment_no=%s order_id=%s", cv.PaymentNo, cv.OrderID)
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodGet, "/api/v1/payments/{payment_no}")

		// payments/latest：明确不含 pay_token。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/payments/latest", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectNoStore(t, resp)
		m := mapOf(t, resp)
		if _, ok := m["pay_token"]; ok {
			t.Fatal("payments/latest 明确不含 pay_token（OR19）")
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodGet, "/api/v1/orders/{id}/payments/latest")

		// 收银台关单 → 重开（原单须 CLOSED/FAILED）。
		cancelResp, err := of.CashierCancel(s.ctx, of.PaymentNo)
		if err != nil {
			t.Fatalf("收银台关单: %v", err)
		}
		testkit.ExpectStatus(t, cancelResp, http.StatusOK)
		cm := mapOf(t, cancelResp)
		testkit.ExpectExactKeys(t, cm, "payment_no", "status")
		if cm["status"] != "CLOSED" {
			t.Fatalf("关单后状态应 CLOSED, got %v", cm["status"])
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "支付单关闭审计", of.PaymentNo, map[string]string{
			"resource": "payment:" + of.PaymentNo, "service": "payment-svc", "action": "close_payment", "result": "success",
		}, time.Now().Add(-10*time.Minute), "success"); err != nil {
			t.Fatalf("close_payment 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/cashier/{payment_no}/cancel")

		reopenResp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/payments",
			map[string]string{"payment_type": "DEPOSIT"}, of.OrderID)
		testkit.ExpectStatus(t, reopenResp, http.StatusOK)
		// §9.3 该行登记响应为 {payment_no, pay_token, expire_at, biz_no, seq}（5 键，含台账定位字段）。
		testkit.ExpectExactKeys(t, mapOf(t, reopenResp), "payment_no", "pay_token", "expire_at", "biz_no", "seq")
		var reopened struct {
			PaymentNo string `json:"payment_no"`
			PayToken  string `json:"pay_token"`
			ExpireAt  string `json:"expire_at"`
		}
		testkit.DecodeJSON(t, reopenResp, &reopened)
		if reopened.PaymentNo == "" || reopened.PaymentNo == of.PaymentNo || reopened.PayToken == "" {
			t.Fatalf("重开应产生新支付单与凭据: old_payment_no=%s new_payment_no=%s pay_token_present=%t",
				of.PaymentNo, reopened.PaymentNo, reopened.PayToken != "")
		}
		testkit.ExpectISO8601UTC(t, reopened.ExpireAt)
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/orders/{id}/payments")

		// 确认付款（90%/10% 随机，仅对同单同 token 的明确 FAILED 有界重试，PAY16）。
		s.confirmUntilSuccess(t, of, reopened.PaymentNo, reopened.PayToken)
		if err := s.kit.VerifyL18Audit(s.ctx, "支付确认审计", reopened.PaymentNo, map[string]string{
			"resource": "payment:" + reopened.PaymentNo, "service": "payment-svc", "action": "confirm_payment", "result": "success",
		}, time.Now().Add(-10*time.Minute), "success"); err != nil {
			t.Fatalf("confirm_payment 审计未命中: %v", err)
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/cashier/{payment_no}/confirm")
	})

	t.Run("cancel_pending", func(t *testing.T) {
		of := s.res.orderCancel
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/cancel", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		assertOrderDetailKeys(t, m)
		if m["status"] != "CANCELLED" {
			t.Fatalf("PENDING 段取消应返回 CANCELLED 快照, got %v", m["status"])
		}
		if m["cancelled_at"] == nil {
			t.Fatal("取消快照应含 cancelled_at")
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPost, "/api/v1/orders/{id}/cancel")
	})

	t.Run("coupon_redeem_refund_rollback", func(t *testing.T) {
		couponID := s.res.couponID
		of, err := testkit.NewOrderFlow(s.ctx, s.kit, fx.CustomerA, s.itemsFor(t, s.res.product, fx.CustomerA.RegionID),
			&couponID, nil, "e2e coupon rollback "+s.kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("用券下单: %v", err)
		}
		cv, err := of.GetContract(s.ctx)
		if err != nil {
			t.Fatalf("取用券合同: %v", err)
		}
		signResp, err := of.SignContract(s.ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("用券合同签章: %v", err)
		}
		testkit.ExpectStatus(t, signResp, http.StatusOK)
		if _, err := of.PayDepositUntilSuccess(s.ctx, 20); err != nil {
			t.Fatalf("用券订单定金: %v", err)
		}
		if _, err := testkit.WaitOrderStatus(s.ctx, s.kit, s.obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("用券订单未到 SOURCING: %v", err)
		}
		// 取消前先确认「已核销」这个前置：否则下面回滚到 unused 对从未核销的券同样成立。
		redeemed, found, err := s.obs.CouponInstanceByID(s.ctx, couponID)
		if err != nil || !found {
			t.Fatalf("查核销后的券实例: found=%t err=%v", found, err)
		}
		if redeemed.Status != "used" || redeemed.UsedAt == nil {
			t.Fatalf("定金成功后券应已核销, got status=%s used_at=%v", redeemed.Status, redeemed.UsedAt)
		}
		upstream, ledger, err := s.obs.PaymentStatusesByNo(s.ctx, of.OrderID, of.PaymentNo)
		if err != nil {
			t.Fatalf("查定金支付状态: %v", err)
		}
		if upstream != "SUCCESS" || ledger != "SUCCESS" {
			t.Fatalf("确认后上游/台账应 SUCCESS, got upstream=%s ledger=%s", upstream, ledger)
		}
		since := time.Now().Add(-10 * time.Minute)
		resp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/cancel", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// 退款须落到支付事实：上游原单与订单台账都转 REFUNDED（不只看订单 CANCELLED）。
		if err := s.kit.Eventually(s.ctx, "取消后退款、合同作废与券回滚", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			contract, err := of.GetContract(s.ctx)
			if err != nil {
				return false, "", err
			}
			coupon, found, err := s.obs.CouponInstanceByID(s.ctx, couponID)
			if err != nil || !found {
				return false, "", err
			}
			upstream, ledger, err := s.obs.PaymentStatusesByNo(s.ctx, of.OrderID, of.PaymentNo)
			if err != nil {
				return false, "", err
			}
			snap := fmt.Sprintf("contract=%s coupon=%s used_at_nil=%t upstream=%s ledger=%s",
				contract.Status, coupon.Status, coupon.UsedAt == nil, upstream, ledger)
			return contract.Status == "voided" && coupon.Status == "unused" && coupon.UsedAt == nil &&
				upstream == "REFUNDED" && ledger == "REFUNDED", snap, nil
		}); err != nil {
			t.Fatalf("退款/合同作废/券回滚未收敛: %v", err)
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "券回滚审计", couponID, map[string]string{
			"resource": "coupon:" + couponID, "service": "product-svc", "action": "rollback_coupon", "result": "success",
		}, since, "success"); err != nil {
			t.Fatalf("rollback_coupon 审计未命中: %v", err)
		}
		contractID, err := s.obs.ContractIDByOrderID(s.ctx, of.OrderID)
		if err != nil {
			t.Fatalf("读合同 ID: %v", err)
		}
		if err := s.kit.VerifyL18Audit(s.ctx, "合同作废审计", contractID, map[string]string{
			"resource": "contract:" + contractID, "service": "ca-svc", "action": "void_contract", "result": "success",
		}, since, "success"); err != nil {
			t.Fatalf("void_contract 审计未命中: %v", err)
		}
		// 退款审计（payment-svc refund_payment，resource=payment:<payment_no>）：退款由取消编排异步触发，
		// 不带本次请求的 trace，以支付单号作本轮定位键。
		refundDocs, err := s.kit.WaitAuditLog(s.ctx, "取消后退款审计", of.OrderID, map[string]string{
			"resource": "payment:" + of.PaymentNo, "service": "payment-svc",
			"action": "refund_payment", "result": "success",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("退款审计未落: %v", err)
		}
		if err := testkit.CheckAuditL17(refundDocs); err != nil {
			t.Fatal(err)
		}
		if err := s.kit.RecordL18Retrieval(refundDocs, "payment-svc", "refund_payment", "success", map[string]string{
			"resource": "payment:" + of.PaymentNo, "service": "payment-svc", "action": "refund_payment", "result": "success",
		}); err != nil {
			t.Fatalf("登记 refund_payment: %v", err)
		}
	})

	t.Run("assignment_sourcing_window", func(t *testing.T) {
		s.ensureSourcing(t)
		of := s.res.sourcingOf
		resp := s.do(t, s.admin, http.MethodPut, "/api/v1/orders/"+of.OrderID+"/assignment",
			map[string]string{"inspector_id": fx.Inspector.UserID}, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		assertOrderDetailKeys(t, m)
		if m["status"] != "SOURCING" {
			t.Fatalf("指派窗口内应返回变更后快照, got %v", m["status"])
		}
		s.bind(t, "E2E-CT-REST-ORD", http.MethodPut, "/api/v1/orders/{id}/assignment")
	})

	t.Run("media_precondition_and_download_registry", func(t *testing.T) {
		oid := s.res.orderA.OrderID
		// 状态前置不满足（PENDING）→ 409（可达分支）；成功分支须 IN_PRODUCTION/QC_PASSED → BLOCKED。
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/orders/"+oid+"/media/presign",
			map[string]string{"purpose": "qc_report", "content_type": "image/jpeg"}, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		s.bind(t, "E2E-CT-REST-ORD-PRE", http.MethodPost, "/api/v1/orders/{id}/media/presign")

		// 登记行缺失 → 404（不得靠 object_key 字符串猜用途）。
		resp = s.do(t, fx.CustomerA, http.MethodGet,
			"/api/v1/orders/"+oid+"/media/download?object_key="+s.res.galleryKey, nil, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
		s.bind(t, "E2E-CT-REST-ORD-404", http.MethodGet, "/api/v1/orders/{id}/media/download")
	})

	t.Run("ops_lists_envelope", func(t *testing.T) {
		// PR 线验信封与分页；命中行：payment-reopen-exhausted 在本文件另一个子用例构造并断言
		// OR20② 字段集；saga-compensations / stuck-orders 的命中行须注入/回拨（已登记 BLOCKED）。
		for _, path := range []string{
			"/api/v1/admin/ops/payment-reopen-exhausted",
			"/api/v1/admin/ops/saga-compensations",
			"/api/v1/admin/ops/stuck-orders",
		} {
			resp := s.do(t, fx.SeniorAdmin, http.MethodGet, path+"?page=1&page_size=20", nil, "")
			testkit.ExpectStatus(t, resp, http.StatusOK)
			m := mapOf(t, resp)
			testkit.ExpectExactKeys(t, m, "total", "page", "page_size", "items")
			s.bind(t, "E2E-CT-REST-OPS", http.MethodGet, path)
		}
	})

	t.Run("reopen_exhausted_hit_row", func(t *testing.T) {
		// OR20 ② 命中行（PAY17：同 (order_id, payment_type) 已受理支付单 ≥5 张）：
		// 新单首张定金单（seq=1）→ 关单 → 重开（seq=2）……重复至第 5 张已受理。
		of := s.newOrder(t, fx.CustomerA, s.res.product)
		payNo := of.PaymentNo
		for seq := 1; seq <= 5; seq++ {
			cancelResp, err := of.CashierCancel(s.ctx, payNo)
			if err != nil {
				t.Fatalf("第 %d 张支付单关单: %v", seq, err)
			}
			testkit.ExpectStatus(t, cancelResp, http.StatusOK)
			cm := mapOf(t, cancelResp)
			testkit.ExpectExactKeys(t, cm, "payment_no", "status")
			if cm["status"] != "CLOSED" {
				t.Fatalf("第 %d 张支付单关单后应 CLOSED, got %v", seq, cm["status"])
			}
			if seq == 5 {
				break
			}
			reopenResp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/payments",
				map[string]string{"payment_type": "DEPOSIT"}, of.OrderID)
			testkit.ExpectStatus(t, reopenResp, http.StatusOK)
			rm := mapOf(t, reopenResp)
			next, _ := rm["payment_no"].(string)
			if next == "" || next == payNo {
				t.Fatalf("第 %d 次重开应产生新支付单: prev=%s next=%q", seq+1, payNo, next)
			}
			payNo = next
		}
		exhaustedResp := s.do(t, fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/payments",
			map[string]string{"payment_type": "DEPOSIT"}, of.OrderID)
		testkit.ExpectError(t, exhaustedResp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		if err := s.kit.VerifyL18Audit(s.ctx, "支付重开耗尽审计", payNo, map[string]string{
			"resource": "payment:" + payNo, "service": "payment-svc", "action": "reopen_exhausted", "result": "quota_exceeded",
		}, time.Now().Add(-10*time.Minute), "quota_exceeded"); err != nil {
			t.Fatalf("reopen_exhausted 审计未命中: %v", err)
		}
		// 列表按 order_id ASC 稳定排序，分页定位本轮订单并断言 OR20② 条目字段集。
		found := false
		for page := 1; page <= 20 && !found; page++ {
			resp := s.do(t, fx.SeniorAdmin, http.MethodGet,
				fmt.Sprintf("/api/v1/admin/ops/payment-reopen-exhausted?page=%d&page_size=100", page), nil, "")
			testkit.ExpectStatus(t, resp, http.StatusOK)
			m := mapOf(t, resp)
			testkit.ExpectExactKeys(t, m, "total", "page", "page_size", "items")
			items := itemsOf(t, resp)
			for _, it := range items {
				row := it.(map[string]any)
				// OR20 ② 响应项字段集（权威源）：{order_id, order_no, payment_type, payment_count}。
				testkit.ExpectExactKeys(t, row, "order_id", "order_no", "payment_type", "payment_count")
				if row["order_id"] == of.OrderID {
					found = true
					if row["payment_type"] != "DEPOSIT" {
						t.Fatalf("payment_type = %v, want DEPOSIT", row["payment_type"])
					}
					if got := intValue(t, row["payment_count"]); got != 5 {
						t.Fatalf("payment_count = %d, want 5", got)
					}
				}
			}
			if len(items) < 100 {
				break
			}
		}
		if !found {
			t.Fatal("已受理 5 张定金单的订单未出现在 payment-reopen-exhausted 列表（OR20 ② 命中行）")
		}
	})
}
