package order

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func shippedOrder() *model.Order {
	o := pendingOrder()
	o.Status = model.StatusShipped
	sh := o.CreatedAt.Add(-31 * 24 * time.Hour)
	o.ShippedAt = &sh
	return o
}

func balanceRef(seq int, st model.PaymentStatus, no *string) model.PaymentRef {
	return model.PaymentRef{OrderID: "o1", PaymentType: model.PaymentBalance, Seq: seq,
		BizNo: "o1-BALANCE-" + itoa(seq), PaymentNo: no, Status: st}
}

func itoa(n int) string { return string(rune('0' + n)) }

// TestAcceptOrder — FF9：先写 BALANCE 台账再建单；金额 = total − ROUND(total×30%,2)；
// 空号行按原 biz_no 续跑不递增 seq；非 SHIPPED 409。
func TestAcceptOrder(t *testing.T) {
	t.Run("SHIPPED 首次验收 → seq=1 + 尾款金额", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, nil)
		var ledger []model.PaymentRef
		fs.insertPayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			ledger = append(ledger, row)
			return nil
		}
		res, err := NewPaymentCoordinator(d).AcceptOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Equal(t, "PAY-1", res.PaymentNo)
		require.Len(t, ledger, 1)
		assert.Equal(t, model.PaymentBalance, ledger[0].PaymentType)
		assert.Equal(t, 1, ledger[0].Seq)
		assert.Equal(t, "o1-BALANCE-1", ledger[0].BizNo)
		require.NotNil(t, fp.createReq)
		assert.Equal(t, "70.00", fp.createReq.Amount.Amount, "尾款 = 100 − 30（减法消除舍入差）")
		assert.Equal(t, uint32(1), fp.createReq.Seq)
		assert.Equal(t, paymentv1.PaymentType_PAYMENT_TYPE_BALANCE, fp.createReq.PaymentType)
	})
	t.Run("非 SHIPPED → 409", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		_, err := NewPaymentCoordinator(d).AcceptOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("空号行 → 原 biz_no 续跑不递增 seq", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, nil)})
		var inserted int
		fs.insertPayment = func(_ context.Context, _ *sql.Tx, _ model.PaymentRef) error {
			inserted++
			return nil
		}
		_, err := NewPaymentCoordinator(d).AcceptOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Zero(t, inserted, "不得预插新 seq 行")
		require.NotNil(t, fp.createReq)
		assert.Equal(t, "o1-BALANCE-1", fp.createReq.BizNo)
		assert.Equal(t, uint32(1), fp.createReq.Seq)
	})
}

// TestReopenPayment — PAY17：本地 FAILED 先查权威；IN_PROGRESS 不新建；
// 仅权威 CLOSED/FAILED 才 seq+1；reopen_rejected 删预插保留原 seq。
func TestReopenPayment(t *testing.T) {
	t.Run("IN_PROGRESS → 409 不新建", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		no := "PAY-B1"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentFailed, &no)})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Nil(t, fp.createReq)
	})
	t.Run("权威 CLOSED → seq+1 新建", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		no := "PAY-B1"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentClosed, &no)})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		var ledger []model.PaymentRef
		fs.insertPayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			ledger = append(ledger, row)
			return nil
		}
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		require.Len(t, ledger, 1)
		assert.Equal(t, 2, ledger[0].Seq)
		assert.Equal(t, "o1-BALANCE-2", ledger[0].BizNo)
		assert.Equal(t, uint32(2), fp.createReq.Seq)
	})
	t.Run("reopen_rejected → 删预插回写原单", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		o := shippedOrder()
		no := "PAY-B1"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentClosed, &no)})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		fp.create = &paymentv1.CreatePaymentResponse{
			PaymentNo: "PAY-B1", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
			ReopenRejected: true, BizNo: "o1-BALANCE-1", Seq: 1,
		}
		inserts := 0
		fs.insertPayment = func(_ context.Context, _ *sql.Tx, _ model.PaymentRef) error {
			inserts++
			if inserts == 2 {
				return store.ErrDuplicatePaymentPK
			}
			return nil
		}
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Contains(t, log.names(), "DeletePendingPaymentTx")
		assert.Contains(t, log.names(), "UpdatePaymentByBizNoTx")
	})
	t.Run("第六张确定性拒绝 → 删预插 + 错误", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		o := shippedOrder()
		no := "PAY-B5"
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(5, model.PaymentClosed, &no)})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		fp.createErr = status.Error(codes.FailedPrecondition, "payment reopen exhausted")
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Contains(t, log.names(), "DeletePendingPaymentTx")
	})
	t.Run("SC104 建单后取消复核并退款", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		calls := 0
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) {
			calls++
			if calls == 2 {
				o.Status = model.StatusCancelled
			}
			return o, nil
		}
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			if o.Status == model.StatusCancelled {
				return []model.PaymentRef{balanceRef(1, model.PaymentSuccess, strPtr("PAY-1"))}, nil
			}
			return nil, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-BALANCE-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
	})

	t.Run("SC126 空号续跑确定性拒绝仍删除空号行", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, nil)})
		fp.createErr = status.Error(codes.FailedPrecondition, "payment reopen exhausted")
		_, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Contains(t, log.names(), "DeletePendingPaymentTx")
	})

	t.Run("SC126 reopen_rejected 原行缺失按响应补写", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(2, model.PaymentClosed, strPtr("PAY-2"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		fp.create = &paymentv1.CreatePaymentResponse{PaymentNo: "PAY-1", PayToken: "tok", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, ReopenRejected: true, BizNo: "o1-BALANCE-1", Seq: 1}
		var inserted []model.PaymentRef
		fs.insertPayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			inserted = append(inserted, row)
			return nil
		}
		res, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1"})
		require.NoError(t, err)
		assert.Equal(t, "o1-BALANCE-1", res.BizNo)
		require.Len(t, inserted, 2)
		assert.Equal(t, 1, inserted[1].Seq)
		assert.Equal(t, "o1-BALANCE-1", inserted[1].BizNo)
	})
}

func TestPaymentCreationCancelReconciliation(t *testing.T) {
	cases := []struct {
		name       string
		status     paymentv1.TransactionStatus
		inProgress bool
	}{
		{"INIT 关单", paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, false},
		{"FAILED 关单", paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, false},
		{"IN_PROGRESS 登记 Saga", paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, true},
	}
	for _, entry := range []string{"accept", "reopen"} {
		for _, tc := range cases {
			t.Run(entry+"/"+tc.name, func(t *testing.T) {
				d, fs, _, _, _, _, fp, _, log := testDeps(t)
				o := shippedOrder()
				calls := 0
				fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) {
					calls++
					if calls == 2 {
						o.Status = model.StatusCancelled
					}
					return o, nil
				}
				fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
					if o.Status == model.StatusCancelled {
						return []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-1"))}, nil
					}
					return nil, nil
				}
				fp.query = &paymentv1.QueryPaymentResponse{Status: tc.status, PaymentNo: "PAY-1"}
				fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}

				var err error
				if entry == "accept" {
					_, err = NewPaymentCoordinator(d).AcceptOrder(context.Background(), "o1", model.Actor{UserID: "u1"})
				} else {
					_, err = NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1"})
				}
				require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
				assert.Empty(t, fp.refundReq)
				if tc.inProgress {
					assert.Contains(t, log.names(), "UpsertSagaTx")
					assert.NotContains(t, log.names(), "ClosePayment")
				} else {
					assert.Contains(t, log.names(), "ClosePayment")
					assert.NotContains(t, log.names(), "UpsertSagaTx")
				}
			})
		}
	}
}

// TestAdvanceBalance — FF9：SHIPPED+SUCCESS 单事务 CAS COMPLETED + order.completed
// + Claim；已 COMPLETED 台账 SUCCESS 幂等；非 SUCCESS 新付款退款 + 指标。
func TestAdvanceBalance(t *testing.T) {
	t.Run("SHIPPED → COMPLETED 单事务 + payload 字段", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := shippedOrder()
		var payloads []any
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentSuccess, strPtr("PAY-B"))})
		d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pt string, p any) error {
			payloads = append(payloads, p)
			return nil
		}
		require.NoError(t, advanceBalance(context.Background(), d, "o1", "ev-b"))
		assert.Contains(t, log.names(), "AdvanceOrderTx:completed_at")
		assert.Contains(t, log.names(), "ClaimProcessed:payment.succeeded")
		require.Len(t, payloads, 1)
		ev, ok := payloads[0].(model.OrderCompletedEvent)
		require.True(t, ok)
		assert.Equal(t, "o1", ev.OrderID)
		assert.Equal(t, "u1", ev.CustomerID)
		assert.Equal(t, 1, ev.RegionID)
		assert.Equal(t, []string{"p1"}, ev.ProductIDs)
		require.Len(t, ev.Items, 1)
		assert.Equal(t, testSku, ev.Items[0].SkuID)
		assert.Equal(t, "porcelain", ev.Items[0].Category)
		assert.Contains(t, ev.TargetUserIDs, "u1")
	})
	t.Run("已 COMPLETED 台账 SUCCESS → 幂等无第二事件", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		o.Status = model.StatusCompleted
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentSuccess, strPtr("PAY-B"))})
		require.NoError(t, advanceBalance(context.Background(), d, "o1", "ev-late"))
		assert.Empty(t, fp.refundReq, "正常结清不得退款")
	})
	t.Run("本次续跑单已 SUCCESS 但遇人工完结 → 定向退款", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		o.Status = model.StatusCompleted
		ref := balanceRef(1, model.PaymentSuccess, strPtr("PAY-B"))
		setupAdvance(t, &d, fs, o, []model.PaymentRef{ref})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
		require.NoError(t, reconcileCompletedBalanceState(context.Background(), d, o, "", nil))
		assert.Empty(t, fp.refundReq, "普通迟到事件不得退款")
		require.NoError(t, reconcileCompletedBalanceState(context.Background(), d, o, ref.BizNo, nil))
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, ref.BizNo+"-REFUND-COMPLETED", fp.refundReq[0].RefundNo)
	})
	t.Run("已 COMPLETED 台账非 SUCCESS 新付款 → REFUND-COMPLETED + 指标", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		o.Status = model.StatusCompleted
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-B"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
		require.NoError(t, advanceBalance(context.Background(), d, "o1", "ev-new"))
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-BALANCE-1-REFUND-COMPLETED", fp.refundReq[0].RefundNo)
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("after_completed"))
	})
}

func TestQueryAndReconcileCompletedUsesPrequerySnapshot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		initial    model.PaymentStatus
		wantRefund int
	}{
		{"竞态新付款 → 退款", model.PaymentInit, 1},
		{"既有正常结清 → 不退款", model.PaymentSuccess, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, fs, _, _, _, _, fp, _, _ := testDeps(t)
			o := shippedOrder()
			o.Status = model.StatusCompleted
			events := setupAdvance(t, &d, fs, o, nil)
			current := balanceRef(1, tc.initial, strPtr("PAY-B"))
			fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
				return []model.PaymentRef{current}, nil
			}
			fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
				current.Status = row.Status
				return nil
			}
			fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
			_, err := NewPaymentCoordinator(d).QueryAndReconcile(context.Background(), "o1", model.PaymentBalance)
			require.NoError(t, err)
			assert.Len(t, fp.refundReq, tc.wantRefund)
			assert.Empty(t, *events)
			if tc.wantRefund == 1 {
				assert.Equal(t, model.PaymentRefunded, current.Status)
				assert.Equal(t, "o1-BALANCE-1-REFUND-COMPLETED", fp.refundReq[0].RefundNo)
			} else {
				assert.Equal(t, model.PaymentSuccess, current.Status)
			}
		})
	}
}

func TestCompletedRefundWriteBackFailureCreatesSaga(t *testing.T) {
	d, fs, _, _, _, _, fp, _, _ := testDeps(t)
	o := shippedOrder()
	o.Status = model.StatusCompleted
	setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-B"))})
	fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
	fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
		if row.Status == model.PaymentRefunded {
			return assert.AnError
		}
		return nil
	}
	var saga model.SagaCompensation
	fs.upsertSaga = func(_ context.Context, _ *sql.Tx, row model.SagaCompensation) error { saga = row; return nil }
	err := reconcileCompletedBalanceState(context.Background(), d, o, "", nil)
	require.Error(t, err)
	assert.Equal(t, model.SagaRefundAfterCompleted, saga.Action)
	assert.Equal(t, "o1-BALANCE-1", saga.PaymentBizNo)
	assert.Zero(t, d.Metrics.(*fakeMetrics).get("after_completed"))
}

func strPtr(s string) *string { return &s }

// TestManualFinish — OR20③：CAS 前快照调和（IN_PROGRESS 中止 / INIT 关单 /
// 查询失败中止）；CAS 后仅新变 SUCCESS 退款、已 SUCCESS 不退；未滞留 409 无事件。
func TestManualFinish(t *testing.T) {
	t.Run("CAS 前 IN_PROGRESS → 中止保持 SHIPPED 无事件", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		var events []string
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-B"))})
		d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pt string, _ any) error {
			events = append(events, pt)
			return nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}
		_, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, model.StatusShipped, o.Status)
		assert.Empty(t, events)
		assert.Empty(t, fp.refundReq)
	})
	t.Run("INIT 关单至 CLOSED 后 CAS → COMPLETED + 事件", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-B"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-B"}
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		fs.finishStuck = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCompleted
			return true, nil
		}
		res, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		assert.Equal(t, "COMPLETED", res.Status)
		assert.Contains(t, log.names(), "ClosePayment")
		assert.Contains(t, log.names(), "FinishStuckOrderTx")
	})
	t.Run("CAS 前已 SUCCESS → 复查后不得退款", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentSuccess, strPtr("PAY-B"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
		fs.finishStuck = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCompleted
			return true, nil
		}
		_, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		assert.Empty(t, fp.refundReq, "正常线上结清不得退款")
	})
	t.Run("CAS 后新变 SUCCESS → 退款 + 指标", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentClosed, strPtr("PAY-B"))})
		// 快照 CLOSED → CAS 后复查 SUCCESS（竞态新付款）。
		d.Payments = &querySequencePayments{fake: fp, statuses: []paymentv1.TransactionStatus{
			paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS,
		}}
		fs.finishStuck = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCompleted
			return true, nil
		}
		_, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.NoError(t, err)
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-BALANCE-1-REFUND-COMPLETED", fp.refundReq[0].RefundNo)
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("after_completed"))
	})
	t.Run("未滞留 30d CAS false → 409 无事件", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := shippedOrder()
		var events []string
		setupAdvance(t, &d, fs, o, nil)
		d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pt string, _ any) error {
			events = append(events, pt)
			return nil
		}
		fs.finishStuck = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) { return false, nil }
		_, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Empty(t, events)
	})
}

// TestLatestPayment — OR4 / §9.3：无台账 404；七字段无 pay_token。
func TestLatestPayment(t *testing.T) {
	t.Run("无台账 → 404", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, nil)
		_, err := NewPaymentCoordinator(d).LatestPayment(context.Background(), "o1", model.PaymentDeposit, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
	t.Run("有台账 → 七字段无 token", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := pendingOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{successRef()})
		fp.query = &paymentv1.QueryPaymentResponse{
			PaymentNo: "PAY-1", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS,
			Amount: money("30.00"), ExpireAt: nil, PayToken: "secret-token", OrderId: "o1",
			PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
		}
		view, err := NewPaymentCoordinator(d).LatestPayment(context.Background(), "o1", model.PaymentDeposit, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Equal(t, "PAY-1", view.PaymentNo)
		assert.Equal(t, "SUCCESS", view.Status)
		assert.Equal(t, "30.00", view.Amount)
		assert.Equal(t, "DEPOSIT", view.PaymentType)
		assert.Equal(t, "o1", view.OrderID)
	})
}

func TestPaymentSafetyRegressions(t *testing.T) {
	t.Run("SC100 类型与订单状态交叉门禁", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, nil)
		fp.query = &paymentv1.QueryPaymentResponse{OrderId: "o1", PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT}
		_, err := NewPaymentCoordinator(d).ConfirmPay(context.Background(), "PAY-1", "tok", model.Actor{UserID: "u1"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.NotContains(t, logNames(fp), "ConfirmPay")
	})

	t.Run("SC105 多台账只回写事件行", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		o := shippedOrder()
		refs := []model.PaymentRef{balanceRef(1, model.PaymentClosed, strPtr("PAY-1")), balanceRef(2, model.PaymentInit, strPtr("PAY-2"))}
		setupAdvance(t, &d, fs, o, refs)
		var updates []model.PaymentRef
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			updates = append(updates, row)
			return nil
		}
		ev := model.PaymentEvent{EventID: "ev-2", OrderID: "o1", BizNo: refs[1].BizNo, PaymentNo: "PAY-2", PaymentType: model.PaymentBalance}
		require.NoError(t, NewPaymentCoordinator(d).HandlePaymentEvent(context.Background(), ev, "payment.succeeded"))
		require.Len(t, updates, 1)
		assert.Equal(t, refs[1].BizNo, updates[0].BizNo)
		require.NotNil(t, updates[0].PaymentNo)
		assert.Equal(t, "PAY-2", *updates[0].PaymentNo)
	})

	t.Run("SC106 查单回写与 CAS 同事务且失败回滚", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentSuccess, strPtr("PAY-B"))})
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, _ model.PaymentRef) error { return assert.AnError }
		require.Error(t, advanceBalance(context.Background(), d, "o1", ""))
		ns := log.names()
		assert.NotContains(t, ns, "AdvanceOrderTx:completed_at")
		assert.Contains(t, ns, "UpdatePaymentByBizNoTx")
	})

	t.Run("SC109 完结后新增台账也复查且 IN_PROGRESS 非成功", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		old := balanceRef(1, model.PaymentClosed, strPtr("PAY-1"))
		added := balanceRef(2, model.PaymentInit, strPtr("PAY-2"))
		setupAdvance(t, &d, fs, o, []model.PaymentRef{old})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, PaymentNo: "PAY-1"}
		fs.finishStuck = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCompleted
			return true, nil
		}
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			if o.Status == model.StatusCompleted {
				return []model.PaymentRef{old, added}, nil
			}
			return []model.PaymentRef{old}, nil
		}
		d.Payments = &querySequencePayments{fake: fp, statuses: []paymentv1.TransactionStatus{
			paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS,
		}}
		_, err := NewPaymentCoordinator(d).ManualFinish(context.Background(), "o1", model.Actor{UserID: "a1", Role: "senior_admin"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Contains(t, fs.log.names(), "UpsertSagaTx")
	})

	t.Run("SC114 完结后关单失败落 refund_after_completed", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		o.Status = model.StatusCompleted
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentInit, strPtr("PAY-B"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-B"}
		fp.closeErr = status.Error(codes.Unavailable, "close unavailable")
		var saga model.SagaCompensation
		fs.upsertSaga = func(_ context.Context, _ *sql.Tx, row model.SagaCompensation) error { saga = row; return nil }
		require.Error(t, reconcileCompletedBalanceState(context.Background(), d, o, "", nil))
		assert.Equal(t, model.SagaRefundAfterCompleted, saga.Action)
		assert.Equal(t, "o1-BALANCE-1", saga.PaymentBizNo)
	})

	t.Run("空号 INIT 关单后回填查询所得 payment_no", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		var updated model.PaymentRef
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error { updated = row; return nil }
		ref := balanceRef(1, model.PaymentInit, nil)
		require.NoError(t, writeBackCloseResult(context.Background(), d, "o1", ref, "PAY-NEW", &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}))
		require.NotNil(t, updated.PaymentNo)
		assert.Equal(t, "PAY-NEW", *updated.PaymentNo)
		assert.Equal(t, model.PaymentClosed, updated.Status)
	})

	t.Run("reopen_rejected 清理失败不得返回凭据", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		o := shippedOrder()
		setupAdvance(t, &d, fs, o, []model.PaymentRef{balanceRef(1, model.PaymentClosed, strPtr("PAY-1"))})
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, PaymentNo: "PAY-1"}
		fp.create = &paymentv1.CreatePaymentResponse{PaymentNo: "PAY-1", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, ReopenRejected: true, BizNo: "o1-BALANCE-1", Seq: 1}
		fs.deletePending = func(_ context.Context, _ *sql.Tx, _ string, _ model.PaymentType, _ int) error { return assert.AnError }
		res, err := NewPaymentCoordinator(d).ReopenPayment(context.Background(), "o1", model.PaymentBalance, model.Actor{UserID: "u1"})
		require.ErrorIs(t, err, assert.AnError)
		assert.Nil(t, res)
	})
}
