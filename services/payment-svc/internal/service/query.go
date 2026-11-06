package service

import (
	"context"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"

	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Query 实现幂等查单（PAY11，含惰性关单写副作用）：
//
//  1. payment_no 非空时忽略 biz_no（二选一语义）；无记录 → NotFound；
//  2. MySQL 终态优先：SUCCESS / CLOSED / REFUNDED 直接返回并重算 token，完全不读 Redis；
//  3. INIT / FAILED 先读 CONFIRM 占位：PENDING → 派生 IN_PROGRESS（不落库）；
//  4. FAILED 不惰性关单；未过期 INIT 返回 INIT；
//  5. 过期 INIT 惰性关单：CAS affected=1 → 发布 closed 一次并返回 CLOSED；
//     affected=0 回读——终态直接返回，仍非终态则重查 CONFIRM（不把竞争中的单误报为稳定态）。
//
// 读路径承担写副作用：惰性关单幂等、重复调用无副作用（PAY11 ③）。
// 两键皆空由 gRPC 薄壳与 CEL 拦截；此处为编排层导出 API 自身的边界防线，
// 避免绕过薄壳的直接调用落到 *nil 解引用 panic（GR100）。
func (s *Service) Query(ctx context.Context, bizNo, paymentNo *string) (*paymentv1.QueryPaymentResponse, error) {
	if bizNo == nil && paymentNo == nil {
		return nil, status.Error(codes.InvalidArgument, "payment: query key required")
	}
	var rec *model.Transaction
	var err error
	if paymentNo != nil {
		rec, err = s.store.FindByPaymentNo(ctx, *paymentNo)
	} else {
		rec, err = s.store.FindByBizNo(ctx, *bizNo)
	}
	if err != nil {
		return nil, errToStatus(ctx, err)
	}
	if rec == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}

	// 终态优先（加速层不得遮蔽权威判据，PAY11）。
	if isTerminalStatus(rec.Status) {
		return s.queryResponse(ctx, rec, rec.Status)
	}

	pending, perr := s.idem.Pending(ctx, rec.BizNo, opConfirm)
	if perr != nil {
		return nil, s.redisUnavailable(ctx, opConfirm, perr)
	}
	if pending {
		return s.queryResponse(ctx, rec, statusInProgress)
	}
	if rec.Status == model.StatusFailed {
		return s.queryResponse(ctx, rec, rec.Status) // FAILED 不惰性关单（PAY16）
	}
	if !s.now().After(rec.ExpireAt) {
		return s.queryResponse(ctx, rec, rec.Status) // 未过期 INIT
	}

	// 过期 INIT：惰性关单 CAS（首次命中时由 closeAndAnnounce 发布事件并写审计）。
	re, closed, cerr := s.closeAndAnnounce(ctx, rec.PaymentNo)
	if cerr != nil {
		return nil, cerr
	}
	if closed {
		return s.queryResponse(ctx, re, re.Status)
	}

	// CAS 落败：回读。
	re, ferr := s.store.FindByPaymentNo(ctx, rec.PaymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if re == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}
	if isTerminalStatus(re.Status) {
		return s.queryResponse(ctx, re, re.Status)
	}
	// 仍非终态：重查 CONFIRM 占位，防止把竞争中的单误报为稳定 INIT / FAILED（PAY11 ③）。
	pending, perr = s.idem.Pending(ctx, re.BizNo, opConfirm)
	if perr != nil {
		return nil, s.redisUnavailable(ctx, opConfirm, perr)
	}
	if pending {
		return s.queryResponse(ctx, re, statusInProgress)
	}
	return s.queryResponse(ctx, re, re.Status)
}

// statusInProgress 是 IN_PROGRESS 派生值的内部字面值（不落库，PAY16）。
const statusInProgress = "IN_PROGRESS"

// queryResponse 装配七字段响应（PAY11 清单：payment_no / status / payment_type /
// amount+currency_code / expire_at / pay_token / order_id）；
// pay_token 不落库，查询路径按库内回读值重算（PAY2 / PAY11）。
func (s *Service) queryResponse(ctx context.Context, rec *model.Transaction, statusName string) (*paymentv1.QueryPaymentResponse, error) {
	token, err := derivePayToken(rec, s.hmacKey)
	if err != nil {
		return nil, errToStatus(ctx, err)
	}
	resp := &paymentv1.QueryPaymentResponse{
		PaymentNo:   rec.PaymentNo,
		Status:      transactionStatusEnum(statusName),
		Amount:      moneyOf(rec),
		ExpireAt:    timestamppb.New(rec.ExpireAt),
		PayToken:    token,
		OrderId:     rec.OrderID,
		PaymentType: paymentTypeEnumOf(rec.PaymentType),
	}
	return resp, nil
}

func moneyOf(rec *model.Transaction) *commonv1.Money {
	return &commonv1.Money{Amount: rec.Amount, CurrencyCode: rec.CurrencyCode}
}

func paymentTypeEnumOf(s string) paymentv1.PaymentType {
	if s == model.PaymentTypeBalance {
		return paymentv1.PaymentType_PAYMENT_TYPE_BALANCE
	}
	return paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT
}
