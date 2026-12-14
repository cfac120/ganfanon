package coupon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
)

// 本文件使用直接调用覆盖 race 口径；cron_test.go 的 synctest 用例继续负责假时钟节奏。
type directCronRedis struct {
	value     string
	setNXErr  error
	evalErr   error
	setNXCall int
	ops       []string
}

func (f *directCronRedis) SetNX(ctx context.Context, key string, value any, expiration time.Duration) *redis.BoolCmd {
	cmd := redis.NewBoolCmd(ctx)
	f.setNXCall++
	if f.setNXErr != nil {
		cmd.SetErr(f.setNXErr)
		return cmd
	}
	if f.value != "" {
		return cmd
	}
	f.value = value.(string)
	f.ops = append(f.ops, "setnx")
	cmd.SetVal(true)
	return cmd
}
func (f *directCronRedis) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	cmd := redis.NewCmd(ctx)
	if f.evalErr != nil {
		cmd.SetErr(f.evalErr)
		return cmd
	}
	holder := args[0].(string)
	if len(args) == 2 {
		f.ops = append(f.ops, "renew")
		if f.value == holder {
			cmd.SetVal(int64(1))
		} else {
			cmd.SetVal(int64(0))
		}
		return cmd
	}
	f.ops = append(f.ops, "release")
	if f.value == holder {
		f.value = ""
		cmd.SetVal(int64(1))
	}
	return cmd
}

type directCronStore struct {
	store.Store
	expiring    []model.CouponInstance
	schedulable []model.CouponTemplate
	issued      map[string]bool
	notified    map[string]bool
	eventIDs    map[string]string
	inserted    []model.CouponInstance
	listErr     error
	schedErr    error
	issuedErr   error
	insertErr   error
	flipErr     error
}

func (f *directCronStore) ListExpiringInstances(ctx context.Context, start, after time.Time, afterID string, limit int) ([]model.CouponInstance, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []model.CouponInstance
	for _, inst := range f.expiring {
		if f.notified[inst.ID] || (afterID != "" && (inst.ExpiresAt.Before(after) || (inst.ExpiresAt.Equal(after) && inst.ID <= afterID))) {
			continue
		}
		out = append(out, inst)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}
func (f *directCronStore) SetExpiryEventIDTx(ctx context.Context, tx *sql.Tx, id, eventID string) error {
	if f.eventIDs == nil {
		f.eventIDs = map[string]string{}
	}
	f.eventIDs[id] = eventID
	return nil
}
func (f *directCronStore) MarkExpiryNotifiedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	if f.notified == nil {
		f.notified = map[string]bool{}
	}
	f.notified[id] = true
	return nil
}
func (f *directCronStore) FlipExpired(ctx context.Context) (int64, error) { return 0, f.flipErr }
func (f *directCronStore) ListSchedulableTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	return f.schedulable, f.schedErr
}
func (f *directCronStore) ListIssuedCustomerIDsTx(ctx context.Context, tx *sql.Tx, templateID, date string) (map[string]bool, error) {
	return f.issued, f.issuedErr
}
func (f *directCronStore) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	return int64(len(f.inserted)), nil
}
func (f *directCronStore) InsertInstanceTx(ctx context.Context, tx *sql.Tx, inst model.CouponInstance) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.inserted = append(f.inserted, inst)
	if f.issued == nil {
		f.issued = map[string]bool{}
	}
	f.issued[inst.CustomerID] = true
	return nil
}

type directCronPublisher struct {
	expiring []CouponExpiringPayload
	issued   []CouponIssuedPayload
	fail     bool
}

func (f *directCronPublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	if f.fail {
		return errors.New("kafka down")
	}
	switch p := payload.(type) {
	case CouponExpiringPayload:
		f.expiring = append(f.expiring, p)
	case CouponIssuedPayload:
		f.issued = append(f.issued, p)
	}
	return nil
}

func newDirectCron(t *testing.T, fs *directCronStore, pub *directCronPublisher) *Cron {
	t.Helper()
	testutil.ObserverLogger(t)
	loc := mustLoc(t)
	svc := NewService(Deps{Store: fs, Publisher: pub, Tx: func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) }, Now: time.Now, Loc: loc})
	svc.user = &fakeUser{ids: []string{"c-1", "c-2"}}
	return NewCron(&directCronRedis{}, svc, nil, loc)
}

func TestCronDirect_StartStopAndLeaderFailures(t *testing.T) {
	c := newDirectCron(t, &directCronStore{}, &directCronPublisher{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stop := c.Start(ctx)
	stop()
	stop()

	rdb := c.rdb.(*directCronRedis)
	require.Contains(t, rdb.ops, "setnx")
	require.Contains(t, rdb.ops, "release")
	var leader atomic.Bool
	c.tryAcquireOrRenew(t.Context(), &leader, "holder")
	require.True(t, leader.Load())
	c.tryAcquireOrRenew(t.Context(), &leader, "holder")
	require.Contains(t, rdb.ops, "renew")
	rdb.evalErr = errors.New("redis down")
	c.tryAcquireOrRenew(t.Context(), &leader, "holder")
	require.False(t, leader.Load())
	rdb.evalErr = nil
	rdb.value = "other"
	c.tryAcquireOrRenew(t.Context(), &leader, "holder")
	require.False(t, leader.Load())
	rdb.setNXErr = errors.New("acquire failed")
	c.tryAcquireOrRenew(t.Context(), &leader, "holder")
	require.False(t, leader.Load())
	var disabled atomic.Bool
	c.leader = &disabled
	require.False(t, c.canRun(context.Background()))
	cancel()
	require.False(t, c.canRun(ctx))
}

func TestCronDirect_ExpiryDueAndPagination(t *testing.T) {
	fs := &directCronStore{}
	pub := &directCronPublisher{}
	c := newDirectCron(t, fs, pub)
	loc := mustLoc(t)
	day := time.Date(2026, 11, 2, 0, 30, 0, 0, loc)
	require.Empty(t, c.expiryDue(day.Add(-time.Minute), ""))
	require.Equal(t, "2026-11-02", c.expiryDue(day, ""))
	require.Empty(t, c.expiryDue(day.Add(time.Hour), "2026-11-02"))

	now := time.Now()
	for i := range 1001 {
		fs.expiring = append(fs.expiring, model.CouponInstance{ID: fmt.Sprintf("i-%04d", i), CustomerID: "c-1", ExpiresAt: now.Add(48 * time.Hour)})
	}
	c.runExpiryReminders(context.Background())
	require.Len(t, pub.expiring, 1001)
	require.Len(t, fs.notified, 1001)
}

func TestCronDirect_ExpiryFailures(t *testing.T) {
	fs := &directCronStore{listErr: errors.New("list failed")}
	c := newDirectCron(t, fs, &directCronPublisher{})
	c.runExpiryReminders(context.Background())
	require.Empty(t, fs.eventIDs)

	fs = &directCronStore{flipErr: errors.New("flip failed")}
	c = newDirectCron(t, fs, &directCronPublisher{})
	c.runExpiryReminders(context.Background())
	fs = &directCronStore{expiring: []model.CouponInstance{{ID: "i-1", CustomerID: "c-1", ExpiresAt: time.Now().Add(time.Hour)}}}
	pub := &directCronPublisher{fail: true}
	c = newDirectCron(t, fs, pub)
	c.runExpiryReminders(context.Background())
	require.Empty(t, fs.notified)
}

func TestCronDirect_ScheduledIssuesAndFailures(t *testing.T) {
	now := time.Now()
	mmdd := now.In(mustLoc(t)).Format("01-02")
	tpl := model.CouponTemplate{ID: "t-1", Name: "VIP", DiscountRate: "0.05", ValidFrom: now.Add(-time.Hour), ValidTo: now.Add(time.Hour), ScheduleType: model.ScheduleTypeYearly, ScheduleAt: &mmdd, TargetScope: model.TargetScopeAllCustomer, Enabled: true}
	fs := &directCronStore{schedulable: []model.CouponTemplate{tpl}}
	pub := &directCronPublisher{}
	c := newDirectCron(t, fs, pub)
	_, due := scheduledDue(tpl, now.In(mustLoc(t)))
	require.True(t, due)
	recipients, err := c.resolveScheduledRecipients(context.Background(), &tpl)
	require.NoError(t, err)
	require.Len(t, recipients, 2)
	c.runScheduledIssues(context.Background(), now)
	require.Len(t, fs.inserted, 2)
	require.Len(t, pub.issued, 2)
	c.runScheduledIssues(context.Background(), now)
	require.Len(t, fs.inserted, 2)

	for _, tc := range []struct {
		name    string
		fs      *directCronStore
		userErr error
	}{
		{name: "list", fs: &directCronStore{schedErr: errors.New("list")}},
		{name: "issued", fs: &directCronStore{schedulable: []model.CouponTemplate{tpl}, issuedErr: errors.New("issued")}},
		{name: "insert", fs: &directCronStore{schedulable: []model.CouponTemplate{tpl}, insertErr: errors.New("insert")}},
		{name: "directory", fs: &directCronStore{schedulable: []model.CouponTemplate{tpl}}, userErr: errors.New("directory")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newDirectCron(t, tc.fs, &directCronPublisher{})
			if tc.userErr != nil {
				c.svc.user = &fakeUser{err: tc.userErr}
			}
			c.runScheduledIssues(context.Background(), now)
			require.Empty(t, tc.fs.inserted)
		})
	}
}

func TestCronDirect_ScheduledRecipientsAndDueBranches(t *testing.T) {
	c := newDirectCron(t, &directCronStore{}, &directCronPublisher{})
	tpl := cmodelTemplate()
	tpl.TargetScope = model.TargetScopeCustomers
	tpl.CustomerScope = jsonPtr(`["c-1","ghost"]`)
	ids, err := c.resolveScheduledRecipients(t.Context(), &tpl)
	require.NoError(t, err)
	require.Equal(t, []string{"c-1"}, ids)
	tpl.CustomerScope = jsonPtr(`broken`)
	_, err = c.resolveScheduledRecipients(t.Context(), &tpl)
	require.Error(t, err)

	onceAt := "2026-11-02T10:00:00+08:00"
	tpl.ScheduleType = model.ScheduleTypeOnce
	tpl.ScheduleAt = &onceAt
	loc := mustLoc(t)
	_, due := scheduledDue(tpl, time.Date(2026, 11, 2, 9, 0, 0, 0, loc))
	require.False(t, due)
	_, due = scheduledDue(tpl, time.Date(2026, 11, 3, 9, 0, 0, 0, loc))
	require.False(t, due)
	tpl.ScheduleAt = nil
	_, due = scheduledDue(tpl, time.Now())
	require.False(t, due)
}
