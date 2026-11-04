package coupon

import (
	"context"
	"database/sql"
	"errors"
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

// --- 模板其余分支 ---

func TestCreateTemplate_SuccessAndAudit(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	obs := testutil.ObserverLogger(t)
	resp, err := s.CreateTemplate(t.Context(), TemplateCreateReq{
		Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.NoError(t, err)
	require.Equal(t, "VIP", resp.Name)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestCreateTemplate_InvalidRate(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	base := TemplateCreateReq{Name: "VIP", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: new(true)}
	for _, rate := range []string{"0", "1", "1.5", "abc", "0.0001", "0.9999"} {
		base.DiscountRate = rate
		_, err := s.CreateTemplate(t.Context(), base)
		require.ErrorIs(t, err, apperr.ErrInvalidParam, "rate=%s", rate)
	}
}

func TestCreateTemplate_InvalidScheduleAt(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	base := TemplateCreateReq{Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: new(true)}

	base.ScheduleType = model.ScheduleTypeOnce
	base.ScheduleAt = nil
	_, err := s.CreateTemplate(t.Context(), base)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	base.ScheduleAt = new("not-a-time")
	_, err = s.CreateTemplate(t.Context(), base)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	base.ScheduleType = model.ScheduleTypeYearly
	base.ScheduleAt = new("12-01")
	_, err = s.CreateTemplate(t.Context(), base)
	require.NoError(t, err)

	base.ScheduleAt = new("12-99")
	_, err = s.CreateTemplate(t.Context(), base)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestCreateTemplate_InvalidScopes(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	base := TemplateCreateReq{Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: new(true)}
	base.CategoryScope = []string{"nope"}
	_, err := s.CreateTemplate(t.Context(), base)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	base.CategoryScope = nil
	base.RegionScope = []int8{99}
	_, err = s.CreateTemplate(t.Context(), base)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestUpdateTemplate_ChangeAndAudit(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t) // 覆盖装配观察器：断言只计本测试操作
	_, err := s.UpdateTemplate(t.Context(), "t-1", TemplateCreateReq{
		Name: "VIP2", DiscountRate: "0.10", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.NoError(t, err)
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestDeleteTemplate_AlreadyDisabledNoAudit(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	fs.template.Enabled = false
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t)
	require.NoError(t, s.DeleteTemplate(t.Context(), "t-1"))
	require.Equal(t, 0, obs.FilterMessageSnippet("audit").Len())
}

func TestDeleteTemplate_SoftDelete(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs)
	obs := testutil.ObserverLogger(t) // 覆盖装配观察器
	require.NoError(t, s.DeleteTemplate(t.Context(), "t-1"))
	require.Equal(t, 1, obs.FilterMessage("audit").Len())
}

func TestListTemplates(t *testing.T) {
	fs := &fakeCouponStore{templates: []model.CouponTemplate{*tmplFixture()}}
	s := newTestService(t, fs)
	resp, err := s.ListTemplates(t.Context(), true, 1, 20)
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
	require.Equal(t, int64(1), resp.Total)
}

// --- 发放其余分支 ---

func TestIssueCoupons_TemplateNotFound404(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-x"})
	require.ErrorIs(t, err, apperr.ErrNotFound)
}

func TestIssueCoupons_DisabledOrExpired409(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs)
	fs.template.Enabled = false
	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)

	fs.template.Enabled = true
	fs.template.ValidTo = fixedNow.Add(-time.Hour)
	_, err = s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
}

func TestIssueCoupons_AllInvalidCustomerIDs400(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{contacts: []*userv1.UserContact{}} // 全部未命中
	})
	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"ghost-1"}})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "SV104：全无效 400")
	require.Equal(t, 0, fs.issuedCount)
}

// TestIssueCoupons_InvalidSkippedWarn 锁 §9.2 该行的清单校验口径（唯一登记处）：
// **存在性**由 ListUsersByIDs、**角色与 active** 由 ListUserIDsByRole("customer") 求交集承担；
// 两类无效项均跳过 + WARN，有效项照发，全部无效 400。
func TestIssueCoupons_InvalidSkippedWarn(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{
			// 存在性目录：c-1 与 sup-1 存在，ghost-1 不存在
			contacts: []*userv1.UserContact{{UserId: "c-1", Email: "c@x.com"}, {UserId: "sup-1", Email: "s@x.com"}},
			// 角色目录（仅 active customer）：sup-1 为供应商，不在其内
			ids: []string{"c-1"},
		}
	})
	obs := testutil.ObserverLogger(t)
	resp, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"c-1", "ghost-1", "sup-1", "c-1"}})
	require.NoError(t, err)
	require.Equal(t, 1, resp.IssuedCount, "无效跳过 + WARN，有效照发；请求内重复项只发一张")
	require.Len(t, resp.CouponIDs, 1, "coupon_ids = 本次新建的实例 ID（供 AD57 回填）")
	require.Equal(t, 1, obs.FilterMessageSnippet("unknown customer id skipped").Len(), "不存在的 id")
	require.Equal(t, 1, obs.FilterMessageSnippet("non-customer or inactive id skipped").Len(), "非 customer 角色的 id")

	// 全部无效 → 400 不发放（PR14 ③）
	_, err = s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"ghost-1", "sup-1"}})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestIssueCoupons_TargetScopeCustomersRequiresList(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	fs.template.TargetScope = model.TargetScopeCustomers
	s := newTestService(t, fs)
	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

func TestIssueCoupons_RegionScopeMergeDedupe(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	fs.template.TargetScope = model.TargetScopeRegion
	fs.template.RegionScope = jsonPtr(`[1,2]`)
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1", "c-2"}} // 两区域同清单 → 合并去重
	})
	resp, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.NoError(t, err)
	require.Equal(t, 2, resp.IssuedCount)
}

// TestIssueCoupons_DirectoryUnavailable503 锁 PR14 ③ / §9.2 `POST /admin/coupons/issue` 行：
// 管理手动发放的目录调用**任一**失败一律 503 且不落任何实例——即使上游返的是 504 / 500 形态的
// 错误也必须收敛（按 gRPC 原码透传会让同端点的显式清单分支与 target_scope 分支口径分叉）。
// 输入刻意用**非 503** 的错误：喂 ErrServiceUnavailable 再断言 ErrServiceUnavailable 属永真断言，
// 只能证明透传、不能证明映射。
func TestIssueCoupons_DirectoryUnavailable503(t *testing.T) {
	for _, tc := range []struct {
		name        string
		scope       string
		regionScope string
		userErr     error
	}{
		{"all_customer 超时（504 形态）", model.TargetScopeAllCustomer, "", apperr.ErrStatusGatewayTimeout},
		{"all_customer 内部错（500 形态）", model.TargetScopeAllCustomer, "", apperr.ErrInternal},
		{"all_customer 未经映射的原始 error", model.TargetScopeAllCustomer, "", errors.New("directory down")},
		{"region 超时（504 形态）", model.TargetScopeRegion, `[1,2]`, apperr.ErrStatusGatewayTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeCouponStore{template: tmplFixture()}
			fs.template.TargetScope = tc.scope
			if tc.regionScope != "" {
				fs.template.RegionScope = jsonPtr(tc.regionScope)
			}
			s := newTestService(t, fs, func(d *Deps) { d.User = &fakeUser{err: tc.userErr} })

			_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
			require.ErrorIs(t, err, apperr.ErrServiceUnavailable, "目录调用任一失败 → 503")
			require.Equal(t, 0, fs.issuedCount, "且不落任何实例")
		})
	}
}

// TestIssueCoupons_NonDirectoryErrorNotCollapsed 锁反向断言：target_scope 非法等非目录错误
// 不得被收敛成 503（否则入参错误会污染服务端故障告警面）。
func TestIssueCoupons_NonDirectoryErrorNotCollapsed(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	fs.template.TargetScope = "bogus_scope"
	s := newTestService(t, fs)

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "非目录错误保持原口径")
	require.NotErrorIs(t, err, apperr.ErrServiceUnavailable)
	require.Equal(t, 0, fs.issuedCount)
}

func TestIssueCouponForSales_NotFoundAndUnavailable(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) { d.User = &fakeUser{err: apperr.ErrNotFound} })
	_, err := s.IssueCouponForSales(t.Context(), "s-1", SalesIssueReq{TemplateID: "t-1", CustomerID: "c-x"})
	require.ErrorIs(t, err, apperr.ErrNotFound)

	s = newTestService(t, fs, func(d *Deps) { d.User = &fakeUser{err: apperr.ErrServiceUnavailable} })
	_, err = s.IssueCouponForSales(t.Context(), "s-1", SalesIssueReq{TemplateID: "t-1", CustomerID: "c-1"})
	require.ErrorIs(t, err, apperr.ErrServiceUnavailable)
	require.Equal(t, 0, fs.issuedCount)
}

func TestIssueCouponForSales_Success(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{user: &userv1.User{UserId: "c-1", SalesId: "s-1"}}
		d.Publisher = pub
	})
	resp, err := s.IssueCouponForSales(t.Context(), "s-1", SalesIssueReq{TemplateID: "t-1", CustomerID: "c-1"})
	require.NoError(t, err)
	require.NotEmpty(t, resp.CouponID)
	require.Len(t, pub.events, 1)
}

// --- 核验其余分支 ---

func TestValidateCoupon_RegionNotMatched(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	fs.instance.RegionScope = jsonPtr(`[2]`)
	s := newTestService(t, fs)
	resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.NoError(t, err)
	require.Equal(t, "REGION_NOT_MATCHED", resp.InvalidReason)
}

// TestValidateCoupon_RegionScopeFailClosed 锁 PR16：空数组与非法 JSON 快照均不得跳过区域校验。
func TestValidateCoupon_RegionScopeFailClosed(t *testing.T) {
	for _, scope := range []string{`[]`, `not-json`} {
		t.Run(scope, func(t *testing.T) {
			fs := &fakeCouponStore{instance: instFixture()}
			fs.instance.RegionScope = jsonPtr(scope)
			s := newTestService(t, fs)
			resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
				Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
			require.NoError(t, err)
			require.False(t, resp.Valid)
			require.Equal(t, "REGION_NOT_MATCHED", resp.InvalidReason)
			require.Equal(t, "0.05", resp.DiscountRate)
		})
	}
}

func TestValidateCoupon_ValidityBranches(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	s := newTestService(t, fs)
	fs.instance.ValidFrom = fixedNow.Add(time.Hour)
	resp, _ := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.Equal(t, "NOT_YET_EFFECTIVE", resp.InvalidReason)

	fs.instance.ValidFrom = fixedNow.Add(-2 * time.Hour)
	fs.instance.ExpiresAt = fixedNow.Add(-time.Hour)
	resp, _ = s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.Equal(t, "EXPIRED", resp.InvalidReason)
}

func TestValidateCoupon_CategoryPatternMinQty(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	cat := &fakeCatalog{lines: []PricedCouponLine{{SKUID: "s-1", ProductID: "p-1", Category: "glass", Pattern: "pat", Qty: 2, OriginalPrice: "10.00"}}}
	fs.instance.CategoryScope = jsonPtr(`["bone-china"]`)
	s := newTestService(t, fs, func(d *Deps) { d.Catalog = cat })
	resp, _ := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 2}}})
	require.Equal(t, "CATEGORY_NOT_MATCHED", resp.InvalidReason)

	fs.instance.CategoryScope = nil
	fs.instance.Pattern = new("other")
	resp, _ = s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 2}}})
	require.Equal(t, "PATTERN_NOT_MATCHED", resp.InvalidReason)

	fs.instance.Pattern = nil
	mq := uint32(10)
	fs.instance.MinOrderQty = &mq
	resp, _ = s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 2}}})
	require.Equal(t, "MIN_QTY_NOT_MET", resp.InvalidReason)
}

func TestValidateCoupon_ExpiredStatus(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	fs.instance.Status = model.InstanceStatusExpired
	s := newTestService(t, fs)
	resp, _ := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.Equal(t, "EXPIRED", resp.InvalidReason)
}

// --- 核销其余分支 ---

func TestRedeemCoupon_CacheHit(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	s := newTestService(t, fs)
	require.NoError(t, s.rdb.Set(t.Context(), "coupon:idem:o-1", "SUCCESS|u-9", 24*time.Hour).Err())
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	require.Equal(t, "u-9", resp.RedeemID, "缓存命中直接返回（不经 DB 路径）")
}

func TestRedeemCoupon_SuccessPath(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "5.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	require.NotEmpty(t, resp.RedeemID)
	cached, err := s.rdb.Get(t.Context(), "coupon:idem:o-1").Result()
	require.NoError(t, err)
	require.Equal(t, "SUCCESS|"+resp.RedeemID, cached)
}

func TestRedeemCoupon_ConcurrentMarkLost(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: false} // CAS rows=0 → 并发败者
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "ALREADY_USED", resp.Result)
}

func TestRedeemCoupon_DuplicateRedeemReread(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true, insertErr: store.ErrDuplicateRedeem}
	fs.usage = &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1", CustomerID: "c-1", IdempotencyKey: "o-1"}
	s := newTestService(t, fs)
	resp, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	require.Equal(t, "u-1", resp.RedeemID, "1062 → 幂等回读原 redeem_id")
}

// --- 回滚 / 查询 / 客户侧 / 统计 / 死信 ---

func TestRollbackCoupon_SuccessRestores(t *testing.T) {
	fs := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1"}}
	s := newTestService(t, fs)
	resp, err := s.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	require.Equal(t, "ROLLED_BACK", resp.Result)
}

func TestQueryCouponOperation_Success(t *testing.T) {
	fs := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1"}}
	s := newTestService(t, fs)
	resp, err := s.QueryCouponOperation(t.Context(), "o-1")
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", resp.Result)
	require.Equal(t, "u-1", resp.RedeemID)
}

func TestListAvailable_MapsSnapshot(t *testing.T) {
	fs := &fakeCouponStore{availInsts: []model.CouponInstance{*instFixture()}}
	s := newTestService(t, fs)
	items, err := s.ListAvailable(t.Context(), "c-1")
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "i-1", items[0].CouponID)
	require.Equal(t, "VIP", items[0].Name)
}

func TestCouponStats(t *testing.T) {
	fs := &fakeCouponStore{}
	s := newTestService(t, fs)
	// fakeStore 未实现 IssueStats → 调用返回 0 值（接口零值实现）
	resp, err := s.CouponStats(t.Context(), StatsQuery{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.NotNil(t, resp)
}

func TestCountAvailableForProduct(t *testing.T) {
	fs := &fakeCouponStore{availInsts: []model.CouponInstance{*instFixture()}}
	fs.availInsts[0].CategoryScope = jsonPtr(`["bone-china"]`)
	fs.availInsts[0].Pattern = new("pat")
	s := newTestService(t, fs)
	n, err := s.CountAvailableForProduct(t.Context(), "c-1", "bone-china", "pat")
	require.NoError(t, err)
	require.Equal(t, 1, n)

	n, err = s.CountAvailableForProduct(t.Context(), "c-1", "glass", "pat")
	require.NoError(t, err)
	require.Equal(t, 0, n, "品类不命中不计")

	n, err = s.CountAvailableForProduct(t.Context(), "c-1", "bone-china", "other")
	require.NoError(t, err)
	require.Equal(t, 0, n, "花色不命中不计")
}

func TestReplayDeadLetter_Success(t *testing.T) {
	payload := `{"order_id":"o-1","customer_id":"c-1","region_id":1,"items":[{"sku_id":"s-1","product_id":"p-1","category":"bone-china","pattern":"pat","qty":5}]}`
	fs := &fakeCouponStore{deadLetter: &store.DeadLetterRow{
		ID: "d-1", EventID: "evt-1", EventType: "order.completed", Topic: "order-events",
		ConsumerGroup: "product-svc-order", Payload: []byte(payload),
	}}
	fs.templates = []model.CouponTemplate{*tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) { d.Claim = &fakeClaim{first: true}; d.Publisher = &fakePublisher{} })
	require.NoError(t, s.ReplayDeadLetter(t.Context(), "senior-admin-1", "d-1"))
}

func TestReplayDeadLetter_ClaimExistsNoop(t *testing.T) {
	payload := `{"order_id":"o-1","customer_id":"c-1","region_id":1,"items":[{"sku_id":"s-1","product_id":"p-1","category":"bone-china","pattern":"pat","qty":5}]}`
	fs := &fakeCouponStore{deadLetter: &store.DeadLetterRow{
		ID: "d-1", EventID: "evt-1", EventType: "order.completed", Topic: "order-events",
		ConsumerGroup: "product-svc-order", Payload: []byte(payload),
	}}
	s := newTestService(t, fs, func(d *Deps) { d.Claim = &fakeClaim{first: false} })
	require.NoError(t, s.ReplayDeadLetter(t.Context(), "senior-admin-1", "d-1"), "已认领 → 幂等空操作")
	require.Equal(t, 0, fs.issuedCount)
}

func TestReplayDeadLetter_BadPayload(t *testing.T) {
	fs := &fakeCouponStore{deadLetter: &store.DeadLetterRow{ID: "d-1", EventID: "evt-1", EventType: "order.completed", Payload: []byte("not-json")}}
	s := newTestService(t, fs)
	err := s.ReplayDeadLetter(t.Context(), "senior-admin-1", "d-1")
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
}

// --- 行为发券矩阵 ---

func TestProcessOrderCompleted_RegionAndCustomersMatrix(t *testing.T) {
	tpl := cmodelTemplate()
	// region 命中
	tpl.TargetScope = model.TargetScopeRegion
	tpl.RegionScope = jsonPtr(`[1]`)
	fs := &fakeCouponStoreTpl{templates: []model.CouponTemplate{tpl}}
	s := newTestSvc2(t, fs, &fakeClaim{first: true})
	ev := OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1", RegionID: 1,
		Items: []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}}
	ns, err := s.ProcessOrderCompleted(t.Context(), ev, "evt-1", "order.completed")
	require.NoError(t, err)
	require.Len(t, ns, 1)

	// region 不命中
	ev.RegionID = 9
	ns, err = s.ProcessOrderCompleted(t.Context(), ev, "evt-2", "order.completed")
	require.NoError(t, err)
	require.Empty(t, ns)

	// customers 命中
	tpl.TargetScope = model.TargetScopeCustomers
	tpl.CustomerScope = jsonPtr(`["c-1"]`)
	fs2 := &fakeCouponStoreTpl{templates: []model.CouponTemplate{tpl}}
	s2 := newTestSvc2(t, fs2, &fakeClaim{first: true})
	ev2 := OrderCompletedEvent{OrderID: "o-2", CustomerID: "c-1", RegionID: 1,
		Items: []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}}
	ns, err = s2.ProcessOrderCompleted(t.Context(), ev2, "evt-3", "order.completed")
	require.NoError(t, err)
	require.Len(t, ns, 1)

	// customers 不命中
	ev2.CustomerID = "c-9"
	ns, err = s2.ProcessOrderCompleted(t.Context(), ev2, "evt-4", "order.completed")
	require.NoError(t, err)
	require.Empty(t, ns)
}

func TestProcessOrderCompleted_MinQtyAndMissingItemField(t *testing.T) {
	tpl := cmodelTemplate()
	mq := uint32(10)
	tpl.MinOrderQty = &mq
	fs := &fakeCouponStoreTpl{templates: []model.CouponTemplate{tpl}}
	s := newTestSvc2(t, fs, &fakeClaim{first: true})
	ev := OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1", RegionID: 1,
		Items: []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}}
	ns, err := s.ProcessOrderCompleted(t.Context(), ev, "evt-1", "order.completed")
	require.NoError(t, err)
	require.Empty(t, ns, "qty 合计 < min_order_qty 不发")

	// 行缺字段 → error
	ev.Items = []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "", Qty: 5}}
	_, err = s.ProcessOrderCompleted(t.Context(), ev, "evt-2", "order.completed")
	require.Error(t, err)

	// 必需 customer_id 缺失/解码失败同样进入 OB7 错误路径，不得写空客户券。
	ev.Items = []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}
	ev.CustomerID = ""
	_, err = s.ProcessOrderCompleted(t.Context(), ev, "evt-3", "order.completed")
	require.ErrorContains(t, err, "customer_id")
}

func TestProcessOrderCompleted_NoClaimer(t *testing.T) {
	tpl := cmodelTemplate()
	fs := &fakeCouponStoreTpl{templates: []model.CouponTemplate{tpl}}
	s := newTestSvc2(t, fs, nil) // claim 为 nil 时跳过认领（ReplayDeadLetter 之外的无认领路径）
	ev := OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1", RegionID: 1,
		Items: []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}}
	ns, err := s.ProcessOrderCompleted(t.Context(), ev, "evt-1", "order.completed")
	require.NoError(t, err)
	require.Len(t, ns, 1)
}

func cmodelTemplate() model.CouponTemplate {
	cat := `["bone-china"]`
	return model.CouponTemplate{
		ID: "t-1", Name: "VIP", DiscountRate: "0.05",
		ValidFrom: fixedNow.Add(-time.Hour), ValidTo: fixedNow.Add(24 * time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeOrderCompleted,
		TargetScope: model.TargetScopeAllCustomer, Enabled: true,
		CategoryScope: &cat,
	}
}

type fakeCouponStoreTpl struct {
	store.Store
	templates []model.CouponTemplate
}

func (f *fakeCouponStoreTpl) ListOrderTriggeredTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	return f.templates, nil
}
func (f *fakeCouponStoreTpl) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	return 0, nil
}
func (f *fakeCouponStoreTpl) InsertInstanceTx(ctx context.Context, tx *sql.Tx, i model.CouponInstance) error {
	return nil
}

func newTestSvc2(t *testing.T, fs store.Store, claim EventClaimer) *Service {
	t.Helper()
	testutil.ObserverLogger(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return NewService(Deps{
		Store: fs, RDB: rdb, Claim: claim,
		Tx:  func(ctx context.Context, fn func(tx *sql.Tx) error) error { return fn(nil) },
		Now: func() time.Time { return fixedNow },
		Loc: mustLoc(t),
	})
}

// TestIssueCoupons_QuotaExceededAudits 锁 ⑦ 审计四字段：action=issue_coupon、
// result=quota_exceeded、resource = coupon_template:{template_id}（无实例路径）。
func TestIssueCoupons_QuotaExceededAudits(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture(), count: 5}
	quota := uint32(5)
	fs.template.Quota = &quota
	s := newTestService(t, fs, func(d *Deps) { d.User = &fakeUser{ids: []string{"c-1"}} })
	obs := testutil.ObserverLogger(t)

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.NoError(t, err)
	entries := obs.FilterMessage("audit")
	require.Equal(t, 1, entries.Len())
	e := entries.All()[0]
	require.Equal(t, "issue_coupon", e.ContextMap()["action"])
	require.Equal(t, "quota_exceeded", e.ContextMap()["result"])
	require.Equal(t, "coupon_template:t-1", e.ContextMap()["resource"])
}

// TestHelperBranches 锁小件分支：scheduledDue 非法入参、缓存解析坏值、nil publisher。
func TestHelperBranches(t *testing.T) {
	loc := mustLoc(t)
	tpl := model.CouponTemplate{ScheduleType: model.ScheduleTypeOnce, ScheduleAt: nil}
	_, due := scheduledDue(tpl, fixedNow.In(loc))
	require.False(t, due, "once 缺 schedule_at 不发")

	tpl2 := model.CouponTemplate{ScheduleType: model.ScheduleTypeOnce, ScheduleAt: new("not-a-time")}
	_, due = scheduledDue(tpl2, fixedNow.In(loc))
	require.False(t, due, "非法时刻串不发")

	tpl3 := model.CouponTemplate{ScheduleType: "bogus"}
	_, due = scheduledDue(tpl3, fixedNow.In(loc))
	require.False(t, due)

	_, ok := parseCachedRedeem("NOTFOUND|x")
	require.False(t, ok)
	_, ok = parseCachedRedeem("")
	require.False(t, ok)
	// 长度不足前缀的脏值：视为未命中回落 DB 权威，不得切片越界 panic（PR17 cache-aside）。
	require.NotPanics(t, func() {
		for _, v := range []string{"S", "SUC", "SUCCESS", "SUCCESS|"} {
			resp, hit := parseCachedRedeem(v)
			if v == "SUCCESS|" {
				require.True(t, hit)
				require.Empty(t, resp.RedeemID)
				continue
			}
			require.False(t, hit, "v=%q 应按未命中处理", v)
		}
	})

	// nil publisher：publishIssued 空操作不 panic
	s := newTestService(t, &fakeCouponStore{})
	require.NotPanics(t, func() {
		s.publishIssued(t.Context(), []IssuedNotification{{EventID: "n-1", TargetUserIDs: []string{"c-1"}}})
	})
}

// TestListTemplates_PagingOverLimit400 锁 GC23 / D5 / M6：券域四个分页端点（模板列表 /
// 发放统计 / 核销记录 / 死信列表）均在 service 层把 db.Paginate 的裸错误映射为 400，
// 不得穿透成 500。CheckPaging 前置，故不依赖 fake store 是否实现对应方法。
func TestListTemplates_PagingOverLimit400(t *testing.T) {
	fs := &fakeCouponStore{templates: []model.CouponTemplate{*tmplFixture()}}
	s := newTestService(t, fs)

	_, err := s.ListTemplates(t.Context(), true, 1, 101)
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "page_size 上界 100")
	_, err = s.ListTemplates(t.Context(), true, 1_000_001, 20)
	require.ErrorIs(t, err, apperr.ErrInvalidParam, "page 上界 1e6")
	_, err = s.CouponStats(t.Context(), StatsQuery{Page: 1, PageSize: 101})
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	_, err = s.ListUsages(t.Context(), 1, 101)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)
	_, err = s.ListDeadLetters(t.Context(), 1, 101)
	require.ErrorIs(t, err, apperr.ErrInvalidParam)

	// 合法值仍正常返回
	resp, err := s.ListTemplates(t.Context(), true, 1, 20)
	require.NoError(t, err)
	require.Len(t, resp.Items, 1)
}

// TestCouponLists_NormalizedPagingResponse 锁 GC23：SQL 与响应共用 D5 归一化结果，
// 完全缺省与部分缺省均不得回带 page=0 / page_size=0。
func TestCouponLists_NormalizedPagingResponse(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})

	templates, err := s.ListTemplates(t.Context(), true, 0, 0)
	require.NoError(t, err)
	require.Equal(t, 1, templates.Page)
	require.Equal(t, 20, templates.PageSize)

	templates, err = s.ListTemplates(t.Context(), true, 2, 0)
	require.NoError(t, err)
	require.Equal(t, 2, templates.Page)
	require.Equal(t, 20, templates.PageSize)

	templates, err = s.ListTemplates(t.Context(), true, 0, 50)
	require.NoError(t, err)
	require.Equal(t, 1, templates.Page)
	require.Equal(t, 50, templates.PageSize)

	stats, err := s.CouponStats(t.Context(), StatsQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, stats.Page)
	require.Equal(t, 20, stats.PageSize)

	usages, err := s.ListUsages(t.Context(), 0, 0)
	require.NoError(t, err)
	require.Equal(t, 1, usages.Page)
	require.Equal(t, 20, usages.PageSize)

	deadLetters, err := s.ListDeadLetters(t.Context(), 0, 0)
	require.NoError(t, err)
	require.Equal(t, 1, deadLetters.Page)
	require.Equal(t, 20, deadLetters.PageSize)
}

// TestIssueCoupons_PartitionKeyIsCustomerID 锁 GC19 附表：`coupon-events` 分区键 = **customer_id**
// （聚合根 = 客户，同一客户的券事件有序）。用 coupon_instance_id 会让 #26 与 #25 /
// 消费侧补发的 #26 落不同分区，notify-svc-coupon 侧失去顺序保证。
func TestIssueCoupons_PartitionKeyIsCustomerID(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	pub := &fakePublisher{}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1", "c-2"}, contacts: []*userv1.UserContact{
			{UserId: "c-1"}, {UserId: "c-2"},
		}}
		d.Publisher = pub
	})

	_, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1", CustomerIDs: []string{"c-1", "c-2"}})
	require.NoError(t, err)
	require.Equal(t, []string{"coupon.issued", "coupon.issued"}, pub.events)
	require.Equal(t, []string{"c-1", "c-2"}, pub.keys, "分区键须为 customer_id、逐户对应")
}

// TestValidateInvalid_CarriesSnapshotRate 锁 PR16 出参契约：`discount_rate` 取实例发放时快照。
// 仅在券不存在 / 不属于该客户时无快照可取而回空串（同时不泄露他人券的折扣率）；
// 其余无效分支一律回实例快照值——回 "0" 会落在 PR12 登记的 `0 < rate < 1` 值域之外。
func TestValidateInvalid_CarriesSnapshotRate(t *testing.T) {
	used := instFixture()
	used.Status = model.InstanceStatusUsed
	s := newTestService(t, &fakeCouponStore{instance: used})
	resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
		Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.NoError(t, err)
	require.False(t, resp.Valid)
	require.Equal(t, "ALREADY_USED", resp.InvalidReason)
	require.Equal(t, "0.05", resp.DiscountRate, "已读到的实例快照须回带")
	require.Equal(t, "0", resp.CouponAmount, "无效时抵扣额恒 0")

	// 不属于该客户：与券不存在同码，且**不回带他人券的快照**（不外泄实例存在性）
	other := instFixture()
	other.CustomerID = "c-other"
	s2 := newTestService(t, &fakeCouponStore{instance: other})
	resp, err = s2.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
		Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.NoError(t, err)
	require.Equal(t, "CUSTOMER_NOT_MATCHED", resp.InvalidReason)
	require.Empty(t, resp.DiscountRate)
}

// TestValidateAndRedeem_StoreErrorNoPanic 锁先判错再比归属：store 出错（非 ErrNotFound）时
// 实例为 nil，短路条件里直接解引用会 panic → 被 recovery 兜成 Internal，而非 E7 的 Unavailable→503。
func TestValidateAndRedeem_StoreErrorNoPanic(t *testing.T) {
	dbDown := errors.New("dial tcp: connection refused")
	fs := &fakeCouponStore{instanceErr: dbDown}
	s := newTestService(t, fs)

	var resp *ValidateResp
	require.NotPanics(t, func() {
		var err error
		resp, err = s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1,
			Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
		require.Error(t, err, "store 故障须上抛错误，不得归为业务无效")
		require.Nil(t, resp)
	})

	require.NotPanics(t, func() {
		_, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1",
			CouponAmount: "1.00", CurrencyCode: "USD"})
		require.Error(t, err)
	})
}

// TestCreateTemplate_OmittedFieldsTakeRegisteredDefaults 锁 PR12 / PR1：§9.2「请求体 = PR12
// 全部字段」指字段集而非逐字段必填，省略即取登记缺省（none / none / all_customer / 1）。
func TestCreateTemplate_OmittedFieldsTakeRegisteredDefaults(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	resp, err := s.CreateTemplate(t.Context(), TemplateCreateReq{
		Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		// schedule_type / trigger_type / target_scope / enabled 全部省略
	})
	require.NoError(t, err, "省略不得 400（否则 PR12 登记的缺省在唯一写入口不可达）")
	require.Equal(t, model.ScheduleTypeNone, resp.ScheduleType)
	require.Equal(t, model.TriggerTypeNone, resp.TriggerType)
	require.Equal(t, model.TargetScopeAllCustomer, resp.TargetScope)
	require.True(t, resp.Enabled, "PR1：enabled DEFAULT 1——省略不得创建出软删态模板")
}

// TestUpdateTemplate_OmittedEnabledKeepsCurrent 锁编辑路径：省略 `enabled` 沿用现值，
// 既不静默软删也不静默恢复（PR12：软删恢复即 `enabled=1` 的**显式**编辑）。
func TestUpdateTemplate_OmittedEnabledKeepsCurrent(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	fs.template.Enabled = false // 已软删模板
	s := newTestService(t, fs)

	resp, err := s.UpdateTemplate(t.Context(), "t-1", TemplateCreateReq{
		Name: "VIP2", DiscountRate: "0.10", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
	})
	require.NoError(t, err)
	require.False(t, resp.Enabled, "省略 enabled 不得静默恢复软删模板")
	require.Equal(t, model.ScheduleTypeNone, resp.ScheduleType, "省略的枚举字段沿用现值")

	// 显式 enabled=1 即软删恢复（PR12）
	fs.template.Enabled = false
	resp, err = s.UpdateTemplate(t.Context(), "t-1", TemplateCreateReq{
		Name: "VIP3", DiscountRate: "0.10", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
		Enabled: new(true),
	})
	require.NoError(t, err)
	require.True(t, resp.Enabled)
}

func TestProcessOrderCompleted_InvalidRegionFailsBeforeNarrowing(t *testing.T) {
	tpl := cmodelTemplate()
	tpl.TargetScope = model.TargetScopeRegion
	tpl.RegionScope = jsonPtr(`[1]`)
	fs := &fakeCouponStore{templates: []model.CouponTemplate{tpl}}
	s := newTestService(t, fs, func(d *Deps) { d.Claim = &fakeClaim{first: true} })
	ev := OrderCompletedEvent{OrderID: "o-1", CustomerID: "c-1", RegionID: 257,
		Items: []OrderCompletedItem{{SkuID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 5}}}

	_, err := s.ProcessOrderCompleted(t.Context(), ev, "evt-region-overflow", EventOrderCompleted)
	require.ErrorContains(t, err, "region_id")
	require.Zero(t, fs.issuedCount, "257 不得收窄成区域 1 后发券")
}
