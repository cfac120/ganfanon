package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
)

// ReplayDeadLetter 双死信人工重放（OR20 ④ / S19 ops_replay 的事实源）：
// 先按 {id} 查发布侧 outbox_dead_letter（命中 → 以 original_id 重插 outbox、由 Worker 正常
// 投递，死信行保留不删；撞 outbox.id 唯一键判幂等成功——不得改生成新 event_id、不得绕过
// Outbox 直发）；未命中再查消费侧 consumer_dead_letter（命中 → 按 event_type 重跑 handler，
// 事务内 ClaimProcessed，false 按幂等成功、不重复业务副作用）；两表均未命中 → 404。
// 响应 {replayed: true, id, source}，重复重放同结果。
func (s *Service) ReplayDeadLetter(ctx context.Context, operatorID, id string) (*model.ReplayResult, error) {
	pub, err := s.store.GetPublishDeadLetter(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("service: get publish dead letter: %w", err)
	}
	if pub != nil {
		res, err := s.replayPublish(ctx, id, pub)
		return s.auditReplay(ctx, operatorID, id, pub.Source, pub.EventID, res, err)
	}
	con, err := s.store.GetConsumeDeadLetter(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("service: get consume dead letter: %w", err)
	}
	if con == nil {
		return nil, errNotFound(fmt.Sprintf("service: dead letter %s not found", id))
	}
	res, err := s.replayConsume(ctx, id, con)
	return s.auditReplay(ctx, operatorID, id, con.Source, con.EventID, res, err)
}

// auditReplay ops_replay 审计（S19 / OR20 ④）：成功 Info + 三字段；
// 失败必须 Warn 级 audit_failure 且 source / event_id / operator_id 三字段齐全
// （与 user-svc / product-svc 既有 ops_replay 写法对齐）。
func (s *Service) auditReplay(ctx context.Context, operatorID, id, source, eventID string, result *model.ReplayResult, err error) (*model.ReplayResult, error) {
	fields := []zap.Field{
		zap.String("source", source),
		zap.String("event_id", eventID),
		zap.String("operator_id", operatorID),
	}
	if err != nil {
		auditSourcingFailure(ctx, operatorID, auditActionOpsReplay, deadLetterResource(id), fields...)
		return nil, err
	}
	auditSourcing(ctx, operatorID, auditActionOpsReplay, deadLetterResource(id), "success", fields...)
	return result, nil
}

// replayPublish 发布侧重放：以原 original_id 作为 outbox.id 重新插入，保留死信行（OB9）。
// 同时恢复 original_created_at，避免重放的前序事件排到仍待投递的后继事件之后。
func (s *Service) replayPublish(ctx context.Context, id string, item *model.DeadLetterItem) (*model.ReplayResult, error) {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		return outbox.InsertRecordWithCreatedAt(ctx, tx, "outbox", &outbox.OutboxRecord{
			ID:           item.EventID, // 复用原 event_id（= 原 outbox 行 id）
			AggregateID:  item.AggregateID,
			EventType:    item.EventType,
			Payload:      item.Payload,
			TraceContext: item.TraceContext,
			CreatedAt:    item.CreatedAt,
		})
	})
	if err != nil {
		// 撞 outbox.id 唯一键（首次重放待投递或已投递保留期内）→ 幂等成功（OR20 ④）。
		if !store.IsMySQLDuplicate(err) {
			return nil, fmt.Errorf("service: replay publish %s: %w", id, err)
		}
	}
	return &model.ReplayResult{Replayed: true, ID: id, Source: model.SourcePublish}, nil
}

// replayConsume 消费侧重放：按 event_type 分派重跑对应 handler（handler 内部 ClaimProcessed，
// false 即幂等成功、不重复业务副作用）。
func (s *Service) replayConsume(ctx context.Context, id string, item *model.DeadLetterItem) (*model.ReplayResult, error) {
	handlerCtx, audits := WithAuditBuffer(ctx)
	err := s.tx(handlerCtx, func(tx *sql.Tx) error {
		switch item.EventType {
		case EventOrderConfirmed:
			var ev model.OrderConfirmedEvent
			if err := json.Unmarshal(item.Payload, &ev); err != nil {
				return fmt.Errorf("service: replay unmarshal %s: %w", item.EventType, err)
			}
			return s.HandleOrderConfirmed(handlerCtx, tx, ev)
		case EventOrderCancelled:
			var ev model.OrderCancelledEvent
			if err := json.Unmarshal(item.Payload, &ev); err != nil {
				return fmt.Errorf("service: replay unmarshal %s: %w", item.EventType, err)
			}
			return s.HandleOrderCancelled(handlerCtx, tx, ev)
		case EventSupplierChanged:
			var ev model.SupplierChangedEvent
			if err := json.Unmarshal(item.Payload, &ev); err != nil {
				return fmt.Errorf("service: replay unmarshal %s: %w", item.EventType, err)
			}
			return s.HandleSupplierChanged(handlerCtx, tx, ev)
		case EventSupplierTagChanged:
			var ev model.SupplierTagChangedEvent
			if err := json.Unmarshal(item.Payload, &ev); err != nil {
				return fmt.Errorf("service: replay unmarshal %s: %w", item.EventType, err)
			}
			return s.HandleSupplierTagChanged(handlerCtx, tx, ev)
		default:
			return fmt.Errorf("service: replay unknown event type %q", item.EventType)
		}
	})
	if err != nil {
		return nil, err
	}
	audits.Flush(ctx)
	return &model.ReplayResult{Replayed: true, ID: id, Source: model.SourceConsume}, nil
}
