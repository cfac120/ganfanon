package consumer

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGroupSpecs — GC19 附表：五组名逐字相等、topic 经入参注入（禁字面量）、
// review ∩ bid = ∅、并集恰 18；不订阅 payment-events、user-events 只两事件。
func TestGroupSpecs(t *testing.T) {
	topics := Topics{Order: "t-order", Sourcing: "t-sourcing", User: "t-user", Coupon: "t-coupon"}
	specs := GroupSpecs(topics)
	require.Len(t, specs, 5)

	byGroup := map[string]GroupSpec{}
	for _, s := range specs {
		byGroup[s.Group] = s
	}
	require.Equal(t, "t-order", byGroup[GroupOrder].Topic)
	require.Equal(t, "t-sourcing", byGroup[GroupSourcingReview].Topic)
	require.Equal(t, "t-sourcing", byGroup[GroupSourcingBid].Topic)
	require.Equal(t, "t-user", byGroup[GroupUser].Topic)
	require.Equal(t, "t-coupon", byGroup[GroupCoupon].Topic)

	require.Len(t, byGroup[GroupOrder].Events, 9)
	require.Len(t, byGroup[GroupSourcingReview].Events, 2)
	require.Len(t, byGroup[GroupSourcingBid].Events, 3)
	require.Len(t, byGroup[GroupUser].Events, 2)
	require.Len(t, byGroup[GroupCoupon].Events, 2)

	// review ∩ bid = ∅（共用位点会让一方异常阻塞另一方，GC19 强制）
	for ev := range byGroup[GroupSourcingReview].Events {
		require.False(t, byGroup[GroupSourcingBid].Events[ev], "两组事件集不得重叠: %s", ev)
	}
	require.True(t, byGroup[GroupSourcingReview].Events["sourcing.review.started"])
	require.True(t, byGroup[GroupSourcingReview].Events["sourcing.supplier.selected"])
	require.True(t, byGroup[GroupSourcingBid].Events["sourcing.published"])
	require.True(t, byGroup[GroupSourcingBid].Events["sourcing.quote.deadline"])
	require.True(t, byGroup[GroupSourcingBid].Events["sourcing.cancelled"])

	union := map[string]bool{}
	for _, s := range specs {
		for ev := range s.Events {
			require.False(t, union[ev], "事件跨组重复: %s", ev)
			union[ev] = true
		}
	}
	require.Len(t, union, 18, "并集恰 18 条")

	// N41：user-events 只 #31 / #32；不订阅 payment-events。
	require.True(t, byGroup[GroupUser].Events["user.supplier_registration.submitted"])
	require.True(t, byGroup[GroupUser].Events["user.supplier_review.completed"])
	for _, s := range specs {
		require.NotEqual(t, "payment-events", s.Topic)
		for ev := range s.Events {
			require.NotContains(t, ev, "payment.")
			require.NotEqual(t, "user.name.changed", ev)
			require.NotEqual(t, "user.supplier.changed", ev)
			require.NotEqual(t, "user.supplier_tag.changed", ev)
		}
	}
}

// TestGroupSpecs_NoForeignGroups — GC19：不得复用他服务消费组名。
func TestGroupSpecs_NoForeignGroups(t *testing.T) {
	foreign := []string{"product-svc-order", "sourcing-svc-order", "order-svc-sourcing", "sourcing-svc-user", "order-svc-payment"}
	for _, s := range GroupSpecs(Topics{}) {
		for _, f := range foreign {
			require.NotEqual(t, f, s.Group)
		}
		require.Contains(t, s.Group, "notify-svc-", "组名一律 {service}-{purpose}")
	}
}

// TestGroupSpecs_ExplicitEventSet — 18 条事件名逐字锁定（与需求 §1.5 矩阵一致；
// 与 service.routes 的跨包一致性由组件⑧ 集成断言，避免为测试导出内部表）。
func TestGroupSpecs_ExplicitEventSet(t *testing.T) {
	want := []string{
		"order.deposit.paid", "contract.signed", "order.production.started",
		"order.progress.updated", "order.qc.recorded", "order.bl.generated",
		"order.shipped", "order.completed", "order.cancelled.notified",
		"sourcing.published", "sourcing.quote.deadline", "sourcing.cancelled",
		"sourcing.review.started", "sourcing.supplier.selected",
		"user.supplier_registration.submitted", "user.supplier_review.completed",
		"coupon.expiring", "coupon.issued",
	}
	union := map[string]bool{}
	for _, s := range GroupSpecs(Topics{}) {
		for ev := range s.Events {
			union[ev] = true
		}
	}
	require.Len(t, want, 18)
	for _, ev := range want {
		require.True(t, union[ev], "缺事件 %s", ev)
	}
	require.Len(t, union, len(want), "不得多出事件")
}
