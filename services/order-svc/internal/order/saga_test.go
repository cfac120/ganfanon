package order

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeReentry 记录取消重入的 action（SagaService 经窄端口调 OrderService）。
type fakeReentry struct {
	calls []model.SagaAction
	err   error
}

func (f *fakeReentry) ReenterCancel(_ context.Context, _ string, action model.SagaAction) error {
	f.calls = append(f.calls, action)
	return f.err
}

func sagaRow(action model.SagaAction, bizNo string, attempts int) model.SagaCompensation {
	return model.SagaCompensation{
		ID: "sg1", OrderID: "o1", Action: action, PaymentBizNo: bizNo,
		Attempts: attempts, Status: model.SagaRetrying,
	}
}

// TestSaga_Dispatch — OR13 worker 按五类 action 分派：取消类重入完整编排，
// 退款类只做单笔支付调和；成功置 SUCCEEDED，不改订单不发事件（退款类）。
func TestSaga_Dispatch(t *testing.T) {
	t.Run("取消类 → ReenterCancel + SUCCEEDED", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log := testDeps(t)
		re := &fakeReentry{}
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaCancelBeforeProduction, "", 0)}, nil
		}
		var terminal model.SagaStatus
		fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, st model.SagaStatus, _ string, _ time.Time) error {
			terminal = st
			return nil
		}
		require.NoError(t, NewSagaService(d, re, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		assert.Equal(t, []model.SagaAction{model.SagaCancelBeforeProduction}, re.calls)
		assert.Equal(t, model.SagaSucceeded, terminal)
		assert.NotContains(t, log.names(), "Refund", "取消类不直接退款（重入编排负责）")
	})
	t.Run("refund_after_cancel → 只退指定 biz_no + 回写台账", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return pendingOrder(), nil }
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCancel, "o1-DEPOSIT-1", 2)}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-D"}
		require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
		assert.Contains(t, log.names(), "UpdatePaymentByBizNoTx")
		assert.NotContains(t, log.names(), "FinalizeCancellationTx", "退款类不得重入取消")
		assert.NotContains(t, log.names(), "AdvanceOrderTx:confirmed_at")
	})
	t.Run("refund_after_cancel INIT → 关单不退款", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return pendingOrder(), nil }
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCancel, "o1-DEPOSIT-1", 0)}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-D"}
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		assert.Contains(t, log.names(), "ClosePayment")
		assert.Empty(t, fp.refundReq)
	})
	t.Run("refund_after_completed SUCCESS → REFUND-COMPLETED + 指标", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCompleted, "o1-BALANCE-1", 0)}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-B"}
		require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		require.Len(t, fp.refundReq, 1)
		assert.Equal(t, "o1-BALANCE-1-REFUND-COMPLETED", fp.refundReq[0].RefundNo)
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("after_completed"))
	})
	t.Run("refund_after_completed IN_PROGRESS → 留 RETRYING 计次", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, _ := testDeps(t)
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCompleted, "o1-BALANCE-1", 0)}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}
		var gotAttempts int
		fs.markAttempt = func(_ context.Context, _ *sql.Tx, _ string, attempts int, _ time.Duration, _ string, _ time.Time) error {
			gotAttempts = attempts
			return nil
		}
		require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		assert.Equal(t, 1, gotAttempts)
		assert.Empty(t, fp.refundReq)
	})
	t.Run("refund_after_completed INIT → 关单", func(t *testing.T) {
		d, fs, _, _, _, _, fp, _, log := testDeps(t)
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCompleted, "o1-BALANCE-1", 0)}, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-B"}
		require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		assert.Contains(t, log.names(), "ClosePayment")
		assert.Empty(t, fp.refundReq)
	})
	t.Run("refund_after_completed FAILED/CLOSED/REFUNDED/NotFound → 完成核对", func(t *testing.T) {
		for _, st := range []paymentv1.TransactionStatus{
			paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED,
		} {
			d, fs, _, _, _, _, fp, _, _ := testDeps(t)
			fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
				return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCompleted, "o1-BALANCE-1", 0)}, nil
			}
			fp.query = &paymentv1.QueryPaymentResponse{Status: st}
			var terminal model.SagaStatus
			fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, s model.SagaStatus, _ string, _ time.Time) error {
				terminal = s
				return nil
			}
			require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
			assert.Equal(t, model.SagaSucceeded, terminal)
			assert.Empty(t, fp.refundReq)
		}
		t.Run("NotFound", func(t *testing.T) {
			d, fs, _, _, _, _, fp, _, _ := testDeps(t)
			fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
				return []model.SagaCompensation{sagaRow(model.SagaRefundAfterCompleted, "o1-BALANCE-1", 0)}, nil
			}
			fp.queryErr = status.Error(codes.NotFound, "no payment")
			var terminal model.SagaStatus
			fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, s model.SagaStatus, _ string, _ time.Time) error {
				terminal = s
				return nil
			}
			require.NoError(t, NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
			assert.Equal(t, model.SagaSucceeded, terminal)
		})
	})
}

// TestSaga_RetryExhaustion — OR13：每轮失败 attempts+1 + 指数退避（1s→30s 含抖动
// clamp）+ reason；十次耗尽 FAILED + 指标 + 审计。
func TestSaga_RetryExhaustion(t *testing.T) {
	t.Run("退避序列 1s/2s/4s 封顶 30s", func(t *testing.T) {
		for _, c := range []struct {
			attempts         int
			wantMin, wantMax time.Duration
		}{
			{0, time.Second, 1200 * time.Millisecond},
			{1, 2 * time.Second, 2400 * time.Millisecond},
			{2, 4 * time.Second, 4800 * time.Millisecond},
			{5, 30 * time.Second, 30 * time.Second},
			{8, 30 * time.Second, 30 * time.Second},
		} {
			d, fs, _, _, _, _, _, _, _ := testDeps(t)
			re := &fakeReentry{err: errors.New("downstream down")}
			fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
				return []model.SagaCompensation{sagaRow(model.SagaCancelPending, "", c.attempts)}, nil
			}
			var gotDelay time.Duration
			var gotAttempts int
			fs.markAttempt = func(_ context.Context, _ *sql.Tx, _ string, attempts int, delay time.Duration, reason string, _ time.Time) error {
				gotAttempts, gotDelay = attempts, delay
				assert.NotEmpty(t, reason)
				return nil
			}
			require.NoError(t, NewSagaService(d, re, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
			assert.Equal(t, c.attempts+1, gotAttempts)
			assert.GreaterOrEqual(t, gotDelay, c.wantMin)
			assert.LessOrEqual(t, gotDelay, c.wantMax)
		}
	})
	t.Run("第十次耗尽 → FAILED + 指标", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		re := &fakeReentry{err: errors.New("still down")}
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaCancelPending, "", 9)}, nil
		}
		var terminal model.SagaStatus
		fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, s model.SagaStatus, _ string, _ time.Time) error {
			terminal = s
			return nil
		}
		require.NoError(t, NewSagaService(d, re, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		assert.Equal(t, model.SagaFailed, terminal)
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("saga_failure:cancel_pending"))
	})
}

// TestSaga_TerminalWriteFailure — 终态未提交不得记成功审计或 FAILED 指标；恢复后只计一次。
func TestSaga_TerminalWriteFailure(t *testing.T) {
	t.Run("SUCCEEDED 写失败 → 无成功审计", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, obs := testDepsWithObs(t)
		re := &fakeReentry{}
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaCancelPending, "", 0)}, nil
		}
		fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, _ model.SagaStatus, _ string, _ time.Time) error {
			return errors.New("db down")
		}
		require.NoError(t, NewSagaService(d, re, NewPaymentCoordinator(d)).RunDueSaga(context.Background()))
		all := obs.All()
		require.NotEmpty(t, all, "终态写失败须产生日志，否则断言空跑")
		for _, entry := range all {
			assert.NotEqual(t, ActionSagaCompensate, entry.ContextMap()["action"])
		}
	})
	t.Run("FAILED 写失败 → 指标留待成功提交后仅一次", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _ := testDeps(t)
		re := &fakeReentry{err: errors.New("still down")}
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			return []model.SagaCompensation{sagaRow(model.SagaCancelPending, "", 9)}, nil
		}
		terminalErr := errors.New("db down")
		fs.markTerminal = func(_ context.Context, _ *sql.Tx, _ string, _ model.SagaStatus, _ string, _ time.Time) error {
			return terminalErr
		}
		svc := NewSagaService(d, re, NewPaymentCoordinator(d))
		require.NoError(t, svc.RunDueSaga(context.Background()))
		assert.Zero(t, d.Metrics.(*fakeMetrics).get("saga_failure:cancel_pending"))
		terminalErr = nil
		require.NoError(t, svc.RunDueSaga(context.Background()))
		assert.Equal(t, 1, d.Metrics.(*fakeMetrics).get("saga_failure:cancel_pending"))
	})
}

// TestSaga_Replay — OR20 ①：原子置 RETRYING/attempts=0/next_retry_at=NOW(3) +
// 显式 UTC updated_at；未命中 404；重复重放同结果。
func TestSaga_Replay(t *testing.T) {
	t.Run("命中 → replayed + 审计 ops_replay（resource=order:{order_no}，saga_id 附加字段）", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, log, obs := testDepsWithObs(t)
		row := sagaRow(model.SagaCancelPending, "", 9)
		fs.getSagaByID = func(_ context.Context, id string) (*model.SagaCompensation, error) {
			require.Equal(t, "sg1", id)
			return &row, nil
		}
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) {
			return pendingOrder(), nil
		}
		var gotAt time.Time
		fs.replaySaga = func(_ context.Context, _ *sql.Tx, _ string, at time.Time) (bool, error) {
			gotAt = at
			return true, nil
		}
		err := NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).ReplaySaga(context.Background(), "sg1", "admin-1")
		require.NoError(t, err)
		assert.True(t, gotAt.Equal(d.Clock.Now()), "updated_at 取注入 Clock UTC")
		assert.Contains(t, log.names(), "GetSagaByID")
		assert.Contains(t, log.names(), "ReplaySagaTx")
		found := false
		for _, e := range obs.All() {
			if e.ContextMap()["action"] == ActionOpsReplay {
				found = true
				assert.Equal(t, "order:ORD-20261121-1", e.ContextMap()["resource"])
				assert.Equal(t, "sg1", e.ContextMap()["saga_id"])
			}
		}
		assert.True(t, found, "审计 ops_replay 应落盘")
	})
	t.Run("未命中 → 404（不触发 ReplaySagaTx）", func(t *testing.T) {
		d, _, _, _, _, _, _, _, log, _ := testDepsWithObs(t)
		err := NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).ReplaySaga(context.Background(), "nope", "admin-1")
		require.ErrorIs(t, err, apperr.ErrNotFound)
		assert.NotContains(t, log.names(), "ReplaySagaTx")
	})
	t.Run("行存在但更新落败 → 404", func(t *testing.T) {
		d, fs, _, _, _, _, _, _, _, _ := testDepsWithObs(t)
		row := sagaRow(model.SagaCancelPending, "", 9)
		fs.getSagaByID = func(_ context.Context, _ string) (*model.SagaCompensation, error) {
			return &row, nil
		}
		fs.replaySaga = func(_ context.Context, _ *sql.Tx, _ string, _ time.Time) (bool, error) { return false, nil }
		err := NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)).ReplaySaga(context.Background(), "sg1", "admin-1")
		require.ErrorIs(t, err, apperr.ErrNotFound)
	})
}

// TestCancel_DeclareCASUsesPersistedAction — 陈旧状态推导的 action 不得覆盖既有声明。
func TestCancel_DeclareCASUsesPersistedAction(t *testing.T) {
	d, fs, _, _, fcp, _, fp, _, _ := testDeps(t)
	o := pendingOrder()
	o.Status = model.StatusConfirmed
	current := *o
	cr := current.CreatedAt.Add(time.Minute)
	current.CancelRequestedAt = &cr
	current.Version++
	fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
		return false, nil
	}
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return &current, nil }
	fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return &current, nil }
	var queried []model.SagaAction
	fs.getSaga = func(_ context.Context, _ *sql.Tx, _ string, action model.SagaAction, _ string) (*model.SagaCompensation, error) {
		queried = append(queried, action)
		if action == model.SagaCancelInProduction {
			return &model.SagaCompensation{Action: action}, nil
		}
		return nil, nil
	}
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		t.Fatal("复用生产后 action 时不得清理支付")
		return nil, nil
	}
	var events []string
	d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, eventType string, _ any) error {
		events = append(events, eventType)
		return nil
	}
	fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
		current.Status = model.StatusCancelled
		return true, nil
	}
	require.NoError(t, runCancel(context.Background(), d, o, model.SagaCancelBeforeProduction, "u1"))
	assert.Equal(t, []model.SagaAction{
		model.SagaCancelPending, model.SagaCancelBeforeProduction, model.SagaCancelInProduction,
	}, queried)
	assert.Empty(t, fp.refundReq)
	assert.Nil(t, fcp.rollbackReq)
	assert.NotContains(t, events, "OrderCancelled")
	assert.Contains(t, events, "OrderCancelledNotified")
}

func TestCancel_DirectReentryUsesPersistedAction(t *testing.T) {
	d, fs, _, _, fcp, _, fp, _, _ := testDeps(t)
	o := pendingOrder()
	o.Status = model.StatusInProduction
	cr := o.CreatedAt.Add(time.Minute)
	o.CancelRequestedAt = &cr
	fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
	fs.getSaga = func(_ context.Context, _ *sql.Tx, _ string, action model.SagaAction, _ string) (*model.SagaCompensation, error) {
		if action == model.SagaCancelInProduction {
			return &model.SagaCompensation{Action: action}, nil
		}
		return nil, nil
	}
	fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
		t.Fatal("直接重入既有生产后取消声明时不得清理支付")
		return nil, nil
	}
	d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, _ string, _ any) error { return nil }
	fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) { return true, nil }
	require.NoError(t, runCancel(context.Background(), d, o, model.SagaCancelPending, "u1"))
	assert.Empty(t, fp.refundReq)
	assert.Nil(t, fcp.rollbackReq)
}

// TestCancel_Intervals — OR8 四区间：CONFIRMED~SUPPLIER_SELECTED 退定金+回滚券+
// Void+两事件；IN_PRODUCTION~QC_PASSED 仅 Void+仅 #30；SHIPPED 及之后拒绝。
func TestCancel_Intervals(t *testing.T) {
	setup := func(t *testing.T, status model.Status) (Deps, *fakeStore, *fakeCoupons, *fakeContracts, *fakePayments, *[]string, *model.Order) {
		d, fs, _, _, fcp, fct, fp, _, _ := testDeps(t)
		o := pendingOrder()
		o.Status = status
		signed := o.CreatedAt.Add(time.Minute)
		o.ContractSignedAt = &signed
		coup := testCoup
		o.CouponID = &coup
		var events []string
		d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pt string, _ any) error {
			events = append(events, pt)
			return nil
		}
		fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
		fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
		fs.getDetail = func(_ context.Context, _ string) (*model.OrderDetail, error) { return detailOf(o), nil }
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{successRef()}, nil
		}
		fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
			cr := o.CreatedAt.Add(time.Minute)
			o.CancelRequestedAt = &cr
			o.Version++
			return true, nil
		}
		fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
			o.Status = model.StatusCancelled
			return true, nil
		}
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-1"}
		return d, fs, fcp, fct, fp, &events, o
	}
	t.Run("CONFIRMED~SUPPLIER_SELECTED → 退款+回滚+Void+两事件", func(t *testing.T) {
		d, _, fcp, fct, fp, events, o := setup(t, model.StatusConfirmed)
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Len(t, fp.refundReq, 1, "退定金")
		assert.NotNil(t, fcp.rollbackReq, "有券必须回滚")
		assert.Equal(t, 1, fct.voidCalls)
		assert.Contains(t, *events, "OrderCancelled")
		assert.Contains(t, *events, "OrderCancelledNotified")
		assert.Equal(t, model.StatusCancelled, o.Status)
	})
	t.Run("IN_PRODUCTION → 仅 Void 仅 #30 不退不回滚", func(t *testing.T) {
		d, _, fcp, fct, fp, events, _ := setup(t, model.StatusInProduction)
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Empty(t, fp.refundReq, "不退定金")
		assert.Nil(t, fcp.rollbackReq, "生产后禁止回滚券")
		assert.Equal(t, 1, fct.voidCalls)
		assert.NotContains(t, *events, "OrderCancelled", "生产后不得写 order.cancelled")
		assert.Contains(t, *events, "OrderCancelledNotified")
	})
	t.Run("QC_PASSED → 同 IN_PRODUCTION 区间", func(t *testing.T) {
		d, _, _, _, fp, events, _ := setup(t, model.StatusQcPassed)
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Empty(t, fp.refundReq)
		assert.NotContains(t, *events, "OrderCancelled")
		assert.Contains(t, *events, "OrderCancelledNotified")
	})
	t.Run("SHIPPED → 409", func(t *testing.T) {
		d, _, _, _, _, _, _ := setup(t, model.StatusShipped)
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	})
	t.Run("COMPLETED / CANCELLED → 409", func(t *testing.T) {
		for _, st := range []model.Status{model.StatusCompleted, model.StatusCancelled} {
			d, _, _, _, _, _, _ := setup(t, st)
			_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
			require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		}
	})
	t.Run("IN_PROGRESS → 稳定 409 拒绝取消", func(t *testing.T) {
		d, fs, _, _, fp, _, _ := setup(t, model.StatusConfirmed)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		require.Contains(t, err.Error(), "payment is being processed, please try again later")
		assert.NotContains(t, fs.log.names(), "FinalizeCancellationTx", "IN_PROGRESS 不写终态")
	})
	t.Run("ClosePayment 冲突回读 SUCCESS → 转 Refund", func(t *testing.T) {
		d, fs, _, _, fp, _, _ := setup(t, model.StatusConfirmed)
		call := 0
		fp.query = nil
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", Status: model.PaymentInit}}, nil
		}
		// 首查 INIT → 关单冲突 → 回读 SUCCESS → 退款。
		fp.closeErr = status.Error(codes.Aborted, "confirm in flight")
		d.Payments = &querySequencePayments{fake: fp, statuses: []paymentv1.TransactionStatus{
			paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
			paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS,
		}}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		require.Len(t, fp.refundReq, 1, "回读 SUCCESS 必须转退款")
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", fp.refundReq[0].RefundNo)
		_ = call
	})
	t.Run("关单成功 CLOSED → 同步回写台账 CLOSED（OR7）", func(t *testing.T) {
		d, fs, _, _, fp, _, _ := setup(t, model.StatusConfirmed)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-1"}
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", Status: model.PaymentInit}}, nil
		}
		closedWrites := 0
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentClosed {
				closedWrites++
			}
			return nil
		}
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		assert.Empty(t, fp.refundReq, "INIT 关单不退款")
		assert.Equal(t, 1, closedWrites, "关单成功须同步回写台账 CLOSED")
	})
	t.Run("关单回写失败 → 取消终态不提交", func(t *testing.T) {
		d, fs, _, _, fp, _, _ := setup(t, model.StatusConfirmed)
		fp.query = &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: "PAY-1"}
		fs.listPayments = func(_ context.Context, _ string, _ model.PaymentType) ([]model.PaymentRef, error) {
			return []model.PaymentRef{{OrderID: "o1", PaymentType: model.PaymentDeposit, Seq: 1, BizNo: "o1-DEPOSIT-1", Status: model.PaymentInit}}, nil
		}
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentClosed {
				return errors.New("ledger write failed")
			}
			return nil
		}
		fp.closeResp = &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.Error(t, err)
		assert.Empty(t, fp.refundReq)
		assert.NotContains(t, fs.log.names(), "FinalizeCancellationTx", "回写失败不写终态，留 Saga 重入")
	})
	t.Run("退款台账回写失败 → 取消终态不提交", func(t *testing.T) {
		d, fs, _, _, fp, _, _ := setup(t, model.StatusConfirmed)
		fs.updatePayment = func(_ context.Context, _ *sql.Tx, row model.PaymentRef) error {
			if row.Status == model.PaymentRefunded {
				return errors.New("ledger write failed")
			}
			return nil
		}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.Error(t, err)
		require.Len(t, fp.refundReq, 1)
		assert.NotContains(t, fs.log.names(), "FinalizeCancellationTx")
	})
	t.Run("券回滚 OK+FAILED → 取消未完成交 Saga（PR19）", func(t *testing.T) {
		d, fs, fcp, _, _, _, _ := setup(t, model.StatusConfirmed)
		fcp.rollback = &productv1.RollbackCouponResponse{Result: productv1.RollbackResult_ROLLBACK_RESULT_FAILED}
		_, err := NewOrderService(d).CancelOrder(context.Background(), "o1", model.Actor{UserID: "u1", Role: "customer"})
		require.Error(t, err, "OK+FAILED 不得当回滚成功继续取消")
		assert.NotContains(t, fs.log.names(), "FinalizeCancellationTx", "回滚失败不写终态，留 Saga 重入")
	})
}

// querySequencePayments 按调用序返回不同 QueryPayment 状态（关单冲突回读用例）。
type querySequencePayments struct {
	fake     *fakePayments
	statuses []paymentv1.TransactionStatus
	i        int
}

func (q *querySequencePayments) CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
	return q.fake.CreatePayment(ctx, req)
}
func (q *querySequencePayments) ConfirmPay(ctx context.Context, req *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error) {
	return q.fake.ConfirmPay(ctx, req)
}
func (q *querySequencePayments) Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
	return q.fake.Refund(ctx, req)
}
func (q *querySequencePayments) ClosePayment(ctx context.Context, req *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
	return q.fake.ClosePayment(ctx, req)
}
func (q *querySequencePayments) QueryPayment(ctx context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
	st := q.statuses[len(q.statuses)-1]
	if q.i < len(q.statuses) {
		st = q.statuses[q.i]
	}
	q.i++
	q.fake.log.add("QueryPayment")
	return &paymentv1.QueryPaymentResponse{Status: st, PaymentNo: "PAY-1"}, nil
}
