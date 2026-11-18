package service

import (
	"context"
	"database/sql"
	"fmt"
	"math/big"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"go.uber.org/zap"
)

const deadlineScanBatchSize = 100

// RunDeadlineCycle leader 每 60s 的确定性任务入口（GC28 ②；组件⑤ DeadlineCron 仅在
// leader 身份下调入）：先处理 #8 截止前 2h 提醒、再逐单处理到期待截止（S7）。
// 单条失败只 WARN / 计指标、不阻塞其他寻源单；排序失败保持 OPEN 由下次执行重试。
// 两条扫描均以 (deadline,id) 游标分批推进，失败记录不会挡住后续积压；取消立即终止本轮。
func (s *Service) RunDeadlineCycle(ctx context.Context) error {
	if err := s.runDeadlineReminders(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 提醒候选扫描失败：不阻塞截止处理（两条路径相互独立）。
		logger.LFromContext(ctx).Warn("sourcing: deadline reminder scan failed", zap.Error(err))
	}

	var afterDeadline time.Time
	afterID := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		due, err := s.store.ListDueSourcing(ctx, afterDeadline, afterID, deadlineScanBatchSize)
		if err != nil {
			return fmt.Errorf("service: list due sourcing: %w", err)
		}
		for i := range due {
			if err := ctx.Err(); err != nil {
				return err
			}
			id := due[i].ID
			if err := s.closeSourcing(ctx, id); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				s.metrics.RankingFailedInc()
				logger.LFromContext(ctx).Error("sourcing: close deadline failed, stays OPEN for retry",
					zap.String("sourcing_id", id), zap.Error(err))
				continue
			}
		}
		if len(due) < deadlineScanBatchSize {
			return nil
		}
		last := due[len(due)-1]
		afterDeadline, afterID = last.Deadline, last.ID
	}
}

// runDeadlineReminders #8 提醒：#8 Outbox 写入与 quote_deadline_notified_at 回写同一事务，
// 回写为完整条件 CAS（id + OPEN + IS NULL + 窗口），仅 affected=1 才写事件（S7）。
func (s *Service) runDeadlineReminders(ctx context.Context) error {
	var afterDeadline time.Time
	afterID := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		candidates, err := s.store.ListDeadlineReminderCandidates(ctx, afterDeadline, afterID, deadlineScanBatchSize)
		if err != nil {
			return err
		}
		for i := range candidates {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := &candidates[i]
			if err := s.sendDeadlineReminder(ctx, c); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				logger.LFromContext(ctx).Warn("sourcing: deadline reminder failed, retried next round",
					zap.String("sourcing_id", c.ID), zap.Error(err))
				continue
			}
		}
		if len(candidates) < deadlineScanBatchSize {
			return nil
		}
		last := candidates[len(candidates)-1]
		afterDeadline, afterID = last.Deadline, last.ID
	}
}

func (s *Service) sendDeadlineReminder(ctx context.Context, c *model.SourcingRequest) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		marked, err := s.store.MarkQuoteDeadlineNotifiedTx(ctx, tx, c.ID)
		if err != nil {
			return fmt.Errorf("service: mark deadline notified %s: %w", c.ID, err)
		}
		if !marked {
			return nil // CAS 未命中：受影响 0 → 不写事件（S7 幂等串行点）
		}
		invited, err := s.store.ListInvitationSupplierIDs(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("service: list invitations for reminder: %w", err)
		}
		bids, err := s.store.ListBidsBySourcingTx(ctx, tx, c.ID)
		if err != nil {
			return fmt.Errorf("service: list bids for reminder: %w", err)
		}
		// #8 接收人 = 邀约快照全集 − 已报价供应商（S7 权威口径）。
		bidderSet := make(map[string]struct{}, len(bids))
		for _, b := range bids {
			bidderSet[b.SupplierID] = struct{}{}
		}
		targets := make([]string, 0, len(invited))
		for _, id := range invited {
			if _, has := bidderSet[id]; !has {
				targets = append(targets, id)
			}
		}
		if len(targets) == 0 {
			return nil // 无人可提醒（全部已报价）
		}
		return appendSourcingQuoteDeadline(ctx, tx, c.ID, targets)
	})
}

// closeSourcing 单寻源单截止事务（S7 / S9）：行锁内读有效报价、计算 quote_count / top3、
// CAS 转 UNDER_REVIEW（谓词复核 OPEN 且已到期）与 review Outbox 同事务；任一失败整体
// 回滚保持 OPEN（调用方计 sourcing_ranking_failed_total）。
// 审计 close_bidding：实际提交 success / 事务失败 failed；CAS 未命中（幂等命中）不计。
func (s *Service) closeSourcing(ctx context.Context, id string) (err error) {
	committed := false
	defer func() {
		switch {
		case err == nil && committed:
			auditSourcing(ctx, auditSystemUser, auditActionCloseBidding, sourcingResource(id), "success")
		case err != nil:
			auditSourcingFailure(ctx, auditSystemUser, auditActionCloseBidding, sourcingResource(id))
		}
	}()
	return s.tx(ctx, func(tx *sql.Tx) error {
		sr, err := s.store.GetSourcingByIDTx(ctx, tx, id, readForUpdate)
		if err != nil {
			return fmt.Errorf("service: lock sourcing %s: %w", id, err)
		}
		if sr == nil {
			return nil
		}
		bids, err := s.store.ListBidsBySourcingTx(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("service: list bids for ranking: %w", err)
		}
		validCount := countValidBids(bids)
		top3 := RankBids(bids)
		if top3 == nil {
			top3 = []model.RankedBid{} // <3 家：非 nil 空数组（S9 top3=[] 落库口径）
		}
		ok, err := s.store.SaveReviewResultTx(ctx, tx, id, validCount, top3)
		if err != nil {
			return fmt.Errorf("service: save review result %s: %w", id, err)
		}
		if !ok {
			return nil // CAS 未命中（竞争落败 / 已处理）：幂等跳过、不写事件（不计审计）
		}
		// review Outbox 与状态同事务（S15；两种报价数量分支都发布，S13）。
		if err := appendSourcingReviewStarted(ctx, tx, sr, validCount, top3); err != nil {
			return err
		}
		committed = true
		return nil
	})
}

// countValidBids 有效报价数（S9 口径：价格 ≤0 或交期 ≤0 剔除——防御性兜底，S6 已拦；
// 金额按数值语义比较，禁字符串比较，GC26）。
func countValidBids(bids []model.Bid) int {
	n := 0
	for _, b := range bids {
		amount, ok := new(big.Rat).SetString(b.QuoteAmount)
		if !ok || amount.Sign() <= 0 || b.QuoteLeadDays <= 0 {
			continue
		}
		n++
	}
	return n
}
