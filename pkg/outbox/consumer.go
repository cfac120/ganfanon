package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	pkgdb "github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// ProcessedEvents 管理 Kafka 消费端幂等去重、重试与死信。
// 封装 processed_events 表的查询与写入。
//
// retryCfg、metrics、dlqTable 为 service 级别共享配置；
// topic 和 consumerGroup 为消息级别参数，通过 Retry / MoveToDeadLetter 方法传入。
type ProcessedEvents struct {
	db       *sql.DB
	table    string
	dlqTable string
	retryCfg ConsumerRetryConfig
	metrics  *ConsumerMetrics
}

// ProcessedEventsOption 是 ProcessedEvents 的函数选项。
type ProcessedEventsOption func(*ProcessedEvents)

// WithTable 设置 processed_events 表名，默认 "processed_events"。
func WithTable(name string) ProcessedEventsOption {
	return func(pe *ProcessedEvents) { pe.table = name }
}

// WithDLQTable 设置消费端死信表名，默认 "consumer_dead_letter"。
func WithDLQTable(name string) ProcessedEventsOption {
	return func(pe *ProcessedEvents) { pe.dlqTable = name }
}

// WithConsumerRetryConfig 注入消费端重试配置。
// 逐字段合并：cfg 中的零值字段保留默认配置（MaxAttempts=5, BaseDelay=1s, MaxDelay=30s），
// 非零字段覆盖默认值。传入零值 ConsumerRetryConfig{} 等价于不传此选项。
func WithConsumerRetryConfig(cfg ConsumerRetryConfig) ProcessedEventsOption {
	return func(pe *ProcessedEvents) {
		if cfg.MaxAttempts > 0 {
			pe.retryCfg.MaxAttempts = cfg.MaxAttempts
		}
		if cfg.BaseDelay > 0 {
			pe.retryCfg.BaseDelay = cfg.BaseDelay
		}
		if cfg.MaxDelay > 0 {
			pe.retryCfg.MaxDelay = cfg.MaxDelay
		}
	}
}

// WithConsumerMetrics 注入消费端指标。nil 时跳过指标上报。
func WithConsumerMetrics(m *ConsumerMetrics) ProcessedEventsOption {
	return func(pe *ProcessedEvents) { pe.metrics = m }
}

// NewProcessedEvents 创建 ProcessedEvents 实例。
//
//	pe := outbox.NewProcessedEvents(db,
//	    outbox.WithConsumerRetryConfig(cfg),
//	    outbox.WithConsumerMetrics(cm),
//	)
func NewProcessedEvents(db *sql.DB, opts ...ProcessedEventsOption) *ProcessedEvents {
	pe := &ProcessedEvents{
		db:       db,
		table:    "processed_events",
		dlqTable: "consumer_dead_letter",
		retryCfg: ConsumerRetryConfig{
			MaxAttempts: 5,
			BaseDelay:   1 * time.Second,
			MaxDelay:    30 * time.Second,
		},
	}
	for _, opt := range opts {
		opt(pe)
	}
	if !pkgdb.ValidTableName.MatchString(pe.table) {
		panic("outbox: invalid processed_events table name: " + pe.table)
	}
	if !pkgdb.ValidTableName.MatchString(pe.dlqTable) {
		panic("outbox: invalid dead letter table name: " + pe.dlqTable)
	}
	if err := pe.retryCfg.validate(); err != nil {
		panic("outbox: invalid consumer retry config: " + err.Error())
	}
	return pe
}

// IsProcessed 检查事件是否已被成功处理。
func (pe *ProcessedEvents) IsProcessed(ctx context.Context, eventID string) (bool, error) {
	query := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE event_id = ?", pe.table)
	var count int
	if err := pe.db.QueryRowContext(ctx, query, eventID).Scan(&count); err != nil {
		return false, fmt.Errorf("outbox: query processed event %s: %w", eventID, err)
	}
	return count > 0, nil
}

// MarkProcessed 在事务中将事件标记为已处理。
// event_id 已存在（重复投递/并发消费）时视为幂等成功，返回 nil。
func (pe *ProcessedEvents) MarkProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) error {
	if eventID == "" {
		return fmt.Errorf("outbox: MarkProcessed: eventID is empty")
	}
	if eventType == "" {
		return fmt.Errorf("outbox: MarkProcessed: eventType is empty")
	}
	query := fmt.Sprintf("INSERT INTO %s (event_id, event_type) VALUES (?, ?)", pe.table)
	_, err := tx.ExecContext(ctx, query, eventID, eventType)
	if err != nil {
		if isDuplicateKeyError(err) {
			return nil
		}
		return fmt.Errorf("outbox: mark processed event(ID:%s) failed: %w", eventID, err)
	}
	return nil
}

// cleanupBatchSize 是 CleanupProcessedEvents 每批删除的行数，避免大表单次 DELETE 长时间持锁。
const cleanupBatchSize = 1000

// CleanupProcessedEvents 分批删除超过 retention 的已处理事件记录，避免大表单次 DELETE 长时间持锁。
func (pe *ProcessedEvents) CleanupProcessedEvents(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().Add(-retention)
	var totalAffected int64
	for {
		query := fmt.Sprintf("DELETE FROM %s WHERE processed_at < ? LIMIT %d", pe.table, cleanupBatchSize)
		result, err := pe.db.ExecContext(ctx, query, cutoff)
		if err != nil {
			return totalAffected, fmt.Errorf("outbox: cleanup processed events: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return totalAffected, fmt.Errorf("outbox: get rows affected: %w", err)
		}
		totalAffected += n
		if n < cleanupBatchSize {
			break
		}
	}
	return totalAffected, nil
}

// Retry 按 service 级别的重试策略执行 fn（指数退避 + 日志 + 指标）。
// topic 和 consumerGroup 为消息级别参数，用作 kafka_dlq_total 指标 label。
//
// fn 返回 nil 视为成功；全部尝试失败后自动 WARN + 递增 kafka_dlq_total，
// 返回 RetryExhaustedError。调用方应在拿到此错误后写入死信表。
func (pe *ProcessedEvents) Retry(ctx context.Context, topic, consumerGroup string, fn func(context.Context) error) error {
	err := retryWithBackoff(ctx, pe.retryCfg, fn)
	if err != nil {
		if ree, ok := errors.AsType[RetryExhaustedError](err); ok {
			logger.L().Warn("kafka consume retry exhausted",
				zap.Int("attempts", ree.RetryCount()),
				zap.Error(ree.Unwrap()),
			)
			if pe.metrics != nil {
				pe.metrics.KafkaDLQTotal.WithLabelValues(consumerGroup, topic).Inc()
			}
		}
	}
	return err
}

// MoveToDeadLetter 将消费重试耗尽的消息写入 service 级别的死信表。
func (pe *ProcessedEvents) MoveToDeadLetter(
	ctx context.Context, tx *sql.Tx,
	eventID, eventType, topic, consumerGroup string,
	payload json.RawMessage, traceContext json.RawMessage,
	retryCount int, lastErr error,
) error {
	errMsg := ""
	if lastErr != nil {
		errMsg = lastErr.Error()
	}

	query := fmt.Sprintf(
		`INSERT INTO %s (id, event_id, event_type, topic, consumer_group,
			payload, error_message, trace_context, retry_count, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NOW(3))`,
		pe.dlqTable,
	)
	_, err := tx.ExecContext(ctx, query,
		uuid.NewString(), eventID, eventType, topic, consumerGroup,
		payload, errMsg, traceContext, retryCount,
	)
	if err != nil {
		return fmt.Errorf("outbox: move to consumer dead letter (event:%s): %w", eventID, err)
	}
	return nil
}

// RetryExhaustedError 表示重试耗尽。
type RetryExhaustedError struct {
	attempts int
	lastErr  error
}

// RetryCount 返回实际尝试次数。
func (re RetryExhaustedError) RetryCount() int { return re.attempts }

func (re RetryExhaustedError) Error() string {
	if re.lastErr == nil {
		return fmt.Sprintf("consume retry exhausted (%d attempts)", re.attempts)
	}
	return fmt.Sprintf("consume retry exhausted (%d attempts), last error: %s", re.attempts, re.lastErr)
}

func (re RetryExhaustedError) Unwrap() error { return re.lastErr }

// retryWithBackoff 按指数退避重试 fn，最多尝试 cfg.MaxAttempts 次。
func retryWithBackoff(ctx context.Context, cfg ConsumerRetryConfig, fn func(context.Context) error) error {
	var err error
	for i := range cfg.MaxAttempts {
		if err = fn(ctx); err == nil {
			return nil
		}
		if i < cfg.MaxAttempts-1 {
			delay := computeNextDelay(i+1, cfg.BaseDelay, cfg.MaxDelay)
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return RetryExhaustedError{attempts: cfg.MaxAttempts, lastErr: err}
}
