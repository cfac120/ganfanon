package coupon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

// cronRedis 是 Cron 依赖的 Redis 窄端口（fake 脚本桩测试）。
type cronRedis interface {
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
}

// mediaReaper 是 24h 未回流媒体清理端口（PR5 定时任务 C / §9.2 该行）。
// **窄端口而非直接依赖 product.Service**：product 包 import coupon（service.go 的 CouponCounter），
// 反向 import 会成环；实现由 main 注入（*product.Service 满足）。
type mediaReaper interface {
	CleanupExpiredMedia(ctx context.Context) (cleaned int, err error)
}

// Cron 是同一 leader 的三个定时任务（PR10 + PR14 ① + PR5 任务 C）：
// 任务 A 每日 00:30（Asia/Shanghai）到期提醒 + 过期翻转；任务 B 每 tick 定时发放；
// 任务 C 每 tick 清理 24h 未回流媒体登记行。
type Cron struct {
	rdb    cronRedis
	svc    *Service
	reaper mediaReaper
	bizLoc *time.Location
	leader *atomic.Bool // Start 注入；任务内每个副作用前复查（GC28⑤）
}

// NewCron 构造定时器（lock:cron-leader-product，GC28 ①②③④⑤）。
// 发布端口只经 coupon.Deps 单点注入（#25 / #26 都走 svc.publisher），本结构不再自持副本。
// reaper 可为 nil（单元测试只覆盖任务 A / B 时），任务 C 随之跳过。
func NewCron(rdb cronRedis, svc *Service, reaper mediaReaper, bizLoc *time.Location) *Cron {
	return &Cron{rdb: rdb, svc: svc, reaper: reaper, bizLoc: bizLoc}
}

const (
	leaderKey    = "lock:cron-leader-product"
	leaderTTL    = 30 * time.Second
	leaderRenew  = 10 * time.Second
	taskInterval = 60 * time.Second
	expiryHour   = 0
	expiryMinute = 30
	expiryLimit  = 1000
)

// releaseScript Lua 校验 value 释放（GC28 ⑤，禁止裸 DEL）。
const releaseScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`

// renewScript Lua 校验 value 续约（GC28 ①）。
const renewScript = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("EXPIRE", KEYS[1], ARGV[2]) else return 0 end`

// Start 启动 leader 选举与任务循环；返回 stop（GC53 ⑥ 主动经 Lua 校验释放）。
// 两条独立节奏（GC28 ①②）：锁循环每 10s——持有者 Lua 续约、**非持有者以同节奏 SETNX 争锁**；
// 任务循环每 60s，以 leader 标志门控。抢锁 / 续约失败一律「本轮跳过」（GC28 ⑤：禁无锁执行），
// **不退出循环**——故障切换上限 = TTL 30s + 一次争锁 ≤10s（≤40s）。
func (c *Cron) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	var leader atomic.Bool
	c.leader = &leader
	holder := uuid.NewString()
	var wg sync.WaitGroup
	var stopOnce sync.Once

	wg.Go(func() { c.lockLoop(ctx, &leader, holder) })
	wg.Go(func() { c.taskLoop(ctx, &leader) })

	return func() {
		stopOnce.Do(func() {
			cancel()
			wg.Wait()
			c.release(holder)
		})
	}
}

// canRun 在每个长批次副作用前复查；leader 为 nil 仅用于直接调用任务的单元测试。
func (c *Cron) canRun(ctx context.Context) bool {
	return ctx.Err() == nil && (c.leader == nil || c.leader.Load())
}

// lockLoop GC28 ①：每 10s 一次选举节奏，启动即争一次（不等首个 tick）。
func (c *Cron) lockLoop(ctx context.Context, leader *atomic.Bool, holder string) {
	c.tryAcquireOrRenew(ctx, leader, holder)
	tick := time.NewTicker(leaderRenew)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.tryAcquireOrRenew(ctx, leader, holder)
		}
	}
}

// taskLoop GC28 ②③④：每 60s 一轮，仅 leader 执行；任务 A 每日 00:30（Asia/Shanghai）一次，
// 任务 B（PR14 ① 定时发放）每轮判定到期模板，任务 C（PR5 24h 未回流媒体清理）每轮执行。
func (c *Cron) taskLoop(ctx context.Context, leader *atomic.Bool) {
	tick := time.NewTicker(taskInterval)
	defer tick.Stop()
	lastRunDay := ""
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if !leader.Load() {
				continue // GC28 ⑤：无锁不执行
			}
			if day := c.expiryDue(now, lastRunDay); day != "" {
				c.runExpiryReminders(ctx)
				lastRunDay = day
			}
			c.runScheduledIssues(ctx, now)
			c.runMediaCleanup(ctx)
		}
	}
}

// runMediaCleanup 任务 C（PR5 / §9.2 该行）：24h 未回流媒体登记行清理。
// 清理失败**仅 WARN、不阻断任务 A / B 与本循环**（公开桶孤儿对象无泄露风险，GC29 / PR2 同口径）；
// 下一 tick 由 CAS 认领的 5min 超时或清空认领后自然重试。
func (c *Cron) runMediaCleanup(ctx context.Context) {
	if c.reaper == nil || !c.canRun(ctx) {
		return
	}
	cleaned, err := c.reaper.CleanupExpiredMedia(ctx)
	if err != nil {
		logger.LFromContext(ctx).Warn("cron: media cleanup failed",
			zap.Int("cleaned", cleaned), zap.Error(err))
	}
}

// tryAcquireOrRenew GC28 ①⑤：持有者 Lua 续约（返回 1 = 续上）、非持有者 SETNX 争锁。
// Redis 故障或已易主 → leader 置 false 本轮跳过，**不中断循环**；持续不可用由
// redis_write_failed_total{op="lock_acquire"|"lock_renew"} 告警承载（GC28 ⑤）。
func (c *Cron) tryAcquireOrRenew(ctx context.Context, leader *atomic.Bool, holder string) {
	l := logger.LFromContext(ctx)
	if leader.Load() {
		n, err := c.rdb.Eval(ctx, renewScript, []string{leaderKey}, holder, int(leaderTTL.Seconds())).Int()
		if err != nil {
			service.IncRedisWriteFailed("lock_renew")
			l.Warn("cron: renew leader lock failed", zap.Error(err))
			leader.Store(false)
			return
		}
		if n != 1 {
			l.Warn("cron: leader lock lost (renew matched no holder)")
			leader.Store(false)
		}
		return
	}
	ok, err := c.rdb.SetNX(ctx, leaderKey, holder, leaderTTL).Result()
	if err != nil {
		service.IncRedisWriteFailed("lock_acquire")
		l.Warn("cron: acquire leader lock failed", zap.Error(err))
		return
	}
	leader.Store(ok)
}

// release 主动释放 leader 锁（GC28 / GC53 ⑥：Lua 校验 holder 后 DEL，禁裸 DEL）。
// **用独立 background ctx**：停机时服务 ctx 已取消，沿用它会令释放必失败、锁只能等 30s TTL 过期。
func (c *Cron) release(holder string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.rdb.Eval(ctx, releaseScript, []string{leaderKey}, holder).Err(); err != nil {
		logger.L().Warn("cron: release leader lock failed", zap.Error(err))
	}
}

// expiryDue 任务 A 触发判定：Asia/Shanghai 00:30 之后且当日未跑过。
func (c *Cron) expiryDue(now time.Time, lastRunDay string) string {
	sh := now.In(c.bizLoc)
	day := sh.Format("2006-01-02")
	if day == lastRunDay {
		return ""
	}
	if sh.Hour() < expiryHour || (sh.Hour() == expiryHour && sh.Minute() < expiryMinute) {
		return ""
	}
	return day
}

// runExpiryReminders 任务 A：3 天窗口实例逐户发 #25（稳定 expiry_event_id 首生成落库、
// 成功回写 expiry_notified_at；发布失败不回写 → 次日重试，event_id 复用）+ 过期翻转（PR10）。
func (c *Cron) runExpiryReminders(ctx context.Context) {
	if !c.canRun(ctx) {
		return
	}
	now := c.svc.nowTime()
	var cursor time.Time
	cursorID := ""
	for {
		if !c.canRun(ctx) {
			return
		}
		insts, err := c.svc.store.ListExpiringInstances(ctx, now, cursor, cursorID, expiryLimit)
		if err != nil {
			logger.LFromContext(ctx).Warn("cron: list expiring failed", zap.Error(err))
			return
		}
		for _, inst := range insts {
			if !c.canRun(ctx) {
				return
			}
			eventID := ""
			if inst.ExpiryEventID != nil {
				eventID = *inst.ExpiryEventID
			} else {
				eventID = uuid.NewString()
				if err := c.svc.tx(ctx, func(tx *sql.Tx) error {
					return c.svc.store.SetExpiryEventIDTx(ctx, tx, inst.ID, eventID)
				}); err != nil {
					logger.LFromContext(ctx).Warn("cron: persist expiry event id failed", zap.Error(err))
					continue
				}
			}
			payload := CouponExpiringPayload{
				EventID:          eventID,
				TargetUserIDs:    []string{inst.CustomerID},
				CouponInstanceID: inst.ID,
				CouponName:       inst.CouponName,
				DiscountRate:     inst.DiscountRate,
				ValidTo:          inst.ExpiresAt,
			}
			if !c.canRun(ctx) {
				return
			}
			// 发布端口由 coupon.Deps 注入；缺失时按「发布失败」同款处理（不写 expiry_notified_at，
			// 保留下一轮重试），不得 nil 解引用。
			if c.svc.publisher == nil {
				logger.LFromContext(ctx).Warn("cron: publisher not configured, skip coupon.expiring",
					zap.String("event_id", eventID))
				continue
			}
			if err := c.svc.publisher.Publish(ctx, EventCouponExpiring, inst.CustomerID, payload); err != nil {
				logger.LFromContext(ctx).Warn("cron: publish coupon.expiring failed", zap.Error(err))
				continue
			}
			if !c.canRun(ctx) {
				return
			}
			if err := c.svc.tx(ctx, func(tx *sql.Tx) error {
				return c.svc.store.MarkExpiryNotifiedTx(ctx, tx, inst.ID, now)
			}); err != nil {
				logger.LFromContext(ctx).Warn("cron: mark expiry notified failed", zap.Error(err))
			}
		}
		if len(insts) < expiryLimit {
			break
		}
		last := insts[len(insts)-1]
		cursor, cursorID = last.ExpiresAt, last.ID
	}
	if c.canRun(ctx) {
		if _, err := c.svc.store.FlipExpired(ctx); err != nil {
			logger.LFromContext(ctx).Warn("cron: flip expired failed", zap.Error(err))
		}
	}
}

// runScheduledIssues 任务 B：PR14 ① 到期判定 → 「已执行」= 全部接收人覆盖
// （ListIssuedCustomerIDsTx 差集；唯一键兜底逐户续发，SV100 口径）→ 提交后逐户发布 #26。
func (c *Cron) runScheduledIssues(ctx context.Context, now time.Time) {
	if !c.canRun(ctx) {
		return
	}
	templates, err := c.svc.store.ListSchedulableTemplates(ctx)
	if err != nil {
		logger.LFromContext(ctx).Warn("cron: list schedulable failed", zap.Error(err))
		return
	}
	sh := now.In(c.bizLoc)
	for _, t := range templates {
		if !c.canRun(ctx) {
			return
		}
		scheduleDate, due := scheduledDue(t, sh)
		if !due {
			continue // 错过计划发放日不补发（PR14 ①）
		}
		if t.ValidTo.Before(now) {
			continue
		}
		recipients, err := c.resolveScheduledRecipients(ctx, &t)
		if err != nil {
			logger.LFromContext(ctx).Warn("cron: resolve recipients failed, skip template",
				zap.String("template_id", t.ID), zap.Error(err))
			continue // 目录失败：本轮跳过 + 下一轮重试（PR14 ①）
		}
		if !c.canRun(ctx) {
			return
		}
		var issued map[string]bool
		err = c.svc.tx(ctx, func(tx *sql.Tx) error {
			var err error
			issued, err = c.svc.store.ListIssuedCustomerIDsTx(ctx, tx, t.ID, scheduleDate)
			return err
		})
		if err != nil {
			logger.LFromContext(ctx).Warn("cron: list issued failed", zap.Error(err))
			continue
		}
		// 「已执行」= 当轮解析出的接收人清单逐户均已有对应行（PR14 ①）。
		date := scheduleDate
		var notifications []IssuedNotification
		for _, customerID := range recipients {
			if !c.canRun(ctx) {
				return
			}
			if issued[customerID] {
				continue
			}
			var n *IssuedNotification
			err := c.svc.tx(ctx, func(tx *sql.Tx) error {
				var err error
				n, err = c.svc.issueOne(ctx, tx, &t, customerID, &date, "-")
				return err
			})
			if err != nil {
				logger.LFromContext(ctx).Warn("cron: issue failed, retry next round",
					zap.String("template_id", t.ID), zap.String("customer_id", customerID), zap.Error(err))
				continue
			}
			if n != nil {
				AuditIssuedNotification(ctx, *n)
				notifications = append(notifications, *n)
			}
		}
		c.svc.publishIssuedWhile(ctx, notifications, func() bool { return c.canRun(ctx) })
	}
}

// resolveScheduledRecipients 定时模式接收人矩阵（PR14 ① 与③缺省同款目录规则）。
// 审计 actor 取 auditActorNone（L26 第三情形：定时器无终端用户身份通道）。
func (c *Cron) resolveScheduledRecipients(ctx context.Context, t *model.CouponTemplate) ([]string, error) {
	if t.TargetScope != model.TargetScopeCustomers {
		return c.svc.resolveByTargetScope(ctx, t, auditActorNone)
	}
	active, err := c.svc.user.ListUserIDsByRole(ctx, jwtx.RoleCustomer, 0)
	if err != nil {
		c.svc.auditCatalogFallback(ctx, err, auditActorNone, t.ID)
		return nil, err
	}
	var configured []string
	if err := json.Unmarshal([]byte(derefStr(t.CustomerScope)), &configured); err != nil {
		return nil, fmt.Errorf("coupon: parse customer_scope: %w", err)
	}
	allowed := make(map[string]bool, len(configured))
	for _, id := range configured {
		allowed[id] = true
	}
	out := make([]string, 0, len(active))
	for _, id := range active {
		if allowed[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// scheduledDue PR14 ① 到期判定的时点部分：yearly 当日 00:00 起匹配（MM-DD，
// Asia/Shanghai）；once 仅在其 schedule_at 所在自然日内 now ≥ schedule_at 时匹配。
// 返回计划发放日 YYYY-MM-DD。
func scheduledDue(t model.CouponTemplate, sh time.Time) (string, bool) {
	switch t.ScheduleType {
	case model.ScheduleTypeYearly:
		if t.ScheduleAt == nil {
			return "", false
		}
		mmdd, err := time.ParseInLocation("01-02", *t.ScheduleAt, sh.Location())
		if err != nil {
			return "", false
		}
		if sh.Month() != mmdd.Month() || sh.Day() != mmdd.Day() {
			return "", false
		}
		return sh.Format("2006-01-02"), true
	case model.ScheduleTypeOnce:
		if t.ScheduleAt == nil {
			return "", false
		}
		at, err := time.Parse(time.RFC3339, *t.ScheduleAt)
		if err != nil {
			return "", false
		}
		atSh := at.In(sh.Location())
		day := atSh.Format("2006-01-02")
		if sh.Format("2006-01-02") != day {
			return "", false // 非 schedule_at 所在自然日
		}
		if sh.Before(atSh) {
			return "", false // 同自然日但时刻未到
		}
		return day, true
	default:
		return "", false
	}
}
