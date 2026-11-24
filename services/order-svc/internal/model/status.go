// Package model 是 order-svc 的纯领域模型（GC25：model 零依赖，
// 不 import store / service / handler 与任何框架）。
// 状态合法出边 map[Status][]Status 只在 internal/order 定义一份（OR1 单一事实源），
// 本包只持有状态词汇与纯值映射，不承载状态机。
package model

// Status 订单十态（OR1 单一事实源；无草稿态、无独立「质检中」状态）。
// PENDING 为入口状态；COMPLETED / CANCELLED 为绝对终态（无出边）。
type Status string

const (
	StatusPending          Status = "PENDING"
	StatusConfirmed        Status = "CONFIRMED"
	StatusSourcing         Status = "SOURCING"
	StatusSourcingReview   Status = "SOURCING_REVIEW"
	StatusSupplierSelected Status = "SUPPLIER_SELECTED"
	StatusInProduction     Status = "IN_PRODUCTION"
	StatusQcPassed         Status = "QC_PASSED"
	StatusShipped          Status = "SHIPPED"
	StatusCompleted        Status = "COMPLETED"
	StatusCancelled        Status = "CANCELLED"
)

// IsTerminal 绝对终态判定（COMPLETED / CANCELLED，OR1）：
// 终态订单不再推进，迟到付款只退款（OR4 / FF9）。
func IsTerminal(s Status) bool {
	return s == StatusCompleted || s == StatusCancelled
}

// ExternalStatus Dashboard 外部六态（OR10 唯一源，与 proto OrderExternalStatus 值号一致）。
// 内部细分态一律不外泄；prepared_at 不是状态、不进状态维度（OR17）。
type ExternalStatus string

const (
	ExternalPending      ExternalStatus = "PENDING"
	ExternalConfirmed    ExternalStatus = "CONFIRMED"
	ExternalInProduction ExternalStatus = "IN_PRODUCTION"
	ExternalShipped      ExternalStatus = "SHIPPED"
	ExternalCompleted    ExternalStatus = "COMPLETED"
	ExternalCancelled    ExternalStatus = "CANCELLED"
)

// ExternalStatusOrder 外部六态固定返回顺序（proto 枚举值号 1–6，OR10：
// status_distribution 固定全部 6 行含零值，不得只返回非零态）。
var ExternalStatusOrder = []ExternalStatus{
	ExternalPending, ExternalConfirmed, ExternalInProduction,
	ExternalShipped, ExternalCompleted, ExternalCancelled,
}

// ToExternalStatus 内部十态 → 外部六态合并映射（OR10）：
// CONFIRMED/SOURCING/SOURCING_REVIEW/SUPPLIER_SELECTED → CONFIRMED；
// IN_PRODUCTION/QC_PASSED → IN_PRODUCTION；其余同名。
func ToExternalStatus(s Status) ExternalStatus {
	switch s {
	case StatusConfirmed, StatusSourcing, StatusSourcingReview, StatusSupplierSelected:
		return ExternalConfirmed
	case StatusInProduction, StatusQcPassed:
		return ExternalInProduction
	case StatusPending:
		return ExternalPending
	case StatusShipped:
		return ExternalShipped
	case StatusCompleted:
		return ExternalCompleted
	case StatusCancelled:
		return ExternalCancelled
	default:
		return ""
	}
}

// PaymentType 支付单类型（与 payment-svc transactions.payment_type 同枚举，PAY1）。
type PaymentType string

const (
	PaymentDeposit PaymentType = "DEPOSIT"
	PaymentBalance PaymentType = "BALANCE"
)

// ValidPaymentType 支付类型白名单（收银台重开入参校验，§9.3）。
func ValidPaymentType(t PaymentType) bool {
	return t == PaymentDeposit || t == PaymentBalance
}

// PaymentStatus 支付单状态（PAY16 五态为台账列值域；IN_PROGRESS 仅出现在
// QueryPayment 响应——ConfirmPay 处理中，永不落台账，OR2 / PAY11 ⑤）。
type PaymentStatus string

const (
	PaymentInit       PaymentStatus = "INIT"
	PaymentSuccess    PaymentStatus = "SUCCESS"
	PaymentFailed     PaymentStatus = "FAILED"
	PaymentClosed     PaymentStatus = "CLOSED"
	PaymentRefunded   PaymentStatus = "REFUNDED"
	PaymentInProgress PaymentStatus = "IN_PROGRESS"
)

// SagaAction 补偿动作五类（OR13：前三取消类各代表一个区间的完整取消编排，
// 后两退款类按单笔支付 biz_no 独立记录、不重入取消编排）。
type SagaAction string

const (
	SagaCancelPending          SagaAction = "cancel_pending"
	SagaCancelBeforeProduction SagaAction = "cancel_before_production"
	SagaCancelInProduction     SagaAction = "cancel_in_production"
	SagaRefundAfterCancel      SagaAction = "refund_after_cancel"
	SagaRefundAfterCompleted   SagaAction = "refund_after_completed"
)

// IsCancelAction 取消类 action 判定（worker 分派用：取消类重入 OR7/OR8 完整编排，
// 退款类只做单笔支付调和，OR13）。
func IsCancelAction(a SagaAction) bool {
	return a == SagaCancelPending || a == SagaCancelBeforeProduction || a == SagaCancelInProduction
}

// SagaStatus 补偿行状态（OR13：RETRYING 可被 leader 扫描；FAILED 十次耗尽进人工列表；
// SUCCEEDED 仅在终态与事件全部提交 / 退款调和完成后置位）。
type SagaStatus string

const (
	SagaRetrying  SagaStatus = "RETRYING"
	SagaFailed    SagaStatus = "FAILED"
	SagaSucceeded SagaStatus = "SUCCEEDED"
)

// 媒体用途（order_media.purpose 唯一落库点；下载二次校验依据，禁路径猜测，FF8 / GC39）。
const (
	MediaPurposeQCReport = "qc_report"
	MediaPurposeBL       = "bl"
)

// 质量要求枚举（CR2 / O1，0–5 与 user-svc U9 同款六值；订单级单值、缺省 1=SGS。
// 本服务自实现白名单校验——既有 ValidQualityStandard 仅在 user-svc internal，ST2 禁跨服务引用）。
const (
	QualityNone    = 0
	QualitySGS     = 1
	QualityISO9001 = 2
	QualityCE      = 3
	QualityFDA     = 4
	QualityLFGB    = 5
)

// ValidQualityStandard 0–5 白名单（CR2：越界 400；指针入参保留显式 0，缺省才为 1）。
func ValidQualityStandard(q int) bool {
	return q >= QualityNone && q <= QualityLFGB
}

// Actor 调用方身份（REST 认证用户；Kafka / leader 系统动作的审计 user_id="-"
// 口径在 service 层表达，不进本结构）。
type Actor struct {
	UserID string
	Role   string
}
