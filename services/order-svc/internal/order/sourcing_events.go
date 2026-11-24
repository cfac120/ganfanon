package order

import (
	"context"
	"database/sql"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// HandleSourcingReviewStarted EV1（sourcing.review.started 消费入口，事务内）：
// 仅 SOURCING 时写 sourcing_review_at；已有选定事实（EV2 先落）→ 直跳
// SUPPLIER_SELECTED；已终态 / 非 SOURCING / 取消声明 → 幂等忽略不计死信不告警。
// 不产生第二份状态推进事件。
func (s *OrderService) HandleSourcingReviewStarted(ctx context.Context, tx *sql.Tx, ev model.SourcingReviewStartedEvent) error {
	o, err := s.deps.Store.GetOrderTx(ctx, tx, ev.OrderID, true)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	if o.Status != model.StatusSourcing || o.CancelRequestedAt != nil {
		return nil // 幂等忽略（含 CANCELLED 竞态，与 S17 同款）
	}
	if o.SupplierSelectedAt != nil {
		_, err := s.deps.Store.AdvanceSourcingToSelectedTx(ctx, tx, ev.OrderID, o.Version)
		return err // CAS 落败 = 并发已推进，幂等
	}
	_, err = s.deps.Store.AdvanceOrderTx(ctx, tx, ev.OrderID, model.StatusSourcing, o.Version, "sourcing_review_at")
	return err
}

// HandleSourcingSupplierSelected EV2（sourcing.supplier.selected 消费入口，事务内）：
// ① SOURCING_REVIEW → 推进 + 三列；② SOURCING → 先落选定事实（review 后到直跳）；
// ③ CANCELLED → 仅补选定历史（状态与 cancelled_at 不变）；④ 其他 → 幂等忽略。
// 三列均只在 supplier_selected_at IS NULL 时写、已有值不覆盖；selected_at 取事件原值。
func (s *OrderService) HandleSourcingSupplierSelected(ctx context.Context, tx *sql.Tx, ev model.SourcingSupplierSelectedEvent) error {
	if ev.OrderID == "" || ev.SupplierID == "" || ev.SelectedAt.IsZero() {
		return apperr.ErrInvalidParam
	}
	o, err := s.deps.Store.GetOrderTx(ctx, tx, ev.OrderID, true)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	switch o.Status {
	case model.StatusSourcingReview:
		_, err := s.deps.Store.SaveSupplierSelectionTx(ctx, tx, ev.OrderID, o.Version, ev.SupplierID, ev.QuoteLeadDays, ev.SelectedAt)
		return err
	case model.StatusSourcing:
		_, err := s.deps.Store.PersistSelectionFactsTx(ctx, tx, ev.OrderID, model.StatusSourcing, o.Version, ev.SupplierID, ev.QuoteLeadDays, ev.SelectedAt)
		return err
	case model.StatusCancelled:
		_, err := s.deps.Store.PersistSelectionFactsTx(ctx, tx, ev.OrderID, model.StatusCancelled, o.Version, ev.SupplierID, ev.QuoteLeadDays, ev.SelectedAt)
		return err
	default:
		return nil // 幂等忽略、不计死信不告警
	}
}
