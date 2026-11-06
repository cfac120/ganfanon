// Package grpc 是 payment-svc 的入站薄壳（GC25）：PaymentServer 嵌入
// UnimplementedPaymentServiceServer 并实现六个 RPC，只做枚举与领域字面值转换、
// optional presence、Timestamp 与响应装配；业务分支一律委托 internal/service。
package grpc

import (
	"context"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PaymentServer 是 payment-svc 的被调实现（PAY10：白名单 [order-svc, gateway]
// 由公共拦截器链承担，本层不重复校验）。
type PaymentServer struct {
	paymentv1.UnimplementedPaymentServiceServer

	svc *service.Service

	// statsAuth 是 GetPaymentStats 入口的 GW6 透传鉴权（GC50），不进公共拦截器链。
	statsAuth *grpcx.StatsAuthenticator
}

// NewPaymentServer 装配被调 handler。statsAuth 经 grpcx.NewStatsAuthenticator 构造
// （G16），nil 属装配错误、在 GetPaymentStats 首行 panic 之前于此处 fail-fast。
func NewPaymentServer(svc *service.Service, statsAuth *grpcx.StatsAuthenticator) *PaymentServer {
	if svc == nil {
		panic("grpc: NewPaymentServer: svc is nil")
	}
	if statsAuth == nil {
		panic("grpc: NewPaymentServer: statsAuth is nil")
	}
	return &PaymentServer{svc: svc, statsAuth: statsAuth}
}

// CreatePayment 创建 / 重开支付单（PAY2 / PAY17）。
func (s *PaymentServer) CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
	in, err := createInputFromRequest(req)
	if err != nil {
		return nil, err
	}
	return s.svc.Create(ctx, in)
}

// ConfirmPay 支付确认（PAY6）。pay_token 只经 proto min_len：格式不符也走服务层
// HMAC 比对判为验签失败（InvalidArgument），不由 protovalidate 抢判。
func (s *PaymentServer) ConfirmPay(ctx context.Context, req *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error) {
	return s.svc.Confirm(ctx, req.GetPaymentNo(), req.GetPayToken())
}

// QueryPayment 幂等查单（含惰性关单写副作用，PAY11）。
// 查询键二选一语义：都不传由 CEL 拦截；同传以 payment_no 为准在服务层落实。
func (s *PaymentServer) QueryPayment(ctx context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
	bizNo, paymentNo := req.BizNo, req.PaymentNo
	// 防御分支（同 createInputFromRequest 的未知枚举防御）：两键皆空时 CEL 已在标准链拦截，
	// 但绕过校验层（直接调用 handler / 拦截器链被裁剪）不得落到 *nil 解引用 panic，
	// 一律按 PAY11 的入参口径返 InvalidArgument。
	if bizNo == nil && paymentNo == nil {
		return nil, status.Error(codes.InvalidArgument, "payment: query key required")
	}
	return s.svc.Query(ctx, bizNo, paymentNo)
}

// ClosePayment 关单（CAS 仅匹配 INIT，PAY12）。
func (s *PaymentServer) ClosePayment(ctx context.Context, req *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
	return s.svc.Close(ctx, req.GetPaymentNo())
}

// Refund 同步退款（PAY7 / PAY19 ①，无退款查单）。amount 为 optional 显式 presence：
// 未传 = 按原单 SUCCESS 金额全额退；传入值仅作一致性比对、不作退款金额来源（PAY7）。
func (s *PaymentServer) Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
	return s.svc.Refund(ctx, service.RefundInput{
		RefundNo:       req.GetRefundNo(),
		BizNo:          req.GetBizNo(),
		IdempotencyKey: req.GetIdempotencyKey(),
		Reason:         req.GetReason(),
		Amount:         req.Amount,
	})
}

// GetPaymentStats Dashboard 聚合（PAY15 / GW6）。方法入口第一行执行
// grpcx.StatsAuthenticator 的 GW6 透传鉴权（GC50），随后才读业务数据。
func (s *PaymentServer) GetPaymentStats(ctx context.Context, req *paymentv1.GetPaymentStatsRequest) (*paymentv1.GetPaymentStatsResponse, error) {
	if _, err := s.statsAuth.Authenticate(ctx); err != nil {
		return nil, err
	}
	return s.svc.PaymentStats(ctx, statsFilterFromRange(req.GetTimeRange()))
}

// createInputFromRequest 把 proto 请求转换为业务入参；未知枚举在 protovalidate 之后的
// 防御分支仍返回 InvalidArgument，不得静默落到 DEPOSIT / ALIPAY。
func createInputFromRequest(req *paymentv1.CreatePaymentRequest) (service.CreateInput, error) {
	paymentType, ok := paymentTypeString(req.GetPaymentType())
	if !ok {
		return service.CreateInput{}, status.Error(codes.InvalidArgument, "payment: unknown payment_type")
	}
	paymentMethod, ok := paymentMethodString(req.GetPaymentMethod())
	if !ok {
		return service.CreateInput{}, status.Error(codes.InvalidArgument, "payment: unknown payment_method")
	}
	return service.CreateInput{
		BizNo:          req.GetBizNo(),
		OrderID:        req.GetOrderId(),
		Amount:         req.GetAmount().GetAmount(),
		CurrencyCode:   req.GetAmount().GetCurrencyCode(),
		PaymentType:    paymentType,
		PaymentMethod:  paymentMethod,
		TimeoutMinutes: req.GetTimeoutMinutes(),
		Seq:            req.GetSeq(),
	}, nil
}

func paymentTypeString(v paymentv1.PaymentType) (string, bool) {
	switch v {
	case paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT:
		return model.PaymentTypeDeposit, true
	case paymentv1.PaymentType_PAYMENT_TYPE_BALANCE:
		return model.PaymentTypeBalance, true
	default:
		return "", false
	}
}

func paymentMethodString(v paymentv1.PaymentMethod) (string, bool) {
	switch v {
	case paymentv1.PaymentMethod_PAYMENT_METHOD_PAYPAL:
		return model.PaymentMethodPaypal, true
	case paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY:
		return model.PaymentMethodAlipay, true
	case paymentv1.PaymentMethod_PAYMENT_METHOD_T_T:
		return model.PaymentMethodTT, true
	default:
		return "", false
	}
}

// statsFilterFromRange 把 TimeRange 机械转换为 StatsFilter（Timestamp → UTC time）。
// 逆序区间判定（PAY15 空区间）是业务语义，归 service 层。
func statsFilterFromRange(tr *commonv1.TimeRange) model.StatsFilter {
	var f model.StatsFilter
	if tr == nil {
		return f
	}
	if tr.StartTime != nil {
		t := tr.StartTime.AsTime().UTC()
		f.Start = &t
	}
	if tr.EndTime != nil {
		t := tr.EndTime.AsTime().UTC()
		f.End = &t
	}
	return f
}
