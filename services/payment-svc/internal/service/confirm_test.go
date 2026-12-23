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

// payTokenOf 按库内行现算验签 token（业务层 Confirm 的入参）。
func payTokenOf(t *testing.T, rec *model.Transaction) string {
	t.Helper()
	token, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)
	return token
}

// seedConfirmTx 播种 INIT 单（未过期、最新 seq 为其自身）。
func seedConfirmTx(st *fakeStore, statusName string, expireAt time.Time) *model.Transaction {
	rec := seedTx(st, "o1-DEPOSIT-1", 1, statusName, expireAt)
	return rec
}

// TestConfirm_NotFound payment_no 无记录 → NotFound（PAY6）；本步尚未取占位。
func TestConfirm_NotFound(t *testing.T) {
	st := newFakeStore()
	idem := newFakeIdem()
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Confirm(t.Context(), "PAY2026110400000000001", "x")
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Empty(t, idem.released)
}

// TestConfirm_HMACMismatch 验签失败 → InvalidArgument + rejected 审计 + 释放占位（PAY6）。
func TestConfirm_HMACMismatch(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Confirm(t.Context(), rec.PaymentNo, "deadbeef")
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assertAudit(t, recorded, "confirm_payment", "rejected")
	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CONFIRM")
	assert.Equal(t, model.StatusInit, mustTx(t, st, rec.PaymentNo).Status, "验签失败不得修改状态")
}

func mustTx(t *testing.T, st *fakeStore, paymentNo string) *model.Transaction {
	t.Helper()
	rec, err := st.FindByPaymentNo(t.Context(), paymentNo)
	require.NoError(t, err)
	require.NotNil(t, rec)
	return rec
}

// TestConfirm_SuccessReplay SUCCESS 幂等返回原结果（含 trade_no）：expire_at 已过也不改判
// （PAY6 限定）；不重复发事件、不写缓存、释放占位。
func TestConfirm_SuccessReplay(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusSuccess, testNow().Add(-time.Minute))
	tradeNo := "TRD-old"
	st.byNo[rec.PaymentNo].TradeNo = &tradeNo
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	resp, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, resp.Status)
	assert.Equal(t, tradeNo, resp.TradeNo)
	assert.Empty(t, pub.events, "重放不重复发事件")
	assert.Empty(t, idem.complete, "重放不写终态缓存")
	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CONFIRM")
}

// TestConfirm_ClosedRefunded CLOSED / REFUNDED → FailedPrecondition（PAY5 ② CONFIRM 短路矩阵）。
func TestConfirm_ClosedRefunded(t *testing.T) {
	for _, statusName := range []string{model.StatusClosed, model.StatusRefunded} {
		t.Run(statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedConfirmTx(st, statusName, testNow().Add(-time.Minute))
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
			require.Error(t, err)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assertAudit(t, recorded, "confirm_payment", "rejected")
		})
	}
}

// TestConfirm_Expired INIT / FAILED 已过期 → FailedPrecondition（PAY6「已过期」仅作用于可扣款态）。
func TestConfirm_Expired(t *testing.T) {
	for _, statusName := range []string{model.StatusInit, model.StatusFailed} {
		t.Run(statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedConfirmTx(st, statusName, testNow().Add(-time.Minute))
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

			_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
			require.Error(t, err)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		})
	}
}

// TestConfirm_OldSeq 非最新 seq（重开后旧单）→ FailedPrecondition，不得再扣款（PAY6 唯一有效单约束）。
func TestConfirm_OldSeq(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	seedTx(st, "o1-DEPOSIT-2", 2, model.StatusInit, testNow().Add(5*time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// TestConfirm_Success 强制成功：SUCCESS + trade_no、事件一次、SUCCESS 缓存、审计 success、
// 占位不释放（终态缓存覆盖占位，PAY5 ④）。
func TestConfirm_Success(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, resp.Status)
	assert.NotEmpty(t, resp.TradeNo)
	assert.Len(t, resp.TradeNo, 40)

	got := mustTx(t, st, rec.PaymentNo)
	assert.Equal(t, model.StatusSuccess, got.Status)
	assert.Equal(t, resp.TradeNo, *got.TradeNo)

	require.Len(t, pub.events, 1)
	assert.Equal(t, EventTypeSucceeded, pub.events[0].EventType)
	assert.Equal(t, "o1", pub.events[0].Key)
	evt, ok := pub.events[0].Payload.(PaymentEvent)
	require.True(t, ok)
	assert.Equal(t, rec.BizNo, evt.BizNo)
	assert.Equal(t, "100.00", evt.Amount)
	assert.NotEmpty(t, evt.EventID)

	assert.Equal(t, model.StatusSuccess, idem.complete["o1-DEPOSIT-1|CONFIRM"])
	assert.NotContains(t, idem.released, "o1-DEPOSIT-1|CONFIRM")
	assertAudit(t, recorded, "confirm_payment", "success")
}

// TestConfirm_Failed 强制失败：FAILED（非终态可重试）、无事件、不写缓存、审计 failed、释放占位（PAY6）。
func TestConfirm_Failed(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(false))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, resp.Status)
	assert.Empty(t, resp.TradeNo)
	assert.Equal(t, model.StatusFailed, mustTx(t, st, rec.PaymentNo).Status)
	assert.Empty(t, pub.events)
	assert.Empty(t, idem.complete, "FAILED 不写缓存")
	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CONFIRM")
	assertAudit(t, recorded, "confirm_payment", "failed")
}

// TestConfirm_FailedRetryIsIdempotent PAY16：同一支付单连续两次决策失败时，第二次仍应 200 + FAILED。
// 列值未变化致 affected=0，不得被误判为 CAS 落败而转 confirmReread → FailedPrecondition（E2E-DEF-003）。
func TestConfirm_FailedRetryIsIdempotent(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(false))
	recorded := testutil.ObserverLogger(t)

	// 第一次：INIT → FAILED。
	resp, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, resp.Status)
	assert.Equal(t, model.StatusFailed, mustTx(t, st, rec.PaymentNo).Status)

	// 第二次：已是 FAILED 再失败 → 仍 200 + FAILED，不得回 FailedPrecondition。
	rec2 := mustTx(t, st, rec.PaymentNo)
	resp2, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec2))
	require.NoError(t, err, "FAILED→FAILED 不得报状态冲突")
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, resp2.Status)
	assert.Empty(t, resp2.TradeNo)
	assert.Equal(t, model.StatusFailed, mustTx(t, st, rec.PaymentNo).Status)
	assert.Empty(t, pub.events)
	assert.Empty(t, idem.complete, "FAILED 不写缓存")
	// 两次都不允许落 rejected（rejected 只用于验签失败 / 关单 / 过期 / 非最新 seq / 状态被并发改走）。
	for _, e := range recorded.All() {
		if e.ContextMap()["action"] == "confirm_payment" {
			assert.NotEqual(t, "rejected", e.ContextMap()["result"], "FAILED→FAILED 不得落 rejected 审计")
		}
	}
}

// TestConfirm_DecideError 决策器异常 → Internal + failed 审计 + 释放占位，不 改状态。
func TestConfirm_DecideError(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	decideErr := func() (bool, error) { return false, errBoom }
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), decideErr)
	recorded := testutil.ObserverLogger(t)

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assertAudit(t, recorded, "confirm_payment", "failed")
	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CONFIRM")
	assert.Equal(t, model.StatusInit, mustTx(t, st, rec.PaymentNo).Status)
}

// TestConfirm_CASRace CAS affected=0 回读分支（PAY6）：
// 回读 SUCCESS → 幂等返回；回读非 SUCCESS（如被关单）→ FailedPrecondition，不得覆盖关单结果。
func TestConfirm_CASRace(t *testing.T) {
	t.Run("回读 SUCCESS 幂等返回", func(t *testing.T) {
		st := newFakeStore()
		rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
		st.casFail = true
		// 模拟竞争对手已把行置为 SUCCESS
		st.byNo[rec.PaymentNo].Status = model.StatusSuccess
		tradeNo := "TRD-race"
		st.byNo[rec.PaymentNo].TradeNo = &tradeNo
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		resp, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
		require.NoError(t, err)
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, resp.Status)
		assert.Equal(t, tradeNo, resp.TradeNo)
	})
	t.Run("回读 CLOSED → FailedPrecondition", func(t *testing.T) {
		st := newFakeStore()
		rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
		st.casFail = true
		st.byNo[rec.PaymentNo].Status = model.StatusClosed
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
		require.Error(t, err)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	})
}

// TestConfirm_ConcurrentInFlight 同单并发 Confirm 落败方 → Aborted，不得重复扣款（PAY5 ①）。
func TestConfirm_ConcurrentInFlight(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.results["o1-DEPOSIT-1|CONFIRM"] = AcquireResult{State: AcquireInFlight}
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err))
	assert.Empty(t, pub.events)
	assert.Equal(t, model.StatusInit, mustTx(t, st, rec.PaymentNo).Status)
	assert.Empty(t, idem.released, "落败方不得释放他人占位")
}

// TestConfirm_TerminalCacheHitInvalidToken 锁定判定顺序（PAY6「判定顺序登记（2026-11-05 修订）」）：
// 终态占位命中时仍按 PAY6「必须校验 pay_token」先验 HMAC，非法 token → InvalidArgument，
// 不改状态、不重复写缓存、审计 rejected。
func TestConfirm_TerminalCacheHitInvalidToken(t *testing.T) {
	for _, statusName := range []string{model.StatusSuccess, model.StatusClosed, model.StatusRefunded} {
		t.Run(statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedConfirmTx(st, statusName, testNow().Add(5*time.Minute))
			idem := newFakeIdem()
			idem.results["o1-DEPOSIT-1|CONFIRM"] = AcquireResult{State: AcquireTerminal, Terminal: statusName}
			s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			_, err := s.Confirm(t.Context(), rec.PaymentNo, "deadbeef")
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			assert.Equal(t, statusName, st.byNo[rec.PaymentNo].Status, "不得修改支付单状态")
			assert.Empty(t, idem.complete, "终态占位命中不得重复写缓存")
			assertAudit(t, recorded, "confirm_payment", "rejected")
		})
	}
}

// TestConfirm_RedisFailure Acquire 报错 → Unavailable + redis_write_failed_total{CONFIRM}。
func TestConfirm_RedisFailure(t *testing.T) {
	st := newFakeStore()
	rec := seedConfirmTx(st, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.acquireErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, m.redisWriteFailed[opConfirm])
	assert.Equal(t, model.StatusInit, mustTx(t, st, rec.PaymentNo).Status, "Redis 故障不得跳过占位扣款")
}
