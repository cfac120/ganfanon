package service

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestClose_NotFound payment_no 无记录 → NotFound（PAY12）。
func TestClose_NotFound(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Close(t.Context(), "PAY2026110400000000099")
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestClose_InFlight INIT + CONFIRM 占位 PENDING → Aborted，不得关掉正在被确认的单（PAY12）。
func TestClose_InFlight(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.pending["o1-DEPOSIT-1|CONFIRM"] = true
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	_, err := s.Close(t.Context(), rec.PaymentNo)
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err))
	assert.Equal(t, model.StatusInit, st.byNo[rec.PaymentNo].Status)
	assert.Empty(t, pub.events)
}

// TestClose_FirstClose INIT → CAS 置 CLOSED + payment.closed 一次 + 审计 success（PAY12）。
func TestClose_FirstClose(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	assert.Equal(t, model.StatusClosed, st.byNo[rec.PaymentNo].Status)
	require.Len(t, pub.events, 1)
	assert.Equal(t, EventTypeClosed, pub.events[0].EventType)
	assertAudit(t, recorded, "close_payment", "success")
}

// TestClose_Idempotent 已 CLOSED → 幂等成功：返回 CLOSED、不发事件（PAY12）。
func TestClose_Idempotent(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusClosed, testNow().Add(-time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

	resp, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	assert.Empty(t, pub.events)
}

// TestClose_FailedNoop FAILED 关单为 no-op：返回 FAILED 当前状态、审计 success（PAY16，
// 取消编排照常继续，不得视为失败）。
func TestClose_FailedNoop(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusFailed, testNow().Add(5*time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, resp.Status)
	assert.Empty(t, pub.events)
	assertAudit(t, recorded, "close_payment", "success")
}

// TestClose_Refunded REFUNDED → 返回当前状态（PAY12 回读分支）。
func TestClose_Refunded(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusRefunded, testNow().Add(-time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
}

// TestClose_SuccessRejected SUCCESS → FailedPrecondition，绝不覆盖 SUCCESS（PAY12 / PAY16，
// 调用方据此转 model.Refund）。
func TestClose_SuccessRejected(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusSuccess, testNow().Add(5*time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Close(t.Context(), rec.PaymentNo)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, model.StatusSuccess, st.byNo[rec.PaymentNo].Status)
	assert.Empty(t, pub.events)
	assertAudit(t, recorded, "close_payment", "rejected")
}

// TestClose_CASRace CAS 落败回读 INIT → 返回当前状态 INIT。
func TestClose_CASRace(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	st.casFail = true
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
}

// TestClose_InFlightWindowCASFallback 补 PAY12 / GC32 并发窗口证据（窗口口径见 close.go 的在飞判定注释）：
// 「占位读取后、CAS 前」ConfirmPay 抢先把单置 SUCCESS 时，Close 的 CAS 只匹配 INIT
// → affected=0 → 回读 SUCCESS → FailedPrecondition，不覆盖 SUCCESS、不发布 payment.closed。
func TestClose_InFlightWindowCASFallback(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	st.closeHook = func() {
		st.byNo[rec.PaymentNo].Status = model.StatusSuccess
	}
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

	_, err := s.Close(t.Context(), rec.PaymentNo)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "CAS 落败回读 SUCCESS → FailedPrecondition")
	assert.Equal(t, model.StatusSuccess, st.byNo[rec.PaymentNo].Status, "不得覆盖 SUCCESS")
	assert.Empty(t, pub.events, "不得发布 payment.closed")
}

// TestClose_RedisFailure 非终态读 CONFIRM 报错 → Unavailable + 指标（PAY12 在飞判定 fail-closed）。
func TestClose_RedisFailure(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.pendingErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	_, err := s.Close(t.Context(), rec.PaymentNo)
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, m.redisWriteFailed[opConfirm])
}
