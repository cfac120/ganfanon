package resilience

import (
	"context"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 1 类：同键同体并发下单——败者可按 CR4/OR16 返回 409，有界同键续跑后全返回同订单、订单号唯一。
// 第 2 类：不同键并发下单——订单号无重复（OR18 序号并发不重号，GC32-44）。
// 两类均断言最终落库行数/台账/上游 transaction，不只统计 HTTP 成功数；齐射留 order-svc span 重叠证据。

func TestResilience_SameKeyConcurrentOrder(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	sales := s.sales(t, "rss1")
	cust := s.customer(t, "rso1", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	key := s.f.IdempotencyKey()
	addr := "e2e rs same-key " + kit.RunID

	const n = 6
	results := s.fireSalvo(t, cust, "同键并发下单", key, "order-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		return testkit.CreateOrderRaw(ctx, cust, items, nil, nil, addr, key)
	})

	// CR4/OR16：并发同键时败者编排可能撞胜者在飞 CreatePayment 占位（Aborted→409）——
	// 需求明确「④⑤⑥ 任一失败返回非 200，客户以同一 Idempotency-Key 重试即幂等续跑」。
	// 故对非 200 做有界同键同体重试至就绪，再断言全部收敛到同订单（齐射重叠证据已在 fireSalvo 取得）。
	var firstID, firstNo string
	for i, r := range results {
		ready := r
		if ready.Status != http.StatusOK {
			ready = s.retryCreateUntilReady(t, cust, items, addr, key)
		}
		out, err := testkit.DecodeCreateOrder(ready)
		if err != nil {
			t.Fatalf("齐射[%d] 解码下单响应: %v", i, err)
		}
		if out.Order.OrderID == "" || out.Order.OrderNo == "" {
			t.Fatalf("齐射[%d] 缺 order_id/order_no", i)
		}
		if firstID == "" {
			firstID, firstNo = out.Order.OrderID, out.Order.OrderNo
			continue
		}
		if out.Order.OrderID != firstID || out.Order.OrderNo != firstNo {
			t.Fatalf("同键同体齐射[%d] 应收敛同订单: id=%s no=%s, want %s/%s", i, out.Order.OrderID, out.Order.OrderNo, firstID, firstNo)
		}
	}
	// 最终落库：该幂等键恰 1 订单 + 1 支付台账 + 1 上游 transaction（约束冲突不新增行）。
	side, err := obs.OrderSideEffectsByIdempotencyKey(ctx, key)
	if err != nil {
		t.Fatalf("查同键副作用: %v", err)
	}
	if side.Orders != 1 || side.PaymentLedgers != 1 || side.PaymentTransactions != 1 {
		t.Fatalf("同键并发应恰 1 订单/1 台账/1 transaction: %+v", side)
	}
	dbNo, err := obs.OrderNoByID(ctx, firstID)
	if err != nil {
		t.Fatalf("查订单号: %v", err)
	}
	if dbNo != firstNo {
		t.Fatalf("落库订单号 %s 与响应 %s 不符", dbNo, firstNo)
	}
}

func TestResilience_DistinctKeyConcurrentOrder(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	sales := s.sales(t, "rss2")
	cust := s.customer(t, "rso2", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	addr := "e2e rs distinct-key " + kit.RunID

	const n = 6
	keys := make([]string, n)
	for i := range keys {
		keys[i] = s.f.IdempotencyKey()
	}
	results := s.fireSalvo(t, cust, "异键并发下单", keys[0], "order-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		return testkit.CreateOrderRaw(ctx, cust, items, nil, nil, addr, keys[i])
	})

	nos := make(map[string]bool, n)
	ids := make(map[string]bool, n)
	for i, r := range results {
		testkit.ExpectStatus(t, r, http.StatusOK)
		out, err := testkit.DecodeCreateOrder(r)
		if err != nil {
			t.Fatalf("齐射[%d] 解码: %v", i, err)
		}
		if nos[out.Order.OrderNo] {
			t.Fatalf("异键并发订单号重复: %s", out.Order.OrderNo)
		}
		if ids[out.Order.OrderID] {
			t.Fatalf("异键并发 order_id 重复: %s", out.Order.OrderID)
		}
		nos[out.Order.OrderNo] = true
		ids[out.Order.OrderID] = true
		// 每键恰 1 订单（落库核对，不只响应）。
		side, err := obs.OrderSideEffectsByIdempotencyKey(ctx, keys[i])
		if err != nil {
			t.Fatalf("查键 %d 副作用: %v", i, err)
		}
		if side.Orders != 1 {
			t.Fatalf("键 %d 应恰 1 订单: %+v", i, side)
		}
		dbNo, err := obs.OrderNoByID(ctx, out.Order.OrderID)
		if err != nil || dbNo != out.Order.OrderNo {
			t.Fatalf("键 %d 落库订单号 %s 与响应 %s 不符: %v", i, dbNo, out.Order.OrderNo, err)
		}
	}
	if len(nos) != n {
		t.Fatalf("应 %d 个互异订单号，得 %d", n, len(nos))
	}
}
