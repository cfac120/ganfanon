package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 阶段 9 竞态重叠证据单测：span 时间区间相交判定、server span 提取、Jaeger startTime/duration 解析、
// 齐射重叠等待（相交→通过；全到齐但不相交→确定性失败；缺 span→预算内重试）。均不访问共享环境。

func TestIntervalsOverlap(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	mk := func(startOff, dur time.Duration) (time.Time, time.Time) {
		s := base.Add(startOff)
		return s, s.Add(dur)
	}
	// 相交
	as, ae := mk(0, 100*time.Millisecond)
	bs, be := mk(50*time.Millisecond, 100*time.Millisecond)
	if !IntervalsOverlap(as, ae, bs, be) {
		t.Errorf("相交区间应判重叠")
	}
	// 包含
	cs, ce := mk(10*time.Millisecond, 20*time.Millisecond)
	if !IntervalsOverlap(as, ae, cs, ce) {
		t.Errorf("包含区间应判重叠")
	}
	// 不相交（前后错开）
	ds, de := mk(200*time.Millisecond, 100*time.Millisecond)
	if IntervalsOverlap(as, ae, ds, de) {
		t.Errorf("错开区间不应判重叠")
	}
	// 端点相接（a.end == b.start）不算重叠（开区间相交口径）
	es, ee := mk(100*time.Millisecond, 50*time.Millisecond)
	if IntervalsOverlap(as, ae, es, ee) {
		t.Errorf("端点相接不应判重叠")
	}
}

func TestFindOverlapPairs(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	iv := func(off, dur time.Duration) SpanInterval {
		s := base.Add(off)
		return SpanInterval{Start: s, End: s.Add(dur)}
	}
	// 三个区间：0 与 1 相交，2 错开。
	intervals := []SpanInterval{
		{TraceID: "t0", Start: base, End: base.Add(100 * time.Millisecond)},
		{TraceID: "t1", Start: base.Add(50 * time.Millisecond), End: base.Add(150 * time.Millisecond)},
		{TraceID: "t2", Start: base.Add(300 * time.Millisecond), End: base.Add(400 * time.Millisecond)},
	}
	pairs, ok := FindOverlapPairs(intervals)
	if !ok {
		t.Fatalf("应找到相交对")
	}
	if len(pairs) != 1 || pairs[0] != [2]int{0, 1} {
		t.Errorf("相交对应为 [0,1]，得 %v", pairs)
	}
	// 全错开 → 无相交。
	spread := []SpanInterval{iv(0, 10*time.Millisecond), iv(100*time.Millisecond, 10*time.Millisecond), iv(200*time.Millisecond, 10*time.Millisecond)}
	if _, ok := FindOverlapPairs(spread); ok {
		t.Errorf("全错开不应有相交对")
	}
	// 少于两个区间 → 无相交。
	if _, ok := FindOverlapPairs(intervals[:1]); ok {
		t.Errorf("单区间不应有相交对")
	}
}

func TestExtractServerInterval(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	spans := []JaegerSpan{
		{ServiceName: "gateway", Kind: "server", OperationName: "POST /api/v1/orders", StartTime: base, Duration: 200 * time.Millisecond},
		{ServiceName: "order-svc", Kind: "server", OperationName: "POST /api/v1/orders", StartTime: base.Add(10 * time.Millisecond), Duration: 150 * time.Millisecond},
		{ServiceName: "order-svc", Kind: "client", OperationName: "payment.ConfirmPay", StartTime: base.Add(20 * time.Millisecond), Duration: 50 * time.Millisecond},
	}
	iv, ok := ExtractServerInterval(spans, "order-svc", "t1")
	if !ok {
		t.Fatalf("应提取 order-svc server span")
	}
	if iv.Service != "order-svc" || iv.TraceID != "t1" || !iv.Start.Equal(base.Add(10*time.Millisecond)) || !iv.End.Equal(base.Add(160*time.Millisecond)) {
		t.Errorf("server span 区间不符: %+v", iv)
	}
	// 缺该服务 server span → ok=false（不拿 client 顶替）。
	if _, ok := ExtractServerInterval(spans, "payment-svc", "t1"); ok {
		t.Errorf("无 payment-svc server span 应 ok=false")
	}
	// 只有 client span 的服务 → ok=false。
	clientOnly := []JaegerSpan{{ServiceName: "order-svc", Kind: "client", StartTime: base, Duration: time.Millisecond}}
	if _, ok := ExtractServerInterval(clientOnly, "order-svc", "t1"); ok {
		t.Errorf("client span 不应充当 server 区间")
	}
}

func TestHasSalvoTimingEvidence(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	iv := func(off, dur time.Duration) SpanInterval {
		start := base.Add(off)
		return SpanInterval{Start: start, End: start.Add(dur)}
	}
	shortBatch := []SpanInterval{
		iv(0, 5583*time.Microsecond),
		iv(5459*time.Microsecond, 2474*time.Microsecond),
		iv(5460*time.Microsecond, 7400*time.Microsecond),
		iv(5460*time.Microsecond, 6901*time.Microsecond),
	}
	if !HasSalvoTimingEvidence(shortBatch, 100*time.Millisecond) {
		t.Fatal("有真实重叠且全部起点仅差数毫秒的短 span 批次应通过")
	}
	if HasSalvoTimingEvidence([]SpanInterval{iv(0, 100*time.Millisecond), iv(50*time.Millisecond, 100*time.Millisecond), iv(500*time.Millisecond, 100*time.Millisecond)}, 100*time.Millisecond) {
		t.Fatal("后续请求起点超出限速窗口时不得通过")
	}
	if HasSalvoTimingEvidence([]SpanInterval{iv(0, time.Millisecond), iv(2*time.Millisecond, time.Millisecond), iv(4*time.Millisecond, time.Millisecond)}, 100*time.Millisecond) {
		t.Fatal("全部区间互不相交时不得通过")
	}
	if HasSalvoTimingEvidence([]SpanInterval{iv(0, time.Millisecond)}, 100*time.Millisecond) {
		t.Fatal("单区间不构成齐射重叠")
	}
}

func TestExtractServerIntervalOperation(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	spans := []JaegerSpan{
		{ServiceName: "order-svc", Kind: "server", OperationName: "POST /api/v1/cashier/:payment_no/confirm", StartTime: base, Duration: 10 * time.Millisecond},
		{ServiceName: "product-svc", Kind: "server", OperationName: "ceramic_trade.product.v1.CouponService/RedeemCoupon", StartTime: base.Add(time.Millisecond), Duration: 10 * time.Millisecond},
	}
	if _, ok := ExtractServerIntervalOperation(spans, "product-svc", "ceramic_trade.product.v1.CouponService/RedeemCoupon", "t1"); !ok {
		t.Fatal("应按服务与 operation 提取 RedeemCoupon span")
	}
	if _, ok := ExtractServerIntervalOperation(spans, "product-svc", "ceramic_trade.product.v1.CouponService/ValidateCoupon", "t1"); ok {
		t.Fatal("不得用其他 operation 顶替 RedeemCoupon")
	}
}

// jaegerTraceResponse 构造 Jaeger /api/traces/{id} 形态响应（startTime/duration 微秒）。
func jaegerTraceResponse(traceID, service, op string, startMicros, durMicros int64, kind string) map[string]any {
	return map[string]any{
		"data": []any{
			map[string]any{
				"traceID": traceID,
				"spans": []any{
					map[string]any{
						"traceID":       traceID,
						"spanID":        "s1",
						"operationName": op,
						"processID":     "p1",
						"startTime":     startMicros,
						"duration":      durMicros,
						"tags": []any{
							map[string]any{"key": "span.kind", "value": kind},
						},
					},
				},
				"processes": map[string]any{
					"p1": map[string]any{"serviceName": service},
				},
			},
		},
	}
}

func TestJaegerTraceSpans_ParsesTiming(t *testing.T) {
	startMicros := int64(1_700_000_000_000_000)
	durMicros := int64(150_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jaegerTraceResponse("abc", "order-svc", "POST /api/v1/orders", startMicros, durMicros, "server"))
	}))
	t.Cleanup(srv.Close)
	k := &Kit{Cfg: &Config{BaseURL: "http://127.0.0.1:8080", JaegerURL: srv.URL}}
	spans, err := k.JaegerTraceSpans(context.Background(), "abc")
	if err != nil {
		t.Fatalf("JaegerTraceSpans: %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("应 1 个 span，得 %d", len(spans))
	}
	wantStart := time.UnixMicro(startMicros).UTC()
	if !spans[0].StartTime.Equal(wantStart) {
		t.Errorf("StartTime = %v, want %v", spans[0].StartTime, wantStart)
	}
	if spans[0].Duration != 150*time.Millisecond {
		t.Errorf("Duration = %v, want 150ms", spans[0].Duration)
	}
	if spans[0].Kind != "server" || spans[0].ServiceName != "order-svc" {
		t.Errorf("kind/service 不符: %+v", spans[0])
	}
}

func TestWaitSalvoOverlap(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	startMicros := base.UnixMicro()
	// 两个 trace 的 order-svc server span 相交（0–100ms 与 50–150ms）。
	responses := map[string]map[string]any{
		"t0": jaegerTraceResponse("t0", "order-svc", "POST /api/v1/orders", startMicros, 100_000, "server"),
		"t1": jaegerTraceResponse("t1", "order-svc", "POST /api/v1/orders", startMicros+50_000, 100_000, "server"),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Path[len("/api/traces/"):]
		w.Header().Set("Content-Type", "application/json")
		resp, ok := responses[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	st, err := NewStateWriter(dir, "salvo")
	if err != nil {
		t.Fatalf("NewStateWriter: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	k := &Kit{T: t, Cfg: &Config{BaseURL: "http://127.0.0.1:8080", JaegerURL: srv.URL}, state: st}

	ev, err := k.WaitSalvoOverlap(context.Background(), "齐射重叠", "biz1", []string{"t0", "t1"}, "order-svc", 2*time.Second)
	if err != nil {
		t.Fatalf("相交齐射应通过: %v", err)
	}
	if len(ev.Intervals) != 2 || len(ev.OverlapPairs) != 1 {
		t.Errorf("重叠证据不符: %+v", ev)
	}

	// 全到齐但不相交 → 确定性失败（不重试到预算）。
	responses["t1"] = jaegerTraceResponse("t1", "order-svc", "POST /api/v1/orders", startMicros+500_000, 100_000, "server")
	if _, err := k.WaitSalvoOverlap(context.Background(), "齐射重叠", "biz1", []string{"t0", "t1"}, "order-svc", 2*time.Second); err == nil {
		t.Errorf("不相交齐射应失败")
	}
}
