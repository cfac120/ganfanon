package model

import "time"

// 事件 DTO（§2.2 跨服务契约 + 计划组件⑤ payload 表）。
// 出站 11 类一律经 Outbox 发布 order-events：event_id = Outbox 行 id（发布方预生成
// UUID 同值写入 OutboxRecord.ID 与 payload 顶层 event_id，GC18 / §2.2）；
// 通知事件另携发布方解析好的 target_user_ids（GC18 / N18 双轨制，notify-svc 不反查）。
// 入站 3 类：sourcing-events 两条（EV1 / EV2）+ payment-events 一条（PAY13）。

// —— 入站 ——

// SourcingReviewStartedEvent sourcing.review.started 消费入站（EV1：payload 必携
// order_id——topic 按 sourcing_id 分区，据此映射回订单）。
type SourcingReviewStartedEvent struct {
	EventID string `json:"event_id"`
	OrderID string `json:"order_id"`
}

// SourcingSupplierSelectedEvent sourcing.supplier.selected 消费入站（EV2 / S16）。
// SelectedAt 取事件原值落 supplier_selected_at（不得用本地 Clock）；
// QuoteLeadDays 缺省为 NULL（manual 指定无报价）；不携报价金额（供应商视角裁剪）。
type SourcingSupplierSelectedEvent struct {
	EventID       string    `json:"event_id"`
	OrderID       string    `json:"order_id"`
	SupplierID    string    `json:"supplier_id"`
	SelectedAt    time.Time `json:"selected_at"`
	QuoteLeadDays *int      `json:"quote_lead_days"`
}

// PaymentEvent payment.succeeded / payment.closed / payment.refunded 消费入站
// （PAY13：三者必携 event_id / order_id / biz_no / payment_no / payment_type /
// amount / currency_code；refunded 另携 refund_no / refund_amount）。
// 事件只是加速器，查单才是裁决（OR4）。
type PaymentEvent struct {
	EventID      string      `json:"event_id"`
	OrderID      string      `json:"order_id"`
	BizNo        string      `json:"biz_no"`
	PaymentNo    string      `json:"payment_no"`
	PaymentType  PaymentType `json:"payment_type"`
	Amount       string      `json:"amount"`
	CurrencyCode string      `json:"currency_code"`
	RefundNo     string      `json:"refund_no,omitempty"`
	RefundAmount string      `json:"refund_amount,omitempty"`
}

// —— 出站：服务间状态推进事件 ——

// ConfirmedItem order.confirmed.items[] 元素（S1 sourcing_requests.items 唯一数据源；
// 发布时从 order_items 下单快照读出，不回查 product-svc，OR6）。
type ConfirmedItem struct {
	ProductName string `json:"product_name"`
	Spec        string `json:"spec"`
	Qty         int    `json:"qty"`
}

// OrderConfirmedEvent order.confirmed（方案 SE1；仅 sourcing-svc 消费、非通知事件）。
// Categories 由本服务自 order_items.category 去重聚合；QualityStandard 取
// orders.quality_standard；SalesID 无绑定为 NULL（S16 防御口径）。
type OrderConfirmedEvent struct {
	EventID         string          `json:"event_id"`
	OrderID         string          `json:"order_id"`
	SalesID         *string         `json:"sales_id"`
	Categories      []string        `json:"categories"`
	QualityStandard int             `json:"quality_standard"`
	CurrencyCode    string          `json:"currency_code"`
	TotalAmount     string          `json:"total_amount"`
	Items           []ConfirmedItem `json:"items"`
}

// CompletedItem order.completed.items[] 元素（FF9 / PR14 ② 行为发券维度校验；
// 取自 order_items 下单快照、不含任何金额字段）。
type CompletedItem struct {
	SkuID     string `json:"sku_id"`
	ProductID string `json:"product_id"`
	Category  string `json:"category"`
	Pattern   string `json:"pattern"`
	Qty       int    `json:"qty"`
}

// OrderCompletedEvent order.completed（方案 SE7；#19 唯一载体，product-svc 行为发券 +
// notify-svc #19）。TargetUserIDs = 客户 + 绑定销售 + 非空供应商（发布方解析）；
// RegionID 取下单快照、不经 user-svc 反查（O1 / FF9）。
type OrderCompletedEvent struct {
	EventID       string          `json:"event_id"`
	OrderID       string          `json:"order_id"`
	ProductIDs    []string        `json:"product_ids"`
	TargetUserIDs []string        `json:"target_user_ids"`
	CustomerID    string          `json:"customer_id"`
	RegionID      int             `json:"region_id"`
	Items         []CompletedItem `json:"items"`
}

// OrderCancelledEvent order.cancelled（方案 SE8；仅 sourcing-svc 消费——中止竞价 /
// 墓碑，notify-svc 不消费；#30 一律由 OrderCancelledNotified 承载，OR9 / S17）。
type OrderCancelledEvent struct {
	EventID string `json:"event_id"`
	OrderID string `json:"order_id"`
}

// —— 出站：通知事件（公共契约 event_id / target_user_ids / order_id，§2.2 ①②③）——

// OrderCancelledNotifiedEvent order.cancelled.notified（方案 SE13；#30 单一投递路径，
// 全区间统一：客户 + 绑定销售 + 非空供应商，OR9）。
type OrderCancelledNotifiedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// OrderDepositPaidEvent order.deposit.paid（#4 定金支付成功 → 销售；
// 与 PENDING→CONFIRMED 同事务写 Outbox，OR6）。
type OrderDepositPaidEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// ContractSignedEvent contract.signed（#6 合同已签章 → 销售；签章时间写入同事务，CR5）。
type ContractSignedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// OrderProductionStartedEvent order.production.started（#11 生产单已下发 →
// 供应商 + 驻场监造；指派后才发布，FF1）。
type OrderProductionStartedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// OrderProgressUpdatedEvent order.progress.updated（#12 生产进度更新 → 绑定销售；
// 追加式天然非幂等，每次各携独立 event_id，FF2）。
type OrderProgressUpdatedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}

// OrderQcRecordedEvent order.qc.recorded（#13 质检结果 → 绑定销售；passed / failed
// 共用一条通知，ReworkReason failed 必填，FF5）。
type OrderQcRecordedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
	Result        string   `json:"result"`
	ReworkReason  string   `json:"rework_reason,omitempty"`
}

// OrderBlGeneratedEvent order.bl.generated（#16 提单已生成 → 仅客户；
// BlDownloadURL 以 S3_PUBLIC_ENDPOINT 签 24h、仅经 Kafka 内部传递不入前端与日志，
// URLExpiresAt 供 notify-svc 判重放降级，FF8 / N20）。
type OrderBlGeneratedEvent struct {
	EventID       string    `json:"event_id"`
	OrderID       string    `json:"order_id"`
	TargetUserIDs []string  `json:"target_user_ids"`
	BlObjectKey   string    `json:"bl_object_key"`
	BlDownloadURL string    `json:"bl_download_url"`
	URLExpiresAt  time.Time `json:"url_expires_at"`
}

// OrderShippedEvent order.shipped（#17 订单已出运 → 客户 + 销售 + 供应商 + 驻场监造；
// 与 #16 为两条独立 outbox 行、投递无原子性，FF8）。
type OrderShippedEvent struct {
	EventID       string   `json:"event_id"`
	OrderID       string   `json:"order_id"`
	TargetUserIDs []string `json:"target_user_ids"`
}
