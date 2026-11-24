package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/outbox"
	pkgtestutil "github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// initConsumerTestLogger 注入 zaptest observer 作为全局 logger，供 Retry / Process
// 的耗尽分支 WARN 断言取用（未初始化时 logger.L() 已回退为 no-op、不再 panic，但
// 断言仍需 observer core 捕获）。与 internal test 的
// initTestLogger 同构，但仅用导出 API（本文件属外部测试包 outbox_test）。
func initConsumerTestLogger(t *testing.T) {
	t.Helper()
	_ = pkgtestutil.ObserverLogger(t)
}

// =============================================================================
// NewProcessedEvents
// =============================================================================

func TestNewProcessedEvents_DefaultTable(t *testing.T) {
	initConsumerTestLogger(t)
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB)
	require.NoError(t, err)
	require.NotNil(t, pe)
}

func TestNewProcessedEvents_NilDBReturnsError(t *testing.T) {
	_, err := outbox.NewProcessedEvents(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "db is nil")
}

func TestNewProcessedEvents_CustomTable(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("custom_processed"))
	require.NoError(t, err)
	require.NotNil(t, pe)
}

// =============================================================================
// IsProcessed
// =============================================================================

func TestIsProcessed_True(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("my_custom_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("custom_processed_events"))
	require.NoError(t, err)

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
// ClaimProcessed：事务内认领（返回是否首次）
// =============================================================================

// 首次认领：ON DUPLICATE KEY UPDATE 写回原值，MySQL 返回 RowsAffected=1。
func TestClaimProcessed_FirstClaimReturnsTrue(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events \(event_id, event_type\) VALUES \(\?, \?\) ON DUPLICATE KEY UPDATE event_id=event_id`).
		WithArgs("evt-1", "OrderCompleted").
		WillReturnResult(sqlmock.NewResult(1, 1))

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "OrderCompleted")
	require.NoError(t, err)
	assert.True(t, claimed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// 已被认领（重投 / 并发）：行未变化，RowsAffected=0 → claimed=false。
func TestClaimProcessed_AlreadyClaimedReturnsFalse(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events`).
		WithArgs("evt-1", "OrderCompleted").
		WillReturnResult(sqlmock.NewResult(0, 0))

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "OrderCompleted")
	require.NoError(t, err)
	assert.False(t, claimed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// nil tx 必须返回 error 而不是 panic：RunTx 允许收到 nil tx（handler 自管连接形态）。
func TestClaimProcessed_NilTxReturnsError(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	claimed, err := pe.ClaimProcessed(context.Background(), nil, "evt-1", "OrderCompleted")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "tx is nil")
	assert.False(t, claimed)
}

func TestClaimProcessed_EmptyEventIDReturnsError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "", "OrderCompleted")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "eventID is empty")
	assert.False(t, claimed)
}

func TestClaimProcessed_EmptyEventTypeReturnsError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "eventType is empty")
	assert.False(t, claimed)
}

func TestClaimProcessed_DBError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events`).
		WithArgs("evt-1", "OrderCompleted").
		WillReturnError(errors.New("connection lost"))

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "OrderCompleted")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost")
	assert.False(t, claimed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// RowsAffected 本身报错（驱动不支持该返回时）必须下沉为 error，不得当作首次认领。
func TestClaimProcessed_RowsAffectedError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO processed_events`).
		WithArgs("evt-1", "OrderCompleted").
		WillReturnResult(sqlmock.NewErrorResult(errors.New("no rows affected")))

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "OrderCompleted")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "rows affected")
	assert.False(t, claimed)
}

func TestClaimProcessed_CustomTable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("custom_processed_events"))
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(`INSERT INTO custom_processed_events \(event_id, event_type\) VALUES \(\?, \?\) ON DUPLICATE KEY UPDATE event_id=event_id`).
		WithArgs("evt-1", "OrderCompleted").
		WillReturnResult(sqlmock.NewResult(1, 1))

	claimed, err := pe.ClaimProcessed(context.Background(), tx, "evt-1", "OrderCompleted")
	require.NoError(t, err)
	assert.True(t, claimed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// ProcessedEvents 集成：IsProcessed + MarkProcessed 在同一对象上
// =============================================================================

func TestProcessedEvents_AcceptsStdLibInterfaces(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("events"))
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	processed, err := pe.IsProcessed(context.Background(), "")
	require.NoError(t, err)
	assert.False(t, processed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// MoveToDeadLetter (method)
// =============================================================================

func TestMoveToDeadLetter_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithDLQTable("consumer_dead_letter"),
	)
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithDLQTable("consumer_dead_letter"),
	)
	require.NoError(t, err)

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

	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("pe"),
		outbox.WithDLQTable("custom_dlq"),
	)
	require.NoError(t, err)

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

	_, err = outbox.NewProcessedEvents(sqlDB, outbox.WithDLQTable("bad;DROP users"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid dead letter table name")
}

// =============================================================================
// CleanupProcessedEvents
// =============================================================================

func TestCleanupProcessedEvents_Success(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	// 保留期截止点由 DB 侧时钟折算（NOW()-INTERVAL 7 DAY 口径）：
	// SQL 里是 DATE_SUB 表达式，参数只传「保留期的微秒数」，不再传 Go 侧算好的
	// 时间点——后者在 Pod 时钟快于 DB 时会提前删除幂等标记。
	mock.ExpectExec(`DELETE FROM processed_events WHERE processed_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT 1000`).
		WithArgs(int64(7 * 24 * time.Hour / time.Microsecond)).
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

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	mock.ExpectExec(`DELETE FROM processed_events`).
		WithArgs(sqlmock.AnyArg()).
		WillReturnError(errors.New("connection lost"))

	n, err := pe.CleanupProcessedEvents(context.Background(), 7*24*time.Hour)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost")
	assert.Equal(t, int64(0), n)
}

// 多批循环：首批删满 cleanupBatchSize(1000) → 继续；次批不足一批 → 停止并累计
func TestCleanupProcessedEvents_MultipleBatches(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithTable("processed_events"))
	require.NoError(t, err)

	// 两批同一条 SQL、同一保留期参数（DB 侧时钟折算，见上方用例注释）
	mock.ExpectExec(`DELETE FROM processed_events WHERE processed_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT 1000`).
		WithArgs(int64(7 * 24 * time.Hour / time.Microsecond)).
		WillReturnResult(sqlmock.NewResult(0, 1000))
	mock.ExpectExec(`DELETE FROM processed_events WHERE processed_at < DATE_SUB\(NOW\(3\), INTERVAL \? MICROSECOND\) LIMIT 1000`).
		WithArgs(int64(7 * 24 * time.Hour / time.Microsecond)).
		WillReturnResult(sqlmock.NewResult(0, 400))

	n, err := pe.CleanupProcessedEvents(context.Background(), 7*24*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, int64(1400), n)
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// MoveToDeadLetter 幂等（重复 event_id 容忍）
// =============================================================================

func TestMoveToDeadLetter_DuplicateEventIDIgnored(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithTable("processed_events"),
		outbox.WithDLQTable("consumer_dead_letter"),
	)
	require.NoError(t, err)

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WillReturnError(errors.New("Error 1062: Duplicate entry 'evt-1' for key 'consumer_dead_letter.idx_event_id'"))

	err = pe.MoveToDeadLetter(context.Background(), tx,
		"evt-1", "order.confirmed", "order-events", "cg1",
		[]byte(`{}`), nil, 5, errors.New("boom"),
	)
	assert.NoError(t, err, "重复死信行应幂等容忍（写死信与 commit 之间崩溃后重投）")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// Process（框架闭环）
// =============================================================================

func newFastRetryPe(t *testing.T, sqlDB *sql.DB, attempts int) *outbox.ProcessedEvents {
	t.Helper()
	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(attempts),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithConsumerRetryConfig(*cfg))
	require.NoError(t, err)
	return pe
}

func TestProcess_ValidationErrors(t *testing.T) {
	sqlDB, _, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe, err := outbox.NewProcessedEvents(sqlDB)
	require.NoError(t, err)

	run := outbox.DirectTxRunner(func(context.Context) error { return nil })
	base := outbox.ProcessParams{EventID: "e", EventType: "t", Topic: "tp", ConsumerGroup: "cg", RunTx: run}

	cases := []struct {
		name   string
		mutate func(*outbox.ProcessParams)
		want   string
	}{
		{"empty event id", func(p *outbox.ProcessParams) { p.EventID = "" }, "EventID is empty"},
		{"empty event type", func(p *outbox.ProcessParams) { p.EventType = "" }, "EventType is empty"},
		{"empty topic", func(p *outbox.ProcessParams) { p.Topic = "" }, "Topic is empty"},
		{"nil runtx", func(p *outbox.ProcessParams) { p.RunTx = nil }, "RunTx is nil"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mutate(&p)
			err := pe.Process(context.Background(), p)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestProcess_AlreadyProcessedSkipsHandler(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 5)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events WHERE event_id = \?`).
		WithArgs("evt-1").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	calls := 0
	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		RunTx: outbox.DirectTxRunner(func(context.Context) error { calls++; return nil }),
	})
	require.NoError(t, err)
	assert.Equal(t, 0, calls, "去重命中不得执行 handler")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_SuccessMarksProcessed(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 5)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	// 尝试事务：handler 成功 → 提交
	mock.ExpectBegin()
	mock.ExpectCommit()
	// 标记小事务
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO processed_events \(event_id, event_type\) VALUES \(\?, \?\)`).
		WithArgs("evt-1", "order.confirmed").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	calls := 0
	committed := 0
	postCommit := 0
	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Commit:      func() error { committed++; return nil },
		OnCommitted: func() { postCommit++ },
		RunTx:       outbox.DirectTxRunner(func(context.Context) error { calls++; return nil }),
	})
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Equal(t, 1, committed, "handler 成功→标记后框架应提交 offset（OB7）")
	assert.Equal(t, 1, postCommit, "业务与 offset 均提交后才允许写成功审计")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_ExhaustedWritesDLQAndIncrementsMetric(t *testing.T) {
	initConsumerTestLogger(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	reg := prometheus.NewRegistry()
	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(2),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithConsumerRetryConfig(*cfg),
		outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(reg)),
	)
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	// 2 次尝试事务均回滚（handler 失败）
	mock.ExpectBegin()
	mock.ExpectRollback()
	mock.ExpectBegin()
	mock.ExpectRollback()
	// 死信小事务
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WithArgs(sqlmock.AnyArg(), "evt-1", "order.confirmed", "order-events", "cg",
			[]byte(`{"k":1}`), "boom", []byte(`{"traceparent":"00-aaa-bbb-01"}`), 2).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	calls := 0
	committed := 0
	deadLetters := 0
	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Commit:       func() error { committed++; return nil },
		OnCommitted:  func() { t.Fatal("死信路径不得触发业务成功回调") },
		OnDeadLetter: func(error) { deadLetters++ },
		Payload:      []byte(`{"k":1}`),
		TraceContext: []byte(`{"traceparent":"00-aaa-bbb-01"}`),
		RunTx: outbox.DirectTxRunner(func(context.Context) error {
			calls++
			return errors.New("boom")
		}),
	})
	require.NoError(t, err, "耗尽→死信落库成功属终态，返回 nil 供调用方 commit")
	assert.Equal(t, 2, calls)
	assert.Equal(t, 1, committed, "死信落库后框架应提交 offset 续消费（OB7）")
	assert.Equal(t, 1, deadLetters, "死信落库后须通知人工重放类调用方")
	assert.Equal(t, float64(1), testutil.ToFloat64(
		outbox.NewConsumerMetrics(reg).KafkaDLQTotal.WithLabelValues("cg", "order-events")),
		"kafka_dlq_total 应在死信行落盘成功后递增（GC52）")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_ExhaustedDuplicateDLQReportsFailure(t *testing.T) {
	initConsumerTestLogger(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()
	pe := newFastRetryPe(t, sqlDB, 1)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectRollback()
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WillReturnError(errors.New("Error 1062: Duplicate entry 'evt-1' for key 'consumer_dead_letter.idx_event_id'"))
	mock.ExpectCommit()

	boom := errors.New("boom")
	var deadLetterErr error
	committed := 0
	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Commit:       func() error { committed++; return nil },
		OnCommitted:  func() { t.Fatal("死信路径不得触发业务成功回调") },
		OnDeadLetter: func(err error) { deadLetterErr = err },
		RunTx:        outbox.DirectTxRunner(func(context.Context) error { return boom }),
	})
	require.NoError(t, err, "普通消费仍将既有死信视为可提交终态")
	require.Error(t, deadLetterErr, "重复死信不得抹掉本次业务重试耗尽结果")
	assert.ErrorIs(t, deadLetterErr, boom)
	assert.Equal(t, 1, committed)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_DLQWriteFailureReturnsErrorAndNoMetric(t *testing.T) {
	initConsumerTestLogger(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	reg := prometheus.NewRegistry()
	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(1),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithConsumerRetryConfig(*cfg),
		outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(reg)),
	)
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectRollback()
	// 死信小事务：INSERT 失败 → 回滚 → Process 返回 error
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO consumer_dead_letter").
		WillReturnError(errors.New("db down"))
	mock.ExpectRollback()

	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Commit: func() error { t.Fatal("死信写入失败不得提交 offset"); return nil },
		RunTx:  outbox.DirectTxRunner(func(context.Context) error { return errors.New("boom") }),
	})
	assert.Error(t, err, "死信未落盘必须返回 error，调用方不得 commit offset")
	m := outbox.NewConsumerMetrics(reg)
	assert.Equal(t, float64(0), testutil.ToFloat64(m.KafkaDLQTotal.WithLabelValues("cg", "order-events")),
		"死信写入失败不得递增 kafka_dlq_total")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestProcess_ContextCanceledNoDLQWrite(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(5),
		outbox.WithBaseDelay(50*time.Millisecond),
		outbox.WithMaxDelay(1*time.Second),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(sqlDB, outbox.WithConsumerRetryConfig(*cfg))
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectRollback()

	ctx, cancel := context.WithCancel(context.Background())
	err = pe.Process(ctx, outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		RunTx: outbox.DirectTxRunner(func(context.Context) error {
			cancel() // 首次尝试失败即取消，退避等待被打断 → ctx.Err()
			return errors.New("boom")
		}),
	})
	assert.ErrorIs(t, err, context.Canceled)
	assert.NoError(t, mock.ExpectationsWereMet(), "ctx 取消不得写死信")
}

// Commit 失败：DB 终态已落盘但 offset 提交失败 → Process 返回包装错误，
// 指标不得再动（终态已落盘，重投后走去重命中路径续 commit）
func TestProcess_CommitFailureReturnsError(t *testing.T) {
	initConsumerTestLogger(t)
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	reg := prometheus.NewRegistry()
	cfg, err := outbox.NewConsumerRetryConfig(
		outbox.WithRetryMaxAttempts(3),
		outbox.WithBaseDelay(1*time.Nanosecond),
		outbox.WithMaxDelay(1*time.Nanosecond),
	)
	require.NoError(t, err)
	pe, err := outbox.NewProcessedEvents(sqlDB,
		outbox.WithConsumerRetryConfig(*cfg),
		outbox.WithConsumerMetrics(outbox.NewConsumerMetrics(reg)),
	)
	require.NoError(t, err)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM processed_events`).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	// 尝试事务：handler 成功 → 提交
	mock.ExpectBegin()
	mock.ExpectCommit()
	// 标记小事务
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO processed_events \(event_id, event_type\) VALUES \(\?, \?\)`).
		WithArgs("evt-1", "order.confirmed").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	err = pe.Process(context.Background(), outbox.ProcessParams{
		EventID: "evt-1", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "cg",
		Commit:      func() error { return errors.New("offset commit failed") },
		OnCommitted: func() { t.Fatal("offset 提交失败不得触发业务成功回调") },
		RunTx:       outbox.DirectTxRunner(func(context.Context) error { return nil }),
	})
	assert.Error(t, err, "Commit 失败必须返回 error（调用方不得视为已消费）")
	assert.Contains(t, err.Error(), "commit offset")
	assert.Equal(t, float64(0), testutil.ToFloat64(
		outbox.NewConsumerMetrics(reg).KafkaDLQTotal.WithLabelValues("cg", "order-events")),
		"commit 失败不得递增 kafka_dlq_total")
	assert.NoError(t, mock.ExpectationsWereMet())
}

// =============================================================================
// Process 入参必填校验（EventID / EventType / Topic / ConsumerGroup / RunTx）
// =============================================================================

// TestProcess_RequiredParams 表驱动锁入参必填校验：四项字符串任一为空、
// 或 RunTx 为 nil，都必须在**任何 DB 操作之前**被拒。
//
// ConsumerGroup 在列清单里是 NOT NULL，而 MySQL 的 NOT NULL 只挡 NULL、空串照样
// 写入成功——故必须由入口校验，否则死信行的 consumer_group 会为空串、人工重放无法
// 判断归属消费组，kafka_dlq_total{consumer_group=""} 也会出现混排序列。
// sqlmock 未设任何期望，故「未发起 DB 操作」由 ExpectationsWereMet 空断言反向证明。
func TestProcess_RequiredParams(t *testing.T) {
	tests := []struct {
		name   string
		params outbox.ProcessParams
	}{
		{"EventID 为空", outbox.ProcessParams{EventID: "", EventType: "order.confirmed",
			Topic: "order-events", ConsumerGroup: "cg", RunTx: okHandler}},
		{"EventType 为空", outbox.ProcessParams{EventID: "evt-1", EventType: "",
			Topic: "order-events", ConsumerGroup: "cg", RunTx: okHandler}},
		{"Topic 为空", outbox.ProcessParams{EventID: "evt-1", EventType: "order.confirmed",
			Topic: "", ConsumerGroup: "cg", RunTx: okHandler}},
		{"ConsumerGroup 为空", outbox.ProcessParams{EventID: "evt-1", EventType: "order.confirmed",
			Topic: "order-events", ConsumerGroup: "", RunTx: okHandler}},
		{"RunTx 为 nil", outbox.ProcessParams{EventID: "evt-1", EventType: "order.confirmed",
			Topic: "order-events", ConsumerGroup: "cg", RunTx: nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = sqlDB.Close() }()

			pe, err := outbox.NewProcessedEvents(sqlDB)
			require.NoError(t, err)

			err = pe.Process(context.Background(), tt.params)
			require.Error(t, err, "必填项缺失必须被拒")
			// 反向断言：未发起任何 DB 操作（去重查询都不该发生）
			assert.NoError(t, mock.ExpectationsWereMet(),
				"入参校验必须发生在任何 DB 操作之前")
		})
	}
}

func okHandler(context.Context, *sql.Tx) error { return nil }
