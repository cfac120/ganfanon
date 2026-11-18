package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/google/uuid"
)

// OutboxRecord — outbox 表行对应的 Go 结构体。
// event_type 存储 PascalCase，Kafka header 中转换为 dot.case。
// db tag 供 db.ScanRows 按列名映射（worker.go poll 的查询路径），列序无关。
type OutboxRecord struct {
	ID               string          `db:"id"`
	AggregateID      string          `db:"aggregate_id"`
	EventType        string          `db:"event_type"`
	Payload          json.RawMessage `db:"payload"`
	DeliveryAttempts int             `db:"delivery_attempts"`
	TraceContext     json.RawMessage `db:"trace_context"`
	CreatedAt        time.Time       `db:"created_at"`
	PublishedAt      sql.NullTime    `db:"published_at"`
	NextRetryAt      sql.NullTime    `db:"next_retry_at"`
}

// InsertRecord 在事务中写入一条 outbox 记录。
// record.ID 为空时自动生成 UUID；record.TraceContext 为空时自动从 ctx 提取 W3C trace context。
// delivery_attempts 固定为 0，published_at / next_retry_at 为 NULL（待投递）。
//
// 注意：此函数会突变 *OutboxRecord（填充 ID 和 TraceContext 字段）。
// created_at 由 SQL NOW(3) 写入，不回填到 record.CreatedAt。
// 调用方不应将同一 *OutboxRecord 复用于多次 InsertRecord 调用。
func InsertRecord(ctx context.Context, tx *sql.Tx, table string, record *OutboxRecord) error {
	return insertRecord(ctx, tx, table, record, false)
}

// InsertRecordWithCreatedAt 在事务中重插历史记录，并保留 record.CreatedAt。
// 仅供死信重放等必须维持原聚合顺序的调用方使用；普通发布应使用 InsertRecord。
func InsertRecordWithCreatedAt(ctx context.Context, tx *sql.Tx, table string, record *OutboxRecord) error {
	if record == nil {
		return fmt.Errorf("outbox: InsertRecordWithCreatedAt: record is nil")
	}
	if record.CreatedAt.IsZero() {
		return fmt.Errorf("outbox: InsertRecordWithCreatedAt: created_at is zero")
	}
	return insertRecord(ctx, tx, table, record, true)
}

func insertRecord(ctx context.Context, tx *sql.Tx, table string, record *OutboxRecord, preserveCreatedAt bool) error {
	if table == "" {
		return fmt.Errorf("outbox: InsertRecord: table name is empty")
	}
	if !db.ValidTableName(table) {
		return fmt.Errorf("outbox: InsertRecord: invalid table name %q", table)
	}
	if record == nil {
		return fmt.Errorf("outbox: InsertRecord: record is nil")
	}
	if record.AggregateID == "" {
		return fmt.Errorf("outbox: InsertRecord: aggregate ID is empty")
	}
	if record.EventType == "" {
		return fmt.Errorf("outbox: InsertRecord: event type is empty")
	}
	if len(record.Payload) == 0 {
		return fmt.Errorf("outbox: InsertRecord: payload is empty")
	}

	if record.ID == "" {
		record.ID = uuid.NewString()
	}
	if record.TraceContext == nil {
		record.TraceContext = TraceContextFromCtx(ctx)
	}

	createdAtExpr := "NOW(3)"
	args := []any{record.ID, record.AggregateID, record.EventType, record.Payload, record.TraceContext}
	if preserveCreatedAt {
		createdAtExpr = "?"
		args = append(args, record.CreatedAt.UTC())
	}
	query := fmt.Sprintf(
		`INSERT INTO %s (id, aggregate_id, event_type, payload, delivery_attempts, trace_context, created_at)
		 VALUES (?, ?, ?, ?, 0, ?, %s)`,
		table, createdAtExpr,
	)
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("outbox: insert record %s: %w", record.ID, err)
	}
	return nil
}

// EventTypeMapper — 可选接口，将 PascalCase event_type 映射为对外传输格式（如 dot.case）。
// 实现此接口的 EventSerializer 可使 Worker 以映射后的格式记录指标标签。
type EventTypeMapper interface {
	MapEventType(pascalCase string) string
}

// EventSerializer — 事件序列化接口。各服务注入自定义实现。
type EventSerializer interface {
	Topic() string
	Serialize(record *OutboxRecord) (*sarama.ProducerMessage, error)
}

// DefaultSerializer — EventSerializer 的默认实现。
// 支持 event_type 双轨制映射（PascalCase → dot.case）和 W3C trace context 注入。
//
// 并发约束：traceInjector / eventTypeMap 无同步保护，只允许在 Worker 启动
// （NewWorker/Start）之前配置；启动之后再调用 SetTraceInjector /
// DisableTraceInjection 会与投递 goroutine 的 Serialize 构成数据竞争。
type DefaultSerializer struct {
	topic         string
	eventTypeMap  map[string]string
	traceInjector func(json.RawMessage, []sarama.RecordHeader) []sarama.RecordHeader
}

// NewDefaultSerializer 创建 DefaultSerializer。
// traceInjector 默认 = InjectTraceHeader：无条件注入 W3C traceparent/tracestate，
// 构造即生效，消除「调用方漏注入 → 链路静默断裂」的契约陷阱；
// 确需关闭 trace 注入时显式调用 DisableTraceInjection。
//
// topic 必须非空，否则构造时 panic（调用方编程错误）。
func NewDefaultSerializer(topic string, eventTypeMap map[string]string) *DefaultSerializer {
	if topic == "" {
		panic("outbox: NewDefaultSerializer: topic must not be empty")
	}
	if eventTypeMap == nil {
		eventTypeMap = make(map[string]string)
	}
	return &DefaultSerializer{
		topic:         topic,
		eventTypeMap:  eventTypeMap,
		traceInjector: InjectTraceHeader,
	}
}

// SetTraceInjector 覆盖 trace header 注入函数；传 nil 恢复为默认的 InjectTraceHeader。
// 仅可在 Worker 启动前调用（见 DefaultSerializer 并发约束），启动后调用与
// 投递 goroutine 构成数据竞争。
func (s *DefaultSerializer) SetTraceInjector(fn func(json.RawMessage, []sarama.RecordHeader) []sarama.RecordHeader) {
	if fn == nil {
		fn = InjectTraceHeader
	}
	s.traceInjector = fn
}

// MapEventType 实现 EventTypeMapper 接口，将 PascalCase 事件类型映射为对外格式。
// 未找到映射时 fallback 为原值。
func (s *DefaultSerializer) MapEventType(pascalCase string) string {
	if mapped, ok := s.eventTypeMap[pascalCase]; ok {
		return mapped
	}
	return pascalCase
}

// DisableTraceInjection 显式关闭 Kafka 消息的 W3C trace header 注入。
// 默认已开启，仅确不需传播的服务调用本方法。
// 仅可在 Worker 启动前调用（见 DefaultSerializer 并发约束），启动后调用与
// 投递 goroutine 构成数据竞争。
func (s *DefaultSerializer) DisableTraceInjection() {
	s.traceInjector = func(_ json.RawMessage, h []sarama.RecordHeader) []sarama.RecordHeader { return h }
}

func (s *DefaultSerializer) Topic() string {
	return s.topic
}

func (s *DefaultSerializer) MessageKey(record *OutboxRecord) string {
	return record.AggregateID
}

// Serialize 将 OutboxRecord 序列化为 sarama.ProducerMessage。
// ① 查映射表转换 event_type（未找到 fallback 为 PascalCase 原值）
// ② 构造 Kafka headers（event_type + traceInjector 注入 trace）
// ③ json.Marshal(payload) 为 Value
// ④ 返回 *sarama.ProducerMessage
func (s *DefaultSerializer) Serialize(record *OutboxRecord) (*sarama.ProducerMessage, error) {
	// ① event_type 双轨制映射（查表 + fallback 口径同 MapEventType）
	kafkaEventType := s.MapEventType(record.EventType)

	// ② 构造 Kafka headers
	headers := []sarama.RecordHeader{
		{Key: []byte("event_type"), Value: []byte(kafkaEventType)},
	}
	headers = s.traceInjector(record.TraceContext, headers)

	// ③ 构造并返回 ProducerMessage（Payload 已是合法 JSON，无需再次 Marshal）
	return &sarama.ProducerMessage{
		Topic:   s.topic,
		Key:     sarama.StringEncoder(s.MessageKey(record)),
		Value:   sarama.ByteEncoder(record.Payload),
		Headers: headers,
	}, nil
}
