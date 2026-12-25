package consumer

import (
	"context"
	"testing"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const processorTestTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func installProcessorSpanRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(recorder),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
	)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	return recorder
}

func requireProcessorConsumerSpan(t *testing.T, recorder *tracetest.SpanRecorder, parentSpanID string) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	require.Equal(t, trace.SpanKindConsumer, span.SpanKind())
	require.Equal(t, parentSpanID, span.Parent().SpanID().String())
	return span
}

type contextRecordingHandler struct {
	contexts []context.Context
}

func (h *contextRecordingHandler) HandleEvent(ctx context.Context, _ service.Event) (bool, error) {
	h.contexts = append(h.contexts, ctx)
	return true, nil
}

func TestProcessor_ConsumerSpanPropagatesToHandler(t *testing.T) {
	recorder := installProcessorSpanRecorder(t)
	st := &procStore{}
	h := &contextRecordingHandler{}
	p, _ := newProcessor(t, st, h, nil)
	m := msgWith("order.deposit.paid", "evt-trace")
	m.Headers = append(m.Headers, sarama.RecordHeader{
		Key: []byte("traceparent"), Value: []byte(processorTestTraceparent),
	})

	require.NoError(t, p.Process(context.Background(), m, GroupOrder, func() error { return nil }))
	span := requireProcessorConsumerSpan(t, recorder, "00f067aa0ba902b7")
	assert.Equal(t, "t-order process", span.Name())
	assert.Equal(t, codes.Unset, span.Status().Code)
	require.Len(t, h.contexts, 1)
	handlerSpanContext := trace.SpanContextFromContext(h.contexts[0])
	assert.Equal(t, span.SpanContext().TraceID(), handlerSpanContext.TraceID())
	assert.Equal(t, span.SpanContext().SpanID(), handlerSpanContext.SpanID())

	attrs := map[string]any{}
	for _, attr := range span.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsInterface()
	}
	assert.Equal(t, "kafka", attrs["messaging.system"])
	assert.Equal(t, "t-order", attrs["messaging.destination.name"])
	assert.Equal(t, GroupOrder, attrs["messaging.consumer.group.name"])
	assert.Equal(t, "process", attrs["messaging.operation.type"])
	assert.Equal(t, "order.deposit.paid", attrs["messaging.event.type"])
}
