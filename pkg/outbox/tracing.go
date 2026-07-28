package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// TraceContextFromCtx 提取 ctx 中的 span context，序列化为 W3C JSON：
// {"traceparent":"00-<trace-id>-<span-id>-<flags>","tracestate":"..."}。
// tracestate 为空时省略该 key。ctx 无有效 span 时返回 nil。
func TraceContextFromCtx(ctx context.Context) json.RawMessage {
	spanCtx := trace.SpanContextFromContext(ctx)
	if !spanCtx.IsValid() {
		return nil
	}
	tc := map[string]string{
		"traceparent": fmt.Sprintf("00-%s-%s-%02x",
			spanCtx.TraceID().String(),
			spanCtx.SpanID().String(),
			uint8(spanCtx.TraceFlags())),
	}
	if ts := spanCtx.TraceState().String(); ts != "" {
		tc["tracestate"] = ts
	}
	b, err := json.Marshal(tc)
	if err != nil {
		logger.L().Warn("outbox: failed to marshal trace context",
			zap.Error(err))
		return nil
	}
	return json.RawMessage(b)
}

// InjectTraceHeader 将 TraceContextFromCtx 产出的 W3C JSON 注入 Kafka headers。
// traceCtx 为 nil 或格式损坏时返回原 headers（损坏时记录 WARN）。
func InjectTraceHeader(traceCtx json.RawMessage, headers []sarama.RecordHeader) []sarama.RecordHeader {
	if traceCtx == nil {
		return headers
	}
	m := make(map[string]string)
	if err := json.Unmarshal(traceCtx, &m); err != nil {
		logger.L().Warn("outbox: malformed trace context, skip trace header injection",
			zap.Error(err))
		return headers
	}
	for k, v := range m {
		headers = append(headers, sarama.RecordHeader{Key: []byte(k), Value: []byte(v)})
	}
	return headers
}

// ContextFromTraceHeaders 从 Kafka RecordHeader 还原 W3C trace context，
// 并以 parentCtx 为父 context 创建新的 span context。parentCtx 的 deadline
// 和 cancellation 信号会被传递到返回的 context 中。
//
// 若headers 中无 traceparent header，返回不带 span 的 parentCtx；
// 若 traceparent 格式损坏，记录 WARN 日志并返回不带 span 的 parentCtx。
func ContextFromTraceHeaders(parentCtx context.Context, headers []sarama.RecordHeader) context.Context {
	var traceparent, tracestate string
	for _, h := range headers {
		switch string(h.Key) {
		case "traceparent":
			traceparent = string(h.Value)
		case "tracestate":
			tracestate = string(h.Value)
		}
	}
	if traceparent == "" {
		return parentCtx
	}

	spanCtx, ok := parseTraceparent(traceparent, tracestate)
	if !ok {
		logger.L().Warn("outbox: malformed traceparent header",
			zap.String("traceparent", traceparent))
		return parentCtx
	}

	return trace.ContextWithSpanContext(parentCtx, spanCtx)
}

// helper:
func parseTraceparent(traceparent, tracestate string) (trace.SpanContext, bool) {
	parts := strings.Split(traceparent, "-")
	if len(parts) < 4 {
		return trace.SpanContext{}, false
	}
	tid, err := trace.TraceIDFromHex(parts[1])
	if err != nil {
		return trace.SpanContext{}, false
	}
	sid, err := trace.SpanIDFromHex(parts[2])
	if err != nil {
		return trace.SpanContext{}, false
	}

	traceFlags, _ := strconv.ParseUint(parts[3], 16, 8)
	ts, _ := trace.ParseTraceState(tracestate)
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.TraceFlags(traceFlags),
		TraceState: ts,
		Remote:     true,
	})

	return sc, true
}
