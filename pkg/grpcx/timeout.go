// Package grpcx 提供 gRPC 拦截器（超时/重试/熔断，洋葱模型）。
package grpcx

import (
	"context"
	"time"

	"google.golang.org/grpc"
)

// TimeoutInterceptor 为 gRPC 一元客户端调用注入默认超时。
func TimeoutInterceptor(defaultTimeout time.Duration) grpc.UnaryClientInterceptor {
	return TimeoutInterceptorWithMethodOverrides(defaultTimeout, nil)
}

// TimeoutInterceptorWithMethodOverrides 在同一客户端链上按完整 RPC 方法名覆盖默认超时。
// 覆盖只改变构造期选择的本链预算；父 context 已有更短 deadline 时仍取两者最小值。
// 空方法名或非正覆盖值属装配错误，构造期 panic；输入 map 会被克隆，调用方后续改写不影响本链。
func TimeoutInterceptorWithMethodOverrides(defaultTimeout time.Duration, overrides map[string]time.Duration) grpc.UnaryClientInterceptor {
	if defaultTimeout <= 0 {
		panic("grpcx: TimeoutInterceptor defaultTimeout must be positive")
	}
	cloned := make(map[string]time.Duration, len(overrides))
	for method, timeout := range overrides {
		if method == "" {
			panic("grpcx: TimeoutInterceptor method override requires a full method name")
		}
		if timeout <= 0 {
			panic("grpcx: TimeoutInterceptor method override requires a positive timeout")
		}
		cloned[method] = timeout
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		timeout := defaultTimeout
		if override, ok := cloned[method]; ok {
			timeout = override
		}
		deadline, ok := ctx.Deadline()
		// 若 ctx 已有 deadline 且短于本方法预算，则保留原值。
		if ok && time.Until(deadline) <= timeout {
			return invoker(ctx, method, req, reply, cc, opts...)
		}

		// 若无 deadline 或原 deadline 长于本方法预算，则缩短为本方法预算。
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
