package resilience

import (
	"context"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 10 类：同内容并发重放分别断言终态。
// PR 可达部分——签章重放（CT8）：不重写 contract_signed_at、#6 只发一次；齐射留 order-svc span 重叠证据。
// 截止后部分——同指纹 QC / shipment / BL 重放、取消声明与生产开始/提单落库并发（GC32-19/25/27）需
// IN_PRODUCTION/QC_PASSED/SHIPPED 等截止后状态，PR 线不可达 → 放 ./timetravel，阶段 12 执行后回填，
// 回填前 PR 线标 BLOCKED 并写明依赖（本用例登记落位）。

func TestResilience_SignatureReplay(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	sales := s.sales(t, "rss10")
	cust := s.customer(t, "rso10", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)
	of := s.signedOrder(t, cust, pf, nil) // 首次签章（200 verified）

	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	sig, err := testkit.ContractSign(cust.RSAKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("生成签名: %v", err)
	}
	// 首次签章后的基准：contract_signed_at + 签章行 1 + #6 一次。
	baseRow, found, err := obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found || baseRow.ContractSignedAt == nil {
		t.Fatalf("首次签章后应有 contract_signed_at: found=%v err=%v", found, err)
	}
	baseSignedAt := *baseRow.ContractSignedAt
	if n, err := obs.SignatureCountByOrder(ctx, of.OrderID); err != nil || n != 1 {
		t.Fatalf("首次签章应 1 行: n=%d err=%v", n, err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, sales, "#6", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 首次未到: %v", err)
	}

	// 并发重放同一签名（同 cert_id/hash/signature）。
	const n = 4
	results := s.fireSalvo(t, cust, "并发签章重放", of.OrderID, "order-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		return of.SignContractWithSig(ctx, cust.CertID, cv.DocumentHash, sig)
	})
	for _, r := range results {
		testkit.ExpectStatus(t, r, http.StatusOK)
	}
	// 不重写 contract_signed_at、签章行仍 1。
	afterRow, _, err := obs.OrderByID(ctx, of.OrderID)
	if err != nil {
		t.Fatalf("读重放后订单: %v", err)
	}
	if afterRow.ContractSignedAt == nil || !afterRow.ContractSignedAt.Equal(baseSignedAt) {
		t.Fatalf("重放不得重写 contract_signed_at: base=%v after=%v", baseSignedAt, afterRow.ContractSignedAt)
	}
	if cnt, err := obs.SignatureCountByOrder(ctx, of.OrderID); err != nil || cnt != 1 {
		t.Fatalf("重放不得新增签章行: cnt=%d err=%v", cnt, err)
	}
	// #6 只发一次（重放不重发）。
	items, _, err := testkit.ListNotifications(ctx, sales, "#6", "", 100)
	if err != nil {
		t.Fatalf("inbox #6: %v", err)
	}
	var sixCount int
	for _, it := range items {
		if it.Type == "#6" && it.RefID != nil && *it.RefID == of.OrderID {
			sixCount++
		}
	}
	if sixCount != 1 {
		t.Fatalf("#6 应恰 1 次（重放不重发），得 %d", sixCount)
	}

	// 先付款后签章（CR5 已付款补推进）：签章成功后在 contract.go 统一调 QueryAndReconcile
	// （逐行 QueryPayment + 台账回写 + 推进），覆盖「先付款后签章」与支付事件丢失/在途；
	// 首次签章把 PENDING→CONFIRMED→SOURCING 并发 #4（OrderDepositPaid）与 order.confirmed；
	// 并发重放同一签名时订单已非 PENDING，advanceDepositTx 直接 return nil——不得重复推进、
	// 不得重发 #4/#6、不得重写 contract_signed_at。
	t.Run("pay_first_sign_then_replay", func(t *testing.T) {
		items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
		of2, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e rs pay-first "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单（先付款后签章）: %v", err)
		}
		// 先驱动定金支付单 SUCCESS；未签章订单恒 PENDING（签章是 CR5 推进前置）。
		if err := s.waitDepositTxnSuccess(ctx, of2); err != nil {
			t.Fatalf("定金支付单 SUCCESS: %v", err)
		}
		preRow, found, err := obs.OrderByID(ctx, of2.OrderID)
		if err != nil || !found {
			t.Fatalf("读付款后订单: found=%v err=%v", found, err)
		}
		if preRow.Status != "PENDING" {
			t.Fatalf("未签章前订单应仍 PENDING（补推进由签章触发）: %s", preRow.Status)
		}
		cv2, err := of2.GetContract(ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		sig2, err := testkit.ContractSign(cust.RSAKey, cv2.DocumentHash)
		if err != nil {
			t.Fatalf("生成签名: %v", err)
		}
		first, err := of2.SignContractWithSig(ctx, cust.CertID, cv2.DocumentHash, sig2)
		if err != nil {
			t.Fatalf("首次签章: %v", err)
		}
		testkit.ExpectStatus(t, first, http.StatusOK)
		// 已付款补推进：PENDING→CONFIRMED→SOURCING。
		if err := kit.Eventually(ctx, "已付款补推进到 SOURCING", of2.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			row, found, err := obs.OrderByID(ctx, of2.OrderID)
			if err != nil {
				return false, "", err
			}
			if !found {
				return false, "row not found", nil
			}
			return row.Status == "SOURCING", "status=" + row.Status, nil
		}); err != nil {
			t.Fatalf("已付款补推进未到 SOURCING: %v", err)
		}
		baseRow2, _, err := obs.OrderByID(ctx, of2.OrderID)
		if err != nil || baseRow2.ContractSignedAt == nil {
			t.Fatalf("首次签章后应有 contract_signed_at: err=%v", err)
		}
		baseSignedAt2 := *baseRow2.ContractSignedAt
		if n, err := obs.SignatureCountByOrder(ctx, of2.OrderID); err != nil || n != 1 {
			t.Fatalf("首次签章应 1 行: n=%d err=%v", n, err)
		}
		if evs, err := obs.OutboxEventsByType(ctx, of2.OrderID, "OrderDepositPaid"); err != nil || len(evs) != 1 {
			t.Fatalf("补推进应恰发 1 次 OrderDepositPaid（#4）: n=%d err=%v", len(evs), err)
		}
		if _, err := testkit.WaitInbox(ctx, kit, sales, "#6", of2.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#6 首次未到: %v", err)
		}
		// 并发重放同一签名：继续执行补推进裁决，但无待推进事实 → 不重复推进、不重发 #4/#6。
		const n2 = 4
		results2 := s.fireSalvo(t, cust, "并发签章重放（先付款后签章）", of2.OrderID, "order-svc", n2, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
			return of2.SignContractWithSig(ctx, cust.CertID, cv2.DocumentHash, sig2)
		})
		for _, r := range results2 {
			testkit.ExpectStatus(t, r, http.StatusOK)
		}
		afterRow2, _, err := obs.OrderByID(ctx, of2.OrderID)
		if err != nil {
			t.Fatalf("读重放后订单: %v", err)
		}
		if afterRow2.Status != "SOURCING" {
			t.Fatalf("重放不得回退或重复推进: status=%s", afterRow2.Status)
		}
		if afterRow2.ContractSignedAt == nil || !afterRow2.ContractSignedAt.Equal(baseSignedAt2) {
			t.Fatalf("重放不得重写 contract_signed_at: base=%v after=%v", baseSignedAt2, afterRow2.ContractSignedAt)
		}
		if cnt, err := obs.SignatureCountByOrder(ctx, of2.OrderID); err != nil || cnt != 1 {
			t.Fatalf("重放不得新增签章行: cnt=%d err=%v", cnt, err)
		}
		if evs, err := obs.OutboxEventsByType(ctx, of2.OrderID, "OrderDepositPaid"); err != nil || len(evs) != 1 {
			t.Fatalf("重放不得重发 OrderDepositPaid（#4）: n=%d err=%v", len(evs), err)
		}
		items2, _, err := testkit.ListNotifications(ctx, sales, "#6", "", 100)
		if err != nil {
			t.Fatalf("inbox #6: %v", err)
		}
		var six2 int
		for _, it := range items2 {
			if it.Type == "#6" && it.RefID != nil && *it.RefID == of2.OrderID {
				six2++
			}
		}
		if six2 != 1 {
			t.Fatalf("#6 应恰 1 次（重放不重发），得 %d", six2)
		}
	})

	// 截止后并发重放/取消声明竞态：PR 线不可达，登记 BLOCKED 落位（阶段 12 ./timetravel 回填）。
	for _, op := range []struct{ method, path string }{
		{"POST", "/api/v1/orders/{id}/qc"},
		{"POST", "/api/v1/orders/{id}/shipment"},
		{"POST", "/api/v1/orders/{id}/shipment/bl"},
		{"POST", "/api/v1/orders/{id}/production"},
		{"POST", "/api/v1/orders/{id}/cancel"},
	} {
		if err := kit.BindBlocked("E2E-RS-CONCURRENT-FULFILL", op.method, op.path, "./timetravel",
			"阶段 9 第 10 类截止后并发重放/取消声明竞态需 IN_PRODUCTION/QC_PASSED/SHIPPED 状态（PR 线不可达）；阶段 12 ./timetravel 执行后回填"); err != nil {
			t.Fatalf("登记 %s BLOCKED: %v", op.path, err)
		}
	}
}
