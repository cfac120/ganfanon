package resilience

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 11 类 order-svc PR 可达端点。截止后端口（production/progress/qc/shipment/bl/acceptance/media-presign）
// 在 contract 侧标 BLOCKED。confirm/orders/signatures/payments 的并发竞态另见第 1/3/10 类，此处给逐端点重放终态。

func behaviorOrder(t *testing.T, s *rsSetup) {
	ctx, kit, obs := s.ctx, s.kit, s.obs
	admin := s.admin
	sales := s.sales(t, "rsbo-sales")
	cust := s.customer(t, "rsbo-cust", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)

	// ③ 收银台关单：已 CLOSED 重复关单 no-op（200 CLOSED）。
	t.Run("post_cashier_payment_no_cancel", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		r1, err := of.CashierCancel(ctx, of.PaymentNo)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		r2, err := of.CashierCancel(ctx, of.PaymentNo)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		var m map[string]any
		testkit.DecodeJSON(t, r2, &m)
		if m["status"] != "CLOSED" {
			t.Fatalf("重复关单应 no-op CLOSED: status=%v", m["status"])
		}
	})

	// 声明：confirm SUCCESS 后重放经 order-svc 门禁 409，不新增 transaction（支付层幂等见第 3 类）。
	t.Run("post_cashier_payment_no_confirm", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		if err := s.waitDepositPaid(ctx, of); err != nil {
			t.Fatal(err)
		}
		r2, err := of.CashierConfirm(ctx, of.PaymentNo, of.PayTokenValue())
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		txns, err := obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil || len(txns) != 1 {
			t.Fatalf("重放 confirm 不得新增 transaction: %+v err=%v", txns, err)
		}
	})

	// 声明：POST /orders 同键同体重放返回同订单（OR16，详见第 1 类）。
	t.Run("post_orders", func(t *testing.T) {
		items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
		key := s.f.IdempotencyKey()
		addr := "rsbo orders " + kit.RunID
		r1, err := testkit.CreateOrderRaw(ctx, cust, items, nil, nil, addr, key)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		o1, err := testkit.DecodeCreateOrder(r1)
		if err != nil {
			t.Fatalf("解码首次下单响应: %v", err)
		}
		r2, err := testkit.CreateOrderRaw(ctx, cust, items, nil, nil, addr, key)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		o2, err := testkit.DecodeCreateOrder(r2)
		if err != nil {
			t.Fatalf("解码重放下单响应: %v", err)
		}
		if o1.Order.OrderID != o2.Order.OrderID {
			t.Fatalf("同键重放应同订单: %s vs %s", o1.Order.OrderID, o2.Order.OrderID)
		}
	})

	// 声明：assignment 同值幂等不写审计（OR15）。
	t.Run("put_orders_id_assignment", func(t *testing.T) {
		insp, err := testkit.CreateEmployee(ctx, kit, s.bootstrap, s.f, "inspector", "rsbo-insp", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		of := s.signedOrder(t, cust, pf, nil)
		if err := s.waitDepositPaid(ctx, of); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"inspector_id": insp.UserID})
		spec := testkit.RequestSpec{Method: http.MethodPut, Path: "/api/v1/orders/" + of.OrderID + "/assignment", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID}
		r1, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		// 首次指派审计恰 1（按本轮订单 resource 定位）。
		detail, err := of.Customer.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + of.OrderID, BusinessID: of.OrderID})
		if err != nil {
			t.Fatal(err)
		}
		var dm map[string]any
		testkit.DecodeJSON(t, detail, &dm)
		orderNoStr, _ := dm["order_no"].(string)
		since := time.Now().Add(-10 * time.Minute)
		if _, err := kit.WaitAuditLog(ctx, "首次指派审计", of.OrderID, map[string]string{
			"service": "order-svc", "action": "order_staff_assigned", "resource": "order:" + orderNoStr,
		}, since, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("首次指派审计未命中: %v", err)
		}
		// 同值重放 → 200；随后改派再还原产生正向 marker，待其导出后断言同值重放 trace 无审计。
		r2, err := admin.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		otherInspector, err := testkit.CreateEmployee(ctx, kit, s.bootstrap, s.f, "inspector", "rsbo-insp-marker", testkit.IdentitySpec{})
		if err != nil {
			t.Fatal(err)
		}
		changedSpec := spec
		changedSpec.Body, _ = json.Marshal(map[string]string{"inspector_id": otherInspector.UserID})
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
		s.expectNoAuditForReplay(t, of.OrderID, r2, positive)
		finalRow, found, err := obs.OrderByID(ctx, of.OrderID)
		if err != nil || !found {
			t.Fatalf("读改派还原后的订单: found=%v err=%v", found, err)
		}
		if finalRow.InspectorID == nil || *finalRow.InspectorID != insp.UserID {
			t.Fatalf("改派还原后监造人应为首次指派者: got=%v want=%s", finalRow.InspectorID, insp.UserID)
		}
	})

	// ③ 订单取消：PENDING 取消后重复取消 409。
	t.Run("post_orders_id_cancel", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		spec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID}
		r1, err := cust.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		r2, err := cust.Do(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, r2, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
	})

	// ① 签章 order_id UNIQUE：重放不新增行（详见第 10 类）。
	t.Run("post_orders_id_contract_signatures", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		cv, err := of.GetContract(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := testkit.ContractSign(cust.RSAKey, cv.DocumentHash)
		if err != nil {
			t.Fatal(err)
		}
		r2, err := of.SignContractWithSig(ctx, cust.CertID, cv.DocumentHash, sig)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		if n, err := obs.SignatureCountByOrder(ctx, of.OrderID); err != nil || n != 1 {
			t.Fatalf("签章重放不得新增行: n=%d err=%v", n, err)
		}
	})

	// 声明：payments 重开台账 PK 兜底——关单后重开新 seq，旧单 confirm 409（详见第 3 类）。
	// 「不重复发事件与通知」为空要求：order-svc 的 insertEvent 调用点（contract.go / payment_finish.go /
	// cancel.go / advance.go / payment_reconcile.go）不含 payment.go 的 ReopenPayment，重开支付单不发事件——
	// 核对：grep -rn "insertEvent(" services/order-svc/internal/ --include=*.go | grep -v _test。
	t.Run("post_orders_id_payments", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		oldToken := of.PayTokenValue()
		if _, err := of.CashierCancel(ctx, of.PaymentNo); err != nil {
			t.Fatal(err)
		}
		reopenSpec := testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/payments",
			Body: []byte(`{"payment_type":"DEPOSIT"}`), Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID}
		reopen, err := cust.Do(ctx, reopenSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, reopen, http.StatusOK)
		var ro struct {
			PaymentNo string `json:"payment_no"`
			PayToken  string `json:"pay_token"`
			Seq       int    `json:"seq"`
		}
		testkit.DecodeJSON(t, reopen, &ro)
		if ro.Seq != 2 || ro.PaymentNo == of.PaymentNo {
			t.Fatalf("重开应新单 seq2: old=%s new=%s seq=%d", of.PaymentNo, ro.PaymentNo, ro.Seq)
		}
		replay, err := cust.Do(ctx, reopenSpec)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectStatus(t, replay, http.StatusOK)
		var replayRO struct {
			PaymentNo string `json:"payment_no"`
			Seq       int    `json:"seq"`
		}
		testkit.DecodeJSON(t, replay, &replayRO)
		if replayRO.PaymentNo != ro.PaymentNo || replayRO.Seq != 2 {
			t.Fatalf("重复重开应复用 seq2 当前单: first=%s/%d replay=%s/%d", ro.PaymentNo, ro.Seq, replayRO.PaymentNo, replayRO.Seq)
		}
		oldConfirm, err := of.CashierConfirm(ctx, of.PaymentNo, oldToken)
		if err != nil {
			t.Fatal(err)
		}
		testkit.ExpectError(t, oldConfirm, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// 重复重开（已 seq2 INIT）→ 复用当前单或按台账幂等，不产生 seq3 幻影行。
		txns, err := obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil || len(txns) != 2 {
			t.Fatalf("重开后应 2 张 DEPOSIT 单: %+v err=%v", txns, err)
		}
	})

}
