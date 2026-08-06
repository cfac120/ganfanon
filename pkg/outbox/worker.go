package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Worker 是 Outbox 发布端 Worker，负责轮询 outbox 表、投递 Kafka、重试与死信处理。
// 日志通过 pkg/logger 的全局 logger.L() 输出。
// 测试时通过 sarama.MockBroker（真实 TCP）验证序列化→Kafka 完整链路。
type Worker struct {
	db         *sql.DB
	producer   sarama.SyncProducer
	serializer EventSerializer
	cfg        WorkerConfig
	metrics    *ProducerMetrics
	pollCycle  int // poll 累计轮次，用于控制 PendingCount gauge 的刷新频率
}

// NewWorker 创建 Outbox Worker。
// cfg.MetricsReg 为 nil 时默认使用 prometheus.DefaultRegisterer。
//
// serializer 为 *DefaultSerializer 时，调用方需在传入前调用
// serializer.SetTraceInjector(InjectTraceHeader) 注入 W3C trace context
// 传播函数；否则 trace 注入默认为 noop，Kafka 消息不带 trace header。
func NewWorker(db *sql.DB, serializer EventSerializer, cfg WorkerConfig) (*Worker, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	saraCfg := sarama.NewConfig()
	kafkaVersion, err := sarama.ParseKafkaVersion(cfg.KafkaVersion)
	if err != nil {
		return nil, fmt.Errorf("outbox: parse kafka version %q: %w", cfg.KafkaVersion, err)
	}
	saraCfg.Version = kafkaVersion
	saraCfg.Producer.Return.Successes = true
	saraCfg.Producer.RequiredAcks = sarama.WaitForAll
	saraCfg.Producer.Compression = sarama.CompressionSnappy
	saraCfg.Producer.Idempotent = true
	saraCfg.Producer.Timeout = 5 * time.Second
	saraCfg.Net.MaxOpenRequests = 1

	producer, err := sarama.NewSyncProducer(cfg.KafkaBrokers, saraCfg)
	if err != nil {
		return nil, fmt.Errorf("outbox: create kafka producer: %w", err)
	}

	return &Worker{
		db:         db,
		producer:   producer,
		serializer: serializer,
		cfg:        cfg,
		metrics:    NewProducerMetrics(cfg.MetricsReg),
	}, nil
}

// Start 启动 Worker 的轮询—投递循环，ctx 用于接收外部取消信号。
// 返回的 shutdown 函数用于优雅关闭：取消循环并等待退出，timeout 为最长等待时间。
// 调用方应在进程退出前调用 shutdown。
//
//	shutdown := w.Start(ctx)
//	defer shutdown(30 * time.Second)
func (w *Worker) Start(ctx context.Context) func(timeout time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var shutdownOnce sync.Once

	go func() {
		defer close(done)

		ticker := time.NewTicker(w.cfg.PollInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				records, err := w.poll(ctx)
				if err != nil {
					logger.L().Warn("outbox poll failed", zap.Error(err))
					continue
				}
				consecutiveFailures := 0
				for _, record := range records {
					select {
					case <-ctx.Done():
						return
					default:
					}
					// 多实例部署时原子认领，未抢到的记录由其他实例处理（防重复投递）
					claimed, err := w.claim(ctx, record.ID)
					if err != nil {
						logger.L().Warn("outbox claim failed",
							zap.String("id", record.ID), zap.Error(err))
						continue
					}
					if !claimed {
						continue
					}
					if err := w.publishToKafka(record); err != nil {
						w.handlePublishError(ctx, record, err)
						// Kafka 故障时避免批内串行阻塞（100 条 × 超时），
						// 连续失败即放弃本批，剩余记录下一轮 poll 重试
						consecutiveFailures++
						if consecutiveFailures >= maxConsecutiveSendFailures {
							logger.L().Warn("outbox aborting batch after consecutive send failures",
								zap.Int("failures", consecutiveFailures))
							break
						}
						continue
					}
					consecutiveFailures = 0
					if err := w.markPublished(ctx, record.ID, record.EventType); err != nil {
						logger.L().Warn("outbox mark published failed",
							zap.String("id", record.ID), zap.Error(err))
					}
				}
			}
		}
	}()

	return func(timeout time.Duration) {
		shutdownOnce.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(timeout):
				logger.L().Warn("outbox worker shutdown timed out",
					zap.Duration("timeout", timeout))
			}
			if w.producer != nil {
				if err := w.producer.Close(); err != nil {
					logger.L().Warn("outbox failed to close producer", zap.Error(err))
				}
			}
		})
	}
}

// poll 查询 outbox 表中待投递的记录。
func (w *Worker) poll(ctx context.Context) ([]*OutboxRecord, error) {
	w.pollCycle++
	start := time.Now()
	defer func() {
		w.metrics.PollDurationSeconds.WithLabelValues(w.serializer.Topic()).Observe(time.Since(start).Seconds())
	}()
	query := fmt.Sprintf(
		`SELECT id, aggregate_id, event_type, payload, delivery_attempts, trace_context,
		        created_at, published_at, next_retry_at
		 FROM %s
		 WHERE published_at IS NULL
		   AND (next_retry_at IS NULL OR next_retry_at <= NOW())
		 ORDER BY created_at ASC
		 LIMIT ?`,
		w.cfg.TableName,
	)
	rows, err := w.db.QueryContext(ctx, query, w.cfg.BatchSize)
	if err != nil {
		return nil, fmt.Errorf("outbox poll query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var records []*OutboxRecord
	for rows.Next() {
		r := &OutboxRecord{}
		if err := rows.Scan(
			&r.ID, &r.AggregateID, &r.EventType, &r.Payload,
			&r.DeliveryAttempts, &r.TraceContext,
			&r.CreatedAt, &r.PublishedAt, &r.NextRetryAt,
		); err != nil {
			return nil, fmt.Errorf("outbox poll scan: %w", err)
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("outbox poll rows: %w", err)
	}

	// 刷新待投递 gauge：每 10 轮 poll 执行一次 COUNT，减少 DB 查询频率。
	// 失败不阻断主流程，仅降级为指标缺失。
	if w.pollCycle%10 == 1 {
		var pending int64
		countQuery := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE published_at IS NULL`, w.cfg.TableName)
		if err := w.db.QueryRowContext(ctx, countQuery).Scan(&pending); err != nil {
			logger.L().Warn("outbox pending count query failed", zap.Error(err))
		} else {
			w.metrics.PendingCount.WithLabelValues(w.serializer.Topic()).Set(float64(pending))
		}
	}

	return records, nil
}

// claimTTL 是认领有效期：Worker 在投递前崩溃时，被认领的记录最迟在此时间后
// 重新对其他实例可见（等价于 at-least-once 的可见性超时）。
const claimTTL = 5 * time.Minute

// maxConsecutiveSendFailures 是批内熔断阈值：连续投递失败达到该值即放弃本批
// 剩余记录，避免 Kafka 故障期间 BatchSize × Producer.Timeout 的串行阻塞拖垮优雅关闭。
const maxConsecutiveSendFailures = 3

// claim 以原子 UPDATE 认领一条待投递记录（多实例部署防重复投递，替代
// SELECT ... FOR UPDATE SKIP LOCKED 的长事务方案）。
//
// 原理：将 next_retry_at 推迟到 claimTTL 后，其他实例的 poll 条件
// (next_retry_at IS NULL OR next_retry_at <= NOW()) 不再匹配该记录；
// WHERE 子句复述 poll 条件保证只有一个实例能更新成功（RowsAffected=1）。
// 投递成功后 markPublished 清除 next_retry_at；失败由 handlePublishError
// 覆盖为真实重试时间；Worker 崩溃则记录最迟 claimTTL 后重新可见。
func (w *Worker) claim(ctx context.Context, id string) (bool, error) {
	deadline := time.Now().Add(claimTTL)
	query := fmt.Sprintf(
		`UPDATE %s SET next_retry_at = ?
		 WHERE id = ? AND published_at IS NULL
		   AND (next_retry_at IS NULL OR next_retry_at <= NOW())`,
		w.cfg.TableName,
	)
	res, err := w.db.ExecContext(ctx, query, deadline, id)
	if err != nil {
		return false, fmt.Errorf("outbox claim %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("outbox claim rows affected %s: %w", id, err)
	}
	return n == 1, nil
}

// publishToKafka 序列化并投递单条记录到 Kafka。
func (w *Worker) publishToKafka(record *OutboxRecord) error {
	msg, err := w.serializer.Serialize(record)
	if err != nil {
		return fmt.Errorf("serialize: %w", err)
	}
	if _, _, err := w.producer.SendMessage(msg); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// markPublished 标记记录为已发布，递增 PublishedTotal 指标。
// 使用乐观锁（AND published_at IS NULL）防止多实例并发时重复投递：
// 若另一实例已抢先标记，RowsAffected=0，静默跳过不递增指标。
func (w *Worker) markPublished(ctx context.Context, id, eventType string) error {
	query := fmt.Sprintf(
		`UPDATE %s SET published_at = NOW(), next_retry_at = NULL WHERE id = ? AND published_at IS NULL`,
		w.cfg.TableName,
	)
	result, err := w.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("mark published %s: %w", id, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("outbox: get rows affected after mark published %s: %w", id, err)
	}
	if n == 0 {
		return nil // 已被另一实例标记，跳过
	}
	w.metrics.PublishedTotal.WithLabelValues(w.serializer.Topic(), w.resolveEventType(eventType)).Inc()
	return nil
}

// handlePublishError 处理投递失败。O6/O7/O8 实现重试与死信逻辑。
func (w *Worker) handlePublishError(ctx context.Context, record *OutboxRecord, err error) {
	w.metrics.PublishErrorsTotal.WithLabelValues(
		w.serializer.Topic(), w.resolveEventType(record.EventType),
	).Inc()

	logger.L().Warn("outbox publish failed",
		zap.String("id", record.ID),
		zap.String("event_type", record.EventType),
		zap.Int("attempt", record.DeliveryAttempts+1),
		zap.Error(err),
	)
	// O7: compute next retry, persist to DB, or move to dead letter
	// 第 1 次失败（DeliveryAttempts=0）对应第 1 次重试，延迟应为 base × 2^0
	nextRetry := time.Now().Add(computeNextDelay(
		record.DeliveryAttempts+1, w.cfg.BaseRetryDelay, w.cfg.MaxRetryDelay,
	))
	record.NextRetryAt = sql.NullTime{Time: nextRetry, Valid: true}
	record.DeliveryAttempts++
	if record.DeliveryAttempts >= w.cfg.MaxAttempts {
		if dlqErr := w.moveToDeadLetter(ctx, *record, err); dlqErr != nil {
			topic := w.serializer.Topic()
			w.metrics.DeadLetterErrorsTotal.WithLabelValues(topic, w.resolveEventType(record.EventType)).Inc()
			logger.L().Error("outbox move to dead letter failed",
				zap.String("id", record.ID),
				zap.String("event_type", record.EventType),
				zap.Int("attempts", record.DeliveryAttempts),
				zap.Error(dlqErr),
			)
			// 持久化 delivery_attempts 防止下次 poll 继续尝试投递，延迟 dlqFallbackDelay 后重试 DLQ 移入
			persistQuery := fmt.Sprintf(
				`UPDATE %s SET delivery_attempts = ?, next_retry_at = NOW() + INTERVAL %d SECOND WHERE id = ?`,
				w.cfg.TableName, int(dlqFallbackDelay.Seconds()),
			)
			if _, dbErr := w.db.ExecContext(ctx, persistQuery, record.DeliveryAttempts, record.ID); dbErr != nil {
				logger.L().Warn("outbox persist attempts after dlq failure failed",
					zap.String("id", record.ID), zap.Error(dbErr),
				)
			}
		}
		return
	}

	// 持久化重试状态到 DB，下次 poll 通过 next_retry_at <= NOW() 条件匹配
	updateQuery := fmt.Sprintf(
		`UPDATE %s SET delivery_attempts = ?, next_retry_at = ? WHERE id = ?`,
		w.cfg.TableName,
	)
	if _, dbErr := w.db.ExecContext(ctx, updateQuery, record.DeliveryAttempts, record.NextRetryAt.Time, record.ID); dbErr != nil {
		logger.L().Warn("outbox retry state update failed",
			zap.String("id", record.ID), zap.Error(dbErr),
		)
	}
}

func (w *Worker) moveToDeadLetter(ctx context.Context, record OutboxRecord, lastErr error) error {
	err := db.WithTx(ctx, w.db, func(tx *sql.Tx) error {
		id := uuid.NewString()
		errMsg := lastErr.Error()
		insertQuery := fmt.Sprintf(
			`INSERT INTO %s (id, original_id, aggregate_id, event_type, payload,
				delivery_attempts, trace_context, error_message, original_created_at, moved_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())`,
			w.cfg.DeadLetterTableName,
		)
		_, err := tx.ExecContext(ctx, insertQuery, id,
			record.ID, record.AggregateID, record.EventType, record.Payload, record.DeliveryAttempts,
			record.TraceContext, errMsg, record.CreatedAt,
		)
		if err != nil {
			if !isDuplicateKeyError(err) {
				return err
			}
			// original_id 重复：上次 moveToDeadLetter 事务在 INSERT 成功后 DELETE 失败回滚，
			// DLQ 条目已存在但 outbox 行未删除。继续执行 DELETE 完成幂等清理。
		}

		deleteQuery := fmt.Sprintf(`DELETE FROM %s WHERE id = ?`, w.cfg.TableName)
		_, err = tx.ExecContext(ctx, deleteQuery, record.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("outbox: move outbox message to dead letter failed: %w", err)
	}
	topic := w.serializer.Topic()
	w.metrics.DeadLetterTotal.WithLabelValues(topic, w.resolveEventType(record.EventType)).Inc()
	logger.L().Warn("outbox message moved to dead letter",
		zap.String("id", record.ID),
		zap.String("event_type", record.EventType),
		zap.Error(lastErr),
	)
	return nil
}

// resolveEventType 将 record.EventType (PascalCase) 解析为对外传输格式作为指标标签。
// 若 serializer 实现了 EventTypeMapper 接口，使用映射后的值；否则 fallback 为原值。
func (w *Worker) resolveEventType(pascalCase string) string {
	if mapper, ok := w.serializer.(EventTypeMapper); ok {
		return mapper.MapEventType(pascalCase)
	}
	return pascalCase
}

// isDuplicateKeyError 检测重复键错误。
// 优先对 go-sql-driver/mysql 做类型断言（1062 ER_DUP_ENTRY），
// 其他驱动 fallback 为字符串匹配。
func isDuplicateKeyError(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1062
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate") ||
		strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key")
}

// dlqFallbackDelay 是 moveToDeadLetter 失败后，为避免 Worker 立即重试而设置的兜底延迟。
const dlqFallbackDelay = 1 * time.Hour
