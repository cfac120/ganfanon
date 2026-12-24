package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"sync"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/prometheus/client_golang/prometheus"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

// =============================================================================
// Worker 轮询（poll）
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
		WithArgs(w.cfg.batchSize).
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
		WithArgs(w.cfg.batchSize).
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
		WithArgs(w.cfg.batchSize).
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
	w.cfg.batchSize = 5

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
	case <-time.After(shutdownWaitBudget):
		t.Fatal("shutdown timed out")
	}
}

// TestWorker_Start_InvalidConfigNoLoop 回归：零值 WorkerConfig{} 字面量
// 在包外仍合法（绕过 NewWorkerConfig 校验直达 NewWorker/Start）——Start 必须兜底
// 校验，不得让 time.NewTicker panic 带走进程，且返回的 shutdown 要安全（关闭 producer）。
func TestWorker_Start_InvalidConfigNoLoop(t *testing.T) {
	initTestLogger(t)
	sqlDB, _ := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	w.cfg.pollInterval = 0

	p := &stubProducer{}
	w.producer = p

	shutdown := w.Start(context.Background())
	shutdown(shutdownWaitBudget)

	assert.True(t, p.closed.Load(), "配置非法时 Start 不得启动轮询循环，且应关闭 producer")
}

// =============================================================================
// Worker 投递（publishToKafka + markPublished + handlePublishError）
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

	mock.ExpectExec(`UPDATE outbox SET published_at`).
		WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := w.markPublished(context.Background(), "evt-1", "OrderConfirmed")
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())

	assert.Equal(t, float64(1),
		promtestutil.ToFloat64(w.metrics.PublishedTotal.WithLabelValues("order-events", "OrderConfirmed")))
}

func TestWorker_HandlePublishError_Metric(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	// 重试未达上限时，handlePublishError 会 UPDATE 重试状态
	// （DB 侧退避：第 3 列为 INTERVAL ? MICROSECOND 的微秒数）；
	// helper 注入独立 registry，计数从 0 起：绝对值断言安全
	mock.ExpectExec(`UPDATE outbox SET delivery_attempts`).
		WithArgs(4, sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	record := &OutboxRecord{
		ID:               "evt-1",
		EventType:        "OrderConfirmed",
		DeliveryAttempts: 3,
	}
	// helper 注入独立 registry，无需增量比较（见 newTestWorkerWithProducer 注释）
	w.handlePublishError(context.Background(), record, errors.New("kafka timeout"))

	assert.Equal(t, float64(1),
		promtestutil.ToFloat64(w.metrics.PublishErrorsTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// moveToDeadLetter
// =============================================================================

// TestWorker_HandlePublishError_DLQMoveFailureFallback 覆盖死信移入失败的回退
// 分支：DeadLetterErrorsTotal 递增 + 回退 UPDATE 带 published_at IS NULL 守卫
// 且落盘 delivery_attempts（不得复活已被其他实例发布/认领的行）。
// TestWorker_ProcessBatch_ExhaustedRetriesDLQOnly 锁「已达上限但上次死信移入失败」的记录
// 下一轮只重试移入死信，不再投递 Kafka。producer 置 nil：若误走 publishToKafka 会直接 panic。
func TestWorker_ProcessBatch_ExhaustedRetriesDLQOnly(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE outbox AS target LEFT JOIN outbox AS predecessor FORCE INDEX \(idx_aggregate_pending\).*`).
		WithArgs(sqlmock.AnyArg(), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WithArgs(
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	record := &OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 10,
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}
	w.processBatch(context.Background(), []*OutboxRecord{record})

	assert.Equal(t, float64(1), promtestutil.ToFloat64(
		w.metrics.DeadLetterTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWorker_HandlePublishError_DLQMoveFailureFallback(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	// moveToDeadLetter 事务：INSERT 失败 → 回滚
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO outbox_dead_letter").
		WillReturnError(errors.New("db down"))
	mock.ExpectRollback()
	// 回退持久化：attempts=10 + 兜底延迟（微秒）+ 守卫条件
	mock.ExpectExec(`UPDATE outbox SET delivery_attempts = \?, next_retry_at = DATE_ADD\(NOW\(3\), INTERVAL \? MICROSECOND\) WHERE id = \? AND published_at IS NULL`).
		WithArgs(10, int64(3600_000_000), "evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	record := &OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 9, // 本次失败后第 10 次 → 耗尽 → 移死信
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}

	// helper 注入独立 registry，无需增量比较（见 newTestWorkerWithProducer 注释）
	w.handlePublishError(context.Background(), record, errors.New("kafka timeout"))

	assert.Equal(t, 10, record.DeliveryAttempts)
	assert.Equal(t, float64(1),
		promtestutil.ToFloat64(w.metrics.DeadLetterErrorsTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

// dlqRecord 构造一枚 DeliveryAttempts=10（已耗尽）的待死信记录，
// 供 moveToDeadLetter 的三个用例共用（同款 fixture）。
func dlqRecord() OutboxRecord {
	return OutboxRecord{
		ID:               "evt-1",
		AggregateID:      "agg-1",
		EventType:        "OrderConfirmed",
		Payload:          json.RawMessage(`{"k":"v"}`),
		DeliveryAttempts: 10,
		TraceContext:     json.RawMessage(`{}`),
		CreatedAt:        time.Now(),
	}
}

// expectDLQInsertAndDelete 注册 moveToDeadLetter 事务的两个 Exec 期望：
// INSERT INTO outbox_dead_letter（9 个占位符；id 与 moved_at 由 SQL 侧生成/
// 为 NOW(3) 字面量、非绑定参）+ DELETE FROM outbox WHERE id。
func expectDLQInsertAndDelete(mock sqlmock.Sqlmock) {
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
}

func TestMoveToDeadLetter_InsertsAndDeletes(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	expectDLQInsertAndDelete(mock)

	err := w.moveToDeadLetter(context.Background(), dlqRecord(), errors.New("kafka timeout"))
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_UpsertsRepeatedCycle(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)

	mock.ExpectBegin()
	mock.ExpectExec("ON DUPLICATE KEY UPDATE").
		WithArgs(
			sqlmock.AnyArg(), "evt-1", "agg-1", "OrderConfirmed",
			json.RawMessage(`{"k":"v"}`), 10, json.RawMessage(`{}`),
			"replay failed", sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM outbox WHERE id").WithArgs("evt-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	err := w.moveToDeadLetter(context.Background(), dlqRecord(), errors.New("replay failed"))
	require.NoError(t, err)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_IncrementsMetric(t *testing.T) {
	initTestLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	expectDLQInsertAndDelete(mock)

	// helper 注入独立 registry，无需增量比较（见 newTestWorkerWithProducer 注释）
	err := w.moveToDeadLetter(context.Background(), dlqRecord(), errors.New("kafka timeout"))
	require.NoError(t, err)

	assert.Equal(t, float64(1),
		promtestutil.ToFloat64(w.metrics.DeadLetterTotal.WithLabelValues("order-events", "OrderConfirmed")))
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestMoveToDeadLetter_LogsWarning(t *testing.T) {
	// 用 zaptest observer 断言日志（不再读 CWD 相对路径的 ./logs 文件：
	// 对工作树有副作用、依赖 CWD=包目录、与其他用例共享文件）。
	recorded := testutil.ObserverLogger(t)
	sqlDB, mock := newMockDB(t)
	w := newTestWorker(t, sqlDB)
	expectDLQInsertAndDelete(mock)

	err := w.moveToDeadLetter(context.Background(), dlqRecord(), errors.New("kafka timeout"))
	require.NoError(t, err)

	var found bool
	for _, e := range recorded.All() {
		if e.Message != "outbox message moved to dead letter" {
			continue
		}
		assert.Equal(t, zapcore.WarnLevel, e.Level)
		assert.Equal(t, "evt-1", e.ContextMap()["id"])
		assert.Equal(t, "OrderConfirmed", e.ContextMap()["event_type"])
		assert.Contains(t, e.ContextMap()["error"], "kafka timeout")
		found = true
	}
	assert.True(t, found, "expected WARN log entry not found")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// helpers
// =============================================================================

func initTestLogger(t *testing.T) {
	t.Helper()
	// zaptest observer 注入全局 logger（WARN 分支断言用）；不再启用 development
	// 文件 logger——原实现写 CWD 相对路径 ./logs/，对工作树有副作用且 LOG_DIR
	// env 设置不生效（全局 logger 先于测试初始化）。
	_ = testutil.ObserverLogger(t)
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

// newTestWorkerWithProducer 创建不依赖真实 Kafka 的 Worker（poll / mark /
// handlePublishError / 启停用例）。producer 为 nil 时调用 publishToKafka 会 panic，
// 投递类用例请改用 newTestWorkerWithBroker。
//
// 指标走独立 registry：全局 DefaultRegisterer 跨用例累积会使绝对值断言依赖
// 用例执行顺序，隔离后每个用例的计数都从 0 起。
func newTestWorkerWithProducer(t *testing.T, sqlDB *sql.DB, producer sarama.SyncProducer) *Worker {
	t.Helper()

	// 走 NewWorkerConfig 取全部默认值（含熔断阈值 / 保留期等字段），
	// 仅把轮询间隔压到 1s 便于启停类用例；直接字面量构造会漏掉默认值。
	cfg, err := NewWorkerConfig(WithPollInterval(1 * time.Second))
	require.NoError(t, err)

	return &Worker{
		db:         sqlDB,
		producer:   producer,
		serializer: NewDefaultSerializer("order-events", nil),
		cfg:        *cfg,
		metrics:    NewProducerMetrics(prometheus.NewRegistry()),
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

// TestStart_Idempotent 锁 Start 的幂等性：重复调用只启动**一个**轮询循环，
// 且两次返回的 shutdown 关停的是同一个循环。
//
// 为什么锁：二次 Start 若不加保护会静默多起一个循环——认领虽原子、不会重复投递，
// 但每 pollInterval 的 DB 轮询与 COUNT 查询翻倍、两个循环并发对同一张表跑
// cleanupPublished 的 DELETE 循环，且 pending_count gauge 被互相覆盖而失真；
// 这些症状在监控上极难定位到「重复 Start」。
//
// 观测量选pollCycle（worker.go 在 poll 入口自增，早于任何 DB 调用）：先确认
// 循环确在推进，再用**首次**返回的闭包关停，断言 pollCycle 随之停止。若二次 Start
// 真起了第二个循环，该闭包只取消自己的 loopCtx、首个循环会继续推进 pollCycle。
//
// ctx 必须可取消（t.Cleanup(cancel)）：轮询 goroutine 只在 ctx 取消时退出，
// context.Background() 会让它在测试二进制余下时间里一直存活。
func TestStart_Idempotent(t *testing.T) {
	initTestLogger(t)
	sqlDB, _ := newMockDB(t)
	stub := newStubProducer()
	w := newTestWorkerWithProducer(t, sqlDB, stub)
	w.cfg.pollInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	first := w.Start(ctx)
	require.NotNil(t, first)
	assert.True(t, w.started.Load(), "首次 Start 必须置 started")

	// 前置：确认循环确实在推进（否则后续「停止推进」是永真断言）
	require.Eventually(t, func() bool { return w.pollCycle.Load() >= 2 },
		2*time.Second, 5*time.Millisecond, "轮询循环未启动，用例前置不成立")

	second := w.Start(ctx)
	require.NotNil(t, second)

	first(shutdownWaitBudget) // 用首次闭包关停

	// 关停后不得继续推进：有两个循环时second 的 loopCtx 未被取消、首个仍在跑
	stopped := w.pollCycle.Load()
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, stopped, w.pollCycle.Load(),
		"shutdown 后不得继续轮询（重复 Start 是否产生了第二个循环？）")
	assert.True(t, w.shutdownDone.Load(), "shutdown 已被触发")
	assert.True(t, stub.Closed(), "循环退出后必须关闭 producer")
	assert.False(t, stub.violation.Load(), "producer 关闭后不得再发起发送")

	// 关停之后再 Start：仍返回同一（已触发的）闭包，不重开循环
	third := w.Start(ctx)
	require.NotNil(t, third)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, stopped, w.pollCycle.Load(), "关停后再次 Start 不得重开循环")
}

// TestStart_ConcurrentReturnsSameShutdown 锁 PK105：并发 Start 必须只启动一次
// 轮询循环、恒复用同一 shutdown 闭包——atomic.Bool 只保证单次读写原子性，
// 「检查→启动→发布 shutdown」三步须由 startMu 串行化；-race 兜底数据竞争。
func TestStart_ConcurrentReturnsSameShutdown(t *testing.T) {
	initTestLogger(t)
	sqlDB, _ := newMockDB(t)
	stub := newStubProducer()
	w := newTestWorkerWithProducer(t, sqlDB, stub)
	w.cfg.pollInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	const n = 8
	closures := make([]func(time.Duration), n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			closures[i] = w.Start(ctx)
		}(i)
	}
	wg.Wait()

	require.True(t, w.started.Load(), "并发 Start 后 started 必须为 true")
	require.NotNil(t, w.shutdown, "shutdown 闭包必须已发布")
	for i, c := range closures {
		require.NotNil(t, c, "每个并发调用方都必须拿到非 nil shutdown（i=%d）", i)
	}

	// 用首个闭包关停：若并发 Start 曾启动第二个循环，pollCycle 仍会继续推进。
	closures[0](shutdownWaitBudget)
	stopped := w.pollCycle.Load()
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, stopped, w.pollCycle.Load(),
		"shutdown 后不得继续轮询（并发 Start 是否启动了第二个循环？）")
	assert.True(t, stub.Closed(), "循环退出后必须关闭 producer")
	assert.True(t, w.shutdownDone.Load(), "shutdown 已被触发")
}
