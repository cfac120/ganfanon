// Package otelx 提供各服务统一的 OTel bootstrap：tracer（OTLP/HTTP exporter）、
// meter（Prometheus reader）与独立 /metrics 服务的启动/关停。各服务 main 不应
// 再手写 provider/exporter 装配——重复样板抄错一处即环境间不一致。
//
// 关机顺序契约：Init* 返回的 shutdown 由 main 侧 defer（先于 logger cleanup
// 执行，LIFO 保证 logger 仍可用）；StartMetricsServer 返回的 stop 由 main 在
// 主服务 graceful 完成后显式调用（metrics 最后停，避免关停窗口丢指标）。
package otelx

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
)

const shutdownTimeout = 5 * time.Second

// InitTracer 创建并注册全局 TracerProvider（OTLP/HTTP exporter，endpoint 经
// OTEL_EXPORTER_OTLP_* 标准 env 下发）。serviceName 写入 resource 的
// service.name——trace 后端按服务区分的必需字段（裸 otlptracehttp.New 不设
// resource 时该值为空）。返回 provider（供 otelgin 等中间件显式注入）与
// shutdown 函数（main 侧 defer，5s 超时）。
func InitTracer(ctx context.Context, serviceName string) (*trace.TracerProvider, func(), error) {
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("otelx: otlptracehttp.New: %w", err)
	}
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", serviceName)))
	if err != nil {
		return nil, nil, fmt.Errorf("otelx: resource.New: %w", err)
	}
	tp := trace.NewTracerProvider(trace.WithBatcher(exp), trace.WithResource(res))
	otel.SetTracerProvider(tp)
	return tp, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := tp.Shutdown(shutdownCtx); err != nil {
			logger.L().Error("otelx: tracerProvider.Shutdown", zap.Error(err))
		}
	}, nil
}

// InitMeter 创建并注册全局 MeterProvider（Prometheus manual reader 桥接
// client_golang 默认 registry——promhttp.Handler() 直接暴露，无需额外注册）。
// 返回 provider 与 shutdown 函数；provider 一般无须保留（全局已注册）。
func InitMeter() (*metric.MeterProvider, func(), error) {
	exp, err := otelprom.New()
	if err != nil {
		return nil, nil, fmt.Errorf("otelx: otelprom.New: %w", err)
	}
	mp := metric.NewMeterProvider(metric.WithReader(exp))
	otel.SetMeterProvider(mp)
	return mp, func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := mp.Shutdown(shutdownCtx); err != nil {
			logger.L().Error("otelx: meterProvider.Shutdown", zap.Error(err))
		}
	}, nil
}

// StartMetricsServer 启动独立 /metrics HTTP 服务（promhttp.Handler + 5s
// ReadHeaderTimeout），返回 stop 函数（5s graceful shutdown）。
// main 侧应在主服务 graceful 完成后显式调用 stop——关停窗口仍保留可观测性。
func StartMetricsServer(addr string) (stop func()) {
	srv := &http.Server{
		Addr:              addr,
		Handler:           promhttp.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		logger.L().Info("metrics server listening", zap.String("addr", addr))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.L().Error("otelx: metrics server", zap.Error(err))
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			logger.L().Error("otelx: metrics server shutdown", zap.Error(err))
		}
	}
}
