package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// GroupPayment 消费组名（GC19：与 notify-svc / payment-svc 自身组互不共用位点）。
const GroupPayment = "order-svc-payment"

// PaymentHandler PAY13 业务入口（PaymentCoordinator.HandlePaymentEvent 满足；
// succeeded 内部同事务 ClaimProcessed + 推进，closed/refunded 只调和台账）。
type PaymentHandler func(ctx context.Context, ev model.PaymentEvent, eventType string) error

// PaymentConsumer payment-events 消费者。
type PaymentConsumer struct {
	group   sarama.ConsumerGroup
	pe      processRunner
	handler PaymentHandler
	topic   string
	groupID string
}

// NewPaymentConsumer 构造消费者（topic 经 KAFKA_TOPIC_PAYMENT 注入）。
func NewPaymentConsumer(brokers []string, topic string, pe *outbox.ProcessedEvents, h PaymentHandler) (*PaymentConsumer, error) {
	group, err := sarama.NewConsumerGroup(brokers, GroupPayment, newGroupConfig())
	if err != nil {
		return nil, fmt.Errorf("consumer: new group %s: %w", GroupPayment, err)
	}
	return &PaymentConsumer{group: group, pe: pe, handler: h, topic: topic, groupID: GroupPayment}, nil
}

// Run 阻塞消费直到 ctx 取消或消费组关闭；会话失败在进程内退避重入，不退出进程（见 consumeLoop）。
func (c *PaymentConsumer) Run(ctx context.Context) error {
	return consumeLoop(ctx, c.group, c.topic, c.groupID, &groupHandler{handle: c.handleMessage})
}

// Close 关闭消费组。
func (c *PaymentConsumer) Close() error { return c.group.Close() }

func (c *PaymentConsumer) handleMessage(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
	eventType := headerValue(msg.Headers, "event_type")
	switch eventType {
	case "payment.succeeded", "payment.closed", "payment.refunded":
	default:
		session.MarkMessage(msg, "")
		session.Commit()
		return nil
	}
	eventID, ok := extractEventID(ctx, msg.Value)
	if !ok {
		session.MarkMessage(msg, "")
		session.Commit()
		return nil
	}
	restoredCtx := outbox.ContextFromTraceHeaders(ctx, derefHeaders(msg.Headers))
	var handlerRan, committed bool
	err := c.pe.Process(restoredCtx, outbox.ProcessParams{
		EventID: eventID, EventType: eventType, Topic: c.topic, ConsumerGroup: c.groupID,
		Payload: msg.Value,
		RunTx: func(ctx context.Context, _ *sql.Tx) error {
			handlerRan = true
			var ev model.PaymentEvent
			if err := json.Unmarshal(msg.Value, &ev); err != nil {
				return fmt.Errorf("consumer: decode %s: %w", eventType, err)
			}
			// succeeded 的 Claim + 推进 + 事件在 handler 内部同一事务（OR6）；
			// 框架尝试事务不承载业务写（DirectTx 形态）。
			return c.handler(ctx, ev, eventType)
		},
		Commit:      func() error { session.MarkMessage(msg, ""); session.Commit(); return nil },
		OnCommitted: func() { committed = true },
	})
	if err != nil {
		auditProcessError(restoredCtx, msg.Value, err)
	}
	if err == nil {
		auditOutcome(restoredCtx, eventType, payloadOrderID(msg.Value), handlerRan, committed)
	}
	return err
}
