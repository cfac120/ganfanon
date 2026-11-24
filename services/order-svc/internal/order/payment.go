package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"go.uber.org/zap"
)

// PaymentCredentials 创建类响应凭据（OR16 / FF9 / PAY17）。
type PaymentCredentials struct {
	PaymentNo string
	PayToken  string
	BizNo     string
	Seq       int
	ExpireAt  time.Time
}

// PaymentView latest 七字段（无 pay_token，§9.3 / OR4）。
type PaymentView struct {
	PaymentNo    string     `json:"payment_no"`
	Amount       string     `json:"amount"`
	CurrencyCode string     `json:"currency_code"`
	ExpireAt     *time.Time `json:"expire_at"`
	Status       string     `json:"status"`
	PaymentType  string     `json:"payment_type"`
	OrderID      string     `json:"order_id"`
}

// CashierView 收银台取数全字段（含 pay_token / order_id，OR19 / PAY11）。
type CashierView struct {
	PaymentView
	PayToken string `json:"pay_token"`
}

// FinishResult 人工完结响应（OR20③）。
type FinishResult struct {
	OrderID string `json:"order_id"`
	Status  string `json:"status"`
}

// AcceptOrder FF9 客户验收（SHIPPED → 创建 BALANCE 支付单；台账幂等续跑）。
func (s *PaymentCoordinator) AcceptOrder(ctx context.Context, orderID string, actor model.Actor) (*PaymentCredentials, error) {
	o, err := s.customerOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.Status != model.StatusShipped || o.CancelRequestedAt != nil {
		return nil, apperr.ErrFailedPrecondition
	}
	cred, err := s.createOrResume(ctx, o, model.PaymentBalance)
	if err != nil {
		return nil, err
	}
	// 凭据返回前再次确认 SHIPPED；已被人工完结 → 不返回凭据，调和（FF9）。
	cur, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, apperr.ErrNotFound
	}
	if cur.Status == model.StatusCompleted {
		if err := reconcileCompletedBalanceState(ctx, s.deps, cur, cred.BizNo, nil); err != nil {
			return nil, err
		}
		return nil, apperr.ErrFailedPrecondition
	}
	if cur.Status == model.StatusCancelled || cur.CancelRequestedAt != nil {
		if err := reconcileCancelledPayments(ctx, s.deps, cur, model.PaymentBalance); err != nil {
			return nil, err
		}
		return nil, apperr.ErrFailedPrecondition
	}
	if cur.Status != model.StatusShipped {
		return nil, apperr.ErrFailedPrecondition
	}
	return cred, nil
}

// ReopenPayment PAY17 重开（POST /orders/{id}/payments；台账驱动、不读幂等头）。
func (s *PaymentCoordinator) ReopenPayment(ctx context.Context, orderID string, kind model.PaymentType, actor model.Actor) (*PaymentCredentials, error) {
	o, err := s.customerOrder(ctx, orderID, actor)
	if err != nil {
		return nil, err
	}
	if o.CancelRequestedAt != nil {
		return nil, apperr.ErrFailedPrecondition
	}
	switch kind {
	case model.PaymentDeposit:
		if o.Status != model.StatusPending {
			return nil, apperr.ErrFailedPrecondition
		}
	case model.PaymentBalance:
		if o.Status != model.StatusShipped {
			return nil, apperr.ErrFailedPrecondition
		}
	default:
		return nil, apperr.ErrInvalidParam
	}
	cred, err := s.createOrResume(ctx, o, kind)
	if err != nil {
		return nil, err
	}
	cur, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		return nil, apperr.ErrNotFound
	}
	if cur.Status == model.StatusCancelled || cur.CancelRequestedAt != nil {
		if err := reconcileCancelledPayments(ctx, s.deps, cur, kind); err != nil {
			return nil, err
		}
		return nil, apperr.ErrFailedPrecondition
	}
	if kind == model.PaymentBalance && cur.Status == model.StatusCompleted {
		if err := reconcileCompletedBalanceState(ctx, s.deps, cur, cred.BizNo, nil); err != nil {
			return nil, err
		}
		return nil, apperr.ErrFailedPrecondition
	}
	if (kind == model.PaymentDeposit && cur.Status != model.StatusPending) ||
		(kind == model.PaymentBalance && cur.Status != model.StatusShipped) {
		return nil, apperr.ErrFailedPrecondition
	}
	return cred, nil
}

// createOrResume 台账驱动的创建 / 续跑（O1 / PAY17）：空号行按原 biz_no 续跑；
// 本地状态先 QueryPayment 取权威；IN_PROGRESS 409 不新建；仅权威 CLOSED/FAILED
// 才 seq+1；reopen_rejected 删预插保留原 seq；确定性拒绝删预插。
func (s *PaymentCoordinator) createOrResume(ctx context.Context, o *model.Order, kind model.PaymentType) (*PaymentCredentials, error) {
	refs, err := s.deps.Store.ListPayments(ctx, o.ID, kind)
	if err != nil {
		return nil, err
	}
	max := maxSeqRow(refs)
	if max != nil && max.PaymentNo == nil {
		// 空号 = 受理前中断：以既有 biz_no 重驱 CreatePayment，不得递增 seq。
		return s.createPayment(ctx, createPaymentRequest{order: o, kind: kind, seq: max.Seq, bizNo: max.BizNo})
	}
	if max != nil {
		resp, err := queryPaymentByRef(ctx, s.deps, *max)
		if err != nil {
			return nil, err
		}
		if err := writeBackQueryResult(ctx, s.deps, o.ID, max.BizNo, resp); err != nil {
			return nil, err
		}
		switch protoPaymentStatus(resp.GetStatus()) {
		case model.PaymentInProgress:
			return nil, errPaymentInProgress
		case model.PaymentInit, model.PaymentSuccess:
			// 未过期 INIT / 已 SUCCESS：返回原单凭据，不新建。
			return credentialsFromQuery(resp, max.Seq, max.BizNo), nil
		case model.PaymentClosed, model.PaymentFailed:
			seq := max.Seq + 1
			bizNo := fmt.Sprintf("%s-%s-%d", o.ID, kind, seq)
			if err := s.preinsertLedger(ctx, o.ID, kind, seq, bizNo); err != nil {
				return nil, err
			}
			return s.createPayment(ctx, createPaymentRequest{order: o, kind: kind, seq: seq, bizNo: bizNo, preinserted: true})
		default:
			return nil, apperr.ErrFailedPrecondition
		}
	}
	// 无台账：首次创建 seq=1。
	bizNo := fmt.Sprintf("%s-%s-1", o.ID, kind)
	if err := s.preinsertLedger(ctx, o.ID, kind, 1, bizNo); err != nil {
		return nil, err
	}
	return s.createPayment(ctx, createPaymentRequest{order: o, kind: kind, seq: 1, bizNo: bizNo, preinserted: true})
}

func (s *PaymentCoordinator) preinsertLedger(ctx context.Context, orderID string, kind model.PaymentType, seq int, bizNo string) error {
	err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.InsertPaymentTx(ctx, tx, model.PaymentRef{
			OrderID: orderID, PaymentType: kind, Seq: seq, BizNo: bizNo,
			Status: model.PaymentInit, CreatedAt: s.deps.Clock.Now(),
		})
	})
	if err != nil && !errors.Is(err, store.ErrDuplicatePaymentPK) {
		return err
	}
	return nil // PK 冲突 = 已写，续跑复用
}

// createPaymentRequest createPayment 的具名入参：seq / bizNo 为台账定位；
// preinserted 标记本次行已由 preinsertLedger 预插（reopen_rejected 且原单 seq 更小时据此删回）。
type createPaymentRequest struct {
	order       *model.Order
	kind        model.PaymentType
	seq         int
	bizNo       string
	preinserted bool
}

// createPayment 调 CreatePayment 并按响应调和台账（O1）。
func (s *PaymentCoordinator) createPayment(ctx context.Context, in createPaymentRequest) (*PaymentCredentials, error) {
	o, kind, seq, bizNo := in.order, in.kind, in.seq, in.bizNo
	amount, err := s.paymentAmount(o, kind)
	if err != nil {
		return nil, err
	}
	pt := paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT
	if kind == model.PaymentBalance {
		pt = paymentv1.PaymentType_PAYMENT_TYPE_BALANCE
	}
	resp, err := s.deps.Payments.CreatePayment(ctx, &paymentv1.CreatePaymentRequest{
		BizNo: bizNo, OrderId: o.ID,
		Amount:         &commonv1.Money{Amount: amount, CurrencyCode: "USD"},
		PaymentType:    pt,
		PaymentMethod:  paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY,
		TimeoutMinutes: paymentTimeoutMin,
		Seq:            uint32(seq),
	})
	if err != nil {
		if isDeterministicReject(err) {
			if deleteErr := s.deletePending(ctx, o.ID, kind, seq); deleteErr != nil {
				return nil, errors.Join(err, deleteErr)
			}
		}
		return nil, err
	}
	insertedOriginal := false
	if resp.GetReopenRejected() && in.preinserted && int(resp.GetSeq()) != seq {
		// 原单 seq 更小：删本次预插行；若原行也缺失，直接按响应完整补写。
		if err := s.deletePending(ctx, o.ID, kind, seq); err != nil {
			return nil, err
		}
		insertedOriginal, err = s.insertResponseLedger(ctx, o.ID, kind, resp)
		if err != nil {
			return nil, err
		}
	}
	if !insertedOriginal {
		if err := s.writeBackCreate(ctx, o.ID, resp); err != nil {
			return nil, err
		}
	}
	logger.Audit(logger.LFromContext(ctx), o.CustomerID, ActionCreatePayment, paymentResource(resp.GetPaymentNo()), ResultSuccess)
	return &PaymentCredentials{
		PaymentNo: resp.GetPaymentNo(), PayToken: resp.GetPayToken(),
		BizNo: resp.GetBizNo(), Seq: int(resp.GetSeq()), ExpireAt: expireAtOrZero(resp.GetExpireAt()),
	}, nil
}

func (s *PaymentCoordinator) paymentAmount(o *model.Order, kind model.PaymentType) (string, error) {
	if kind == model.PaymentDeposit {
		return depositAmount(o.TotalAmount)
	}
	deposit, err := depositAmount(o.TotalAmount)
	if err != nil {
		return "", err
	}
	return balanceAmount(o.TotalAmount, deposit)
}

func (s *PaymentCoordinator) deletePending(ctx context.Context, orderID string, kind model.PaymentType, seq int) error {
	err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.DeletePendingPaymentTx(ctx, tx, orderID, kind, seq)
	})
	if err != nil {
		logger.LFromContext(ctx).Warn("order: delete pending ledger failed", zap.Error(err))
	}
	return err
}

func (s *PaymentCoordinator) writeBackCreate(ctx context.Context, orderID string, resp *paymentv1.CreatePaymentResponse) error {
	no := resp.GetPaymentNo()
	row := model.PaymentRef{OrderID: orderID, BizNo: resp.GetBizNo(), Seq: int(resp.GetSeq()),
		PaymentNo: &no, Status: protoPaymentStatus(resp.GetStatus())}
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.UpdatePaymentByBizNoTx(ctx, tx, row)
	})
}

func (s *PaymentCoordinator) insertResponseLedger(ctx context.Context, orderID string, kind model.PaymentType, resp *paymentv1.CreatePaymentResponse) (bool, error) {
	no := resp.GetPaymentNo()
	err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.InsertPaymentTx(ctx, tx, model.PaymentRef{
			OrderID: orderID, PaymentType: kind, Seq: int(resp.GetSeq()), BizNo: resp.GetBizNo(),
			PaymentNo: &no, Status: protoPaymentStatus(resp.GetStatus()), CreatedAt: s.deps.Clock.Now(),
		})
	})
	if errors.Is(err, store.ErrDuplicatePaymentPK) || errors.Is(err, store.ErrDuplicatePaymentBizNo) {
		return false, nil
	}
	return err == nil, err
}

func credentialsFromQuery(resp *paymentv1.QueryPaymentResponse, seq int, bizNo string) *PaymentCredentials {
	c := &PaymentCredentials{PaymentNo: resp.GetPaymentNo(), PayToken: resp.GetPayToken(), BizNo: bizNo, Seq: seq}
	if resp.GetExpireAt() != nil {
		c.ExpireAt = resp.GetExpireAt().AsTime()
	}
	return c
}

func maxSeqRow(refs []model.PaymentRef) *model.PaymentRef {
	if len(refs) == 0 {
		return nil
	}
	best := &refs[0]
	for i := range refs {
		if refs[i].Seq > best.Seq {
			best = &refs[i]
		}
	}
	return best
}

// customerOrder 客户本人订单校验（收银台 / 验收 / 重开共用）。
func (s *PaymentCoordinator) customerOrder(ctx context.Context, orderID string, actor model.Actor) (*model.Order, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if o.CustomerID != actor.UserID {
		return nil, apperr.ErrForbidden
	}
	return o, nil
}
