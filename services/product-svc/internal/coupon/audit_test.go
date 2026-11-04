package coupon

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
)

// 审计四字段断言（⑦ 清单：action/result/user_id/resource）。

func auditEntries(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	return testutil.ObserverLogger(t)
}

func assertAudit(t *testing.T, obs *observer.ObservedLogs, action, result, resource, userID string) {
	t.Helper()
	entries := obs.FilterMessage("audit")
	require.NotEmpty(t, entries.All(), "action=%s 无审计", action)
	for _, e := range entries.All() {
		m := e.ContextMap()
		if m["action"] == action {
			require.Equal(t, result, m["result"], action)
			require.Equal(t, resource, m["resource"], action)
			require.Equal(t, userID, m["user_id"], action)
			return
		}
	}
	t.Fatalf("action=%s 未找到审计条目", action)
}

func TestAudit_TemplateCreate(t *testing.T) {
	s := newTestService(t, &fakeCouponStore{})
	obs := auditEntries(t)
	// L26 / GC46：handler 经 WithAuditUser 注入 JWT 身份，审计 user_id 不得留空。
	ctx := WithAuditUser(t.Context(), "admin-1")
	_, err := s.CreateTemplate(ctx, TemplateCreateReq{
		Name: "VIP", DiscountRate: "0.05", ValidFrom: fixedNow, ValidTo: fixedNow.Add(time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.NoError(t, err)
	found := false
	for _, e := range obs.FilterMessage("audit").All() {
		if e.ContextMap()["action"] == "coupon_template_create" {
			found = true
			require.Equal(t, "success", e.ContextMap()["result"])
			require.Regexp(t, `^coupon_template:[0-9a-f-]{36}$`, e.ContextMap()["resource"])
			require.Equal(t, "admin-1", e.ContextMap()["user_id"], "发起人不得留空")
		}
	}
	require.True(t, found, "coupon_template_create 无审计条目")
}

func TestAudit_TemplateUpdate(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs)
	obs := auditEntries(t)
	_, err := s.UpdateTemplate(WithAuditUser(t.Context(), "admin-1"), "t-1", TemplateCreateReq{
		Name: "VIP2", DiscountRate: "0.10", ValidFrom: fs.template.ValidFrom, ValidTo: fs.template.ValidTo,
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: new(true),
	})
	require.NoError(t, err)
	assertAudit(t, obs, "coupon_template_update", "success", "coupon_template:t-1", "admin-1")
}

func TestAudit_IssueSuccessAndQuota(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{ids: []string{"c-1"}, contacts: []*userv1.UserContact{{UserId: "c-1"}}}
	})
	obs := auditEntries(t)
	resp, err := s.IssueCoupons(t.Context(), "admin-1", IssueReq{TemplateID: "t-1"})
	require.NoError(t, err)
	require.Equal(t, 1, resp.IssuedCount)
	// resource = coupon:{instance_id}（成功路径）
	for _, e := range obs.FilterMessage("audit").All() {
		if e.ContextMap()["action"] == "issue_coupon" {
			require.Equal(t, "success", e.ContextMap()["result"])
			require.Regexp(t, `^coupon:[0-9a-f-]{36}$`, e.ContextMap()["resource"])
			return
		}
	}
	t.Fatal("issue_coupon 审计缺失")
}

func TestAudit_ValidateSuccessAndInvalid(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.Catalog = &fakeCatalog{lines: []PricedCouponLine{{SKUID: "s-1", ProductID: "p-1", Category: "bone-china", Pattern: "pat", Qty: 1, OriginalPrice: "10.00"}}}
	})
	obs := auditEntries(t)
	resp, err := s.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.NoError(t, err)
	require.True(t, resp.Valid)
	assertAudit(t, obs, "validate_coupon", "success", "coupon:i-1", "c-1")

	fs2 := &fakeCouponStore{instance: instFixture()}
	fs2.instance.Status = model.InstanceStatusUsed
	s2 := newTestService(t, fs2)
	obs2 := auditEntries(t)
	_, err = s2.ValidateCoupon(t.Context(), ValidateReq{CouponID: "i-1", CustomerID: "c-1", RegionID: 1, Items: []SkuQty{{SKUID: "s-1", Qty: 1}}})
	require.NoError(t, err)
	assertAudit(t, obs2, "validate_coupon", "coupon_invalid", "coupon:i-1", "c-1")
}

func TestAudit_RedeemSuccessAndRollback(t *testing.T) {
	fs := &fakeCouponStore{instance: instFixture(), markUsedOK: true}
	s := newTestService(t, fs)
	obs := auditEntries(t)
	_, err := s.RedeemCoupon(t.Context(), RedeemReq{CouponID: "i-1", OrderID: "o-1", CustomerID: "c-1", CouponAmount: "1.00", CurrencyCode: "USD"})
	require.NoError(t, err)
	assertAudit(t, obs, "redeem_coupon", "success", "coupon:i-1", "c-1")

	fs2 := &fakeCouponStore{usage: &model.CouponUsage{ID: "u-1", CouponInstanceID: "i-1", OrderID: "o-1"}}
	s2 := newTestService(t, fs2)
	obs2 := auditEntries(t)
	_, err = s2.RollbackCoupon(t.Context(), RollbackReq{CouponID: "i-1", OrderID: "o-1"})
	require.NoError(t, err)
	// L26 第三情形：回滚由 order-svc Saga 触发、无发起人身份通道 → 固定占位 `-`（禁留空）。
	assertAudit(t, obs2, "rollback_coupon", "success", "coupon:i-1", "-")
}

func TestAudit_CrossBoundRejected(t *testing.T) {
	fs := &fakeCouponStore{template: tmplFixture()}
	s := newTestService(t, fs, func(d *Deps) {
		d.User = &fakeUser{user: &userv1.User{UserId: "c-1", SalesId: "other"}}
	})
	obs := auditEntries(t)
	_, err := s.IssueCouponForSales(t.Context(), "s-1", SalesIssueReq{TemplateID: "t-1", CustomerID: "c-1"})
	require.Error(t, err)
	assertAudit(t, obs, "issue_coupon", "cross_bound_rejected", "coupon_template:t-1", "s-1")
}

func TestAudit_OpsReplay(t *testing.T) {
	payload := `{"order_id":"o-1","customer_id":"c-1","region_id":1,"items":[{"sku_id":"s-1","product_id":"p-1","category":"bone-china","pattern":"pat","qty":5}]}`
	fs := &fakeCouponStore{deadLetter: &store.DeadLetterRow{ID: "d-1", EventID: "evt-1", EventType: "order.completed", Topic: "order-events", ConsumerGroup: "product-svc-order", Payload: []byte(payload)}}
	s := newTestService(t, fs, func(d *Deps) { d.Claim = &fakeClaim{first: true} })
	obs := auditEntries(t)
	require.NoError(t, s.ReplayDeadLetter(t.Context(), "sa-1", "d-1"))
	assertAudit(t, obs, "ops_replay", "success", "dead_letter:d-1", "sa-1")
}
