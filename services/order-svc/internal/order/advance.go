package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
)

// advanceDeposit OR4 / OR6 / CR5 共用的定金推进裁决（事件消费 / 查单兜底 /
// 签章补推进同一实现，禁止各写一份）。eventID 非空 = Kafka 路径（同事务
// ClaimProcessed）；空 = REST 查单路径（仅以乐观锁 CAS 幂等，免 Claim）。
// 顺序：读订单 → 状态分支 → 本地合同判据 → 券核销（事务外网络调用）→
// 单事务双段推进 + #4 + order.confirmed +（Claim）。
func advanceDeposit(ctx context.Context, d Deps, orderID, eventID string) error {
	return advanceDepositPayment(ctx, d, orderID, eventID, nil)
}

// advanceInput 推进事务体的事务外读侧输入（refs / detail 在重试循环外读取一次，事务内只读）。
type advanceInput struct {
	orderID string
	eventID string
	ev      *model.PaymentEvent
	refs    []model.PaymentRef
	detail  *model.OrderDetail
}

func advanceDepositPayment(ctx context.Context, d Deps, orderID, eventID string, ev *model.PaymentEvent) error {
	o, err := d.Store.GetOrder(ctx, orderID)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	if o.Status == model.StatusCancelled {
		if ev != nil {
			if err := recordSucceededEvent(ctx, d, *ev); err != nil {
				// 台账已 CLOSED（取消关单同步回写 / payment.closed 先到）时终态不得回退：
				// 跳过 SUCCESS 回写，仍按 OR4 / OR13③ 走下方确定性退款（REFUNDED 可从 CLOSED 写入）。
				if !errors.Is(err, store.ErrNoLegalTransition) {
					return err
				}
			}
		}
		return reconcileCancelledPayments(ctx, d, o, model.PaymentDeposit)
	}
	if o.Status != model.StatusPending {
		if ev != nil {
			return recordSucceededEvent(ctx, d, *ev)
		}
		return nil
	}
	if o.CancelRequestedAt != nil {
		return apperr.ErrFailedPrecondition
	}
	if o.ContractSignedAt == nil {
		// 未签合同只阻断订单推进；事件对应支付行仍须落 SUCCESS 并 Claim。
		if ev != nil {
			return recordSucceededEvent(ctx, d, *ev)
		}
		return nil
	}
	refs, err := d.Store.ListPayments(ctx, orderID, model.PaymentDeposit)
	if err != nil {
		return err
	}
	if eventID == "" && !hasSuccess(refs) {
		return nil
	}

	if o.CouponID != nil {
		if err := redeemForAdvance(ctx, d, o); err != nil {
			if errors.Is(err, errOrderCancelled) {
				return nil
			}
			return err
		}
	}

	detail, err := d.Store.GetOrderDetail(ctx, orderID)
	if err != nil {
		return err
	}
	in := advanceInput{orderID: orderID, eventID: eventID, ev: ev, refs: refs, detail: detail}
	for attempt := 0; attempt < 3; attempt++ {
		err := d.Tx(ctx, func(tx *sql.Tx) error {
			return advanceDepositTx(ctx, d, tx, in)
		})
		if errors.Is(err, errCASConflict) {
			continue
		}
		if errors.Is(err, errCancelledDuringAdvance) {
			return reconcileCancelledPayments(ctx, d, o, model.PaymentDeposit)
		}
		if err == nil {
			logger.Audit(logger.LFromContext(ctx), systemUser, ActionAdvanceOrder, orderResource(o.OrderNo), ResultSuccess)
		}
		return err
	}
	return errCASConflict
}

// advanceDepositTx 定金推进的单事务体（OR6 双段推进同事务）：锁行复核 → Claim / 台账回写
// → CAS PENDING→CONFIRMED → #4 → CAS CONFIRMED→SOURCING → order.confirmed。
func advanceDepositTx(ctx context.Context, d Deps, tx *sql.Tx, in advanceInput) error {
	cur, err := d.Store.GetOrderTx(ctx, tx, in.orderID, true)
	if err != nil {
		return err
	}
	if cur == nil {
		return apperr.ErrNotFound
	}
	if cur.Status != model.StatusPending {
		if cur.Status == model.StatusCancelled {
			return errCancelledDuringAdvance
		}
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
		if err := writeBackDepositSuccessTx(ctx, d, tx, in.orderID, in.refs); err != nil {
			return err
		}
	}
	if err := validateTransition(model.StatusPending, model.StatusConfirmed); err != nil {
		return err
	}
	ok, err := d.Store.AdvanceOrderTx(ctx, tx, in.orderID, model.StatusPending, cur.Version, "confirmed_at")
	if err != nil {
		return err
	}
	if !ok {
		return errCASConflict
	}
	if targets := SalesTargetsOrWarn(ctx, cur); len(targets) > 0 {
		if err := d.insertEvent(ctx, tx, in.orderID, event.TypeOrderDepositPaid, model.OrderDepositPaidEvent{
			OrderID: in.orderID, TargetUserIDs: targets,
		}); err != nil {
			return err
		}
	}
	if err := validateTransition(model.StatusConfirmed, model.StatusSourcing); err != nil {
		return err
	}
	ok, err = d.Store.AdvanceOrderTx(ctx, tx, in.orderID, model.StatusConfirmed, cur.Version+1, "sourcing_at")
	if err != nil {
		return err
	}
	if !ok {
		return errCASConflict
	}
	return d.insertEvent(ctx, tx, in.orderID, event.TypeOrderConfirmed, model.OrderConfirmedEvent{
		OrderID: in.orderID, SalesID: cur.SalesID, Categories: dedupCategories(in.detail.Items),
		QualityStandard: cur.QualityStandard, CurrencyCode: cur.CurrencyCode,
		TotalAmount: cur.TotalAmount, Items: confirmedItems(in.detail.Items),
	})
}

// 内部哨兵：事务内 CAS 落败 / 取消竞态——调用方重读重决策（不得当普通错误上抛）。
var (
	errCASConflict            = errors.New("order: advance cas conflict")
	errCancelledDuringAdvance = errors.New("order: cancelled during advance")
	// errOrderCancelled 核销业务失败已完成取消编排——推进必须停止、消费成功返回。
	errOrderCancelled = errors.New("order: cancelled after redeem business failure")
)

// redeemForAdvance 核销与错误分类（OR4）：OK 且 result != SUCCESS 才进取消；
// 瞬态错误先 QueryCouponOperation 裁决——已核销继续推进，未核销返回瞬态错误
// 交 OB7 重试（不得标 WithRetryable 盲重试 RedeemCoupon）。
func redeemForAdvance(ctx context.Context, d Deps, o *model.Order) error {
	resp, err := d.Coupons.RedeemCoupon(ctx, &productv1.RedeemCouponRequest{
		CouponId: *o.CouponID, OrderId: o.ID, CustomerId: o.CustomerID,
		CouponAmount: &commonv1.Money{Amount: o.CouponAmount, CurrencyCode: "USD"},
	})
	if err == nil {
		if resp.GetResult() == productv1.RedeemResult_REDEEM_RESULT_SUCCESS {
			return nil
		}
		// 业务失败（券被并发抢用等）→ 退定金 + Void + 取消（OR7 PENDING 路径）→ #30。
		if err := runCancel(ctx, d, o, model.SagaCancelPending, systemUser); err != nil {
			return err
		}
		return errOrderCancelled
	}
	if !isTransientCode(grpcCodeOf(err)) {
		return err
	}
	qresp, qerr := d.Coupons.QueryCouponOperation(ctx, &productv1.QueryCouponOperationRequest{OrderId: o.ID})
	if qerr != nil {
		return qerr // 查询仍失败 → 瞬态错误交 OB7
	}
	if qresp.GetResult() == productv1.RedeemResult_REDEEM_RESULT_SUCCESS {
		return nil // 超时但已核销 → 继续推进
	}
	return err // 未核销（UNSPECIFIED）→ 返回原瞬态错误交 OB7 重试
}

// isTransientCode OR4 瞬态错误集（Aborted / Unavailable / DeadlineExceeded /
// ResourceExhausted；按真实 gRPC code 判定，Aborted 与 FailedPrecondition 哨兵同值）。
func isTransientCode(c codes.Code) bool {
	return c == codes.Aborted || c == codes.Unavailable || c == codes.DeadlineExceeded || c == codes.ResourceExhausted
}

// reconcileCancelledPayments CANCELLED 后逐行调和：INIT / FAILED 关单、SUCCESS 做
// REFUND-CANCEL 确定性退款并回写；IN_PROGRESS 登记 Saga 后留待下轮，不阻断其余行。
func reconcileCancelledPayments(ctx context.Context, d Deps, o *model.Order, kind model.PaymentType) error {
	refs, err := d.Store.ListPayments(ctx, o.ID, kind)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if err := reconcileCancelledPaymentRef(ctx, d, o, r); err != nil {
			if sagaErr := upsertRefundSaga(ctx, d, o.ID, model.SagaRefundAfterCancel, r.BizNo, err.Error()); sagaErr != nil {
				logger.LFromContext(ctx).Warn("order: upsert refund saga failed", zap.Error(sagaErr))
			}
			if errors.Is(err, errPaymentInProgress) {
				continue
			}
			return err
		}
	}
	return nil
}

// reconcileCancelledPaymentRef 是取消前台账与 refund_after_cancel Saga 共用的行级调和。
func reconcileCancelledPaymentRef(ctx context.Context, d Deps, o *model.Order, r model.PaymentRef) error {
	resp, err := queryPaymentByRef(ctx, d, r)
	if err != nil {
		return err
	}
	if err := writeBackQueryResult(ctx, d, o.ID, r.BizNo, resp); err != nil {
		return err
	}
	switch protoPaymentStatus(resp.GetStatus()) {
	case model.PaymentSuccess:
		return refundCancelledSuccess(ctx, d, o, r)
	case model.PaymentInit, model.PaymentFailed:
		cresp, err := d.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()})
		if err != nil {
			return err
		}
		switch protoPaymentStatus(cresp.GetStatus()) {
		case model.PaymentSuccess:
			return refundCancelledSuccess(ctx, d, o, r)
		case model.PaymentInProgress:
			return errPaymentInProgress
		case model.PaymentClosed, model.PaymentRefunded:
			return writeBackCloseResult(ctx, d, o.ID, r, resp.GetPaymentNo(), cresp)
		default:
			return fmt.Errorf("order: close cancelled payment %s returned %s", r.BizNo, cresp.GetStatus())
		}
	case model.PaymentInProgress:
		return errPaymentInProgress
	default: // CLOSED / REFUNDED
		return nil
	}
}

func refundCancelledSuccess(ctx context.Context, d Deps, o *model.Order, r model.PaymentRef) error {
	refundNo := r.BizNo + "-REFUND-CANCEL"
	if _, err := d.Payments.Refund(ctx, &paymentv1.RefundRequest{RefundNo: refundNo, BizNo: r.BizNo}); err != nil {
		return err
	}
	refunded := model.PaymentRef{OrderID: o.ID, BizNo: r.BizNo, PaymentNo: r.PaymentNo, Status: model.PaymentRefunded}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		return d.Store.UpdatePaymentByBizNoTx(ctx, tx, refunded)
	}); err != nil {
		return err
	}
	d.Metrics.IncPaymentSucceededAfterCancel()
	logger.Audit(logger.LFromContext(ctx), systemUser, ActionAutoRefundAfterCancel, orderResource(o.OrderNo), ResultSuccess)
	return nil
}

// upsertRefundSaga 退款类 Saga 行写 / 复用（OR13：按唯一键查既有行复用，
// UNIQUE 并发兜底；不改订单状态、不重入取消）。
func upsertRefundSaga(ctx context.Context, d Deps, orderID string, action model.SagaAction, bizNo, reason string) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		existing, err := d.Store.GetSagaByOrderActionTx(ctx, tx, orderID, action, bizNo)
		if err != nil {
			return err
		}
		if existing != nil {
			return nil // 复用既有行，worker 续跑
		}
		now := d.Clock.Now()
		return d.Store.UpsertSagaTx(ctx, tx, model.SagaCompensation{
			ID: newID(), OrderID: orderID, Action: action, PaymentBizNo: bizNo,
			Reason: &reason, Attempts: 0, Status: model.SagaRetrying, CreatedAt: now, UpdatedAt: now,
		})
	})
}

// writeBackDepositSuccessTx 消费路径台账回写（O1 更新点②：按事件 biz_no 定位、
// 回填 payment_no 再置 SUCCESS；空号行按既有 biz_no 续跑口径）。
func writeBackDepositSuccessTx(ctx context.Context, d Deps, tx *sql.Tx, orderID string, refs []model.PaymentRef) error {
	for _, r := range refs {
		if r.Status != model.PaymentSuccess {
			continue
		}
		row := model.PaymentRef{OrderID: orderID, BizNo: r.BizNo, PaymentNo: r.PaymentNo, Status: model.PaymentSuccess}
		if err := d.Store.UpdatePaymentByBizNoTx(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}

// writeBackEventSuccessTx 只更新事件指定的台账行，绝不把其他历史重开单一并置 SUCCESS。
func writeBackEventSuccessTx(ctx context.Context, d Deps, tx *sql.Tx, ev model.PaymentEvent) error {
	no := ev.PaymentNo
	return d.Store.UpdatePaymentByBizNoTx(ctx, tx, model.PaymentRef{
		OrderID: ev.OrderID, BizNo: ev.BizNo, PaymentNo: &no, Status: model.PaymentSuccess,
	})
}

func recordSucceededEvent(ctx context.Context, d Deps, ev model.PaymentEvent) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		first, err := d.Claimer.ClaimProcessed(ctx, tx, ev.EventID, "payment.succeeded")
		if err != nil {
			return err
		}
		if !first {
			return nil
		}
		return writeBackEventSuccessTx(ctx, d, tx, ev)
	})
}

// hasSuccess 台账是否存在 SUCCESS 行。
func hasSuccess(refs []model.PaymentRef) bool {
	for _, r := range refs {
		if r.Status == model.PaymentSuccess {
			return true
		}
	}
	return false
}

// dedupCategories order.confirmed.categories 自 order_items.category 去重聚合
// （OR6 / §2.2：不回查 product-svc；排序保证 payload 稳定）。
func dedupCategories(items []model.OrderItem) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		if _, ok := seen[it.Category]; ok {
			continue
		}
		seen[it.Category] = struct{}{}
		out = append(out, it.Category)
	}
	sort.Strings(out)
	return out
}

// confirmedItems order.confirmed.items[] 下单快照（product_name/spec/qty）。
func confirmedItems(items []model.OrderItem) []model.ConfirmedItem {
	out := make([]model.ConfirmedItem, 0, len(items))
	for _, it := range items {
		out = append(out, model.ConfirmedItem{ProductName: it.ProductName, Spec: it.Spec, Qty: it.Qty})
	}
	return out
}
