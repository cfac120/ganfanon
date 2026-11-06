package service

import (
	"math"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// newTestRedis 起 miniredis 并返回客户端（进程内单测，testcontainers 用例归组件⑤）。
func newTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	s := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: s.Addr()})
}

func newTestIdem(t *testing.T) (Idempotency, *redis.Client) {
	t.Helper()
	rdb := newTestRedis(t)
	return NewRedisIdempotency(rdb), rdb
}

// TestIdem_AcquireHeld — 键不存在 → SETNX PENDING:{holder} EX 60 → AcquireHeld（PAY5 ①）。
func TestIdem_AcquireHeld(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()

	res, err := idem.Acquire(ctx, "o1-DEPOSIT-1", opCreate, "h1")
	require.NoError(t, err)
	assert.Equal(t, AcquireHeld, res.State)
	assert.Equal(t, "h1", res.HolderID)

	val, err := rdb.Get(ctx, "pay:idem:o1-DEPOSIT-1:CREATE").Result()
	require.NoError(t, err)
	assert.Equal(t, "PENDING:h1", val)
	ttl := rdb.TTL(ctx, "pay:idem:o1-DEPOSIT-1:CREATE").Val()
	assert.InDelta(t, 60*time.Second, ttl, float64(5*time.Second))
}

// TestIdem_AcquireInFlight — 值以 PENDING: 开头（他请求在飞）→ AcquireInFlight，不得改写或删除。
func TestIdem_AcquireInFlight(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM", "PENDING:other", 60*time.Second).Err())

	res, err := idem.Acquire(ctx, "o1-DEPOSIT-1", opConfirm, "h1")
	require.NoError(t, err)
	assert.Equal(t, AcquireInFlight, res.State)

	val, err := rdb.Get(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM").Result()
	require.NoError(t, err)
	assert.Equal(t, "PENDING:other", val, "他人占位不得被改写")
}

// TestIdem_AcquireTerminal — 值为终态名（SUCCESS / CLOSED / REFUNDED）→ AcquireTerminal（PAY5 ①）。
func TestIdem_AcquireTerminal(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()
	for _, terminal := range []string{model.StatusSuccess, model.StatusClosed, model.StatusRefunded} {
		require.NoError(t, rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:REFUND", terminal, 24*time.Hour).Err())
		res, err := idem.Acquire(ctx, "o1-DEPOSIT-1", opRefund, "h1")
		require.NoError(t, err)
		assert.Equal(t, AcquireTerminal, res.State)
		assert.Equal(t, terminal, res.Terminal)
	}
}

// TestIdem_Pending — 前缀判定：PENDING:* → true；终态 / 不存在 → false（PAY11 ⑤ / PAY12）。
func TestIdem_Pending(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()

	got, err := idem.Pending(ctx, "o1-DEPOSIT-1", opConfirm)
	require.NoError(t, err)
	assert.False(t, got, "键不存在不是错误也不是在飞")

	require.NoError(t, rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM", "PENDING:x", 60*time.Second).Err())
	got, err = idem.Pending(ctx, "o1-DEPOSIT-1", opConfirm)
	require.NoError(t, err)
	assert.True(t, got)

	require.NoError(t, rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM", model.StatusSuccess, 24*time.Hour).Err())
	got, err = idem.Pending(ctx, "o1-DEPOSIT-1", opConfirm)
	require.NoError(t, err)
	assert.False(t, got, "终态缓存不是 PENDING")
}

// TestIdem_Complete — 终态写入 EX 24h（PAY5 ④，仅作加速）。
func TestIdem_Complete(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()

	require.NoError(t, idem.Complete(ctx, "o1-DEPOSIT-1", opConfirm, model.StatusSuccess))
	val, err := rdb.Get(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM").Result()
	require.NoError(t, err)
	assert.Equal(t, model.StatusSuccess, val)
	ttl := rdb.TTL(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM").Val()
	assert.InDelta(t, 24*time.Hour, ttl, float64(5*time.Second))
}

// TestIdem_Release — Lua compare-and-del：holder 匹配才删；不匹配保留（禁裸 DEL，GC17 / PAY5 ④）。
func TestIdem_Release(t *testing.T) {
	idem, rdb := newTestIdem(t)
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:CREATE", "PENDING:h1", 60*time.Second).Err())

	require.NoError(t, idem.Release(ctx, "o1-DEPOSIT-1", opCreate, "h2"))
	exists, err := rdb.Exists(ctx, "pay:idem:o1-DEPOSIT-1:CREATE").Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), exists, "holder 不匹配不得删除")

	require.NoError(t, idem.Release(ctx, "o1-DEPOSIT-1", opCreate, "h1"))
	exists, err = rdb.Exists(ctx, "pay:idem:o1-DEPOSIT-1:CREATE").Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), exists, "holder 匹配应删除")
}

// newClockService 为时钟跨越过期的回归测试注入可变时钟；其余依赖与常规单测一致。
func newClockService(t *testing.T, st *fakeStore, idem Idempotency, pub EventPublisher, m Metrics, decide DecisionFunc, clock func() time.Time) *Service {
	t.Helper()
	testutil.ObserverLogger(t)
	svc, err := NewService(Deps{
		Store: st, Idem: idem, Publisher: pub, Metrics: m,
		HMACKey: testHMACKey, Decide: decide, Now: clock, Tx: runInMemoryTx,
	})
	require.NoError(t, err)
	return svc
}

// TestReleaseFailureOverridesBusinessError 锁定 PAY5 末段：占位释放失败与业务拒判
// 同时出现时，最终仍须返 Unavailable，不得保留 InvalidArgument / FailedPrecondition。
func TestReleaseFailureOverridesBusinessError(t *testing.T) {
	t.Run("CREATE", func(t *testing.T) {
		st := newFakeStore()
		idem := newFakeIdem()
		idem.releaseErr = errBoom
		m := newFakeMetrics()
		s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))
		req := createReq("o1-DEPOSIT-1", 1)
		req.TimeoutMinutes = math.MaxUint32

		_, err := s.Create(t.Context(), req)
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.Equal(t, 1, m.redisWriteFailed[opCreate])
	})
	t.Run("CONFIRM", func(t *testing.T) {
		st := newFakeStore()
		rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
		idem := newFakeIdem()
		idem.releaseErr = errBoom
		m := newFakeMetrics()
		s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

		_, err := s.Confirm(t.Context(), rec.PaymentNo, "deadbeef")
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.Equal(t, 1, m.redisWriteFailed[opConfirm])
	})
	t.Run("REFUND", func(t *testing.T) {
		st := newFakeStore()
		seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
		idem := newFakeIdem()
		idem.releaseErr = errBoom
		m := newFakeMetrics()
		s := newTestService(t, st, idem, &fakePublisher{}, m, mustDecide(true))

		_, err := s.Refund(t.Context(), RefundInput{RefundNo: "o1-DEPOSIT-1-REFUND-CANCEL", BizNo: "o1-DEPOSIT-1"})
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err))
		assert.Equal(t, 1, m.redisWriteFailed[opRefund])
	})
}

// TestCreate_ReplayIgnoresInvalidTimeout 锁定 PAY5 ②：同 biz_no 命中任何既有状态时，
// 重放不得受本次新入参 timeout_minutes 的归一化规则影响。
func TestCreate_ReplayIgnoresInvalidTimeout(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	idem := newFakeIdem()
	s := newTestService(t, st, idem, &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)
	req := createReq("o1-DEPOSIT-1", 1)
	req.TimeoutMinutes = math.MaxUint32

	resp, err := s.Create(t.Context(), req)
	require.NoError(t, err)
	assertReplay(t, resp, rec, false)
	n, err := st.CountByOrderTypeTx(t.Context(), nil, "o1", model.PaymentTypeDeposit)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "重放不得派生新单")
	assert.Contains(t, idem.released, "o1-DEPOSIT-1|CREATE")
	assertAudit(t, recorded, "idem_replay_hit", "success")
}

// TestCreate_ExpiryBoundaryRaceKeepsConsistentDecision 锁定 PAY17：外层与事务内
// 时钟跨越 expire_at 时，不得留下「旧单仍 INIT、却已插入新单」的中间态。
func TestCreate_ExpiryBoundaryRaceKeepsConsistentDecision(t *testing.T) {
	st := newFakeStore()
	base := testNow()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, base.Add(time.Nanosecond))
	pub := &fakePublisher{}
	clockCalls := 0
	s := newClockService(t, st, newFakeIdem(), pub, newFakeMetrics(), mustDecide(true), func() time.Time {
		clockCalls++
		if clockCalls >= 3 {
			return base.Add(2 * time.Nanosecond)
		}
		return base
	})

	resp, err := s.Create(t.Context(), createReq("o1-DEPOSIT-2", 2))
	require.NoError(t, err)
	assertReplay(t, resp, rec, true)
	assert.Equal(t, model.StatusInit, mustTx(t, st, rec.PaymentNo).Status, "不得留下未关单的旧 INIT")
	newRec, err := st.FindByBizNo(t.Context(), "o1-DEPOSIT-2")
	require.NoError(t, err)
	assert.Nil(t, newRec, "时钟判定不一致时不得落新单")
	assert.Empty(t, pub.events)
}

// TestConfirm_SuccessReplayAudit 锁定 PAY14：SUCCESS 幂等重放须写 idem_replay_hit。
func TestConfirm_SuccessReplayAudit(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusSuccess, testNow().Add(-time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assertAudit(t, recorded, "idem_replay_hit", "success")
}

// TestConfirm_CASRaceSuccessReplayAudit 覆盖 CAS 落败后回读 SUCCESS 的同款审计路径。
func TestConfirm_CASRaceSuccessReplayAudit(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusInit, testNow().Add(5*time.Minute))
	st.casFail = true
	st.byNo[rec.PaymentNo].Status = model.StatusSuccess
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Confirm(t.Context(), rec.PaymentNo, payTokenOf(t, rec))
	require.NoError(t, err)
	assertAudit(t, recorded, "idem_replay_hit", "success")
}

// TestClose_IdempotentReplayAudit 锁定 PAY14：回读到 CLOSED 的幂等关单须留审计。
func TestClose_IdempotentReplayAudit(t *testing.T) {
	st := newFakeStore()
	rec := seedTx(st, "o1-DEPOSIT-1", 1, model.StatusClosed, testNow().Add(-time.Minute))
	s := newTestService(t, st, newFakeIdem(), &fakePublisher{}, newFakeMetrics(), mustDecide(true))
	recorded := testutil.ObserverLogger(t)

	_, err := s.Close(t.Context(), rec.PaymentNo)
	require.NoError(t, err)
	assertAudit(t, recorded, "idem_replay_hit", "success")
}
