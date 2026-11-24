package order

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLockRedis leader 锁 Lua 桩（内存模拟 SETNX / 校验续约 / 校验释放）。
type fakeLockRedis struct {
	mu          sync.Mutex
	holder      string
	failAcquire bool
	failRenew   bool
	acquires    int
	renews      int
	releases    int
}

func (f *fakeLockRedis) SetNX(_ context.Context, key string, value any, _ time.Duration) *redis.BoolCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acquires++
	if f.failAcquire {
		return redis.NewBoolResult(false, errors.New("redis down"))
	}
	if f.holder != "" {
		return redis.NewBoolResult(false, nil)
	}
	f.holder = value.(string)
	return redis.NewBoolResult(true, nil)
}

func (f *fakeLockRedis) Eval(_ context.Context, script string, _ []string, args ...any) *redis.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance, _ := args[0].(string)
	if script == leaderRenewLua {
		f.renews++
		if f.failRenew || f.holder != instance {
			return redis.NewCmdResult(int64(0), nil)
		}
		return redis.NewCmdResult(int64(1), nil)
	}
	// release
	f.releases++
	if f.holder == instance {
		f.holder = ""
		return redis.NewCmdResult(int64(1), nil)
	}
	return redis.NewCmdResult(int64(0), nil)
}

func leaderDeps(t *testing.T) (Deps, *fakeStore, *fakeMetrics) {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	log := &callLog{}
	fs := &fakeStore{log: log}
	m := newFakeMetrics()
	d := Deps{
		Store: fs, Tx: fakeTx(t, log), Clock: fakeClock{t: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)},
		Metrics: m, QuoteWindow: 72 * time.Hour,
		Contracts: &fakeContracts{log: log}, Payments: &fakePayments{log: log}, Coupons: &fakeCoupons{log: log},
	}
	return d, fs, m
}

// TestLeader_RunOnce — 抢锁失败 / 故障本轮跳过禁止无锁执行；持锁跑任务；
// 续约失败失锁。
func TestLeader_RunOnce(t *testing.T) {
	t.Run("他副本持锁 → 跳过不执行", func(t *testing.T) {
		d, fs, _ := leaderDeps(t)
		lr := &fakeLockRedis{holder: "other"}
		sagaCalls := 0
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			sagaCalls++
			return nil, nil
		}
		w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
		require.NoError(t, w.RunOnce(context.Background()))
		assert.Zero(t, sagaCalls, "无锁不得执行")
	})
	t.Run("抢锁故障 → 计 lock_acquire 指标", func(t *testing.T) {
		d, fs, m := leaderDeps(t)
		lr := &fakeLockRedis{failAcquire: true}
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) { return nil, nil }
		w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
		require.NoError(t, w.RunOnce(context.Background()))
		assert.Equal(t, 1, m.get("redis_failed:lock_acquire"))
	})
	t.Run("持锁 → 执行任务；续约失败 → 失锁跳过", func(t *testing.T) {
		d, fs, m := leaderDeps(t)
		lr := &fakeLockRedis{}
		sagaCalls := 0
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			sagaCalls++
			return nil, nil
		}
		w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
		require.NoError(t, w.RunOnce(context.Background()))
		assert.Equal(t, 1, sagaCalls)
		lr.failRenew = true
		require.NoError(t, w.RunOnce(context.Background()))
		assert.Equal(t, 1, sagaCalls, "失锁后不得执行")
		assert.False(t, w.isLeader())
		_ = m
	})
}

// TestLeader_StuckGauge — EV8：四态 Gauge 逐轮 Set（无匹配回落 0）；
// PENDING 自动取消复用 OR7；IN_PROGRESS 留待下轮。
func TestLeader_StuckGauge(t *testing.T) {
	d, fs, m := leaderDeps(t)
	lr := &fakeLockRedis{}
	fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) { return nil, nil }
	rows := []model.StuckOrder{
		{OrderID: "o1", OrderNo: "ORD-1", Status: model.StatusPending, CreatedAt: time.Now().Add(-72 * time.Hour), StuckSince: time.Now().Add(-72 * time.Hour)},
		{OrderID: "o2", OrderNo: "ORD-2", Status: model.StatusSourcing, StuckSince: time.Now().Add(-100 * time.Hour)},
	}
	fs.listStuck = func(_ context.Context, qw time.Duration) ([]model.StuckOrder, error) {
		assert.Equal(t, 72*time.Hour, qw)
		return rows, nil
	}
	o := pendingOrder()
	o.Status = model.StatusPending
	fs.getOrder = func(_ context.Context, _ string) (*model.Order, error) { return o, nil }
	fs.getOrderTx = func(_ context.Context, _ *sql.Tx, _ string, _ bool) (*model.Order, error) { return o, nil }
	var events []string
	d.InsertEvent = func(_ context.Context, _ *sql.Tx, _, pt string, _ any) error {
		events = append(events, pt)
		return nil
	}
	fs.declareCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int, _ model.SagaAction) (bool, error) {
		cr := o.CreatedAt.Add(time.Minute)
		o.CancelRequestedAt = &cr
		return true, nil
	}
	fs.finalizeCancel = func(_ context.Context, _ *sql.Tx, _ string, _ int) (bool, error) {
		o.Status = model.StatusCancelled
		return true, nil
	}
	w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
	require.NoError(t, w.RunOnce(context.Background()))
	assert.Equal(t, 1, m.get("stuck:PENDING"))
	assert.Equal(t, 1, m.get("stuck:SOURCING"))
	assert.Equal(t, 0, m.get("stuck:SOURCING_REVIEW"), "无匹配置 0")
	assert.Equal(t, 0, m.get("stuck:SHIPPED"))
	assert.Contains(t, events, "OrderCancelledNotified", "PENDING 自动取消")
	// 第二轮无匹配 → Gauge 回落 0。
	rows = nil
	o.Status = model.StatusCancelled
	require.NoError(t, w.RunOnce(context.Background()))
	assert.Equal(t, 0, m.get("stuck:PENDING"), "Gauge 回落")
}

// TestLeader_StartSynctest — synctest 假时钟驱动 1s/60s/10s 节奏（GC28）：
// 1s due Saga、60s 卡单 + 媒体、10s 续约；关停 Lua 校验释放。
func TestLeader_StartSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, fs, _ := leaderDeps(t)
		lr := &fakeLockRedis{}
		var sagaCalls, stuckCalls atomic.Int64
		fs.listDueSaga = func(_ context.Context) ([]model.SagaCompensation, error) {
			sagaCalls.Add(1)
			return nil, nil
		}
		fs.listStuck = func(_ context.Context, _ time.Duration) ([]model.StuckOrder, error) {
			stuckCalls.Add(1)
			return nil, nil
		}
		w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
		stop := w.Start(context.Background())
		synctest.Wait()
		assert.True(t, w.isLeader(), "启动即争锁")
		// bubble 内假时钟 Sleep 推进 ~61s：1s ticker ~60 次 saga、60s 卡单 1 次、10s 续约 ~6 次。
		time.Sleep(61 * time.Second)
		synctest.Wait()
		assert.GreaterOrEqual(t, sagaCalls.Load(), int64(55), "1s due Saga")
		assert.GreaterOrEqual(t, stuckCalls.Load(), int64(1), "60s 卡单扫描")
		lr.mu.Lock()
		renews := lr.renews
		lr.mu.Unlock()
		assert.GreaterOrEqual(t, renews, 5, "10s 续约")
		stop()
		assert.Equal(t, 1, lr.releases, "关停释放锁")
		assert.Empty(t, lr.holder, "Lua 校验 value 后删除")
	})
}

// TestLeader_TaskDoesNotBlockHeartbeat — 慢 Saga 与 10s 续约并发执行；失锁必须取消在途任务。
func TestLeader_TaskDoesNotBlockHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, fs, _ := leaderDeps(t)
		lr := &fakeLockRedis{}
		started := make(chan struct{})
		cancelled := make(chan struct{})
		var once, cancelOnce sync.Once
		fs.listDueSaga = func(ctx context.Context) ([]model.SagaCompensation, error) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			cancelOnce.Do(func() { close(cancelled) })
			return nil, ctx.Err()
		}
		w := NewLeaderWorker(d, lr, "me", NewSagaService(d, &fakeReentry{}, NewPaymentCoordinator(d)), NewMediaService(d, nil))
		stop := w.Start(context.Background())
		time.Sleep(time.Second)
		synctest.Wait()
		<-started
		time.Sleep(11 * time.Second)
		synctest.Wait()
		lr.mu.Lock()
		renews := lr.renews
		lr.failRenew = true
		lr.mu.Unlock()
		assert.GreaterOrEqual(t, renews, 1, "慢任务期间仍须续约")
		time.Sleep(10 * time.Second)
		synctest.Wait()
		<-cancelled
		assert.False(t, w.isLeader(), "失锁后须等在途任务退出")
		stop()
		assert.Empty(t, lr.holder)
	})
}
