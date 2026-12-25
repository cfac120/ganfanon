package outbox_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

const consumerTestTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func installConsumerSpanRecorder(t *testing.T) *tracetest.SpanRecorder {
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

func consumerTestParent(t *testing.T) context.Context {
	t.Helper()
	ctx := outbox.ContextFromTraceHeaders(context.Background(), []sarama.RecordHeader{{
		Key: []byte("traceparent"), Value: []byte(consumerTestTraceparent),
	}})
	require.True(t, trace.SpanContextFromContext(ctx).IsValid())
	return ctx
}

func consumerSpanAttributes(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := make(map[string]any, len(span.Attributes()))
	for _, attr := range span.Attributes() {
		attrs[string(attr.Key)] = attr.Value.AsInterface()
	}
	return attrs
}

func TestStartConsumerSpan_ValidRemoteParent(t *testing.T) {
	recorder := installConsumerSpanRecorder(t)
	ctx := consumerTestParent(t)
	parent := trace.SpanContextFromContext(ctx)

	childCtx, span := outbox.StartConsumerSpan(ctx, "order-events", "sourcing-svc-order", "order.confirmed")
	require.True(t, span.SpanContext().IsValid())
	assert.Equal(t, parent.TraceID(), span.SpanContext().TraceID())
	assert.NotEqual(t, parent.SpanID(), span.SpanContext().SpanID())
	span.End()

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	got := spans[0]
	assert.Equal(t, "order-events process", got.Name())
	assert.Equal(t, trace.SpanKindConsumer, got.SpanKind())
	assert.Equal(t, parent.SpanID(), got.Parent().SpanID())
	assert.Equal(t, got.SpanContext().SpanID(), trace.SpanContextFromContext(childCtx).SpanID())
	attrs := consumerSpanAttributes(got)
	assert.Equal(t, "kafka", attrs["messaging.system"])
	assert.Equal(t, "order-events", attrs["messaging.destination.name"])
	assert.Equal(t, "sourcing-svc-order", attrs["messaging.consumer.group.name"])
	assert.Equal(t, "process", attrs["messaging.operation.type"])
	assert.Equal(t, "order.confirmed", attrs["messaging.event.type"])
}

func TestStartConsumerSpan_ValidLocalParent(t *testing.T) {
	recorder := installConsumerSpanRecorder(t)
	parentCtx, parent := otel.Tracer("consumer-test").Start(context.Background(), "ops replay")
	ctx, span := outbox.StartConsumerSpan(parentCtx, "order-events", "order-svc-payment", "payment.succeeded")
	span.End()
	parent.End()

	spans := recorder.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, trace.SpanKindConsumer, spans[0].SpanKind())
	assert.Equal(t, parent.SpanContext().SpanID(), spans[0].Parent().SpanID())
	assert.Equal(t, spans[0].SpanContext().SpanID(), trace.SpanContextFromContext(ctx).SpanID())
}

func TestProcess_NoParentDoesNotCreateConsumerSpan(t *testing.T) {
	recorder := installConsumerSpanRecorder(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 1)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WithArgs("evt-no-parent").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-no-parent", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		RunTx: outbox.DirectTxRunner(func(context.Context) error {
			t.Fatal("去重命中不得执行 handler")
			return nil
		}),
	})
	require.NoError(t, err)
	assert.Empty(t, recorder.Ended())
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_ConsumerSpanPropagatesToOutbox(t *testing.T) {
	recorder := installConsumerSpanRecorder(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 1)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO processed_events").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	record := &outbox.OutboxRecord{
		AggregateID: "sourcing-1", EventType: "SourcingPublished", Payload: json.RawMessage(`{"event_id":"evt-outbox"}`),
	}
	parent := trace.SpanContextFromContext(consumerTestParent(t))
	err = pe.Process(consumerTestParent(t), outbox.ProcessParams{
		EventID: "evt-outbox", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "sourcing-svc-order",
		RunTx: func(ctx context.Context, tx *sql.Tx) error {
			return outbox.InsertRecord(ctx, tx, "outbox", record)
		},
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	got := spans[0]
	assert.Equal(t, parent.TraceID(), got.SpanContext().TraceID())
	assert.Equal(t, parent.SpanID(), got.Parent().SpanID())
	var carrier map[string]string
	require.NoError(t, json.Unmarshal(record.TraceContext, &carrier))
	expected := "00-" + got.SpanContext().TraceID().String() + "-" + got.SpanContext().SpanID().String() + "-01"
	assert.Equal(t, expected, carrier["traceparent"])
}

func TestProcess_DeadLetterKeepsOriginalTraceContext(t *testing.T) {
	initConsumerTestLogger(t)
	recorder := installConsumerSpanRecorder(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 2)

	parentCtx := consumerTestParent(t)
	parent := trace.SpanContextFromContext(parentCtx)
	originalTraceContext := outbox.TraceContextFromCtx(parentCtx)
	payload := json.RawMessage(`{"event_id":"evt-dlq"}`)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectRollback()
	mock.ExpectBegin()
	mock.ExpectRollback()
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WithArgs(sqlmock.AnyArg(), "evt-dlq", "order.confirmed", "order-events", "cg",
			[]byte(payload), "boom", []byte(originalTraceContext), 2).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	calls := 0
	err = pe.Process(parentCtx, outbox.ProcessParams{
		EventID: "evt-dlq", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Payload: payload, TraceContext: originalTraceContext,
		RunTx: outbox.DirectTxRunner(func(context.Context) error {
			calls++
			return errors.New("boom")
		}),
	})
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	require.NoError(t, mock.ExpectationsWereMet())

	spans := recorder.Ended()
	require.Len(t, spans, 1, "多次尝试应共用一个消费 span")
	got := spans[0]
	assert.Equal(t, parent.TraceID(), got.SpanContext().TraceID())
	assert.Equal(t, parent.SpanID(), got.Parent().SpanID())
	assert.Equal(t, codes.Error, got.Status().Code)
	assert.Equal(t, "consumer retry exhausted", got.Status().Description)
}
