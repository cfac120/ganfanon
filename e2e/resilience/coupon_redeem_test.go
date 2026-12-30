package resilience

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

const productConcurrentRedeemCmd = "cd services/product-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m -run '^TestIntegration_ConcurrentRedeem$' ./internal/integration"

// 第 6 类：两订单并发核销同一券（PR17/PR18/PR19，GC32-43）。
// 只一单核销 SUCCESS、另一单 ALREADY_USED 并完成退定金 + VoidContract + 取消订单补偿，券保持 used；
// 成功单随后取消回滚 → 券恢复 unused 且核销记录删除、可再核销（与 02 §7.4 取消恢复互相补证，不省略后半段）。
// 支付随机性使外部 RedeemCoupon 可能先后发生，确定性并发由同 commit product 集成承接；
// 外部终态经只读观察账号 + REST 合同断言，证据来源 BOTH。

func TestResilience_CouponRedeemRace(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	sales := s.sales(t, "rss6")
	cust := s.customer(t, "rso6", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)
	couponID := s.issueCoupon(t, cust)

	of1 := s.signedOrder(t, cust, pf, &couponID)
	of2 := s.signedOrder(t, cust, pf, &couponID)

	// 齐射两单定金 confirm；确定性核销竞态由下方同 commit product 集成证据核验。
	results := s.fireSalvoOnly(t, cust, "并发核销同券", 2, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		if i == 0 {
			return of1.CashierConfirm(ctx, of1.PaymentNo, of1.PayTokenValue())
		}
		return of2.CashierConfirm(ctx, of2.PaymentNo, of2.PayTokenValue())
	})
	for i, r := range results {
		if r.Status == http.StatusConflict {
			testkit.ExpectError(t, r, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
			continue
		}
		testkit.ExpectStatus(t, r, http.StatusOK)
		var out struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("齐射[%d] 解码 confirm: %v", i, err)
		}
		if out.Status != "SUCCESS" && out.Status != "FAILED" {
			t.Fatalf("齐射[%d] confirm 状态非法: %q", i, out.Status)
		}
	}

	// 收敛：两单均离开 PENDING（胜者 SOURCING、败者补偿后 CANCELLED）；仍 PENDING 者补 confirm 驱动 SUCCESS。
	err := kit.Eventually(ctx, "两单核销竞态收敛", couponID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		r1, found1, err := obs.OrderByID(ctx, of1.OrderID)
		if err != nil {
			return false, "", err
		}
		if !found1 {
			return false, "of1 row not found", nil
		}
		r2, found2, err := obs.OrderByID(ctx, of2.OrderID)
		if err != nil {
			return false, "", err
		}
		if !found2 {
			return false, "of2 row not found", nil
		}
		if r1.Status != "PENDING" && r2.Status != "PENDING" {
			return true, "of1=" + r1.Status + " of2=" + r2.Status, nil
		}
		if r1.Status == "PENDING" {
			if _, err := of1.CashierConfirm(ctx, of1.PaymentNo, of1.PayTokenValue()); err != nil {
				return false, "", err
			}
		}
		if r2.Status == "PENDING" {
			if _, err := of2.CashierConfirm(ctx, of2.PaymentNo, of2.PayTokenValue()); err != nil {
				return false, "", err
			}
		}
		return false, "of1=" + r1.Status + " of2=" + r2.Status, nil
	})
	if err != nil {
		t.Fatalf("核销竞态未收敛: %v", err)
	}

	r1, found1, err := obs.OrderByID(ctx, of1.OrderID)
	if err != nil || !found1 {
		t.Fatalf("读第一笔订单终态: found=%v err=%v", found1, err)
	}
	r2, found2, err := obs.OrderByID(ctx, of2.OrderID)
	if err != nil || !found2 {
		t.Fatalf("读第二笔订单终态: found=%v err=%v", found2, err)
	}
	winner, loser := of1, of2
	winnerStatus, loserStatus := r1.Status, r2.Status
	if r2.Status == "SOURCING" && r1.Status == "CANCELLED" {
		winner, loser = of2, of1
		winnerStatus, loserStatus = r2.Status, r1.Status
	}
	if winnerStatus != "SOURCING" || loserStatus != "CANCELLED" {
		t.Fatalf("应一单 SOURCING 一单 CANCELLED: of1=%s of2=%s", r1.Status, r2.Status)
	}

	// 券保持 used，核销记录恰 1 行且归属胜者。
	ci, found, err := obs.CouponInstanceByID(ctx, couponID)
	if err != nil || !found {
		t.Fatalf("查券实例: found=%v err=%v", found, err)
	}
	if ci.Status != "used" {
		t.Fatalf("竞态后券应 used, got %q", ci.Status)
	}
	usages, err := obs.CouponUsagesByCoupon(ctx, couponID)
	if err != nil {
		t.Fatalf("查核销记录: %v", err)
	}
	if len(usages) != 1 || usages[0].OrderID != winner.OrderID {
		t.Fatalf("核销记录应恰 1 行归属胜者 %s: %+v", winner.OrderID, usages)
	}
	// 败者补偿：退定金（上游 + 台账 REFUNDED）+ 合同作废。
	upstream, ledger, err := obs.PaymentStatusesByNo(ctx, loser.OrderID, loser.PaymentNo)
	if err != nil {
		t.Fatalf("查败者支付状态: %v", err)
	}
	if upstream != "REFUNDED" || ledger != "REFUNDED" {
		t.Fatalf("败者定金应退（上游/台账 REFUNDED）: upstream=%s ledger=%s", upstream, ledger)
	}
	lcontract, err := loser.GetContract(ctx)
	if err != nil {
		t.Fatalf("查败者合同: %v", err)
	}
	if lcontract.Status != "voided" || lcontract.VoidedAt == nil {
		t.Fatalf("败者合同应作废: status=%s voided_at=%v", lcontract.Status, lcontract.VoidedAt)
	}

	// 后半段：取消胜者 → 券回滚 unused、核销记录删除、可再核销。
	cancelResp, err := cust.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders/" + winner.OrderID + "/cancel", BusinessID: winner.OrderID,
	})
	if err != nil {
		t.Fatalf("取消胜者: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	err = kit.Eventually(ctx, "胜者取消后券回滚", couponID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		ci, found, err := obs.CouponInstanceByID(ctx, couponID)
		if err != nil || !found {
			return false, "", err
		}
		if ci.Status != "unused" {
			return false, "status=" + ci.Status, nil
		}
		us, err := obs.CouponUsagesByCoupon(ctx, couponID)
		if err != nil {
			return false, "", err
		}
		if len(us) != 0 {
			return false, "usages=" + strconv.Itoa(len(us)), nil
		}
		return true, "unused + usage deleted", nil
	})
	if err != nil {
		t.Fatalf("券回滚未成立: %v", err)
	}
	// 可再核销：可用券列表含该券，并以第三张订单真实完成一次后续核销。
	if !s.couponAvailable(t, cust, couponID) {
		t.Fatalf("回滚后券应重新可用")
	}
	of3 := s.signedOrder(t, cust, pf, &couponID)
	if err := s.waitDepositPaid(ctx, of3); err != nil {
		t.Fatalf("后续订单核销付款: %v", err)
	}
	if err := kit.Eventually(ctx, "回滚后真实再核销", couponID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		ci, found, err := obs.CouponInstanceByID(ctx, couponID)
		if err != nil || !found {
			return false, "", err
		}
		usages, err := obs.CouponUsagesByCoupon(ctx, couponID)
		if err != nil {
			return false, "", err
		}
		if ci.Status == "used" && len(usages) == 1 && usages[0].OrderID == of3.OrderID {
			return true, "third order redeemed", nil
		}
		return false, "coupon=" + ci.Status + " usages=" + strconv.Itoa(len(usages)), nil
	}); err != nil {
		t.Fatalf("回滚后真实再核销未成立: %v", err)
	}
	log, passCnt, err := kit.VerifyDirectEvidenceGroup("product-integration", productConcurrentRedeemCmd, "TestIntegration_ConcurrentRedeem")
	if err != nil {
		t.Fatalf("第 6 类同 commit 核销竞态集成证据: %v", err)
	}
	if err := kit.SaveState(testkit.StateCurrent, "coupon_redeem_race_integration", couponID, map[string]any{
		"source": "INTEGRATION", "evidence_level": "BOTH", "test": "TestIntegration_ConcurrentRedeem",
		"evidence": log, "evidence_commit": kit.Header.Commit, "top_level_pass": passCnt,
		"external_final_state": "loser refunded + voided + cancelled, winner rollback unused, third order redeemed",
	}); err != nil {
		t.Fatalf("登记第 6 类集成证据: %v", err)
	}
}
