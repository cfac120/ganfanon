package order

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"go.uber.org/zap"
)

const (
	sagaMaxAttempts = 10
	sagaBaseDelay   = time.Second
	sagaMaxDelay    = 30 * time.Second
)

// RunDueSaga OR13 leader 1s 扫描入口：到期 RETRYING 行逐条按 action 分派。
// 单行失败不阻塞后续行（每行独立计次 / 退避 / 耗尽）。
func (s *SagaService) RunDueSaga(ctx context.Context) error {
	rows, err := s.deps.Store.ListDueSaga(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return nil // 失锁 / 关停中断，不得把中断计为一次补偿失败
		}
		s.processSaga(ctx, row)
	}
	return nil
}

// processSaga 五类 action 分派（OR13）：取消类重入 OR7/OR8 完整编排；退款类
// 只对指定 payment_biz_no 调和——两类均不改订单状态、不重入取消、不写取消/完成事件。
func (s *SagaService) processSaga(ctx context.Context, row model.SagaCompensation) {
	l := logger.LFromContext(ctx)
	var err error
	switch {
	case model.IsCancelAction(row.Action):
		err = s.cancel.ReenterCancel(ctx, row.OrderID, row.Action)
	case row.Action == model.SagaRefundAfterCancel:
		err = s.refundAfterCancelOnce(ctx, row)
	case row.Action == model.SagaRefundAfterCompleted:
		err = s.refundAfterCompletedOnce(ctx, row)
	default:
		err = fmt.Errorf("order: unknown saga action %q", row.Action)
	}
	res := s.sagaResource(ctx, row.OrderID)
	if err == nil {
		if txErr := s.markTerminal(ctx, row, model.SagaSucceeded, ""); txErr != nil {
			l.Warn("order: mark saga terminal failed", zap.Error(txErr))
			return // 保持 RETRYING，终态未提交前不得记成功审计。
		}
		logger.Audit(l, systemUser, ActionSagaCompensate, res, ResultSuccess)
		return
	}
	attempts := row.Attempts + 1
	if attempts >= sagaMaxAttempts {
		// 第十次失败同样记 attempts（耗尽判据 = 累计失败次数）。
		if txErr := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			return s.deps.Store.MarkSagaAttemptTx(ctx, tx, row.ID, attempts, 0, err.Error(), s.deps.Clock.Now())
		}); txErr != nil {
			logger.LFromContext(ctx).Warn("order: mark final saga attempt failed", zap.Error(txErr))
			return // 保持 RETRYING，下轮重试终态推进。
		}
		if txErr := s.markTerminal(ctx, row, model.SagaFailed, err.Error()); txErr != nil {
			l.Warn("order: mark saga terminal failed", zap.Error(txErr))
			return // 终态未提交，不累计 FAILED 指标。
		}
		s.deps.Metrics.IncSagaCompensationFailure(string(row.Action))
		logger.AuditFailureWithFields(l, systemUser, ActionSagaCompensate, res, ResultFailed, zap.Error(err))
		l.Error("order: saga compensation exhausted", zap.String("saga_id", row.ID),
			zap.String("action", string(row.Action)), zap.Error(err))
		return
	}
	delay := sagaBackoff(attempts)
	if txErr := s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.MarkSagaAttemptTx(ctx, tx, row.ID, attempts, delay, err.Error(), s.deps.Clock.Now())
	}); txErr != nil {
		l.Warn("order: mark saga attempt failed", zap.Error(txErr))
	}
	logger.AuditFailureWithFields(l, systemUser, ActionSagaCompensate, res, ResultFailed, zap.Error(err))
}

// sagaBackoff 指数退避 1s→30s，含 0~20% 随机抖动后 clamp（OB5 同款口径）。
func sagaBackoff(attempts int) time.Duration {
	base := sagaBaseDelay << (attempts - 1)
	if base > sagaMaxDelay || base <= 0 {
		base = sagaMaxDelay
	}
	jitter := time.Duration(rand.Int64N(int64(base) / 5))
	delay := base + jitter
	if delay > sagaMaxDelay {
		delay = sagaMaxDelay
	}
	return delay
}

func (s *SagaService) markTerminal(ctx context.Context, row model.SagaCompensation, status model.SagaStatus, reason string) error {
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.MarkSagaTerminalTx(ctx, tx, row.ID, status, reason, s.deps.Clock.Now())
	})
}

// sagaResource 审计资源串 order:{order_no}（L20 ④；订单缺失回退 order_id）。
func (s *SagaService) sagaResource(ctx context.Context, orderID string) string {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil || o == nil {
		return "order:" + orderID
	}
	return orderResource(o.OrderNo)
}

// refundAfterCancelOnce 取消后支付调和（OR13③）：只对指定 biz_no 查询并执行
// INIT / FAILED 关单、SUCCESS REFUND-CANCEL 退款；不改订单状态、不重入取消。
func (s *SagaService) refundAfterCancelOnce(ctx context.Context, row model.SagaCompensation) error {
	o, err := s.deps.Store.GetOrder(ctx, row.OrderID)
	if err != nil {
		return err
	}
	if o == nil {
		return apperr.ErrNotFound
	}
	return reconcileCancelledPaymentRef(ctx, s.deps, o, model.PaymentRef{
		OrderID: row.OrderID, BizNo: row.PaymentBizNo,
	})
}

// refundAfterCompletedOnce 人工完结后支付调和（OR20③ / FF9）：每轮先 QueryPayment——
// IN_PROGRESS / 查询失败留 RETRYING；SUCCESS 做 REFUND-COMPLETED；INIT 关单；
// FAILED / CLOSED / REFUNDED / 明确 NotFound 完成核对。
func (s *SagaService) refundAfterCompletedOnce(ctx context.Context, row model.SagaCompensation) error {
	bizNo := row.PaymentBizNo
	resp, err := s.deps.Payments.QueryPayment(ctx, &paymentv1.QueryPaymentRequest{BizNo: &bizNo})
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return nil // 明确 NotFound = 无需退款，完成核对
		}
		return err
	}
	if protoPaymentStatus(resp.GetStatus()) != model.PaymentInProgress {
		if err := writeBackQueryResult(ctx, s.deps, row.OrderID, row.PaymentBizNo, resp); err != nil {
			return err
		}
	}
	switch protoPaymentStatus(resp.GetStatus()) {
	case model.PaymentInProgress:
		return fmt.Errorf("order: payment %s in progress", bizNo)
	case model.PaymentSuccess:
		refundNo := bizNo + "-REFUND-COMPLETED"
		if _, err := s.deps.Payments.Refund(ctx, &paymentv1.RefundRequest{RefundNo: refundNo, BizNo: bizNo}); err != nil {
			return err
		}
		var reported bool
		if err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			reported, err = s.deps.Store.MarkPaymentRefundedReportedTx(ctx, tx, row.OrderID, bizNo)
			return err
		}); err != nil {
			return err
		}
		if !reported {
			return nil
		}
		s.deps.Metrics.IncPaymentSucceededAfterCompleted()
		logger.Audit(logger.LFromContext(ctx), systemUser, ActionAutoRefundAfterCompleted, s.sagaResource(ctx, row.OrderID), ResultSuccess)
		return nil
	case model.PaymentInit:
		if _, err := s.deps.Payments.ClosePayment(ctx, &paymentv1.ClosePaymentRequest{PaymentNo: resp.GetPaymentNo()}); err != nil {
			return err
		}
		return s.writeBackStatus(ctx, row, model.PaymentClosed)
	default: // FAILED / CLOSED / REFUNDED
		return nil
	}
}

func (s *SagaService) writeBackStatus(ctx context.Context, row model.SagaCompensation, status model.PaymentStatus) error {
	return s.deps.Tx(ctx, func(tx *sql.Tx) error {
		return s.deps.Store.UpdatePaymentByBizNoTx(ctx, tx, model.PaymentRef{
			OrderID: row.OrderID, BizNo: row.PaymentBizNo, Status: status,
		})
	})
}

// ReplaySaga OR20 ① 人工重放：原子置 RETRYING / attempts=0 / next_retry_at=NOW(3)，
// updated_at 以注入 Clock 显式更新；重复重放结果相同；未命中 404。
// 审计 resource = order:{order_no}（L20 ① type 取 L18 对象名；saga 行 id 作
// 附加字段 saga_id 携带，不另造未登记的 resource 类型）。
func (s *SagaService) ReplaySaga(ctx context.Context, sagaID, actorID string) error {
	saga, err := s.deps.Store.GetSagaByID(ctx, sagaID)
	if err != nil {
		return err
	}
	if saga == nil {
		return apperr.ErrNotFound
	}
	var ok bool
	err = s.deps.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		ok, err = s.deps.Store.ReplaySagaTx(ctx, tx, sagaID, s.deps.Clock.Now())
		return err
	})
	if err != nil {
		return err
	}
	if !ok {
		return apperr.ErrNotFound
	}
	logger.AuditWithFields(logger.LFromContext(ctx), actorID, ActionOpsReplay, s.sagaResource(ctx, saga.OrderID), ResultSuccess,
		zap.String("saga_id", sagaID), zap.String("operator_id", actorID))
	return nil
}
