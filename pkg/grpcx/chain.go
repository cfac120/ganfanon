package grpcx

import (
	"context"

	"google.golang.org/grpc"
)

// ChainUnaryClient 将多个一元客户端拦截器按洋葱模型组合。
// 调用方应确保链中所有拦截器针对同一个下游服务（即 RetryInterceptor、
// CircuitBreaker 等的 service 参数一致），否则日志和指标中的服务标识会不一致。
//
// 构建算法：从右向左 reduce。对 [A, B, C]，先将 C 设为最内层 wrapped，
// 然后逐层向外包裹：B 包裹 (C + invoker) → A 包裹 (B + C + invoker)。
// 执行时 A(外层) → B(中层) → C(内层) → invoker。
// 循环中 outer/inner 用 := 声明，每次迭代创建新变量，保证闭包捕获的
// 是当前迭代值而非循环变量——gRPC 多 goroutine 并发调用场景下安全。
func ChainUnaryClient(interceptors ...grpc.UnaryClientInterceptor) grpc.UnaryClientInterceptor {
	length := len(interceptors)
	if length == 0 {
		return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			return invoker(ctx, method, req, reply, cc, opts...)
		}
	}
	if length == 1 {
		return interceptors[0]
	}

	wrapped := interceptors[length-1]
	for i := length - 2; i >= 0; i-- {
		outer := interceptors[i]
		inner := wrapped

		wrapped = func(ctx context.Context,
			method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
		) error {
			return outer(ctx, method, req, reply, cc, func(subctx context.Context,
				method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
			) error {
				return inner(subctx, method, req, reply, cc, invoker, opts...)
			}, opts...)
		}
	}

	return wrapped
}
