package outbox

import (
	"context"
	"encoding/json"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.39.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// w3cPropagator 为 W3C 序列化 / 解析的唯一实现 = OTel SDK 的 propagation.TraceContext
// （与 otelx 固定的全局传播器同口径）。不取全局传播器：全局在 InitTracer
// 前为 noop，单测与未初始化路径无法确定性工作。
var w3cPropagator propagation.TextMapPropagator = propagation.TraceContext{}

const consumerSpanInstrumentationName = "github.com/cfac120/ganfanon/pkg/outbox"

// StartConsumerSpan 以 ctx 中的有效父上下文创建 Kafka consumer span。
// 无有效父上下文时返回原 ctx 与 noop span，不创建新的根 trace。调用方必须 End 返回的 span。
func StartConsumerSpan(ctx context.Context, topic, consumerGroup, eventType string) (context.Context, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, trace.SpanFromContext(ctx)
	}
	return otel.Tracer(consumerSpanInstrumentationName).Start(
		ctx,
		topic+" process",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(topic),
			semconv.MessagingConsumerGroupName(consumerGroup),
			semconv.MessagingOperationTypeProcess,
			attribute.String("messaging.event.type", eventType),
		),
	)
}

// TraceContextFromCtx 提取 ctx 中的 span context，经 w3cPropagator（OTel SDK TraceContext）序列化为 W3C JSON：
// {"traceparent":"...","tracestate":"..."}。tracestate 为空时省略该 key。
// ctx 无有效 span 时返回 nil。
func TraceContextFromCtx(ctx context.Context) json.RawMessage {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	carrier := propagation.MapCarrier{}
	w3cPropagator.Inject(ctx, carrier)
	if len(carrier) == 0 {
		return nil
	}
	b, err := json.Marshal(carrier)
	if err != nil {
		logger.L().Warn("outbox: failed to marshal trace context", zap.Error(err))
		return nil
	}
	return json.RawMessage(b)
}

// InjectTraceHeader 将 TraceContextFromCtx 产出的 W3C JSON 经全局传播器 Extract
// 校验还原后，再 Inject 到 Kafka headers。traceCtx 为 nil 或格式损坏时返回原
// headers（损坏时记录 WARN——不再把损坏值原样下发）。
func InjectTraceHeader(traceCtx json.RawMessage, headers []sarama.RecordHeader) []sarama.RecordHeader {
	if traceCtx == nil {
		return headers
	}
	// MapCarrier 底层即 map[string]string，直接反序列化，免去 make + 事后转换
	var m propagation.MapCarrier
	if err := json.Unmarshal(traceCtx, &m); err != nil {
		logger.L().Warn("outbox: malformed trace context, skip trace header injection",
			zap.Error(err))
		return headers
	}
	ctx := w3cPropagator.Extract(context.Background(), m)
	if !trace.SpanContextFromContext(ctx).IsValid() {
		logger.L().Warn("outbox: malformed trace context, skip trace header injection")
		return headers
	}
	var hc headerCarrier
	w3cPropagator.Inject(ctx, &hc)
	return append(headers, hc...)
}

// ContextFromTraceHeaders 从 Kafka RecordHeader 经 w3cPropagator 还原 W3C trace
// context，并以 parentCtx 为父 context 创建新的 span context。parentCtx 的
// deadline 和 cancellation 信号会被传递到返回的 context 中。
//
// 若 headers 中无 traceparent header，返回不带 span 的 parentCtx；
// 若 traceparent 格式损坏，记录 WARN 日志并返回不带 span 的 parentCtx。
func ContextFromTraceHeaders(parentCtx context.Context, headers []sarama.RecordHeader) context.Context {
	carrier := headerCarrier(headers)
	traceparent := carrier.Get("traceparent")
	if traceparent == "" {
		return parentCtx
	}

	ctx := w3cPropagator.Extract(parentCtx, &carrier)
	if !trace.SpanContextFromContext(ctx).IsValid() {
		logger.L().Warn("outbox: malformed traceparent header",
			zap.String("traceparent", traceparent))
		return parentCtx
	}
	return ctx
}

// headerCarrier 将 []sarama.RecordHeader 适配为传播器 Inject / Extract 的
// TextMapCarrier 载体。
type headerCarrier []sarama.RecordHeader

func (c *headerCarrier) Set(key, value string) {
	*c = append(*c, sarama.RecordHeader{Key: []byte(key), Value: []byte(value)})
}

func (c headerCarrier) Get(key string) string {
	for _, h := range c {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

func (c headerCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for _, h := range c {
		keys = append(keys, string(h.Key))
	}
	return keys
}
