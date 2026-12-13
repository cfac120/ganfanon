//go:build !race
// +build !race

// synctest bubble 与 -race 检测器不兼容（官方限制：durable goroutine 在 race 下必判竞态），
// race 构建（make test）跳过本文件，非 race 构建（组件⑤检查点）全量执行。

package coupon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
)

// fakeCronRedis 脚本桩：内存模拟 SetNX / Eval（bubble 内禁真实 IO）。
type fakeCronRedis struct {
	value      string
	setNXOK    bool
	setNXErr   error
	setNXCalls int      // 每次争锁尝试计数（GC28 ① 节奏断言用，不论成败）
	ops        []string // "setnx" / "renew" / "release"
}

func (f *fakeCronRedis) SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(ctx)
	f.setNXCalls++
	if f.setNXErr != nil {
		cmd.SetErr(f.setNXErr)
		return cmd
	}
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

// fakeCronStore 承载 cron 所需方法。
type fakeCronStore struct {
	store.Store
	expiring    []model.CouponInstance
	schedulable []model.CouponTemplate
	issued      map[string]bool
	notified    map[string]bool
	eventIDs    map[string]string
	inserted    []model.CouponInstance
}

func (f *fakeCronStore) ListExpiringInstances(ctx context.Context, windowStart time.Time, after time.Time, afterID string, limit int) ([]model.CouponInstance, error) {
	var out []model.CouponInstance
	for _, i := range f.expiring {
		if f.notified[i.ID] {
			continue
		}
		if afterID != "" && (i.ExpiresAt.Before(after) || (i.ExpiresAt.Equal(after) && i.ID <= afterID)) {
			continue
		}
		out = append(out, i)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}
func (f *fakeCronStore) SetExpiryEventIDTx(ctx context.Context, tx *sql.Tx, id, eventID string) error {
	if f.eventIDs == nil {
		f.eventIDs = map[string]string{}
	}
	f.eventIDs[id] = eventID
	return nil
}
func (f *fakeCronStore) MarkExpiryNotifiedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	if f.notified == nil {
		f.notified = map[string]bool{}
	}
	f.notified[id] = true
	return nil
}
func (f *fakeCronStore) FlipExpired(ctx context.Context) (int64, error) { return 0, nil }
func (f *fakeCronStore) ListSchedulableTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	return f.schedulable, nil
}
func (f *fakeCronStore) ListIssuedCustomerIDsTx(ctx context.Context, tx *sql.Tx, templateID, scheduleDate string) (map[string]bool, error) {
	return f.issued, nil
}
func (f *fakeCronStore) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	return int64(len(f.inserted)), nil
}
func (f *fakeCronStore) InsertInstanceTx(ctx context.Context, tx *sql.Tx, i model.CouponInstance) error {
	f.inserted = append(f.inserted, i)
	if i.ScheduleDate != nil {
		if f.issued == nil {
			f.issued = map[string]bool{}
		}
		f.issued[i.CustomerID] = true // 与真库同语义：写入即计入「已覆盖」
	}
	return nil
}

type fakeCronPublisher struct {
	EventPublisher
	expiring  []CouponExpiringPayload
	issued    []IssuedNotification
	fail      bool
	onPublish func()
}

func (f *fakeCronPublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	if f.fail {
		return errors.New("kafka down")
	}
	switch p := payload.(type) {
	case CouponExpiringPayload:
		f.expiring = append(f.expiring, p)
	case CouponIssuedPayload:
		f.issued = append(f.issued, IssuedNotification{EventID: p.EventID, Payload: p})
	}
	if f.onPublish != nil {
		f.onPublish()
	}
	return nil
}

func newCron(t *testing.T, rdb cronRedis, fs *fakeCronStore, pub *fakeCronPublisher) *Cron {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	svc := NewService(Deps{
		Store: fs, RDB: nil, Publisher: pub,
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		Now: time.Now, // bubble 内 time.Now 即假时钟
		Loc: loc,
	})
	return NewCron(rdb, svc, nil, loc)
}

func expiringFixture() model.CouponInstance {
	return model.CouponInstance{
		ID: "i-1", TemplateID: "t-1", CustomerID: "c-1", CouponName: "VIP",
		DiscountRate: "0.05", ValidFrom: fixedNow.Add(-time.Hour),
		Status: model.InstanceStatusUnused, IssuedAt: fixedNow, ExpiresAt: fixedNow.Add(48 * time.Hour),
	}
}

// TestCron_LeaderAcquireRenewRelease 锁 GC28 ①②⑤：SETNX 成功 → 10s 续约 → stop 时 Lua 校验释放。
func TestCron_LeaderAcquireRenewRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{setNXOK: true}
		fs := &fakeCronStore{}
		c := newCron(t, rdb, fs, &fakeCronPublisher{})
		stop := c.Start(context.Background())

		synctest.Wait()
		require.Contains(t, rdb.ops, "setnx")
		time.Sleep(25 * time.Second) // 越过两次续约
		synctest.Wait()
		stop()
		synctest.Wait()
		require.Contains(t, rdb.ops, "renew", "10s 续约")
		require.Contains(t, rdb.ops, "release", "stop 时 Lua 释放")
		require.Empty(t, rdb.value)
	})
}

// TestCron_NoLockSkipsTask 锁 GC28 ①⑤：未抢到锁时任务不执行（禁无锁执行），
// 但**争锁按 10s 节奏持续重试**——非持有者不得因一次抢锁失败就永久退出（故障切换 ≤40s）。
func TestCron_NoLockSkipsTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{value: "other-instance"}
		fs := &fakeCronStore{expiring: []model.CouponInstance{expiringFixture()}}
		pub := &fakeCronPublisher{}
		c := newCron(t, rdb, fs, pub)
		stop := c.Start(context.Background())
		time.Sleep(130 * time.Second)
		synctest.Wait()
		require.Empty(t, pub.expiring, "非 leader 不发 #25")
		require.Greater(t, rdb.setNXCalls, 10, "10s 节奏持续争锁（130s 内至少 13 次）")
		stop()
		synctest.Wait()
	})
}

// TestCron_LeaderTakeover 锁 GC28 ①：原 leader 锁消失（TTL 过期 / 原持有者宕机）后，
// 非持有者副本在下一轮争锁即接管并开始执行任务——不得要求重启进程。
func TestCron_LeaderTakeover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{value: "other-instance"}
		tpl := model.CouponTemplate{
			ID: "t-1", Name: "VIP", DiscountRate: "0.05",
			ValidFrom: time.Now().Add(-time.Hour), ValidTo: time.Now().Add(24 * time.Hour),
			ScheduleType: model.ScheduleTypeYearly, ScheduleAt: new(time.Now().Format("01-02")),
			TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: true,
		}
		fs := &fakeCronStore{schedulable: []model.CouponTemplate{tpl}, issued: map[string]bool{}}
		pub := &fakeCronPublisher{}
		svc := newCronSvc(t, fs, pub)
		svc.user = &fakeUser{ids: []string{"c-1"}}
		c := NewCron(rdb, svc, nil, mustLoc(t))

		stop := c.Start(context.Background())
		time.Sleep(70 * time.Second) // 越过一个任务 tick：仍未抢到锁 → 不发放
		synctest.Wait()
		require.Empty(t, fs.inserted, "未接管前不执行任务")

		rdb.value = ""               // 原 leader 锁过期
		time.Sleep(70 * time.Second) // 争锁（≤10s）+ 下一个任务 tick（≤60s）
		synctest.Wait()
		require.Len(t, fs.inserted, 1, "接管后按 60s 周期发放")
		stop()
		synctest.Wait()
	})
}

// TestCron_ExpiryScanOncePerDay 锁任务 A：00:30 后当日跑一次（lastRunDay），成功回写
// expiry_notified_at；次日窗口内已通知不再发。
func TestCron_ExpiryScanOncePerDay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{setNXOK: true}
		fs := &fakeCronStore{expiring: []model.CouponInstance{expiringFixture()}}
		pub := &fakeCronPublisher{}
		c := newCron(t, rdb, fs, pub)

		// bubble 继承真实时刻；若尚在 00:30 前，先推进到当日 00:31，确保测试必定执行任务。
		now := time.Now().In(mustLoc(t))
		if now.Hour() == 0 && now.Minute() < 30 {
			target := time.Date(now.Year(), now.Month(), now.Day(), 0, 31, 0, 0, now.Location())
			time.Sleep(time.Until(target))
		}
		stop := c.Start(context.Background())
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.NotEmpty(t, pub.expiring, "首次日窗口必须实际执行")
		require.True(t, fs.notified["i-1"], "成功后回写 expiry_notified_at")

		n := len(pub.expiring)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Equal(t, n, len(pub.expiring), "同日不重发")
		stop()
		synctest.Wait()
	})
}

// TestCron_ExpiryRetryKeepsEventID 锁 PR10：首次发布失败 → 不回写；次日补发 event_id 相同。
func TestCron_ExpiryRetryKeepsEventID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{setNXOK: true}
		fs := &fakeCronStore{expiring: []model.CouponInstance{expiringFixture()}}
		pub := &fakeCronPublisher{fail: true}
		c := newCron(t, rdb, fs, pub)
		stop := c.Start(context.Background())
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		// 失败路径不回写 notified、eventID 已首生成落库
		require.NotEmpty(t, fs.eventIDs["i-1"], "首次发布前持久化稳定 event_id")
		require.Empty(t, fs.notified["i-1"])

		pub.fail = false
		time.Sleep(25 * time.Hour) // 次日窗口
		synctest.Wait()
		require.NotEmpty(t, pub.expiring)
		require.Equal(t, fs.eventIDs["i-1"], pub.expiring[0].EventID, "补发复用同一 event_id")
		stop()
		synctest.Wait()
	})
}

// TestScheduledDue_Once 锁 PR14 ① once 三例（表驱动）。
func TestScheduledDue_Once(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	tpl := model.CouponTemplate{ScheduleType: model.ScheduleTypeOnce, ScheduleAt: new("2026-11-02T10:00:00+08:00")}
	cases := []struct {
		name string
		now  time.Time
		due  bool
		day  string
	}{
		{"before", time.Date(2026, 11, 2, 9, 0, 0, 0, loc), false, ""},
		{"same day after", time.Date(2026, 11, 2, 10, 0, 0, 0, loc), true, "2026-11-02"},
		{"next day", time.Date(2026, 11, 3, 8, 0, 0, 0, loc), false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			day, due := scheduledDue(tpl, tc.now)
			require.Equal(t, tc.due, due)
			require.Equal(t, tc.day, day)
		})
	}
}

// TestScheduledDue_YearlyAndMissed 锁 yearly MM-DD 当日匹配与错过不补发。
func TestScheduledDue_YearlyAndMissed(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	yearly := model.CouponTemplate{ScheduleType: model.ScheduleTypeYearly, ScheduleAt: new("11-02")}
	day, due := scheduledDue(yearly, time.Date(2026, 11, 2, 8, 0, 0, 0, loc))
	require.True(t, due)
	require.Equal(t, "2026-11-02", day)

	// 错过计划发放日不补发
	_, due = scheduledDue(yearly, time.Date(2026, 11, 3, 8, 0, 0, 0, loc))
	require.False(t, due)

	once := model.CouponTemplate{ScheduleType: model.ScheduleTypeOnce, ScheduleAt: new("2026-11-01T10:00:00+08:00")}
	_, due = scheduledDue(once, time.Date(2026, 11, 2, 8, 0, 0, 0, loc))
	require.False(t, due, "once 错过发放日不补发")
}

// TestCron_YearlyScheduledIssue 锁任务 B：MM-DD 匹配当日发放、覆盖后不再发、#26 提交后发布。
func TestCron_YearlyScheduledIssue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{setNXOK: true}
		tpl := model.CouponTemplate{
			ID: "t-1", Name: "VIP", DiscountRate: "0.05",
			ValidFrom: time.Now().Add(-time.Hour), ValidTo: time.Now().Add(24 * time.Hour),
			ScheduleType: model.ScheduleTypeYearly, ScheduleAt: new(time.Now().Format("01-02")),
			TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: true,
		}
		fs := &fakeCronStore{schedulable: []model.CouponTemplate{tpl}, issued: map[string]bool{}}
		pub := &fakeCronPublisher{}
		svc := newCronSvc(t, fs, pub)
		svc.user = &fakeUser{ids: []string{"c-1"}}
		c := NewCron(rdb, svc, nil, mustLoc(t))

		stop := c.Start(context.Background())
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Len(t, fs.inserted, 1, "发放一实例")
		require.Len(t, pub.issued, 1, "提交后发布 #26")
		require.Equal(t, time.Now().In(mustLoc(t)).Format("2006-01-02"), *fs.inserted[0].ScheduleDate) // bubble 基准日

		// 覆盖全部接收人后不再发
		fs.issued["c-1"] = true
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Len(t, fs.inserted, 1)
		stop()
		synctest.Wait()
	})
}

func newCronSvc(t *testing.T, fs store.Store, pub EventPublisher) *Service {
	t.Helper()
	testutil.BubbleSafeLogger(t)
	return NewService(Deps{
		Store: fs, Publisher: pub,
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		Now: time.Now,
		Loc: mustLoc(t),
	})
}

// TestCron_AuditUserDash 锁 L26：定时任务审计 user_id = "-"（不得伪造 JWT 身份）。
func TestCron_AuditUserDash(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rdb := &fakeCronRedis{setNXOK: true}
		tpl := model.CouponTemplate{
			ID: "t-1", Name: "VIP", DiscountRate: "0.05",
			ValidFrom: time.Now().Add(-time.Hour), ValidTo: time.Now().Add(24 * time.Hour),
			ScheduleType: model.ScheduleTypeYearly, ScheduleAt: new(time.Now().Format("01-02")),
			TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: true,
		}
		fs := &fakeCronStore{schedulable: []model.CouponTemplate{tpl}, issued: map[string]bool{}}
		svc := newCronSvc(t, fs, &fakeCronPublisher{})
		obs := testutil.ObserverLogger(t) // 覆盖 BubbleSafeLogger（bubble 无文件 logger 依赖，观察器安全）
		svc.user = &fakeUser{ids: []string{"c-1"}}
		c := NewCron(rdb, svc, nil, mustLoc(t))

		stop := c.Start(context.Background())
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		stop()
		synctest.Wait()

		entries := obs.FilterMessage("audit")
		require.NotEmpty(t, entries.All())
		require.Equal(t, "-", entries.All()[0].ContextMap()["user_id"], "定时任务审计 user_id=-")
	})
}

func TestCron_ExpiryProcessesAllPages(t *testing.T) {
	fs := &fakeCronStore{}
	for i := 0; i < 1001; i++ {
		inst := expiringFixture()
		inst.ID = fmt.Sprintf("i-%04d", i)
		fs.expiring = append(fs.expiring, inst)
	}
	pub := &fakeCronPublisher{}
	c := newCron(t, &fakeCronRedis{}, fs, pub)

	c.runExpiryReminders(context.Background())
	require.Len(t, pub.expiring, 1001, "每日窗口必须 keyset 扫完，不得只处理首页 1000 条")
}

func TestCron_ExpiryStopsAfterLeadershipLoss(t *testing.T) {
	fs := &fakeCronStore{expiring: []model.CouponInstance{expiringFixture(), expiringFixture(), expiringFixture()}}
	for i := range fs.expiring {
		fs.expiring[i].ID = fmt.Sprintf("i-%d", i)
	}
	pub := &fakeCronPublisher{}
	c := newCron(t, &fakeCronRedis{}, fs, pub)
	var leader atomic.Bool
	leader.Store(true)
	c.leader = &leader
	pub.onPublish = func() { leader.Store(false) }

	c.runExpiryReminders(context.Background())
	require.Len(t, pub.expiring, 1, "续约失败/失锁后不得继续发布本轮剩余提醒")
}

func TestCron_ScheduledCustomersIntersectActiveDirectory(t *testing.T) {
	svc := newCronSvc(t, &fakeCronStore{}, &fakeCronPublisher{})
	svc.user = &fakeUser{ids: []string{"c-1", "c-3"}}
	c := NewCron(nil, svc, nil, mustLoc(t))
	tpl := tmplFixture()
	tpl.TargetScope = model.TargetScopeCustomers
	tpl.CustomerScope = jsonPtr(`["c-1","c-2"]`)

	ids, err := c.resolveScheduledRecipients(t.Context(), tpl)
	require.NoError(t, err)
	require.Equal(t, []string{"c-1"}, ids, "定时 customers = 全量 active ∩ customer_scope")
}
