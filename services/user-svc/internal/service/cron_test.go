package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cronStore 内嵌 store.Store，仅覆写快照路径的 ListSuppliersWithTags。
type cronStore struct {
	store.Store
	rows        []store.SupplierRow
	err         error
	markCreated bool
	markCalls   int
	markErr     error
}

func (m *cronStore) ListSuppliersWithTags(_ context.Context) ([]store.SupplierRow, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.rows, nil
}

func (m *cronStore) ListSuppliersWithTagsForSnapshotTx(_ context.Context, _ *sql.Tx) ([]store.SupplierRow, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.rows, nil
}

func (m *cronStore) MarkSupplierSnapshotRunTx(_ context.Context, _ *sql.Tx, _ string, _ time.Time) (bool, error) {
	m.markCalls++
	return m.markCreated, m.markErr
}

// supplierChangedFullPayloadArg 捕获 UserSupplierChanged outbox payload，
// 断言 full_snapshot=true 与 tags[]（U22 / S5 消费端重建依据）。
type supplierChangedFullPayloadArg struct {
	parsed struct {
		EventID      string `json:"event_id"`
		SupplierID   string `json:"supplier_id"`
		Status       string `json:"status"`
		FullSnapshot bool   `json:"full_snapshot"`
		Tags         []struct {
			Category        string `json:"category"`
			QualityStandard int    `json:"quality_standard"`
		} `json:"tags"`
	}
}

func (a *supplierChangedFullPayloadArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	if err := json.Unmarshal(b, &a.parsed); err != nil {
		return false
	}
	return a.parsed.SupplierID != ""
}

// TestCron_RunSnapshot_PublishesFullSnapshot U22：每日 00:00（Asia/Shanghai）
// 全量快照——status != pending_review 的全部供应商（含 disabled、含无标签）
// 单事务逐行写 UserSupplierChanged，full_snapshot=true 且携 tags[]。
func TestCron_RunSnapshot_PublishesFullSnapshot(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	st := &cronStore{markCreated: true, rows: []store.SupplierRow{
		{User: model.User{ID: "SUP-1", Name: "有标签", Status: model.UserStatusActive},
			Tags: []model.SupplierTag{{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: 3}}},
		{User: model.User{ID: "SUP-2", Name: "无标签", Status: model.UserStatusDisabled}},
	}}
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	cron := NewSupplierSnapshotCron(st, nil, func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, sqlDB, fn)
	})

	mock.ExpectBegin()
	pa1 := &supplierChangedFullPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", pa1, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	pa2 := &supplierChangedFullPayloadArg{}
	mock.ExpectExec("INSERT INTO outbox").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), "UserSupplierChanged", pa2, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	_, err = cron.runSnapshot(t.Context(), "2026-10-26", time.Now())
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet(), "全部供应商必须单事务逐行落 outbox")
	assert.Equal(t, 1, st.markCalls, "每个 run_date 必须先尝试占用唯一执行记录")

	assert.True(t, pa1.parsed.FullSnapshot, "快照事件 full_snapshot=true（U22）")
	assert.Equal(t, "SUP-1", pa1.parsed.SupplierID)
	require.Len(t, pa1.parsed.Tags, 1, "快照携 tags[] 供 S5 重建")
	assert.Equal(t, "porcelain", pa1.parsed.Tags[0].Category)
	assert.True(t, pa2.parsed.FullSnapshot, "无标签供应商同样进快照（含 disabled）")
	assert.Empty(t, pa2.parsed.Tags)
	assert.NotEmpty(t, recorded.FilterMessage("cron: supplier full snapshot published").All(),
		"快照完成必须记 INFO")
}

// TestCron_RunSnapshot_ListFails 列表查询失败 → 记 ERROR、不开事务（不中断进程）。
func TestCron_RunSnapshot_ListFails(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	st := &cronStore{markCreated: true, err: errors.New("db down")}
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	cron := NewSupplierSnapshotCron(st, nil, func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, sqlDB, fn)
	})
	mock.ExpectBegin()
	mock.ExpectRollback()

	_, err = cron.runSnapshot(t.Context(), "2026-10-26", time.Now())
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.NotEmpty(t, recorded.FilterMessage("cron: supplier full snapshot failed").All(),
		"列表失败必须记 ERROR")
}

// TestCron_RunSnapshot_AlreadyCompleted 当日唯一执行记录已存在 → 不写 outbox，
// 返回 published=false，由调度器标记当天完成。
func TestCron_RunSnapshot_AlreadyCompleted(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	st := &cronStore{
		markCreated: false,
		rows:        []store.SupplierRow{{User: model.User{ID: "SUP-1", Status: model.UserStatusActive}}},
	}
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	cron := NewSupplierSnapshotCron(st, nil, func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, sqlDB, fn)
	})

	mock.ExpectBegin()
	mock.ExpectCommit()
	published, err := cron.runSnapshot(t.Context(), "2026-10-26", time.Now())
	require.NoError(t, err)
	assert.False(t, published)
	require.NoError(t, mock.ExpectationsWereMet(), "唯一记录已存在时不得写快照事件")
	assert.Equal(t, 1, st.markCalls)
	assert.NotEmpty(t, recorded.FilterMessage("cron: supplier full snapshot already completed").All())
}

// TestCron_RunSnapshot_RetriesAfterFailure 执行记录事务失败后不得在进程内标记完成；
// 下一次调用仍可成功发布（U22 当日自愈）。
func TestCron_RunSnapshot_RetriesAfterFailure(t *testing.T) {
	testutil.ObserverLogger(t)
	st := &cronStore{
		markCreated: true,
		markErr:     errors.New("db down"),
		rows:        []store.SupplierRow{{User: model.User{ID: "SUP-1", Status: model.UserStatusActive}}},
	}
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	cron := NewSupplierSnapshotCron(st, nil, func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, sqlDB, fn)
	})

	mock.ExpectBegin()
	mock.ExpectRollback()
	published, err := cron.runSnapshot(t.Context(), "2026-10-26", time.Now())
	require.Error(t, err)
	assert.False(t, published)
	require.NoError(t, mock.ExpectationsWereMet())

	// 故障恢复后同一 run_date 重试成功
	st.markErr = nil
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	published, err = cron.runSnapshot(t.Context(), "2026-10-26", time.Now())
	require.NoError(t, err)
	assert.True(t, published)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestCron_LeaderLock_AcquireRenewRelease GC28 锁协议 + GC53 ⑥ 停机释放：
// SET NX PX 30s 抢锁；Lua 校验 holder 后续约；Lua 校验 holder 后释放；
// 非 holder 不得释放他人锁。
func TestCron_LeaderLock_AcquireRenewRelease(t *testing.T) {
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cron := NewSupplierSnapshotCron(&cronStore{}, rdb, nil)
	ctx := context.Background()

	// 抢锁：未持有 → renew 未命中 → SetNX 成功
	var leader atomic.Bool
	cron.tryAcquireOrRenew(ctx, &leader, "holder-A")
	assert.True(t, leader.Load(), "首个竞争者应抢到锁")
	assert.True(t, mr.Exists(cronLeaderLockKey), "锁键必须落 Redis")

	// 续约：holder 匹配 → 刷新 TTL
	cron.tryAcquireOrRenew(ctx, &leader, "holder-A")
	assert.True(t, leader.Load(), "持有者续约后仍为 leader")
	assert.Equal(t, cronLockTTL, mr.TTL(cronLeaderLockKey), "续约刷新 TTL 至 30s")

	// 第二个竞争者：renew 未命中 + SetNX 失败 → 非 leader
	cron.tryAcquireOrRenew(ctx, &leader, "holder-B")
	assert.False(t, leader.Load(), "锁被他人持有时不得成为 leader")

	// 停机释放：Lua 校验 holder 后 DEL
	cron.release("holder-A")
	assert.False(t, mr.Exists(cronLeaderLockKey), "stop 必须主动释放 leader 锁（GC53 ⑥）")

	// 非 holder 释放不得删他人锁
	require.NoError(t, rdb.Set(ctx, cronLeaderLockKey, "holder-C", cronLockTTL).Err())
	cron.release("holder-A")
	assert.True(t, mr.Exists(cronLeaderLockKey), "非 holder 不得释放他人锁（GC28）")
}

// TestCron_LeaderLock_RedisDownFailSafe Redis 故障 → leader 置 false 本轮跳过
// （GC28 ⑤：禁止无锁执行；持续不可用不中断进程）。
func TestCron_LeaderLock_RedisDownFailSafe(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cron := NewSupplierSnapshotCron(&cronStore{}, rdb, nil)

	mr.Close() // 断开 Redis
	var leader atomic.Bool
	leader.Store(true)
	cron.tryAcquireOrRenew(context.Background(), &leader, "holder-A")
	assert.False(t, leader.Load(), "Redis 故障必须放弃 leader（fail-safe）")
	assert.NotEmpty(t, recorded.FilterMessageSnippet("cron: renew leader lock failed").All(),
		"Redis 故障必须记 WARN（续约路径先于争锁）")
}

// TestCron_Start_Stop_ReleasesLock Start→stop 生命周期：stop 必须经 Lua 校验
// 释放本 holder 的锁（GC53 ⑥）；未持锁时 stop 不得误删他人锁。
func TestCron_Start_Stop_ReleasesLock(t *testing.T) {
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cron := NewSupplierSnapshotCron(&cronStore{}, rdb, nil)

	stop := cron.Start(context.Background())
	// 首 tick 在 10s 后——此处只验证 stop 不 panic 且不误删他人锁
	require.NoError(t, rdb.Set(context.Background(), cronLeaderLockKey, "other-holder", cronLockTTL).Err())
	stop()
	assert.True(t, mr.Exists(cronLeaderLockKey), "未持锁时 stop 不得删除他人锁")
}
