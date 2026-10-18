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
	// PermissionDenied，Pod 被误判 NotReady。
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

// TestCallerServiceClientInterceptor_InjectsAndOverrides 锁客户端注入拦截器：
// 注入值为拦截器参数；outgoing 已有同名 key 时为覆盖语义（取本拦截器的值，
// 防止链上游透传旧值时被被调方 vals[0] 命中）。
func TestCallerServiceClientInterceptor_InjectsAndOverrides(t *testing.T) {
	interceptor := grpcx.CallerServiceClientInterceptor("user-svc")
	var capturedMD metadata.MD
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		capturedMD, _ = metadata.FromOutgoingContext(ctx)
		return nil
	}

	// 无预置：注入本值。
	require.NoError(t, interceptor(t.Context(), "", nil, nil, nil, invoker))
	assert.Equal(t, []string{"user-svc"},
		capturedMD.Get(grpcx.MDKeyCallerService), "应注入 x-caller-service: user-svc")

	// 预置旧值 + 无关 key：覆盖而非追加（不得出现双值），且无关 key 必须保留。
	ctx := metadata.AppendToOutgoingContext(t.Context(),
		grpcx.MDKeyCallerService, "old-svc", "x-extra", "keep")
	require.NoError(t, interceptor(ctx, "", nil, nil, nil, invoker))
	assert.Equal(t, []string{"user-svc"},
		capturedMD.Get(grpcx.MDKeyCallerService), "同名旧值必须被覆盖，不得双值共存")
	assert.Equal(t, []string{"keep"},
		capturedMD.Get("x-extra"), "覆盖逻辑不得丢弃无关 key")
}

// TestCallerServiceClientInterceptor_EmptyNamePanics 锁空 serviceName 的装配期
// fail-fast：空名注入要到运行期首次调用才被被调方 403 暴露，构造期 panic 更易诊断
// （与 NewCircuitBreaker / RetryInterceptor / TimeoutInterceptor 的守卫风格一致）。
func TestCallerServiceClientInterceptor_EmptyNamePanics(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.CallerServiceClientInterceptor("")
	}, "空 serviceName 必须装配期 panic")
}

// TestServiceAuthStreamInterceptor 锁流式服务端拦截器与一元版同款三态：
// 白名单放行、未知调用方 403、健康检查豁免——「一律经 ServiceAuthInterceptor」
// 对未来流式方法的防线。
func TestServiceAuthStreamInterceptor(t *testing.T) {
	interceptor := grpcx.ServiceAuthStreamInterceptor([]string{"notify-svc", "gateway"})
	info := &grpc.StreamServerInfo{FullMethod: "/ceramic_trade.user.v1.UserService/WatchUsers"}
	called := false
	handler := func(srv any, ss grpc.ServerStream) error {
		called = true
		return nil
	}

	t.Run("白名单放行", func(t *testing.T) {
		called = false
		ss := &fakeServerStream{ctx: metadata.NewIncomingContext(context.Background(),
			metadata.Pairs(grpcx.MDKeyCallerService, "gateway"))}
		require.NoError(t, interceptor(nil, ss, info, handler))
		assert.True(t, called, "放行时 handler 应被调用")
	})

	t.Run("未知调用方 403", func(t *testing.T) {
		called = false
		ss := &fakeServerStream{ctx: context.Background()}
		err := interceptor(nil, ss, info, handler)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.False(t, called, "403 拦截时 handler 不得执行")
	})

	t.Run("健康检查豁免", func(t *testing.T) {
		called = false
		healthInfo := &grpc.StreamServerInfo{FullMethod: "/grpc.health.v1.Health/Watch"}
		ss := &fakeServerStream{ctx: context.Background()}
		require.NoError(t, interceptor(nil, ss, healthInfo, handler), "探针无调用方身份，流式健康方法应豁免")
		assert.True(t, called, "豁免时 handler 应被调用")
	})
}
