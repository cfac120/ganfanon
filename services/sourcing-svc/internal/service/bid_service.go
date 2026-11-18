package service

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/google/uuid"
)

// SubmitBid 供应商报价 REST 入口（S6）：先校验报价者在该寻源单的邀约快照内（否则 403），
// 再在事务内锁定寻源单行并复核其为 OPEN 且 deadline > NOW(3)（非 OPEN / 已过期 409，
// 谓词时间用 DB 时钟；与 S7 截止事务共用行锁串行点），锁内完成 upsert 后回读响应
// （created_at 保持首次值、updated_at 仅值变化时更新，同值重提交不刷新——SQL NOW(3) 写入后回读）。
// 入参值域：quote_amount 严格十进制规范形且 >0；quote_lead_days ∈ [1,65535]（上界来自
// SMALLINT UNSIGNED）——违反 → ErrInvalidParam（400），无效报价不得落库（S8/S9 剔除为兜底）。
func (s *Service) SubmitBid(ctx context.Context, supplierID, sourcingID string, in model.BidInput) (*model.Bid, error) {
	if _, err := ParseAmount(in.QuoteAmount); err != nil {
		return nil, errInvalidParam(fmt.Sprintf("service: quote_amount %q invalid", in.QuoteAmount))
	}
	if in.QuoteLeadDays < 1 || in.QuoteLeadDays > 65535 {
		return nil, errInvalidParam(fmt.Sprintf("service: quote_lead_days %d out of [1,65535]", in.QuoteLeadDays))
	}

	var saved *model.Bid
	action := auditActionSubmitBid
	rejected := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		invited, err := s.store.IsInvited(ctx, sourcingID, supplierID)
		if err != nil {
			return fmt.Errorf("service: check invitation: %w", err)
		}
		if !invited {
			rejected = true
			return errForbidden(fmt.Sprintf("service: supplier %s not invited to %s", supplierID, sourcingID))
		}

		open, err := s.store.IsBidWindowOpenTx(ctx, tx, sourcingID)
		if err != nil {
			return fmt.Errorf("service: check bid window: %w", err)
		}
		if !open {
			rejected = true
			return errFailedPrecondition(fmt.Sprintf("service: sourcing %s not OPEN or deadline passed", sourcingID))
		}

		existing, err := s.store.GetBidTx(ctx, tx, sourcingID, supplierID, readForUpdate)
		if err != nil {
			return fmt.Errorf("service: get existing bid: %w", err)
		}
		if existing != nil {
			action = auditActionUpdateBid // 锁内按既有 bid 区分首次 / 修改（S19 落点表）
		}

		bid := &model.Bid{
			ID:            uuid.NewString(),
			SourcingID:    sourcingID,
			SupplierID:    supplierID,
			QuoteAmount:   in.QuoteAmount,
			QuoteLeadDays: in.QuoteLeadDays,
		}
		if _, err := s.store.UpsertBidTx(ctx, tx, bid); err != nil {
			return fmt.Errorf("service: upsert bid: %w", err)
		}

		saved, err = s.store.GetBidTx(ctx, tx, sourcingID, supplierID, readPlain)
		if err != nil {
			return fmt.Errorf("service: reread bid: %w", err)
		}
		if saved == nil {
			return fmt.Errorf("service: bid %s/%s vanished after upsert", sourcingID, supplierID)
		}
		return nil
	})
	if err != nil {
		if rejected {
			auditSourcing(ctx, supplierID, action, sourcingResource(sourcingID), "rejected")
		} else {
			auditSourcingFailure(ctx, supplierID, action, sourcingResource(sourcingID))
		}
		return nil, err
	}
	auditSourcing(ctx, supplierID, action, sourcingResource(sourcingID), "success")
	return saved, nil
}
