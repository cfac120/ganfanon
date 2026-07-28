package outbox_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func TestTraceContextFromCtx_Valid(t *testing.T) {
	// 构造一个有效的 span context 并注入 context
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.TraceFlags(1), // sampled
		Remote:     false,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	got := outbox.TraceContextFromCtx(ctx)
	require.NotNil(t, got, "valid span context should produce non-nil JSON")

	// 验证 JSON 为 W3C 格式：{"traceparent":"00-<trace-id>-<span-id>-<flags>"}
	var m map[string]string
	err := json.Unmarshal(got, &m)
	require.NoError(t, err)
	expected := "00-" + tid.String() + "-" + sid.String() + "-01"
	assert.Equal(t, expected, m["traceparent"])
}

func TestTraceContextFromCtx_NoSpan(t *testing.T) {
	got := outbox.TraceContextFromCtx(context.Background())
	assert.Nil(t, got, "context without span should return nil")
}

func TestInjectTraceHeaders_Valid(t *testing.T) {
	traceCtx := json.RawMessage(`{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}`)
	headers := []sarama.RecordHeader{
		{Key: []byte("event_type"), Value: []byte("order.confirmed")},
	}

	result := outbox.InjectTraceHeader(traceCtx, headers)
	require.GreaterOrEqual(t, len(result), 2, "should have at least original + traceparent header")

	// 查找 traceparent header
	var foundTraceparent bool
	for _, h := range result {
		if string(h.Key) == "traceparent" {
			foundTraceparent = true
			assert.Contains(t, string(h.Value), "4bf92f3577b34da6a3ce929d0e0e4736")
			break
		}
	}
	assert.True(t, foundTraceparent, "should contain traceparent header")

	// 验证原有 header 保留
	var foundEventType bool
	for _, h := range result {
		if string(h.Key) == "event_type" {
			foundEventType = true
			break
		}
	}
	assert.True(t, foundEventType, "original event_type header should be preserved")
}

func TestInjectTraceHeaders_NilInput(t *testing.T) {
	headers := []sarama.RecordHeader{
		{Key: []byte("event_type"), Value: []byte("order.confirmed")},
	}
	result := outbox.InjectTraceHeader(nil, headers)
	assert.Equal(t, headers, result, "nil trace context should return headers unchanged")
}

func TestContextFromTraceHeaders_RoundTrip(t *testing.T) {
	// W3C traceparent 格式: version-traceid-spanid-flags
	// 构造 header → ContextFromTraceHeaders 还原为 span context
	headers := []sarama.RecordHeader{
		{Key: []byte("traceparent"), Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")},
	}

	ctx := outbox.ContextFromTraceHeaders(context.Background(), headers)
	gotSC := trace.SpanContextFromContext(ctx)

	assert.True(t, gotSC.IsValid())
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	assert.Equal(t, tid, gotSC.TraceID())
	assert.True(t, gotSC.IsRemote(), "extracted span context should be remote")
}

func TestContextFromTraceHeaders_MissingTraceparent(t *testing.T) {
	// 无 traceparent header 时返回空 context
	headers := []sarama.RecordHeader{
		{Key: []byte("event_type"), Value: []byte("order.confirmed")},
	}
	ctx := outbox.ContextFromTraceHeaders(context.Background(), headers)
	gotSC := trace.SpanContextFromContext(ctx)
	assert.False(t, gotSC.IsValid())
}
