//go:build !race

// synctest bubble 与 -race 检测器不兼容（官方限制：durable goroutine 在 race 下必判竞态），
// race 构建（make test）跳过本文件，非 race 构建（组件⑤检查点）全量执行。
// 同 product-svc internal/coupon/cron_test.go 口径。

package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// fakeCronRedis 脚本桩：内存模拟 SetNX / Eval（bubble 内禁真实 IO，
// 同 product-svc coupon.fakeCronRedis 口径）。
type fakeCronRedis struct {
	value      string
	setNXCalls int      // 每次争锁尝试计数（GC28 ① 节奏断言用，不论成败）
	ops        []string // "setnx" / "renew" / "release"
}

func (f *fakeCronRedis) SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(ctx)
	f.setNXCalls++
	if f.value == "" {
		f.value = value.(string)
		f.ops = append(f.ops, "setnx")
		cmd.SetVal(true)
		return cmd
	}
	cmd.SetVal(false)
	return cmd
}

func (f *fakeCronRedis) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	cmd := redis.NewCmd(ctx)
	holder := args[0].(string)
	switch {
	case len(args) == 2: // renew：Lua 命中 holder 返 1，否则 0
		if f.value == holder {
			f.ops = append(f.ops, "renew")
			cmd.SetVal(int64(1))
		} else {
			cmd.SetVal(int64(0))
		}
	case len(args) == 1: // release
		if f.value == holder {
			f.value = ""
			f.ops = append(f.ops, "release")
			cmd.SetVal(int64(1))
		} else {
			cmd.SetVal(int64(0))
		}
	}
	return cmd
}

// newSynctestCron bubble 内组装 fake Redis + mock store（无真实 IO）。
func newSynctestCron(t *testing.T, rdb *fakeCronRedis) (*DeadlineCron, *mockStore) {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	ms := &mockStore{}
	metrics := NewMetrics()
	svc := New(Deps{Store: ms, Processed: &fakeClaimer{}, Clock: fakeClock{t: testNow}, Metrics: metrics})
	return NewDeadlineCron(rdb, svc, metrics), ms
}

// TestDeadlineCron_StartLeaderTask — Start 双 ticker 路径：leader 身份才按 60s taskTick
// 执行截止循环、10s 续约、stop 时 Lua 校验释放（synctest 假时钟，无真实等待）。
func TestDeadlineCron_StartLeaderTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{}
		c, ms := newSynctestCron(t, rdb)
		stop := c.Start(context.Background())

		synctest.Wait()
		require.Contains(t, rdb.ops, "setnx")

		time.Sleep(61 * time.Second) // 越过一个 taskTick
		synctest.Wait()
		require.Contains(t, rdb.ops, "renew", "10s 续约")

		stop()
		synctest.Wait()
		require.Equal(t, 1, ms.listDueCalls, "leader 按 60s 节奏恰执行一次（taskTick 前不得执行）")
		require.Contains(t, rdb.ops, "release", "stop 时 Lua 释放")
		require.Empty(t, rdb.value)
	})
}

// TestDeadlineCron_StartNoLockNoTask — 非 leader 不得执行任务（GC28 ⑤），
// 但争锁按 10s 节奏持续重试（故障切换 ≤40s）；stop 不误删他人锁。
func TestDeadlineCron_StartNoLockNoTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{value: "other-instance"}
		c, ms := newSynctestCron(t, rdb)
		stop := c.Start(context.Background())

		time.Sleep(130 * time.Second)
		synctest.Wait()
		require.Greater(t, rdb.setNXCalls, 10, "10s 节奏持续争锁")

		stop()
		synctest.Wait()
		require.Zero(t, ms.listDueCalls, "无锁不得执行")
		require.Equal(t, "other-instance", rdb.value, "释放不得误删他人锁")
	})
}

// TestDeadlineCron_StartLoseLockCancelsTask — 失锁取消在途任务：taskTick 启动的
// 截止循环阻塞期间锁易主，下一轮 lockTick 必须取消 runCtx（不得继续执行）。
func TestDeadlineCron_StartLoseLockCancelsTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{}
		c, ms := newSynctestCron(t, rdb)
		ms.listDueGate = make(chan struct{})
		ms.listDueEntered = make(chan struct{})
		stop := c.Start(context.Background())

		<-ms.listDueEntered // taskTick 已触发且任务阻塞在 ListDueSourcing（假时钟自动推进至 60s）
		synctest.Wait()
		rdb.value = "usurper" // 锁易主
		time.Sleep(11 * time.Second) // 下一轮 lockTick：续约 0 → 争锁失败 → leader=false → cancelTask
		synctest.Wait()
		require.Equal(t, 1, ms.listDueCalls, "在途任务被取消，不得重跑")

		stop()
		synctest.Wait()
		require.Equal(t, "usurper", rdb.value, "释放不得误删他人锁")
	})
}