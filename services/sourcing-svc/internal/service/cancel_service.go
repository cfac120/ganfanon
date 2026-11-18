package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"go.uber.org/zap"
)

// HandleOrderCancelled 消费 order.cancelled（S17）：
//  1. 校验 payload（order_id 空 = 非法事件）；
//  2. ClaimProcessed 行内认领（重放 = 空操作）；
//  3. 每条事件先按 order_id 幂等写入永久墓碑（ODKU 空操作，已存在不更新时间）；
//  4. 无对应寻源单 → 提交墓碑后幂等忽略（PENDING 取消等常见情形，不计死信不告警）；
//  5. 有对应行：行锁内判定状态并固定 #33 接收人，与取消 CAS、#33 Outbox 同一事务；
//     CANCELLED / CAS 落败 → 幂等成功不重复写库发事件；任何路径保留 supplier_id（S14）。
func (s *Service) HandleOrderCancelled(ctx context.Context, tx *sql.Tx, ev model.OrderCancelledEvent) error {
	if ev.OrderID == "" {
		return errors.New("service: order.cancelled: empty order_id")
	}
	first, err := s.processed.ClaimProcessed(ctx, tx, ev.EventID, EventOrderCancelled)
	if err != nil {
		return fmt.Errorf("service: claim %s: %w", EventOrderCancelled, err)
	}
	if !first {
		return nil
	}

	// 永久墓碑：先写墓碑再处理寻源单（S17；无 TTL、永不清理，防死信重放复活寻源）。
	if err := s.store.InsertCancelledOrderTx(ctx, tx, ev.OrderID, s.nowUTC()); err != nil {
		auditSourcingFailure(ctx, auditSystemUser, auditActionCancelSourcing, "-", zap.String("order_id", ev.OrderID))
		return fmt.Errorf("service: insert cancelled tombstone %s: %w", ev.OrderID, err)
	}

	sr, err := s.store.GetSourcingByOrderIDTx(ctx, tx, ev.OrderID, readForUpdate)
	if err != nil {
		auditSourcingFailure(ctx, auditSystemUser, auditActionCancelSourcing, "-", zap.String("order_id", ev.OrderID))
		return fmt.Errorf("service: find sourcing by order: %w", err)
	}
	if sr == nil {
		return nil // 订单未过 CONFIRMED：幂等忽略（S17 常见情形）
	}
	if sr.Status == model.StatusCancelled {
		return nil // 重复中止幂等（S14 / S17）
	}

	// 固定 #33 接收人（S17 权威口径）：
	//   OPEN / UNDER_REVIEW 段 = 全部报价者去重；SUPPLIER_SELECTED 段 = 中标方；均不含绑定销售。
	targets := make([]string, 0)
	switch sr.Status {
	case model.StatusOpen, model.StatusUnderReview:
		bids, err := s.store.ListBidsBySourcingTx(ctx, tx, sr.ID)
		if err != nil {
			auditSourcingFailure(ctx, auditSystemUser, auditActionCancelSourcing, sourcingResource(sr.ID))
			return fmt.Errorf("service: list bidders for cancellation: %w", err)
		}
		seen := make(map[string]struct{}, len(bids))
		for _, b := range bids {
			if _, ok := seen[b.SupplierID]; ok {
				continue
			}
			seen[b.SupplierID] = struct{}{}
			targets = append(targets, b.SupplierID)
		}
	case model.StatusSupplierSelected:
		if sr.SupplierID != nil {
			targets = []string{*sr.SupplierID}
		}
	}

	ok, err := s.store.SaveCancellationTx(ctx, tx, sr.ID)
	if err != nil {
		auditSourcingFailure(ctx, auditSystemUser, auditActionCancelSourcing, sourcingResource(sr.ID))
		return fmt.Errorf("service: save cancellation: %w", err)
	}
	if !ok {
		return nil // 竞争落败 / 重复事件：幂等成功不记审计，不重复写库发事件（S17）
	}
	if err := appendSourcingCancelled(ctx, tx, sr.ID, targets); err != nil {
		auditSourcingFailure(ctx, auditSystemUser, auditActionCancelSourcing, sourcingResource(sr.ID))
		return err
	}
	auditSourcing(ctx, auditSystemUser, auditActionCancelSourcing, sourcingResource(sr.ID), "success")
	return nil
}
