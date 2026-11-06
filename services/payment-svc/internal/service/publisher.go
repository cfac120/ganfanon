package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/google/uuid"
)

// kafkaPublisher 是 EventPublisher 的 Sarama SyncProducer 直发适配器（PAY13）：
// JSON 序列化 payload、event_type header、经 outbox 的两个 tracing 原语注入 W3C
// 链路头（OT4 的直接发布路径落点，不建 propagator 副本）、分区 key = order_id（GC19）。
type kafkaPublisher struct {
	producer sarama.SyncProducer
	topic    string
}

// NewKafkaPublisher 构造直发适配器。topic 经 KAFKA_TOPIC_PAYMENT 注入、
// 不得硬编码（GC19）；producer 的 OB10 参数（acks=all / 幂等 / Snappy /
// Return.Successes）由组件⑥装配。
func NewKafkaPublisher(producer sarama.SyncProducer, topic string) EventPublisher {
	return &kafkaPublisher{producer: producer, topic: topic}
}

// Publish 序列化并发送；payload 为 PaymentEvent 时保留已有 event_id、
// 空值才兜底生成（§2.2 / PAY13）；返回错误由 service 按 PAY13 仅 WARN 继续成功响应。
func (p *kafkaPublisher) Publish(ctx context.Context, eventType, key string, payload any) error {
	if evt, ok := payload.(PaymentEvent); ok && evt.EventID == "" {
		evt.EventID = uuid.NewString()
		payload = evt
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("payment: marshal event: %w", err)
	}
	headers := []sarama.RecordHeader{
		{Key: []byte("event_type"), Value: []byte(eventType)},
	}
	headers = outbox.InjectTraceHeader(outbox.TraceContextFromCtx(ctx), headers)
	_, _, err = p.producer.SendMessage(&sarama.ProducerMessage{
		Topic:   p.topic,
		Key:     sarama.StringEncoder(key),
		Value:   sarama.ByteEncoder(body),
		Headers: headers,
	})
	if err != nil {
		return fmt.Errorf("payment: publish %s: %w", eventType, err)
	}
	return nil
}
