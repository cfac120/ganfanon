package model

import (
	"encoding/json"
	"time"
)

// Order orders 行（O1 恰 32 列）。金额一律十进制字符串（GC26 禁浮点禁分）；
// NULL 列用指针；customer_name / sales_name / delivery_address / sales_id 为下单
// 一次性快照（改名 / 换绑不回写，EV3）；supplier_id / inspector_id 为当前负责人。
type Order struct {
	ID                 string
	OrderNo            string
	Status             Status
	QualityStandard    int
	Version            int
	CustomerName       string
	SalesName          string
	DeliveryAddress    string
	IdempotencyKey     string
	PreparedAt         *time.Time
	ContractSignedAt   *time.Time
	CancelRequestedAt  *time.Time
	CustomerID         string
	RegionID           int
	CurrencyCode       string
	TotalAmount        string
	CouponID           *string
	CouponAmount       string
	SalesID            *string
	SupplierID         *string
	InspectorID        *string
	SupplierLeadDays   *int
	CreatedAt          time.Time
	ConfirmedAt        *time.Time
	SourcingAt         *time.Time
	SourcingReviewAt   *time.Time
	SupplierSelectedAt *time.Time
	ProductionAt       *time.Time
	QcPassedAt         *time.Time
	ShippedAt          *time.Time
	CompletedAt        *time.Time
	CancelledAt        *time.Time
}

// OrderItem order_items 行（O1 恰 11 列；下单一次性快照，EV3 不回写）。
type OrderItem struct {
	ID            string
	OrderID       string
	SkuID         string
	ProductID     string
	ProductName   string
	Spec          string
	Category      string
	Pattern       string
	Qty           int
	OriginalPrice string
	CreatedAt     time.Time
}

// PaymentRef order_payments 台账行（O1 恰 7 列）。Status 为最近已知值、
// 权威仍是 payment-svc；PaymentNo 空 = 受理前中断，按既有 biz_no 续跑（OR4 / FF9）。
type PaymentRef struct {
	OrderID     string
	PaymentType PaymentType
	Seq         int
	BizNo       string
	PaymentNo   *string
	Status      PaymentStatus
	CreatedAt   time.Time
}

// FulfillmentProgress fulfillment_progress 行（O1 恰 6 列；追加式、天然非幂等，FF2）。
type FulfillmentProgress struct {
	ID        string
	OrderID   string
	StageName string
	Percent   int
	Remark    *string
	CreatedAt time.Time
}

// QCReport qc_reports 行（O1 恰 6 列；多次录入逐行追加、无唯一约束，FF5 / FF6。
// 去重指纹 = result + 归一化 rework_reason + 归一化 report_object_keys 集合，事务内判）。
type QCReport struct {
	ID               string
	OrderID          string
	Result           string
	ReworkReason     *string
	ReportObjectKeys []string
	CreatedAt        time.Time
}

// Shipping shipping 行（O1 恰 8 列；order_id PK 每订单至多一行，FF7）。
// BlObjectKey 提单回流复核后落库（FF8）；未登记出运时详情 shipping=null。
type Shipping struct {
	OrderID     string
	VesselName  string
	VoyageNo    string
	ContainerNo string
	Etd         time.Time
	Remark      *string
	BlObjectKey *string
	CreatedAt   time.Time
}

// SagaCompensation saga_compensations 行（O1 恰 10 列）。
// UpdatedAt 以注入 Clock 的 UTC 时刻显式更新（禁隐式 ON UPDATE）；
// NextRetryAt 以 DB 侧 DATE_ADD(NOW(3),退避) 写入——两套时钟分语句同事务（OR13）。
type SagaCompensation struct {
	ID           string
	OrderID      string
	Action       SagaAction
	PaymentBizNo string
	Reason       *string
	Attempts     int
	Status       SagaStatus
	NextRetryAt  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// OrderMedia order_media 登记行（O1 恰 8 列；purpose 与归属的唯一依据，FF8 / GC39）。
// UploadedBy 为预签发行人——GC29a DECR 键归属固定取本列，不取回流提交人。
type OrderMedia struct {
	OrderID          string
	ObjectKey        string
	Purpose          string
	UploadedBy       string
	Usable           bool
	JudgedAt         *time.Time
	CleanupClaimedAt *time.Time
	CreatedAt        time.Time
}

// OrderDetail 详情聚合（OR11 详情字段集的数据源；payment_no / payment_status
// 由 service 经统一支付裁决补齐，供应商裁剪在 handler 视图层）。
type OrderDetail struct {
	Order     Order
	Items     []OrderItem
	Progress  []FulfillmentProgress
	QCReports []QCReport
	Shipping  *Shipping
}

// OrderListFilter 列表筛选（OR11：归属过滤恒在参数之上，参数只能收窄不能放宽；
// 稳定排序 created_at DESC, id ASC；分页 GC23）。
type OrderListFilter struct {
	Actor       Actor
	Statuses    []Status
	CreatedFrom *time.Time
	CreatedTo   *time.Time
	// CustomerID 参数级筛选（仅 sales / admin / senior_admin 可传；sales 的绑定
	// 归属校验在 service 经 GetUser 完成，store 只 AND 收窄）。
	CustomerID string
	Page       int
	PageSize   int
}

// StatsFilter Dashboard 统计筛选（OR10：role=sales 只统计本人 sales_id；
// 时间按 orders.created_at 含边界，空 = 全量；top_n 截断在 service）。
type StatsFilter struct {
	SalesID     *string
	CreatedFrom *time.Time
	CreatedTo   *time.Time
}

// RegionStat by_region 维度行（金额 = 行原价口径 Σ original_price×qty，不含券分摊）。
type RegionStat struct {
	RegionID    int
	OrderCount  int64
	TotalAmount string
}

// SalesStat by_sales 维度行（sales_name 取下单快照，卡片以 sales_id 为准）。
type SalesStat struct {
	SalesID     string
	SalesName   string
	OrderCount  int64
	TotalAmount string
}

// SupplierStat by_supplier 维度行（只聚合 supplier_id 非空订单，不含供应商名称）。
type SupplierStat struct {
	SupplierID  string
	OrderCount  int64
	TotalAmount string
}

// CategoryStat by_category 维度行（order_count = COUNT(DISTINCT order_id)，
// 同订单同品类多明细不重复计单，OR10）。
type CategoryStat struct {
	Category    string
	OrderCount  int64
	TotalAmount string
}

// OrderStats Dashboard 聚合结果（OR10：total_revenue = Σ orders.total_amount 已扣券；
// 各维度 total_amount = 行原价口径，两者不要求相等、禁止互相校验。
// StatusCounts 为内部十态计数，外部六态映射与固定补零在 service）。
type OrderStats struct {
	TotalOrders  int64
	TotalRevenue string
	StatusCounts map[Status]int64
	ByRegion     []RegionStat
	BySales      []SalesStat
	BySupplier   []SupplierStat
	ByCategory   []CategoryStat
}

// StuckOrder 卡单行（EV8 四档 / OR20 ③：stuck_since 按分支原样返回——
// PENDING 取 created_at、SOURCING 取 sourcing_at、SOURCING_REVIEW 取 sourcing_review_at、
// SHIPPED 取 shipped_at；运维列表只含 PENDING / SHIPPED 两分支）。
type StuckOrder struct {
	OrderID    string
	OrderNo    string
	Status     Status
	CreatedAt  time.Time
	StuckSince time.Time
}

// SagaOpsItem 运维 Saga 列表行（OR20 ① 响应字段权威源；排序 updated_at DESC, id ASC）。
type SagaOpsItem struct {
	ID           string
	OrderNo      string
	Action       SagaAction
	PaymentBizNo string
	Reason       *string
	Attempts     int
	Status       SagaStatus
	UpdatedAt    time.Time
}

// ReopenExhaustedItem 支付重开超限列表行（OR20 ②：payment_count 只计已受理行
// payment_no IS NOT NULL，PAY17 上限 5；排序 order_id ASC, payment_type ASC）。
type ReopenExhaustedItem struct {
	OrderID      string
	OrderNo      string
	PaymentType  PaymentType
	PaymentCount int
}

// DeadLetterItem 双死信归一行（OR20 ④ 字段权威源；排序归一 created_at DESC, source ASC, id ASC）。
// Source = publish / consume；发布侧 EventID = original_id、CreatedAt = original_created_at、
// MovedAt 专有；消费侧 MovedAt 为 nil（响应空串）、DeliveryAttempts 承载 retry_count。
// 发布侧 Topic 由 service 以注入的 KAFKA_TOPIC_ORDER 回填（store 不持有 topic）。
type DeadLetterItem struct {
	ID string
	// AggregateID 发布侧重插 outbox 用（= order_id；消费侧从 payload 解析），
	// 不在 OR20 响应字段清单内，handler 不暴露。
	AggregateID      string
	Source           string
	EventID          string
	EventType        string
	Topic            string
	ConsumerGroup    string
	Payload          json.RawMessage
	ErrorMessage     *string
	DeliveryAttempts int
	TraceContext     json.RawMessage
	CreatedAt        time.Time
	MovedAt          *time.Time
	Replayable       bool
}

// 死信来源取值（OR20 ④ {id} 双表消歧：先查发布侧再查消费侧）。
const (
	DeadLetterSourcePublish = "publish"
	DeadLetterSourceConsume = "consume"
)

// —— 通知接收人解析（GC18 / N18 发布方解析；纯函数，order 与 fulfillment 共用）——

// SalesTargets 绑定销售接收人（#4 / #6 / #12 / #13）。
func SalesTargets(o *Order) []string {
	if o.SalesID == nil {
		return nil
	}
	return []string{*o.SalesID}
}

// CustomerSalesSupplierTargets 客户 + 绑定销售 + 非空供应商（#19 / #30）。
func CustomerSalesSupplierTargets(o *Order) []string {
	ids := []string{o.CustomerID}
	if o.SalesID != nil {
		ids = append(ids, *o.SalesID)
	}
	if o.SupplierID != nil {
		ids = append(ids, *o.SupplierID)
	}
	return ids
}

// ProductionTargets 供应商 + 驻场监造（#11，指派后才发布，FF1）。
func ProductionTargets(o *Order) []string {
	var ids []string
	if o.SupplierID != nil {
		ids = append(ids, *o.SupplierID)
	}
	if o.InspectorID != nil {
		ids = append(ids, *o.InspectorID)
	}
	return ids
}

// ShippedTargets 客户 + 销售 + 供应商 + 驻场监造（#17，FF7）。
func ShippedTargets(o *Order) []string {
	ids := CustomerSalesSupplierTargets(o)
	if o.InspectorID != nil {
		ids = append(ids, *o.InspectorID)
	}
	return ids
}
