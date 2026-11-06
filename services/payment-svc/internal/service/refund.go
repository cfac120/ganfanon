package service

import (
	"context"
	"database/sql"
	"errors"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"

	"github.com/cfac120/ganfanon/pkg/logger"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errRefundReplayExisting 是事务内 InsertRefund 撞 refunds.refund_no UNIQUE 后的内部
// 控制信号：回滚事务，改由事务外新查询读回既有退款行再幂等重放（GR104）。
// 不能在同一事务内用快照读转读——REPEATABLE READ 的 read view 早于对手提交，
// 冲突后的普通 SELECT 看不到已提交行，会把落败方误映射为 Unavailable。
var errRefundReplayExisting = errors.New("payment: refund replay existing")

// Refund 实现同步退款（PAY7 / PAY8 / PAY9 / PAY16 / PAY5）：
//
//  1. REFUND 占位（InFlight → Aborted；Terminal 不在此短路，一律交 ② 按 MySQL 查历史）；
//  2. 原单（biz_no）不存在 → NotFound；同 refund_no / 同 biz_no 任一既有退款行命中
//     （第二道防线）→ 幂等跳过：回既有行 refund_no + REFUNDED，不写新行、不改状态、
//     不重复发事件；
//  3. 源态非 SUCCESS → FailedPrecondition（非法迁移，PAY16）；
//  4. optional Money 传入值仅作一致性比对：不等 → InvalidArgument（PAY7 唯一登记处）；
//  5. 事务内锁原行复查两道防线与 SUCCESS，插 refunds（金额 = 原单 SUCCESS 金额；
//     idempotency_key 缺省回填 refund_no、显式异值原样落库 + WARN）并置原单 REFUNDED；
//     refund_no 撞 UNIQUE 时回滚事务、转由事务外查询读回既有行幂等重放（GR104）；
//  6. 提交后 best-effort 发布 payment.refunded（amount 与 refund_amount 均取原单值）、
//     写 REFUNDED 终态缓存、同步返回。
func (s *Service) Refund(ctx context.Context, in RefundInput) (resp *paymentv1.RefundResponse, err error) {
	release, held, aerr := s.acquirePlaceholder(ctx, in.BizNo, opRefund)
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

	replayResp, orig, perr := s.refundPrecheck(ctx, in)
	if perr != nil {
		return nil, perr
	}
	if replayResp != nil {
		return replayResp, nil
	}

	replayed, terr := s.refundInTx(ctx, in, orig)
	if terr != nil {
		if errors.Is(terr, errRefundReplayExisting) {
			// 事务已回滚；新查询不受原事务 read view 约束，能看到对手已提交的退款行。
			r, ferr := s.store.FindRefundByNo(ctx, in.RefundNo)
			if ferr != nil {
				return nil, errToStatus(ctx, ferr)
			}
			if r == nil {
				return nil, status.Error(codes.Internal, "payment: refund replay target missing")
			}
			return s.refundReplay(ctx, r, orig.PaymentNo)
		}
		if status.Code(terr) != codes.Unknown {
			return nil, terr
		}
		return nil, errToStatus(ctx, terr)
	}
	if replayed != nil {
		return s.refundReplay(ctx, replayed, orig.PaymentNo)
	}

	// 提交后：best-effort 发布 + 终态缓存 + 审计（PAY13 / PAY5 ④ / PAY14）。
	s.publishRefundEvent(ctx, orig, in.RefundNo)
	if held {
		if cerr := s.idem.Complete(ctx, in.BizNo, opRefund, model.StatusRefunded); cerr != nil {
			return nil, s.redisUnavailable(ctx, opRefund, cerr)
		}
	}
	completed = true
	s.audit(ctx, "refund_payment", "payment:"+orig.PaymentNo, "success")
	return &paymentv1.RefundResponse{
		RefundNo: in.RefundNo,
		Status:   paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED,
	}, nil
}

// refundPrecheck 是 Refund 的事务外前置段（PAY5 ② / PAY7）：返回命中既有退款行时的
// 幂等响应、原支付单行与错误；响应非 nil 时调用方直接返回，不再进入事务。
//
// PAY5 ① 的缓存终态命中不在此提前返回：② 的 REFUND 查历史（按 refund_no 与按 biz_no 两道防线）
// 统一在下方执行——既保证以 MySQL 为权威（缓存终态而库内无退款行时继续执行），又让审计
// resource 能取到原支付单 payment_no（L20 ④）。
func (s *Service) refundPrecheck(ctx context.Context, in RefundInput) (*paymentv1.RefundResponse, *model.Transaction, error) {
	orig, ferr := s.store.FindByBizNo(ctx, in.BizNo)
	if ferr != nil {
		return nil, nil, errToStatus(ctx, ferr)
	}
	if orig == nil {
		// 原单不存在 → 无实体可关联，resource 按 L20 ② 取固定占位 "-"：不得把 biz_no 塞进
		// payment: 槽位（那等于指向一个库里不存在的 payment_no，GW5 的精确检索查不到）。
		s.audit(ctx, "refund_payment", "-", "rejected")
		return nil, nil, status.Error(codes.NotFound, "payment: original payment not found")
	}
	if existing, ferr := s.store.FindRefundByNo(ctx, in.RefundNo); ferr != nil {
		return nil, nil, errToStatus(ctx, ferr)
	} else if existing != nil {
		resp, rerr := s.refundReplay(ctx, existing, orig.PaymentNo)
		return resp, nil, rerr
	}
	if existing, ferr := s.store.FindRefundByBizNo(ctx, in.BizNo); ferr != nil {
		return nil, nil, errToStatus(ctx, ferr)
	} else if existing != nil {
		resp, rerr := s.refundReplay(ctx, existing, orig.PaymentNo)
		return resp, nil, rerr
	}
	if orig.Status != model.StatusSuccess {
		s.audit(ctx, "refund_payment", "payment:"+orig.PaymentNo, "rejected")
		return nil, nil, status.Error(codes.FailedPrecondition, "payment: original payment not success")
	}
	if in.Amount != nil && !amountEqual(in.Amount.Amount, orig.Amount) {
		// 传入值不作退款金额来源，仅一致性比对（PAY7 唯一登记处）。
		s.audit(ctx, "refund_payment", "payment:"+orig.PaymentNo, "rejected")
		return nil, nil, status.Error(codes.InvalidArgument, "payment: refund amount mismatch")
	}
	return nil, orig, nil
}

// refundInTx 是 Refund 的短事务段落库段（PAY7 / PAY8 / GR104）：返回事务内命中的
// 既有退款行，冲突控制信号仍经 error 返回调用方分类。
func (s *Service) refundInTx(ctx context.Context, in RefundInput, orig *model.Transaction) (*model.Refund, error) {
	var replayed *model.Refund
	err := s.tx(ctx, func(tx *sql.Tx) error {
		o, ferr := s.store.FindByBizNoForUpdate(ctx, tx, in.BizNo)
		if ferr != nil {
			return ferr
		}
		if o == nil {
			return status.Error(codes.NotFound, "payment: original payment not found")
		}
		if r, ferr := s.store.FindRefundByNoTx(ctx, tx, in.RefundNo); ferr != nil {
			return ferr
		} else if r != nil {
			replayed = r
			return nil
		}
		if r, ferr := s.store.FindRefundByBizNoTx(ctx, tx, in.BizNo); ferr != nil {
			return ferr
		} else if r != nil {
			replayed = r
			return nil
		}
		if o.Status != model.StatusSuccess {
			return status.Error(codes.FailedPrecondition, "payment: original payment not success")
		}
		if in.IdempotencyKey != "" && in.IdempotencyKey != in.RefundNo {
			// 异值处置（PAY7 登记处）：原样落库并 WARN，服务端不改写、不拒绝。
			logger.LFromContext(ctx).Warn("payment: refund idempotency_key differs from refund_no",
				zap.String("refund_no", in.RefundNo), zap.String("idempotency_key", in.IdempotencyKey))
		}
		key := in.IdempotencyKey
		if key == "" {
			key = in.RefundNo // 缺省回填（PAY7：不因缺省被拒）
		}
		var reasonPtr *string
		if in.Reason != "" {
			reasonPtr = &in.Reason
		}
		rec := &model.Refund{
			RefundNo: in.RefundNo, BizNo: in.BizNo, Amount: orig.Amount,
			Reason: reasonPtr, IdempotencyKey: &key, CreatedAt: s.now(),
		}
		if ierr := s.store.InsertRefund(ctx, tx, rec); ierr != nil {
			if errors.Is(ierr, store.ErrDuplicateRefundNo) {
				// 1062 已由 MySQL 唯一索引证明既有行存在；不得在本事务内转读：
				// GR104 实测 REPEATABLE READ 的 read view 早于对手提交，冲突后的
				// 普通 SELECT 恒为 nil，会把落败方误映射为 Unavailable。以控制信号
				// 回滚，改由事务外新查询（新 read view）读回既有行再幂等重放。
				return errRefundReplayExisting
			}
			return ierr
		}
		ok, merr := s.store.MarkRefundedTx(ctx, tx, orig.ID)
		if merr != nil {
			return merr
		}
		if !ok {
			return status.Error(codes.FailedPrecondition, "payment: original payment not success")
		}
		return nil
	})
	return replayed, err
}

// refundReplay 组装幂等命中响应：回既有行 refund_no 原值（不是本次入参值）+ REFUNDED，
// 不重复写行、改状态、发事件（PAY7 响应口径 / §九 通用约定 ⑧ ①）。
// paymentNo = 原支付单 payment_no，供审计 resource 按 L20 ④ 的 payment:{payment_no} 口径落盘。
func (s *Service) refundReplay(ctx context.Context, existing *model.Refund, paymentNo string) (*paymentv1.RefundResponse, error) {
	s.audit(ctx, "idem_replay_hit", "payment:"+paymentNo, "success")
	return &paymentv1.RefundResponse{
		RefundNo: existing.RefundNo,
		Status:   paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED,
	}, nil
}

// publishRefundEvent 发布 payment.refunded：amount 与 refund_amount 均取原单值（PAY7 / PAY13），
// 失败只记 WARN、不影响已落库的退款结果。
func (s *Service) publishRefundEvent(ctx context.Context, orig *model.Transaction, refundNo string) {
	evt := newPaymentEvent(orig)
	evt.RefundNo = refundNo
	evt.RefundAmount = orig.Amount
	if err := s.publisher.Publish(ctx, EventTypeRefunded, orig.OrderID, evt); err != nil {
		logger.LFromContext(ctx).Warn("payment: publish refund event failed",
			zap.String("payment_no", orig.PaymentNo), zap.Error(err))
	}
}
