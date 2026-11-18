package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// SelectSupplier 高级管理选定供应商（S11 / S12 / S14，RequireRole(senior_admin) 由 handler 落实）：
//   - 基本输入校验先行（UUID 形态 / selection_source 白名单 → 400）；
//   - 行锁内前置状态校验：已 SUPPLIER_SELECTED 同目标 → 幂等成功（不写库、不发事件）；
//     异目标 / 已 CANCELLED / 非 UNDER_REVIEW → 409；
//   - 一致性校验只读截止时落库的 quote_count / top3（S12：≥3 目标须在 Top 3 内且 source=top3；
//     <3 source=manual 且目标在 active 名录，允许未受邀者、不回写邀约）；
//   - 成功写 supplier_id / selection_source / selected_at / status 与 #10 Outbox 同事务。
//
// 成功响应 = 该寻源单变更后快照（§九 ⑦ 状态推进类口径：字段集 = §9.4 详情行 A / SA / S 视角，S12）。
func (s *Service) SelectSupplier(ctx context.Context, operatorID, sourcingID string, in model.SelectInput) (*model.SourcingDetail, error) {
	if _, err := uuid.Parse(in.SupplierID); err != nil {
		return nil, errInvalidParam(fmt.Sprintf("service: supplier_id %q not a uuid", in.SupplierID))
	}
	if in.SelectionSource != model.SelectionSourceTop3 && in.SelectionSource != model.SelectionSourceManual {
		return nil, errInvalidParam(fmt.Sprintf("service: selection_source %q unknown", in.SelectionSource))
	}

	var detail *model.SourcingDetail
	selected := false
	rejected := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		sr, err := s.store.GetSourcingByIDTx(ctx, tx, sourcingID, readForUpdate)
		if err != nil {
			return fmt.Errorf("service: lock sourcing for select: %w", err)
		}
		if sr == nil {
			return errNotFound(fmt.Sprintf("service: sourcing %s not found", sourcingID))
		}
		switch sr.Status {
		case model.StatusSupplierSelected:
			if sr.SupplierID == nil || *sr.SupplierID != in.SupplierID {
				rejected = true
				return errFailedPrecondition(fmt.Sprintf("service: sourcing %s already selected different supplier", sourcingID))
			}
			// 同目标幂等成功：不写库、不发事件、不记审计（S12 / S14 幂等重放唯一例外）。
		case model.StatusCancelled:
			rejected = true
			return errFailedPrecondition(fmt.Sprintf("service: sourcing %s is CANCELLED", sourcingID))
		case model.StatusOpen:
			rejected = true
			return errFailedPrecondition(fmt.Sprintf("service: sourcing %s not under review", sourcingID))
		case model.StatusUnderReview:
			updated, targets, leadDays, err := s.doSelect(ctx, tx, sr, in)
			if err != nil {
				if isAppError(err) {
					rejected = true
				}
				return err
			}
			if err := appendSourcingSupplierSelected(ctx, tx, supplierSelectedInput{
				sr: updated, supplierID: in.SupplierID, leadDays: leadDays, targetUserIDs: targets,
			}); err != nil {
				return err
			}
			selected = true
		default:
			rejected = true
			return errFailedPrecondition(fmt.Sprintf("service: sourcing %s unknown status %q", sourcingID, sr.Status))
		}
		cur, err := s.store.GetSourcingByIDTx(ctx, tx, sourcingID, readPlain)
		if err != nil {
			return fmt.Errorf("service: reread sourcing for detail: %w", err)
		}
		if cur == nil {
			return fmt.Errorf("service: sourcing %s vanished after select", sourcingID)
		}
		bids, err := s.store.ListBidsBySourcingTx(ctx, tx, sourcingID)
		if err != nil {
			return fmt.Errorf("service: list bids for detail: %w", err)
		}
		detail = &model.SourcingDetail{Request: *cur, Bids: bids}
		return nil
	})
	if err != nil {
		if rejected {
			auditSourcing(ctx, operatorID, auditActionSelectSupplier, sourcingResource(sourcingID), "rejected")
		} else {
			auditSourcingFailure(ctx, operatorID, auditActionSelectSupplier, sourcingResource(sourcingID))
		}
		return nil, err
	}
	if selected {
		auditSourcing(ctx, operatorID, auditActionSelectSupplier, sourcingResource(sourcingID), "success",
			zap.String("selection_source", in.SelectionSource))
	}
	// 同目标幂等重放：err==nil 且 !selected → 不新增审计（S19 落点表）。
	return detail, nil
}

// isAppError 判定错误为 apperr 体系（校验拒绝 vs 系统失败，审计分支依据）。
func isAppError(err error) bool {
	var ae *apperr.AppError
	return errors.As(err, &ae)
}

// doSelect 锁内一致性校验与写入（S12），返回回读后的行与 #10 接收人、中标交期。
func (s *Service) doSelect(ctx context.Context, tx *sql.Tx, sr *model.SourcingRequest, in model.SelectInput) (*model.SourcingRequest, []string, *int, error) {
	if sr.QuoteCount >= top3Threshold {
		if in.SelectionSource != model.SelectionSourceTop3 {
			return nil, nil, nil, errFailedPrecondition("service: >=3 bids requires selection_source=top3")
		}
		if !inTop3(sr.Top3, in.SupplierID) {
			return nil, nil, nil, errFailedPrecondition("service: supplier not in top3")
		}
	} else {
		if in.SelectionSource != model.SelectionSourceManual {
			return nil, nil, nil, errFailedPrecondition("service: <3 bids requires selection_source=manual")
		}
		active, err := s.store.GetActiveSupplierByIDTx(ctx, tx, in.SupplierID)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("service: check active supplier: %w", err)
		}
		if active == nil {
			return nil, nil, nil, errFailedPrecondition("service: supplier not in active roster")
		}
	}

	ok, err := s.store.SaveSelectionTx(ctx, tx, sr.ID, in.SupplierID, in.SelectionSource)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("service: save selection: %w", err)
	}
	if !ok {
		// 行锁串行下竞争落败（取消已获胜等）：读回 CANCELLED → 409，禁止覆盖（S12）。
		return nil, nil, nil, errFailedPrecondition("service: selection lost race")
	}

	updated, err := s.store.GetSourcingByIDTx(ctx, tx, sr.ID, readPlain)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("service: reread selected sourcing: %w", err)
	}
	if updated == nil {
		return nil, nil, nil, fmt.Errorf("service: sourcing %s vanished after selection", sr.ID)
	}

	// 中标报价交期（manual 无报价 → nil → payload null，S16 / OR11 supplier_lead_days）。
	var leadDays *int
	winnerBid, err := s.store.GetBidTx(ctx, tx, sr.ID, in.SupplierID, readPlain)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("service: get winner bid: %w", err)
	}
	if winnerBid != nil {
		ld := winnerBid.QuoteLeadDays
		leadDays = &ld
	}

	// #10 接收人 = 中标者 + 邀约全集 − 中标者 + 非空绑定销售（S16 权威口径：
	// 被邀约未报价者亦须得知竞价结束；不得取「已报价 − 中标者」）。
	invited, err := s.store.ListInvitationSupplierIDs(ctx, sr.ID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("service: list invitations for selection: %w", err)
	}
	targets := make([]string, 0, len(invited)+2)
	targets = append(targets, in.SupplierID)
	for _, id := range invited {
		if id != in.SupplierID {
			targets = append(targets, id)
		}
	}
	if updated.SalesID != nil {
		targets = append(targets, *updated.SalesID)
	}
	return updated, targets, leadDays, nil
}

// inTop3 目标是否在截止时落库的 Top 3 内（S12：不得实时重算）。
func inTop3(top3 []model.RankedBid, supplierID string) bool {
	for _, r := range top3 {
		if r.SupplierID == supplierID {
			return true
		}
	}
	return false
}
