// Package consumer 承载 order-events 的消费闭环（OB7 幂等与死信、消费组 product-svc-order）。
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
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
)

// GroupID 是本服务消费组（GC19 附表唯一源，不得复用他服务组名 / 共用位点）。
const GroupID = "product-svc-order"

// OrderCompletedHandler 是事务内行为发券编排（coupon.Service.IssueByOrderCompleted 满足）：
// 只写 DB 并收集通知、不发布。
type OrderCompletedHandler func(ctx context.Context, tx *sql.Tx, ev coupon.OrderCompletedEvent) ([]coupon.IssuedNotification, error)

// ProcessedClaimer 是行内认领端口（*outbox.ProcessedEvents 直接满足，OB7）。
type ProcessedClaimer interface {
	ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error)
}

// processRunner 是 OB7 消费闭环端口（*outbox.ProcessedEvents.Process 满足；测试注入假实现）。
type processRunner interface {
	Process(ctx context.Context, p outbox.ProcessParams) error
}

// OrderConsumer 是 order-events 消费者（framework-driven 手动提交，GC44）。
type OrderConsumer struct {
	group     sarama.ConsumerGroup
	pe        processRunner
	claim     ProcessedClaimer
	handler   OrderCompletedHandler
	publisher coupon.EventPublisher
	topic     string
	groupID   string
}

// NewOrderConsumer 构造消费者。pe 由组件⑨ 以 outbox.NewProcessedEvents 一次性构造并共用
// （同一对象既是认领原语又是 Process 入口，不得建两份——WithTable 可调会致认领行与
// MarkProcessed 落到不同表名）。
func NewOrderConsumer(brokers []string, groupID, topic string, pe *outbox.ProcessedEvents, handler OrderCompletedHandler, publisher coupon.EventPublisher) (*OrderConsumer, error) {
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.AutoCommit.Enable = false // framework-driven manual commit（GC44）
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup(brokers, groupID, cfg)
	if err != nil {
		return nil, fmt.Errorf("consumer: new group: %w", err)
	}
	return &OrderConsumer{
		group: group, pe: pe, claim: pe, handler: handler, publisher: publisher,
		topic: topic, groupID: groupID,
	}, nil
}

// cleanupInterval 是 OB9 `processed_events` 7 天保留清理的周期。OB9 允许「每批消费后或定时器」
// 两种形态，本服务取定时器：清理为批量 DELETE、不需逐批触发，且**幂等、无需 leader 选举**
// （多副本各跑各的）；不调用则每条 order.completed 留一行、永不回收。
const cleanupInterval = time.Hour

// Run 阻塞消费直到 ctx 取消（组件⑨ goroutine 挂接，GC53 ③ 手动提交后才退出）。
func (c *OrderConsumer) Run(ctx context.Context) error {
	// 清理协程的生命周期绑定本函数作用域：Run 因任何原因返回时一并退出，不残留 goroutine。
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go c.cleanupLoop(ctx)

	handler := &groupHandler{c: c}
	for {
		if err := c.group.Consume(ctx, []string{c.topic}, handler); err != nil {
			if errors.Is(err, sarama.ErrClosedConsumerGroup) {
				return nil
			}
			return fmt.Errorf("consumer: consume: %w", err)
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

// groupHandler 实现 sarama.ConsumerGroupHandler。
type groupHandler struct{ c *OrderConsumer }

func (h *groupHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h *groupHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *groupHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	return h.c.consumeClaim(session.Context(), session, claim)
}

// consumeClaim 逐消息消费（ConsumeClaim 循环）。
func (c *OrderConsumer) consumeClaim(ctx context.Context, session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			c.handleMessage(ctx, session, msg)
		case <-session.Context().Done():
			return nil
		}
	}
}

// handleMessage 单消息处理（按 event_type 过滤；OB7 行内认领 + 死信；缺 event_id 提交丢弃）。
func (c *OrderConsumer) handleMessage(ctx context.Context, session sarama.ConsumerGroupSession, msg *sarama.ConsumerMessage) {
	eventType := headerValue(msg.Headers, "event_type")
	if eventType != coupon.EventOrderCompleted {
		session.MarkMessage(msg, "")
		session.Commit()
		return
	}

	// payload 顶层 event_id 缺失：契约被上游破坏 → WARN + 提交丢弃，不伪造 ID、不写死信
	// （OB7 权威口径；consumer_dead_letter.event_id NOT NULL 对无 ID 事件无承载面）。
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(msg.Value, &meta); err != nil {
		logger.LFromContext(ctx).Warn("consumer: undecodable payload, commit and drop", zap.Error(err))
		session.MarkMessage(msg, "")
		session.Commit()
		return
	}
	eventID := ""
	if raw, ok := meta["event_id"]; ok {
		_ = json.Unmarshal(raw, &eventID)
	}
	if eventID == "" {
		logger.LFromContext(ctx).Warn("consumer: missing event_id, commit and drop")
		session.MarkMessage(msg, "")
		session.Commit()
		return
	}

	restoredCtx := outbox.ContextFromTraceHeaders(ctx, derefHeaders(msg.Headers))
	var notices []coupon.IssuedNotification
	err := c.pe.Process(restoredCtx, outbox.ProcessParams{
		EventID:       eventID,
		EventType:     coupon.EventOrderCompleted,
		Topic:         c.topic,
		ConsumerGroup: c.groupID,
		RunTx: func(ctx context.Context, tx *sql.Tx) error {
			notices = nil
			claimed, err := c.claim.ClaimProcessed(ctx, tx, eventID, coupon.EventOrderCompleted)
			if err != nil {
				return err
			}
			if !claimed {
				return nil // 同事件已在已提交事务中认领，不发券
			}
			var handlerErr error
			notices, handlerErr = c.handler(ctx, tx, decodeEvent(meta))
			return handlerErr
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
		logger.LFromContext(ctx).Warn("consumer: process order.completed failed",
			zap.String("event_id", eventID), zap.Error(err))
		return
	}
	// 仅 DB 终态提交后逐条发布 #26（失败 WARN，不回滚已提交实例，PR10）。
	for _, n := range notices {
		coupon.AuditIssuedNotification(restoredCtx, n)
		if err := c.publisher.Publish(restoredCtx, coupon.EventCouponIssued, n.TargetUserIDs[0], n.Payload); err != nil {
			logger.LFromContext(ctx).Warn("consumer: publish coupon.issued failed",
				zap.String("event_id", n.EventID), zap.Error(err))
		}
	}
}

// cleanupLoop OB9：按周期删除 7 天前的 processed_events 行（去重只需覆盖消费位程内的重复投递）。
func (c *OrderConsumer) cleanupLoop(ctx context.Context) {
	tick := time.NewTicker(cleanupInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.Cleanup(ctx)
		}
	}
}

// Cleanup 清理 7 天前的 processed_events（OB9；pe 为真实类型时可用，测试假实现为空操作）。
func (c *OrderConsumer) Cleanup(ctx context.Context) {
	if pe, ok := c.pe.(*outbox.ProcessedEvents); ok {
		if _, err := pe.CleanupProcessedEvents(ctx, 7*24*time.Hour); err != nil {
			logger.LFromContext(ctx).Warn("consumer: cleanup processed events failed", zap.Error(err))
		}
	}
}

// derefHeaders []*RecordHeader → []RecordHeader（ContextFromTraceHeaders 的入参口径）。
func derefHeaders(headers []*sarama.RecordHeader) []sarama.RecordHeader {
	out := make([]sarama.RecordHeader, 0, len(headers))
	for _, h := range headers {
		if h != nil {
			out = append(out, *h)
		}
	}
	return out
}

func headerValue(headers []*sarama.RecordHeader, key string) string {
	for _, h := range headers {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

// decodeEvent 从 payload map 还原 OrderCompletedEvent（缺字段由 handler 判 error，GC16）。
func decodeEvent(meta map[string]json.RawMessage) coupon.OrderCompletedEvent {
	var ev coupon.OrderCompletedEvent
	if raw, ok := meta["order_id"]; ok {
		_ = json.Unmarshal(raw, &ev.OrderID)
	}
	if raw, ok := meta["customer_id"]; ok {
		_ = json.Unmarshal(raw, &ev.CustomerID)
	}
	if raw, ok := meta["region_id"]; ok {
		_ = json.Unmarshal(raw, &ev.RegionID)
	}
	if raw, ok := meta["items"]; ok {
		_ = json.Unmarshal(raw, &ev.Items)
	}
	return ev
}
