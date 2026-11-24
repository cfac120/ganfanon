package order

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetOrderRereadsAfterPaymentAdjudication(t *testing.T) {
	d, fs, _, _, _, _, fp, _, _ := testDeps(t)
	o := pendingOrder()
	calls := 0
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) {
		calls++
		if calls == 2 {
			o.Status = model.StatusSourcing
		}
		return detailOf(o), nil
	}
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return []model.PaymentRef{successRef()}, nil
	}
	fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
	view, err := NewOrderService(d).GetOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	assert.Equal(t, model.StatusSourcing, view.Order.Status)
	assert.Equal(t, "SUCCESS", view.PaymentStatus)
}

// TestGetOrderPaymentStatusAuthoritative — OR11：详情 payment_status 取 QueryPayment
// 权威值；台账不落 IN_PROGRESS 时详情仍须示 IN_PROGRESS（与 latest 同源）。
func TestGetOrderPaymentStatusAuthoritative(t *testing.T) {
	d, fs, _, _, _, _, fp, _, _ := testDeps(t)
	o := pendingOrder()
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
	no := "PAY-1"
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", PaymentNo: &no, Status: model.PaymentInit}}, nil
	}
	fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, PaymentNo: "PAY-1"}
	view, err := NewOrderService(d).GetOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
	require.NoError(t, err)
	assert.Equal(t, "IN_PROGRESS", view.PaymentStatus, "权威 IN_PROGRESS 不得被台账 INIT 掩盖")
}

// TestPaymentSnapshot_LedgerReadWarn — S1：台账读取失败须落 WARN，且 payment_status
// 置 nil（响应渲染 null），不得折叠成空串（非登记枚举值，且与「尚无支付单」无法区分）。
func TestPaymentSnapshot_LedgerReadWarn(t *testing.T) {
	d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return nil, errors.New("db down")
	}
	no, status := NewOrderService(d).PaymentSnapshot(context.Background(), "o1")
	assert.Nil(t, no)
	assert.Nil(t, status)
	assert.NotEmpty(t, obs.FilterMessage("order: payment snapshot ledger read failed").All())
}

// TestPaymentSnapshot_NoPaymentKeepsEmptyString — 尚无支付单沿用空串（既有响应不变）。
func TestPaymentSnapshot_NoPaymentKeepsEmptyString(t *testing.T) {
	d, fs, _, _, _, _, _, _, _ := testDeps(t)
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return nil, nil
	}
	no, status := NewOrderService(d).PaymentSnapshot(context.Background(), "o1")
	assert.Nil(t, no)
	require.NotNil(t, status)
	assert.Empty(t, *status)
}

// cancelDeclaredOrder 已声明取消、尚未到终态的 PENDING 订单（支付在飞 / 取消 Saga
// 退避重试期间的稳定态）；合同已签、定金台账已 SUCCESS——读路径若不设防就会补推进。
func cancelDeclaredOrder() *model.Order {
	o := pendingOrder()
	at := o.CreatedAt.Add(time.Minute)
	o.ContractSignedAt = &at
	o.CancelRequestedAt = &at
	return o
}

func declaredCancelDeps(t *testing.T) (Deps, *fakePayments, *callLog) {
	d, fs, _, _, _, _, fp, _, log := testDeps(t)
	o := cancelDeclaredOrder()
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) {
		return detailOf(o), nil
	}
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return []model.PaymentRef{successRef()}, nil
	}
	fp.query = &paymentv1.QueryPaymentResponse{
		Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1",
		OrderId: "o1", PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
	}
	return d, fp, log
}

// TestReadExits_CancelDeclaredStaysReadable — OR14：取消声明后「读支付状态仍允许，
// 但不得据此推进订单或发放新支付凭据」——详情与 latest 照常 200 并回权威状态、不补推进；
// 收银台取数回带 pay_token，仍 409。
func TestReadExits_CancelDeclaredStaysReadable(t *testing.T) {
	actor := model.Actor{UserID: "u1", Role: "customer"}
	t.Run("详情", func(t *testing.T) {
		d, _, log := declaredCancelDeps(t)
		view, err := NewOrderService(d).GetOrder(context.Background(), "o1", actor)
		require.NoError(t, err)
		assert.Equal(t, "SUCCESS", view.PaymentStatus)
		assert.Equal(t, model.StatusPending, view.Order.Status)
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at", "不得据此推进")
	})
	t.Run("latest", func(t *testing.T) {
		d, _, log := declaredCancelDeps(t)
		v, err := NewPaymentCoordinator(d).LatestPayment(context.Background(), "o1", model.PaymentDeposit, actor)
		require.NoError(t, err)
		assert.Equal(t, "SUCCESS", v.Status)
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at", "不得据此推进")
	})
	t.Run("收银台取数回带 pay_token → 409", func(t *testing.T) {
		d, fp, _ := declaredCancelDeps(t)
		_, err := NewPaymentCoordinator(d).GetPaymentByNo(context.Background(), "PAY-1", actor)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, 1, fp.queryCalls, "归属校验后即拒绝，不重取凭据")
	})
}

// TestAdvanceDeposit_CancelDeclaredKafkaPathStillRejected — 读出口放行不等于放宽写路径：
// 事件消费遇取消声明仍 409（事件留待取消编排处理）。
func TestAdvanceDeposit_CancelDeclaredKafkaPathStillRejected(t *testing.T) {
	d, fs, _, _, _, _, _, _, log := testDeps(t)
	o := cancelDeclaredOrder()
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		return []model.PaymentRef{successRef()}, nil
	}
	ev := &model.PaymentEvent{EventID: "ev-1", OrderID: "o1", BizNo: "o1-DEPOSIT-1", PaymentNo: "PAY-1"}
	err := advanceDepositPayment(context.Background(), d, "o1", ev.EventID, ev)
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
}
