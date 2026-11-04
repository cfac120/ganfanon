// otelx_test.go 为外部测试文件（package otelx_test）：只经导出 API 与
// export_test.go 暴露的测试桥调用被测包，从外部视角验证契约。
package otelx_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/otelx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// errInjected 为 newTraceExporter 接缝注入的固定故障。
var errInjected = errors.New("otelx-test: injected exporter failure")

// stubExporter 替代真实 OTLP exporter：成功路径用例不触碰网络——真实 exporter 在
// Shutdown 时会重试导出（实测拖满 5s 关停预算），且结果依赖本机是否有 collector。
type stubExporter struct {
	shutdowns int
	exported  int
}

func (s *stubExporter) ExportSpans(_ context.Context, _ []sdktrace.ReadOnlySpan) error {
	s.exported++
	return nil
}

func (s *stubExporter) Shutdown(_ context.Context) error {
	s.shutdowns++
	return nil
}

// TestMain 初始化 logger（otelx 经 logger.L() 落日志，未初始化会 panic）。
// 清理必须显式在 os.Exit 前执行：Exit 不跑 defer，挂在 defer 上的 cleanup /
// RemoveAll 等于没写（实测 /tmp 残留十余个 otelx-test-* 目录）。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "otelx-test-*")
	if err != nil {
		panic(err)
	}
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir))
	if err != nil {
		panic(err)
	}
	code := m.Run()
	cleanup()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// newTracerTestEnv 复位 InitTracer 的一次性守卫（生产只装配一次，测试需多次独立
// 装配），并在用例结束时复位全局 TracerProvider，避免用例间互相污染。
func newTracerTestEnv(t *testing.T) {
	t.Helper()
	otelx.ResetInitTracerForTest()
	t.Cleanup(func() {
		otelx.ResetInitTracerForTest()
		otel.SetTracerProvider(noop.NewTracerProvider())
	})
}

// TestInitTracer_DegradesOnExporterFailure 验证 exporter 创建失败不得阻断启动——
// 返回可用（非 recording）provider 与可安全调用的 shutdown。
func TestInitTracer_DegradesOnExporterFailure(t *testing.T) {
	newTracerTestEnv(t)
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return nil, errInjected
	})()

	tp, shutdown := otelx.InitTracer(context.Background(), "otelx-degrade")
	if tp == nil {
		t.Fatal("降级路径必须返回可用 provider，不得返回 nil")
	}
	defer shutdown()
	// 降级必须同步落到全局——otelgrpc 等只读全局 provider，不接返回值。
	if otel.GetTracerProvider() != noop.NewTracerProvider() {
		t.Error("exporter 失败时全局 TracerProvider 须同步注册为 noop（降级对读全局的调用方生效）")
	}

	tr := tp.Tracer("otelx-degrade")
	_, span := tr.Start(context.Background(), "op")
	if span.IsRecording() {
		t.Error("降级 provider 不应产生 recording span（无 processor，不导出）")
	}
	span.End()
}

// TestInitTracer_ResourceFailureDegrades 验证 resource 构建失败同样降级
// noop 并同步注册全局——与 exporter 失败分支同款口径；且已创建的 exporter 必须
// 被 Shutdown（不得留下已 Start 的 client）。注入的 err 语义与真实 resource.New
// 一致（err 非 nil 时仍返回非 nil 资源），WithResource(nil) 属 SDK 不支持的入参，
// 不得出现在调用路径上。
func TestInitTracer_ResourceFailureDegrades(t *testing.T) {
	newTracerTestEnv(t)
	stub := &stubExporter{}
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return stub, nil
	})()
	defer otelx.SwapNewResource(func(_ ...attribute.KeyValue) (*resource.Resource, error) {
		return &resource.Resource{}, errInjected
	})()

	tp, shutdown := otelx.InitTracer(context.Background(), "otelx-res-degrade")
	if tp == nil {
		t.Fatal("resource 失败降级路径必须返回可用 provider，不得返回 nil")
	}
	defer shutdown()
	if otel.GetTracerProvider() != noop.NewTracerProvider() {
		t.Error("resource 失败时全局 TracerProvider 须同步注册为 noop")
	}
	if stub.shutdowns != 1 {
		t.Errorf("降级前须 Shutdown 已创建的 exporter，got %d 次", stub.shutdowns)
	}
}

// TestInitTracer_Idempotent 幂等守卫：重复调用返回同一 provider 且不重复装配
// （二次装配会覆盖全局 provider 并使上一个 exporter / batcher 无人回收）。
func TestInitTracer_Idempotent(t *testing.T) {
	newTracerTestEnv(t)
	stub := &stubExporter{}
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return stub, nil
	})()

	tp1, shutdown1 := otelx.InitTracer(context.Background(), "otelx-once")
	tp2, shutdown2 := otelx.InitTracer(context.Background(), "otelx-twice")
	if tp1 != tp2 {
		t.Error("重复调用 InitTracer 必须返回同一 provider（幂等，不重复装配）")
	}
	if fmt.Sprintf("%p", shutdown1) != fmt.Sprintf("%p", shutdown2) {
		t.Error("重复调用 InitTracer 必须返回同一 shutdown")
	}
	defer shutdown1()
}

// TestInitTracer_Concurrent 并发守护：once 守卫的幂等只在 main 单点
// 装配时被动验证过，多 goroutine 并发调用下必须返回同一 provider 且 race 干净
// （一旦退化成无守卫的包级读写，-race 即报）。
func TestInitTracer_Concurrent(t *testing.T) {
	newTracerTestEnv(t)
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return &stubExporter{}, nil
	})()

	const goroutines = 8
	var wg sync.WaitGroup
	tps := make([]trace.TracerProvider, goroutines)
	for i := range goroutines {
		wg.Go(func() {
			tps[i], _ = otelx.InitTracer(context.Background(), "otelx-concurrent")
		})
	}
	wg.Wait()
	// shutdown 只在并发窗口结束后调一次：并发关停与并发装配混在一起会把
	// 「同一 provider」断言与 SDK 关停行为耦连，race 报告也不再指向守卫本身。
	_, shutdown := otelx.InitTracer(context.Background(), "otelx-concurrent")
	defer shutdown()
	for i, tp := range tps {
		if tp != tps[0] {
			t.Fatalf("第 %d 个 goroutine 拿到不同 provider（并发重复装配）", i)
		}
	}
}

// TestInitTracer_SetsW3CPropagator 验证全局传播器固定 W3C TraceContext——
// otel 默认全局传播器为 noop，不显式设置则 otelgin / otelgrpc 不提取不注入。
func TestInitTracer_SetsW3CPropagator(t *testing.T) {
	newTracerTestEnv(t)
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return &stubExporter{}, nil
	})()

	tp, shutdown := otelx.InitTracer(context.Background(), "otelx-prop")
	defer shutdown()
	_ = tp

	carrier := propagation.MapCarrier{
		"traceparent": "00-0102030405060708090a0b0c0d0e0f10-0102030405060708-01",
	}
	ctx := otel.GetTextMapPropagator().Extract(context.Background(), carrier)
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasTraceID() || sc.TraceID().String() != "0102030405060708090a0b0c0d0e0f10" {
		t.Fatalf("全局传播器应能提取 W3C traceparent，got %v", sc)
	}
	out := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, out)
	if out.Get("traceparent") == "" {
		t.Error("全局传播器应注入 traceparent header")
	}
}

// newMeterTestEnv 复位 InitMeter 的一次性守卫并前后还原全局 MeterProvider：
// 用例装配出的 provider 会被 shutdown，留在全局即成已关停的脏状态，后续任何
// 经全局 provider 出指标的用例都会静默拿到它（顺序脆弱点）。
func newMeterTestEnv(t *testing.T) {
	t.Helper()
	origMP := otel.GetMeterProvider()
	otelx.ResetInitMeterForTest()
	t.Cleanup(func() {
		otelx.ResetInitMeterForTest()
		otel.SetMeterProvider(origMP)
	})
}

// TestStartMetricsServer_ListenError 验证端口被占必须同步返回 error（fail-fast），
// stop 为 nil——不得静默丢指标后照常 ready。
func TestStartMetricsServer_ListenError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port

	stop, err := otelx.StartMetricsServer(fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		if stop != nil {
			stop()
		}
		t.Fatal("端口被占时 StartMetricsServer 必须返回 error")
	}
	if stop != nil {
		t.Error("失败路径不得返回非 nil stop")
	}
}

// TestStartMetricsServer_RejectsEphemeralAddr 边界：空地址 / 端口 0 会被
// net.Listen 静默绑定为 [::]:随机端口（服务照常 ready 而抓取目标丢失），须在
// bind 前 fail-fast。
func TestStartMetricsServer_RejectsEphemeralAddr(t *testing.T) {
	cases := []struct {
		name string
		addr string
	}{
		{name: "空地址", addr: ""},
		{name: "端口 0", addr: ":0"},
		{name: "回环端口 0", addr: "127.0.0.1:0"},
		{name: "缺端口", addr: "127.0.0.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stop, err := otelx.StartMetricsServer(tc.addr)
			if err == nil {
				if stop != nil {
					stop()
				}
				t.Fatalf("addr %q 必须被拒绝（随机端口 = 静默丢指标）", tc.addr)
			}
			if stop != nil {
				t.Error("失败路径不得返回非 nil stop")
			}
		})
	}
}

// TestStartMetricsServer_ServesAndStops 验证同步 bind 成功后可服务（实际 GET
// /metrics 断言 200 与非空 body），stop 可安全关停且重复调用不得 panic
// （main 侧防御性重复调用场景）。
func TestStartMetricsServer_ServesAndStops(t *testing.T) {
	// 取空闲端口后释放再由 StartMetricsServer 自行 bind（接口只收 addr 字符串）：
	// 窗口期可能被抢占，重试若干次而非直接失败，消除 flaky。
	var (
		stop func()
		err  error
		addr string
	)
	for range 5 {
		ln, lerr := net.Listen("tcp", "127.0.0.1:0")
		if lerr != nil {
			continue
		}
		addr = ln.Addr().String()
		_ = ln.Close()

		stop, err = otelx.StartMetricsServer(addr)
		if err == nil {
			break
		}
	}
	if stop == nil || err != nil {
		t.Fatalf("StartMetricsServer(%q) 重试后仍失败: %v", addr, err)
	}

	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /metrics status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "go_") {
		t.Error("GET /metrics body 应包含 go_* 运行时指标（默认注册表）")
	}

	stop()
	stop()
}

// TestInitMeter_SuccessAndShutdown 验证 meter 装配成功路径——provider 注册为
// 全局 MeterProvider、instrument 可用、shutdown 可安全调用。
func TestInitMeter_SuccessAndShutdown(t *testing.T) {
	newMeterTestEnv(t)
	mp, shutdown, err := otelx.InitMeter()
	if err != nil {
		t.Fatalf("InitMeter: %v", err)
	}
	if mp == nil {
		t.Fatal("InitMeter 成功路径不得返回 nil provider")
	}
	if otel.GetMeterProvider() != mp {
		t.Error("InitMeter 应将 provider 注册为全局 MeterProvider")
	}

	counter, err := mp.Meter("otelx-test").Int64Counter("test.counter")
	if err != nil {
		t.Fatalf("meter Int64Counter: %v", err)
	}
	counter.Add(context.Background(), 1)

	shutdown()

	// 幂等守卫：二次调用不得重新装配（二次装配会覆盖全局 MeterProvider，
	// 上一个 reader / exporter 无人回收），须返回同一 provider / shutdown。
	mp2, shutdown2, err2 := otelx.InitMeter()
	if err2 != nil {
		t.Fatalf("二次 InitMeter: %v", err2)
	}
	if mp2 != mp {
		t.Error("重复调用 InitMeter 必须返回同一 provider（幂等，不重复装配）")
	}
	if fmt.Sprintf("%p", shutdown2) != fmt.Sprintf("%p", shutdown) {
		t.Error("重复调用 InitMeter 必须返回同一 shutdown")
	}
}

// TestInitMeter_ExporterFailure 验证 exporter 创建失败须返回 error 与 nil
// provider / shutdown（调用方据 error Fatal，不得拿到半成品）。
func TestInitMeter_ExporterFailure(t *testing.T) {
	newMeterTestEnv(t)
	defer otelx.SwapNewMeterExporter(func(_ ...otelprom.Option) (*otelprom.Exporter, error) {
		return nil, errInjected
	})()

	mp, shutdown, err := otelx.InitMeter()
	if err == nil {
		t.Fatal("exporter 失败时 InitMeter 必须返回 error")
	}
	if mp != nil || shutdown != nil {
		t.Error("失败路径不得返回非 nil provider / shutdown")
	}
}

// TestInitTracer_FullSampling 验证未显式设置采样器时 SDK 默认为
// ParentBased(AlwaysSample)——各环境一律全量，root span 必须被采样。
func TestInitTracer_FullSampling(t *testing.T) {
	newTracerTestEnv(t)
	defer otelx.SwapNewTraceExporter(func(context.Context, ...otlptracehttp.Option) (sdktrace.SpanExporter, error) {
		return &stubExporter{}, nil
	})()

	tp, shutdown := otelx.InitTracer(context.Background(), "otelx-sample")
	defer shutdown()

	_, span := tp.Tracer("otelx-sample").Start(context.Background(), "root")
	if !span.SpanContext().IsSampled() {
		t.Error("OT6 全量采样：root span 必须 IsSampled")
	}
	span.End()

	// 反向断言：成功装配必须覆盖全局为真实 provider。两条降级用例只
	// 守住了「失败时全局是 noop」半边——删掉成功分支的 SetTracerProvider
	// （默认全局恰为 noop）时，那两条仍全绿。
	if otel.GetTracerProvider() == noop.NewTracerProvider() {
		t.Error("成功装配后全局 TracerProvider 不得仍为 noop")
	}
}

// errListenerInjected 为 stubListener 注入的固定故障，模拟 Accept 持续失败
// （非 ErrServerClosed）——该分支只有注入 listener 才可达。
var errListenerInjected = errors.New("otelx-test: injected accept failure")

// stubListener 最小 net.Listener：Accept 立即返错，Shutdown 计数（验证 http.Server
// 关停时确实回收了 listener）。
type stubListener struct {
	shutdowns int
}

func (l *stubListener) Accept() (net.Conn, error) { return nil, errListenerInjected }
func (l *stubListener) Close() error              { l.shutdowns++; return nil }
func (l *stubListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9999} }

// TestStartMetricsServer_ServeError 验证 Serve 返回非 ErrServerClosed 错误的
// 日志分支不得成为死代码——注入 Accept 失败的 listener，用例须在不 panic /
// 不死锁的前提下走完 stop（stop 内 <-done 等待 goroutine 收干）。
func TestStartMetricsServer_ServeError(t *testing.T) {
	stub := &stubListener{}
	defer otelx.SwapNewMetricsListener(func(_, _ string) (net.Listener, error) { return stub, nil })()

	stop, err := otelx.StartMetricsServer("127.0.0.1:9999")
	if err != nil {
		t.Fatalf("StartMetricsServer: %v", err)
	}
	stop()
	if stub.shutdowns != 1 {
		t.Errorf("stop 须 Shutdown 注入的 listener，got %d 次", stub.shutdowns)
	}
}
