package grpc

import (
	"context"
	"net"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
)

// newTestAuth 构造 GW6 透传鉴权器（测试密钥）。
func newTestAuth() *grpcx.StatsAuthenticator {
	return grpcx.NewStatsAuthenticator("payment-svc", testJWTSecret, "", grpcx.StatsViewerRoles()...)
}

// startTestServer 经标准一元链（grpcx.NewServerUnaryInterceptors）与
// pkg/health.RegisterGRPCHealth 启动 bufconn 服务端（业务依赖全 fake），返回直连客户端。
func startTestServer(t *testing.T, statsAuth *grpcx.StatsAuthenticator) *grpc.ClientConn {
	t.Helper()
	if statsAuth == nil {
		statsAuth = newTestAuth()
	}
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		grpcx.NewServerUnaryInterceptors([]string{"order-svc", "gateway"}, validator)...,
	))
	svc := newTestSvc(t, newFakeStore(), newFakeIdem())
	paymentv1.RegisterPaymentServiceServer(srv, NewPaymentServer(svc, statsAuth))
	_, healthCleanup := health.RegisterGRPCHealth(srv)
	t.Cleanup(healthCleanup)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// callerCtx 注入服务间调用方标识（x-caller-service，MDKeyCallerService）。
func callerCtx(ctx context.Context, caller string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, caller)
}

// validCreateRequest 返回满足 protovalidate 全约束的创建请求。
func validCreateRequest() *paymentv1.CreatePaymentRequest {
	return &paymentv1.CreatePaymentRequest{
		BizNo:          "o1-DEPOSIT-1",
		OrderId:        "o1",
		Amount:         &commonv1.Money{Amount: "100.00", CurrencyCode: "USD"},
		PaymentType:    paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
		PaymentMethod:  paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY,
		TimeoutMinutes: 30,
		Seq:            1,
	}
}
