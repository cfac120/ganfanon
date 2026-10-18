package grpcx

import (
	"context"
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var CircuitBreakerState = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "grpc_circuit_breaker_state",
		Help: "Current state of the gRPC circuit breaker (0=inactive, 1=active). States: closed, open, half_open.",
	},
	[]string{"service", "state"},
)

var RetryAttemptsTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "grpc_retry_attempts_total",
		Help: "Total number of gRPC retry attempts made.",
	},
	[]string{"service", "method"},
)

// ServerHandledTotal 为通用指标 `grpc_server_handled_total{method,code}`：
// 服务端按方法与状态码统计的已处理 RPC 数。
var ServerHandledTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "grpc_server_handled_total",
		Help: "Total number of gRPC server-side RPCs handled, partitioned by method and status code.",
	},
	[]string{"method", "code"},
)

// metricsCollectors 是本包注册进默认 Registry 的全部收集器——
// init 注册与 ValidateRegistration 校验共用同一份清单，避免口径漂移。
var metricsCollectors = []prometheus.Collector{CircuitBreakerState, RetryAttemptsTotal, ServerHandledTotal}

func init() {
	for _, c := range metricsCollectors {
		if err := prometheus.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic("grpcx: failed to register metric: " + err.Error())
			}
		}
	}
}

// ValidateRegistration 校验本包指标在默认 Registry 中的注册状态：
// 若同名指标被其他收集器顶替（如链接了注册 grpc_server_handled_total 的
// 生态库），本包计数器自增但采集端不可见。init 注册遇 AlreadyRegisteredError
// 时只能静默跳过（链接顺序不确定、logger 未就绪），服务须在 logger 就绪后
// 调用本函数 fail-fast（ca-svc main.go / user-svc NewServer 已接线）。
// 幂等：重复调用与「测试 Unregister 后回补」均返回 nil。
func ValidateRegistration() error {
	for _, c := range metricsCollectors {
		if err := prometheus.Register(c); err != nil {
			already, ok := err.(prometheus.AlreadyRegisteredError)
			if !ok {
				return fmt.Errorf("grpcx: register metric %s: %w", metricNamesOf(c), err)
			}
			if already.ExistingCollector != c {
				return fmt.Errorf("grpcx: metric %s already registered by a conflicting collector; this package's counters will not be scraped", metricNamesOf(c))
			}
			// 同一收集器重复注册视为正常。
		}
	}
	return nil
}

// metricNamesOf 返回收集器 Describe 出的指标名（仅错误路径调用，各收集器恰 1 个 Desc）。
func metricNamesOf(c prometheus.Collector) string {
	ch := make(chan *prometheus.Desc, 1)
	c.Describe(ch)
	return (<-ch).String()
}

// ServerMetricsInterceptor 返回服务端一元拦截器：handler 返回后按
// FullMethod 与状态码递增 grpc_server_handled_total（通用指标，
// 由本包统一提供，避免各服务装配层手挂导致标签漂移）。
//
// panic-safe：handler panic 时该 RPC 仍会被统计一次（码取 recovery 的默认转换码
// Unknown），然后原样重抛。不记则出现「客户端收到 Unknown、指标里查无此调用」的
// 缺口，与「按 code 统计已处理 RPC」口径不符。重抛必然被 recovery 接住——
// 标准链中 recovery 恒在指标层之外（见 NewServerUnaryInterceptors）。
func ServerMetricsInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				ServerHandledTotal.WithLabelValues(info.FullMethod, codes.Unknown.String()).Inc()
				panic(r)
			}
			ServerHandledTotal.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		}()
		return handler(ctx, req)
	}
}

// ServerMetricsStreamInterceptor 是 ServerMetricsInterceptor 的流式对等层：
// 每个流在 handler 返回后按 FullMethod 与终止状态码计一次（口径同一元，
// 流式以「流」而非「消息」为计数单位）；panic 路径与一元同款，见上。
func ServerMetricsStreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if r := recover(); r != nil {
				ServerHandledTotal.WithLabelValues(info.FullMethod, codes.Unknown.String()).Inc()
				panic(r)
			}
			ServerHandledTotal.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()
		}()
		return handler(srv, ss)
	}
}
