package grpcx

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// MDKeyCallerService 是 gRPC metadata 中调用方服务身份的 key。
// 调用方通过 CallerServiceClientInterceptor 自动注入，被调方通过 ServiceAuthInterceptor 校验。
const MDKeyCallerService = "x-caller-service"

// healthMethodPrefix 是 gRPC Health Checking Protocol 的方法路径前缀。
// K8s 原生 gRPC 探针与 grpc_health_probe 都不会携带 x-caller-service metadata，
// 健康检查必须豁免服务间认证，否则探针恒返 PermissionDenied，Pod 被误判 NotReady。
const healthMethodPrefix = "/grpc.health.v1.Health/"

// newAllowedSet 构造白名单集合。空串不入集：caller 取不到值时为 ""，
// 空串键缺失保证「无身份」恒被拒绝（fail-closed）。
func newAllowedSet(allowedServices []string) map[string]bool {
	allowed := make(map[string]bool, len(allowedServices))
	for _, s := range allowedServices {
		if s != "" {
			allowed[s] = true
		}
	}
	return allowed
}

// callerFromContext 从 incoming metadata 提取调用方标识（取第一个值）。
func callerFromContext(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(MDKeyCallerService); len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

// ServiceAuthInterceptor 返回一个 gRPC 一元服务端拦截器，校验调用方身份。
//
// 从 gRPC metadata 读取 "x-caller-service"，与 allowedServices 白名单比对。
// 不在白名单内 → codes.PermissionDenied。
//
// 典型用法：**经 [NewServerUnaryInterceptors] 装配点接入，勿手写展开链**——层序
// （recovery → metrics → 本拦截器 → protovalidate）与两条装配期 fail-fast 校验
// （nil validator / 空白名单）均由装配点统一提供（各 gRPC 服务端唯一接线口，
// 服务不得自行展开或裁剪）。手写链漏挂指标层会让 `grpc_server_handled_total`
// 永不增长、漏挂校验层会让 (buf.validate.field) 静默失效。
//
//	validator, err := grpcx.NewValidator()
//	if err != nil {
//		return err // logger 未就绪，不在此 panic（见 NewValidator 注释）
//	}
//	server := grpc.NewServer(
//	    grpc.ChainUnaryInterceptor(
//	        grpcx.NewServerUnaryInterceptors([]string{"order-svc", "user-svc"}, validator)...,
//	    ),
//	)
//
// 本拦截器仅在需要自定义链（如追加自定义中间件）时直接使用，且须自行保证指标层
// 与校验层的存在。
func ServiceAuthInterceptor(allowedServices []string) grpc.UnaryServerInterceptor {
	allowed := newAllowedSet(allowedServices)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// 健康检查豁免：探针无调用方身份，见 healthMethodPrefix 注释。
		if strings.HasPrefix(info.FullMethod, healthMethodPrefix) {
			return handler(ctx, req)
		}
		caller := callerFromContext(ctx)
		if !allowed[caller] {
			return nil, status.Errorf(codes.PermissionDenied, "grpcx: unknown caller %q for method %s", caller, info.FullMethod)
		}
		return handler(ctx, req)
	}
}

// ServiceAuthStreamInterceptor 返回一个 gRPC 流式服务端拦截器，校验逻辑与
// [ServiceAuthInterceptor] 同款（白名单 + 健康检查豁免）。当前 proto 契约全部
// 为一元 RPC，本拦截器为未来流式方法预留防线：服务间 gRPC 调用一律经
// ServiceAuthInterceptor——新增流式方法时若漏挂本拦截器，白名单校验将静默失效。
func ServiceAuthStreamInterceptor(allowedServices []string) grpc.StreamServerInterceptor {
	allowed := newAllowedSet(allowedServices)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if strings.HasPrefix(info.FullMethod, healthMethodPrefix) {
			return handler(srv, ss)
		}
		caller := callerFromContext(ss.Context())
		if !allowed[caller] {
			return status.Errorf(codes.PermissionDenied, "grpcx: unknown caller %q for method %s", caller, info.FullMethod)
		}
		return handler(srv, ss)
	}
}

// CallerServiceClientInterceptor 返回一个 gRPC 一元客户端拦截器，自动向 outgoing metadata
// 注入 "x-caller-service: <serviceName>"。serviceName 为空属装配错误，构造期 fail-fast。
//
// 注入为覆盖语义：先清除 outgoing 中已有的同名 key 再注入，防止链上游透传的旧值
// 与本值共存时被被调方 vals[0] 取到旧值。
//
// 典型用法：**经 [NewClientUnaryInterceptors] 装配点接入，勿单独挂本拦截器**——
// 身份注入只写 metadata、不参与顺序语义，超时 / 重试 / 熔断层须由装配点按既定层序
// 统一提供（单个下游连接的唯一接线口，服务不得再手写展开）。单独挂本拦截器
// 得到的是无超时保护的裸连接。
//
//	conn, err := grpc.Dial(target,
//	    grpc.WithUnaryInterceptor(
//	        grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
//	            CallerService: "user-svc",
//	            Downstream:    "ca-svc",
//	            Timeout:       3 * time.Second,
//	            MaxRetries:    2, // 仅幂等调用才标记 grpcx.WithRetryable(ctx)
//	        })...),
//	    ),
//	)
//
// Breaker 字段为 nil 时跳过熔断层（如弹性策略中标注「不熔断」的证书路径）；
// 需要熔断时传 `grpcx.NewCircuitBreaker(<下游>, 5, 30*time.Second)`，且须为
// **进程级单例**（每下游独立实例），不可按连接构造。
func CallerServiceClientInterceptor(serviceName string) grpc.UnaryClientInterceptor {
	if serviceName == "" {
		panic("grpcx: CallerServiceClientInterceptor serviceName must not be empty")
	}
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		// 覆盖语义：仅当 outgoing 已存在同名 key 时才拷贝并清除。常态无预置值，
		// 而 FromOutgoingContext 本身已做一次全量拷贝——无谓的 md.Copy() 是
		// 每次 RPC 的额外 map 分配。
		if md, ok := metadata.FromOutgoingContext(ctx); ok {
			if _, stale := md[MDKeyCallerService]; stale {
				md = md.Copy()
				delete(md, MDKeyCallerService)
				ctx = metadata.NewOutgoingContext(ctx, md)
			}
		}
		ctx = metadata.AppendToOutgoingContext(ctx, MDKeyCallerService, serviceName)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
