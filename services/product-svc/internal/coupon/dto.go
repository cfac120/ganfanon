package coupon

import (
	"encoding/json"
	"time"
)

// 本文件承载 §9.2 优惠券域请求 / 响应 DTO（字段名即 JSON 键，金额一律十进制字符串，
// 日期 ISO 8601 UTC——E5 / GC26 / FE1）。类型定义属组件④ 清单、组件③ 入站端口引用。

// SkuQty 是核验入参的 SKU 行（PR16）；OriginalPrice 为 order-svc 经 GetProductPrice 取得的复核快照。
type SkuQty struct {
	SKUID         string
	Qty           uint32
	OriginalPrice string
}

// PricedCouponLine 是命中行计价结果（PR16 / PR20）。
type PricedCouponLine struct {
	SKUID         string
	ProductID     string
	Category      string
	Pattern       string
	Qty           uint32
	OriginalPrice string
}

// ValidateReq 是 ValidateCoupon 入参（PR16 契约）。
type ValidateReq struct {
	CouponID   string
	CustomerID string
	RegionID   int8
	Items      []SkuQty
}

// ValidateResp 是 ValidateCoupon 出参（PR16 排他清单）。
type ValidateResp struct {
	Valid         bool
	InvalidReason string // CouponInvalidReason 枚举名（valid=true 时 UNSPECIFIED）
	CouponAmount  string
	DiscountRate  string
}

// RedeemReq 是 RedeemCoupon 入参（PR17 契约）。
type RedeemReq struct {
	CouponID     string
	OrderID      string
	CustomerID   string
	CouponAmount string // 请求 coupon_amount.amount 原值（product-svc 不重算）
	CurrencyCode string // 请求 coupon_amount.currency_code
}

// RedeemResp 是 RedeemCoupon 出参。
type RedeemResp struct {
	Result   string // RedeemResult 枚举名
	RedeemID string
}

// RollbackReq 是 RollbackCoupon 入参（PR19）。
type RollbackReq struct {
	CouponID string
	OrderID  string
}

// RollbackResp 是 RollbackCoupon 出参。
type RollbackResp struct {
	Result string // RollbackResult 枚举名
}

// QueryResp 是 QueryCouponOperation 出参（PR18）。
type QueryResp struct {
	Result   string
	RedeemID string
}

// TemplateCreateReq 是模板创建请求体（PR12 全字段，无 id/created_at）。
// 可选字段一律以指针承载 presence（与 Pattern / MinOrderQty / Quota / ScheduleAt 同款）：
// `enabled` 省略时创建路径取 PR1 / PR12 登记缺省 1、编辑路径沿用现值（见 service 的两个
// withDefaults helper）——用 bool 无法区分「显式 false（软删）」与「未传」，省略即创建出软删模板。
type TemplateCreateReq struct {
	Name          string    `json:"name"`
	DiscountRate  string    `json:"discount_rate"`
	CategoryScope []string  `json:"category_scope"` // L1 材质 code 数组
	Pattern       *string   `json:"pattern"`
	MinOrderQty   *uint32   `json:"min_order_qty"`
	CustomerScope []string  `json:"customer_scope"`
	RegionScope   []int8    `json:"region_scope"`
	ValidFrom     time.Time `json:"valid_from"`
	ValidTo       time.Time `json:"valid_to"`
	Quota         *uint32   `json:"quota"`
	ScheduleType  string    `json:"schedule_type"` // 空串 = 未传，取缺省 none（PR12）
	ScheduleAt    *string   `json:"schedule_at"`
	TriggerType   string    `json:"trigger_type"` // 空串 = 未传，取缺省 none（PR12）
	TargetScope   string    `json:"target_scope"` // 空串 = 未传，取缺省 all_customer（PR12）
	Enabled       *bool     `json:"enabled"`      // nil = 未传（创建取缺省 1 / 编辑沿用现值）
}

// TemplateUpdateReq 同 TemplateCreateReq（Update 路径 id 取自 URL）。
type TemplateUpdateReq = TemplateCreateReq

// TemplateResp 是模板响应（PR12 全字段 + id + created_at）。
type TemplateResp struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	DiscountRate  string    `json:"discount_rate"`
	CategoryScope []string  `json:"category_scope"`
	Pattern       *string   `json:"pattern"`
	MinOrderQty   *uint32   `json:"min_order_qty"`
	CustomerScope []string  `json:"customer_scope"`
	RegionScope   []int8    `json:"region_scope"`
	ValidFrom     time.Time `json:"valid_from"`
	ValidTo       time.Time `json:"valid_to"`
	Quota         *uint32   `json:"quota"`
	ScheduleType  string    `json:"schedule_type"`
	ScheduleAt    *string   `json:"schedule_at"`
	TriggerType   string    `json:"trigger_type"`
	TargetScope   string    `json:"target_scope"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
}

// TemplateListResp 是模板列表响应（GC23）。
type TemplateListResp struct {
	Items    []TemplateResp `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

// IssueReq 是管理发券请求（PR14 ③）。
type IssueReq struct {
	TemplateID  string   `json:"template_id"`
	CustomerIDs []string `json:"customer_ids"` // 缺省/空 → 按 target_scope 解析
}

// IssueResp 是管理发券响应。
type IssueResp struct {
	IssuedCount int      `json:"issued_count"`
	CouponIDs   []string `json:"coupon_ids"`
}

// SalesIssueReq 是销售发券请求（PR15 单发）。
type SalesIssueReq struct {
	TemplateID string `json:"template_id"`
	CustomerID string `json:"customer_id"`
}

// SalesIssueResp 是销售发券响应。
type SalesIssueResp struct {
	CouponID string `json:"coupon_id"`
}

// AvailableCoupon 是可用券响应项（全部读实例快照，§9.2）。
type AvailableCoupon struct {
	CouponID      string    `json:"coupon_id"`
	TemplateID    string    `json:"template_id"`
	Name          string    `json:"name"`
	DiscountRate  string    `json:"discount_rate"`
	CategoryScope []string  `json:"category_scope"`
	Pattern       *string   `json:"pattern"`
	MinOrderQty   *uint32   `json:"min_order_qty"`
	RegionScope   []int8    `json:"region_scope"`
	ValidFrom     time.Time `json:"valid_from"`
	ValidTo       time.Time `json:"valid_to"`
}

// StatsQuery 是发放统计查询参数（§9.2）。
type StatsQuery struct {
	TemplateID string
	IssuedFrom *time.Time
	IssuedTo   *time.Time
	Page       int
	PageSize   int
}

// IssueStatItem 是统计分组行。
type IssueStatItem struct {
	TemplateID   string `json:"template_id"`
	IssuedCount  int64  `json:"issued_count"`
	UsedCount    int64  `json:"used_count"`
	ExpiredCount int64  `json:"expired_count"`
}

// StatsResp 是发放统计响应。
type StatsResp struct {
	Items    []IssueStatItem `json:"items"`
	Total    int64           `json:"total"`
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
}

// UsageItem 是核销记录响应项（§9.2）。
type UsageItem struct {
	OrderID      string    `json:"order_id"`
	CustomerID   string    `json:"customer_id"`
	CouponAmount string    `json:"coupon_amount"`
	CurrencyCode string    `json:"currency_code"`
	UsedAt       time.Time `json:"used_at"`
}

// UsagesResp 是核销记录列表响应。
type UsagesResp struct {
	Items    []UsageItem `json:"items"`
	Total    int64       `json:"total"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
}

// DeadLetterItem 是死信列表项（OR20 ④ 归一字段，source 恒 "consume"）。
type DeadLetterItem struct {
	ID               string          `json:"id"`
	Source           string          `json:"source"`
	EventID          string          `json:"event_id"`
	EventType        string          `json:"event_type"`
	Topic            string          `json:"topic"`
	ConsumerGroup    string          `json:"consumer_group"`
	Payload          json.RawMessage `json:"payload"`
	ErrorMessage     string          `json:"error_message"`
	DeliveryAttempts int             `json:"delivery_attempts"`
	TraceContext     json.RawMessage `json:"trace_context"`
	CreatedAt        time.Time       `json:"created_at"`
	MovedAt          string          `json:"moved_at"` // 消费侧空串，字段不得省略
	Replayable       bool            `json:"replayable"`
}

// DeadLetterListResp 是死信列表响应。
type DeadLetterListResp struct {
	Items    []DeadLetterItem `json:"items"`
	Total    int64            `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
}
