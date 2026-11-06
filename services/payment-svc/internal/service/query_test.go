package service

import (
	"testing"
	"time"

	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// enumOf 把领域支付类型映射为 proto 枚举（断言用）。
func enumOf(s string) paymentv1.PaymentType {
	if s == model.PaymentTypeBalance {
		return paymentv1.PaymentType_PAYMENT_TYPE_BALANCE
	}
	return paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT
}

// TestQuery_DualKeyPriority 同传时以 payment_no 为准（PAY11 二选一语义）。
func TestQuery_DualKeyPriority(t *testing.T) {
	st := newFakeStore()
	byBiz := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	byNo := seedTx(st, "o1-DEPOSIT-2", 2, model.StatusClosed, testNow().Add(-time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), &byBiz.BizNo, &byNo.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, byNo.PaymentNo, resp.PaymentNo, "同传以 payment_no 为准")
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
}

// TestQuery_NotFound 查询键合法但无对应记录 → NotFound（PAY11）。
func TestQuery_NotFound(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	noKey := "PAY2026110400000000099"
	_, err := s.Query(t.Context(), nil, &noKey)
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))

	bizKey := "o9-DEPOSIT-1"
	_, err = s.Query(t.Context(), &bizKey, nil)
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestQuery_BothKeysMissing 锁定 GR100：两键皆空不得落到 *nil 解引用 panic，
// 编排层导出 API 自身须拦为 InvalidArgument，且不触碰 store / 不产生写副作用。
func TestQuery_BothKeysMissing(t *testing.T) {
	st := newFakeStore()
	idem := newFakeIdem()
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), nil, nil)
	require.Error(t, err)
	assert.Nil(t, resp, "双 nil 不得返回响应")
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Zero(t, st.queryCalls, "双 nil 不得访问 store")
	assert.Empty(t, idem.released, "双 nil 不得产生占位释放副作用")
}

// TestQuery_TerminalPriority MySQL 终态优先：终态直接返回、完全不读 Redis（PAY11 优先级——
// 加速层不得遮蔽权威判据）。idem.Pending 被注入错误，若误读 Redis 本测试即失败。
func TestQuery_TerminalPriority(t *testing.T) {
	for _, statusName := range []string{model.StatusSuccess, model.StatusClosed, model.StatusRefunded} {
		t.Run(statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedTx(st, "o1-DEPOSIT-1", 1, statusName, testNow().Add(5*time.Minute))
			idem := newFakeIdem()
			idem.pendingErr = errBoom
			s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

			resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
			require.NoError(t, err)
			assert.Equal(t, statusEnumOf(statusName), resp.Status)
			assertSevenFields(t, resp, rec)
		})
	}
}

// assertSevenFields 断言响应七字段与库内行一致且 token 按库内回读值重算（PAY11 响应清单）。
func assertSevenFields(t *testing.T, resp *paymentv1.QueryPaymentResponse, rec *model.Transaction) {
	t.Helper()
	assert.Equal(t, rec.PaymentNo, resp.PaymentNo)
	assert.Equal(t, rec.OrderID, resp.OrderId)
	assert.Equal(t, enumOf(rec.PaymentType), resp.PaymentType)
	assert.Equal(t, "100.00", resp.Amount.Amount)
	assert.Equal(t, "USD", resp.Amount.CurrencyCode)
	assert.True(t, resp.ExpireAt.AsTime().Equal(rec.ExpireAt))
	assert.Len(t, resp.PayToken, 64)
	recomputed, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)
	assert.Equal(t, recomputed, resp.PayToken)
}

// TestQuery_InProgress INIT + CONFIRM 占位 PENDING → 派生 IN_PROGRESS（不落库，PAY11 ⑤）。
func TestQuery_InProgress(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.pending["o1-DEPOSIT-1|CONFIRM"] = true
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, resp.Status)
	assert.Equal(t, model.StatusInit, st.byNo[rec.PaymentNo].Status, "IN_PROGRESS 为派生值，不落库")
}

// TestQuery_FailedNoLazyClose FAILED 不惰性关单（PAY16 无 FAILED→CLOSED）。
func TestQuery_FailedNoLazyClose(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusFailed, testNow().Add(-time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED, resp.Status)
	assert.Equal(t, model.StatusFailed, st.byNo[rec.PaymentNo].Status)
	assert.Empty(t, pub.events)
}

// TestQuery_LazyClose 过期 INIT → CAS 置 CLOSED + payment.closed 一次；重复查单幂等、无第二次事件（PAY11 ③）。
func TestQuery_LazyClose(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	assert.Equal(t, model.StatusClosed, st.byNo[rec.PaymentNo].Status)
	require.Len(t, pub.events, 1)
	assert.Equal(t, EventTypeClosed, pub.events[0].EventType)

	resp2, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp2.Status)
	assert.Len(t, pub.events, 1, "重复查单不得重复发事件")
}

// TestQuery_LazyCloseCASRace 惰性关单 CAS 落败回读：终态直接返回；
// 仍非终态则重查 CONFIRM（PENDING → IN_PROGRESS，不误报稳定态，PAY11 ③）。
func TestQuery_LazyCloseCASRace(t *testing.T) {
	t.Run("落败后回读终态", func(t *testing.T) {
		st := newFakeStore()
		rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
		st.casFail = true
		st.byNo[rec.PaymentNo].Status = model.StatusClosed
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
		require.NoError(t, err)
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	})
	t.Run("落败后仍 INIT 且 CONFIRM 在飞 → IN_PROGRESS", func(t *testing.T) {
		st := newFakeStore()
		rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
		st.casFail = true
		idem := newFakeIdem()
		idem.pending["o1-DEPOSIT-1|CONFIRM"] = true
		s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
		require.NoError(t, err)
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, resp.Status)
	})
}

// TestQuery_RedisFailure 非终态读 CONFIRM 报错 → Unavailable + 指标（fail-closed）。
func TestQuery_RedisFailure(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.pendingErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	_, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, m.redisWriteFailed[opConfirm])
}

// TestQuery_InitUnexpired 未过期 INIT 返回 INIT（含七字段与重算 token）。
func TestQuery_InitUnexpired(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Query(t.Context(), nil, &rec.PaymentNo)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
	assertSevenFields(t, resp, rec)
}
