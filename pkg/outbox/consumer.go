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
	"go.opentelemetry.io/otel/codes"
	"go.uber.org/zap"
)

// ProcessedEvents 管理 Kafka 消费端幂等去重、重试与死信。
// 封装 processed_events 表的查询与写入。
//
// 框架闭环入口为 Process：去重判定 → handler 逐次独立事务重试 →
// 成功另起小事务 MarkProcessed / 耗尽另起小事务写 consumer_dead_letter，
// commit 时序（仅两类终态返回 nil：已标记 / 已落死信）由调用方围绕
// 单一返回值组织，各服务不再自行拼装。
//
// retryCfg、metrics、dlqTable 为 service 级别共享配置；
// topic 和 consumerGroup 为消息级别参数，通过 Process / Retry / MoveToDeadLetter 传入。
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
// 逐字段合并：cfg 中的零值字段保留默认配置（maxAttempts=5, baseDelay=1s, maxDelay=30s），
// 非零字段覆盖默认值。传入零值 ConsumerRetryConfig{} 等价于不传此选项。
func WithConsumerRetryConfig(cfg ConsumerRetryConfig) ProcessedEventsOption {
	return func(pe *ProcessedEvents) {
		if cfg.maxAttempts > 0 {
			pe.retryCfg.maxAttempts = cfg.maxAttempts
		}
		if cfg.baseDelay > 0 {
			pe.retryCfg.baseDelay = cfg.baseDelay
		}
		if cfg.maxDelay > 0 {
			pe.retryCfg.maxDelay = cfg.maxDelay
		}
	}
}

// WithConsumerMetrics 注入消费端指标。nil 时跳过指标上报。
func WithConsumerMetrics(m *ConsumerMetrics) ProcessedEventsOption {
	return func(pe *ProcessedEvents) { pe.metrics = m }
}

// NewProcessedEvents 创建 ProcessedEvents 实例。
// 装配期错误（nil db、非法表名、非法重试配置）fail-fast 返回 error，
// 与 NewWorker 的口径一致。
//
//	pe, err := outbox.NewProcessedEvents(db,
//	    outbox.WithConsumerRetryConfig(cfg),
//	    outbox.WithConsumerMetrics(cm),
//	)
func NewProcessedEvents(db *sql.DB, opts ...ProcessedEventsOption) (*ProcessedEvents, error) {
	if db == nil {
		return nil, fmt.Errorf("outbox: NewProcessedEvents: db is nil")
	}
	pe := &ProcessedEvents{
		db:       db,
		table:    "processed_events",
		dlqTable: "consumer_dead_letter",
		retryCfg: ConsumerRetryConfig{
			maxAttempts: 5,
			baseDelay:   1 * time.Second,
			maxDelay:    30 * time.Second,
		},
	}
	for _, opt := range opts {
		opt(pe)
	}
	if !pkgdb.ValidTableName(pe.table) {
		return nil, fmt.Errorf("outbox: invalid processed_events table name: %s", pe.table)
	}
	if !pkgdb.ValidTableName(pe.dlqTable) {
		return nil, fmt.Errorf("outbox: invalid dead letter table name: %s", pe.dlqTable)
	}
	if err := pe.retryCfg.validate(); err != nil {
		return nil, fmt.Errorf("outbox: invalid consumer retry config: %w", err)
	}
	return pe, nil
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

// ClaimProcessed 在 handler 事务内认领事件，返回「是否首次认领」。
//
// 与 MarkProcessed 同表、同 DDL 源（ProcessedEventsTableDDL / WithTable 的表名口径），
// 区别在语义与用途：
//   - MarkProcessed 是框架在 handler 事务提交**之后**用小事务落的终态标记（重复键幂等容忍）；
//   - 本方法供「业务副作用自身没有 DB 唯一约束兜底」的消费方，把去重行与业务写入压进
//     **同一个事务**——避免「handler 事务已提交、markProcessedTx 未落、offset 未提交、
//     重投后二次执行」的窗口。
//
// 实现取 `INSERT … ON DUPLICATE KEY UPDATE event_id=event_id`：重复键时显式写回原值，
// MySQL 判定「行未变化」返回 RowsAffected=0，故 1 = 首次认领、0 = 已被认领。
// 不得改用普通 INSERT 再判 1062——那要求在同一事务内吞掉语句级错误，调用方难以区分
// 「已被认领」与「真失败」。认领行随事务回滚一并消失（与 handler 同生共死），
// Process 的逐次独立事务重试因此不会产生永久认领。
//
// tx 必须由调用方（RunTx 或业务事务）提供且非 nil：ProcessParams.RunTx 允许收到 nil tx
// （handler 自管连接的形态，见其文档），此时本方法返回 error 而不是 panic。
func (pe *ProcessedEvents) ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error) {
	if eventID == "" {
		return false, fmt.Errorf("outbox: ClaimProcessed: eventID is empty")
	}
	if eventType == "" {
		return false, fmt.Errorf("outbox: ClaimProcessed: eventType is empty")
	}
	if tx == nil {
		return false, fmt.Errorf("outbox: ClaimProcessed: tx is nil")
	}
	query := fmt.Sprintf(
		"INSERT INTO %s (event_id, event_type) VALUES (?, ?) ON DUPLICATE KEY UPDATE event_id=event_id",
		pe.table,
	)
	res, err := tx.ExecContext(ctx, query, eventID, eventType)
	if err != nil {
		return false, fmt.Errorf("outbox: claim processed event(ID:%s) failed: %w", eventID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("outbox: claim processed event(ID:%s) rows affected: %w", eventID, err)
	}
	return n == 1, nil
}

// cleanupBatchSize 是 CleanupProcessedEvents 每批删除的行数，避免大表单次 DELETE 长时间持锁。
const cleanupBatchSize = 1000

// CleanupProcessedEvents 分批删除超过 retention 的已处理事件记录，避免大表单次 DELETE 长时间持锁。
//
// 触发责任：消费端框架没有轮询循环，本方法**不由框架自动调用**——
// 由各消费服务自行按周期调用（每批消费完成后或定时器，retention 传 7*24h 与
// Kafka topic 保留期对齐）。幂等、无需 leader 选举，可多副本并发调用。
//
// 截止点由 **DB 侧时钟**折算（与 Worker.cleanupPublished 同构，即
// `NOW() - INTERVAL 7 DAY` 口径）：processed_events 是消费端**幂等去重**表，
// Pod 时钟快于 DB 会让去重标记提前消失，Kafka 保留期内的 at-least-once 重投
// 将不再被去重、handler 二次执行（重复业务副作用）。
// 单位取 MICROSECOND（与 DATETIME(3) 的毫秒精度对齐）。
func (pe *ProcessedEvents) CleanupProcessedEvents(ctx context.Context, retention time.Duration) (int64, error) {
	// query 循环外构造一次（与 Worker.cleanupPublished 同构），免每批一次 Sprintf 分配
	query := fmt.Sprintf(
		"DELETE FROM %s WHERE processed_at < DATE_SUB(NOW(3), INTERVAL ? MICROSECOND) LIMIT %d",
		pe.table, cleanupBatchSize)
	var totalAffected int64
	for {
		result, err := pe.db.ExecContext(ctx, query, retention.Microseconds())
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

// ProcessParams 描述一次消费闭环的消息元数据与事务载体。
//
//   - EventID：事件 payload 顶层 event_id 字段
//   - EventType：消费侧 Kafka header / payload 中的事件类型（dot.case）
//   - RunTx：handler 的每次尝试拿到**本尝试专属事务**（失败尝试的事务随之
//     回滚丢弃，MySQL 失败语句致事务隐式回滚、不可跨尝试复用）；入参 nil
//     表示 handler 自管连接、不需要框架事务
//   - Payload / TraceContext：耗尽时随死信行落库的内容，可 nil（表列允许 NULL）
//   - Commit：框架驱动的 offset 提交闭包（「手动 commit」由框架提供的落点）——
//     服务将 sarama session 的 MarkMessage + Commit 封装于此；非 nil 时框架仅在
//     DB 终态（已标记 / 已落死信）落盘**之后**调用它，返回其 error；nil 则由调用方自行 commit
//   - OnCommitted：可选的业务成功提交后回调；仅在 handler 事务、processed 标记与
//     offset Commit 均成功后调用。去重命中、失败重试与死信路径不调用。
//   - OnDeadLetter：可选的死信终态回调；仅在重试耗尽且死信行落盘（含重复 event_id
//     幂等命中）后、offset Commit 前调用。人工重放据此识别业务仍失败；普通消费可不设。
type ProcessParams struct {
	EventID       string
	EventType     string
	Topic         string
	ConsumerGroup string
	RunTx         func(ctx context.Context, tx *sql.Tx) error
	Payload       json.RawMessage
	TraceContext  json.RawMessage
	Commit        func() error
	OnCommitted   func()
	OnDeadLetter  func(error)
}

// DirectTxRunner 把纯 handler（不接 tx）包装为 RunTx 形态，每次尝试收到 nil tx。
func DirectTxRunner(fn func(ctx context.Context) error) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, _ *sql.Tx) error { return fn(ctx) }
}

// Process 执行消费端闭环：幂等去重 → 应用层重试 → 死信落库。
//
// 流程：IsProcessed 命中 → 直接返回 nil（重复投递，调用方应 commit）；
// 否则按 ConsumerRetryConfig 指数退避重试 handler，**每次尝试一个独立事务**
// （失败尝试回滚丢弃）：
//   - 某次尝试成功 → 尝试事务提交，随后小事务 MarkProcessed（重复键幂等容忍）；
//   - 重试耗尽 → 最后一个失败尝试事务回滚，小事务写 consumer_dead_letter，
//     kafka_dlq_total 在死信行**落盘成功后**递增（计「写入
//     consumer_dead_letter」次数）。
//
// 上述两类 DB 终态落盘后，若 p.Commit 非 nil 则由框架调用它提交 offset
// （「手动 commit」的框架实现：去重/死信行与 offset 提交的先后由框架保证）。
// 返回 error 时业务尝试未落盘且未写死信，框架**不会**调用 Commit
// （handler 非瞬态错误、标记/死信写入失败、ctx 取消等）。
// 有有效父上下文时，去重、重试、终态与 Commit 共用一个 consumer span；无父不新建根 trace。
// 重试耗尽后即使死信落库并返回 nil，consumer span 仍为 Error。
// event_id / topic 缺失属入参错误，直接拒绝。
func (pe *ProcessedEvents) Process(ctx context.Context, p ProcessParams) (retErr error) {
	if p.EventID == "" {
		return fmt.Errorf("outbox: Process: EventID is empty")
	}
	if p.EventType == "" {
		return fmt.Errorf("outbox: Process: EventType is empty")
	}
	if p.Topic == "" {
		return fmt.Errorf("outbox: Process: Topic is empty")
	}
	// ConsumerGroup 必填校验：它是 consumer_dead_letter 的 NOT NULL 列，
	// 更是 kafka_dlq_total{consumer_group,topic} 的标签维度。MySQL 的 NOT NULL
	// 只挡 NULL、空串照样写入成功，故缺此校验不会有 DB 报错兜底——漏传会产出
	// consumer_group 为空串的死信行（人工重放无法判断归属消费组）与一条混排指标序列。
	if p.ConsumerGroup == "" {
		return fmt.Errorf("outbox: Process: ConsumerGroup is empty")
	}
	if p.RunTx == nil {
		return fmt.Errorf("outbox: Process: RunTx is nil")
	}
	ctx, span := StartConsumerSpan(ctx, p.Topic, p.ConsumerGroup, p.EventType)
	defer func() {
		if retErr != nil {
			span.SetStatus(codes.Error, "consumer processing failed")
		}
		span.End()
	}()

	processed, err := pe.IsProcessed(ctx, p.EventID)
	if err != nil {
		return err
	}
	if processed {
		// 去重命中：消息已处于终态，框架直接提交 offset 续消费
		return commitIfSet(p.Commit)
	}

	var attempts int
	lastErr := retryWithBackoff(ctx, pe.retryCfg, func(ctx context.Context) error {
		attempts++
		// 每次尝试独立事务：失败即回滚，不跨尝试复用（MySQL 失败语句隐式回滚事务）
		return pkgdb.WithTx(ctx, pe.db, func(tx *sql.Tx) error {
			return p.RunTx(ctx, tx)
		})
	})

	if lastErr == nil {
		if err := pe.markProcessedTx(ctx, p); err != nil {
			return err
		}
		if err := commitIfSet(p.Commit); err != nil {
			return err
		}
		if p.OnCommitted != nil {
			p.OnCommitted()
		}
		return nil
	}

	ree, exhausted := errors.AsType[RetryExhaustedError](lastErr)
	if !exhausted {
		// ctx 取消或事务层非 handler 错误：不写死信、不递增指标，调用方不 commit
		return lastErr
	}
	if attempts < pe.retryCfg.maxAttempts {
		// retryWithBackoff 同样用尽 maxAttempts 计数；保守守卫防未来改动引入部分重试即死信
		return fmt.Errorf("outbox: Process: unexpected partial retry (%d/%d attempts): %w",
			attempts, pe.retryCfg.maxAttempts, ree)
	}
	span.SetStatus(codes.Error, "consumer retry exhausted")

	logger.LFromContext(ctx).Warn("kafka consume retry exhausted, moving to dead letter",
		zap.String("event_id", p.EventID),
		zap.String("topic", p.Topic),
		zap.String("consumer_group", p.ConsumerGroup),
		zap.Int("attempts", ree.RetryCount()),
		zap.Error(ree.Unwrap()),
	)
	if err := pe.writeDLQTx(ctx, p, ree.RetryCount(), ree.Unwrap()); err != nil {
		return err // 死信未落盘：不递增指标、不提交 offset（下轮重投再判定）
	}
	if pe.metrics != nil {
		pe.metrics.KafkaDLQTotal.WithLabelValues(p.ConsumerGroup, p.Topic).Inc()
	}
	if p.OnDeadLetter != nil {
		p.OnDeadLetter(ree)
	}
	// 死信已落库 → 手动 commit 续消费，不阻塞后续消息
	return commitIfSet(p.Commit)
}

// commitIfSet 在 DB 终态落盘后调用框架提供的提交闭包；未提供时返回 nil 交调用方处理。
func commitIfSet(commit func() error) error {
	if commit == nil {
		return nil
	}
	if err := commit(); err != nil {
		return fmt.Errorf("outbox: commit offset: %w", err)
	}
	return nil
}

// markProcessedTx 用独立小事务落幂等标记（与 handler 尝试事务解耦：标记丢失
// 仅导致重投时多跑一次幂等 handler，不会丢业务变更）。
func (pe *ProcessedEvents) markProcessedTx(ctx context.Context, p ProcessParams) error {
	return pkgdb.WithTx(ctx, pe.db, func(tx *sql.Tx) error {
		return pe.MarkProcessed(ctx, tx, p.EventID, p.EventType)
	})
}

// writeDLQTx 用独立小事务落消费死信行。
func (pe *ProcessedEvents) writeDLQTx(ctx context.Context, p ProcessParams, retryCount int, lastErr error) error {
	return pkgdb.WithTx(ctx, pe.db, func(tx *sql.Tx) error {
		return pe.MoveToDeadLetter(ctx, tx, p.EventID, p.EventType, p.Topic, p.ConsumerGroup,
			p.Payload, p.TraceContext, retryCount, lastErr)
	})
}

// MoveToDeadLetter 将消费重试耗尽的消息写入 service 级别的死信表。
// 重复 event_id（同一消息在写死信与 commit 之间崩溃后重投）幂等容忍：
// 已有死信行即视为达成目标状态，返回 nil；其余写入失败正常返回 error
// （Process 路径下事务整体回滚、指标不递增）。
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
		if isDuplicateKeyError(err) {
			return nil
		}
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

// retryWithBackoff 按指数退避重试 fn，最多尝试 cfg.maxAttempts 次。
func retryWithBackoff(ctx context.Context, cfg ConsumerRetryConfig, fn func(context.Context) error) error {
	var err error
	for i := range cfg.maxAttempts {
		if err = fn(ctx); err == nil {
			return nil
		}
		if i < cfg.maxAttempts-1 {
			delay := computeNextDelay(i+1, cfg.baseDelay, cfg.maxDelay)
			// 不可停止的 time.After 会在取消后滞留至到期（≤ MaxDelay），
			// 改用可 Stop 的 Timer
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				// 保留最后一次失败原因（%w 保住 errors.Is(err, context.Canceled)）
				return fmt.Errorf("%w (last attempt: %v)", ctx.Err(), err)
			}
		}
	}
	return RetryExhaustedError{attempts: cfg.maxAttempts, lastErr: err}
}
