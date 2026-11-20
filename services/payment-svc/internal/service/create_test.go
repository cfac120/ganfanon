package service

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// createReq 是便捷构造 CreateInput 的测试辅助。
func createReq(bizNo string, seq uint32) CreateInput {
	return CreateInput{
		BizNo: bizNo, OrderID: "o1", Amount: "100.00", CurrencyCode: "USD",
		PaymentType: model.PaymentTypeDeposit, PaymentMethod: model.PaymentMethodAlipay,
		TimeoutMinutes: 30, Seq: seq,
	}
}

// mustDecide 强制成功 / 失败决策器。
func mustDecide(ok bool) DecisionFunc {
	return func() (bool, error) { return ok, nil }
}

// assertReplay 断言响应各字段 = 原行取值。
func assertReplay(t *testing.T, resp *paymentv1.CreatePaymentResponse, rec *model.Transaction, reopenRejected bool) {
	t.Helper()
	assert.Equal(t, rec.PaymentNo, resp.PaymentNo)
	assert.Equal(t, rec.BizNo, resp.BizNo)
	assert.Equal(t, rec.Seq, resp.Seq)
	assert.Equal(t, statusEnumOf(rec.Status), resp.Status)
	assert.Equal(t, reopenRejected, resp.ReopenRejected)
	assert.True(t, timestamppb.New(rec.ExpireAt).AsTime().Equal(resp.ExpireAt.AsTime()), "expire_at 应为原行取值")
}

// seedTx 向 fakeStore 播种一行。
func seedTx(st *fakeStore, bizNo string, seq uint32, status string, expireAt time.Time) *model.Transaction {
	rec := &model.Transaction{
		BizNo: bizNo, Seq: seq, PaymentNo: "PAY20261104000000000" + string(rune('0'+seq)),
		OrderID: "o1", Amount: "100.00", CurrencyCode: "USD",
		PaymentType: model.PaymentTypeDeposit, PaymentMethod: model.PaymentMethodAlipay,
		Status: status, ExpireAt: expireAt, CreatedAt: testNow().Add(-time.Hour),
	}
	st.put(rec)
	return rec
}

// assertAudit 断言审计条目存在且 user_id 固定为 "-"（L26 服务间动作）。
func assertAudit(t *testing.T, recorded *observer.ObservedLogs, action, result string) {
	t.Helper()
	for _, e := range recorded.All() {
		if e.ContextMap()["action"] == action && e.ContextMap()["result"] == result {
			assert.Equal(t, "-", e.ContextMap()["user_id"])
			return
		}
	}
	assert.Failf(t, "缺少审计", "action=%s result=%s", action, result)
}

func statusEnumOf(s string) paymentv1.TransactionStatus {
	switch s {
	case model.StatusInit:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT
	case model.StatusSuccess:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS
	case model.StatusFailed:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED
	case model.StatusClosed:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED
	case model.StatusRefunded:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED
	default:
		return paymentv1.TransactionStatus_TRANSACTION_STATUS_UNSPECIFIED
	}
}

// TestCreate_NormalizeTimeout — timeout_minutes 缺省归一 30（PAY2）；
// time.Duration 溢出与最终时刻越过 MySQL DATETIME(3) / protobuf Timestamp 上界
// （9999-12-31 23:59:59.999 UTC）→ InvalidArgument，不得落库。
func TestCreate_NormalizeTimeout(t *testing.T) {
	base := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)

	got, err := normalizeTimeout(base, 0)
	require.NoError(t, err)
	assert.True(t, got.Equal(base.Add(30*time.Minute)), "0 应归一为 30 分钟")

	got, err = normalizeTimeout(base, 5)
	require.NoError(t, err)
	assert.True(t, got.Equal(base.Add(5*time.Minute)))

	// Duration 溢出
	_, err = normalizeTimeout(base, math.MaxUint32)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// DATETIME(3) / Timestamp 上界
	nearMax := time.Date(9999, 12, 31, 23, 59, 0, 0, time.UTC)
	_, err = normalizeTimeout(nearMax, 1)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// now 恰为上界时，0→30min 的缺省归一同样越界 → InvalidArgument
	atMax := time.Date(9999, 12, 31, 23, 59, 59, 999000000, time.UTC)
	_, err = normalizeTimeout(atMax, 0)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

// --- CreatePayment 行为矩阵（PAY2 / PAY5 / PAY17）---

// TestCreate_FirstSuccess 首单受理：INIT 落库、expire_at=now+timeout、token 与库内回读值一致、
// CREATE 占位释放、无事件（INIT 非终态）、审计 create_payment success。
func TestCreate_FirstSuccess(t *testing.T) {

	st := newFakeStore()
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)
	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
	assert.False(t, resp.ReopenRejected)
	assert.Equal(t, "o1-DEPOSIT-1", resp.BizNo)
	assert.Equal(t, uint32(1), resp.Seq)
	assert.Len(t, resp.PayToken, 64)

	rec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.Equal(t, model.StatusInit, rec.Status)
	assert.Equal(t, "100.00", rec.Amount)
	assert.True(t, rec.ExpireAt.Equal(testNow().Add(30*time.Minute)))

	recomputed, err := derivePayToken(rec, testHMACKey)
	require.NoError(t, err)
	assert.Equal(t, recomputed, resp.PayToken, "token 必须按库内回读值计算（PAY2）")
	assert.True(t, timestamppb.New(rec.ExpireAt).AsTime().Equal(resp.ExpireAt.AsTime()))

	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CREATE", "非终态结果须释放占位（PAY5 ④）")
	assert.Empty(t, pub.events, "INIT 非终态不发事件")
	assertAudit(t, recorded, "create_payment", "success")
}

// TestCreate_Replay 同 biz_no 重放：任意五态均返回原行、不派生新单、reopen_rejected=false（PAY2 限定）。
// 原行为终态时写 CREATE 终态缓存；INIT / FAILED 释放占位。审计 idem_replay_hit。
func TestCreate_Replay(t *testing.T) {
	for _, statusName := range []string{model.StatusInit, model.StatusSuccess, model.StatusFailed, model.StatusClosed, model.StatusRefunded} {
		t.Run("原行状态_"+statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedTx(st, "o1-DEPOSIT-1", 1, statusName, testNow().Add(5*time.Minute))
			idem := newFakeIdem()
			pub := &fakePublisher{}
			s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
			require.NoError(t, err)
			assertReplay(t, resp, rec, false)

			n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
			require.NoError(t, err)
			assert.Equal(t, 1, n, "重放不得派生新单")
			assert.Empty(t, pub.events)
			assertAudit(t, recorded, "idem_replay_hit", "success")

			switch statusName {
			case model.StatusInit, model.StatusFailed:
				assert.Contains(t, idem.released, "o1-DEPOSIT-1|CREATE", "非终态原行须释放占位")
			default:
				_, ok := idem.complete["o1-DEPOSIT-1|CREATE"]
				assert.True(t, ok, "终态原行应写 CREATE 终态缓存（PAY5 ④）")
			}
		})
	}
}

// TestCreate_Reopen 重开准入（新 biz_no）：INIT（未过期）/ SUCCESS → 不新建、返原单 + reopen_rejected=true；
// FAILED / CLOSED / REFUNDED → 落新单（seq = max+1）。
func TestCreate_Reopen(t *testing.T) {
	for _, statusName := range []string{model.StatusInit, model.StatusSuccess} {
		t.Run("活动单拒绝_"+statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedTx(st, "o1-DEPOSIT-1", 1, statusName, testNow().Add(5*time.Minute))
			idem := newFakeIdem()
			s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
			require.NoError(t, err)
			assertReplay(t, resp, rec, true)

			n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
			require.NoError(t, err)
			assert.Equal(t, 1, n, "活动单存在时不得新建")
			assertAudit(t, recorded, "create_payment", "rejected")
		})
	}
	for _, statusName := range []string{model.StatusFailed, model.StatusClosed, model.StatusRefunded} {
		t.Run("落新单_"+statusName, func(t *testing.T) {
			st := newFakeStore()
			seedTx(st, "o1-DEPOSIT-1", 1, statusName, testNow().Add(-time.Minute))
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

			resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
			require.NoError(t, err)
			assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
			assert.False(t, resp.ReopenRejected)

			rec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-2")
			require.NoError(t, err)
			require.NotNil(t, rec, "应落新单")
			assert.Equal(t, uint32(2), rec.Seq)
		})
	}
}

// TestCreate_ReopenActiveWithStaleSeq 重开准入不以「本次 seq = 最大 seq + 1」为前置（PAY17 / SC100）：
// 既有单为活动态（未过期 INIT / SUCCESS）而调用方台账跳号时，仍须返回原单 +
// reopen_rejected=true（order-svc 据此调和 O1 台账），不得被连续性检查拦成 InvalidArgument；
// 既有单为非活动态时连续性要求依旧生效。
func TestCreate_ReopenActiveWithStaleSeq(t *testing.T) {
	for _, statusName := range []string{model.StatusInit, model.StatusSuccess} {
		t.Run("活动单跳号_回原单_"+statusName, func(t *testing.T) {
			st := newFakeStore()
			rec := seedTx(st, "o1-DEPOSIT-2", 2, statusName, testNow().Add(5*time.Minute))
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
			recorded := testutil.ObserverLogger(t)

			resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-4", 4))
			require.NoError(t, err)
			assertReplay(t, resp, rec, true)

			n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
			require.NoError(t, err)
			assert.Equal(t, 1, n, "跳号也不得派生新单")
			assertAudit(t, recorded, "create_payment", "rejected")
		})
	}
	t.Run("既有单非活动态_跳号仍 InvalidArgument", func(t *testing.T) {
		st := newFakeStore()
		seedTx(st, "o1-DEPOSIT-2", 2, model.StatusClosed, testNow().Add(-time.Minute))
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-4", 4))
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

// TestCreate_Conflict seq 连续性与累计上限（PAY17）：
// 首单必须 1、后续 = max+1（跳号 → InvalidArgument）；5 张上限 → FailedPrecondition + 指标 + 审计；
// 组合 UNIQUE 冲突 → Aborted（不得返回另一 biz_no 的单）。
func TestCreate_Conflict(t *testing.T) {
	t.Run("seq 跳号", func(t *testing.T) {
		st := newFakeStore()
		seedTx(st, "o1-DEPOSIT-1", 1, model.StatusFailed, testNow().Add(-time.Minute))
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-3", 3))
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
	t.Run("首单 seq 必须 1", func(t *testing.T) {
		st := newFakeStore()
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
	t.Run("5 张上限", func(t *testing.T) {
		st := newFakeStore()
		for i := uint32(1); i <= 5; i++ {
			seedTx(st, "o1-DEPOSIT-"+string(rune('0'+i)), i, model.StatusClosed, testNow().Add(-time.Minute))
		}
		m := newFakeMetrics()
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, m, mustDecide(true))
		recorded := testutil.ObserverLogger(t)

		_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-6", 6))
		require.Error(t, err)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Equal(t, 1, m.reopenExhausted[model.PaymentTypeDeposit], "仅累计上限递增 reopen 指标")
		assertAudit(t, recorded, "reopen_exhausted", "quota_exceeded")
	})
	t.Run("组合 UNIQUE 冲突 → Aborted", func(t *testing.T) {
		st := newFakeStore()
		st.insertTxnErr = store.ErrDuplicateSeq
		s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

		_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
		require.Error(t, err)
		assert.Equal(t, codes.Aborted, status.Code(err), "组合 seq 冲突不得视为创建成功（PAY17）")
	})
}

// TestCreate_InFlight 同 biz_no 并发 Create：占位被他人持有 → Aborted，不查历史、不落新单、
// 不释放他人占位（PAY5 ①）。
func TestCreate_InFlight(t *testing.T) {
	st := newFakeStore()
	idem := newFakeIdem()
	idem.results["o1-DEPOSIT-1|CREATE"] = AcquireResult{State: AcquireInFlight}
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err))

	n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, idem.released, "落败方不得释放他人占位")
}

// TestCreate_ExpiredInit 最新单为过期 INIT：先惰性关单（CAS + payment.closed 一次 + 关单审计）
// 再落新单（PAY17 补登口径 / PAY14）。
func TestCreate_ExpiredInit(t *testing.T) {
	st := newFakeStore()
	seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
	pub := &fakePublisher{}
	s := newTestService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)

	old, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	assert.Equal(t, model.StatusClosed, old.Status, "过期 INIT 应被惰性关单")
	require.Len(t, pub.events, 1)
	assert.Equal(t, EventTypeClosed, pub.events[0].EventType)
	assert.Equal(t, "o1", pub.events[0].Key)
	assertAudit(t, recorded, "close_payment", "success")
}

// TestCreate_ReplayExpiredInitNoSideEffect 同 biz_no 重放过期 INIT：PAY5 ② 要求原样返回
// 该行当前取值，惰性关单只属「biz_no 未出现过」的重开准入路径，重放不得带写副作用。
func TestCreate_ReplayExpiredInitNoSideEffect(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
	idem := newFakeIdem()
	pub := &fakePublisher{}
	s := newTestService(t, st, idem, pub, newFakeMetrics(), mustDecide(true))

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assertReplay(t, resp, rec, false)
	after, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	assert.Equal(t, model.StatusInit, after.Status, "重放不得把 INIT 改为 CLOSED")
	assert.Empty(t, pub.events, "重放不得发布 payment.closed")

	n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "重放不得派生新单")
}

// TestCreate_ConcurrentSeqConflict 并发组合唯一冲突：不同 biz_no 同 seq → Aborted，
// 不得置 reopen_rejected=true 返回另一 biz_no 的支付单（PAY17）。
func TestCreate_ConcurrentSeqConflict(t *testing.T) {
	st := newFakeStore()
	seedTx(st, "o1-DEPOSIT-1", 2, model.StatusInit, testNow().Add(5*time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err), "并发组合冲突必须 Aborted（PAY17）")

	n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "不得派生新单")
}

// TestCreate_ConcurrentTxConflict 事务被 InnoDB 回滚（1213 死锁 / 1205 锁等待超时）也是
// PAY17 并发组合冲突的落败形态：一律 Aborted，不得笼统映射 Unavailable（后者会让
// 永不重试的 CreatePayment 直接失败，order-svc 无法重读台账重新决策）。
func TestCreate_ConcurrentTxConflict(t *testing.T) {
	for _, num := range []uint16{1213, 1205} {
		t.Run(fmt.Sprintf("mysql_%d", num), func(t *testing.T) {
			st := newFakeStore()
			st.txErr = fmt.Errorf("payment: find latest transaction for update: %w",
				&mysql.MySQLError{Number: num, Message: "Deadlock found when trying to get lock"})
			s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

			_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
			require.Error(t, err)
			assert.Equal(t, codes.Aborted, status.Code(err))
		})
	}
}

// TestCreate_ReplayTerminalReleaseFailure 终态原行重放：终态缓存已覆盖占位时不再
// 执行 Release；即便 Release 通道故障也不得把已成功响应改成 Unavailable（PAY5 ④）。
func TestCreate_ReplayTerminalReleaseFailure(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusSuccess, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	idem.releaseErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assertReplay(t, resp, rec, false)
	assert.Empty(t, idem.released, "终态缓存覆盖占位后不得再 Release")
	assert.Zero(t, m.redisWriteFailed[opCreate], "不得因多余 Release 误增指标")
}

// TestCreate_ExpiredInitConfirmInFlight 过期 INIT 但 CONFIRM 占位 PENDING → Aborted：
// 不关单、不落新单（PAY17 在飞分支）。
func TestCreate_ExpiredInitConfirmInFlight(t *testing.T) {
	st := newFakeStore()
	seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(-time.Minute))
	idem := newFakeIdem()
	idem.pending["o1-DEPOSIT-1|CONFIRM"] = true
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err))

	old, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	assert.Equal(t, model.StatusInit, old.Status, "在飞时不得关单")
	newRec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-2")
	require.NoError(t, err)
	assert.Nil(t, newRec, "在飞时不得落新单")
}

// TestCreate_PaymentNoCollision payment_no 随机碰撞且本次 biz_no 无记录 → 重新生成（PAY5 ③）。
func TestCreate_PaymentNoCollision(t *testing.T) {
	st := newFakeStore()
	st.insertTxnErr = store.ErrDuplicatePaymentNo
	st.insertTxnErrOnce = true
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
	rec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-1")
	require.NoError(t, err)
	require.NotNil(t, rec)
}

// TestCreate_RedisFailure Acquire 报错 → Unavailable + redis_write_failed_total{CREATE}，
// 不得跳过占位继续执行（PAY5 末段 fail-closed）。
func TestCreate_RedisFailure(t *testing.T) {
	st := newFakeStore()
	idem := newFakeIdem()
	idem.acquireErr = errBoom
	m := newFakeMetrics()
	s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

	_, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Equal(t, 1, m.redisWriteFailed[opCreate])
	n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
	require.NoError(t, err)
	assert.Zero(t, n, "Redis 故障不得跳过占位落库")
}

// TestCreate_TerminalCacheHit 占位已是终态 → 按 PAY5 ② 查历史返回原行，不重复写缓存。
func TestCreate_TerminalCacheHit(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusClosed, testNow().Add(-time.Minute))
	idem := newFakeIdem()
	idem.results["o1-DEPOSIT-1|CREATE"] = AcquireResult{State: AcquireTerminal, Terminal: model.StatusClosed}
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assertReplay(t, resp, rec, false)
	assert.Empty(t, idem.complete, "终态缓存已存在，不得重复写")
	assert.Empty(t, idem.released)
}
