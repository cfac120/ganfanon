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
	"go.uber.org/zap"
)

// advanceBalance FF9 尾款推进（消费 / 查单兜底共用）：台账回写 + CAS SHIPPED→
// COMPLETED + order.completed + Claim 同一事务；CAS 落败重读——已 COMPLETED
// 则新付款退款，仍 SHIPPED 按最新 version 重试。
func advanceBalance(ctx context.Context, d Deps, orderID, eventID string) error {
	return advanceBalancePayment(ctx, d, orderID, eventID, nil)
}

func advanceBalancePayment(ctx context.Context, d Deps, orderID, eventID string, ev *model.PaymentEvent) error {
	o, err := d.Store.GetOrder(ctx, orderID)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	if o.Status == model.StatusCompleted {
		if err := reconcileCompletedBalanceState(ctx, d, o, "", nil); err != nil {
			return err
		}
		if ev != nil {
			return recordSucceededEvent(ctx, d, *ev)
		}
		return nil
	}
	if o.Status == model.StatusCancelled {
		if ev != nil {
			if err := recordSucceededEvent(ctx, d, *ev); err != nil {
				return err
			}
		}
		return reconcileCancelledPayments(ctx, d, o, model.PaymentBalance)
	}
	if o.Status != model.StatusShipped {
		if ev != nil {
			return recordSucceededEvent(ctx, d, *ev)
		}
		return nil
	}
	refs, err := d.Store.ListPayments(ctx, orderID, model.PaymentBalance)
	if err != nil {
		return err
	}
	if eventID == "" && !hasSuccess(refs) {
		return nil
	}
	detail, err := d.Store.GetOrderDetail(ctx, orderID)
	if err != nil {
		return err
	}
	in := advanceInput{orderID: orderID, eventID: eventID, ev: ev, refs: refs, detail: detail}
	for range 3 {
		err := d.Tx(ctx, func(tx *sql.Tx) error {
			return advanceBalanceTx(ctx, d, tx, in)
		})
		if errors.Is(err, errCASConflict) {
			continue
		}
		if errors.Is(err, errAlreadyCompleted) {
			return reconcileCompletedBalanceState(ctx, d, o, "", nil)
		}
		if err == nil {
			logger.Audit(logger.LFromContext(ctx), systemUser, ActionAdvanceOrder, orderResource(o.OrderNo), ResultSuccess)
		}
		return err
	}
	return errCASConflict
}

// advanceBalanceTx 尾款推进的单事务体（FF9）：锁行复核 → Claim / 台账回写 →
// CAS SHIPPED→COMPLETED → order.completed。
func advanceBalanceTx(ctx context.Context, d Deps, tx *sql.Tx, in advanceInput) error {
	cur, err := d.Store.GetOrderTx(ctx, tx, in.orderID, true)
	if err != nil {
		return err
	}
	if cur == nil {
		return apperr.ErrNotFound
	}
	if cur.Status == model.StatusCompleted {
		return errAlreadyCompleted
	}
	if cur.Status != model.StatusShipped {
		return nil
	}
	if cur.CancelRequestedAt != nil {
		return apperr.ErrFailedPrecondition
	}
	if in.ev != nil {
		first, err := d.Claimer.ClaimProcessed(ctx, tx, in.eventID, "payment.succeeded")
		if err != nil {
			return err
		}
		if !first {
			return nil
		}
		if err := writeBackEventSuccessTx(ctx, d, tx, *in.ev); err != nil {
			return err
		}
	} else {
		if in.eventID != "" {
			first, err := d.Claimer.ClaimProcessed(ctx, tx, in.eventID, "payment.succeeded")
			if err != nil {
				return err
			}
			if !first {
				return nil
			}
		}
		if err := writeBackBalanceSuccessTx(ctx, d, tx, in.orderID, in.refs); err != nil {
			return err
		}
	}
	if err := validateTransition(model.StatusShipped, model.StatusCompleted); err != nil {
		return err
	}
	ok, err := d.Store.AdvanceOrderTx(ctx, tx, in.orderID, model.StatusShipped, cur.Version, "completed_at")
	if err != nil {
		return err
	}
	if !ok {
		return errCASConflict
	}
	return d.insertEvent(ctx, tx, in.orderID, event.TypeOrderCompleted, completedEvent(cur, in.detail.Items))
}

var errAlreadyCompleted = errors.New("order: already completed during balance advance")

// completedEvent order.completed payload（FF9 / §2.2：product_ids / items /
// customer_id / region_id 取下单快照，target_user_ids 发布方解析）。
func completedEvent(o *model.Order, items []model.OrderItem) model.OrderCompletedEvent {
	pidSeen := make(map[string]struct{}, len(items))
	pids := make([]string, 0, len(items))
	citems := make([]model.CompletedItem, 0, len(items))
	for _, it := range items {
		if _, ok := pidSeen[it.ProductID]; !ok {
			pidSeen[it.ProductID] = struct{}{}
			pids = append(pids, it.ProductID)
		}
		citems = append(citems, model.CompletedItem{
			SkuID: it.SkuID, ProductID: it.ProductID, Category: it.Category, Pattern: it.Pattern, Qty: it.Qty,
		})
	}
	return model.OrderCompletedEvent{
		OrderID: o.ID, ProductIDs: pids, TargetUserIDs: model.CustomerSalesSupplierTargets(o),
		CustomerID: o.CustomerID, RegionID: o.RegionID, Items: citems,
	}
}

func writeBackBalanceSuccessTx(ctx context.Context, d Deps, tx *sql.Tx, orderID string, refs []model.PaymentRef) error {
	for _, r := range refs {
		if r.Status != model.PaymentSuccess {
			continue
		}
		if err := d.Store.UpdatePaymentByBizNoTx(ctx, tx, model.PaymentRef{
			OrderID: orderID, BizNo: r.BizNo, PaymentNo: r.PaymentNo, Status: model.PaymentSuccess,
		}); err != nil {
			return err
		}
	}
	return nil
}

// upsertCompletedSagaQuiet 写 / 复用 refund_after_completed Saga 行；失败只记 WARN
// （msg 为调用场景文案），不改变调用方的返回路径。
func upsertCompletedSagaQuiet(ctx context.Context, d Deps, orderID, bizNo, reason, msg string) {
	if err := upsertRefundSaga(ctx, d, orderID, model.SagaRefundAfterCompleted, bizNo, reason); err != nil {
		logger.LFromContext(ctx).Warn(msg, zap.Error(err))
	}
}

// reconcileCompletedBalanceState COMPLETED 后尾款调和（FF9 / OR20③）：台账已 SUCCESS
// = 正常结清幂等；非 SUCCESS 而权威 SUCCESS = 竞态新付款 → REFUND-COMPLETED；
// IN_PROGRESS / 查询失败 → refund_after_completed Saga 持续调和。
// targetBizNo 非空用于验收 / 重开发现已人工完结后定向调和本次支付单。
// previousStatuses 为查单前台账快照，覆盖 QueryAndReconcile 已先回写权威状态的流程；
// 为 nil 时沿用当前台账（事件路径）。
func reconcileCompletedBalanceState(ctx context.Context, d Deps, o *model.Order, targetBizNo string, previousStatuses map[string]model.PaymentStatus) error {
	refs, err := d.Store.ListPayments(ctx, o.ID, model.PaymentBalance)
	if err != nil {
		return err
	}
	for _, r := range refs {
		statusBeforeQuery := r.Status
		if previousStatus, ok := previousStatuses[r.BizNo]; ok {
			statusBeforeQuery = previousStatus
		}
		if statusBeforeQuery == model.PaymentSuccess && r.BizNo != targetBizNo {
			continue // 非本次续跑单的正常完结记录保持幂等。
		}
		resp, err := queryPaymentByRef(ctx, d, r)
		if err != nil {
			if errors.Is(err, apperr.ErrNotFound) {
				continue
			}
			upsertCompletedSagaQuiet(ctx, d, o.ID, r.BizNo, err.Error(), "order: upsert completed saga failed")
			return err
		}
		if err := writeBackQueryResult(ctx, d, o.ID, r.BizNo, resp); err != nil {
			return err
		}
		switch protoPaymentStatus(resp.GetStatus()) {
		case model.PaymentSuccess:
			if err := refundCompleted(ctx, d, o, r.BizNo); err != nil {
				upsertCompletedSagaQuiet(ctx, d, o.ID, r.BizNo, err.Error(), "order: upsert completed saga failed")
				return err
			}
		case model.PaymentInProgress:
			upsertCompletedSagaQuiet(ctx, d, o.ID, r.BizNo, "payment in progress", "order: upsert completed saga failed")
		case model.PaymentInit:
			cresp, err := d.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()})
			if err != nil {
				upsertCompletedSagaQuiet(ctx, d, o.ID, r.BizNo, err.Error(), "order: upsert completed close saga failed")
				return err
			}
			if err := writeBackCloseResult(ctx, d, o.ID, r, resp.GetPaymentNo(), cresp); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeBackCloseResult(ctx context.Context, d Deps, orderID string, ref model.PaymentRef, queriedPaymentNo string, resp *paymentv1.ClosePaymentResponse) error {
	var no *string
	if ref.PaymentNo != nil {
		value := *ref.PaymentNo
		no = &value
	} else if queriedPaymentNo != "" {
		no = &queriedPaymentNo
	}
	return d.Tx(ctx, func(tx *sql.Tx) error {
		return d.Store.UpdatePaymentByBizNoTx(ctx, tx, model.PaymentRef{
			OrderID: orderID, BizNo: ref.BizNo, PaymentNo: no, Status: protoPaymentStatus(resp.GetStatus()),
		})
	})
}

// refundCompleted 确定性 REFUND-COMPLETED 退款 + 回写 + 指标 + 审计。
func refundCompleted(ctx context.Context, d Deps, o *model.Order, bizNo string) error {
	refundNo := bizNo + "-REFUND-COMPLETED"
	if _, err := d.Payments.Refund(ctx, &paymentv1.RefundRequest{RefundNo: refundNo, BizNo: bizNo}); err != nil {
		return err
	}
	var reported bool
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		reported, err = d.Store.MarkPaymentRefundedReportedTx(ctx, tx, o.ID, bizNo)
		return err
	}); err != nil {
		// 调用方据此写 / 复用 refund_after_completed，未回写不得记成功。
		return err
	}
	if !reported {
		return nil
	}
	d.Metrics.IncPaymentSucceededAfterCompleted()
	logger.Audit(logger.LFromContext(ctx), systemUser, ActionAutoRefundAfterCompleted, orderResource(o.OrderNo), ResultSuccess)
	return nil
}
