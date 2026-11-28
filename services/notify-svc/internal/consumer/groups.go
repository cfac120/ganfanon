// Package consumer 承载 notify-svc 的五个 Kafka 消费组（GC19 独立位点）与
// OB7 的 **MongoDB 等效闭环**（N37：本服务无 MySQL，幂等 / 死信以集合替代表、
// 唯一索引替 UNIQUE 列、TTL 索引替清理）。pkg/outbox 只取 NewConsumerMetrics 与
// ContextFromTraceHeaders——不用 Process / NewWorker（OB1：本服务无发布端）。
package consumer

import "github.com/cfac120/ganfanon/services/notify-svc/internal/model"

// 消费组名（GC19 附表为唯一源，禁硬编码 topic、禁复用他服务组名）。
// sourcing-events 固定拆两组且事件集互不重叠：共用位点会让一方处理异常
// 阻塞另一方的位点推进，使 N22「推送失败不影响可达性」失效。
const (
	GroupOrder          = "notify-svc-order"
	GroupSourcingReview = "notify-svc-sourcing-review"
	GroupSourcingBid    = "notify-svc-sourcing-bid"
	GroupUser           = "notify-svc-user"
	GroupCoupon         = "notify-svc-coupon"
)

// Topics 是四个 topic 名的注入载体（与 cmd 的 svcConfig 四个 KafkaTopic* 字段同名对应）。
// 本服务不订阅 payment-events（PAY13：支付结果由 order-svc 消费后转发布 #4 / #19）。
type Topics struct {
	Order    string
	Sourcing string
	User     string
	Coupon   string
}

// GroupSpec 是一个消费组的位点定义：组名、topic、本组负责的事件集。
type GroupSpec struct {
	Group  string
	Topic  string
	Events map[string]bool
}

// GroupSpecs 返回五组（并集恰 18 条通知事件，与 service 路由矩阵一致）。
// user-events 只消费 #31 / #32——user.name.changed 为审计账、
// user.supplier.changed / user.supplier_tag.changed 由 sourcing-svc 消费（N41）。
func GroupSpecs(topics Topics) []GroupSpec {
	return []GroupSpec{
		{Group: GroupOrder, Topic: topics.Order, Events: map[string]bool{
			model.EventOrderDepositPaid:       true, // #4
			model.EventContractSigned:         true, // #6
			model.EventOrderProductionStarted: true, // #11
			model.EventOrderProgressUpdated:   true, // #12
			model.EventOrderQCRecorded:        true, // #13
			model.EventOrderBLGenerated:       true, // #16
			model.EventOrderShipped:           true, // #17
			model.EventOrderCompleted:         true, // #19
			model.EventOrderCancelledNotified: true, // #30
		}},
		{Group: GroupSourcingReview, Topic: topics.Sourcing, Events: map[string]bool{
			model.EventSourcingReviewStarted:    true, // #22
			model.EventSourcingSupplierSelected: true, // #10
		}},
		{Group: GroupSourcingBid, Topic: topics.Sourcing, Events: map[string]bool{
			model.EventSourcingPublished:     true, // #7
			model.EventSourcingQuoteDeadline: true, // #8
			model.EventSourcingCancelled:     true, // #33
		}},
		{Group: GroupUser, Topic: topics.User, Events: map[string]bool{
			model.EventUserSupplierRegistrationSubmitted: true, // #31
			model.EventUserSupplierReviewCompleted:       true, // #32
		}},
		{Group: GroupCoupon, Topic: topics.Coupon, Events: map[string]bool{
			model.EventCouponExpiring: true, // #25
			model.EventCouponIssued:   true, // #26
		}},
	}
}

// GroupEvents 把五组规格折成 group → 事件集，供 Processor 判「是否本组负责」。
func GroupEvents(specs []GroupSpec) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(specs))
	for _, s := range specs {
		out[s.Group] = s.Events
	}
	return out
}
