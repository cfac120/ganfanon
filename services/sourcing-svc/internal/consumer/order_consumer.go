// Package consumer 承载 sourcing-svc 的两个 Kafka 消费组：
// order-events（sourcing-svc-order：order.confirmed 生成寻源单 / order.cancelled 中止竞价）
// 与 user-events（sourcing-svc-user：供应商主数据与标签副本同步）。
// 幂等 / 死信 / 手动 commit 复用 pkg/outbox（OB7 / GC16）。
package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/service"
	"go.uber.org/zap"
)

// GroupOrder 消费组名（GC19 附表唯一源：与 notify-svc-order / product-svc-order 互不共用位点）。
const GroupOrder = "sourcing-svc-order"

// OrderHandlers 组件④消费入口（service.HandleOrderConfirmed / HandleOrderCancelled 满足；
// 事务由框架逐次尝试提供，handler 内部自行 ClaimProcessed）。
type OrderHandlers struct {
	Confirmed func(context.Context, *sql.Tx, model.OrderConfirmedEvent) error
	Cancelled func(context.Context, *sql.Tx, model.OrderCancelledEvent) error
}

// processRunner 是 OB7 消费闭环端口（*outbox.ProcessedEvents.Process 满足；测试注入假实现）。
type processRunner interface {
	Process(ctx context.Context, p outbox.ProcessParams) error
}

// OrderConsumer order-events 消费者（framework-driven 手动提交，GC44）。
type OrderConsumer struct {
	group    sarama.ConsumerGroup
	pe       processRunner
	handlers OrderHandlers
	topic    string
	groupID  string
}

// NewOrderConsumer 构造消费者。pe 由组件⑨以 outbox.NewProcessedEvents 一次性构造、
// 与 user consumer 和 service Claimer 共用同一实例（不得建两份）。
// 组名在包内固定（GC19），topic 经 KAFKA_TOPIC_ORDER 注入。
func NewOrderConsumer(brokers []string, topic string, pe *outbox.ProcessedEvents, h OrderHandlers) (*OrderConsumer, error) {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.AutoCommit.Enable = false // framework-driven manual commit（GC44）
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup(brokers, GroupOrder, cfg)
	if err != nil {
		return nil, fmt.Errorf("consumer: new group %s: %w", GroupOrder, err)
	}
	return &OrderConsumer{group: group, pe: pe, handlers: h, topic: topic, groupID: GroupOrder}, nil
}

// cleanupInterval 是 OB9 processed_events 7 天保留清理的周期（幂等、无需 leader 选举）。
const cleanupInterval = time.Hour

// Run 阻塞消费直到 ctx 取消（组件⑨ goroutine 挂接，GC53 ③）。
func (c *OrderConsumer) Run(ctx context.Context) error {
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

// Close 关闭消费组（关停时已拉取批次处理完并 commit 后才退出，GC53 ③）。
func (c *OrderConsumer) Close() error {
	return c.group.Close()
}

// groupHandler 实现 sarama.ConsumerGroupHandler（双 consumer 共用）。
type groupHandler struct {
	handle func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error
}

func (h *groupHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h *groupHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *groupHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	ctx := session.Context()
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.handle(context.WithoutCancel(ctx), session, msg); err != nil {
				return err
			}
		case <-ctx.Done():
			// GC53 ③：取消后仍处理已拉取且仍在缓冲区的消息；DB 与 offset 操作不继承已取消 ctx。
			return h.drainBuffered(context.WithoutCancel(ctx), session, claim)
		}
	}
}

// drainBuffered 取消后逐条处理缓冲区内的已拉取消息（非阻塞取消息，取空即退出）。
func (h *groupHandler) drainBuffered(ctx context.Context, session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.handle(ctx, session, msg); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// handleMessage 单消息处理：按 event_type 分派组件④ handler；
// 缺 / 坏到无法取得 event_id 的 payload 按 OB7 WARN+Commit 丢弃（不写死信）；
// 业务字段非法 → handler 报错 → 框架重试 5 次耗尽落 consumer_dead_letter；
// Commit 在 DB 终态（已标记 / 已落死信）之后由框架驱动。
func (c *OrderConsumer) handleMessage(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) error {
	eventType := headerValue(msg.Headers, "event_type")
	switch eventType {
	case service.EventOrderConfirmed, service.EventOrderCancelled:
	default:
		// 其他事件（同 topic 他服务事件）：忽略并提交，不占用本组位点推进。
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
	restoredCtx, audits := service.WithAuditBuffer(restoredCtx)
	err := c.pe.Process(restoredCtx, outbox.ProcessParams{
		EventID:       eventID,
		EventType:     eventType,
		Topic:         c.topic,
		ConsumerGroup: c.groupID,
		RunTx: func(ctx context.Context, tx *sql.Tx) error {
			audits.Reset()
			switch eventType {
			case service.EventOrderConfirmed:
				var ev model.OrderConfirmedEvent
				if err := json.Unmarshal(msg.Value, &ev); err != nil {
					return fmt.Errorf("consumer: decode %s: %w", eventType, err)
				}
				return c.handlers.Confirmed(ctx, tx, ev)
			default:
				var ev model.OrderCancelledEvent
				if err := json.Unmarshal(msg.Value, &ev); err != nil {
					return fmt.Errorf("consumer: decode %s: %w", eventType, err)
				}
				return c.handlers.Cancelled(ctx, tx, ev)
			}
		},
		Payload:      msg.Value,
		TraceContext: outbox.TraceContextFromCtx(restoredCtx),
		Commit: func() error {
			session.MarkMessage(msg, "")
			session.Commit()
			return nil
		},
		OnCommitted: func() { audits.Flush(restoredCtx) },
	})
	if err != nil {
		logger.LFromContext(ctx).Warn("consumer: process failed",
			zap.String("group", c.groupID), zap.String("event_id", eventID), zap.Error(err))
		return err
	}
	return nil
}

// Cleanup 清理 7 天前的 processed_events（OB9；pe 为真实类型时可用，测试假实现为空操作）。
func (c *OrderConsumer) Cleanup(ctx context.Context) {
	cleanupProcessedEvents(ctx, c.pe)
}

// cleanupLoop OB9：按周期删除 7 天前的 processed_events（幂等、无需 leader）。
func (c *OrderConsumer) cleanupLoop(ctx context.Context) {
	runCleanupLoop(ctx, c.pe)
}
