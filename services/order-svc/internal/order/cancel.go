package order

import (
	"context"
	"database/sql"
	"errors"

	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/google/uuid"
)

// newID 对外 ID 一律应用层 UUID v4（GC27，禁自增主键）。
func newID() string { return uuid.NewString() }

// runCancel OR7 / OR8 取消完整编排（三区间共用幂等实现；action 决定补偿集合与
// 事件集合：生产后不退不回滚不发 order.cancelled）。前台 / 核销失败 / EV8 / worker 重入共用。
func runCancel(ctx context.Context, d Deps, o *model.Order, action model.SagaAction, actorID string) error {
	l := logger.LFromContext(ctx)
	o, action, completed, err := prepareCancellation(ctx, d, o, action)
	if err != nil {
		return err
	}
	if completed {
		return nil
	}
	inProduction := action == model.SagaCancelInProduction

	// 1. 支付清理（生产后区间跳过——不退定金）。
	if !inProduction {
		if err := reconcileCancelDeposits(ctx, d, o); err != nil {
			return err
		}
	}

	// 2. 券回滚（仅 coupon_id 非空且非生产后区间）。
	if !inProduction && o.CouponID != nil {
		if err := rollbackForCancel(ctx, d, o); err != nil {
			return err
		}
	}

	// 3. 合同作废。
	if err := voidCancelledContract(ctx, d, o); err != nil {
		return err
	}

	// 4. 终态 CAS + 两取消事件同事务。
	if err := finalizeCancellation(ctx, d, o, action); err != nil {
		return err
	}
	logger.Audit(l, actorID, ActionCancelOrder, orderResource(o.OrderNo), ResultSuccess)
	return nil
}

// prepareCancellation 声明取消或复用既有声明，并统一以持久化 Saga action 续跑。
func prepareCancellation(ctx context.Context, d Deps, o *model.Order, action model.SagaAction) (*model.Order, model.SagaAction, bool, error) {
	reusePersistedAction := o.CancelRequestedAt != nil
	if o.CancelRequestedAt == nil {
		casConflict := false
		err := d.Tx(ctx, func(tx *sql.Tx) error {
			ok, err := d.Store.DeclareCancellationTx(ctx, tx, o.ID, o.Version, action)
			if err != nil {
				return err
			}
			if !ok {
				casConflict = true
				return errCASConflict
			}
			return nil
		})
		if err != nil && !errors.Is(err, errCASConflict) {
			return nil, action, false, err
		}
		cur, err := d.Store.GetOrder(ctx, o.ID)
		if err != nil {
			return nil, action, false, err
		}
		if cur == nil {
			return nil, action, false, apperr.ErrNotFound
		}
		if cur.Status == model.StatusCancelled {
			return cur, action, true, nil
		}
		if cur.CancelRequestedAt == nil {
			return nil, action, false, apperr.ErrFailedPrecondition
		}
		o = cur
		if casConflict {
			reusePersistedAction = true
		}
	}
	if reusePersistedAction {
		// 无论直接重入还是声明 CAS 落败，都以既有 Saga 的 action 为准。
		err := d.Tx(ctx, func(tx *sql.Tx) error {
			for _, candidate := range []model.SagaAction{
				model.SagaCancelPending,
				model.SagaCancelBeforeProduction,
				model.SagaCancelInProduction,
			} {
				row, err := d.Store.GetSagaByOrderActionTx(ctx, tx, o.ID, candidate, "")
				if err != nil {
					return err
				}
				if row != nil {
					action = row.Action
					return nil
				}
			}
			return apperr.ErrFailedPrecondition
		})
		if err != nil {
			return nil, action, false, err
		}
	}
	return o, action, false, nil
}

func reconcileCancelDeposits(ctx context.Context, d Deps, o *model.Order) error {
	refs, err := d.Store.ListPayments(ctx, o.ID, model.PaymentDeposit)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if err := reconcileCancelPayment(ctx, d, o, r); err != nil {
			return err
		}
	}
	return nil
}

func voidCancelledContract(ctx context.Context, d Deps, o *model.Order) error {
	if _, err := d.Contracts.VoidContract(ctx, &cav1.VoidContractRequest{OrderId: o.ID}); err != nil {
		if !errors.Is(err, apperr.ErrNotFound) {
			return err
		}
	} else if o.ContractSignedAt != nil {
		return d.Tx(ctx, func(tx *sql.Tx) error {
			return d.Store.ClearContractSignedAtTx(ctx, tx, o.ID)
		})
	}
	return nil
}

func finalizeCancellation(ctx context.Context, d Deps, o *model.Order, action model.SagaAction) error {
	inProduction := action == model.SagaCancelInProduction
	return d.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := d.Store.GetOrderTx(ctx, tx, o.ID, true)
		if err != nil {
			return err
		}
		if cur == nil {
			return apperr.ErrNotFound
		}
		if cur.Status == model.StatusCancelled {
			return nil // 终态已提交（worker 重入发现已完成，只补 Saga 状态由调用方处理）
		}
		ok, err := d.Store.FinalizeCancellationTx(ctx, tx, o.ID, cur.Version)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.ErrFailedPrecondition
		}
		if !inProduction {
			if err := d.insertEvent(ctx, tx, o.ID, event.TypeOrderCancelled, model.OrderCancelledEvent{
				OrderID: o.ID,
			}); err != nil {
				return err
			}
		}
		return d.insertEvent(ctx, tx, o.ID, event.TypeOrderCancelledNotified, model.OrderCancelledNotifiedEvent{
			OrderID: o.ID, TargetUserIDs: model.CustomerSalesSupplierTargets(cur),
		})
	})
}

// reconcileCancelPayment 取消编排行级支付裁决（OR7）：SUCCESS 退款 / INIT、FAILED
// 关单（冲突或结果未知先回读重决策，不得在 SUCCESS 上继续关单；关单成功同步回写
// 台账 CLOSED）/ IN_PROGRESS
// 稳定 409 拒绝取消 / CLOSED、REFUNDED 跳过。
func reconcileCancelPayment(ctx context.Context, d Deps, o *model.Order, r model.PaymentRef) error {
	resp, err := queryPaymentByRef(ctx, d, r)
	if err != nil {
		return err
	}
	if err := writeBackQueryResult(ctx, d, o.ID, r.BizNo, resp); err != nil {
		return err
	}
	switch protoPaymentStatus(resp.GetStatus()) {
	case model.PaymentSuccess:
		return refundDeterministic(ctx, d, o, r.BizNo, "CANCEL")
	case model.PaymentInit, model.PaymentFailed:
		if cresp, err := d.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()}); err != nil {
			// 冲突或结果未知 → 回读重决策（PAY12）：已 SUCCESS 立即转同款 Refund。
			reread, rerr := queryPaymentByRef(ctx, d, r)
			if rerr != nil {
				return rerr
			}
			if protoPaymentStatus(reread.GetStatus()) == model.PaymentSuccess {
				return refundDeterministic(ctx, d, o, r.BizNo, "CANCEL")
			}
			if protoPaymentStatus(reread.GetStatus()) == model.PaymentInProgress {
				return errPaymentInProgress
			}
			return err
		} else {
			// 关单成功 → 按响应状态裁决（与 advance.go 关单分支同款）：CLOSED / REFUNDED 同步
			// 回写台账（OR7；payment.closed 事件幂等兜底）；SUCCESS 立即转同款 Refund。
			switch protoPaymentStatus(cresp.GetStatus()) {
			case model.PaymentSuccess:
				return refundDeterministic(ctx, d, o, r.BizNo, "CANCEL")
			case model.PaymentInProgress:
				return errPaymentInProgress
			case model.PaymentClosed, model.PaymentRefunded:
				return writeBackCloseResult(ctx, d, o.ID, r, resp.GetPaymentNo(), cresp)
			default:
				return fmt.Errorf("order: close cancelled payment %s returned %s", r.BizNo, cresp.GetStatus())
			}
		}
	case model.PaymentInProgress:
		return errPaymentInProgress
	default: // CLOSED / REFUNDED
		return nil
	}
}

// errPaymentInProgress IN_PROGRESS 稳定 409 拒绝取消（OR7 / PAY11 ⑤）。
var errPaymentInProgress = apperr.ErrFailedPrecondition.WithMessage("payment is being processed, please try again later")

// queryPaymentByRef 空号行按既有 biz_no 查询、非空行按 payment_no（O1 / OR4）。
func queryPaymentByRef(ctx context.Context, d Deps, r model.PaymentRef) (*paymentv1.QueryPaymentResponse, error) {
	req := &paymentv1.QueryPaymentRequest{}
	if r.PaymentNo != nil {
		req.PaymentNo = r.PaymentNo
	} else {
		bizNo := r.BizNo
		req.BizNo = &bizNo
	}
	return d.Payments.QueryPayment(ctx, req)
}

// writeBackQueryResult 查单回读同步回写台账（O1 更新点③，幂等）。本地已处终态
// （CLOSED / REFUNDED）而权威回传另一状态时镜像不回退、保留本地终态，由调用方按
// 权威状态继续裁决（如 CANCELLED 后 SUCCESS → OR13③ 退款，REFUNDED 可从 CLOSED 写入）。
func writeBackQueryResult(ctx context.Context, d Deps, orderID, bizNo string, resp *paymentv1.QueryPaymentResponse) error {
	status := protoPaymentStatus(resp.GetStatus())
	if status == model.PaymentInProgress {
		return nil
	}
	no := resp.GetPaymentNo()
	row := model.PaymentRef{OrderID: orderID, BizNo: bizNo, PaymentNo: &no, Status: status}
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		return d.Store.UpdatePaymentByBizNoTx(ctx, tx, row)
	})
	if errors.Is(err, store.ErrNoLegalTransition) {
		return nil
	}
	return err
}

// refundDeterministic 确定性退款（PAY7：refund_no = {biz_no}-REFUND-{suffix}，
// 按 biz_no 查重第二道防线；全额退不传 amount）。
func refundDeterministic(ctx context.Context, d Deps, o *model.Order, bizNo, suffix string) error {
	refundNo := bizNo + "-REFUND-" + suffix
	if _, err := d.Payments.Refund(ctx, &paymentv1.RefundRequest{RefundNo: refundNo, BizNo: bizNo}); err != nil {
		return err
	}
	row := model.PaymentRef{OrderID: o.ID, BizNo: bizNo, Status: model.PaymentRefunded}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		return d.Store.UpdatePaymentByBizNoTx(ctx, tx, row)
	}); err != nil {
		// 取消声明对应的 Saga 会继续重入，未回写不得进入取消终态。
		return err
	}
	return nil
}

// rollbackForCancel 券回滚裁决（OR7 / PR19）：OK 须判 RollbackResult——
// ROLLED_BACK / NOOP_NOT_REDEEMED 继续，FAILED（含 UNSPECIFIED 防御）上抛交取消 Saga
// 重试（PR19「order-svc 据此区分补偿后续动作」，不得把 OK+FAILED 当回滚成功）；
// 调用错误先 QueryCouponOperation——未核销继续，仍 SUCCESS 重入 Rollback 一次。
func rollbackForCancel(ctx context.Context, d Deps, o *model.Order) error {
	req := &productv1.RollbackCouponRequest{CouponId: *o.CouponID, OrderId: o.ID}
	resp, err := d.Coupons.RollbackCoupon(ctx, req)
	if err == nil {
		return rollbackResultErr(resp)
	}
	qresp, qerr := d.Coupons.QueryCouponOperation(ctx, &productv1.QueryCouponOperationRequest{OrderId: o.ID})
	if qerr != nil {
		return qerr
	}
	if qresp.GetResult() != productv1.RedeemResult_REDEEM_RESULT_SUCCESS {
		return nil // 当前无有效核销，继续取消
	}
	resp, err = d.Coupons.RollbackCoupon(ctx, req)
	if err != nil {
		return err
	}
	return rollbackResultErr(resp)
}

// rollbackResultErr PR19 出参裁决：ROLLED_BACK / NOOP_NOT_REDEEMED 为成功；
// FAILED（含 UNSPECIFIED 防御）回滚失败 → 上抛交取消声明 Saga 行重入重试。
func rollbackResultErr(resp *productv1.RollbackCouponResponse) error {
	switch resp.GetResult() {
	case productv1.RollbackResult_ROLLBACK_RESULT_ROLLED_BACK, productv1.RollbackResult_ROLLBACK_RESULT_NOOP_NOT_REDEEMED:
		return nil
	default:
		return fmt.Errorf("order: coupon rollback failed (result=%s)", resp.GetResult())
	}
}

// CancelOrder 前台取消入口（OR8 四区间；客户限本人订单，A/SA 全量由 handler 门禁）。
// 成功返回 OR11 详情快照（§9.3 cancel 行）。
func (s *OrderService) CancelOrder(ctx context.Context, orderID string, actor model.Actor) (*model.OrderDetail, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if actor.Role == jwtx.RoleCustomer && o.CustomerID != actor.UserID {
		return nil, apperr.ErrForbidden
	}
	if !canCancel(o.Status) {
		return nil, apperr.ErrFailedPrecondition
	}
	if err := runCancel(ctx, s.deps, o, cancelActionFor(o.Status), actor.UserID); err != nil {
		return nil, err
	}
	return s.deps.Store.GetOrderDetail(ctx, orderID)
}

// ReenterCancel Saga worker 取消类重入（OR13：每轮重入完整幂等编排，而非只重放
// 最后一个 RPC；终态与 Outbox 已提交则幂等成功，调用方只补置 SUCCEEDED）。
func (s *OrderService) ReenterCancel(ctx context.Context, orderID string, action model.SagaAction) error {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	if o.Status == model.StatusCancelled {
		return nil // 终态已提交，幂等成功
	}
	if !model.IsCancelAction(action) {
		return fmt.Errorf("order: reenter cancel: not a cancel action %q", action)
	}
	return runCancel(ctx, s.deps, o, action, systemUser)
}
