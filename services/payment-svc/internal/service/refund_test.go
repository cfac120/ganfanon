package service

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// seedSuccessTx 播种 SUCCESS 原单（退款前置）。
func seedSuccessTx(st *fakeStore, bizNo string) *model.Transaction {
	return seedTx(st, bizNo, 1, model.StatusSuccess, testNow().Add(5*time.Minute))
}

// TestRefund_OriginalMissing biz_no 无对应原支付单 → NotFound（PAY7）。
func TestRefund_OriginalMissing(t *testing.T) {
	st := newFakeStore()
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestRefund_NotSuccess 原单存在但非 SUCCESS 且无既有退款行 → FailedPrecondition（PAY16 非法迁移）。
func TestRefund_NotSuccess(t *testing.T) {
	for _, statusName := range []string{model.StatusInit, model.StatusFailed, model.StatusClosed, model.StatusRefunded} {
		t.Run(statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedTx(st, "o1-DEPOSIT-1", 1, statusName, testNow().Add(5*time.Minute))
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
			require.Error(t, err)
			assert.Equal(t, codes.FailedPrecondition, status.Code(err))
			assert.Empty(t, st.refunds, "非法迁移不得写 refunds")
			assert.Equal(t, statusName, st.byNo[rec.PaymentNo].Status, "不得改原支付状态")
			assertAudit(t, recorded, "refund_payment", "rejected")
		})
	}
}

// TestRefund_Success 全额退款：落 refunds（金额 = 原单 SUCCESS 金额）、原单 → REFUNDED、
// payment.refunded 一次（refund_amount = amount 取原单值）、REFUNDED 缓存、审计 success。
func TestRefund_Success(t *testing.T) {
	st := newFakeStore()
	rec := seedSuccessTx(st, "o1-DEPOSIT-1")
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.NoError(t, err)
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)

	assert.Equal(t, model.StatusRefunded, st.byNo[rec.PaymentNo].Status)
	r, err := st.FindRefundByNo(t.Context(), "o1-DEPOSIT-1-REFUND-CANCEL")
	require.NoError(t, err)
	require.NotNil(t, r)
	assert.Equal(t, "100.00", r.Amount)
	assert.NotNil(t, r.IdempotencyKey, "idempotency_key 缺省回填 refund_no")
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", *r.IdempotencyKey)

	require.Len(t, pub.events, 1)
	assert.Equal(t, EventTypeRefunded, pub.events[0].EventType)
	assert.Equal(t, "o1", pub.events[0].Key)
	evt, ok := pub.events[0].Payload.(PaymentEvent)
	require.True(t, ok)
	assert.Equal(t, "100.00", evt.Amount)
	assert.Equal(t, "100.00", evt.RefundAmount, "amount 与 refund_amount 均取原单值（PAY7 / PAY13）")
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", evt.RefundNo)
	assert.NotEmpty(t, evt.EventID)

	assert.Equal(t, model.StatusRefunded, idem.complete["o1-DEPOSIT-1|REFUND"])
	assert.NotContains(t, idem.released, "o1-DEPOSIT-1|REFUND")
	assertAudit(t, recorded, "refund_payment", "success")
}

// TestRefund_AmountMismatch 传入金额与原单 SUCCESS 金额不等 → InvalidArgument，
// 不据传入值执行部分退款（PAY7 唯一登记处）。
func TestRefund_AmountMismatch(t *testing.T) {
	st := newFakeStore()
	rec := seedSuccessTx(st, "o1-DEPOSIT-1")
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
		Amount: &commonv1.Money{Amount: "99.99", CurrencyCode: "USD"}})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Empty(t, st.refunds)
	assert.Equal(t, model.StatusSuccess, st.byNo[rec.PaymentNo].Status)
}

// TestRefund_AmountEquivalent 传入等价金额（"100" == "100.00"）通过（GC26 数值语义）。
func TestRefund_AmountEquivalent(t *testing.T) {
	st := newFakeStore()
	seedSuccessTx(st, "o1-DEPOSIT-1")
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
		Amount: &commonv1.Money{Amount: "100", CurrencyCode: "USD"}})
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
}

// TestRefund_Dedup 两道防线（PAY7 / PAY8）：
// ① 同 refund_no 重放 → 回既有行，不重复写行 / 改状态 / 发事件；
// ② 跨 refund_no 但同 biz_no 已有退款行 → 回既有行的 refund_no 原值（不是本次入参值）。
func TestRefund_Dedup(t *testing.T) {
	t.Run("同 refund_no 重放", func(t *testing.T) {
		st := newFakeStore()
		rec := seedSuccessTx(st, "o1-DEPOSIT-1")
		st.putRefund(&model.Refund{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
			Amount: "100.00", CreatedAt: testNow().Add(-time.Minute)})
		st.byNo[rec.PaymentNo].Status = model.StatusRefunded
		pub := &fakePublisher{}
		s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

		resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
		require.NoError(t, err)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo)
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
		assert.Len(t, st.refunds, 1, "不派生第二笔退款")
		assert.Empty(t, pub.events)
	})
	t.Run("跨 refund_no 第二道防线", func(t *testing.T) {
		st := newFakeStore()
		rec := seedSuccessTx(st, "o1-DEPOSIT-1")
		st.putRefund(&model.Refund{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
			Amount: "100.00", CreatedAt: testNow().Add(-time.Minute)})
		st.byNo[rec.PaymentNo].Status = model.StatusRefunded
		pub := &fakePublisher{}
		s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))

		resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-2", BizNo: "o1-DEPOSIT-1"})
		require.NoError(t, err)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo, "必须回既有行单号，不是本次入参值（PAY7）")
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
		assert.Len(t, st.refunds, 1)
		assert.Empty(t, pub.events)
	})
}

// TestRefund_TxPathReplay 事务内重放分支：tx 外两道防线未命中、事务内 InsertRefund 撞
// refunds.refund_no UNIQUE（并发对手先落库）→ 转读既有行返回既有 refund_no，不写第二行、
// 不改原单状态、不重复发事件（PAY7 第二道防线的事务内回落）。
func TestRefund_TxPathReplay(t *testing.T) {
	st := newFakeStore()
	rec := seedSuccessTx(st, "o1-DEPOSIT-1")
	existing := &model.Refund{
		RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
		Amount: rec.Amount, CreatedAt: testNow(),
	}
	st.insertRefundErr = store.ErrDuplicateRefundNo
	st.beforeInsertRefund = func() { st.putRefund(existing) }
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.NoError(t, err)
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
	assert.Len(t, st.refunds, 1, "不得写第二行")
	assert.Equal(t, model.StatusSuccess, st.byNo[rec.PaymentNo].Status, "重放不得改原单状态")
	assert.Empty(t, pub.events, "重放不得重复发 payment.refunded")
	assertAuditResource(t, recorded, "idem_replay_hit", "success", "payment:"+rec.PaymentNo)
}

// TestRefund_IdempotencyKeyMismatch 显式 idempotency_key 异值原样落库（服务端不改写、不拒绝）+ WARN（PAY7 登记处）。
func TestRefund_IdempotencyKeyMismatch(t *testing.T) {
	st := newFakeStore()
	seedSuccessTx(st, "o1-DEPOSIT-1")
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
		IdempotencyKey: "SOME-OTHER-KEY"})
	require.NoError(t, err)
	r, err := st.FindRefundByNo(t.Context(), "o1-DEPOSIT-1-REFUND-CANCEL")
	require.NoError(t, err)
	require.NotNil(t, r.IdempotencyKey)
	assert.Equal(t, "SOME-OTHER-KEY", *r.IdempotencyKey, "异值原样落库，不得改写为 refund_no")
	assert.Equal(t, 1, recorded.FilterMessage("payment: refund idempotency_key differs from refund_no").Len(), "异值须 WARN 留痕")
}

// TestRefund_ConcurrentInFlight 同 biz_no 并发 REFUND 落败方 → Aborted（PAY5 ①）。
func TestRefund_ConcurrentInFlight(t *testing.T) {
	st := newFakeStore()
	seedSuccessTx(st, "o1-DEPOSIT-1")
	idem := newFakeIdem()
	idem.results["o1-DEPOSIT-1|REFUND"] = AcquireResult{State: AcquireInFlight}
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err))
	assert.Empty(t, st.refunds)
	assert.Empty(t, pub.events)
}

// TestRefund_PublishFailure Kafka 发布失败仍按 DB 成功返回（PAY13），退款已落库。
func TestRefund_PublishFailure(t *testing.T) {
	st := newFakeStore()
	rec := seedSuccessTx(st, "o1-DEPOSIT-1")
	pub := &fakePublisher{err: errBoom}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resp.Status)
	assert.Equal(t, model.StatusRefunded, st.byNo[rec.PaymentNo].Status)
	assert.Equal(t, 1, recorded.FilterMessage("payment: publish refund event failed").Len(),
		"退款事件发布失败须 WARN 留痕（PAY13）")
}

// TestRefund_RedisFailure Acquire 报错 → Unavailable + redis_write_failed_total{REFUND}。
func TestRefund_RedisFailure(t *testing.T) {
	st := newFakeStore()
	seedSuccessTx(st, "o1-DEPOSIT-1")
	idem := newFakeIdem()
	idem.acquireErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, m.redisWriteFailed[opRefund])
	assert.Empty(t, st.refunds)
}

// assertAuditResource 断言指定 action / result 的审计条目 resource 恰为 want（L20 的
// resource:{type}:{id} 口径检查点；assertAudit 只校 action/result/user_id）。
func assertAuditResource(t *testing.T, recorded *observer.ObservedLogs, action, result, want string) {
	t.Helper()
	for _, e := range recorded.All() {
		m := e.ContextMap()
		if m["action"] == action && m["result"] == result {
			assert.Equal(t, want, m["resource"])
			return
		}
	}
	assert.Failf(t, "缺少审计", "action=%s result=%s", action, result)
}

// TestRefund_AuditResource 审计 resource 口径（L20 ②④ / SC101）：原单不存在时无实体
// 可关联 → resource 取固定占位 "-"；第二道防线幂等重放命中 → resource 取原单
// payment_no，不得填退款行的 biz_no（GW5 的 resource 是精确匹配）。
func TestRefund_AuditResource(t *testing.T) {
	t.Run("NotFound → resource=-", func(t *testing.T) {
		st := newFakeStore()
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
		recorded := testutil.ObserverLogger(t)

		_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
		require.Error(t, err)
		assert.Equal(t, codes.NotFound, status.Code(err))
		assertAuditResource(t, recorded, "refund_payment", "rejected", "-")
	})

	t.Run("第二道防线重放 → resource=payment:{原单 payment_no}", func(t *testing.T) {
		st := newFakeStore()
		rec := seedSuccessTx(st, "o1-DEPOSIT-1")
		// 既有退款行取另一个 refund_no（取消类确定性后缀），本次传入数值后缀 → 跨 refund_no
		// 命中同一 biz_no，走幂等跳过分支（PAY7 第二道防线）。
		st.putRefund(&model.Refund{
			RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1",
			Amount: rec.Amount, CreatedAt: testNow(),
		})
		pub := &fakePublisher{}
		s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
		recorded := testutil.ObserverLogger(t)

		resp, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-9", BizNo: "o1-DEPOSIT-1"})
		require.NoError(t, err)
		assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo, "应回既有行 refund_no 原值")
		assert.Equal(t, 1, len(st.refunds), "幂等跳过不得写新行")
		assert.Zero(t, len(pub.events), "幂等跳过不得重复发事件")
		assertAuditResource(t, recorded, "idem_replay_hit", "success", "payment:"+rec.PaymentNo)
	})
}
