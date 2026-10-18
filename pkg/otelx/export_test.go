// export_test.go 为 Go 惯用的测试桥文件：把 otelx.go 中仅为测试注入而设的接缝
// 变量与一次性守卫复位函数，以导出形式暴露给外部测试文件 otelx_test.go
// （package otelx_test）。本文件仅在 go test 编译期生效，不进入生产构建，
// 不构成包的公共 API。
package otelx

import (
	"context"
	"net"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ResetInitTracerForTest 复位 InitTracer 的一次性守卫：生产进程只在 main 装配
// 一次，测试需在同一进程内多次独立装配不同 provider。
func ResetInitTracerForTest() {
	initTracerOnce = sync.Once{}
	initTracerTP, initTracerStop = nil, nil
}

// ResetInitMeterForTest 复位 InitMeter 的一次性守卫，口径同 ResetInitTracerForTest。
func ResetInitMeterForTest() {
	initMeterOnce = sync.Once{}
	initMeterMP, initMeterStop, initMeterErr = nil, nil, nil
}

// SwapNewTraceExporter 覆写 newTraceExporter 接缝并返回还原函数（配合 defer
// 还原：defer SwapNewTraceExporter(f)() 的实参在 defer 语句处求值，覆写立即
// 生效、还原延迟到用例结束）。
func SwapNewTraceExporter(f func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error)) func() {
	orig := newTraceExporter
	newTraceExporter = f
	return func() { newTraceExporter = orig }
}

// SwapNewMeterExporter 覆写 newMeterExporter 接缝并返回还原函数。
func SwapNewMeterExporter(f func(...otelprom.Option) (*otelprom.Exporter, error)) func() {
	orig := newMeterExporter
	newMeterExporter = f
	return func() { newMeterExporter = orig }
}

// SwapNewResource 覆写 newResource 接缝并返回还原函数。
// 签名随接缝变更：入参是待合并的 attributes（接缝内部负责与 resource.Default() 合并），
// 不再是 resource.New 的 ctx + Option 列表。
func SwapNewResource(f func(...attribute.KeyValue) (*resource.Resource, error)) func() {
	orig := newResource
	newResource = f
	return func() { newResource = orig }
}

// SwapNewMetricsListener 覆写 newMetricsListener 接缝并返回还原函数。
func SwapNewMetricsListener(f func(network, addr string) (net.Listener, error)) func() {
	orig := newMetricsListener
	newMetricsListener = f
	return func() { newMetricsListener = orig }
}
