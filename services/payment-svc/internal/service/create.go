package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"

	"github.com/cfac120/ganfanon/pkg/logger"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// defaultTimeoutMinutes 是 timeout_minutes 缺省归一值（PAY2：默认 30）。
const defaultTimeoutMinutes = 30

// maxReopenPerOrder 是同一 (order_id, payment_type) 的累计张数上限（PAY17）。
const maxReopenPerOrder = 5

// maxPaymentNoAttempts 是 payment_no 随机碰撞时的重新生成次数上限（PAY5 ③）。
const maxPaymentNoAttempts = 3

// maxDATETIME3 是 MySQL DATETIME(3) 的可表示上界；同时落在 protobuf Timestamp 范围内，
// 故以它作为 expire_at 的唯一上界判据（PAY2 可表示范围登记）。
var maxDATETIME3 = time.Date(9999, 12, 31, 23, 59, 59, 999000000, time.UTC)

// errReplayExisting 是事务内"命中既有行、回滚后转读"的内部控制信号。
var errReplayExisting = errors.New("payment: replay existing")

// normalizeTimeout 归一 timeout_minutes 并计算 expire_at：
//   - 0（proto 不传）→ 30 分钟缺省归一；
//   - 先防 time.Duration 溢出，再检查最终时刻不越过 maxDATETIME3；
//   - 越界 → InvalidArgument（不落库，PAY2 可表示范围登记）。
func normalizeTimeout(now time.Time, minutes uint32) (time.Time, error) {
	if minutes == 0 {
		minutes = defaultTimeoutMinutes
	}
	if uint64(minutes) > uint64(math.MaxInt64)/uint64(time.Minute) {
		return time.Time{}, status.Error(codes.InvalidArgument, "payment: timeout_minutes out of range")
	}
	expire := now.Add(time.Duration(minutes) * time.Minute)
	if expire.After(maxDATETIME3) {
		return time.Time{}, status.Error(codes.InvalidArgument, "payment: expire_at out of representable range")
	}
	return expire, nil
}

// Create 实现创建 / 重开（PAY2 / PAY17 / PAY5）：
//
//  1. CREATE 占位（InFlight → Aborted；Terminal / Held 均按 MySQL 查历史）；
//  2. 同 biz_no 命中任意既有状态立即重放，不受本次 timeout 或最新单查询影响；
//  3. 单次 now 快照贯穿 timeout 归一化、过期 INIT 关单与事务内准入；过期 INIT
//     先惰性关单（CONFIRM 在飞 → Aborted）；
//  4. 短事务内锁定并复核：同 biz_no → 原行重放；活动 INIT / SUCCESS → reopen_rejected=true
//     （准入不以本次 seq 是否为合法续号为前置）；计数上限 5 → FailedPrecondition + 指标；
//     此后才要求 seq = 最大 seq + 1，不连续 → InvalidArgument；
//  5. 插入新单（payment_no 碰撞重生成；biz_no 冲突回滚后转读原行；组合 seq 冲突 → Aborted），
//     回读库内 expire_at / amount 计算 token（PAY2 库内回读值口径）；
//  6. 终态原行写 CREATE 终态缓存；新单 INIT / FAILED 与 reopen_rejected 释放占位。
func (s *Service) Create(ctx context.Context, in CreateInput) (resp *paymentv1.CreatePaymentResponse, err error) {
	// PAY5 ①：他请求在飞 → Aborted，不查历史、不落新单、不释放他人占位。
	release, held, aerr := s.acquirePlaceholder(ctx, in.BizNo, opCreate)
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

	// PAY5 ②：CREATE 按 biz_no 查历史（权威判据）。同 biz_no 重放一律原样返回原行，
	// 不得带写副作用；故 PAY17 的惰性关单只属「biz_no 未出现过」的重开准入路径。
	existing, ferr := s.store.FindByBizNo(ctx, in.BizNo)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if existing != nil {
		opts := createReplayOpts{
			Rejected: false,
			Action:   "idem_replay_hit",
			Result:   "success",
			Held:     held,
			BizNo:    in.BizNo,
		}
		r, cached, rerr := s.finishCreateReplay(ctx, existing, opts)
		completed = cached
		return r, rerr
	}
	// 终态缓存存在但 DB 无行时，以 MySQL 为权威继续走新单路径。

	now := s.now()
	expireAt, nerr := normalizeTimeout(now, in.TimeoutMinutes)
	if nerr != nil {
		return nil, nerr
	}

	// 最新单为过期 INIT → 先惰性关单（PAY17 补登在飞分支）；now 为本次请求的统一快照，
	// 避免外层与事务内因时钟跨过 expire_at 得出不同判定（PAY5 ② / PAY11 ③）。
	latest, ferr := s.store.FindLatestByOrderType(ctx, in.OrderID, in.PaymentType)
	if ferr != nil {
		return nil, errToStatus(ctx, ferr)
	}
	if err := s.closeExpiredLatest(ctx, latest, now); err != nil {
		return nil, err
	}

	resp, replay, replayRejected, terr := s.createInTx(ctx, in, now, expireAt)
	if terr != nil {
		if !errors.Is(terr, errReplayExisting) {
			return nil, s.mapCreateTxError(ctx, terr)
		}
		action, result := "idem_replay_hit", "success"
		if replayRejected {
			action, result = "create_payment", "rejected"
		}
		r, cached, rerr := s.resolveCreateReplay(ctx, replay, createReplayOpts{
			Rejected: replayRejected,
			Action:   action,
			Result:   result,
			Held:     held,
			BizNo:    in.BizNo,
		})
		completed = cached
		return r, rerr
	}
	s.audit(ctx, "create_payment", "payment:"+resp.PaymentNo, "success")
	return resp, nil
}

// closeExpiredLatest 在重开准入前惰性关掉过期的 INIT 最新单（PAY17 补登在飞分支）：
// CONFIRM 在飞 → Aborted；CAS 命中则发布 payment.closed 并写审计。now 为本次请求的统一快照。
// 关单后不再外层重读：短事务内的 FindLatestForUpdate 以锁内快照为准（更新鲜且串行化）。
func (s *Service) closeExpiredLatest(ctx context.Context, latest *model.Transaction, now time.Time) error {
	if latest == nil || latest.Status != model.StatusInit || !now.After(latest.ExpireAt) {
		return nil
	}
	pending, perr := s.idem.Pending(ctx, latest.BizNo, opConfirm)
	if perr != nil {
		return s.redisUnavailable(ctx, opConfirm, perr)
	}
	if pending {
		return status.Error(codes.Aborted, "payment: confirm in flight")
	}
	closed, cerr := s.store.ClosePayment(ctx, latest.PaymentNo)
	if cerr != nil {
		return errToStatus(ctx, cerr)
	}
	if closed {
		s.publishEvent(ctx, EventTypeClosed, latest)
		s.audit(ctx, "close_payment", "payment:"+latest.PaymentNo, "success")
	}
	return nil
}

// resolveCreateReplay 处理事务后的 errReplayExisting：replay 为空时转读原行
// （Insert 撞 biz_no UNIQUE，并发对手先落库），随后按 opts 装配重放响应。
func (s *Service) resolveCreateReplay(ctx context.Context, replay *model.Transaction, opts createReplayOpts) (*paymentv1.CreatePaymentResponse, bool, error) {
	if replay == nil {
		var ferr error
		replay, ferr = s.store.FindByBizNo(ctx, opts.BizNo)
		if ferr != nil {
			return nil, false, errToStatus(ctx, ferr)
		}
	}
	if replay == nil {
		return nil, false, status.Error(codes.Internal, "payment: replay target missing")
	}
	return s.finishCreateReplay(ctx, replay, opts)
}

// mapCreateTxError 把非重放的 createInTx 失败映射为对外错误（PAY17）：status 错误原样透传；
// 组合 (order_id, payment_type, seq) 冲突与 InnoDB 回滚落败一律 Aborted（既含 1062 UNIQUE，
// 也含 1213 死锁 / 1205 锁等待超时）；其余走 errToStatus。
func (s *Service) mapCreateTxError(ctx context.Context, terr error) error {
	if status.Code(terr) != codes.Unknown {
		return terr
	}
	if errors.Is(terr, store.ErrDuplicateSeq) || store.IsConcurrentTxConflict(terr) {
		return status.Error(codes.Aborted, "payment: seq conflict")
	}
	return errToStatus(ctx, terr)
}

// createInTx 是 Create 的短事务内准入与落单段（PAY5 ② / PAY17）：返回事务内装配的
// 响应、重放目标与准入拒绝标志，内部控制信号仍经 error 返回调用方分类。
func (s *Service) createInTx(ctx context.Context, in CreateInput, now, expireAt time.Time) (
	resp *paymentv1.CreatePaymentResponse, replay *model.Transaction, replayRejected bool, err error,
) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		existing, ferr := s.store.FindByBizNoForUpdate(ctx, tx, in.BizNo)
		if ferr != nil {
			return ferr
		}
		if existing != nil {
			replay = existing
			return errReplayExisting
		}
		latest, ferr := s.store.FindLatestForUpdate(ctx, tx, in.OrderID, in.PaymentType)
		if ferr != nil {
			return ferr
		}
		wantSeq := 1
		if latest != nil {
			wantSeq = int(latest.Seq) + 1
		}
		// PAY17 并发组合唯一冲突：(order_id, payment_type, seq) 已被另一 biz_no 占用
		// 且本次 biz_no 无记录 → Aborted；不得置 reopen_rejected=true 返回另一 biz_no 的单。
		if latest != nil && latest.BizNo != in.BizNo && latest.Seq == in.Seq {
			return status.Error(codes.Aborted, "payment: seq conflict")
		}
		// 重开准入（PAY17）不以 in.Seq == wantSeq 为前置：准入校验属「biz_no 未出现过」这条重开
		// 路径本身，seq 连续性只在「落新单」分支判定。台账跳号时既有活动单仍须回原单并置
		// reopen_rejected=true，否则 order-svc 收到 InvalidArgument、O1 调和路径不被触发。
		// 组合 (order_id, payment_type, seq) 冲突已在上一步拦为 Aborted，不会走到这里。
		if latest != nil &&
			(latest.Status == model.StatusSuccess || (latest.Status == model.StatusInit && !now.After(latest.ExpireAt))) {
			replay, replayRejected = latest, true
			return errReplayExisting
		}
		count, cerr := s.store.CountByOrderTypeTx(ctx, tx, in.OrderID, in.PaymentType)
		if cerr != nil {
			return cerr
		}
		if count >= maxReopenPerOrder {
			s.metrics.IncReopenExhausted(in.PaymentType)
			s.audit(ctx, "reopen_exhausted", "payment:"+latest.PaymentNo, "quota_exceeded")
			return status.Error(codes.FailedPrecondition, "payment: reopen limit exceeded")
		}
		if int(in.Seq) != wantSeq {
			return status.Error(codes.InvalidArgument, "payment: seq must be consecutive")
		}
		re, ierr := s.insertNewTransaction(ctx, tx, in, now, expireAt)
		if ierr != nil {
			return ierr
		}
		token, terr := derivePayToken(re, s.hmacKey)
		if terr != nil {
			return terr
		}
		resp = &paymentv1.CreatePaymentResponse{
			PaymentNo:      re.PaymentNo,
			PayToken:       token,
			ExpireAt:       timestamppb.New(re.ExpireAt),
			Status:         paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
			ReopenRejected: false,
			BizNo:          re.BizNo,
			Seq:            re.Seq,
		}
		return nil
	})
	return
}

// insertNewTransaction 以随机 payment_no 落新单（碰撞重生成上限 3，PAY5 ③），
// 随后回读库内行供 token 计算（PAY2：签名两侧一律取库内回读值）。
func (s *Service) insertNewTransaction(ctx context.Context, tx *sql.Tx, in CreateInput, now, expireAt time.Time) (*model.Transaction, error) {
	record := &model.Transaction{
		BizNo: in.BizNo, Seq: in.Seq, OrderID: in.OrderID,
		Amount: in.Amount, CurrencyCode: in.CurrencyCode,
		PaymentType: in.PaymentType, PaymentMethod: in.PaymentMethod,
		Status: model.StatusInit, ExpireAt: expireAt, CreatedAt: now,
	}
	inserted := false
	for attempt := 0; attempt < maxPaymentNoAttempts; attempt++ {
		no, gerr := newPaymentNo(now, rand.Reader)
		if gerr != nil {
			return nil, fmt.Errorf("payment: generate payment_no: %w", gerr)
		}
		record.PaymentNo = no
		ierr := s.store.InsertTransaction(ctx, tx, record)
		if ierr == nil {
			inserted = true
			break
		}
		switch {
		case errors.Is(ierr, store.ErrDuplicatePaymentNo):
			continue // 随机碰撞且本次 biz_no 无记录 → 重新生成（PAY5 ③）
		case errors.Is(ierr, store.ErrDuplicateBizNo):
			return nil, errReplayExisting // 同 biz_no 冲突回滚后转读原行
		default:
			return nil, ierr
		}
	}
	if !inserted {
		return nil, errors.New("payment: payment_no collision after retries")
	}
	re, ferr := s.store.FindByBizNoForUpdate(ctx, tx, in.BizNo)
	if ferr != nil {
		return nil, ferr
	}
	if re == nil {
		return nil, errors.New("payment: inserted transaction not found")
	}
	return re, nil
}

// createReplayOpts 收敛 finishCreateReplay 的重放上下文，避免连续位置参数与布尔旗标。
type createReplayOpts struct {
	Rejected bool
	Action   string
	Result   string
	Held     bool
	BizNo    string
}

// finishCreateReplay 装配重放 / 准入拒绝响应；原行为终态时写 CREATE 终态缓存（仅加速）。
// 返回 cached 表示占位已被 ④ 的终态写入覆盖，调用方据此置 completed，避免多余的 Release
// （PAY5 ④：只有「未被终态写入覆盖」的路径才用 Lua compare-and-del 释放占位）。
func (s *Service) finishCreateReplay(ctx context.Context, rec *model.Transaction, opts createReplayOpts) (*paymentv1.CreatePaymentResponse, bool, error) {
	token, err := derivePayToken(rec, s.hmacKey)
	if err != nil {
		return nil, false, errToStatus(ctx, err)
	}
	resp := &paymentv1.CreatePaymentResponse{
		PaymentNo:      rec.PaymentNo,
		PayToken:       token,
		ExpireAt:       timestamppb.New(rec.ExpireAt),
		Status:         transactionStatusEnum(rec.Status),
		ReopenRejected: opts.Rejected,
		BizNo:          rec.BizNo,
		Seq:            rec.Seq,
	}
	cached := false
	if opts.Held && isTerminalStatus(rec.Status) {
		// 仅终态原行写 CREATE 终态缓存（PAY5 ④ / 计划组件④步骤 2 末段）；
		// 缓存失败返回 Unavailable，但不撤销 DB（幂等行已存在）。
		if cerr := s.idem.Complete(ctx, opts.BizNo, opCreate, rec.Status); cerr != nil {
			return nil, false, s.redisUnavailable(ctx, opCreate, cerr)
		}
		cached = true
	}
	s.audit(ctx, opts.Action, "payment:"+rec.PaymentNo, opts.Result)
	return resp, cached, nil
}

// isTerminalStatus 终态集合（PAY5：SUCCESS / CLOSED / REFUNDED；FAILED 为非终态）。
func isTerminalStatus(statusName string) bool {
	switch statusName {
	case model.StatusSuccess, model.StatusClosed, model.StatusRefunded:
		return true
	default:
		return false
	}
}

// publishEvent best-effort 发布三类事件（PAY13）：DB 提交后发布失败只记 WARN，
// 不回滚、不补发、不影响 RPC 结果。
func (s *Service) publishEvent(ctx context.Context, eventType string, rec *model.Transaction) {
	evt := newPaymentEvent(rec)
	if err := s.publisher.Publish(ctx, eventType, rec.OrderID, evt); err != nil {
		logger.LFromContext(ctx).Warn("payment: publish event failed",
			zap.String("event_type", eventType), zap.String("payment_no", rec.PaymentNo), zap.Error(err))
	}
}
