package resilience

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 3 类：同 payment_no 重复 confirm（PAY5/PAY6/PAY16/PAY17）。
// SUCCESS 返回原结果且支付事件只发一次；FAILED 可对同一最新 seq 有界重试；重开新 seq 后旧单再 confirm 409。
// SUCCESS 原结果、支付事件一次、在飞占位 / 关单 CAS / 新旧单线性化由同 commit 集成证据承接（payment 组
// TestIntegration_ConfirmSuccessReplay / TestIntegration_ConfirmFailedRetryIsIdempotent /
// TestIntegration_CloseConfirmRace / TestIntegration_ConfirmCreateLinearization，经 make e2e 的
// e2e-rpc-evidence 逐轮重取），本套件不把随机 SUCCESS/FAILED 当确定性竞态结论。

const paymentIntegrationCmd = "cd services/payment-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m ./internal/integration"

func TestResilience_ConfirmIdempotency(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs
	sales := s.sales(t, "rss3")
	cust := s.customer(t, "rso3", sales.EmployeeNo)
	pf := s.newProduct(t, "100.00", 1)

	t.Run("concurrent_confirm_event_once", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		payToken := of.PayTokenValue()
		const n = 6
		results := s.fireSalvo(t, cust, "并发 confirm", of.OrderID, "order-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
			return of.CashierConfirm(ctx, of.PaymentNo, payToken)
		})
		successfulResponses := 0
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
			successfulResponses++
		}
		if successfulResponses == 0 {
			t.Fatal("齐射至少应有一个请求通过 order-svc 前置门禁，不能全部由后续串行请求代跑")
		}
		// 收敛到定金 SUCCESS（FAILED 同 seq 有界重试，PAY16；在飞占位 Aborted 与推进后 409 均由轮询容忍）。
		if err := s.waitDepositPaid(ctx, of); err != nil {
			t.Fatalf("定金收敛: %v", err)
		}
		// 上游恰 1 张 DEPOSIT 单（seq=1，SUCCESS）——重复 confirm 不新增行。
		txns, err := obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil {
			t.Fatalf("查上游支付单: %v", err)
		}
		if len(txns) != 1 || txns[0].Seq != 1 || txns[0].Status != "SUCCESS" || txns[0].PaymentType != "DEPOSIT" {
			t.Fatalf("应恰 1 张 DEPOSIT seq1 SUCCESS: %+v", txns)
		}
		// 订单侧推进事件恰 1 行；payment.succeeded 原结果与仅发一次由下方同 commit 集成证据核验。
		events, err := obs.OutboxEventsByType(ctx, of.OrderID, "OrderDepositPaid")
		if err != nil {
			t.Fatalf("查 OrderDepositPaid: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("OrderDepositPaid 应恰 1 次，得 %d", len(events))
		}
		// 推进后再 confirm：order-svc 门禁（订单非 PENDING）409，且不新增 transaction / 不重发事件。
		// 支付层 SUCCESS 重放返原结果（PAY6）的精确语义由同 commit 集成证据承接。
		replay, err := of.CashierConfirm(ctx, of.PaymentNo, payToken)
		if err != nil {
			t.Fatalf("推进后重放: %v", err)
		}
		testkit.ExpectError(t, replay, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		txns2, err := obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil {
			t.Fatalf("重放后复查支付单: %v", err)
		}
		events2, err := obs.OutboxEventsByType(ctx, of.OrderID, "OrderDepositPaid")
		if err != nil {
			t.Fatalf("重放后复查订单事件: %v", err)
		}
		if len(txns2) != 1 || len(events2) != 1 {
			t.Fatalf("推进后重放不得新增 transaction/事件: txns=%d events=%d", len(txns2), len(events2))
		}
		log, passCnt, err := kit.VerifyDirectEvidenceGroup("payment", paymentIntegrationCmd,
			"TestIntegration_ConfirmSuccessReplay", "TestIntegration_ConfirmFailedRetryIsIdempotent",
			"TestIntegration_CloseConfirmRace", "TestIntegration_ConfirmCreateLinearization")
		if err != nil {
			t.Fatalf("第 3 类同 commit 支付集成证据: %v", err)
		}
		if err := kit.SaveState(testkit.StateCurrent, "payment_confirm_integration", of.OrderID, map[string]any{
			"source": "INTEGRATION",
			"tests": []string{
				"TestIntegration_ConfirmSuccessReplay",
				"TestIntegration_ConfirmFailedRetryIsIdempotent",
				"TestIntegration_CloseConfirmRace",
				"TestIntegration_ConfirmCreateLinearization",
			},
			"evidence": log, "evidence_commit": kit.Header.Commit, "top_level_pass": passCnt,
			"assertions": "SUCCESS 原结果与 payment.succeeded 仅一次、FAILED 同 seq 重试、在飞/CAS/新旧单线性化",
		}); err != nil {
			t.Fatalf("登记第 3 类集成证据: %v", err)
		}
	})

	t.Run("reopen_old_confirm_409", func(t *testing.T) {
		of := s.signedOrder(t, cust, pf, nil)
		oldToken := of.PayTokenValue()
		// 关单使原单 CLOSED（确定性，不依赖随机 FAILED），再重开新 seq。
		cancelResp, err := of.CashierCancel(ctx, of.PaymentNo)
		if err != nil {
			t.Fatalf("关单: %v", err)
		}
		testkit.ExpectStatus(t, cancelResp, http.StatusOK)
		replayClose, err := of.CashierCancel(ctx, of.PaymentNo)
		if err != nil {
			t.Fatalf("重放关单: %v", err)
		}
		testkit.ExpectStatus(t, replayClose, http.StatusOK)
		if err := kit.VerifyL18Audit(ctx, "支付幂等重放审计", of.PaymentNo, map[string]string{
			"resource": "payment:" + of.PaymentNo, "service": "payment-svc", "action": "idem_replay_hit", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("idem_replay_hit 审计未命中: %v", err)
		}
		reopenResp, err := cust.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/payments",
			Body:   []byte(`{"payment_type":"DEPOSIT"}`),
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
		})
		if err != nil {
			t.Fatalf("重开: %v", err)
		}
		testkit.ExpectStatus(t, reopenResp, http.StatusOK)
		var reopened struct {
			PaymentNo string `json:"payment_no"`
			PayToken  string `json:"pay_token"`
			Seq       int    `json:"seq"`
		}
		if err := json.Unmarshal(reopenResp.Body, &reopened); err != nil {
			t.Fatalf("解码重开: %v", err)
		}
		if reopened.PaymentNo == of.PaymentNo || reopened.Seq != 2 {
			t.Fatalf("重开应新单 seq2: old=%s new=%s seq=%d", of.PaymentNo, reopened.PaymentNo, reopened.Seq)
		}
		// 旧单（seq1 CLOSED）再 confirm → 409（非最新 seq / 终态）。
		oldConfirm, err := of.CashierConfirm(ctx, of.PaymentNo, oldToken)
		if err != nil {
			t.Fatalf("旧单 confirm: %v", err)
		}
		testkit.ExpectError(t, oldConfirm, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})
		// 新单 confirm 收敛 SUCCESS。
		if err := s.confirmUntilSuccess(ctx, cust, of.OrderID, reopened.PaymentNo, reopened.PayToken); err != nil {
			t.Fatalf("新单定金: %v", err)
		}
		txns, err := obs.TransactionsByOrder(ctx, of.OrderID)
		if err != nil {
			t.Fatalf("查上游支付单: %v", err)
		}
		if len(txns) != 2 {
			t.Fatalf("重开后应 2 张 DEPOSIT 单: %+v", txns)
		}
		if txns[0].Seq != 1 || txns[0].Status != "CLOSED" || txns[1].Seq != 2 || txns[1].Status != "SUCCESS" {
			t.Fatalf("重开台账应 seq1 CLOSED + seq2 SUCCESS: %+v", txns)
		}
	})
}
