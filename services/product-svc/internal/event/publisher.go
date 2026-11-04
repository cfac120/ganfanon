// Package event 承载 Kafka 直发实现（OB8：无 outbox 表，发布失败仅 WARN 由调用方处置）。
package event

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/google/uuid"
)

// EventPublisher 是 coupon-events 的直发器（实现 coupon.EventPublisher 端口）。
type EventPublisher struct {
	prod  sarama.SyncProducer
	topic string
}

// NewPublisher 创建直发器（GC44 / OB10 ①：acks=all + 幂等 + Snappy 等显式参数）。
func NewPublisher(brokers []string, topic string) (*EventPublisher, error) {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Producer.RequiredAcks = sarama.WaitForAll
	cfg.Producer.Idempotent = true
	cfg.Producer.Return.Successes = true
	cfg.Net.MaxOpenRequests = 1
	cfg.Producer.Timeout = 5 * time.Second
	cfg.Producer.Compression = sarama.CompressionSnappy
	prod, err := sarama.NewSyncProducer(brokers, cfg)
	if err != nil {
		return nil, fmt.Errorf("event: new producer: %w", err)
	}
	return &EventPublisher{prod: prod, topic: topic}, nil
}

// Publish 直发一条事件：payload 顶层 event_id 为空时生成 uuid（§2.2；
// 已有值原样保留——#25 复用持久化 expiry_event_id 的前提）；key = customer_id
// （GC19 分区键）；headers 含 event_type 与 W3C trace context。
func (p *EventPublisher) Publish(ctx context.Context, eventType string, key string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("event: marshal payload: %w", err)
	}
	// event_id 缺失才补（#26 由 issueOne 生成、#25 复用已持久化的 expiry_event_id，
	// 常态均已带值）。常态路径只探顶层一个字段，不构造 map、不二次全量编码；
	// 缺值时才走重编码兼底——typed struct 与 map 两种 payload 均满足契约。
	var probe struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return fmt.Errorf("event: unmarshal payload: %w", err)
	}
	if probe.EventID == "" {
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("event: unmarshal payload: %w", err)
		}
		body["event_id"] = uuid.NewString()
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("event: remarshal payload: %w", err)
		}
	}

	traceCtx := outbox.TraceContextFromCtx(ctx)
	headers := []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}}
	headers = outbox.InjectTraceHeader(traceCtx, headers)

	_, _, err = p.prod.SendMessage(&sarama.ProducerMessage{
		Topic:   p.topic,
		Key:     sarama.StringEncoder(key),
		Value:   sarama.ByteEncoder(raw),
		Headers: headers,
	})
	if err != nil {
		return fmt.Errorf("event: send: %w", err)
	}
	return nil
}

// Close 关闭 producer（组件⑨ 关停顺序：主服务 → 直发器 → metrics）。
func (p *EventPublisher) Close() error {
	return p.prod.Close()
}
