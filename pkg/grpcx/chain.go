package grpcx

import (
	"context"
	"time"

	"google.golang.org/grpc"
)

// ChainUnaryClient 将多个一元客户端拦截器按洋葱模型组合。
// 调用方应确保链中所有拦截器针对同一个下游服务（即 RetryInterceptor、
// CircuitBreaker 等的 service 参数一致），否则日志和指标中的服务标识会不一致。
//
// 构建算法：从右向左 reduce。对 [A, B, C]，先将 C 设为最内层 wrapped，
// 然后逐层向外包裹：B 包裹 (C + invoker) → A 包裹 (B + C + invoker)。
// 执行时 A(外层) → B(中层) → C(内层) → invoker。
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
	// 闭包直接捕获 i：Go 1.22 起 for 循环变量已是**每迭代独立作用域**，语言本身保证
	// 捕获到的是当前迭代值，故不需要 outer := interceptors[i] 这样的手工副本。
	//
	// 但 inner := wrapped **必须保留**——它快照的是本轮赋值*前*的 wrapped：wrapped
	// 在循环末尾被整体重绑定到新闭包，若闭包体内直接引用变量 wrapped，该引用会解析
	// 到闭包自身，包装退化成无限递归（实测栈溢出）。与循环变量捕获无关。
	for i := length - 2; i >= 0; i-- {
		inner := wrapped

		wrapped = func(ctx context.Context,
			method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
		) error {
			return interceptors[i](ctx, method, req, reply, cc, func(subctx context.Context,
				method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
			) error {
				return inner(subctx, method, req, reply, cc, invoker, opts...)
			}, opts...)
		}
	}

	return wrapped
}

// ClientChainOpt 描述**单个下游连接**的客户端标准链参数。
// 用结构体而非位置参数：CallerService 与 Downstream 同为 string，位置传参写反会
// 让 x-caller-service 与指标标签双双错位且无编译期报错。
type ClientChainOpt struct {
	// CallerService 本服务身份，注入 x-caller-service，必填。
	CallerService string
	// Downstream 下游服务名，作 grpc_retry_attempts_total / grpc_circuit_breaker_state
	// 的 service 标签取值，必填。
	Downstream string
	// Timeout 单次调用默认超时（一般 3s，支付/签章 5s），必填且 > 0。
	Timeout time.Duration
	// MethodTimeouts 按完整 RPC 方法名覆盖 Timeout；nil 表示全方法使用默认值。
	// 用于同一物理连接上的 payment CreatePayment/ConfirmPay=5s、其余方法=3s。
	MethodTimeouts map[string]time.Duration
	// MaxRetries 重试次数（项目口径最多 2）；0 表示该下游不挂重试层。
	MaxRetries int
	// Breaker 该下游的独立熔断器实例；nil 表示该下游不启用熔断。
	Breaker *CircuitBreaker
}

// NewClientUnaryInterceptors 是各 gRPC 客户端的标准一元拦截器装配点，按既定
// 顺序返回完整链，供服务展开进 grpc.ChainUnaryInterceptor（或交给
// [ChainUnaryClient] 组合）：
//
//	CallerServiceClientInterceptor → Timeout → Retry → CircuitBreaker → invoker
//
// CallerService 只注入 metadata、不参与顺序语义（排在 Timeout 内外等价），
// 置于最外与既有装配一致。
//
// 可选层：MaxRetries=0 跳过重试层、Breaker=nil 跳过熔断层——两者都不放宽语义
// （RetryInterceptor 仅对 grpcx.WithRetryable(ctx) 标记的调用生效）。
// 非法 opt（缺身份 / 缺下游 / 超时非正 / 重试为负）属装配错误，构造期 panic。
func NewClientUnaryInterceptors(opt ClientChainOpt) []grpc.UnaryClientInterceptor {
	if opt.CallerService == "" {
		panic("grpcx: NewClientUnaryInterceptors requires a non-empty CallerService")
	}
	if opt.Downstream == "" {
		panic("grpcx: NewClientUnaryInterceptors requires a non-empty Downstream")
	}
	if opt.Timeout <= 0 {
		panic("grpcx: NewClientUnaryInterceptors requires a positive Timeout")
	}
	if opt.MaxRetries < 0 {
		panic("grpcx: NewClientUnaryInterceptors requires a non-negative MaxRetries")
	}

	ics := []grpc.UnaryClientInterceptor{
		CallerServiceClientInterceptor(opt.CallerService),
		TimeoutInterceptorWithMethodOverrides(opt.Timeout, opt.MethodTimeouts),
	}
	if opt.MaxRetries > 0 {
		ics = append(ics, RetryInterceptor(opt.Downstream, opt.MaxRetries))
	}
	if opt.Breaker != nil {
		ics = append(ics, CircuitBreakerInterceptor(opt.Breaker))
	}
	return ics
}
