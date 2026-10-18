// Package otelx 提供各服务统一的 OTel bootstrap：tracer（OTLP/HTTP exporter）、
// meter（Prometheus reader）与独立 /metrics 服务的启动/关停。各服务 main 不应
// 再手写 provider/exporter 装配——重复样板抄错一处即环境间不一致。
//
// 契约：
//   - InitTracer 失败不阻断服务启动：WARN 后降级为 noop tracer
//     provider——span 不 recording、不导出，可观测性不得成为可用性依赖；
//   - 全局传播器固定 W3C TraceContext：otel 默认全局传播器为 noop，
//     不显式设置则 otelgin / otelgrpc 不提取不注入 traceparent，跨服务链路断；
//   - 关机顺序契约：Init* 返回的 shutdown 由 main 侧 defer（先于 logger cleanup
//     执行，LIFO 保证 logger 仍可用）；StartMetricsServer 返回的 stop 由 main 在
//     主服务 graceful 完成后停止（显式调用或 defer 注册于 outbox workerShutdown
//     之前——metrics 最后停，避免关停窗口丢指标）。
package otelx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"
)

const shutdownTimeout = 5 * time.Second

// logWarn / logError / logInfo 是本包唯一的日志出口。
//
// 「失败不阻断服务启动」是本包硬契约——降级路径自己的日志不得成为新的故障源。
// 该不变量由 pkg/logger 在根上保证：L() / LFromContext() 在全局 logger 未初始化 /
// 已 Reset / 已 cleanup 时回退为进程级 zap.NewNop() 兜底实例（恒非 nil、不 panic，
// 日志静默丢弃），装配正确性由 main() 的 MustNew* 保证。故本函数自身不再需要
// recover——历史上它的唯一理由是「L() 未初始化时 panic」，该 panic 源已被 Nop
// 兜底消除，继续保留只是死代码。
//
// 用 LFromContext 而非 L：顺带带上 trace_id（InitMeter / StartMetricsServer 无 ctx
// 参数可透传，退化为 context.Background()，行为与 L() 一致）。
func logWarn(ctx context.Context, msg string, fields ...zap.Field) {
	logger.LFromContext(ctx).Warn(msg, fields...)
}

// logInfo 保 INFO 等级（启动类信息日志不得被降级成 ERROR 而误触发告警）。
func logInfo(ctx context.Context, msg string, fields ...zap.Field) {
	logger.LFromContext(ctx).Info(msg, fields...)
}

func logError(ctx context.Context, msg string, fields ...zap.Field) {
	logger.LFromContext(ctx).Error(msg, fields...)
}

var (
	initTracerOnce sync.Once
	initTracerTP   trace.TracerProvider
	initTracerStop func()
)

// InitTracer 创建并注册全局 TracerProvider（OTLP/HTTP exporter，endpoint 经
// OTEL_EXPORTER_OTLP_* 标准 env 下发）。serviceName 写入 resource 的
// service.name——trace 后端按服务区分的必需字段（裸 otlptracehttp.New 不设
// resource 时该值为空）。返回 provider（供 otelgin 等中间件显式注入）与
// shutdown 函数（main 侧 defer，5s 超时）。
//
// exporter / resource 任一失败不返回错误、不阻断启动——WARN 后降级为
// noop tracer provider（span 不 recording、无 trace_id、不导出）。
// 无论成败均先将全局传播器固定为 W3C TraceContext。
// 幂等：重复调用返回首次装配的 provider 与 shutdown——二次装配会覆盖全局
// provider，而上一个 provider 的 exporter / batcher 无人回收。
func InitTracer(ctx context.Context, serviceName string) (trace.TracerProvider, func()) {
	initTracerOnce.Do(func() {
		initTracerTP, initTracerStop = newTracer(ctx, serviceName)
	})
	return initTracerTP, initTracerStop
}

// newTracer 执行一次真实装配（一次性守卫保证进程内只跑一次）；降级分支负责回收
// 已建资源——拿到 exporter 后走失败路径不得留下未关停的 client。
func newTracer(ctx context.Context, serviceName string) (trace.TracerProvider, func()) {
	// 与 provider 成败无关：降级路径同样需要传播器生效。
	otel.SetTextMapPropagator(propagation.TraceContext{})

	exp, err := newTraceExporter(ctx)
	if err != nil {
		logWarn(ctx, "otelx: OTLP exporter 创建失败，降级为 noop tracer provider（OT1）",
			zap.Error(err))
		return degradeToNoop()
	}
	// resource 口径 = resource.Default() ∪ {service.name}——合并在
	// newResource 内部完成（见其注释：合并而非替换，否则 trace 会丢 telemetry.sdk.*）。
	res, err := newResource(attribute.String("service.name", serviceName))
	if err != nil {
		// exporter 已由 otlptracehttp.New 内部 Start（client stopCh / 传输资源
		// 已建立），降级丢弃前必须 Shutdown，否则残留到进程结束。
		if serr := shutdownExporter(exp); serr != nil {
			logWarn(ctx, "otelx: 降级前关闭 OTLP exporter 失败", zap.Error(serr))
		}
		logWarn(ctx, "otelx: resource 构建失败，降级为 noop tracer provider（OT1）",
			zap.Error(err))
		return degradeToNoop()
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	return tp, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := tp.Shutdown(shutdownCtx); err != nil {
			logError(ctx, "otelx: tracerProvider.Shutdown", zap.Error(err))
		}
	}
}

// shutdownExporter 以 shutdownTimeout 为预算关闭已创建的 OTLP exporter，供降级路径
// 回收资源（降级不阻断启动，但已建资源不得残留到进程结束）。
func shutdownExporter(exp sdktrace.SpanExporter) error {
	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return exp.Shutdown(stopCtx)
}

// degradeToNoop 降级为 noop provider 并同步落到全局注册：otelgrpc 等只读
// otel.GetTracerProvider()、不接返回 provider，仅靠 OTel 默认全局恰为 noop 属
// 实现巧合而非契约保证。
func degradeToNoop() (trace.TracerProvider, func()) {
	noopProvider := noop.NewTracerProvider()
	otel.SetTracerProvider(noopProvider)
	return noopProvider, func() {}
}

// newTraceExporter 为测试注入故障的接缝：otlptracehttp.New 对非法 env 自行回退
// 默认值、几乎不失败，降级路径只能靠注入验证。返回接口类型以便注入桩 exporter，
// 断言降级时被 Shutdown（资源回收）且成功路径不触碰真实网络。
var newTraceExporter = func(ctx context.Context, opts ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
	return otlptracehttp.New(ctx, opts...)
}

// newMeterExporter 为测试注入故障的接缝（与 newTraceExporter 同款）：otelprom.New
// 对默认注册表几乎不失败，InitMeter 的错误路径只能靠注入验证。
var newMeterExporter = otelprom.New

// newResource 为测试注入故障的接缝（与上两者同款）：它在 resource.Default() 的
// 基础上合并调用方给定的 attributes，构造最终 resource。
//
// resource 口径 = `Default ∪ {service.name}`。**合并而非替换**——若写成
// resource.New(ctx, resource.WithAttributes(...))，SDK 默认属性会被**整体替换**掉，
// 每条 trace 丢失 telemetry.sdk.language / name / version（trace 后端据此识别 SDK
// 与版本）。Default 里的 `unknown_service:<binary>` 占位 service.name 由本服务真值让位。
//
// 走 Merge 而非把 *Resource 当 Option 传（*Resource 不实现 Option）；两侧 schema URL
// 均为空故 Merge 不会因冲突失败，返回 error 时按降级契约不阻断启动。
var newResource = func(attrs ...attribute.KeyValue) (*resource.Resource, error) {
	return resource.Merge(resource.Default(), resource.NewSchemaless(attrs...))
}

// InitMeter 创建并注册全局 MeterProvider（Prometheus manual reader 桥接
// client_golang 默认 registry——promhttp.Handler() 直接暴露，无需额外注册）。
// 返回 provider 与 shutdown 函数；provider 一般无须保留（全局已注册）。
// 幂等守卫与 InitTracer 同理：二次装配会覆盖全局 provider，而上一个的
// reader / exporter 无人回收。
func InitMeter() (*metric.MeterProvider, func(), error) {
	initMeterOnce.Do(func() {
		exp, err := newMeterExporter()
		if err != nil {
			initMeterErr = fmt.Errorf("otelx: otelprom.New: %w", err)
			return
		}
		mp := metric.NewMeterProvider(metric.WithReader(exp))
		otel.SetMeterProvider(mp)
		initMeterMP, initMeterStop = mp, func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			if err := mp.Shutdown(shutdownCtx); err != nil {
				// InitMeter 无 ctx 参数，退化为 Background——
				// 与 L() 的取全局 logger 行为一致，仅无 trace_id。
				logError(context.Background(), "otelx: meterProvider.Shutdown", zap.Error(err))
			}
		}
	})
	if initMeterErr != nil {
		return nil, nil, initMeterErr
	}
	return initMeterMP, initMeterStop, nil
}

var (
	initMeterOnce sync.Once
	initMeterMP   *metric.MeterProvider
	initMeterStop func()
	initMeterErr  error
)

// StartMetricsServer 启动独立 /metrics HTTP 服务（promhttp.Handler + 5s
// ReadHeaderTimeout），返回 stop 函数（5s graceful shutdown）。
// 监听同步建立：端口被占等绑定失败立即返回 error，调用方 fail-fast——
// 不得静默丢指标后照常就绪。main 侧应在主服务 graceful 完成后显式调用 stop
// （可重复调用）——关停窗口仍保留可观测性。
func StartMetricsServer(addr string) (func(), error) {
	if err := validateListenAddr(addr); err != nil {
		return nil, err
	}
	ln, err := newMetricsListener("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("otelx: metrics listen %s: %w", addr, err)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           promhttp.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	// done 在 Serve 返回后关闭：stop 等到 goroutine 收干才返回——否则其内
	// logError 可能在 main 侧 logger cleanup 之后触发，违背包注释的
	// 关停顺序契约（logger 最后），且「stop 返回即完全停止」无法断言。
	done := make(chan struct{})
	go func() {
		defer close(done)
		// StartMetricsServer 无 ctx 参数，退化为 Background。
		// 该 goroutine 内的 panic 无人 recover——日志调用必须自身不 panic，
		// 该不变量由 pkg/logger 的 Nop 兜底保证（见 logWarn 注释）。
		logInfo(context.Background(), "metrics server listening", zap.String("addr", addr))
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logError(context.Background(), "otelx: metrics server", zap.Error(err))
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			logError(context.Background(), "otelx: metrics server shutdown", zap.Error(err))
		}
		<-done
	}, nil
}

// newMetricsListener 为测试注入 listener 的接缝（与 newTraceExporter 等同款）：
// Serve 的非 ErrServerClosed 错误分支只有注入 Accept 失败的 listener 才可达。
var newMetricsListener = net.Listen

// validateListenAddr 在 bind 前拒绝空地址与端口 0：net.Listen("tcp", "") 与
// ":0" 均会成功绑定 [::]:随机端口，服务照常就绪而 Prometheus 抓固定端口全失败
// ——正是本包禁止的「静默丢指标后照常 ready」，须 fail-fast 而非静默绑定。
func validateListenAddr(addr string) error {
	if addr == "" {
		return errors.New("otelx: metrics addr 为空（拒绝绑定随机端口）")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("otelx: metrics addr %s 非法: %w", addr, err)
	}
	if port == "0" {
		return fmt.Errorf("otelx: metrics addr %s 端口为 0（随机端口导致抓取目标丢失）", addr)
	}
	return nil
}
