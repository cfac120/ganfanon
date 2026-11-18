package outbox_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var r = outbox.OutboxRecord{
	ID:               "uuid-1",
	AggregateID:      "ord-1",
	EventType:        "OrderConfirmed",
	Payload:          json.RawMessage(`{"key":"val"}`),
	DeliveryAttempts: 0,
	CreatedAt:        time.Now(),
}

var eventTypeMap = map[string]string{
	"OrderConfirmed": "order.confirmed",
}

func TestDefaultSerializer_Topic(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	assert.Equal(t, "order-events", s.Topic())
}

func TestDefaultSerializer_MessageKey(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	assert.Equal(t, r.AggregateID, s.MessageKey(&r))
}

func TestDefaultSerializer_Serialize(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	message, err := s.Serialize(&r)
	require.NoError(t, err)
	assert.Equal(t, "order-events", message.Topic)
	assert.Equal(t, sarama.StringEncoder(r.AggregateID), message.Key)
	assert.Equal(t, []byte("event_type"), message.Headers[0].Key)
	assert.Equal(t, []byte("order.confirmed"), message.Headers[0].Value)
}

func TestDefaultSerializer_SerializeNilTraceContext(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	record := outbox.OutboxRecord{
		ID:          "uuid-2",
		AggregateID: "ord-2",
		EventType:   "OrderConfirmed",
		Payload:     json.RawMessage(`{"order_id":"2"}`),
		// TraceContext 为零值（nil），不显式设置
	}

	msg, err := s.Serialize(&record)
	require.NoError(t, err, "Serialize with nil TraceContext should not error")

	// 验证 nil TraceContext 不产生任何 W3C trace header
	for _, h := range msg.Headers {
		key := string(h.Key)
		assert.NotEqual(t, "traceparent", key,
			"nil TraceContext should not produce traceparent header")
		assert.NotEqual(t, "tracestate", key,
			"nil TraceContext should not produce tracestate header")
	}
}

// =============================================================================
// InsertRecord
// =============================================================================

func TestInsertRecord_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO outbox`).
		WithArgs(sqlmock.AnyArg(), "agg-1", "OrderCreated",
			json.RawMessage(`{"k":"v"}`), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	record := &outbox.OutboxRecord{
		AggregateID: "agg-1",
		EventType:   "OrderCreated",
		Payload:     json.RawMessage(`{"k":"v"}`),
	}
	// context.Background() 无 span → TraceContextFromCtx 返回 nil
	err = outbox.InsertRecord(context.Background(), tx, "outbox", record)
	require.NoError(t, err)

	assert.NotEmpty(t, record.ID, "ID should be auto-generated")
	assert.Nil(t, record.TraceContext, "background context should produce nil TraceContext")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestInsertRecordWithCreatedAt(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	createdAt := time.Date(2026, 11, 1, 2, 3, 4, 5_000_000, time.UTC)
	mock.ExpectExec(`INSERT INTO outbox`).
		WithArgs("event-1", "agg-1", "OrderCreated", json.RawMessage(`{"k":"v"}`), sqlmock.AnyArg(), createdAt).
		WillReturnResult(sqlmock.NewResult(1, 1))
	record := &outbox.OutboxRecord{
		ID: "event-1", AggregateID: "agg-1", EventType: "OrderCreated",
		Payload: json.RawMessage(`{"k":"v"}`), CreatedAt: createdAt,
	}
	require.NoError(t, outbox.InsertRecordWithCreatedAt(context.Background(), tx, "outbox", record))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestInsertRecordWithCreatedAt_RequiresTimestamp(t *testing.T) {
	record := &outbox.OutboxRecord{AggregateID: "agg-1", EventType: "OrderCreated", Payload: json.RawMessage(`{}`)}
	err := outbox.InsertRecordWithCreatedAt(context.Background(), nil, "outbox", record)
	require.ErrorContains(t, err, "created_at is zero")
}

func TestInsertRecord_CustomID(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO outbox`).
		WithArgs("my-custom-id", "agg-1", "OrderCreated",
			json.RawMessage(`{"k":"v"}`), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	record := &outbox.OutboxRecord{
		ID:          "my-custom-id",
		AggregateID: "agg-1",
		EventType:   "OrderCreated",
		Payload:     json.RawMessage(`{"k":"v"}`),
	}
	err = outbox.InsertRecord(context.Background(), tx, "outbox", record)
	require.NoError(t, err)

	assert.Equal(t, "my-custom-id", record.ID, "custom ID should be preserved")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestInsertRecord_ExplicitTraceContext(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	explicitTrace := json.RawMessage(`{"traceparent":"00-abc-123-01"}`)

	mock.ExpectExec(`INSERT INTO outbox`).
		WithArgs(sqlmock.AnyArg(), "agg-1", "OrderCreated",
			json.RawMessage(`{"k":"v"}`), explicitTrace).
		WillReturnResult(sqlmock.NewResult(1, 1))

	record := &outbox.OutboxRecord{
		AggregateID:  "agg-1",
		EventType:    "OrderCreated",
		Payload:      json.RawMessage(`{"k":"v"}`),
		TraceContext: explicitTrace,
	}
	err = outbox.InsertRecord(context.Background(), tx, "outbox", record)
	require.NoError(t, err)

	assert.Equal(t, explicitTrace, record.TraceContext, "explicit TraceContext should be preserved")

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestInsertRecord_EmptyTable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	err = outbox.InsertRecord(context.Background(), tx, "", &outbox.OutboxRecord{
		AggregateID: "agg-1",
		EventType:   "OrderCreated",
		Payload:     json.RawMessage(`{"k":"v"}`),
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "table name is empty")
}

func TestInsertRecord_NilRecord(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	err = outbox.InsertRecord(context.Background(), tx, "outbox", nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "record is nil")
}

// =============================================================================
// DefaultSerializer — trace injection
// =============================================================================

func TestDefaultSerializer_Serialize_InjectTrace(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	s.SetTraceInjector(outbox.InjectTraceHeader)

	traceCtx := json.RawMessage(`{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}`)
	record := outbox.OutboxRecord{
		ID:           "uuid-7",
		AggregateID:  "agg-7",
		EventType:    "OrderConfirmed",
		Payload:      json.RawMessage(`{"key":"val"}`),
		TraceContext: traceCtx,
	}

	msg, err := s.Serialize(&record)
	require.NoError(t, err)

	// 查找 traceparent header
	var foundTraceparent bool
	for _, h := range msg.Headers {
		if string(h.Key) == "traceparent" {
			foundTraceparent = true
			assert.Contains(t, string(h.Value), "4bf92f3577b34da6a3ce929d0e0e4736")
			break
		}
	}
	assert.True(t, foundTraceparent, "traceparent header should be injected")
}

func TestDefaultSerializer_Serialize_TraceInjectedByDefault(t *testing.T) {
	// 无条件口径：未经任何 SetTraceInjector / DisableTraceInjection，
	// 构造出的 serializer 即自动注入 W3C trace header
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)

	traceCtx := json.RawMessage(`{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}`)
	record := outbox.OutboxRecord{
		ID:           "uuid-8",
		AggregateID:  "agg-8",
		EventType:    "OrderConfirmed",
		Payload:      json.RawMessage(`{"key":"val"}`),
		TraceContext: traceCtx,
	}

	msg, err := s.Serialize(&record)
	require.NoError(t, err)

	// event_type header 存在且映射为 dot.case
	assert.Equal(t, "event_type", string(msg.Headers[0].Key))
	assert.Equal(t, "order.confirmed", string(msg.Headers[0].Value))

	var foundTraceparent bool
	for _, h := range msg.Headers {
		if string(h.Key) == "traceparent" {
			foundTraceparent = true
			assert.Contains(t, string(h.Value), "4bf92f3577b34da6a3ce929d0e0e4736")
		}
	}
	assert.True(t, foundTraceparent, "traceparent should be injected by default (OB4)")
}

func TestDefaultSerializer_Serialize_DisableTraceInjection(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	s.DisableTraceInjection()

	traceCtx := json.RawMessage(`{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}`)
	record := outbox.OutboxRecord{
		ID:           "uuid-9",
		AggregateID:  "agg-9",
		EventType:    "OrderConfirmed",
		Payload:      json.RawMessage(`{"key":"val"}`),
		TraceContext: traceCtx,
	}

	msg, err := s.Serialize(&record)
	require.NoError(t, err)
	for _, h := range msg.Headers {
		assert.NotEqual(t, "traceparent", string(h.Key),
			"after DisableTraceInjection, traceparent should not be injected")
	}
}

func TestDefaultSerializer_SetTraceInjectorNilRestoresDefault(t *testing.T) {
	s := outbox.NewDefaultSerializer("order-events", eventTypeMap)
	s.DisableTraceInjection()
	s.SetTraceInjector(nil) // 传 nil 恢复默认注入器

	record := outbox.OutboxRecord{
		ID:           "uuid-10",
		AggregateID:  "agg-10",
		EventType:    "OrderConfirmed",
		Payload:      json.RawMessage(`{"key":"val"}`),
		TraceContext: json.RawMessage(`{"traceparent":"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}`),
	}
	msg, err := s.Serialize(&record)
	require.NoError(t, err)
	var found bool
	for _, h := range msg.Headers {
		if string(h.Key) == "traceparent" {
			found = true
		}
	}
	assert.True(t, found, "SetTraceInjector(nil) should restore default injector")
}
