package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"go.uber.org/zap"
)

// GroupUser 消费组名（GC19 附表唯一源：与 notify-svc-user 互不共用位点）。
const GroupUser = "sourcing-svc-user"

// UserHandlers 组件④消费入口（service.HandleSupplierChanged / HandleSupplierTagChanged 满足）。
type UserHandlers struct {
	SupplierChanged func(context.Context, *sql.Tx, model.SupplierChangedEvent) error
	TagChanged      func(context.Context, *sql.Tx, model.SupplierTagChangedEvent) error
}

// UserConsumer user-events 消费者（S5 / S22 副本同步；framework-driven 手动提交，GC44）。
type UserConsumer struct {
	group    sarama.ConsumerGroup
	pe       processRunner
	handlers UserHandlers
	topic    string
	groupID  string
}

// NewUserConsumer 构造消费者。pe 与 order consumer、service Claimer 共用同一实例（不得建两份）。
// 组名在包内固定（GC19），topic 经 KAFKA_TOPIC_USER 注入。
func NewUserConsumer(brokers []string, topic string, pe *outbox.ProcessedEvents, h UserHandlers) (*UserConsumer, error) {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.AutoCommit.Enable = false // framework-driven manual commit（GC44）
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup(brokers, GroupUser, cfg)
	if err != nil {
		return nil, fmt.Errorf("consumer: new group %s: %w", GroupUser, err)
	}
	return &UserConsumer{group: group, pe: pe, handlers: h, topic: topic, groupID: GroupUser}, nil
}

// Run 阻塞消费直到 ctx 取消（组件⑨ goroutine 挂接，GC53 ③）。
func (c *UserConsumer) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.cleanupLoop(ctx)

	handler := &groupHandler{handle: c.handleMessage}
	for {
		if err := c.group.Consume(ctx, []string{c.topic}, handler); err != nil {
			if errors.Is(err, sarama.ErrClosedConsumerGroup) {
				return nil
			}
			return fmt.Errorf("consumer: consume %s: %w", c.groupID, err)
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// Close 关闭消费组（GC53 ③）。
func (c *UserConsumer) Close() error {
	return c.group.Close()
}

// handleMessage 单消息处理：按 event_type 分派（其他事件忽略提交；缺 / 坏 event_id 丢弃；
// 业务非法 → 重试耗尽落死信；Commit 在 DB 终态之后）。
func (c *UserConsumer) handleMessage(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
	eventType := headerValue(msg.Headers, "event_type")
	switch eventType {
	case service.EventSupplierChanged, service.EventSupplierTagChanged:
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
	err := c.pe.Process(restoredCtx, outbox.ProcessParams{
		EventID:       eventID,
		EventType:     eventType,
		Topic:         c.topic,
		ConsumerGroup: c.groupID,
		RunTx: func(ctx context.Context, tx *sql.Tx) error {
			switch eventType {
			case service.EventSupplierChanged:
				var ev model.SupplierChangedEvent
				if err := json.Unmarshal(msg.Value, &ev); err != nil {
					return fmt.Errorf("consumer: decode %s: %w", eventType, err)
				}
				return c.handlers.SupplierChanged(ctx, tx, ev)
			default:
				var ev model.SupplierTagChangedEvent
				if err := json.Unmarshal(msg.Value, &ev); err != nil {
					return fmt.Errorf("consumer: decode %s: %w", eventType, err)
				}
				return c.handlers.TagChanged(ctx, tx, ev)
			}
		},
		Payload:      msg.Value,
		TraceContext: outbox.TraceContextFromCtx(restoredCtx),
		Commit: func() error {
			session.MarkMessage(msg, "")
			session.Commit()
			return nil
		},
	})
	if err != nil {
		logger.LFromContext(ctx).Warn("consumer: process failed",
			zap.String("group", c.groupID), zap.String("event_id", eventID), zap.Error(err))
		return err
	}
	return nil
}

// Cleanup 清理 7 天前的 processed_events（OB9；pe 为真实类型时可用）。
func (c *UserConsumer) Cleanup(ctx context.Context) {
	cleanupProcessedEvents(ctx, c.pe)
}

// cleanupLoop OB9 周期清理（幂等、无需 leader）。
func (c *UserConsumer) cleanupLoop(ctx context.Context) {
	runCleanupLoop(ctx, c.pe)
}
