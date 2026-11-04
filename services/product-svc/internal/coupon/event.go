package coupon

import "time"

// 券事件契约（产生方 = 本包 service，消费方 = 组件⑤ 发布器 / Kafka 直发，ST10 ③ / ST11 ⑦）。
// 事件类型常量：Kafka topic 内 dot.case 事件名（EV6 / §2.2）。

// EventCouponExpiring 是 #25 到期提醒事件类型。
const EventCouponExpiring = "coupon.expiring"

// EventCouponIssued 是 #26 新券发放事件类型。
const EventCouponIssued = "coupon.issued"

// EventOrderCompleted 是消费的 order.completed 事件类型（order-events topic）。
const EventOrderCompleted = "order.completed"

// CouponExpiringPayload 是 #25 载荷（GC18：event_id 顶层、target_user_ids 预解析）。
type CouponExpiringPayload struct {
	EventID          string    `json:"event_id"`
	TargetUserIDs    []string  `json:"target_user_ids"`
	CouponInstanceID string    `json:"coupon_instance_id"`
	CouponName       string    `json:"coupon_name"`
	DiscountRate     string    `json:"discount_rate"`
	ValidTo          time.Time `json:"valid_to"`
}

// CouponIssuedPayload 是 #26 载荷。
type CouponIssuedPayload struct {
	EventID          string    `json:"event_id"`
	TargetUserIDs    []string  `json:"target_user_ids"`
	CouponInstanceID string    `json:"coupon_instance_id"`
	CouponName       string    `json:"coupon_name"`
	DiscountRate     string    `json:"discount_rate"`
	ValidTo          time.Time `json:"valid_to"`
}

// IssuedNotification 是发放事务内收集、事务提交后发布的 #26 通知载体。
type IssuedNotification struct {
	EventID       string
	TargetUserIDs []string
	Payload       CouponIssuedPayload
	ActorID       string // 提交后 issue_coupon 成功审计的操作者；无终端身份时为 "-"
}

// OrderCompletedEvent 是 order.completed 载荷（PR14 ② 校验数据源，§2.2）。
type OrderCompletedEvent struct {
	OrderID    string               `json:"order_id"`
	CustomerID string               `json:"customer_id"`
	RegionID   uint32               `json:"region_id"`
	Items      []OrderCompletedItem `json:"items"`
}

// OrderCompletedItem 是订单行快照（sku_id/product_id/category/pattern/qty，O1 快照）。
type OrderCompletedItem struct {
	SkuID     string `json:"sku_id"`
	ProductID string `json:"product_id"`
	Category  string `json:"category"`
	Pattern   string `json:"pattern"`
	Qty       uint32 `json:"qty"`
}
