package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// cronRedis 是 DeadlineCron 依赖的 Redis 窄端口（synctest fake 脚本桩测试，
// bubble 内禁真实 IO；*redis.Client 满足，同 product-svc coupon.cronRedis 口径）。
type cronRedis interface {
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
}

// DeadlineCron 报价截止与排序的 leader 定时器（S7 / GC28）：
// 多副本下经 Redis 选举（lock:cron-leader-sourcing）：SET NX PX 30s 抢锁、
// 持有者每 10s 续约、非持有者同节奏争锁（故障切换上限 ≤40s）；60s taskTick 仅在
// leader 身份下调 RunDeadlineCycle；抢锁/续约失败一律本轮跳过并计
// redis_write_failed_total{op=lock_acquire|lock_renew}（GC28 ⑤，禁止无锁执行）；
// 失锁取消在途任务；释放用 Lua 校验 holder（禁裸 DEL）。
type DeadlineCron struct {
	svc     *Service
	rdb     cronRedis
	metrics *Metrics
	holder  string
	// 双 ticker 节奏（构造默认 10s/60s；测试可注入短节奏经 synctest 假时钟驱动）。
	lockTickInterval time.Duration
	taskTickInterval time.Duration
}

// GC28 锁协议参数与循环节奏（同 user-svc SupplierSnapshotCron 口径）。
const (
	cronLeaderLockKey = "lock:cron-leader-sourcing"
	cronLockTTL       = 30 * time.Second
	cronTickInterval  = 10 * time.Second
	cronTaskInterval  = 60 * time.Second
)

// cronRenewScript 续约：仅当锁值仍是本 holder 时刷新 TTL（GC28；显式 return 1/0）。
const cronRenewScript = `
if redis.call("get", KEYS[1]) == ARGV[1] then
	redis.call("set", KEYS[1], ARGV[1], "XX", "PX", ARGV[2])
	return 1
end
return 0`

// cronReleaseScript 释放：Lua 校验 holder_id 后再 DEL（GC28，禁裸 DEL）。
const cronReleaseScript = `
if redis.call("get", KEYS[1]) == ARGV[1] then
	return redis.call("del", KEYS[1])
end
return 0`

// NewDeadlineCron 组装定时器；预初始化两个锁 op 指标序列（GC28 ⑤ /metrics 恒可见）。
func NewDeadlineCron(rdb cronRedis, svc *Service, metrics *Metrics) *DeadlineCron {
	metrics.InitSeries()
	return &DeadlineCron{
		svc: svc, rdb: rdb, metrics: metrics,
		lockTickInterval: cronTickInterval,
		taskTickInterval: cronTaskInterval,
	}
}

// RunOnce 确定性单步入口（测试注入点）：一次争锁/续约检查；当前为 leader 身份时
// 执行一轮 RunDeadlineCycle（先提醒后截止）。抢锁/续约失败本轮跳过、计 op 指标。
func (c *DeadlineCron) RunOnce(ctx context.Context) error {
	if c.holder == "" {
		c.holder = uuid.NewString()
	}
	l := logger.LFromContext(ctx)
	ok, err := c.rdb.Eval(ctx, cronRenewScript,
		[]string{cronLeaderLockKey}, c.holder, cronLockTTL.Milliseconds()).Int()
	if err == nil && ok == 1 {
		return c.svc.RunDeadlineCycle(ctx)
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		// Redis 故障：续约失败 → fail-safe 跳过本轮（GC28 ⑤）
		c.metrics.RedisWriteFailedInc(OpLockRenew)
		l.Warn("cron: renew leader lock failed", zap.Error(err))
		return nil
	}
	// 未持有（或已易主）：争锁
	acquired, err := c.rdb.SetNX(ctx, cronLeaderLockKey, c.holder, cronLockTTL).Result()
	if err != nil {
		c.metrics.RedisWriteFailedInc(OpLockAcquire)
		l.Warn("cron: acquire leader lock failed", zap.Error(err))
		return nil
	}
	if !acquired {
		return nil // 他副本持有：本轮跳过（GC28 ⑤）
	}
	return c.svc.RunDeadlineCycle(ctx)
}

// Start 启动双 ticker 循环（10s lockTick 争锁/续约、60s taskTick 仅 leader 执行）；
// 返回 stop：取消循环、等待 goroutine、Lua 校验释放锁（GC53 ⑥）。失锁取消在途任务。
func (c *DeadlineCron) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	c.holder = uuid.NewString()
	var leader atomic.Bool
	var wg sync.WaitGroup
	var taskMu sync.Mutex
	var taskCancel context.CancelFunc

	cancelTask := func() {
		taskMu.Lock()
		defer taskMu.Unlock()
		if taskCancel != nil {
			taskCancel()
		}
	}

	// 续约独立于任务执行：长截止循环不会阻止锁续约，失锁时取消正在执行的任务。
	wg.Go(func() {
		lockTick := time.NewTicker(c.lockTickInterval)
		defer lockTick.Stop()
		// 启动即做首次争锁，其后严格每 10s 续约/争锁。
		c.tryAcquireOrRenew(ctx, &leader)
		for {
			select {
			case <-ctx.Done():
				return
			case <-lockTick.C:
				c.tryAcquireOrRenew(ctx, &leader)
				if !leader.Load() {
					cancelTask()
				}
			}
		}
	})

	wg.Go(func() {
		taskTick := time.NewTicker(c.taskTickInterval)
		defer taskTick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-taskTick.C:
				if !leader.Load() {
					continue // GC28 ⑤：无锁不执行
				}
				runCtx, runCancel := context.WithCancel(ctx)
				taskMu.Lock()
				taskCancel = runCancel
				stillLeader := leader.Load()
				taskMu.Unlock()
				if !stillLeader {
					runCancel()
					continue // 注册取消点后失锁：不得启动本轮任务
				}
				if err := c.svc.RunDeadlineCycle(runCtx); err != nil {
					logger.LFromContext(runCtx).Error("cron: deadline cycle failed", zap.Error(err))
				}
				taskMu.Lock()
				taskCancel = nil
				taskMu.Unlock()
				runCancel()
			}
		}
	})

	return func() {
		cancel()
		cancelTask()
		wg.Wait()
		c.release()
	}
}

// tryAcquireOrRenew 选举节奏（GC28 ①：每 10s——持有者续约、非持有者以同节奏争锁）。
// Redis 故障（续约/争锁失败）→ leader 置 false、本轮跳过并计 op 指标。
func (c *DeadlineCron) tryAcquireOrRenew(ctx context.Context, leader *atomic.Bool) {
	l := logger.LFromContext(ctx)
	ok, err := c.rdb.Eval(ctx, cronRenewScript,
		[]string{cronLeaderLockKey}, c.holder, cronLockTTL.Milliseconds()).Int()
	if err == nil && ok == 1 {
		leader.Store(true)
		return
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		leader.Store(false)
		c.metrics.RedisWriteFailedInc(OpLockRenew)
		l.Warn("cron: renew leader lock failed", zap.Error(err))
		return
	}
	acquired, err := c.rdb.SetNX(ctx, cronLeaderLockKey, c.holder, cronLockTTL).Result()
	if err != nil {
		leader.Store(false)
		c.metrics.RedisWriteFailedInc(OpLockAcquire)
		l.Warn("cron: acquire leader lock failed", zap.Error(err))
		return
	}
	leader.Store(acquired)
}

// release 主动释放 leader 锁（Lua 校验 holder 后 DEL，GC28 / GC53 ⑥）。
func (c *DeadlineCron) release() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.rdb.Eval(ctx, cronReleaseScript, []string{cronLeaderLockKey}, c.holder).Err(); err != nil {
		logger.L().Warn("cron: release leader lock failed", zap.Error(err))
	}
}
