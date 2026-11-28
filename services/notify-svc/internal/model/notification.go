package model

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// email_status 取值（N32）：内部投递状态，不出 REST 响应。
// none = 该通知无邮件通道 / pending = 待发 / sent = 已成功。
// N22 幂等命中分支据本字段判「已成功则不重发」。
const (
	EmailNone    = "none"
	EmailPending = "pending"
	EmailSent    = "sent"
)

// ref_type 取值（N32 / §2.2 通知事件公共 payload ③）：inbox 行据此回链业务实体。
const (
	RefTypeOrder          = "order"
	RefTypeSourcing       = "sourcing"
	RefTypeSupplier       = "supplier"
	RefTypeCouponInstance = "coupon_instance"
)

// NtfOnlineInquiry 属 N12 全矩阵，可用于 inbox 筛选；#1 本身不产生 inbox 行。
const NtfOnlineInquiry = "#1"

// Kafka 通知事件名（N12 矩阵的 18 条 Kafka 通知），路由与消费组共用。
const (
	EventOrderDepositPaid                  = "order.deposit.paid"
	EventContractSigned                    = "contract.signed"
	EventSourcingPublished                 = "sourcing.published"
	EventSourcingQuoteDeadline             = "sourcing.quote.deadline"
	EventSourcingSupplierSelected          = "sourcing.supplier.selected"
	EventOrderProductionStarted            = "order.production.started"
	EventOrderProgressUpdated              = "order.progress.updated"
	EventOrderQCRecorded                   = "order.qc.recorded"
	EventOrderBLGenerated                  = "order.bl.generated"
	EventOrderShipped                      = "order.shipped"
	EventOrderCompleted                    = "order.completed"
	EventSourcingReviewStarted             = "sourcing.review.started"
	EventCouponExpiring                    = "coupon.expiring"
	EventCouponIssued                      = "coupon.issued"
	EventOrderCancelledNotified            = "order.cancelled.notified"
	EventUserSupplierRegistrationSubmitted = "user.supplier_registration.submitted"
	EventUserSupplierReviewCompleted       = "user.supplier_review.completed"
	EventSourcingCancelled                 = "sourcing.cancelled"
)

// 通知编号常量（N12 矩阵的 18 条 Kafka 通知）。
// 编号非连续、缺号封存不复用——不得按 1..19 重新编号。
const (
	NtfDepositPaid                   = "#4"  // order.deposit.paid
	NtfContractSigned                = "#6"  // contract.signed
	NtfSourcingPublished             = "#7"  // sourcing.published
	NtfQuoteDeadline                 = "#8"  // sourcing.quote.deadline
	NtfSupplierSelected              = "#10" // sourcing.supplier.selected
	NtfProductionStarted             = "#11" // order.production.started
	NtfProgressUpdated               = "#12" // order.progress.updated
	NtfQCRecorded                    = "#13" // order.qc.recorded
	NtfBLGenerated                   = "#16" // order.bl.generated
	NtfShipped                       = "#17" // order.shipped
	NtfCompleted                     = "#19" // order.completed
	NtfReviewStarted                 = "#22" // sourcing.review.started
	NtfCouponExpiring                = "#25" // coupon.expiring
	NtfCouponIssued                  = "#26" // coupon.issued
	NtfOrderCancelled                = "#30" // order.cancelled.notified
	NtfSupplierRegistrationSubmitted = "#31" // user.supplier_registration.submitted
	NtfSupplierReviewCompleted       = "#32" // user.supplier_review.completed
	NtfSourcingCancelled             = "#33" // sourcing.cancelled
)

// Notification 是 notifications（inbox）集合的一行（N32，12 字段 + _id）。
//
// _id 为 ObjectId（GC27 例外）：REST 的 {id} 与游标取其 hex 串。
// 幂等键 = {event_id, target_user_id} 唯一索引（N17）——漏建则 Kafka 重复消费产生重复站内消息。
// RefID / Language 可为 NULL：前者是事件未带实体 ID，后者是目录未解析到语言偏好（N21 分流）。
type Notification struct {
	ID           bson.ObjectID `bson:"_id,omitempty"`
	UserID       string        `bson:"user_id"`
	Type         string        `bson:"type"`
	Title        string        `bson:"title"`
	Body         string        `bson:"body"`
	Read         bool          `bson:"read"`
	EventID      string        `bson:"event_id"`
	TargetUserID string        `bson:"target_user_id"`
	RefType      string        `bson:"ref_type"`
	RefID        *string       `bson:"ref_id"`
	Language     *string       `bson:"language"`
	EmailStatus  string        `bson:"email_status"`
	CreatedAt    time.Time     `bson:"created_at"`
}
