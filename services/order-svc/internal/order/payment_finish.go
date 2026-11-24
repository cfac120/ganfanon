package order

import (
	"context"
	"database/sql"
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// ManualFinish OR20③ 人工标记完结（仅 SHIPPED 滞留 30d；CAS 前逐行快照调和、
// CAS 后完整复查——仅快照非 SUCCESS 新变 SUCCESS 退款）。
func (s *PaymentCoordinator) ManualFinish(ctx context.Context, orderID string, actor model.Actor) (*FinishResult, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if o.Status != model.StatusShipped {
		return nil, apperr.ErrFailedPrecondition
	}
	snapshot, err := s.snapshotBeforeFinish(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if err := s.finishOrder(ctx, orderID); err != nil {
		return nil, err
	}
	logger.Audit(logger.LFromContext(ctx), actor.UserID, ActionManualFinish, orderResource(o.OrderNo), ResultSuccess)
	// CAS 后完整复查：仅快照非 SUCCESS 新变 SUCCESS 退款；全部调和才 200。
	cur, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	freshRefs, err := s.deps.Store.ListPayments(ctx, orderID, model.PaymentBalance)
	if err != nil {
		return nil, err
	}
	if err := s.recheckAfterFinish(ctx, cur, freshRefs, snapshot); err != nil {
		return nil, err // 订单保持 COMPLETED，但返回真实错误
	}
	return &FinishResult{OrderID: orderID, Status: string(model.StatusCompleted)}, nil
}

func (s *PaymentCoordinator) snapshotBeforeFinish(ctx context.Context, orderID string) (map[string]model.PaymentStatus, error) {
	refs, err := s.deps.Store.ListPayments(ctx, orderID, model.PaymentBalance)
	if err != nil {
		return nil, err
	}
	// CAS 前快照：INIT 必须关单至 CLOSED；IN_PROGRESS / 查询 / 关单失败即中止。
	snapshot := make(map[string]model.PaymentStatus, len(refs))
	for _, r := range refs {
		resp, err := queryPaymentByRef(ctx, s.deps, r)
		if err != nil {
			return nil, err // 订单保持 SHIPPED，不得 CAS 不得写事件
		}
		st := protoPaymentStatus(resp.GetStatus())
		switch st {
		case model.PaymentInProgress:
			return nil, errPaymentInProgress
		case model.PaymentInit:
			cresp, err := s.deps.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()})
			if err != nil {
				return nil, err
			}
			if protoPaymentStatus(cresp.GetStatus()) != model.PaymentClosed {
				return nil, apperr.ErrFailedPrecondition
			}
			if err := writeBackCloseResult(ctx, s.deps, orderID, r, resp.GetPaymentNo(), cresp); err != nil {
				return nil, err
			}
			st = model.PaymentClosed
			snapshot[r.BizNo] = st
			continue
		}
		snapshot[r.BizNo] = st
		if err := writeBackQueryResult(ctx, s.deps, orderID, r.BizNo, resp); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func (s *PaymentCoordinator) finishOrder(ctx context.Context, orderID string) error {
	detail, err := s.deps.Store.GetOrderDetail(ctx, orderID)
	if err != nil {
		return err
	}
	// CAS + order.completed 同事务（affected=0 一律 409 且不写事件）。
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := s.deps.Store.GetOrderTx(ctx, tx, orderID, true)
		if err != nil {
			return err
		}
		if cur == nil || cur.Status != model.StatusShipped {
			return apperr.ErrFailedPrecondition
		}
		ok, err := s.deps.Store.FinishStuckOrderTx(ctx, tx, orderID, cur.Version)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		return s.deps.insertEvent(ctx, tx, orderID, event.TypeOrderCompleted, completedEvent(cur, detail.Items))
	})
}

func (s *PaymentCoordinator) recheckAfterFinish(ctx context.Context, o *model.Order, refs []model.PaymentRef, snapshot map[string]model.PaymentStatus) error {
	for _, r := range refs {
		resp, err := queryPaymentByRef(ctx, s.deps, r)
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				continue
			}
			upsertCompletedSagaQuiet(ctx, s.deps, o.ID, r.BizNo, err.Error(), "order: recheck saga failed")
			return err
		}
		st := protoPaymentStatus(resp.GetStatus())
		if st == model.PaymentSuccess && snapshot[r.BizNo] != model.PaymentSuccess {
			// 完结竞态新付款（CAS 前已 SUCCESS 的正常结清单不得退款）。
			if err := refundCompleted(ctx, s.deps, o, r.BizNo); err != nil {
				upsertCompletedSagaQuiet(ctx, s.deps, o.ID, r.BizNo, err.Error(), "order: recheck saga failed")
				return err
			}
			continue
		}
		switch st {
		case model.PaymentInProgress:
			upsertCompletedSagaQuiet(ctx, s.deps, o.ID, r.BizNo, "payment in progress", "order: recheck saga failed")
			return errPaymentInProgress
		case model.PaymentInit:
			cresp, err := s.deps.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()})
			if err != nil {
				upsertCompletedSagaQuiet(ctx, s.deps, o.ID, r.BizNo, err.Error(), "order: recheck close saga failed")
				return err
			}
			if err := writeBackCloseResult(ctx, s.deps, o.ID, r, resp.GetPaymentNo(), cresp); err != nil {
				return err
			}
		}
	}
	return nil
}
