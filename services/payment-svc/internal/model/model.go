// Package model 是模拟支付网关的零依赖领域模型（GC25：不含 I/O 与框架依赖）。
//
// 分层（GC25）：model 为纯领域模型；store 为纯持久化；service 层承担状态机 / 幂等 /
// 编排；gRPC handler 为薄壳。
package model

import "time"

// 状态与枚举常量——字面值与 000001 DDL 的 ENUM 定义逐字一致（PAY1 / PAY3 / PAY4 / PAY16）。
// IN_PROGRESS 为派生值、不落库（PAY16）。
const (
	StatusInit     = "INIT"
	StatusSuccess  = "SUCCESS"
	StatusFailed   = "FAILED"
	StatusClosed   = "CLOSED"
	StatusRefunded = "REFUNDED"

	PaymentTypeDeposit = "DEPOSIT"
	PaymentTypeBalance = "BALANCE"

	PaymentMethodPaypal = "PAYPAL"
	PaymentMethodAlipay = "ALIPAY"
	PaymentMethodTT     = "T_T"
)

// Transaction 是 transactions 表的权威支付行（PAY1）。
// 金额为 DECIMAL(12,2) 的规范字符串（GC26，禁浮点 / 禁分 int64）；
// trade_no 在付款成功时才落库，故用指针承载 NULL。
type Transaction struct {
	ID            uint64    `db:"id"`
	BizNo         string    `db:"biz_no"`
	Seq           uint32    `db:"seq"`
	PaymentNo     string    `db:"payment_no"`
	TradeNo       *string   `db:"trade_no"`
	OrderID       string    `db:"order_id"`
	Amount        string    `db:"amount"`
	CurrencyCode  string    `db:"currency_code"`
	PaymentType   string    `db:"payment_type"`
	PaymentMethod string    `db:"payment_method"`
	Status        string    `db:"status"`
	ExpireAt      time.Time `db:"expire_at"`
	CreatedAt     time.Time `db:"created_at"`
}

// Refund 是 refunds 表的退款行（PAY1）。
// 行存在即退款已落库（终态）——无 status 列；reason / idempotency_key 可空。
type Refund struct {
	ID             uint64    `db:"id"`
	RefundNo       string    `db:"refund_no"`
	BizNo          string    `db:"biz_no"`
	Amount         string    `db:"amount"`
	Reason         *string   `db:"reason"`
	IdempotencyKey *string   `db:"idempotency_key"`
	CreatedAt      time.Time `db:"created_at"`
}

// StatsFilter 只承载绝对 UTC 时间边界（PAY15）；service 负责逆序区间判定，
// store 不吞掉该错误。
type StatsFilter struct {
	Start, End *time.Time
}

// PaymentStats 是 GetPaymentStats 的聚合结果（PAY15）。
// 金额字段为 DECIMAL(12,2) 规范字符串；交易四维（总数 / 成功数 / 失败数 / 总金额）
// 一律排除原支付已 REFUNDED 的行，退款只经 RefundedCount / RefundedAmount 体现。
type PaymentStats struct {
	TotalTransactions int64
	SuccessCount      int64
	FailedCount       int64
	RefundedCount     int64
	TotalAmount       string
	RefundedAmount    string
	DepositAmount     string
	BalanceAmount     string
}
