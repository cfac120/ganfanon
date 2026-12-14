package service

import (
	"context"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"

	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Close 实现关单（PAY12 / PAY16）：
//
//  1. 查当前行（无记录 → NotFound）；非终态（INIT / FAILED）才读 CONFIRM 占位，
//     PENDING → Aborted（不得关掉正在被确认的单）；
//  2. CAS 只匹配 INIT：affected=1 → 发布 payment.closed 一次 + 审计 success；
//  3. affected=0 回读：SUCCESS → FailedPrecondition（禁止覆盖 SUCCESS，调用方转 model.Refund）；
//     CLOSED → 幂等成功；FAILED / REFUNDED → 返回当前状态（FAILED 关单为 no-op，
//     取消编排照常继续，PAY16）。
//
// 没有 CLOSE Redis 键、不新增定时器。
func (s *Service) Close(ctx context.Context, paymentNo string) (*paymentv1.ClosePaymentResponse, error) {
	rec, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if rec == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}

	// 在飞判定与 CAS 的窗口口径登记（PAY12 / GC32）：本检查与下方 CAS 之间存在
	// 「占位读取后、CAS 前 ConfirmPay 取得 CONFIRM 占位」的固有窗口；GC32 的硬断言由
	// MySQL CAS 兜底——ClosePayment 只匹配 INIT，MarkPaymentSuccessTx 只匹配 INIT/FAILED，
	// 故不覆盖 SUCCESS、不双重扣款；窗口内落败的 ConfirmPay 回读 CLOSED → FailedPrecondition。
	if rec.Status == model.StatusInit || rec.Status == model.StatusFailed {
		pending, perr := s.idem.Pending(ctx, rec.BizNo, opConfirm)
		if perr != nil {
			return nil, s.redisUnavailable(ctx, opConfirm, perr)
		}
		if pending {
			return nil, status.Error(codes.Aborted, "payment: confirm in flight")
		}
	}

	_, closed, err := s.closeAndAnnounce(ctx, paymentNo)
	if err != nil {
		return nil, err
	}
	if closed {
		return &paymentv1.ClosePaymentResponse{
			Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED,
		}, nil
	}

	// affected=0 回读分支（CAS 仅匹配 INIT，回读穷尽非 INIT 态）。
	re, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if re == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}
	switch re.Status {
	case model.StatusSuccess:
		s.audit(ctx, "close_payment", "payment:"+paymentNo, "rejected")
		return nil, status.Error(codes.FailedPrecondition, "payment: cannot close paid payment")
	case model.StatusClosed:
		s.audit(ctx, "idem_replay_hit", "payment:"+paymentNo, "success")
	case model.StatusFailed:
		// FAILED no-op：审计 success，取消编排照常继续（计划审计表登记点）。
		s.audit(ctx, "close_payment", "payment:"+paymentNo, "success")
	}
	return &paymentv1.ClosePaymentResponse{Status: transactionStatusEnum(re.Status)}, nil
}

// closeAndAnnounce 执行 CAS 关单；首次命中时回读、发布 payment.closed 并写审计（PAY12 / PAY14），
// 返回回读行与本次是否真正关单。
func (s *Service) closeAndAnnounce(ctx context.Context, paymentNo string) (*model.Transaction, bool, error) {
	closed, cerr := s.store.ClosePayment(ctx, paymentNo)
	if cerr != nil {
		return nil, false, errToStatus(ctx, cerr)
	}
	if !closed {
		return nil, false, nil
	}
	re, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, false, errToStatus(ctx, ferr)
	}
	if re == nil {
		return nil, false, status.Error(codes.NotFound, "payment: payment not found")
	}
	s.publishEvent(ctx, EventTypeClosed, re)
	s.audit(ctx, "close_payment", "payment:"+paymentNo, "success")
	return re, true, nil
}
