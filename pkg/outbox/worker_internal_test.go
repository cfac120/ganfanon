package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// O5 RED — Worker 轮询（poll）
// =============================================================================

func TestWorker_Poll_ReturnsUnpublished(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	}).AddRow(
		"evt-1", "agg-1", "OrderConfirmed", json.RawMessage(`{"k":"v"}`), 0,
		json.RawMessage(`{}`), time.Now(), nil, nil,
	)
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+ published_at IS NULL.+`).
		WithArgs(w.cfg.BatchSize).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	records, err := w.poll(context.Background())
	require.NoError(t, err)
	assert.Len(t, records, 1)
	assert.Equal(t, "evt-1", records[0].ID)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Poll_SkipsPublished(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	})
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+ published_at IS NULL.+`).
		WithArgs(w.cfg.BatchSize).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	records, err := w.poll(context.Background())
	require.NoError(t, err)
	assert.Empty(t, records)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Poll_SkipsPendingRetry(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	// next_retry_at 在未来 → WHERE next_retry_at IS NULL OR next_retry_at <= NOW() 不匹配
	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	})
	mock.ExpectQuery(`(?s)SELECT .+ FROM outbox .+ published_at IS NULL.+`).
		WithArgs(w.cfg.BatchSize).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	records, err := w.poll(context.Background())
	require.NoError(t, err)
	assert.Empty(t, records)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Poll_RespectsBatchSize(t *testing.T) {
	sqlDB, mock := newMockDB(t)

	w := newTestWorker(t, sqlDB)
	w.cfg.BatchSize = 5
	w.metrics = NewProducerMetrics(nil)

	rows := sqlmock.NewRows([]string{
		"id", "aggregate_id", "event_type", "payload", "delivery_attempts",
		"trace_context", "created_at", "published_at", "next_retry_at",
	})
	mock.ExpectQuery(`SELECT .+ FROM outbox .+ LIMIT \?`).
		WithArgs(int64(5)).
		WillReturnRows(rows)
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM outbox WHERE published_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	records, err := w.poll(context.Background())
	require.NoError(t, err)
	assert.Empty(t, records)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_Start_Shutdown(t *testing.T) {
	sqlDB, _ := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	ctx, cancel := context.WithCancel(context.Background())
	shutdown := w.Start(ctx)
	cancel()

	done := make(chan struct{})
	go func() {
		shutdown(5 * time.Second)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown timed out")
	}
}

// =============================================================================
// O6 RED — Worker 投递（publishToKafka + markPublished + handlePublishError）
// =============================================================================

func TestWorker_PublishToKafka_Success(t *testing.T) {
	sqlDB, _ := newMockDB(t)
	broker := setupMockBroker(t)
	w := newTestWorkerWithBroker(t, sqlDB, broker)

	record := &OutboxRecord{
		ID:          "evt-1",
		AggregateID: "agg-1",
		EventType:   "OrderConfirmed",
		Payload:     json.RawMessage(`{"k":"v"}`),
	}
	err := w.publishToKafka(record)
	assert.NoError(t, err)
}

func TestWorker_PublishToKafka_SerializeError(t *testing.T) {
	sqlDB, _ := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.serializer = &failingSerializer{}

	record := &OutboxRecord{ID: "evt-1", EventType: "OrderConfirmed"}
	err := w.publishToKafka(record)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "serialize")
}

func TestWorker_MarkPublished_Success(t *testing.T) {
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.metrics = NewProducerMetrics(nil)

	mock.ExpectExec(`UPDATE outbox SET published_at`).
		WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := w.markPublished(context.Background(), "evt-1", "OrderConfirmed")
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, float64(1),
		testutil.ToFloat64(w.metrics.PublishedTotal.WithLabelValues("order-events", "OrderConfirmed")))
}

func TestWorker_HandlePublishError_Metric(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.metrics = NewProducerMetrics(nil)

	// 重试未达上限时，handlePublishError 会 UPDATE 重试状态
	mock.ExpectExec(`UPDATE outbox SET delivery_attempts`).
		WithArgs(4, sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	record := &OutboxRecord{
		ID:               "evt-1",
		EventType:        "OrderConfirmed",
		DeliveryAttempts: 3,
	}
	w.handlePublishError(context.Background(), record, errors.New("kafka timeout"))

	assert.Equal(t, float64(1),
		testutil.ToFloat64(w.metrics.PublishErrorsTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// O8 GREEN — moveToDeadLetter
// =============================================================================

func TestMoveToDeadLetter_InsertsAndDeletes(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WithArgs(
			sqlmock.AnyArg(),             // id (UUID)
			"evt-1",                      // original_id
			"agg-1",                      // aggregate_id
			"OrderConfirmed",             // event_type
			json.RawMessage(`{"k":"v"}`), // payload
			10,                           // delivery_attempts
			json.RawMessage(`{}`),        // trace_context
			"kafka timeout",              // error_message
			sqlmock.AnyArg(),             // original_created_at
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	record := OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 10,
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}

	err := w.moveToDeadLetter(context.Background(), record, errors.New("kafka timeout"))
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_IncrementsMetric(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.metrics = NewProducerMetrics(nil)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WithArgs(
			sqlmock.AnyArg(), "evt-1", "agg-1", "OrderConfirmed",
			json.RawMessage(`{"k":"v"}`), 10, json.RawMessage(`{}`),
			"kafka timeout", sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	record := OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 10,
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}

	// 使用增量比较避免跨测试 Prometheus 全局计数器累积
	initial := testutil.ToFloat64(w.metrics.DeadLetterTotal.WithLabelValues("order-events", "OrderConfirmed"))
	err := w.moveToDeadLetter(context.Background(), record, errors.New("kafka timeout"))
	require.NoError(t, err)

	assert.Equal(t, initial+1,
		testutil.ToFloat64(w.metrics.DeadLetterTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_LogsWarning(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WithArgs(sqlmock.AnyArg(), "evt-1", "agg-1", "OrderConfirmed",
			json.RawMessage(`{"k":"v"}`), 10, json.RawMessage(`{}`),
			"kafka timeout", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	record := OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 10,
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}

	err := w.moveToDeadLetter(context.Background(), record, errors.New("kafka timeout"))
	require.NoError(t, err)

	_ = logger.L().Sync()

	logPath := filepath.Join(".", "logs", "test_svc_log.json") // logger.New defaults: logDir="./logs", service="test_svc"
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)

	var found bool
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]interface{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry["msg"] == "outbox message moved to dead letter" {
			assert.Equal(t, "warn", entry["level"])
			assert.Equal(t, "evt-1", entry["id"])
			assert.Equal(t, "OrderConfirmed", entry["event_type"])
			assert.Contains(t, entry["error"], "kafka timeout")
			found = true
			break
		}
	}
	assert.True(t, found, "expected WARN log entry not found")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// helpers
// =============================================================================

func initTestLogger(t *testing.T) {
	t.Helper()
	logger.Reset()
	_ = os.Setenv("LOG_DIR", t.TempDir())
	_ = os.Setenv("SERVICE_NAME", "test")
	cleanup, err := logger.New(logger.WithMode("development"))
	require.NoError(t, err)
	t.Cleanup(cleanup)
}

func newMockDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB, mock
}

// newTestWorker creates a Worker for tests that don't need Kafka (poll / mark /
// handlePublishError). The producer field is nil — calling publishToKafka will
// panic. Use newTestWorkerWithBroker for publish tests.
func newTestWorker(t *testing.T, sqlDB *sql.DB) *Worker {
	t.Helper()
	return newTestWorkerWithProducer(t, sqlDB, nil)
}

// newTestWorkerWithBroker creates a Worker backed by a real sarama.SyncProducer
// connected to the given MockBroker. The broker must handle Metadata + Produce
// requests.
func newTestWorkerWithBroker(t *testing.T, sqlDB *sql.DB, broker *sarama.MockBroker) *Worker {
	t.Helper()

	saraCfg := sarama.NewConfig()
	saraCfg.Producer.Return.Successes = true
	saraCfg.Producer.Partitioner = sarama.NewManualPartitioner

	producer, err := sarama.NewSyncProducer([]string{broker.Addr()}, saraCfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = producer.Close() })

	return newTestWorkerWithProducer(t, sqlDB, producer)
}

func newTestWorkerWithProducer(t *testing.T, sqlDB *sql.DB, producer sarama.SyncProducer) *Worker {
	t.Helper()

	cfg := WorkerConfig{
		PollInterval:        1 * time.Second,
		BatchSize:           100,
		MaxAttempts:         10,
		BaseRetryDelay:      1 * time.Second,
		MaxRetryDelay:       30 * time.Second,
		TableName:           "outbox",
		DeadLetterTableName: "outbox_dead_letter",
	}

	return &Worker{
		db:         sqlDB,
		producer:   producer,
		serializer: NewDefaultSerializer("order-events", nil),
		cfg:        cfg,
		metrics:    NewProducerMetrics(nil),
	}
}

// mockBrokerMetadata sets up a MockBroker to handle MetadataRequest for the
// given topics, which is required before any SyncProducer can send.
func setupMockBroker(t *testing.T) *sarama.MockBroker {
	t.Helper()
	broker := sarama.NewMockBroker(t, 0)
	broker.SetHandlerByMap(map[string]sarama.MockResponse{
		"ApiVersionsRequest": sarama.NewMockApiVersionsResponse(t),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).
			SetBroker(broker.Addr(), broker.BrokerID()).
			SetLeader("order-events", 0, broker.BrokerID()),
		"ProduceRequest": sarama.NewMockProduceResponse(t).
			SetError("order-events", 0, sarama.ErrNoError),
	})
	t.Cleanup(func() { broker.Close() })
	return broker
}

type failingSerializer struct{}

func (f *failingSerializer) Topic() string                          { return "test" }
func (f *failingSerializer) MessageKey(record *OutboxRecord) string { return record.ID }
func (f *failingSerializer) Serialize(record *OutboxRecord) (*sarama.ProducerMessage, error) {
	return nil, errors.New("serialize: boom")
}
