package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// OrderFlow 是可组合订单句柄（阶段 7 §7.3，R5 归阶段 7）：保存订单/合同/支付/券 ID。
// pay_token 仅内存持有，绝不入证据（GC46）。全部经真实外部入口。

// OrderItemInput 是下单行（sku_id / qty / snapshot_price，CR2）。
type OrderItemInput struct {
	SkuID         string
	Qty           int
	SnapshotPrice string
}

// OrderSnapshot 是下单响应内 order 的关键字段（OR11 详情字段集子集）。
type OrderSnapshot struct {
	OrderID         string  `json:"order_id"`
	OrderNo         string  `json:"order_no"`
	Status          string  `json:"status"`
	QualityStandard int     `json:"quality_standard"`
	TotalAmount     string  `json:"total_amount"`
	CouponAmount    string  `json:"coupon_amount"`
	PreparedAt      *string `json:"prepared_at"`
	ConfirmedAt     *string `json:"confirmed_at"`
	SourcingAt      *string `json:"sourcing_at"`
}

// CreateOrderResp 是 POST /orders 成功响应（OR16：{order, payment_no, pay_token, expire_at}）。
type CreateOrderResp struct {
	Order     OrderSnapshot `json:"order"`
	PaymentNo string        `json:"payment_no"`
	PayToken  string        `json:"pay_token"`
	ExpireAt  string        `json:"expire_at"`
}

// CreateOrderRaw 发起下单（Idempotency-Key 头必填，OR16），返回原始响应供正/负向断言。
// couponID nil = 无券；quality nil = 缺省 SGS(1)。
func CreateOrderRaw(ctx context.Context, customer *Actor, items []OrderItemInput, couponID *string, quality *int, deliveryAddress, idemKey string) (*RawResponse, error) {
	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		rows = append(rows, map[string]any{"sku_id": it.SkuID, "qty": it.Qty, "snapshot_price": it.SnapshotPrice})
	}
	bodyMap := map[string]any{"items": rows, "delivery_address": deliveryAddress}
	if couponID != nil {
		bodyMap["coupon_id"] = *couponID
	}
	if quality != nil {
		bodyMap["quality_standard"] = *quality
	}
	body, _ := json.Marshal(bodyMap)
	return customer.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}, "Idempotency-Key": []string{idemKey}},
	})
}

// DecodeCreateOrder 解码下单成功响应。
// DecodeCreateOrder 解码下单成功响应并校验时间与金额字段。
func DecodeCreateOrder(resp *RawResponse) (*CreateOrderResp, error) {
	var out CreateOrderResp
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("解码下单响应: %w", err)
	}
	if err := CheckISO8601UTC(out.ExpireAt); err != nil {
		return nil, fmt.Errorf("expire_at: %w", err)
	}
	if err := CheckDecimalString(out.Order.TotalAmount); err != nil {
		return nil, err
	}
	if err := CheckDecimalString(out.Order.CouponAmount); err != nil {
		return nil, err
	}
	for _, ts := range []*string{out.Order.PreparedAt, out.Order.ConfirmedAt, out.Order.SourcingAt} {
		if err := validateOptionalUTCField("order timestamp", ts); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

// ContractView 是 GET /orders/{id}/contract 响应（CR5 / §9.3）。
type ContractView struct {
	HTML           string  `json:"html"`
	SigningPayload string  `json:"signing_payload"`
	DocumentHash   string  `json:"document_hash"`
	Status         string  `json:"status"`
	SignedAt       *string `json:"signed_at"`
	VoidedAt       *string `json:"voided_at"`
}

// OrderFlow 保存一轮订单编排的句柄与支付凭据（pay_token 仅内存）。
type OrderFlow struct {
	Kit       *Kit
	Customer  *Actor
	OrderID   string
	OrderNo   string
	PaymentNo string
	ExpireAt  string
	CouponID  string
	payToken  string
}

// NewOrderFlow 下单成功（200）后构造 OrderFlow。
func NewOrderFlow(ctx context.Context, kit *Kit, customer *Actor, items []OrderItemInput, couponID *string, quality *int, deliveryAddress, idemKey string) (*OrderFlow, error) {
	resp, err := CreateOrderRaw(ctx, customer, items, couponID, quality, deliveryAddress, idemKey)
	if err != nil {
		return nil, fmt.Errorf("下单: %w", err)
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("下单: %w", err)
	}
	out, err := DecodeCreateOrder(resp)
	if err != nil {
		return nil, err
	}
	if out.Order.OrderID == "" || out.PaymentNo == "" || out.PayToken == "" {
		return nil, fmt.Errorf("下单响应缺 order_id/payment_no/pay_token")
	}
	of := &OrderFlow{
		Kit: kit, Customer: customer, OrderID: out.Order.OrderID, OrderNo: out.Order.OrderNo,
		PaymentNo: out.PaymentNo, ExpireAt: out.ExpireAt, payToken: out.PayToken,
	}
	if couponID != nil {
		of.CouponID = *couponID
	}
	return of, nil
}

// MatchesPaymentCredentials 比较支付凭据而不将 pay_token 暴露给测试日志。
func (of *OrderFlow) MatchesPaymentCredentials(paymentNo, payToken, expireAt string) bool {
	return of.PaymentNo == paymentNo && of.payToken == payToken && of.ExpireAt == expireAt
}

// PayTokenValue 返回当前 pay_token（仅内存持有）。仅供并发 confirm / 重开负向用例构造请求；
// 绝不入证据/日志（GC46）。
func (of *OrderFlow) PayTokenValue() string { return of.payToken }

// GetContract 取合同（CR5）。
func (of *OrderFlow) GetContract(ctx context.Context) (*ContractView, error) {
	resp, err := of.Customer.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/orders/" + of.OrderID + "/contract", BusinessID: of.OrderID})
	if err != nil {
		return nil, err
	}
	if err := CheckStatus(resp, http.StatusOK); err != nil {
		return nil, fmt.Errorf("取合同: %w", err)
	}
	var cv ContractView
	if err := json.Unmarshal(resp.Body, &cv); err != nil {
		return nil, fmt.Errorf("解码合同: %w", err)
	}
	if err := validateOptionalUTCField("contract signed_at", cv.SignedAt); err != nil {
		return nil, err
	}
	if err := validateOptionalUTCField("contract voided_at", cv.VoidedAt); err != nil {
		return nil, err
	}
	return &cv, nil
}

// SignContract 提交签章（CT3）：以真实客户私钥对 document_hash 双层哈希签名。返回原始响应
// （200 {verified:true,...} 或 {verified:false, reason_code}；归属/hash 错误为 403/400）。
func (of *OrderFlow) SignContract(ctx context.Context, certID, documentHash string) (*RawResponse, error) {
	sig, err := ContractSign(of.Customer.RSAKey, documentHash)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{"cert_id": certID, "document_hash": documentHash, "signature": sig})
	return of.Customer.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/contract/signatures", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
	})
}

// SignContractWithSig 以指定 cert_id 与签名值提交（负向：他人证书 / 错误签名 / 错误 hash）。
func (of *OrderFlow) SignContractWithSig(ctx context.Context, certID, documentHash, signature string) (*RawResponse, error) {
	body, _ := json.Marshal(map[string]string{"cert_id": certID, "document_hash": documentHash, "signature": signature})
	return of.Customer.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/contract/signatures", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
	})
}

// CashierView 是收银台取数响应（OR19 / PAY11，含 pay_token）。
type CashierView struct {
	PaymentNo    string  `json:"payment_no"`
	Amount       string  `json:"amount"`
	CurrencyCode string  `json:"currency_code"`
	ExpireAt     *string `json:"expire_at"`
	Status       string  `json:"status"`
	PaymentType  string  `json:"payment_type"`
	PayToken     string  `json:"pay_token"`
	OrderID      string  `json:"order_id"`
}

// CashierGet 收银台取数（GET /payments/{payment_no}，客户归属）。
func (of *OrderFlow) CashierGet(ctx context.Context, paymentNo string) (*CashierView, *RawResponse, error) {
	resp, err := of.Customer.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/api/v1/payments/" + paymentNo, BusinessID: of.OrderID})
	if err != nil {
		return nil, nil, err
	}
	if resp.Status != http.StatusOK {
		return nil, resp, fmt.Errorf("收银台取数: %w", CheckStatus(resp, http.StatusOK))
	}
	var cv CashierView
	if err := json.Unmarshal(resp.Body, &cv); err != nil {
		return nil, resp, fmt.Errorf("解码收银台: %w", err)
	}
	if err := validateOptionalUTCField("payment expire_at", cv.ExpireAt); err != nil {
		return nil, resp, err
	}
	if err := CheckDecimalString(cv.Amount); err != nil {
		return nil, resp, err
	}
	return &cv, resp, nil
}

// CashierConfirm 模拟付款（POST /cashier/{payment_no}/confirm），返回原始响应（{payment_no,status}）。
func (of *OrderFlow) CashierConfirm(ctx context.Context, paymentNo, payToken string) (*RawResponse, error) {
	body, _ := json.Marshal(map[string]string{"pay_token": payToken})
	return of.Customer.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/cashier/" + paymentNo + "/confirm", Body: body,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: of.OrderID,
	})
}

// CashierCancel 收银台取消（ClosePayment），返回原始响应。
func (of *OrderFlow) CashierCancel(ctx context.Context, paymentNo string) (*RawResponse, error) {
	return of.Customer.Do(ctx, RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/cashier/" + paymentNo + "/cancel", BusinessID: of.OrderID,
	})
}

// PayDepositResult 记录有界重试的实际尝试数（≥10 提示环境异常，§7.3）与成功 confirm 请求的 trace ID。
type PayDepositResult struct {
	Attempts int
	Status   string
	TraceID  string
}

// payDepositRetryBudget 是 PayDepositUntilSuccess 的总时长上限（测试预算非 SLO）：上限 20 次尝试，每次受
// 账号级限速（≤4 rps）与请求耗时约束，另留 429 按 Retry-After（通常 1s）冷却的余量；ctx 无 deadline 时
// 「持续 429」不会无限循环。
const payDepositRetryBudget = 2 * time.Minute

// PayDepositUntilSuccess 仅对同一支付单 + 同一 pay_token 的明确 FAILED 做有界重试（PAY16）。
// 遇 SUCCESS 停止；其他业务/系统错误立即失败；429 按 Retry-After 等待重试、不计尝试数（仍由 client 计入
// 非预期 429）。不宣称数学确定性（90%/10% 随机，PAY6）。
// 无论成败都把实际尝试数写入状态证据（pay_deposit_attempts，business_id=order_id）：≥10 是环境异常信号。
func (of *OrderFlow) PayDepositUntilSuccess(ctx context.Context, maxAttempts int) (*PayDepositResult, error) {
	if maxAttempts < 1 {
		return nil, fmt.Errorf("付款重试上限须 ≥1，得 %d", maxAttempts)
	}
	ctx, cancel := context.WithTimeout(ctx, payDepositRetryBudget)
	defer cancel()
	record := func(attempts int, status, outcome string) error {
		if of.Kit == nil {
			return nil
		}
		return of.Kit.SaveState(StateCurrent, "pay_deposit_attempts", of.OrderID, map[string]any{
			"payment_no": of.PaymentNo, "attempts": attempts, "status": status, "outcome": outcome,
			"env_hint_attempts_ge_10": attempts >= 10,
		})
	}
	attempts := 0
	for attempts < maxAttempts {
		resp, err := of.CashierConfirm(ctx, of.PaymentNo, of.payToken)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("收银台付款: %w", err), record(attempts, "", "transport_error"))
		}
		if resp.Status == http.StatusTooManyRequests {
			wait := retryAfterDuration(resp.Header.Get("Retry-After"))
			select {
			case <-ctx.Done():
				return nil, errors.Join(ctx.Err(), record(attempts, "", "rate_limited_timeout"))
			case <-time.After(wait):
			}
			continue // 不计尝试数
		}
		attempts++
		if err := CheckStatus(resp, http.StatusOK); err != nil {
			return nil, errors.Join(fmt.Errorf("收银台付款（尝试 %d）: %w", attempts, err), record(attempts, "", "http_error"))
		}
		var out struct {
			PaymentNo string `json:"payment_no"`
			Status    string `json:"status"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return nil, errors.Join(fmt.Errorf("解码付款响应: %w", err), record(attempts, "", "decode_error"))
		}
		switch out.Status {
		case "SUCCESS":
			if err := record(attempts, out.Status, "success"); err != nil {
				return nil, fmt.Errorf("写付款尝试数证据: %w", err)
			}
			return &PayDepositResult{Attempts: attempts, Status: out.Status, TraceID: resp.RequestTraceID}, nil
		case "FAILED":
			continue // 同单同 token 重试
		default:
			return nil, errors.Join(
				fmt.Errorf("付款返回非 SUCCESS/FAILED 状态 %q（尝试 %d）", out.Status, attempts),
				record(attempts, out.Status, "unexpected_status"))
		}
	}
	return &PayDepositResult{Attempts: attempts, Status: "FAILED"},
		errors.Join(fmt.Errorf("付款 %d 次仍 FAILED（超限）", maxAttempts), record(attempts, "FAILED", "exhausted"))
}

func retryAfterDuration(v string) time.Duration {
	if v == "" {
		return time.Second
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return time.Second
}

// WaitOrderStatus 有界等待订单落库状态到达 want（只读观察账号），返回到达时的行。
// 超时失败附业务 ID 与最后状态（判据 3）。
func WaitOrderStatus(ctx context.Context, kit *Kit, obs *Observers, orderID, want string, budget time.Duration) (*OrderRow, error) {
	var last *OrderRow
	err := kit.Eventually(ctx, "订单状态推进到 "+want, orderID, budget, func() (bool, string, error) {
		row, found, err := obs.OrderByID(ctx, orderID)
		if err != nil {
			return false, "", err
		}
		if !found {
			return false, "order row not found", nil
		}
		last = row
		if row.Status == want {
			return true, "status=" + row.Status, nil
		}
		return false, "status=" + row.Status, nil
	})
	if err != nil {
		return last, err
	}
	return last, nil
}
