package order

import (
	"context"
	"database/sql"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// LatestPayment GET /orders/{id}/payments/latest（七字段无 token；先统一裁决）。
func (s *PaymentCoordinator) LatestPayment(ctx context.Context, orderID string, kind model.PaymentType, actor model.Actor) (*PaymentView, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if !orderParticipant(o, actor) {
		return nil, apperr.ErrForbidden
	}
	refs, err := s.QueryAndReconcile(ctx, orderID, kind)
	if err != nil {
		return nil, err
	}
	cur := currentPayment(refs)
	if cur == nil {
		return nil, apperr.ErrNotFound
	}
	resp, err := queryPaymentByRef(ctx, s.deps, *cur)
	if err != nil {
		return nil, err
	}
	return viewFromQuery(resp, o.ID), nil
}

// GetPaymentByNo GET /payments/{payment_no}（收银台取数全字段含 token；本人订单）。
func (s *PaymentCoordinator) GetPaymentByNo(ctx context.Context, paymentNo string, actor model.Actor) (*CashierView, error) {
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{PaymentNo: &paymentNo})
	if err != nil {
		return nil, err
	}
	o, err := s.deps.Store.GetOrder(ctx, resp.GetOrderId())
	if err != nil {
		return nil, err
	}
	if o == nil || o.CustomerID != actor.UserID {
		return nil, apperr.ErrNotFound
	}
	if o.CancelRequestedAt != nil {
		// OR14：取消声明后仍可读支付状态，但不得发放新支付凭据——本端点回带 pay_token，故 409。
		return nil, apperr.ErrFailedPrecondition
	}
	if _, err := s.QueryAndReconcile(ctx, o.ID, protoPaymentType(resp.GetPaymentType())); err != nil {
		return nil, err
	}
	// 裁决后重取权威凭据（台账 payment_no 仅最近已知值）。
	fresh, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{PaymentNo: &paymentNo})
	if err != nil {
		return nil, err
	}
	v := viewFromQuery(fresh, o.ID)
	return &CashierView{PaymentView: *v, PayToken: fresh.GetPayToken()}, nil
}

// ConfirmPay 收银台确认付款（先核订单状态 / 无取消声明，再原样透传 pay_token）。
func (s *PaymentCoordinator) ConfirmPay(ctx context.Context, paymentNo, payToken string, actor model.Actor) (*PaymentView, error) {
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{PaymentNo: &paymentNo})
	if err != nil {
		return nil, err
	}
	o, err := s.cashierOrder(ctx, resp.GetOrderId(), actor)
	if err != nil {
		return nil, err
	}
	kind := protoPaymentType(resp.GetPaymentType())
	if o.CancelRequestedAt != nil ||
		(kind == model.PaymentDeposit && o.Status != model.StatusPending) ||
		(kind == model.PaymentBalance && o.Status != model.StatusShipped) {
		return nil, apperr.ErrFailedPrecondition
	}
	cresp, err := s.deps.Payments.ConfirmPay(ctx, &paymentv1.ConfirmPayRequest{PaymentNo: paymentNo, PayToken: payToken})
	if err != nil {
		return nil, err
	}
	return &PaymentView{PaymentNo: paymentNo, Status: string(protoPaymentStatus(cresp.GetStatus())), OrderID: o.ID}, nil
}

// ClosePay 收银台取消支付（只关支付单，不取消订单）。
func (s *PaymentCoordinator) ClosePay(ctx context.Context, paymentNo string, actor model.Actor) (*PaymentView, error) {
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{PaymentNo: &paymentNo})
	if err != nil {
		return nil, err
	}
	o, err := s.cashierOrder(ctx, resp.GetOrderId(), actor)
	if err != nil {
		return nil, err
	}
	cresp, err := s.deps.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: paymentNo})
	if err != nil {
		return nil, err
	}
	return &PaymentView{PaymentNo: paymentNo, Status: string(protoPaymentStatus(cresp.GetStatus())), OrderID: o.ID}, nil
}

func (s *PaymentCoordinator) cashierOrder(ctx context.Context, orderID string, actor model.Actor) (*model.Order, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil || o.CustomerID != actor.UserID {
		return nil, apperr.ErrNotFound
	}
	return o, nil
}

// QueryAndReconcile OR4 统一裁决（详情 / latest / 收银台 / 查单兜底共用）：
// 遍历全部台账行逐行 QueryPayment 回写 → 按订单状态推进 / 退款调和 → 返回最新台账。
func (s *PaymentCoordinator) QueryAndReconcile(ctx context.Context, orderID string, kind model.PaymentType) ([]model.PaymentRef, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	refs, err := s.deps.Store.ListPayments(ctx, orderID, kind)
	if err != nil {
		return nil, err
	}
	// 先留存查单前台账快照：COMPLETED 后须据此区分正常结清与竞态新付款，
	// 不能让本轮回写把新 SUCCESS 误记成既有正常结清。
	previousStatuses := make(map[string]model.PaymentStatus, len(refs))
	for _, r := range refs {
		previousStatuses[r.BizNo] = r.Status
	}
	for _, r := range refs {
		resp, err := queryPaymentByRef(ctx, s.deps, r)
		if err != nil {
			return nil, err
		}
		if err := writeBackQueryResult(ctx, s.deps, orderID, r.BizNo, resp); err != nil {
			return nil, err
		}
	}
	switch o.Status {
	case model.StatusPending:
		// OR14：取消声明后「读支付状态仍允许，但不得据此推进」——上方逐行回写照常，
		// 只跳过补推进；写路径与 Kafka 路径仍由 advanceDeposit 拒绝。
		if kind == model.PaymentDeposit && o.CancelRequestedAt == nil {
			if err := advanceDeposit(ctx, s.deps, orderID, ""); err != nil {
				return nil, err
			}
		}
	case model.StatusCancelled:
		if err := reconcileCancelledPayments(ctx, s.deps, o, kind); err != nil {
			return nil, err
		}
	case model.StatusShipped:
		if kind == model.PaymentBalance {
			if err := advanceBalance(ctx, s.deps, orderID, ""); err != nil {
				return nil, err
			}
		}
	case model.StatusCompleted:
		if kind == model.PaymentBalance {
			if err := reconcileCompletedBalanceState(ctx, s.deps, o, "", previousStatuses); err != nil {
				return nil, err
			}
		}
	}
	return s.deps.Store.ListPayments(ctx, orderID, kind)
}

// HandlePaymentEvent PAY13 消费入口（组件⑤ consumer 调用）：succeeded 按类型
// 推进（同事务 Claim）；closed / refunded 只调和台账，不改订单状态。
func (s *PaymentCoordinator) HandlePaymentEvent(ctx context.Context, ev model.PaymentEvent, eventType string) error {
	// eventType 为 Kafka header 的 dot.case（§2.2 跨服务契约）。
	switch eventType {
	case "payment.succeeded":
		if ev.PaymentType == model.PaymentBalance {
			return advanceBalancePayment(ctx, s.deps, ev.OrderID, ev.EventID, &ev)
		}
		return advanceDepositPayment(ctx, s.deps, ev.OrderID, ev.EventID, &ev)
	case "payment.closed", "payment.refunded":
		st := model.PaymentClosed
		if eventType == "payment.refunded" {
			st = model.PaymentRefunded
		}
		no := ev.PaymentNo
		return s.deps.Tx(ctx, func(tx *sql.Tx) error {
			return s.deps.Store.UpdatePaymentByBizNoTx(ctx, tx, model.PaymentRef{
				OrderID: ev.OrderID, BizNo: ev.BizNo, PaymentNo: &no, Status: st,
			})
		})
	default:
		return nil
	}
}

func viewFromQuery(resp *paymentv1.QueryPaymentResponse, orderID string) *PaymentView {
	v := &PaymentView{
		PaymentNo: resp.GetPaymentNo(), Status: string(protoPaymentStatus(resp.GetStatus())),
		Amount: resp.GetAmount().GetAmount(), CurrencyCode: resp.GetAmount().GetCurrencyCode(),
		PaymentType: string(protoPaymentType(resp.GetPaymentType())), OrderID: orderID,
	}
	if v.CurrencyCode == "" {
		v.CurrencyCode = "USD"
	}
	if resp.GetExpireAt() != nil {
		t := resp.GetExpireAt().AsTime()
		v.ExpireAt = &t
	}
	return v
}

func protoPaymentType(t paymentv1.PaymentType) model.PaymentType {
	if t == paymentv1.PaymentType_PAYMENT_TYPE_BALANCE {
		return model.PaymentBalance
	}
	return model.PaymentDeposit
}

// orderParticipant OR11 详情 / latest 参与者归属（C 本人 / S 快照 / I 当前 /
// SUP 选定含取消后 / A·SA 全量）。
func orderParticipant(o *model.Order, actor model.Actor) bool {
	switch actor.Role {
	case jwtx.RoleAdmin, jwtx.RoleSeniorAdmin:
		return true
	case jwtx.RoleCustomer:
		return o.CustomerID == actor.UserID
	case jwtx.RoleSales:
		return o.SalesID != nil && *o.SalesID == actor.UserID
	case jwtx.RoleInspector:
		return o.InspectorID != nil && *o.InspectorID == actor.UserID
	case jwtx.RoleSupplier:
		if o.SupplierID == nil || *o.SupplierID != actor.UserID {
			return false
		}
		return supplierVisible(o)
	default:
		return false
	}
}

func supplierVisible(o *model.Order) bool {
	if o.SupplierSelectedAt != nil {
		return true
	}
	switch o.Status {
	case model.StatusSupplierSelected, model.StatusInProduction, model.StatusQcPassed, model.StatusShipped, model.StatusCompleted:
		return true
	default:
		return false
	}
}
