package model

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ProcessedEvent 是 Kafka 消费端幂等行（N37 / OB7 的 MongoDB 等效）。
// 以 event_id 唯一索引为键，处理成功后插入；TTL 7 天由索引承担（OB7 ③）。
type ProcessedEvent struct {
	ID          bson.ObjectID `bson:"_id,omitempty"`
	EventID     string        `bson:"event_id"`
	EventType   string        `bson:"event_type"`
	ProcessedAt time.Time     `bson:"processed_at"`
}

// DeadLetter 是消费死信行（N37 / OR20 ④ 的 MongoDB 等效 consumer_dead_letter）。
//
// ID 为应用层生成的 UUID v4（即文档 _id，GC27）——列表与重放端点的 {id} 取该 UUID，
// 不是 ObjectId hex。Payload 落为**子文档**（事件 JSON 的 MongoDB 等效形态，同 MySQL 侧
// JSON 列——OR20 ④「payload JSON」），重放回灌 handler；TraceContext 落为 W3C JSON 子文档
// （{"traceparent","tracestate"}，同 pkg/outbox 的 trace_context；无链路为 nil）。
// 两列以 any 承接：新行解码为 bson.M，2026-11-26 之前的存量行为文本串——
// 由 service 归一为 JSON 值下发。
// ErrorMessage 保存最后一次错误的原始文本，与 Payload 分开存储，供运维排障；
// event_id 唯一索引保证重投不新增行。
type DeadLetter struct {
	ID            string    `bson:"_id"`
	EventID       string    `bson:"event_id"`
	EventType     string    `bson:"event_type"`
	Topic         string    `bson:"topic"`
	ConsumerGroup string    `bson:"consumer_group"`
	Payload       any       `bson:"payload"`
	ErrorMessage  *string   `bson:"error_message"`
	TraceContext  any       `bson:"trace_context"`
	RetryCount    int       `bson:"retry_count"`
	CreatedAt     time.Time `bson:"created_at"`
}
