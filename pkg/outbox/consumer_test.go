package outbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// NewProcessedEvents
// =============================================================================

func TestNewProcessedEvents_DefaultTable(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB)
	require.NotNil(t, pe)
}

func TestNewProcessedEvents_CustomTable(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("custom_processed"))
	require.NotNil(t, pe)
}

// =============================================================================
// IsProcessed
// =============================================================================

func TestIsProcessed_True(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("evt-1").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	processed, err := pe.IsProcessed(context.Background(), "evt-1")
	require.NoError(t, err)
	assert.True(t, processed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestIsProcessed_False(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("evt-2").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	processed, err := pe.IsProcessed(context.Background(), "evt-2")
	require.NoError(t, err)
	assert.False(t, processed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestIsProcessed_DBError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("evt-3").
		WillReturnError(errors.New("connection refused"))

	processed, err := pe.IsProcessed(context.Background(), "evt-3")
	assert.Error(t, err)
	assert.False(t, processed)
	assert.Contains(t, err.Error(), "connection refused")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestIsProcessed_CustomTable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("my_custom_events"))

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM my_custom_events WHERE event_id = \?`).
		WithArgs("evt-4").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	processed, err := pe.IsProcessed(context.Background(), "evt-4")
	require.NoError(t, err)
	assert.False(t, processed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// MarkProcessed
// =============================================================================

func TestMarkProcessed_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events \(event_id, event_type\) VALUES \(\?, \?\)`).
		WithArgs("evt-1", "OrderConfirmed").
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MarkProcessed(context.Background(), tx, "evt-1", "OrderConfirmed")
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkProcessed_EmptyEventID(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	err = pe.MarkProcessed(context.Background(), tx, "", "OrderConfirmed")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "eventID is empty")
}

func TestMarkProcessed_EmptyEventType(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	err = pe.MarkProcessed(context.Background(), tx, "evt-1", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "eventType is empty")
}

func TestMarkProcessed_DBError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events`).
		WithArgs("evt-1", "OrderConfirmed").
		WillReturnError(errors.New("connection lost"))

	err = pe.MarkProcessed(context.Background(), tx, "evt-1", "OrderConfirmed")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// 重复 event_id（重复投递/并发消费）视为幂等成功，不报错。
func TestMarkProcessed_DuplicateIgnored(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events`).
		WithArgs("evt-1", "OrderConfirmed").
		WillReturnError(errors.New("Error 1062: Duplicate entry 'evt-1' for key 'PRIMARY'"))

	err = pe.MarkProcessed(context.Background(), tx, "evt-1", "OrderConfirmed")
	assert.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMarkProcessed_CustomTable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("custom_processed_events"))

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO custom_processed_events \(event_id, event_type\) VALUES \(\?, \?\)`).
		WithArgs("evt-1", "OrderConfirmed").
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MarkProcessed(context.Background(), tx, "evt-1", "OrderConfirmed")
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// ProcessedEvents 集成：IsProcessed + MarkProcessed 在同一对象上
// =============================================================================

func TestProcessedEvents_AcceptsStdLibInterfaces(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("events"))

	// IsProcessed 使用 *sql.DB
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM events`).
		WithArgs("evt-x").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	processed, err := pe.IsProcessed(context.Background(), "evt-x")
	require.NoError(t, err)
	assert.False(t, processed)

	// MarkProcessed 使用 *sql.Tx
	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO events`).
		WithArgs("evt-y", "TestEvent").
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MarkProcessed(context.Background(), tx, "evt-y", "TestEvent")
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestIsProcessed_EmptyEventID(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	processed, err := pe.IsProcessed(context.Background(), "")
	require.NoError(t, err)
	assert.False(t, processed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// Retry
// =============================================================================

func TestRetry_SuccessFirstAttempt(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	calls := 0
	err = pe.Retry(context.Background(), "test-topic", "test-cg",
		func(ctx context.Context) error {
			calls++
			return nil
		},
	)
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
}

func TestRetry_SuccessAfterRetries(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(3),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithConsumerRetryConfig(*cfg),
	)

	calls := 0
	err = pe.Retry(context.Background(), "test-topic", "test-cg",
		func(ctx context.Context) error {
			calls++
			if calls < 3 {
				return errors.New("transient")
			}
			return nil
		},
	)
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
}

func TestRetry_ExhaustedReturnsRetryExhaustedError(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(2),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithConsumerRetryConfig(*cfg),
	)

	err = pe.Retry(context.Background(), "test-topic", "test-cg",
		func(ctx context.Context) error {
			return errors.New("persistent failure")
		},
	)

	var re outbox.RetryExhaustedError
	require.True(t, errors.As(err, &re))
	assert.Equal(t, 2, re.RetryCount())
	assert.Equal(t, "persistent failure", re.Unwrap().Error())
	assert.Contains(t, err.Error(), "2 attempts")
}

func TestRetry_ContextCanceled(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(5),
		outbox.WithBaseDelay(100*time.Millisecond),
		outbox.WithMaxDelay(1*time.Second),
	)
	require.NoError(t, err)

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithConsumerRetryConfig(*cfg),
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消

	err = pe.Retry(ctx, "test-topic", "test-cg",
		func(ctx context.Context) error {
			return errors.New("fail")
		},
	)
	assert.ErrorIs(t, err, context.Canceled)
}

// =============================================================================
// MoveToDeadLetter (method)
// =============================================================================

func TestMoveToDeadLetter_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithDLQTable("consumer_dead_letter"),
	)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WithArgs(sqlmock.AnyArg(), "evt-001", "order.confirmed", "order-events", "cg1",
			[]byte(`{"order_id":"123"}`), "processing timeout", []byte(`{}`), 5).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MoveToDeadLetter(context.Background(), tx,
		"evt-001", "order.confirmed", "order-events", "cg1",
		[]byte(`{"order_id":"123"}`), []byte(`{}`), 5,
		errors.New("processing timeout"),
	)
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_NilLastErr(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithDLQTable("consumer_dead_letter"),
	)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WithArgs(sqlmock.AnyArg(), "evt-002", "payment.ok", "payment-events", "cg2",
			[]byte(`{}`), "", sqlmock.AnyArg(), 3).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MoveToDeadLetter(context.Background(), tx,
		"evt-002", "payment.ok", "payment-events", "cg2",
		[]byte(`{}`), nil, 3, nil,
	)
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// NewProcessedEvents options
// =============================================================================

func TestNewProcessedEvents_WithDLQTable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("pe"),
		outbox.WithDLQTable("custom_dlq"),
	)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec("INSERT INTO custom_dlq").
		WithArgs(sqlmock.AnyArg(), "evt", "e", "t", "cg",
			[]byte(`{}`), "", sqlmock.AnyArg(), 0).
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = pe.MoveToDeadLetter(context.Background(), tx,
		"evt", "e", "t", "cg", []byte(`{}`), nil, 0, nil,
	)
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestNewProcessedEvents_PanicsOnInvalidDLQTable(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	assert.Panics(t, func() {
		outbox.NewProcessedEvents(sqlDB, outbox.WithDLQTable("bad;DROP users"))
	})
}

// =============================================================================
// CleanupProcessedEvents
// =============================================================================

func TestCleanupProcessedEvents_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectExec(`DELETE FROM processed_events WHERE processed_at < \?`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(42, 42))

	n, err := pe.CleanupProcessedEvents(context.Background(), 7*24*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, int64(42), n)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestCleanupProcessedEvents_DBError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))

	mock.ExpectExec(`DELETE FROM processed_events`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnError(errors.New("connection lost"))

	n, err := pe.CleanupProcessedEvents(context.Background(), 7*24*time.Hour)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost")
	assert.Equal(t, int64(0), n)
}
