package grpcx_test

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// runUnaryChain 依次把 req 过完整条一元拦截器链，末端调用 handler。
// 用于在不启真实 gRPC server 的前提下断言链内拦截器的顺序与短路行为。
func runUnaryChain(ctx context.Context, ics []grpc.UnaryServerInterceptor,
	info *grpc.UnaryServerInfo, req any, handler grpc.UnaryHandler,
) (any, error) {
	var step func(i int, ctx context.Context, req any) (any, error)
	step = func(i int, ctx context.Context, req any) (any, error) {
		if i == len(ics) {
			return handler(ctx, req)
		}
		return ics[i](ctx, req, info, func(c context.Context, r any) (any, error) {
			return step(i+1, c, r)
		})
	}
	return step(0, ctx, req)
}

// runStreamChain 是 runUnaryChain 的流式对等：依次把 srv/ss 过完整条流式链，
// 末端调用 handler。用于断言流式链内的顺序与短路行为。
func runStreamChain(ics []grpc.StreamServerInterceptor, info *grpc.StreamServerInfo,
	ss grpc.ServerStream, handler grpc.StreamHandler,
) error {
	var step func(i int, s grpc.ServerStream) error
	step = func(i int, s grpc.ServerStream) error {
		if i == len(ics) {
			return handler(nil, s)
		}
		return ics[i](nil, s, info, func(_ any, sub grpc.ServerStream) error {
			return step(i+1, sub)
		})
	}
	return step(0, ss)
}

// fakeServerStream（Context / RecvMsg 测试替身）见 testhelpers_test.go。

func TestNewValidator(t *testing.T) {
	v, err := grpcx.NewValidator()
	require.NoError(t, err)
	require.NotNil(t, v, "NewValidator 应返回可用校验器")
}

// TestServerAssemblyGuards 锁装配期两条不变量（nil 校验器 / 空白名单）：
// 都是「挂了链但静默失效」的装配错误，必须构造期 fail-fast。
func TestServerAssemblyGuards(t *testing.T) {
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	t.Run("一元_nil校验器 panic", func(t *testing.T) {
		require.Panics(t, func() {
			grpcx.NewServerUnaryInterceptors([]string{"gateway"}, nil)
		}, "nil validator 必须构造期 fail-fast")
	})

	t.Run("流式_nil校验器 panic", func(t *testing.T) {
		require.Panics(t, func() {
			grpcx.NewServerStreamInterceptors([]string{"gateway"}, nil)
		}, "nil validator 必须构造期 fail-fast")
	})

	// 空白名单 = fail-closed 全拒（只留健康检查），服务静默不可用；
	// nil / 空切片 / 仅含空串三种写法语义相同（newAllowedSet 不纳入空串），须一并拦截。
	for name, callers := range map[string][]string{
		"nil": nil,
		"空切片": {},
		"仅空串": {""},
		"双空串": {"", ""},
	} {
		t.Run("一元_空白名单_panic_"+name, func(t *testing.T) {
			require.Panics(t, func() {
				grpcx.NewServerUnaryInterceptors(callers, validator)
			})
		})
		t.Run("流式_空白名单_panic_"+name, func(t *testing.T) {
			require.Panics(t, func() {
				grpcx.NewServerStreamInterceptors(callers, validator)
			})
		})
	}

	t.Run("有效白名单不 panic", func(t *testing.T) {
		require.NotPanics(t, func() {
			grpcx.NewServerUnaryInterceptors([]string{"gateway"}, validator)
		})
		require.NotPanics(t, func() {
			grpcx.NewServerStreamInterceptors([]string{"gateway"}, validator)
		})
	})
}

// TestNewServerUnaryInterceptors_OrderAndBehavior 断言标准链的行为契约：
// recovery → metrics → auth → validate 的顺序与短路——
//   - 未授权调用方：auth 先于 validate 短路 → PermissionDenied（handler 不被调）；
//   - 授权 + 越界 req：validate 触发 → InvalidArgument（不穿透到 handler / DB）；
//   - 授权 + 合法 req：全链放行，handler 被调。
func TestNewServerUnaryInterceptors_OrderAndBehavior(t *testing.T) {
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	ics := grpcx.NewServerUnaryInterceptors([]string{"gateway"}, validator)
	require.Len(t, ics, 4, "标准链应含 4 个拦截器（recovery/metrics/auth/validate）")
	for i, ic := range ics {
		require.NotNil(t, ic, "interceptor[%d] 不得为 nil", i)
	}

	info := &grpc.UnaryServerInfo{FullMethod: "/ceramic_trade.product.v1.ProductService/ListProducts"}
	// page_size=101 违反 common.Pagination 的 lte:100。
	invalidReq := &commonv1.Pagination{Page: 1, PageSize: 101}
	validReq := &commonv1.Pagination{Page: 1, PageSize: 20}

	allowedCtx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(grpcx.MDKeyCallerService, "gateway"))
	deniedCtx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(grpcx.MDKeyCallerService, "mallory"))

	t.Run("未授权调用方先被 auth 拦截", func(t *testing.T) {
		called := false
		_, err := runUnaryChain(deniedCtx, ics, info, invalidReq,
			func(ctx context.Context, req any) (any, error) { called = true; return req, nil })
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err),
			"auth 须先于 validate，非法调用方直接 PermissionDenied")
		assert.False(t, called, "被拒请求不得进入 handler")
	})

	t.Run("授权 + 越界值由 validate 转 InvalidArgument", func(t *testing.T) {
		called := false
		_, err := runUnaryChain(allowedCtx, ics, info, invalidReq,
			func(ctx context.Context, req any) (any, error) { called = true; return req, nil })
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err),
			"page_size>100 应在服务端入口被 protovalidate 拦下")
		assert.False(t, called, "校验失败不得进入 handler（否则越界值穿透到 DB）")
	})

	t.Run("授权 + 合法请求全链放行", func(t *testing.T) {
		called := false
		_, err := runUnaryChain(allowedCtx, ics, info, validReq,
			func(ctx context.Context, req any) (any, error) { called = true; return req, nil })
		require.NoError(t, err)
		assert.True(t, called, "合法请求应抵达 handler")
	})
}

// TestNewServerStreamInterceptors_OrderAndBehavior 断言流式链的行为契约与一元
// 同款：recovery → metrics → auth → validate 的顺序与短路——
//   - 未授权调用方：auth 先于 validate → PermissionDenied（handler 不被调）；
//   - 授权 + 越界 RecvMsg：validate 包装 ServerStream，违约 → InvalidArgument；
//   - 授权 + 合法 RecvMsg：全链放行。
func TestNewServerStreamInterceptors_OrderAndBehavior(t *testing.T) {
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	ics := grpcx.NewServerStreamInterceptors([]string{"gateway"}, validator)
	require.Len(t, ics, 4, "流式标准链应含 4 个拦截器（recovery/metrics/auth/validate）")
	for i, ic := range ics {
		require.NotNil(t, ic, "interceptor[%d] 不得为 nil", i)
	}

	info := &grpc.StreamServerInfo{FullMethod: "/ceramic_trade.product.v1.ProductService/StreamProducts"}
	// 末端 handler 主动收一条消息，流式校验在 RecvMsg 上执行。
	handler := func(_ any, stream grpc.ServerStream) error {
		var p commonv1.Pagination
		return stream.RecvMsg(&p)
	}

	allowedCtx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(grpcx.MDKeyCallerService, "gateway"))
	deniedCtx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(grpcx.MDKeyCallerService, "mallory"))

	t.Run("未授权调用方先被 auth 拦截", func(t *testing.T) {
		called := false
		ss := &fakeServerStream{ctx: deniedCtx, pageSize: 20}
		err := runStreamChain(ics, info, ss, func(_ any, _ grpc.ServerStream) error {
			called = true
			return nil
		})
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err),
			"auth 须先于 validate，非法调用方直接 PermissionDenied")
		assert.False(t, called, "被拒流不得进入 handler")
	})

	t.Run("授权 + 越界 RecvMsg 由 validate 转 InvalidArgument", func(t *testing.T) {
		ss := &fakeServerStream{ctx: allowedCtx, pageSize: 101}
		err := runStreamChain(ics, info, ss, handler)
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err),
			"page_size>100 应在流式 RecvMsg 上被 protovalidate 拦下")
	})

	t.Run("授权 + 合法 RecvMsg 全链放行", func(t *testing.T) {
		ss := &fakeServerStream{ctx: allowedCtx, pageSize: 20}
		require.NoError(t, runStreamChain(ics, info, ss, handler))
	})
}
