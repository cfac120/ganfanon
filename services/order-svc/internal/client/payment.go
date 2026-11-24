package client

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// paymentChainOpt §一弹性表 payment-svc 行（G14）：Timeout 3s、MaxRetries 2、
// 不设熔断（下单必经）；MethodTimeouts 仅 CreatePayment / ConfirmPay 覆盖 5s
// （map key 用生成常量，不得手写方法串）。
func paymentChainOpt() grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "order-svc",
		Downstream:    "payment-svc",
		Timeout:       3 * time.Second,
		MethodTimeouts: map[string]time.Duration{
			paymentv1.PaymentService_CreatePayment_FullMethodName: 5 * time.Second,
			paymentv1.PaymentService_ConfirmPay_FullMethodName:    5 * time.Second,
		},
		MaxRetries: 2,
	}
}

// NewPaymentConn 创建到 payment-svc 的独立物理连接（组件⑨装配，四条之一）。
func NewPaymentConn(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(paymentChainOpt())...),
	}
	conn, err := grpc.NewClient(addr, append(defaults, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("payment client: dial: %w", err)
	}
	return conn, nil
}

// PaymentClient payment-svc 五方法窄端口（CR4 / OR4 / OR7 / FF9）。
// 参数 / 响应使用 proto 契约类型；service 不依赖 *grpc.ClientConn。
type PaymentClient struct {
	client paymentv1.PaymentServiceClient
}

// NewPaymentClient 由连接构造生产客户端。
func NewPaymentClient(conn *grpc.ClientConn) *PaymentClient {
	return newPaymentClient(paymentv1.NewPaymentServiceClient(conn))
}

// newPaymentClient 窄构造点（供测试注入假客户端）。
func newPaymentClient(c paymentv1.PaymentServiceClient) *PaymentClient {
	return &PaymentClient{client: c}
}

// CreatePayment 创建支付单（非幂等写，永不盲重试；结果未知走 QueryPayment 裁决）。
func (c *PaymentClient) CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*paymentv1.CreatePaymentResponse, error) {
		return c.client.CreatePayment(ctx, req)
	})
}

// ConfirmPay 支付确认（非幂等写，永不盲重试；pay_token 原样透传）。
func (c *PaymentClient) ConfirmPay(ctx context.Context, req *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*paymentv1.ConfirmPayResponse, error) {
		return c.client.ConfirmPay(ctx, req)
	})
}

// Refund 退款（非幂等写，永不盲重试；确定性 refund_no 由 service 组装）。
func (c *PaymentClient) Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*paymentv1.RefundResponse, error) {
		return c.client.Refund(ctx, req)
	})
}

// ClosePayment 关单（CAS 非幂等写，永不盲重试；冲突 / 结果未知先 QueryPayment 回读）。
func (c *PaymentClient) ClosePayment(ctx context.Context, req *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*paymentv1.ClosePaymentResponse, error) {
		return c.client.ClosePayment(ctx, req)
	})
}

// QueryPayment 幂等查单（含惰性关单副作用；可重试 2 次——超时后唯一裁决通道）。
func (c *PaymentClient) QueryPayment(ctx context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*paymentv1.QueryPaymentResponse, error) {
		return c.client.QueryPayment(ctx, req)
	})
}
