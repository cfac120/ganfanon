//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// seedShipped 播种一笔 SHIPPED 滞留 31d 订单（人工完结 / 尾款场景）。
var seedSeq int64

func seedShipped(t *testing.T, app *testApp, id string) {
	t.Helper()
	seedSeq++
	seedOrder(t, app.db, id, fmt.Sprintf("ORD-%013d", seedSeq), "SHIPPED", "100.00", time.Now().Add(-60*24*time.Hour))
	_, err := app.db.ExecContext(context.Background(), `UPDATE orders SET shipped_at = ? WHERE id = ?`, time.Now().Add(-31*24*time.Hour), id)
	require.NoError(t, err)
}

func seedBalance(t *testing.T, app *testApp, id string, seq int, status string, paymentNo *string) {
	t.Helper()
	_, err := app.db.ExecContext(context.Background(),
		`INSERT INTO order_payments (order_id, payment_type, seq, biz_no, payment_no, status, created_at) VALUES (?, 'BALANCE', ?, ?, ?, ?, NOW(3))`,
		id, seq, id+"-BALANCE-"+string(rune('0'+seq)), paymentNo, status)
	require.NoError(t, err)
}

func makeDue(t *testing.T, app *testApp) {
	t.Helper()
	_, err := app.db.ExecContext(context.Background(), `UPDATE saga_compensations SET next_retry_at = NOW(3) WHERE status = 'RETRYING'`)
	require.NoError(t, err)
}

// TestSaga_CancelReentry — OR13：取消类退款失败 → worker 重入完整编排，终态+事件只一次。
func TestSaga_CancelReentry(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	// 权威侧与台账一致：定金已 SUCCESS（payment.succeeded 已消费；CR5 补推进经
	// QueryPayment 确认时权威侧必须与台账自洽）。
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X"}, nil
	}
	_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
	require.NoError(t, err)
	// 推进到 CONFIRMED（先签章）。
	_, err = app.orders.SubmitSignature(ctx, id, "u1", signInput())
	require.NoError(t, err)

	var refundCalls int
	app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		refundCalls++
		if refundCalls == 1 {
			return nil, errTransient
		}
		return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
	}
	_, err = app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
	require.Error(t, err, "首次退款失败 → 取消未完成")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM saga_compensations WHERE order_id = ? AND action = 'cancel_before_production' AND status = 'RETRYING'`, id))

	makeDue(t, app)
	require.NoError(t, app.saga.RunDueSaga(ctx))
	var status string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "CANCELLED", status)
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCancelled'`, id))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM saga_compensations WHERE order_id = ? AND status = 'SUCCEEDED'`, id))
}

// TestSaga_RefundActions — 退款类不改订单不发事件；五分支调和。
func TestSaga_RefundActions(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()

	t.Run("refund_after_cancel 续退指定 biz_no", func(t *testing.T) {
		id := app.createTestOrder(t)
		_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		_, err = app.db.ExecContext(ctx, `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, attempts, status, created_at, updated_at) VALUES (?, ?, 'refund_after_cancel', ?, 0, 'RETRYING', NOW(3), NOW(3))`, "sg-"+id[:30], id, id+"-DEPOSIT-1")
		require.NoError(t, err)
		var refundNo string
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X"}, nil
		}
		app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
			refundNo = req.GetRefundNo()
			return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
		}
		before := countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ?`, id)
		require.NoError(t, app.saga.RunDueSaga(ctx))
		assert.Equal(t, id+"-DEPOSIT-1-REFUND-CANCEL", refundNo)
		var status string
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
		assert.Equal(t, "CANCELLED", status, "退款类不改订单状态")
		assert.Equal(t, before, countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ?`, id), "退款类不新增事件")
	})

	t.Run("refund_after_completed 五分支", func(t *testing.T) {
		cases := []struct {
			name       string
			status     paymentv1.TransactionStatus
			wantRefund bool
			wantClose  bool
			wantRetry  bool
		}{
			{"SUCCESS 退款", paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, true, false, false},
			{"INIT 关单", paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, false, true, false},
			{"IN_PROGRESS 留 RETRYING", paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, false, false, true},
			{"FAILED 完成核对", paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, false, false, false},
			{"CLOSED 完成核对", paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, false, false, false},
			{"REFUNDED 完成核对", paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, false, false, false},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				id := "sgc-" + c.name
				seedShipped(t, app, id)
				_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'COMPLETED', completed_at = NOW(3) WHERE id = ?`, id)
				require.NoError(t, err)
				no := "PAY-" + id
				seedBalance(t, app, id, 1, "INIT", &no)
				_, err = app.db.ExecContext(ctx, `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, attempts, status, created_at, updated_at) VALUES (?, ?, 'refund_after_completed', ?, 0, 'RETRYING', NOW(3), NOW(3))`, "sgr-"+id, id, id+"-BALANCE-1")
				require.NoError(t, err)
				app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
					return &paymentv1.QueryPaymentResponse{Status: c.status, PaymentNo: no}, nil
				}
				var refunded, closed bool
				app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
					refunded = true
					return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
				}
				app.paymentF.closeFn = func(_ context.Context, _ *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
					closed = true
					return &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
				}
				require.NoError(t, app.saga.RunDueSaga(ctx))
				assert.Equal(t, c.wantRefund, refunded)
				assert.Equal(t, c.wantClose, closed)
				var sagaStatus string
				require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM saga_compensations WHERE order_id = ?`, id).Scan(&sagaStatus))
				if c.wantRetry {
					assert.Equal(t, "RETRYING", sagaStatus)
				} else {
					assert.Equal(t, "SUCCEEDED", sagaStatus)
				}
			})
		}
	})
}

// TestSaga_ExhaustionReplay — 十次耗尽 FAILED + 指标；人工 replay 恢复续跑。
func TestSaga_ExhaustionReplay(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	_, err := app.db.ExecContext(ctx, `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, attempts, status, created_at, updated_at) VALUES (?, ?, 'refund_after_cancel', ?, 0, 'RETRYING', NOW(3), NOW(3))`, "sgx-"+id[:30], id, id+"-DEPOSIT-1")
	require.NoError(t, err)
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X"}, nil
	}
	app.paymentF.refundFn = func(_ context.Context, _ *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		return nil, errTransient
	}
	for range 10 {
		makeDue(t, app)
		require.NoError(t, app.saga.RunDueSaga(ctx))
	}
	var status string
	var attempts int
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status, attempts FROM saga_compensations WHERE order_id = ?`, id).Scan(&status, &attempts))
	assert.Equal(t, "FAILED", status)
	assert.Equal(t, 10, attempts)

	// replay → RETRYING / attempts=0 / 可扫描；退款恢复后续跑成功。
	require.NoError(t, app.saga.ReplaySaga(ctx, "sgx-"+id[:30], "admin-1"))
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status, attempts FROM saga_compensations WHERE order_id = ?`, id).Scan(&status, &attempts))
	assert.Equal(t, "RETRYING", status)
	assert.Equal(t, 0, attempts)
	app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
	}
	require.NoError(t, app.saga.RunDueSaga(ctx))
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM saga_compensations WHERE order_id = ?`, id).Scan(&status))
	assert.Equal(t, "SUCCEEDED", status)
}

// TestManualFinish — OR20③：CAS 前快照调和 + CAS 后仅新变 SUCCESS 退款。
func TestManualFinish(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	sa := model.Actor{UserID: "a1", Role: "senior_admin"}

	t.Run("INIT 关单后完结 + 事件", func(t *testing.T) {
		id := "mf-init"
		seedShipped(t, app, id)
		no := "PAY-" + id
		seedBalance(t, app, id, 1, "INIT", &no)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: no}, nil
		}
		res, err := app.pay.ManualFinish(ctx, id, sa)
		require.NoError(t, err)
		assert.Equal(t, "COMPLETED", res.Status)
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCompleted'`, id))
	})
	t.Run("CAS 前 IN_PROGRESS → 中止保持 SHIPPED", func(t *testing.T) {
		id := "mf-inprog"
		seedShipped(t, app, id)
		no := "PAY-" + id
		seedBalance(t, app, id, 1, "INIT", &no)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}, nil
		}
		_, err := app.pay.ManualFinish(ctx, id, sa)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		var status string
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
		assert.Equal(t, "SHIPPED", status)
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ?`, id))
	})
	t.Run("CAS 前已 SUCCESS → 复查后不退款", func(t *testing.T) {
		id := "mf-success"
		seedShipped(t, app, id)
		no := "PAY-" + id
		seedBalance(t, app, id, 1, "SUCCESS", &no)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: no}, nil
		}
		var refunded bool
		app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
			refunded = true
			return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo()}, nil
		}
		_, err := app.pay.ManualFinish(ctx, id, sa)
		require.NoError(t, err)
		assert.False(t, refunded, "正常线上结清不得退款")
	})
	t.Run("未滞留 30d → 409 无事件", func(t *testing.T) {
		id := "mf-fresh"
		seedOrder(t, app.db, id, "ORD-FRESH", "SHIPPED", "100.00", time.Now().Add(-24*time.Hour))
		_, err := app.db.ExecContext(ctx, `UPDATE orders SET shipped_at = ? WHERE id = ?`, time.Now().Add(-24*time.Hour), id)
		require.NoError(t, err)
		_, err = app.pay.ManualFinish(ctx, id, sa)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ?`, id))
	})
}

// TestReopen — PAY17：空号续跑 / 权威 CLOSED 才 seq+1 / IN_PROGRESS 不新建 / 上限 5。
func TestReopen(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	cust := model.Actor{UserID: "u1", Role: "customer"}

	t.Run("空号行按原 biz_no 续跑", func(t *testing.T) {
		id := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET payment_no = NULL, status = 'INIT' WHERE order_id = ?`, id)
		require.NoError(t, err)
		cred, err := app.pay.ReopenPayment(ctx, id, model.PaymentDeposit, cust)
		require.NoError(t, err)
		assert.Equal(t, 1, cred.Seq, "不得递增 seq")
		assert.Equal(t, id+"-DEPOSIT-1", cred.BizNo)
	})
	t.Run("IN_PROGRESS → 409 不新建", func(t *testing.T) {
		id := app.createTestOrder(t)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}, nil
		}
		_, err := app.pay.ReopenPayment(ctx, id, model.PaymentDeposit, cust)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ?`, id))
	})
	t.Run("权威 CLOSED → seq+1", func(t *testing.T) {
		id := app.createTestOrder(t)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
		}
		cred, err := app.pay.ReopenPayment(ctx, id, model.PaymentDeposit, cust)
		require.NoError(t, err)
		assert.Equal(t, 2, cred.Seq)
	})
	t.Run("本地 FAILED 且权威 FAILED → seq+1", func(t *testing.T) {
		id := app.createTestOrder(t)
		_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'FAILED' WHERE order_id = ?`, id)
		require.NoError(t, err)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED}, nil
		}
		cred, err := app.pay.ReopenPayment(ctx, id, model.PaymentDeposit, cust)
		require.NoError(t, err)
		assert.Equal(t, 2, cred.Seq)
		assert.Equal(t, id+"-DEPOSIT-2", cred.BizNo)
		assert.Equal(t, int64(2), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ?`, id))
	})
	t.Run("第六张确定性拒绝 → payment_count=5", func(t *testing.T) {
		id := "reopen-exhaust"
		seedShipped(t, app, id)
		for seq := 1; seq <= 5; seq++ {
			no := "PAY-" + id + "-" + string(rune('0'+seq))
			seedBalance(t, app, id, seq, "CLOSED", &no)
		}
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
		}
		app.paymentF.createFn = func(_ context.Context, _ *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
			return nil, errFailedPrecondition
		}
		_, err := app.pay.ReopenPayment(ctx, id, model.PaymentBalance, cust)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(5), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ?`, id))
		assert.Equal(t, int64(5), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ? AND payment_no IS NOT NULL`, id))
		// 后续重开仍按同一确定性上限拒绝，不得命中上一次遗留的空号幻影行。
		_, err = app.pay.ReopenPayment(ctx, id, model.PaymentBalance, cust)
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		assert.Equal(t, int64(5), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ?`, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ? AND payment_no IS NULL`, id))
	})
}

var errTransient = &transientErr{}

type transientErr struct{}

func (transientErr) Error() string { return "transient downstream failure" }

var errFailedPrecondition = status.Error(codes.FailedPrecondition, "payment reopen exhausted")

func signInput() order.SignatureInput {
	return order.SignatureInput{
		CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
		Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
	}
}
