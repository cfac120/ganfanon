//go:build integration

package integration

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func metricValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	var value float64
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.Metric {
			value += metric.GetCounter().GetValue()
		}
	}
	return value
}

func paymentStatus(t *testing.T, app *testApp, orderID string, kind model.PaymentType) string {
	t.Helper()
	var status string
	require.NoError(t, app.db.QueryRowContext(context.Background(),
		`SELECT status FROM order_payments WHERE order_id = ? AND payment_type = ? ORDER BY seq DESC LIMIT 1`, orderID, kind).Scan(&status))
	return status
}

func TestCancelRefund_DoublePathConcurrent(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	obs := testutil.ObserverLogger(t)
	ctx := context.Background()
	id := app.createTestOrder(t)
	_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'CANCELLED' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
	require.NoError(t, err)
	_, err = app.db.ExecContext(ctx, `INSERT INTO saga_compensations (id, order_id, action, payment_biz_no, attempts, status, next_retry_at, created_at, updated_at) VALUES ('sg-refund-race', ?, 'refund_after_cancel', ?, 0, 'RETRYING', NOW(3), NOW(3), NOW(3))`, id, id+"-DEPOSIT-1")
	require.NoError(t, err)

	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS}, nil
	}
	var refundCalls int
	var mu sync.Mutex
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		mu.Lock()
		refundCalls++
		mu.Unlock()
		arrived <- struct{}{}
		<-release
		return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
	}

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		errs <- app.pay.HandlePaymentEvent(ctx, model.PaymentEvent{
			EventID: "ev-refund-race", OrderID: id, BizNo: id + "-DEPOSIT-1", PaymentNo: "PAY-X", PaymentType: model.PaymentDeposit,
		}, "payment.succeeded")
	}()
	go func() {
		defer wg.Done()
		<-start
		errs <- app.saga.RunDueSaga(ctx)
	}()
	close(start)
	for range 2 {
		select {
		case <-arrived:
		case <-time.After(30 * time.Second):
			t.Fatal("两条退款路径未同时进入支付原语")
		}
	}
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 2, refundCalls, "两条路径均进入支付退款原语")
	assert.Equal(t, float64(1), metricValue(t, app.reg, "payment_succeeded_after_cancel_total"))
	var audits int
	for _, entry := range obs.FilterMessage("audit").All() {
		if entry.ContextMap()["action"] == "auto_refund_after_cancel" {
			audits++
		}
	}
	assert.Equal(t, 1, audits)
	assert.Equal(t, "REFUNDED", paymentStatus(t, app, id, model.PaymentDeposit))
}

type finishGateStore struct {
	store.Store
	casStarted chan struct{}
	allowEvent chan struct{}
}

func (g *finishGateStore) FinishStuckOrderTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	ok, err := g.Store.FinishStuckOrderTx(ctx, tx, id, version)
	if ok {
		close(g.casStarted)
		<-g.allowEvent
	}
	return ok, err
}

func TestManualFinish_EventReplayConcurrent(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	obs := testutil.ObserverLogger(t)
	ctx := context.Background()
	id := "mf-race"
	seedShipped(t, app, id)
	no := "PAY-MF-RACE"
	seedBalance(t, app, id, 1, "INIT", &no)
	gate := &finishGateStore{Store: app.st, casStarted: make(chan struct{}), allowEvent: make(chan struct{})}
	app.deps.Store = gate
	app.pay = order.NewPaymentCoordinator(app.deps)
	var allowOnce sync.Once
	t.Cleanup(func() { allowOnce.Do(func() { close(gate.allowEvent) }) })

	var queryMu sync.Mutex
	queryCalls := 0
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		queryMu.Lock()
		queryCalls++
		current := queryCalls
		queryMu.Unlock()
		if current == 1 {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, PaymentNo: no}, nil
		}
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: no}, nil
	}
	app.paymentF.closeFn = func(_ context.Context, _ *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
		return &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
	}
	var refundCalls int
	var mu sync.Mutex
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		mu.Lock()
		refundCalls++
		mu.Unlock()
		arrived <- struct{}{}
		<-release
		return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
	}

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := app.pay.ManualFinish(ctx, id, model.Actor{UserID: "a1", Role: "senior_admin"})
		errs <- err
	}()
	<-gate.casStarted
	go func() {
		defer wg.Done()
		errs <- app.pay.HandlePaymentEvent(ctx, model.PaymentEvent{
			EventID: "ev-mf-race", OrderID: id, BizNo: id + "-BALANCE-1", PaymentNo: no,
			PaymentType: model.PaymentBalance, Amount: "70.00", CurrencyCode: "USD",
		}, "payment.succeeded")
	}()
	allowOnce.Do(func() { close(gate.allowEvent) })
	for range 2 {
		select {
		case <-arrived:
		case <-time.After(30 * time.Second):
			t.Fatal("人工完结与迟到事件未同时进入退款原语")
		}
	}
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 2, refundCalls)
	assert.Equal(t, float64(1), metricValue(t, app.reg, "payment_succeeded_after_completed_total"))
	var audits int
	for _, entry := range obs.FilterMessage("audit").All() {
		if entry.ContextMap()["action"] == "auto_refund_after_completed" {
			audits++
		}
	}
	assert.Equal(t, 1, audits)
	assert.Equal(t, "REFUNDED", paymentStatus(t, app, id, model.PaymentBalance))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCompleted'`, id))
}

func TestCancelledOldSuccess_RefundsWholeLedger(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	_, err := app.db.ExecContext(ctx, `UPDATE orders SET status = 'CANCELLED' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
	require.NoError(t, err)
	_, err = app.db.ExecContext(ctx, `INSERT INTO order_payments (order_id, payment_type, seq, biz_no, payment_no, status, created_at) VALUES (?, 'DEPOSIT', 2, ?, ?, 'SUCCESS', NOW(3))`, id, id+"-DEPOSIT-2", "PAY-OLD-2")
	require.NoError(t, err)
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS}, nil
	}
	refunds := map[string]int{}
	var mu sync.Mutex
	app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
		mu.Lock()
		refunds[req.GetBizNo()]++
		mu.Unlock()
		return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
	}
	require.NoError(t, app.pay.HandlePaymentEvent(ctx, model.PaymentEvent{
		EventID: "ev-old-success", OrderID: id, BizNo: id + "-DEPOSIT-2", PaymentNo: "PAY-OLD-2",
		PaymentType: model.PaymentDeposit, Amount: "30.00", CurrencyCode: "USD",
	}, "payment.succeeded"))
	assert.Equal(t, map[string]int{id + "-DEPOSIT-1": 1, id + "-DEPOSIT-2": 1}, refunds)
	assert.Equal(t, float64(2), metricValue(t, app.reg, "payment_succeeded_after_cancel_total"))
}
