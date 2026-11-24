package order

// L18 order 组审计 action 全集（恰 20 个，不多不少；result 仅用 L19 已登记值）。
// 调用收敛于本包 audit 辅助函数；REST user_id 为操作者 UUID，Kafka / leader
// 系统动作为 "-"（L26）；resource 四类 = order:{order_no} / payment:{payment_no} /
// media:{object_key} / dead_letter:{id}（L20 ④），无单一实体关联的动作取固定占位
// "-"（noResource，L20 ②）。
const (
	ActionCreateOrder              = "create_order"
	ActionCreatePayment            = "create_payment"
	ActionReadonlyReject           = "readonly_reject"
	ActionSubmitSignature          = "submit_signature"
	ActionAdvanceOrder             = "advance_order"
	ActionCancelOrder              = "cancel_order"
	ActionSagaCompensate           = "saga_compensate"
	ActionStartProduction          = "start_production"
	ActionRecordQC                 = "record_qc"
	ActionRecordShipping           = "record_shipping"
	ActionOrderStaffAssigned       = "order_staff_assigned"
	ActionAutoCancelStuck          = "auto_cancel_stuck"
	ActionAutoRefundAfterCancel    = "auto_refund_after_cancel"
	ActionAutoRefundAfterCompleted = "auto_refund_after_completed"
	ActionManualFinish             = "manual_finish"
	ActionOpsReplay                = "ops_replay"
	ActionEventConsumed            = "event_consumed"
	ActionDeadLetter               = "dead_letter"
	ActionPresign                  = "presign"
	ActionMediaUpload              = "media_upload"
)

// L19 本服务用到的 result 取值（登记值，不得自造）。
const (
	ResultSuccess          = "success"
	ResultPassed           = "passed"
	ResultSigned           = "signed"
	ResultFailed           = "failed"
	ResultRejected         = "rejected"
	ResultQuotaExceeded    = "quota_exceeded"
	ResultPriceMismatch    = "price_mismatch"
	ResultCouponInvalid    = "coupon_invalid"
	ResultMoqNotMet        = "moq_not_met"
	ResultSalesUnbound     = "sales_unbound"
	ResultSignatureInvalid = "signature_invalid"
)

// systemUser 系统动作（Kafka / leader）审计 user_id（L26）。
const systemUser = "-"

// noResource 无单一实体关联的动作的 resource 固定占位（L20 ②：不得留空、不得写
// 自由文本、不得用 `order:-` / `order:unknown` 等虚构业务 ID）。本服务唯一适用面 =
// CR2 只读校验拒绝（readonly_reject）——校验发生在落库前，此刻无订单实体。
const noResource = "-"

// orderResource / paymentResource / mediaResource / deadLetterResource L20 ④ 资源串。
func orderResource(orderNo string) string     { return "order:" + orderNo }
func paymentResource(paymentNo string) string { return "payment:" + paymentNo }
func mediaResource(objectKey string) string   { return "media:" + objectKey }
func deadLetterResource(id string) string     { return "dead_letter:" + id }
