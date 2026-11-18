package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/testutil"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// newCron 组装真实 miniredis + mock store 的 Service + Metrics（leader 行为经
// ListDueSourcing 的调用记录观察）；rdb 为真实 client（供 Get/Exists/AddHook 断言）。
func newCron(t *testing.T) (*DeadlineCron, *redis.Client, *miniredis.Miniredis, *mockStore, *Metrics) {
	t.Helper()
	mr := miniredis.RunT(t)
	ms := &mockStore{}
	metrics := NewMetrics()
	svc := New(Deps{Store: ms, Processed: &fakeClaimer{}, Clock: fakeClock{t: testNow}, Metrics: metrics})
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewDeadlineCron(rdb, svc, metrics), rdb, mr, ms, metrics
}

// TestDeadlineCron_RunOnce — 确定性单步：抢锁成功才执行截止循环；他 holder 持有跳过；
// 续约路径保持 leader；锁易主降级为争锁。
func TestDeadlineCron_RunOnce(t *testing.T) {
	t.Run("抢锁成功 → leader 身份执行截止循环", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, rdb, _, ms, _ := newCron(t)

		ms.dueErr = nil
		ms.listDueCalls = 0
		err := c.RunOnce(t.Context())
		require.NoError(t, err)
		require.Equal(t, 1, ms.listDueCalls, "leader 必须执行 RunDeadlineCycle")
		got, err := rdb.Get(t.Context(), cronLeaderLockKey).Result()
		require.NoError(t, err)
		require.NotEmpty(t, got)
		require.Equal(t, c.holder, got)
	})

	t.Run("他 holder 持有 → 跳过且不计失败指标", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, _, mr, ms, metrics := newCron(t)
		require.NoError(t, mr.Set(cronLeaderLockKey, "other-holder"))

		err := c.RunOnce(t.Context())
		require.NoError(t, err)
		require.Zero(t, ms.listDueCalls, "无锁不得执行")
		require.Zero(t, promtest.ToFloat64(metrics.RedisWriteFailed.WithLabelValues(OpLockAcquire)), "他 holder 持有非抢锁失败")
	})

	t.Run("续约路径保持 leader", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, _, _, ms, _ := newCron(t)

		require.NoError(t, c.RunOnce(t.Context()))
		require.NoError(t, c.RunOnce(t.Context()))
		require.Equal(t, 2, ms.listDueCalls, "续约成功后仍是 leader")
	})

	t.Run("锁易主 → 续约 0 → 争锁失败跳过", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, _, mr, ms, _ := newCron(t)

		require.NoError(t, c.RunOnce(t.Context()))
		require.NoError(t, mr.Set(cronLeaderLockKey, "usurper"), "锁被顶替")
		require.NoError(t, c.RunOnce(t.Context()))
		require.Equal(t, 1, ms.listDueCalls, "易主后不得再执行")
	})

	t.Run("Redis 故障：续约失败计 lock_renew", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, _, mr, ms, metrics := newCron(t)

		require.NoError(t, c.RunOnce(t.Context())) // 先成为 leader
		mr.Close()                                 // Redis 故障
		require.NoError(t, c.RunOnce(t.Context()))
		require.Equal(t, 1, ms.listDueCalls, "故障后不得再执行")
		require.Equal(t, 1.0, promtest.ToFloat64(metrics.RedisWriteFailed.WithLabelValues(OpLockRenew)))
	})

	t.Run("抢锁失败（SETNX 故障）计 lock_acquire", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, rdb, _, ms, metrics := newCron(t)

		// 续约路径正常（未持锁 → script 0）后 SETNX 注入故障：
		// lock_acquire 只在争锁失败时递增（GC28 ⑤ 取值域）。
		rdb.AddHook(failSetNXHook{})
		require.NoError(t, c.RunOnce(t.Context()))
		require.Zero(t, ms.listDueCalls)
		require.Equal(t, 1.0, promtest.ToFloat64(metrics.RedisWriteFailed.WithLabelValues(OpLockAcquire)))
		require.Zero(t, promtest.ToFloat64(metrics.RedisWriteFailed.WithLabelValues(OpLockRenew)))
	})
}

// failSetNXHook 让 SETNX 命令失败（抢锁失败路径注入；续约走 Eval 不受影响）。
type failSetNXHook struct{}

func (failSetNXHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (failSetNXHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (failSetNXHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "set" && len(cmd.Args()) >= 2 && string(cmd.Args()[len(cmd.Args())-1].(string)) == "nx" {
			return errors.New("redis down for setnx")
		}
		return next(ctx, cmd)
	}
}

// TestDeadlineCron_StartStop — 双 ticker 生命周期：Start 返回 stop；stop 后 Lua 校验释放锁；
// 锁已被他人持有时不误删（禁裸 DEL）。
func TestDeadlineCron_StartStop(t *testing.T) {
	t.Run("stop 释放自己的锁", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, rdb, _, _, _ := newCron(t)

		stop := c.Start(t.Context())
		require.Eventually(t, func() bool {
			exists, err := rdb.Exists(t.Context(), cronLeaderLockKey).Result()
			return err == nil && exists == 1
		}, time.Second, 10*time.Millisecond, "停止前必须实际持有本 holder 的锁")
		stop()
		exists, err := rdb.Exists(t.Context(), cronLeaderLockKey).Result()
		require.NoError(t, err)
		require.Zero(t, exists, "stop 后不得残留本 holder 的锁")
	})

	t.Run("锁已易主 → 释放不误删他人锁", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, rdb, mr, _, _ := newCron(t)

		require.NoError(t, c.RunOnce(t.Context()))
		require.NoError(t, mr.Set(cronLeaderLockKey, "usurper"))

		c.release()
		got, err := rdb.Get(t.Context(), cronLeaderLockKey).Result()
		require.NoError(t, err)
		require.Equal(t, "usurper", got, "Lua 校验 holder 后不得误删他人锁")
	})
}

// Start 双 ticker 路径的 synctest 假时钟用例见 cron_synctest_test.go（//go:build !race，
// synctest bubble 与 -race 不兼容，同 product-svc 口径）。
