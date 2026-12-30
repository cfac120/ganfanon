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
