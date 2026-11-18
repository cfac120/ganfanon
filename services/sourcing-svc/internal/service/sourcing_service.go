package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// HandleOrderConfirmed 消费 order.confirmed → 按订单生成单个寻源单（S2–S4）：
//  1. ClaimProcessed 行内认领（非首次 = 幂等空操作）；
//  2. 校验 payload（非法 → 报错进 OB7 重试/死信，不静默取零）；
//  3. 查永久墓碑（命中 = 幂等空操作，不建单、不写邀约、不发 #7）；
//  4. created_at / updated_at / deadline 由 store 以同一 DB NOW(3) 与 QuoteWindow 生成；
//  5. 匹配（S4 三判据）+ 邀约快照与寻源单同事务；空邀约只 WARN 不发 #7；
//  6. 撞 UNIQUE(order_id) 回读语义比较：一致幂等成功、不一致报错进 OB7。
func (s *Service) HandleOrderConfirmed(ctx context.Context, tx *sql.Tx, ev model.OrderConfirmedEvent) error {
	first, err := s.processed.ClaimProcessed(ctx, tx, ev.EventID, EventOrderConfirmed)
	if err != nil {
		return fmt.Errorf("service: claim %s: %w", EventOrderConfirmed, err)
	}
	if !first {
		return nil // 同事件重放：幂等空操作（S2）
	}

	var sr *model.SourcingRequest
	fail := func(err error) error {
		resource := "-"
		if sr != nil {
			resource = sourcingResource(sr.ID)
		}
		auditSourcingFailure(ctx, auditSystemUser, auditActionCreateSourcing, resource, zap.String("order_id", ev.OrderID))
		return err
	}
	if err := validateOrderConfirmed(ev); err != nil {
		return fail(err)
	}

	hit, err := s.store.HasCancelledOrderTx(ctx, tx, ev.OrderID)
	if err != nil {
		return fail(fmt.Errorf("service: check cancelled tombstone %s: %w", ev.OrderID, err))
	}
	if hit {
		return nil // 墓碑命中：幂等空操作（不记审计），不建单、不写邀约或 #7（S2）
	}

	sr = &model.SourcingRequest{
		ID:              uuid.NewString(),
		OrderID:         ev.OrderID,
		Status:          model.StatusOpen,
		SalesID:         ev.SalesID,
		Categories:      append([]string(nil), ev.Categories...),
		Items:           confirmedItems(ev.Items),
		QualityStandard: *ev.QualityStandard,
	}
	if err := s.store.InsertSourcingTx(ctx, tx, sr, s.quoteWindow); err != nil {
		if !errors.Is(err, store.ErrDuplicateOrderID) {
			return fail(fmt.Errorf("service: insert sourcing: %w", err))
		}
		// 一订单一寻源单的数据库兜底命中：回读语义比较（S2 权威口径）。
		existing, gerr := s.store.GetSourcingByOrderIDTx(ctx, tx, ev.OrderID, readPlain)
		if gerr != nil {
			return fail(fmt.Errorf("service: reread duplicate sourcing %s: %w", ev.OrderID, gerr))
		}
		if existing == nil {
			return fail(fmt.Errorf("service: reread duplicate sourcing %s: %w", ev.OrderID, err))
		}
		if !sameOrderSnapshot(existing, ev) {
			// 上游数据冲突：不得以既有行掩盖，按非法事件进入 OB7 重试/死信。
			return fail(fmt.Errorf("service: order %s snapshot conflict with existing sourcing %s: %w", ev.OrderID, existing.ID, err))
		}
		return nil // 语义一致：幂等成功（业务重放不记审计），不重写邀约、不发 #7
	}

	caps, err := s.store.ListActiveSupplierCapabilitiesTx(ctx, tx)
	if err != nil {
		return fail(fmt.Errorf("service: list supplier capabilities: %w", err))
	}
	matched := MatchSuppliers(caps, sr.Categories, sr.QualityStandard)
	if len(matched) == 0 {
		// 空邀约：无人可通知，寻源单照常落 OPEN，等 deadline 后按 <3 家路径走 manual 指定（S2）。
		logger.LFromContext(ctx).Warn("sourcing: empty invitation set, sourcing stays OPEN until deadline",
			zap.String("sourcing_id", sr.ID), zap.String("order_id", sr.OrderID))
		auditSourcing(ctx, auditSystemUser, auditActionCreateSourcing, sourcingResource(sr.ID), "success")
		return nil
	}
	now := s.nowUTC()
	if err := s.store.InsertInvitationsTx(ctx, tx, sr.ID, matched, now); err != nil {
		return fail(fmt.Errorf("service: insert invitations: %w", err))
	}
	if err := appendSourcingPublished(ctx, tx, sr.ID, matched); err != nil {
		return fail(err)
	}
	auditSourcing(ctx, auditSystemUser, auditActionCreateSourcing, sourcingResource(sr.ID), "success")
	return nil
}

// validateOrderConfirmed S2 非法事件判据：order_id 空、categories / items 缺失、
// 明细元素缺 product_name / spec / qty、quality_standard 缺失或越出 0–5。
// sales_id 保持可空。返回 error 即按 OB7 重试/死信。
func validateOrderConfirmed(ev model.OrderConfirmedEvent) error {
	if ev.OrderID == "" {
		return errors.New("service: order.confirmed: empty order_id")
	}
	if len(ev.Categories) == 0 {
		return errors.New("service: order.confirmed: categories missing")
	}
	if ev.QualityStandard == nil {
		return errors.New("service: order.confirmed: quality_standard missing")
	}
	if *ev.QualityStandard < model.QualityNone || *ev.QualityStandard > model.QualityLFGB {
		return fmt.Errorf("service: order.confirmed: quality_standard %d out of range", *ev.QualityStandard)
	}
	if len(ev.Items) == 0 {
		return errors.New("service: order.confirmed: items missing")
	}
	for i, it := range ev.Items {
		if it.ProductName == "" || it.Spec == "" || it.Qty == nil {
			return fmt.Errorf("service: order.confirmed: item[%d] missing product_name/spec/qty", i)
		}
	}
	return nil
}

// confirmedItems 明细快照事件模型 → 领域模型。
func confirmedItems(items []model.ConfirmedItem) []model.SourcingItem {
	out := make([]model.SourcingItem, 0, len(items))
	for _, it := range items {
		out = append(out, model.SourcingItem{ProductName: it.ProductName, Spec: it.Spec, Qty: *it.Qty})
	}
	return out
}

// sameOrderSnapshot S2 语义比较：sales_id、categories（材质集合，不比 JSON 文本顺序）、
// items（原顺序及三字段）与 quality_standard。
func sameOrderSnapshot(existing *model.SourcingRequest, ev model.OrderConfirmedEvent) bool {
	if !strPtrEqual(existing.SalesID, ev.SalesID) {
		return false
	}
	if existing.QualityStandard != *ev.QualityStandard {
		return false
	}
	if !stringSetEqual(existing.Categories, ev.Categories) {
		return false
	}
	if len(existing.Items) != len(ev.Items) {
		return false
	}
	for i := range existing.Items {
		e, n := existing.Items[i], ev.Items[i]
		if e.ProductName != n.ProductName || e.Spec != n.Spec || n.Qty == nil || e.Qty != *n.Qty {
			return false
		}
	}
	return true
}

func strPtrEqual(a *string, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func stringSetEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := append([]string(nil), a...)
	sb := append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}
