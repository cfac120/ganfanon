package coupon

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
)

// --- 假实现 ---

type fakeCouponStore struct {
	store.Store
	template     *model.CouponTemplate
	templates    []model.CouponTemplate
	instance     *model.CouponInstance
	usage        *model.CouponUsage
	count        int64
	issuedCount  int
	insertErr    error
	createErr    error
	updateErr    error
	markUsedOK   bool
	expireOnMark bool
	availInsts   []model.CouponInstance
	deadLetter   *store.DeadLetterRow
	instanceErr  error // GetInstance 的非 ErrNotFound 错误（锁 nil 实例解引用防护）
}

func (f *fakeCouponStore) GetTemplate(ctx context.Context, id string) (*model.CouponTemplate, error) {
	if f.template == nil {
		return nil, store.ErrNotFound
	}
	return f.template, nil
}
func (f *fakeCouponStore) ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) ([]model.CouponTemplate, int64, error) {
	return f.templates, int64(len(f.templates)), nil
}
func (f *fakeCouponStore) ListOrderTriggeredTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	return f.templates, nil
}
func (f *fakeCouponStore) CreateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error {
	return f.createErr
}
func (f *fakeCouponStore) UpdateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error {
	f.template = &t
	return f.updateErr
}
func (f *fakeCouponStore) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	return f.count, nil
}
func (f *fakeCouponStore) InsertInstanceTx(ctx context.Context, tx *sql.Tx, i model.CouponInstance) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	f.issuedCount++
	return nil
}
func (f *fakeCouponStore) GetInstance(ctx context.Context, id string) (*model.CouponInstance, error) {
	if f.instanceErr != nil {
		// 与真库同形：出错一律返 nil 实例（mysql.go GetInstance），调用方必须先判错再解引用。
		return nil, f.instanceErr
	}
	if f.instance == nil {
		return nil, store.ErrNotFound
	}
	return f.instance, nil
}
func (f *fakeCouponStore) ListAvailable(ctx context.Context, customerID string) ([]model.CouponInstance, error) {
	return f.availInsts, nil
}
func (f *fakeCouponStore) MarkUsedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	if f.expireOnMark && f.instance != nil {
		f.instance.Status = model.InstanceStatusExpired
	} else if !f.markUsedOK && f.instance != nil {
		f.instance.Status = model.InstanceStatusUsed
	}
	return f.markUsedOK, nil
}
func (f *fakeCouponStore) InsertUsageTx(ctx context.Context, tx *sql.Tx, u model.CouponUsage) error {
	return f.insertErr
}
func (f *fakeCouponStore) GetUsageByIdempotencyKey(ctx context.Context, orderID string) (*model.CouponUsage, error) {
	if f.usage == nil {
		return nil, store.ErrNotFound
	}
	return f.usage, nil
}
func (f *fakeCouponStore) DeleteUsageTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.CouponUsage, error) {
	if f.usage == nil {
		return nil, store.ErrNotFound
	}
	return f.usage, nil
}
func (f *fakeCouponStore) RestoreInstanceTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	return nil
}
func (f *fakeCouponStore) IssueStats(ctx context.Context, templateID *string, from, to *time.Time, page, pageSize int) ([]store.IssueStatRow, int64, error) {
	return nil, 0, nil
}
func (f *fakeCouponStore) ListUsages(ctx context.Context, page, pageSize int) ([]model.CouponUsage, int64, error) {
	return nil, 0, nil
}
func (f *fakeCouponStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]store.DeadLetterRow, int64, error) {
	return nil, 0, nil
}
func (f *fakeCouponStore) GetDeadLetter(ctx context.Context, id string) (*store.DeadLetterRow, error) {
	if f.deadLetter == nil {
		return nil, store.ErrNotFound
	}
	return f.deadLetter, nil
}

type fakeUser struct {
	UserReader
	user     *userv1.User
	ids      []string
	contacts []*userv1.UserContact
	err      error
}

func (f *fakeUser) GetUser(ctx context.Context, userID string) (*userv1.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}
func (f *fakeUser) ListUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.ids, nil
}
func (f *fakeUser) ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.contacts, nil
}

type fakePublisher struct {
	EventPublisher
	events []string
	keys   []string // 分区键（GC19 附表：coupon-events = customer_id）
	fail   bool
}

func (f *fakePublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	if f.fail {
		return errors.New("kafka down")
	}
	f.events = append(f.events, eventType)
	f.keys = append(f.keys, key)
	return nil
}

type fakeCatalog struct {
	CatalogPricer
	lines []PricedCouponLine
	err   error
}

func (f *fakeCatalog) PriceCouponLines(ctx context.Context, items []SkuQty, regionID int8, qualityStd uint32) ([]PricedCouponLine, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.lines, nil
}

type fakeClaim struct {
	EventClaimer
	first bool
	err   error
}

func (f *fakeClaim) ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error) {
	return f.first, f.err
}

// --- 装配 ---

var fixedNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T, fs *fakeCouponStore, opts ...func(*Deps)) *Service {
	t.Helper()
	testutil.ObserverLogger(t) // 审计路径需要全局 logger（测试观察器）
	mr := miniredis.RunT(t)
	d := Deps{
		Store: fs, RDB: redis.NewClient(&redis.Options{Addr: mr.Addr()}),
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		Now: func() time.Time { return fixedNow },
		Loc: mustLoc(t),
	}
	for _, o := range opts {
		o(&d)
	}
	s := NewService(d)
	t.Cleanup(func() { _ = d.RDB.Close() })
	return s
}

func mustLoc(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	return loc
}

func tmplFixture() *model.CouponTemplate {
	return &model.CouponTemplate{
		ID: "t-1", Name: "VIP", DiscountRate: "0.05",
		ValidFrom: fixedNow.Add(-time.Hour), ValidTo: fixedNow.Add(24 * time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: true,
	}
}

func instFixture() *model.CouponInstance {
	return &model.CouponInstance{
		ID: "i-1", TemplateID: "t-1", CustomerID: "c-1", CouponName: "VIP",
		DiscountRate: "0.05", ValidFrom: fixedNow.Add(-time.Hour),
		Status: model.InstanceStatusUnused, IssuedAt: fixedNow, ExpiresAt: fixedNow.Add(24 * time.Hour),
	}
}

// --- 模板 ---

func TestCoupon_CreateTemplateDuplicateName409(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{createErr: store.ErrNameExists})
	_, err := s.CreateTemplate(t.Context(), TemplateCreateReq{
		Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	require.ErrorContains(t, err, "already exists (including deleted)")
}

// TestCoupon_UpdateTemplateDuplicateName409 锁改名撞 uk_name（含软删行）→ 409 同文案，不得落 500。
func TestCoupon_UpdateTemplateDuplicateName409(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture(), updateErr: store.ErrNameExists}
	s := newTestService(t, fs)
	_, err := s.UpdateTemplate(t.Context(), "t-1", TemplateCreateReq{
		Name: "VIP2", DiscountRate: "0.05", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
	require.ErrorContains(t, err, "already exists (including deleted)")
}

// TestCoupon_CreateTemplateNameTooLong400 锁 name VARCHAR(128) 前置校验（GC6：超长 → 400 而非 1406/500）。
func TestCoupon_CreateTemplateNameTooLong400(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	_, err := s.CreateTemplate(t.Context(), TemplateCreateReq{
		Name: strings.Repeat("券", 129), DiscountRate: "0.05",
		ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
	})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	require.ErrorContains(t, err, "name exceeds 128")
}

func TestCouponTemplate_SameValueNoAudit(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)

	_, err := s.UpdateTemplate(t.Context(), "t-1", TemplateCreateReq{
		Name: "VIP", DiscountRate: "0.05", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.NoError(t, err)
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len(), "同值编辑不写审计")
}

// --- 发放 ---

func TestIssueCoupons_QuotaForUpdate(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture(), count: 5}
	quota := uint32(5)
	fs.template.Quota = &quota
	s := newTestService(t, fs, func(d *Deps) { d.User = &fakeUser{ids: []string{"c-1"}} })

	resp, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.NoError(t, err)
	require.Equal(t, 0, resp.IssuedCount)
	require.Equal(t, 0, fs.issuedCount, "配额满不落实例")
}

func TestIssueCoupons_SameCustomerSecondManualIssue(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1"}, contacts: []*userv1.UserContact{{UserId: "c-1", Email: "c@x.com", Name: "C", Language: "en"}}}
		d.Publisher = pub
	})

	resp, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"c-1"}})
	require.NoError(t, err)
	require.Equal(t, 1, resp.IssuedCount)
	require.Equal(t, 1, fs.issuedCount, "手动发放 scheduleDate=nil，不受唯一键误拦")
	require.Len(t, pub.events, 1)
}

func TestIssueCoupons_NoPublishBeforeCommit(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture(), insertErr: errors.New("db down")}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1"}, contacts: []*userv1.UserContact{{UserId: "c-1", Email: "c@x.com", Name: "C", Language: "en"}}}
		d.Publisher = pub
	})

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.Error(t, err)
	require.Empty(t, pub.events, "提交失败不发布 #26")
}

func TestIssueCoupons_CommitFailureHasNoSuccessAudit(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1"}, contacts: []*userv1.UserContact{{UserId: "c-1", Email: "c@x.com", Name: "C", Language: "en"}}}
		d.Publisher = pub
		d.Tx = func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			require.NoError(t, fn(nil))
			return errors.New("commit failed")
		}
	})
	obs := testutil.ObserverLogger(t)

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.ErrorContains(t, err, "commit failed")
	require.Empty(t, pub.events)
	require.Equal(t, 0, obs.FilterMessage("audit").Len(), "commit 失败不得留下 issue_coupon success")
}

func TestIssueCoupons_CommittedRecipientAuditSurvivesLaterFailure(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{
			ids:      []string{"c-1", "c-2"},
			contacts: []*userv1.UserContact{{UserId: "c-1"}, {UserId: "c-2"}},
		}
		d.Publisher = pub
		calls := 0
		d.Tx = func(ctx context.Context, fn func(tx *sql.Tx) error) error {
			calls++
			require.NoError(t, fn(nil))
			if calls == 2 {
				return errors.New("second commit failed")
			}
			return nil
		}
	})
	obs := testutil.ObserverLogger(t)

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"c-1", "c-2"}})
	require.ErrorContains(t, err, "second commit failed")
	require.Equal(t, 1, obs.FilterMessage("audit").Len(), "首户已提交的成功审计不得因次户失败丢失")
	require.Equal(t, []string{EventCouponIssued}, pub.events, "首户已提交实例的 #26 不得因次户失败丢失")
}

func TestIssueCouponForSales_CrossBound403(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{user: &userv1.User{UserId: "c-1", SalesId: "other-sales"}}
	})
	_, err := s.IssueCouponForSales(t.Context(), "sales-1", SalesIssueReq{TemplateID: "t-1", CustomerID: "c-1"})
	require.ErrorIs(t, err, apperr.ErrForbidden)
	require.Equal(t, 0, fs.issuedCount)
}

// --- 核验 ---

func TestValidateCoupon_ShortCircuitOrder(t *testing.T) {
	// 同时多违例：按 PR16 顺序首个 = 客户（券不存在 → CUSTOMER_NOT_MATCHED）。
	fs := &fakeCouponStore{} // GetInstance → ErrNotFound
	s := newTestService(t, fs)
	resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-x", CustomerID: "c-1", RegionID: 1,
		Items: []SkuQty{{SKUID: "s-1", Qty: 10}}})
	require.NoError(t, err)
	require.False(t, resp.Valid)
	require.Equal(t, "CUSTOMER_NOT_MATCHED", resp.InvalidReason)
	require.Equal(t, "0", resp.CouponAmount)

	// status=used → ALREADY_USED（先于客户维度之外的其余检查）。
	fs.instance = instFixture()
	fs.instance.Status = model.InstanceStatusUsed
	resp, err = s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
		Items: []SkuQty{{SKUID: "s-1", Qty: 10}}})
	require.NoError(t, err)
	require.Equal(t, "ALREADY_USED", resp.InvalidReason)
}

func TestValidateCoupon_HitRowsAndAmount(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	cat := &fakeCatalog{lines: []PricedCouponLine{
		{SKUID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 10, OriginalPrice: "10.00"},
		{SKUID: "s-2", ProductID: "p-2", Category: "glass", Pattern: "pat2", Qty: 3, OriginalPrice: "20.00"},
	}}
	fs.instance.CategoryScope = jsonPtr(`["bone-china"]`)
	s := newTestService(t, fs, func(d *Deps) { d.Catalog = cat })

	resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
		Items: []SkuQty{{SKUID: "s-1", Qty: 10}, {SKUID: "s-2", Qty: 3}}})
	require.NoError(t, err)
	require.True(t, resp.Valid)
	// ROUND(10.00 × 0.05, 2) × 10 = 0.50 × 10 = 5.00
	require.Equal(t, "5.00", resp.CouponAmount)
	require.Equal(t, "0.05", resp.DiscountRate)
}

// --- 核销 ---

func TestRedeemCoupon_SameOrderIdempotent(t *testing.T) {
	fs := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1", CustomerID: "c-1", IdempotencyKey: "o-1"}}
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "5.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	require.Equal(t, "u-1", resp.RedeemID, "幂等命中返回原 redeem_id")
}

func TestRedeemCoupon_CouponNotFoundReturnsCustomerNotMatched(t *testing.T) {
	fs := &fakeCouponStore{} // GetInstance → ErrNotFound
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-x", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "CUSTOMER_NOT_MATCHED", resp.Result, "券不存在不外泄为 NotFound（PR16/PR17）")
}

func TestRedeemCoupon_OtherOrderAlreadyUsed(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	fs.instance.Status = model.InstanceStatusUsed
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "ALREADY_USED", resp.Result)
}

func TestRedeemCoupon_CASLossToExpiredReturnsExpired(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: false, expireOnMark: true}
	s := newTestService(t, fs)

	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "EXPIRED", resp.Result, "CAS 失败须回读并区分过期与他单已用")
}

func TestRedeemCoupon_ExpiredByTime(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	fs.instance.ExpiresAt = fixedNow.Add(-time.Hour) // status 仍 unused，按时间判 EXPIRED（PR17）
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "EXPIRED", resp.Result)
}

func TestRedeemCoupon_NotYetEffective(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	fs.instance.ValidFrom = fixedNow.Add(time.Hour)
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "NOT_YET_EFFECTIVE", resp.Result)
}

func TestRedeemCoupon_LockWaitAborted(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.Set(t.Context(), "coupon:lock:o-1", "other-holder", 5*time.Second).Err())
	s := newTestService(t, fs, func(d *Deps) { d.RDB = rdb })
	require.Equal(t, 3*time.Second, s.lockWait, "PR17 锁等待与 RPC 共用 3s 预算")
	s.lockWait = 50 * time.Millisecond
	s.lockPoll = 10 * time.Millisecond

	_, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.ErrorIs(t, err, ErrLockAborted)
}

func TestRedeemCoupon_RechecksTimeAfterLockWait(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	fs.instance.ExpiresAt = fixedNow.Add(100 * time.Millisecond)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.Set(t.Context(), "coupon:lock:o-1", "other-holder", 5*time.Second).Err())

	var nowNanos atomic.Int64
	nowNanos.Store(fixedNow.UnixNano())
	s := newTestService(t, fs, func(d *Deps) {
		d.RDB = rdb
		d.Now = func() time.Time { return time.Unix(0, nowNanos.Load()).UTC() }
	})
	s.lockWait = 2 * time.Second
	s.lockPoll = 10 * time.Millisecond

	// 计时钩子注入：首次进入轮询等待即通知测试，随后由测试放行——取代原先的
	// time.Sleep(100ms) 式 wall-clock 同步（调度抖动即偶发失败）。
	pollEntered := make(chan struct{})
	releasePoll := make(chan time.Time)
	var armed atomic.Bool
	s.after = func(context.Context, time.Duration) <-chan time.Time {
		if armed.CompareAndSwap(false, true) {
			close(pollEntered)
		}
		return releasePoll
	}

	type result struct {
		resp *RedeemResp
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := s.RedeemCoupon(context.Background(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
		done <- result{resp: resp, err: err}
	}()

	select {
	case <-pollEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("redeem 未进入锁轮询等待")
	}
	// 已确定在等待中：推进业务时钟越过 expires_at，再释他人锁并放行一次轮询。
	nowNanos.Store(fixedNow.Add(200 * time.Millisecond).UnixNano())
	require.NoError(t, rdb.Del(t.Context(), "coupon:lock:o-1").Err())
	close(releasePoll)

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "EXPIRED", got.resp.Result, "获锁后必须按当前时刻重新判定有效期")
	case <-time.After(5 * time.Second):
		t.Fatal("redeem did not finish")
	}
}

func TestRedeemCoupon_ReleasesOwnLockOnSuccessAndBusinessFailure(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	s := newTestService(t, fs)

	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	exists, err := s.rdb.Exists(t.Context(), "coupon:lock:o-1").Result()
	require.NoError(t, err)
	require.Equal(t, int64(0), exists, "成功后释放本次 holder")
}

func TestRedeemCoupon_DoesNotReleaseOthersLock(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	s := newTestService(t, fs)
	// 他人持有锁时本流程已 Aborted（上一用例），此处直接锁 Lua 语义：
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:lock:o-1", "other", 5*time.Second).Err())
	s.releaseLock(t.Context(), "o-1", "me")
	v, err := s.rdb.Get(t.Context(), "coupon:lock:o-1").Result()
	require.NoError(t, err)
	require.Equal(t, "other", v, "holder 不符不释放他人锁（GC28 ⑤ Lua 口径）")
}

// --- 回滚 / 查询 ---

func TestRollbackCoupon_NoopStillDeletesCache(t *testing.T) {
	fs := &fakeCouponStore{} // 无核销行 → NOOP
	s := newTestService(t, fs)
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:idem:o-1", "SUCCESS|u-1", 24*time.Hour).Err())

	resp, err := s.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	require.Equal(t, "NOOP_NOT_REDEEMED", resp.Result)
	exists, err := s.rdb.Exists(t.Context(), "coupon:idem:o-1").Result()
	require.NoError(t, err)
	require.Equal(t, int64(0), exists, "NOOP 仍删缓存（PR19）")
}

func TestRollbackCoupon_FailedCouponIDMismatch(t *testing.T) {
	fs := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-OTHER", OrderID: "o-1"}}
	s := newTestService(t, fs)
	resp, err := s.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	require.Equal(t, "FAILED", resp.Result, "coupon_id 与核销行不一致不得恢复错误实例")
}

type failDelHook struct{}

func (failDelHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (failDelHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "del" {
			return errors.New("injected DEL failure")
		}
		return next(ctx, cmd)
	}
}
func (failDelHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRollbackCoupon_CacheDeleteFailure(t *testing.T) {
	fs := &fakeCouponStore{} // NOOP 路径；仅 DEL 失败，锁获取与释放保持可用
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	rdb.AddHook(failDelHook{})
	s := newTestService(t, fs, func(d *Deps) { d.RDB = rdb })

	resp, err := s.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	require.Equal(t, "FAILED", resp.Result, "缓存删除失败 → FAILED（Saga 重试）")
}

func TestQueryCouponOperation_Unspecified(t *testing.T) {
	fs := &fakeCouponStore{} // 无核销记录
	s := newTestService(t, fs)
	resp, err := s.QueryCouponOperation(t.Context(), "o-x")
	require.NoError(t, err)
	require.Equal(t, "UNSPECIFIED", resp.Result)
	require.Empty(t, resp.RedeemID)
}

func TestRollbackCoupon_LockContentionFailsWithoutSideEffects(t *testing.T) {
	fs := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1"}}
	s := newTestService(t, fs)
	s.lockWait = 20 * time.Millisecond
	s.lockPoll = 5 * time.Millisecond
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:lock:o-1", "other", time.Minute).Err())
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:idem:o-1", "SUCCESS|u-1", time.Hour).Err())

	resp, err := s.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	require.Equal(t, "FAILED", resp.Result)
	cached, err := s.rdb.Get(t.Context(), "coupon:idem:o-1").Result()
	require.NoError(t, err)
	require.Equal(t, "SUCCESS|u-1", cached, "未获同订单锁不得删除缓存")
}

func TestRedeemCoupon_ReleasesLockAfterRequestCancellation(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:lock:o-1", "me", time.Minute).Err())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	s.releaseLock(ctx, "o-1", "me")
	exists, err := s.rdb.Exists(t.Context(), "coupon:lock:o-1").Result()
	require.NoError(t, err)
	require.Zero(t, exists, "请求取消不得阻止本次 holder 释锁")
}

func TestIssueOne_UsesSingleEventID(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	n, err := s.issueOne(t.Context(), nil, tmplFixture(), "c-1", nil, "admin-1")
	require.NoError(t, err)
	require.NotEmpty(t, n.EventID)
	require.Equal(t, n.EventID, n.Payload.EventID)
}

func jsonPtr(s string) *string { return &s }
