// Package model 定义优惠券域（模板 / 实例 / 核销）的领域结构。
// 纯领域零 I/O（GC25）：只承载常量与数据形状，持久化 SQL 一律在 store 层。
package model

import "time"

// 券实例状态（coupon_instances.status 枚举字面值，PR1 为唯一源）。
const (
	InstanceStatusUnused  = "unused"
	InstanceStatusUsed    = "used"
	InstanceStatusExpired = "expired"
)

// schedule_type 取值（PR12：none / once / yearly）。
const (
	ScheduleTypeNone   = "none"
	ScheduleTypeOnce   = "once"
	ScheduleTypeYearly = "yearly"
)

// trigger_type 取值（PR12：none / order_completed）。
const (
	TriggerTypeNone           = "none"
	TriggerTypeOrderCompleted = "order_completed"
)

// target_scope 取值（PR12：all_customer / region / customers）。
const (
	TargetScopeAllCustomer = "all_customer"
	TargetScopeRegion      = "region"
	TargetScopeCustomers   = "customers"
)

// CouponTemplate 是发放规则载体（PR1 券模板全列；PR12 治理边界）。
// 金额 / 折扣率一律十进制字符串（GC26）；JSON 列以 *string 承载原文。
type CouponTemplate struct {
	ID            string    `db:"id"`
	Name          string    `db:"name"`
	DiscountRate  string    `db:"discount_rate"`
	CategoryScope *string   `db:"category_scope"`
	Pattern       *string   `db:"pattern"`
	MinOrderQty   *uint32   `db:"min_order_qty"`
	CustomerScope *string   `db:"customer_scope"`
	RegionScope   *string   `db:"region_scope"`
	ValidFrom     time.Time `db:"valid_from"`
	ValidTo       time.Time `db:"valid_to"`
	Quota         *uint32   `db:"quota"`
	ScheduleType  string    `db:"schedule_type"`
	ScheduleAt    *string   `db:"schedule_at"`
	TriggerType   string    `db:"trigger_type"`
	TargetScope   string    `db:"target_scope"`
	Enabled       bool      `db:"enabled"`
	CreatedAt     time.Time `db:"created_at"`
}

// CouponInstance 是发放时快照实例（模板后续编辑不回写，PR1 / PR12 / PR16）。
type CouponInstance struct {
	ID               string     `db:"id"`
	TemplateID       string     `db:"template_id"`
	CustomerID       string     `db:"customer_id"`
	CouponName       string     `db:"coupon_name"`
	DiscountRate     string     `db:"discount_rate"`
	CategoryScope    *string    `db:"category_scope"`
	Pattern          *string    `db:"pattern"`
	MinOrderQty      *uint32    `db:"min_order_qty"`
	CustomerScope    *string    `db:"customer_scope"`
	RegionScope      *string    `db:"region_scope"`
	ValidFrom        time.Time  `db:"valid_from"`
	Status           string     `db:"status"`
	IssuedAt         time.Time  `db:"issued_at"`
	ExpiresAt        time.Time  `db:"expires_at"`
	ExpiryEventID    *string    `db:"expiry_event_id"`
	ExpiryNotifiedAt *time.Time `db:"expiry_notified_at"`
	UsedAt           *time.Time `db:"used_at"`
	ScheduleDate     *string    `db:"schedule_date"`
}

// CouponUsage 是核销记录（idempotency_key 为核销幂等权威判据，PR17 / PR18）。
type CouponUsage struct {
	ID               string    `db:"id"`
	CouponInstanceID string    `db:"coupon_instance_id"`
	OrderID          string    `db:"order_id"`
	CustomerID       string    `db:"customer_id"`
	IdempotencyKey   string    `db:"idempotency_key"`
	CouponAmount     string    `db:"coupon_amount"`
	CurrencyCode     string    `db:"currency_code"`
	UsedAt           time.Time `db:"used_at"`
}
