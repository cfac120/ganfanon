package service

import (
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/google/uuid"
)

// 三类支付结果事件（PAY13）——直发 payment-events、不入 Outbox；仅 order-svc 消费。
const (
	EventTypeSucceeded = "payment.succeeded"
	EventTypeClosed    = "payment.closed"
	EventTypeRefunded  = "payment.refunded"
)

// PaymentEvent 是三类事件的 payload（PAY13 对账契约）：
// 共有字段 event_id / order_id / biz_no / payment_no / payment_type / amount / currency_code，
// 退款事件另有 refund_no / refund_amount；金额均取库内规范十进制字符串。
// event_id 在真实状态迁移后由 uuid.NewString() 生成、不经 Kafka 消息头（§2.2）。
type PaymentEvent struct {
	EventID      string `json:"event_id"`
	OrderID      string `json:"order_id"`
	BizNo        string `json:"biz_no"`
	PaymentNo    string `json:"payment_no"`
	PaymentType  string `json:"payment_type"`
	Amount       string `json:"amount"`
	CurrencyCode string `json:"currency_code"`
	RefundNo     string `json:"refund_no,omitempty"`
	RefundAmount string `json:"refund_amount,omitempty"`
}

// newPaymentEvent 以库内行构造共有字段；event_id 每次生成新 UUID（重放不重复发事件）。
func newPaymentEvent(rec *model.Transaction) PaymentEvent {
	return PaymentEvent{
		EventID:      uuid.NewString(),
		OrderID:      rec.OrderID,
		BizNo:        rec.BizNo,
		PaymentNo:    rec.PaymentNo,
		PaymentType:  rec.PaymentType,
		Amount:       rec.Amount,
		CurrencyCode: rec.CurrencyCode,
	}
}
