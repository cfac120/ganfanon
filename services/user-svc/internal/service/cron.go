package service

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// SupplierSnapshotCron U22 副本一致性兜底：每日 00:00（Asia/Shanghai，GC28 ③④）
// 发布一次 full_snapshot=true 的 user.supplier.changed 全量快照（含无标签供应商，
// 携 tags[] 供 S22 重建标签副本），修正增量事件丢失导致的不一致。
// 多副本下经 Redis leader 选举（lock:cron-leader-user，GC28）：SET NX PX 30s 抢锁、
// 每 10s 续约 / 争锁、Lua 校验 holder 后释放；抢锁/续约失败一律本轮跳过（禁止无锁执行）。
// Outbox Worker 本身按 OB3 原子认领、不依赖 leader（U22 尾注）。
type SupplierSnapshotCron struct {
	store  store.Store
	rdb    *redis.Client
	withTx TxFunc
}

// GC28 锁协议参数与循环节奏：争锁/续约 10s、任务执行周期 60s、锁 TTL 30s。
const (
	cronLeaderLockKey = "lock:cron-leader-user"
	cronLockTTL       = 30 * time.Second
	cronTickInterval  = 10 * time.Second
	cronTaskInterval  = 60 * time.Second
)

// cronRenewScript 续约：仅当锁值仍是本 holder 时刷新 TTL（GC28）。
// 显式 return 1/0——不得返回 set 的状态回复（"OK"）：调用方以 .Int() 解析，
// 状态回复会解析失败并被误判为 Redis 故障而丢掉 leadership（回归防护见 cron_test）。
var cronRenewScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
	redis.call("set", KEYS[1], ARGV[1], "XX", "PX", ARGV[2])
	return 1
end
return 0`)

// cronReleaseScript 释放：Lua 校验 holder_id 后再 DEL，禁止裸 DEL（GC28）。
var cronReleaseScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
	return redis.call("del", KEYS[1])
end
return 0`)

// NewSupplierSnapshotCron 组装快照定时器。
func NewSupplierSnapshotCron(st store.Store, rdb *redis.Client, withTx TxFunc) *SupplierSnapshotCron {
	return &SupplierSnapshotCron{store: st, rdb: rdb, withTx: withTx}
}

// Start 启动 leader 选举与快照循环；返回 stop（GC53 ⑥：停机时主动释放 leader 锁）。
// taskTick 每 60s 检查（GC28 ②：越线动作最迟延迟 60s）。每日快照以
// supplier_snapshot_runs.run_date 唯一键保证至多成功一次；失败时不更新进程内
// lastRunDay，当日后续 tick 与 leader 切换后仍可重试（含 00:00 之后的追赶）。
func (c *SupplierSnapshotCron) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	var leader atomic.Bool
	holder := uuid.NewString()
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

	// 续约独立于任务执行：长快照不会阻止锁续约，失锁时取消正在执行的任务。
	wg.Go(func() {
		lockTick := time.NewTicker(cronTickInterval)
		defer lockTick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-lockTick.C:
				c.tryAcquireOrRenew(ctx, &leader, holder)
				if !leader.Load() {
					cancelTask()
				}
			}
		}
	})

	wg.Go(func() {
		taskTick := time.NewTicker(cronTaskInterval)
		defer taskTick.Stop()
		var lastRunDay string
		for {
			select {
			case <-ctx.Done():
				return
			case <-taskTick.C:
				if !leader.Load() {
					continue // GC28 ⑤：无锁不执行
				}
				now := time.Now().In(ShanghaiLocation())
				day := now.Format("2006-01-02")
				if day == lastRunDay {
					continue
				}
				runCtx, runCancel := context.WithCancel(ctx)
				taskMu.Lock()
				taskCancel = runCancel
				taskMu.Unlock()
				_, err := c.runSnapshot(runCtx, day, now)
				taskMu.Lock()
				taskCancel = nil
				taskMu.Unlock()
				runCancel()
				if err != nil {
					continue // 保持 lastRunDay 未命中，下一 tick 重试
				}
				lastRunDay = day // 无论本进程发布或他副本已成功，均不再重复探测
			}
		}
	})

	return func() {
		cancel()
		cancelTask()
		wg.Wait()
		c.release(holder)
	}
}

// tryAcquireOrRenew 选举节奏（GC28 ①：每 10s——持有者续约、非持有者以同节奏争锁）。
// Redis 故障（续约/争锁失败）→ leader 置 false、本轮跳过；持续不可用由
// redis_write_failed_total / 本地 WARN 承载，不中断进程。
func (c *SupplierSnapshotCron) tryAcquireOrRenew(ctx context.Context, leader *atomic.Bool, holder string) {
	l := logger.LFromContext(ctx)
	ok, err := cronRenewScript.Run(ctx, c.rdb,
		[]string{cronLeaderLockKey}, holder, cronLockTTL.Milliseconds()).Int()
	if err == nil && ok == 1 {
		leader.Store(true)
		return
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		// Redis 故障：fail-safe 跳过本轮（GC28 ⑤）
		leader.Store(false)
		l.Warn("cron: renew leader lock failed", zap.Error(err))
		return
	}
	// 未持有（或已易主）：争锁
	acquired, err := c.rdb.SetNX(ctx, cronLeaderLockKey, holder, cronLockTTL).Result()
	if err != nil {
		leader.Store(false)
		l.Warn("cron: acquire leader lock failed", zap.Error(err))
		return
	}
	leader.Store(acquired)
}

// release 主动释放 leader 锁（Lua 校验 holder 后 DEL，GC28 / GC53 ⑥）。
func (c *SupplierSnapshotCron) release(holder string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := cronReleaseScript.Run(ctx, c.rdb, []string{cronLeaderLockKey}, holder).Err(); err != nil {
		logger.L().Warn("cron: release leader lock failed", zap.Error(err))
	}
}

// runSnapshot 发布逐供应商全量快照事件集合：先在同一事务内占用 run_date 唯一执行权，再写入全部
// status != pending_review 供应商（含 disabled 与无标签）的 UserSupplierChanged；每条只承载一个供应商，无全表清空语义。
// 返回 published=false 表示当日已由其他副本/前次调用成功完成，本次不写事件。
func (c *SupplierSnapshotCron) runSnapshot(ctx context.Context, runDate string, now time.Time) (bool, error) {
	l := logger.LFromContext(ctx)
	published := false
	supplierCount := 0
	if err := c.withTx(ctx, func(tx *sql.Tx) error {
		created, err := c.store.MarkSupplierSnapshotRunTx(ctx, tx, runDate, now)
		if err != nil {
			return err
		}
		if !created {
			return nil
		}
		// 与 outbox 写入同事务读取并锁住供应商/标签，避免事务外旧快照晚于增量事件。
		rows, err := c.store.ListSuppliersWithTagsForSnapshotTx(ctx, tx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := appendSupplierChanged(ctx, tx, r.User.ID, r.User.Name, r.User.Status, r.Tags, true); err != nil {
				return err
			}
		}
		supplierCount = len(rows)
		published = true
		return nil
	}); err != nil {
		l.Error("cron: supplier full snapshot failed", zap.Error(err))
		return false, err
	}
	if !published {
		l.Info("cron: supplier full snapshot already completed", zap.String("run_date", runDate))
		return false, nil
	}
	l.Info("cron: supplier full snapshot published", zap.String("run_date", runDate), zap.Int("suppliers", supplierCount))
	return true, nil
}
