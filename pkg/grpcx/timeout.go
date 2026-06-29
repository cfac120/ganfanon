// Package grpcx 提供 gRPC 拦截器（超时/重试/熔断，洋葱模型）。
package grpcx

import (
	"context"
	"time"

	"google.golang.org/grpc"
)

// TimeoutInterceptor 为 gRPC 一元客户端调用注入默认超时。
func TimeoutInterceptor(defaultTimeout time.Duration) grpc.UnaryClientInterceptor {
	if defaultTimeout <= 0 {
		panic("grpcx: TimeoutInterceptor defaultTimeout must be positive")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		deadline, ok := ctx.Deadline()
		// 若 ctx 已有deadline且短于defaultTimeout,则保留原值
		if ok && time.Until(deadline) <= defaultTimeout {
			return invoker(ctx, method, req, reply, cc, opts...)
		}

		// 若无 deadline 或原 deadline 长于defaultTimeout则缩短为 defaultTimeout。
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
