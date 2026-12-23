package service

import (
	"context"
	"database/sql"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"

	"github.com/cfac120/ganfanon/pkg/logger"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Confirm 实现支付确认（PAY6 / PAY5 / PAY16）：
//
//  1. 按 payment_no 定位行（无记录 → NotFound；本步尚未取占位，无需释放）；
//  2. 取 CONFIRM 占位（InFlight → Aborted）；
//  3. 重读当前行，以库内金额 / expire_at 验 HMAC（不符 → InvalidArgument + rejected 审计）；
//  4. PAY5 ② CONFIRM 短路矩阵：SUCCESS → 幂等返回原结果（含已过期的既有 SUCCESS，
//     PAY6 限定）；CLOSED / REFUNDED → FailedPrecondition；INIT / FAILED 才检查
//     过期与最新 seq（重开后旧单失去扣款资格）；
//  5. 决策器 90/10：异常 → Internal；成功 → 在当前单与最新 seq 行的同一事务内复核并
//     条件更新 SUCCESS + trade_no，affected=1 才发布 succeeded + 写 SUCCESS 缓存；失败 →
//     FAILED（非终态可重试，不写缓存）。两处条件更新落败均回读：SUCCESS 走幂等返回，
//     其余 FailedPrecondition（不得覆盖关单或重开结果）。
func (s *Service) Confirm(ctx context.Context, paymentNo, payToken string) (resp *paymentv1.ConfirmPayResponse, err error) {
	rec, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if rec == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}

	release, _, aerr := s.acquirePlaceholder(ctx, rec.BizNo, opConfirm)
	if aerr != nil {
		return nil, aerr
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		if rerr := release(); rerr != nil {
			resp = nil
			err = rerr
		}
	}()

	// 取占位后重读：验签两侧一律取库内回读值（PAY2 / PAY6）。
	rec, ferr = s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if rec == nil {
		return nil, status.Error(codes.NotFound, "payment: payment not found")
	}
	// 判定顺序登记（PAY6「必须校验 pay_token」/ PAY5 ① ② CONFIRM 短路矩阵 / PAY11 优先级）：
	// 一律先读 MySQL 权威状态并取占位，随后先验 HMAC（fail-closed，PAY6），再落 ② 的短路矩阵；
	// 终态占位命中也不跳过验签——终态缓存只作加速，不替代 pay_token 校验。
	// 该顺序已由 PAY6「判定顺序登记（2026-11-05 修订）」入档，本注释与需求登记同源。
	if !verifyPayToken(payToken, rec, s.hmacKey) {
		s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "rejected")
		return nil, status.Error(codes.InvalidArgument, "payment: invalid pay_token")
	}

	switch rec.Status {
	case model.StatusSuccess:
		// 幂等返回原结果（含 trade_no）；终态不因过期改判（PAY6 限定）。
		s.audit(ctx, "idem_replay_hit", "payment:"+paymentNo, "success")
		return s.confirmResponse(rec), nil
	case model.StatusClosed, model.StatusRefunded:
		s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "rejected")
		return nil, status.Error(codes.FailedPrecondition, "payment: payment is closed")
	}

	// INIT / FAILED：过期与最新 seq 前置判定（PAY6 唯一有效单约束）。
	if s.now().After(rec.ExpireAt) {
		s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "rejected")
		return nil, status.Error(codes.FailedPrecondition, "payment: payment expired")
	}
	latest, ferr := s.store.FindLatestByOrderType(ctx, rec.OrderID, rec.PaymentType)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if latest == nil || latest.Seq != rec.Seq {
		s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "rejected")
		return nil, status.Error(codes.FailedPrecondition, "payment: not the latest payment")
	}

	ok, derr := s.decide()
	if derr != nil {
		s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "failed")
		logger.LFromContext(ctx).Error("payment: decide failed", zap.Error(derr))
		return nil, status.Error(codes.Internal, "payment: internal error")
	}

	if ok {
		return s.confirmSuccess(ctx, paymentNo, rec, &completed)
	}

	// 模拟扣款失败 → FAILED（非终态，可对同一 payment_no 重试，PAY16）。
	return s.confirmFailed(ctx, rec)
}

// confirmSuccess 是决策成功的首次 SUCCESS 分支（PAY6 / PAY13 / PAY5 ④）：
// 当前单行与最新 seq 行按固定顺序加锁，锁内复核后条件更新；随后发事件、写终态缓存。
func (s *Service) confirmSuccess(ctx context.Context, paymentNo string, rec *model.Transaction, completed *bool) (*paymentv1.ConfirmPayResponse, error) {
	tradeNo := newTradeNo()
	done, merr := s.markPaymentLinearized(ctx, rec, tradeNo, true)
	if merr != nil {
		return nil, errToStatus(ctx, merr)
	}
	if !done {
		return s.confirmReread(ctx, paymentNo)
	}
	re, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if re == nil {
		return nil, status.Error(codes.Internal, "payment: transaction missing after success")
	}
	// 真实首次 SUCCESS：先 best-effort 发布事件，再写终态缓存（PAY13 / PAY5 ④）。
	s.publishEvent(ctx, EventTypeSucceeded, re)
	if cerr := s.idem.Complete(ctx, rec.BizNo, opConfirm, model.StatusSuccess); cerr != nil {
		// 缓存失败返回 Unavailable，但不撤销 DB（PAY5 末段 / 计划步骤 8）。
		return nil, s.redisUnavailable(ctx, opConfirm, cerr)
	}
	*completed = true
	s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "success")
	return s.confirmResponse(re), nil
}

// confirmFailed 是模拟扣款失败的 FAILED 分支（PAY16）：非终态，可对同一 payment_no 重试。
func (s *Service) confirmFailed(ctx context.Context, rec *model.Transaction) (*paymentv1.ConfirmPayResponse, error) {
	done, merr := s.markPaymentLinearized(ctx, rec, "", false)
	if merr != nil {
		return nil, errToStatus(ctx, merr)
	}
	if !done {
		return s.confirmReread(ctx, rec.PaymentNo)
	}
	re, ferr := s.store.FindByPaymentNo(ctx, rec.PaymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if re == nil {
		return nil, status.Error(codes.Internal, "payment: transaction missing after failure")
	}
	s.audit(ctx, "confirm_payment", "payment:"+rec.PaymentNo, "failed")
	return s.confirmResponse(re), nil
}

// markPaymentLinearized 将最新 seq 复核与状态迁移放在同一事务：先锁当前支付单，
// 再锁同 (order_id,payment_type) 的最新行。重开先提交时，锁内复核失败且不更新旧单。
func (s *Service) markPaymentLinearized(ctx context.Context, rec *model.Transaction, tradeNo string, success bool) (bool, error) {
	var done bool
	err := s.tx(ctx, func(tx *sql.Tx) error {
		current, err := s.store.FindByPaymentNoForUpdate(ctx, tx, rec.PaymentNo)
		if err != nil {
			return err
		}
		if current == nil {
			return status.Error(codes.NotFound, "payment: payment not found")
		}
		if current.Status != model.StatusInit && current.Status != model.StatusFailed {
			return nil
		}
		latest, err := s.store.FindLatestForUpdate(ctx, tx, current.OrderID, current.PaymentType)
		if err != nil {
			return err
		}
		if latest == nil || latest.Seq != current.Seq {
			return nil
		}
		var updateErr error
		if success {
			done, updateErr = s.store.MarkPaymentSuccessTx(ctx, tx, current.PaymentNo, tradeNo)
		} else {
			done, updateErr = s.store.MarkPaymentFailedTx(ctx, tx, current.PaymentNo)
			// PAY16 幂等重入：当前行已是 FAILED 且仍为最新 seq 时，MySQL 的 affected rows 为 0
			// （SET status='FAILED' 未改变任何列值，并非 CAS 落败）。此时目标状态已达成，视为 done，
			// 不得转入 confirmReread —— 那会把可重试的 FAILED 误判为状态冲突并回 FailedPrecondition。
			if updateErr == nil && !done && current.Status == model.StatusFailed {
				done = true
			}
		}
		return updateErr
	})
	return done, err
}

// confirmReread 是 CAS affected=0 的回读分支：SUCCESS 走幂等返回，
// 其他状态按 FailedPrecondition（不得覆盖关单结果，PAY6）。
func (s *Service) confirmReread(ctx context.Context, paymentNo string) (*paymentv1.ConfirmPayResponse, error) {
	re, ferr := s.store.FindByPaymentNo(ctx, paymentNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if re != nil && re.Status == model.StatusSuccess {
		s.audit(ctx, "idem_replay_hit", "payment:"+paymentNo, "success")
		return s.confirmResponse(re), nil
	}
	s.audit(ctx, "confirm_payment", "payment:"+paymentNo, "rejected")
	return nil, status.Error(codes.FailedPrecondition, "payment: payment state changed")
}

// confirmResponse 装配确认响应（trade_no 仅在 SUCCESS 时非空）。
func (s *Service) confirmResponse(rec *model.Transaction) *paymentv1.ConfirmPayResponse {
	resp := &paymentv1.ConfirmPayResponse{
		PaymentNo: rec.PaymentNo,
		Status:    transactionStatusEnum(rec.Status),
	}
	if rec.TradeNo != nil {
		resp.TradeNo = *rec.TradeNo
	}
	return resp
}
