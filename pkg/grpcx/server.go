// Package grpcx 提供 gRPC 服务端与客户端的共享拦截器（认证、指标、熔断、
// 重试、超时、参数校验）与标准链装配点，供各业务服务统一接线。
package grpcx

import (
	"fmt"

	"buf.build/go/protovalidate"
	validateinterceptor "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"google.golang.org/grpc"
)

// NewValidator 构造 protovalidate 校验器（共享构造点）。
// 返回 error 交由调用方在 logger 就绪后 fail-fast（Fatal）：本包其余构造器校验
// 的是**自身入参**（非法即 panic），而 protovalidate.New 的失败来自内部（CEL
// 环境构建），装配层才有 logger 与上下文可打，故不在此 panic。
func NewValidator() (protovalidate.Validator, error) {
	v, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("grpcx: build protovalidate validator: %w", err)
	}
	return v, nil
}

// requireValidAssembly 校验服务端链的装配入参，不合法即 panic（装配期 fail-fast，
// 与包内 NewCircuitBreaker / RetryInterceptor / TimeoutInterceptor /
// CallerServiceClientInterceptor 的取向一致）。两条不变量都不是「可选配置」：
//
//   - validator 为 nil：(buf.validate.field) 契约注解会**全部静默失效**
//     （page_size>100 之类越界值直接穿透到 SQL），比启动即崩更难排查；
//   - allowedCallers 过滤空串后为空：ServiceAuthInterceptor 是 fail-closed 语义
//     （auth.go 的 newAllowedSet 不纳入空串），空名单会把**所有**业务调用拒成
//     PermissionDenied、只留健康检查——服务静默不可用，同样是装配错误。
//
// 本函数不代替调用方构造 validator：懒构造会让「error 交由调用方 Fatal」的设计
// 失效，注入点保持在 NewValidator。
func requireValidAssembly(allowedCallers []string, validator protovalidate.Validator) {
	if validator == nil {
		panic("grpcx: server interceptor chain requires a non-nil protovalidate.Validator (build it with grpcx.NewValidator)")
	}
	if len(newAllowedSet(allowedCallers)) == 0 {
		panic("grpcx: server interceptor chain requires a non-empty allowedCallers whitelist (empty = deny all business calls)")
	}
}

// NewServerUnaryInterceptors 是各 gRPC 服务端标准一元拦截器装配点，按既定
// 顺序返回完整链，供服务展开进 grpc.ChainUnaryInterceptor：
//
//	recovery → ServerMetricsInterceptor → ServiceAuthInterceptor(allowedCallers) → 校验
//
// 顺序理由：
//   - 指标先于认证：被拒（PermissionDenied）请求也要计入 grpc_server_handled_total；
//   - 认证先于校验：未授权请求不消耗校验资源（白名单为第一道闸）；
//   - 校验置于最内层：req 通过白名单后才执行 (buf.validate.field)，越界值在此转
//     InvalidArgument，不再穿透到 DB。
//
// allowedCallers 为被调服务的调用方白名单（拓扑契约，保持代码内声明）；
// validator 必须来自 NewValidator。nil validator / 空白名单会在装配期 panic。
// 健康检查豁免由 ServiceAuthInterceptor 内部处理，本函数无需特判。
func NewServerUnaryInterceptors(allowedCallers []string, validator protovalidate.Validator) []grpc.UnaryServerInterceptor {
	requireValidAssembly(allowedCallers, validator)
	return []grpc.UnaryServerInterceptor{
		recovery.UnaryServerInterceptor(),
		ServerMetricsInterceptor(),
		ServiceAuthInterceptor(allowedCallers),
		validateinterceptor.UnaryServerInterceptor(validator),
	}
}

// NewServerStreamInterceptors 是 NewServerUnaryInterceptors 的**流式对等装配点**，
// 层序与一元完全一致（recovery → 指标 → 白名单 → 校验），供服务展开进
// grpc.ChainStreamInterceptor。
//
// 校验层差异：流式为 per-message，middleware 包装 ServerStream，在 handler 的每次
// RecvMsg 上执行 (buf.validate.field)，违约同样转 InvalidArgument。
//
// 存在的理由：pkg 已提供 ServiceAuthStreamInterceptor，但若没有本装配点，新增流式
// 方法时各服务只能手抄一份流式链（或干脆漏挂），白名单与校验将静默失效——服务间
// gRPC 调用一律经白名单校验，无 unary 例外。
func NewServerStreamInterceptors(allowedCallers []string, validator protovalidate.Validator) []grpc.StreamServerInterceptor {
	requireValidAssembly(allowedCallers, validator)
	return []grpc.StreamServerInterceptor{
		recovery.StreamServerInterceptor(),
		ServerMetricsStreamInterceptor(),
		ServiceAuthStreamInterceptor(allowedCallers),
		validateinterceptor.StreamServerInterceptor(validator),
	}
}
