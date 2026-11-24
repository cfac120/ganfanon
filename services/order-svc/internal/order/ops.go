package order

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/locale"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/go-sql-driver/mysql"
	"go.uber.org/zap"
)

// ReplayResult 死信重放响应（OR20④：{replayed, id, source, degraded}）。
type ReplayResult struct {
	Replayed bool   `json:"replayed"`
	ID       string `json:"id"`
	Source   string `json:"source"`
	Degraded bool   `json:"degraded"`
}

// ListSagaOps OR20① Saga 补偿列表（updated_at DESC, id ASC；状态筛选可选）。
func (s *OrderService) ListSagaOps(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error) {
	return s.deps.Store.ListSagaOps(ctx, page, pageSize, status)
}

// ListReopenExhausted OR20② 支付重开超限列表（order_id ASC, payment_type ASC）。
func (s *OrderService) ListReopenExhausted(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error) {
	return s.deps.Store.ListReopenExhausted(ctx, page, pageSize)
}

// ListStuckOrders OR20③ 卡单列表（PENDING/SHIPPED 两分支，stuck_since DESC, order_id ASC）。
func (s *OrderService) ListStuckOrders(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error) {
	return s.deps.Store.ListStuckOrdersPaged(ctx, page, pageSize)
}

// ListDeadLetters OR20④ 双死信合并列表（归一 created_at DESC, source ASC, id ASC）；
// 发布侧行 topic 以注入的 KAFKA_TOPIC_ORDER 回填（store 不持有 topic）。
func (s *OrderService) ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error) {
	items, total, err := s.deps.Store.ListDeadLetters(ctx, page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	for i := range items {
		if items[i].Source == model.DeadLetterSourcePublish {
			items[i].Topic = s.deps.KafkaTopicOrder
		}
	}
	return items, total, nil
}

// ReplayDeadLetter OR20④ 人工重放（{id} 双表消歧：先发布侧再消费侧）：
// 发布侧以原 original_id 重插 outbox 由 worker 正常投递（死信行保留，OB9）；
// 消费侧以原 event_id 重跑注册 handler；degraded 只对 #16 按 url_expires_at 计算。
func (s *OrderService) ReplayDeadLetter(ctx context.Context, service, id string, actor model.Actor) (*ReplayResult, error) {
	if service != "order-svc" {
		return nil, apperr.ErrInvalidParam
	}
	l := logger.LFromContext(ctx)
	pub, err := s.deps.Store.GetPublishDeadLetter(ctx, id)
	if err != nil {
		return nil, err
	}
	if pub != nil {
		if err := s.reinsertOutbox(ctx, pub); err != nil {
			logger.AuditFailureWithFields(l, actor.UserID, ActionOpsReplay, deadLetterResource(id), ResultFailed,
				zap.String("source", pub.Source), zap.String("event_id", pub.EventID), zap.String("operator_id", actor.UserID), zap.Error(err))
			return nil, err
		}
		logger.AuditWithFields(l, actor.UserID, ActionOpsReplay, deadLetterResource(id), ResultSuccess,
			zap.String("source", pub.Source), zap.String("event_id", pub.EventID), zap.String("operator_id", actor.UserID))
		return &ReplayResult{Replayed: true, ID: id, Source: model.DeadLetterSourcePublish, Degraded: blDegraded(pub, s.deps.Clock.Now())}, nil
	}
	cons, err := s.deps.Store.GetConsumeDeadLetter(ctx, id)
	if err != nil {
		return nil, err
	}
	if cons == nil {
		return nil, apperr.ErrNotFound
	}
	if s.deps.ReplayConsumeHandler == nil {
		return nil, apperr.ErrServiceUnavailable
	}
	if err := s.deps.ReplayConsumeHandler(ctx, cons.EventType, cons.EventID, cons.Payload); err != nil {
		logger.AuditFailureWithFields(l, actor.UserID, ActionOpsReplay, deadLetterResource(id), ResultFailed,
			zap.String("source", cons.Source), zap.String("event_id", cons.EventID), zap.String("operator_id", actor.UserID), zap.Error(err))
		return nil, err
	}
	logger.AuditWithFields(l, actor.UserID, ActionOpsReplay, deadLetterResource(id), ResultSuccess,
		zap.String("source", cons.Source), zap.String("event_id", cons.EventID), zap.String("operator_id", actor.UserID))
	return &ReplayResult{Replayed: true, ID: id, Source: model.DeadLetterSourceConsume}, nil
}

// reinsertOutbox 以原 original_id 为 outbox.id 重插（重复重放幂等：PK 冲突 = 已重插）。
func (s *OrderService) reinsertOutbox(ctx context.Context, dl *model.DeadLetterItem) error {
	rec := &outbox.OutboxRecord{
		ID: dl.EventID, AggregateID: dl.AggregateID, EventType: dl.EventType,
		Payload: dl.Payload, TraceContext: dl.TraceContext,
	}
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		if s.deps.ReinsertOutbox != nil {
			err = s.deps.ReinsertOutbox(ctx, tx, rec)
		} else {
			err = outbox.InsertRecord(ctx, tx, "outbox", rec)
		}
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			return nil // 已重插（幂等）
		}
		return err
	})
}

// blDegraded #16 重放降级判定（N20：原 payload url_expires_at 已过 → 无附件发送）。
// #16（OrderBlGenerated）为发布侧事件，降级只对发布侧重放计算；消费侧仅
// sourcing/payment 事件，永不为 #16。
func blDegraded(dl *model.DeadLetterItem, now time.Time) bool {
	if dl.EventType != event.TypeOrderBlGenerated {
		return false
	}
	var p struct {
		URLExpiresAt time.Time `json:"url_expires_at"`
	}
	if err := json.Unmarshal(dl.Payload, &p); err != nil {
		return false
	}
	return !p.URLExpiresAt.IsZero() && p.URLExpiresAt.Before(now)
}

// GetOrderStats OR10 Dashboard 聚合（service 层：本库聚合 + 脏 region WARN 跳过；
// 外部六态映射 / Money 零值 / top_n 截断在 gRPC 适配器）。
func (s *OrderService) GetOrderStats(ctx context.Context, f model.StatsFilter) (model.OrderStats, error) {
	stats, err := s.deps.Store.AggregateOrderStats(ctx, f)
	if err != nil {
		return model.OrderStats{}, err
	}
	clean := make([]model.RegionStat, 0, len(stats.ByRegion))
	for _, r := range stats.ByRegion {
		if !locale.ValidRegionIDInt(r.RegionID) {
			logger.LFromContext(ctx).Warn("order: stats dirty region skipped", zap.Int("region_id", r.RegionID))
			continue
		}
		clean = append(clean, r)
	}
	stats.ByRegion = clean
	return stats, nil
}
