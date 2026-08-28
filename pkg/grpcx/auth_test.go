package grpcx_test

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// newAuthInvoker 返回一个记录 handler 是否被调用的 invoker，用于断言拦截器放行/拦截。
func newAuthInvoker(called *bool) grpc.UnaryHandler {
	return func(ctx context.Context, req any) (any, error) {
		*called = true
		return req, nil
	}
}

func TestServiceAuthInterceptor_AllowedCaller(t *testing.T) {
	interceptor := grpcx.ServiceAuthInterceptor([]string{"notify-svc", "gateway"})
	called := false
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(grpcx.MDKeyCallerService, "gateway"))
	_, err := interceptor(ctx, nil,
		&grpc.UnaryServerInfo{FullMethod: "/ceramic_trade.user.v1.UserService/GetUser"},
		newAuthInvoker(&called))
	require.NoError(t, err)
	assert.True(t, called, "白名单调用方应放行")
}

func TestServiceAuthInterceptor_UnknownCallerDenied(t *testing.T) {
	interceptor := grpcx.ServiceAuthInterceptor([]string{"notify-svc", "gateway"})
	called := false
	// 无 metadata（调用方未注入身份）
	_, err := interceptor(context.Background(), nil,
		&grpc.UnaryServerInfo{FullMethod: "/ceramic_trade.user.v1.UserService/GetUser"},
		newAuthInvoker(&called))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.False(t, called, "未知调用方应被拦截，handler 不得执行")
}

func TestServiceAuthInterceptor_HealthCheckExempted(t *testing.T) {
	// 回归防护：K8s 原生 gRPC 探针 / grpc_health_probe 不携带 x-caller-service，
	// Health/Check、Health/Watch 所属方法必须豁免服务间认证，否则探针恒返
	// PermissionDenied，Pod 被误判 NotReady（曾影响 ca-svc/payment-svc 探针链路）。
	interceptor := grpcx.ServiceAuthInterceptor([]string{"notify-svc", "gateway"})
	for _, method := range []string{
		"/grpc.health.v1.Health/Check",
		"/grpc.health.v1.Health/Watch",
	} {
		called := false
		// 故意不注入任何 metadata，模拟探针请求
		_, err := interceptor(context.Background(), nil,
			&grpc.UnaryServerInfo{FullMethod: method},
			newAuthInvoker(&called))
		require.NoError(t, err, "健康检查方法 %s 应豁免认证", method)
		assert.True(t, called, "健康检查方法 %s 应放行", method)
	}
}
