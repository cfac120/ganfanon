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

// GroupSourcing 消费组名（GC19：与 notify-svc-sourcing-* / sourcing-svc-order 互不共用位点）。
const GroupSourcing = "order-svc-sourcing"

// SourcingHandlers EV1 / EV2 业务入口（OrderService.HandleSourcingReviewStarted /
// HandleSourcingSupplierSelected 满足；事务由框架逐次尝试提供）。
type SourcingHandlers struct {
	ReviewStarted    func(context.Context, *sql.Tx, model.SourcingReviewStartedEvent) error
	SupplierSelected func(context.Context, *sql.Tx, model.SourcingSupplierSelectedEvent) error
}

// SourcingConsumer sourcing-events 消费者。
type SourcingConsumer struct {
	group    sarama.ConsumerGroup
	pe       processRunner
	handlers SourcingHandlers
	topic    string
	groupID  string
}

// NewSourcingConsumer 构造消费者（topic 经 KAFKA_TOPIC_SOURCING 注入；
// pe 与 payment consumer / service Claimer 共用同一实例）。
func NewSourcingConsumer(brokers []string, topic string, pe *outbox.ProcessedEvents, h SourcingHandlers) (*SourcingConsumer, error) {
	group, err := sarama.NewConsumerGroup(brokers, GroupSourcing, newGroupConfig())
	if err != nil {
		return nil, fmt.Errorf("consumer: new group %s: %w", GroupSourcing, err)
	}
	return &SourcingConsumer{group: group, pe: pe, handlers: h, topic: topic, groupID: GroupSourcing}, nil
}

// Run 阻塞消费直到 ctx 取消或消费组关闭；会话失败在进程内退避重入，不退出进程（见 consumeLoop）。
func (c *SourcingConsumer) Run(ctx context.Context) error {
	return consumeLoop(ctx, c.group, c.topic, c.groupID, &groupHandler{handle: c.handleMessage})
}

// Close 关闭消费组（已拉取批次处理完并 commit 后才退出，GC53 ③）。
func (c *SourcingConsumer) Close() error { return c.group.Close() }

func (c *SourcingConsumer) handleMessage(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
	eventType := headerValue(msg.Headers, "event_type")
	switch eventType {
	case "sourcing.review.started", "sourcing.supplier.selected":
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
		RunTx: func(ctx context.Context, tx *sql.Tx) error {
			handlerRan = true
			return dispatchSourcing(ctx, tx, eventType, msg.Value, c.handlers)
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

func dispatchSourcing(ctx context.Context, tx *sql.Tx, eventType string, payload []byte, h SourcingHandlers) error {
	switch eventType {
	case "sourcing.review.started":
		var ev model.SourcingReviewStartedEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			return fmt.Errorf("consumer: decode %s: %w", eventType, err)
		}
		return h.ReviewStarted(ctx, tx, ev)
	default:
		var ev model.SourcingSupplierSelectedEvent
		if err := json.Unmarshal(payload, &ev); err != nil {
			return fmt.Errorf("consumer: decode %s: %w", eventType, err)
		}
		return h.SupplierSelected(ctx, tx, ev)
	}
}
