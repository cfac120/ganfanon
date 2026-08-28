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

// ServiceAuthInterceptor 返回一个 gRPC 一元服务端拦截器，校验调用方身份。
//
// 从 gRPC metadata 读取 "x-caller-service"，与 allowedServices 白名单比对。
// 不在白名单内 → codes.PermissionDenied。
//
// 典型用法：
//
//	server := grpc.NewServer(
//	    grpc.ChainUnaryInterceptor(
//	        recovery.UnaryServerInterceptor(),
//	        grpcx.ServiceAuthInterceptor([]string{"user-svc", "contract-svc"}),
//	    ),
//	)
func ServiceAuthInterceptor(allowedServices []string) grpc.UnaryServerInterceptor {
	allowed := make(map[string]bool, len(allowedServices))
	for _, s := range allowedServices {
		if s != "" {
			allowed[s] = true
		}
	}

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// 健康检查豁免：探针无调用方身份，见 healthMethodPrefix 注释。
		if strings.HasPrefix(info.FullMethod, healthMethodPrefix) {
			return handler(ctx, req)
		}
		caller := ""
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			if vals := md.Get(MDKeyCallerService); len(vals) > 0 {
				caller = vals[0]
			}
		}
		if !allowed[caller] {
			return nil, status.Errorf(codes.PermissionDenied, "grpcx: unknown caller %q for method %s", caller, info.FullMethod)
		}
		return handler(ctx, req)
	}
}

// CallerServiceClientInterceptor 返回一个 gRPC 一元客户端拦截器，自动向 outgoing metadata
// 注入 "x-caller-service: <serviceName>"。
//
// 典型用法：
//
//	conn, err := grpc.Dial(target,
//	    grpc.WithUnaryInterceptor(
//	        grpcx.CallerServiceClientInterceptor("user-svc"),
//	    ),
//	)
func CallerServiceClientInterceptor(serviceName string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = metadata.AppendToOutgoingContext(ctx, MDKeyCallerService, serviceName)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
