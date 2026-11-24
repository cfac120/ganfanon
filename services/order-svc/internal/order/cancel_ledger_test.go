package order

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
)

// initDepositRef 取消编排用 INIT 定金台账行（有号）。
func initDepositRef() model.PaymentRef {
	no := "PAY-1"
	return model.PaymentRef{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}
}

// TestCancel_CloseSuccessWritesBackLedger — OR7：INIT / FAILED 关单成功后同步回写
// 台账 CLOSED（payment.closed 事件仅作幂等兜底）；回写失败不得写取消终态。
func TestCancel_CloseSuccessWritesBackLedger(t *testing.T) {
	setup := func(t *testing.T) (Deps, *fakeStore, *fakePayments) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = model.StatusConfirmed
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, _ string, _ any) error { return nil }
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{initDepositRef()}, nil
		}
		fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
			cr := o.CreatedAt.Add(0)
			o.CancelRequestedAt = &cr
			o.Version++
			return true, nil
		}
		fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCancelled
			return true, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-1"}
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		return d, fs, fp
	}

	t.Run("CLOSED → 同步回写台账 CLOSED，不退款", func(t *testing.T) {
		d, fs, fp := setup(t)
		closedWrites := 0
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentClosed {
				closedWrites++
			}
			return nil
		}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Empty(t, fp.refundReq, "INIT 关单不退款")
		assert.Equal(t, 1, closedWrites, "关单成功须同步回写台账 CLOSED")
	})
	t.Run("关单回写失败 → 取消终态不提交", func(t *testing.T) {
		d, fs, fp := setup(t)
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentClosed {
				return errors.New("ledger write failed")
			}
			return nil
		}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.Error(t, err)
		assert.Empty(t, fp.refundReq)
		assert.NotContains(t, fs.log.names(), "FinalizeCancellationTx", "回写失败不写终态，留 Saga 重入")
	})
	t.Run("关单响应 SUCCESS → 立即转同款 Refund", func(t *testing.T) {
		d, _, fp := setup(t)
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
	})
}

// TestAdvance_LateSuccessOnClosedLedger — OR4「CANCELLED 仍优先走 OR13③ 退款」：
// 台账已 CLOSED（关单同步回写 / payment.closed 先到）时迟到 payment.succeeded 不得
// 因终态防回退守卫报错，须跳过 SUCCESS 回写并照常确定性退款。
func TestAdvance_LateSuccessOnClosedLedger(t *testing.T) {
	d, fs, _, _, _, _, fp, _, _ := testDeps(t)
	o := pendingOrder()
	o.Status = model.StatusCancelled
	cr := o.CreatedAt.Add(0)
	o.CancelRequestedAt = &cr
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return []model.PaymentRef{initDepositRef()}, nil
	}
	fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
		if row.Status == model.PaymentSuccess {
			return store.ErrNoLegalTransition
		}
		return nil
	}
	fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
	ev := &model.PaymentEvent{EventID: "ev-late", OrderID: "o1", BizNo: "o1-DEPOSIT-1", PaymentNo: "PAY-1", PaymentType: model.PaymentDeposit}
	require.NoError(t, advanceDepositPayment(context.Background(), d, "o1", ev.EventID, ev))
	require.Len(t, fp.refundReq, 1, "CLOSED 台账不得阻断确定性退款")
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
}

// TestAdvance_OtherLedgerErrorStillFails — 仅终态守卫可被 CANCELLED 分支容忍；
// 其他台账错误（如库故障）仍上抛交消费重试。
func TestAdvance_OtherLedgerErrorStillFails(t *testing.T) {
	d, fs, _, _, _, _, _, _, _ := testDeps(t)
	o := pendingOrder()
	o.Status = model.StatusCancelled
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
		if row.Status == model.PaymentSuccess {
			return status.Error(codes.Unavailable, "db down")
		}
		return nil
	}
	ev := &model.PaymentEvent{EventID: "ev-x", OrderID: "o1", BizNo: "o1-DEPOSIT-1", PaymentNo: "PAY-1", PaymentType: model.PaymentDeposit}
	err := advanceDepositPayment(context.Background(), d, "o1", ev.EventID, ev)
	require.Error(t, err)
}
