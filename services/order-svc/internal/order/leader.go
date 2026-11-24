package order

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/order-svc/internal/client"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// lockRedis leader 锁的 Redis 窄端口（*redis.Client 满足；测试注入 Lua 桩）。
type lockRedis interface {
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
}

// LeaderWorker GC28 ①② 定时任务 leader（lock:cron-leader-order，PX 30000 +
// 10s 争锁 / 续约，Lua 校验 value 释放）：1s ticker 跑 due Saga（OR13 例外口径）、
// 60s ticker 跑四档卡单与 24h 媒体清理。抢锁 / 续约失败本轮跳过并计指标，
// 禁止无锁执行；失锁取消在途任务。Outbox worker 不套 leader（OB3 原子认领）。
type LeaderWorker struct {
	deps       Deps
	rdb        lockRedis
	instanceID string
	saga       *SagaService
	media      *MediaService

	mu          sync.Mutex
	leader      bool
	taskCtx     context.Context
	taskCancel  context.CancelFunc
	taskWG      sync.WaitGroup
	sagaRunning bool
	slowRunning bool
}

// NewLeaderWorker 构造 leader worker。
func NewLeaderWorker(d Deps, rdb lockRedis, instanceID string, saga *SagaService, media *MediaService) *LeaderWorker {
	return &LeaderWorker{deps: d, rdb: rdb, instanceID: instanceID, saga: saga, media: media}
}

const leaderLockKey = "lock:cron-leader-order"

// leaderRenewLua 续约校验 value（禁裸 PEXPIRE 续他人锁）。
const leaderRenewLua = `if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('PEXPIRE', KEYS[1], 30000) else return 0 end`

// leaderReleaseLua 释放校验 value（禁裸 DEL 删他人锁）。
const leaderReleaseLua = `if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) else return 0 end`

// RunOnce 单轮执行（测试钩子 / 手动触发）：持锁则续约，未持锁则争锁；
// 失败本轮跳过。成功后跑 due Saga + 卡单扫描 + 媒体清理。
func (w *LeaderWorker) RunOnce(ctx context.Context) error {
	if !w.ensureLeadership(ctx) {
		return nil
	}
	w.runTasks(w.currentTaskCtx(ctx))
	return nil
}

func (w *LeaderWorker) ensureLeadership(ctx context.Context) bool {
	w.mu.Lock()
	held := w.leader
	w.mu.Unlock()
	if held {
		return w.renew(ctx)
	}
	return w.acquire(ctx)
}

func (w *LeaderWorker) acquire(ctx context.Context) bool {
	ok, err := w.rdb.SetNX(ctx, leaderLockKey, w.instanceID, 30*time.Second).Result()
	if err != nil {
		w.deps.Metrics.IncRedisWriteFailed("lock_acquire")
		logger.LFromContext(ctx).Warn("order: leader lock acquire failed", zap.Error(err))
		return false
	}
	if !ok {
		return false // 他副本持锁，本轮跳过（正常竞争不计故障）
	}
	w.mu.Lock()
	w.leader = true
	w.taskCtx, w.taskCancel = context.WithCancel(ctx)
	w.mu.Unlock()
	return true
}

func (w *LeaderWorker) renew(ctx context.Context) bool {
	v, err := w.rdb.Eval(ctx, leaderRenewLua, []string{leaderLockKey}, w.instanceID).Int()
	if err != nil || v == 0 {
		if err != nil {
			w.deps.Metrics.IncRedisWriteFailed("lock_renew")
		}
		w.loseLeadership()
		return false
	}
	return true
}

func (w *LeaderWorker) loseLeadership() {
	w.mu.Lock()
	w.leader = false
	cancel := w.taskCancel
	w.taskCancel = nil
	w.mu.Unlock()
	if cancel != nil {
		cancel() // 失锁取消在途任务
	}
	// 等在途任务真正退出：否则新副本抢锁后会与旧任务双跑，且被取消的 ctx
	// 会让旧任务把中断误记为一次补偿失败。
	w.taskWG.Wait()
}

func (w *LeaderWorker) currentTaskCtx(ctx context.Context) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.taskCtx != nil {
		return w.taskCtx
	}
	return ctx
}

func (w *LeaderWorker) runTasks(ctx context.Context) {
	if err := w.saga.RunDueSaga(ctx); err != nil {
		logger.LFromContext(ctx).Warn("order: leader saga scan failed", zap.Error(err))
	}
	w.scanStuck(ctx)
	if err := w.media.CleanupExpired(ctx); err != nil {
		logger.LFromContext(ctx).Warn("order: leader media cleanup failed", zap.Error(err))
	}
}

// scanStuck EV8 四档：Gauge 逐轮按当前计数 Set（无匹配置 0，禁 Inc）；
// ① PENDING 48h 自动取消（复用 OR7 完整编排，IN_PROGRESS 留待下轮）；
// ②③④ 只告警 + 转人工，不自动推进状态。
func (w *LeaderWorker) scanStuck(ctx context.Context) {
	rows, err := w.deps.Store.ListStuckOrders(ctx, w.deps.QuoteWindow)
	if err != nil {
		logger.LFromContext(ctx).Warn("order: stuck scan failed", zap.Error(err))
		return
	}
	counts := make(map[model.Status]int, 4)
	for _, r := range rows {
		counts[r.Status]++
	}
	for _, st := range []model.Status{model.StatusPending, model.StatusSourcing, model.StatusSourcingReview, model.StatusShipped} {
		w.deps.Metrics.SetStuckCount(string(st), counts[st])
	}
	for _, r := range rows {
		if ctx.Err() != nil {
			return // 失锁 / 关停后不再继续自动取消
		}
		if r.Status != model.StatusPending {
			continue
		}
		o, err := w.deps.Store.GetOrder(ctx, r.OrderID)
		if err != nil || o == nil || o.Status != model.StatusPending {
			continue
		}
		if err := runCancel(ctx, w.deps, o, model.SagaCancelPending, systemUser); err != nil {
			if errors.Is(err, errPaymentInProgress) {
				continue // IN_PROGRESS 本轮拒绝取消，留待下轮
			}
			client.AuditFallback(ctx, err, systemUser, ActionAutoCancelStuck, orderResource(o.OrderNo), ResultFailed)
			logger.LFromContext(ctx).Warn("order: auto cancel stuck failed", zap.String("order_id", r.OrderID), zap.Error(err))
			continue
		}
		logger.Audit(logger.LFromContext(ctx), systemUser, ActionAutoCancelStuck, orderResource(o.OrderNo), ResultSuccess)
	}
}

// Start 启动 leader 循环（组件⑨ goroutine 挂接）：10s 争锁 / 续约、1s due Saga、
// 60s 卡单 + 媒体清理。返回关停函数（取消循环 + Lua 校验释放锁）。
func (w *LeaderWorker) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.loop(ctx)
		w.taskWG.Wait() // 先取消并等待在途任务退出，再由调用方释放锁。
	}()
	return func() {
		cancel()
		<-done
		w.release(context.WithoutCancel(ctx))
	}
}

func (w *LeaderWorker) loop(ctx context.Context) {
	lockTick := time.NewTicker(10 * time.Second)
	defer lockTick.Stop()
	sagaTick := time.NewTicker(1 * time.Second)
	defer sagaTick.Stop()
	slowTick := time.NewTicker(60 * time.Second)
	defer slowTick.Stop()

	w.acquire(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-lockTick.C:
			w.mu.Lock()
			held := w.leader
			w.mu.Unlock()
			if held {
				w.renew(ctx)
			} else {
				w.acquire(ctx)
			}
		case <-sagaTick.C:
			if w.isLeader() && w.tryStartTask(false) {
				// 业务执行与锁续约分属不同 goroutine，慢任务不得阻塞 10s heartbeat。
				taskCtx := w.currentTaskCtx(ctx)
				go func() {
					defer w.taskWG.Done()
					defer w.finishTask(false)
					if err := w.saga.RunDueSaga(taskCtx); err != nil {
						logger.LFromContext(ctx).Warn("order: leader saga scan failed", zap.Error(err))
					}
				}()
			}
		case <-slowTick.C:
			if w.isLeader() && w.tryStartTask(true) {
				taskCtx := w.currentTaskCtx(ctx)
				go func() {
					defer w.taskWG.Done()
					defer w.finishTask(true)
					w.scanStuck(taskCtx)
					if err := w.media.CleanupExpired(taskCtx); err != nil {
						logger.LFromContext(ctx).Warn("order: leader media cleanup failed", zap.Error(err))
					}
				}()
			}
		}
	}
}

func (w *LeaderWorker) tryStartTask(slow bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	running := &w.sagaRunning
	if slow {
		running = &w.slowRunning
	}
	if *running {
		return false
	}
	*running = true
	w.taskWG.Add(1)
	return true
}

func (w *LeaderWorker) finishTask(slow bool) {
	w.mu.Lock()
	if slow {
		w.slowRunning = false
	} else {
		w.sagaRunning = false
	}
	w.mu.Unlock()
}

func (w *LeaderWorker) isLeader() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.leader
}

func (w *LeaderWorker) release(ctx context.Context) {
	if err := w.rdb.Eval(ctx, leaderReleaseLua, []string{leaderLockKey}, w.instanceID).Err(); err != nil {
		logger.LFromContext(ctx).Warn("order: leader lock release failed", zap.Error(err))
	}
	w.mu.Lock()
	w.leader = false
	w.mu.Unlock()
}
