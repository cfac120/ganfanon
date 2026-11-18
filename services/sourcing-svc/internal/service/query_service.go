package service

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// ListSourcing 寻源单列表（§9.4）：内部角色全量；SUP 以邀约快照或当前 supplier_id 过滤
// （bid_submitted / win 参数只收窄）；分页由 store 经 db.Paginate 归一（GC23）。
func (s *Service) ListSourcing(ctx context.Context, actor model.Actor, q model.SourcingListQuery) (*model.SourcingPage, error) {
	for _, status := range q.Statuses {
		switch status {
		case model.StatusOpen, model.StatusUnderReview, model.StatusSupplierSelected, model.StatusCancelled:
		default:
			return nil, errInvalidParam(fmt.Sprintf("service: invalid sourcing status %q", status))
		}
	}
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	items, total, err := s.store.ListSourcing(ctx, model.SourcingListFilter{
		ActorRole:    actor.Role,
		ActorID:      actor.UserID,
		Statuses:     q.Statuses,
		BidSubmitted: q.BidSubmitted,
		Win:          q.Win,
		Page:         page,
		PageSize:     pageSize,
	})
	if err != nil {
		return nil, fmt.Errorf("service: list sourcing: %w", err)
	}
	return &model.SourcingPage{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// GetSourcingDetail 详情（§9.4）：内部角色 = 领域行 + bids（数值升序）+ top3；
// SUP = 邀约快照或当前 supplier_id 为自身（否则 403），仅领域行 + 自身报价（无报价 nil → bid=null）。
func (s *Service) GetSourcingDetail(ctx context.Context, actor model.Actor, id string) (*model.SourcingDetail, error) {
	var detail *model.SourcingDetail
	err := s.tx(ctx, func(tx *sql.Tx) error {
		sr, err := s.store.GetSourcingByIDTx(ctx, tx, id, readPlain)
		if err != nil {
			return fmt.Errorf("service: get sourcing %s: %w", id, err)
		}
		if sr == nil {
			return errNotFound(fmt.Sprintf("service: sourcing %s not found", id))
		}
		if actor.Role == jwtx.RoleSupplier {
			invited, err := s.store.IsInvitedOrSelected(ctx, id, actor.UserID)
			if err != nil {
				return fmt.Errorf("service: check invitation: %w", err)
			}
			if !invited {
				return errForbidden(fmt.Sprintf("service: supplier %s not invited to %s", actor.UserID, id))
			}
			own, err := s.store.GetBidTx(ctx, tx, id, actor.UserID, readPlain)
			if err != nil {
				return fmt.Errorf("service: get own bid: %w", err)
			}
			detail = &model.SourcingDetail{Request: *sr, OwnBid: own}
			return nil
		}
		bids, err := s.store.ListBidsBySourcingTx(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("service: list bids for detail: %w", err)
		}
		detail = &model.SourcingDetail{Request: *sr, Bids: bids}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return detail, nil
}

// ListMyBids 我的历史报价（S23）：仅本人、win 缺省不过滤；分页 GC23。
func (s *Service) ListMyBids(ctx context.Context, supplierID string, q model.MyBidsQuery) (*model.MyBidsPage, error) {
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	items, total, err := s.store.ListBidsBySupplier(ctx, supplierID, q.Win, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("service: list my bids: %w", err)
	}
	return &model.MyBidsPage{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// ListActiveSuppliers manual 选定的本地 active 名录（§9.4：强制 active、supplier_id ASC、分页 GC23）。
func (s *Service) ListActiveSuppliers(ctx context.Context, page, pageSize int) (*model.SupplierPage, error) {
	page, pageSize, err := normalizeListPaging(page, pageSize)
	if err != nil {
		return nil, err
	}
	items, total, err := s.store.ListActiveSuppliers(ctx, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("service: list active suppliers: %w", err)
	}
	return &model.SupplierPage{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// ListDeadLetters 双死信归一列表（OR20 ④）：发布侧 topic 以注入的 SourcingTopic 回填
// （不得为空或硬编码）；消费侧保留行值。
func (s *Service) ListDeadLetters(ctx context.Context, page, pageSize int) (*model.DeadLetterPage, error) {
	page, pageSize, err := normalizeListPaging(page, pageSize)
	if err != nil {
		return nil, err
	}
	items, total, err := s.store.ListDeadLetters(ctx, page, pageSize)
	if err != nil {
		return nil, fmt.Errorf("service: list dead letters: %w", err)
	}
	for i := range items {
		if items[i].Source == model.SourcePublish {
			items[i].Topic = s.sourcingTopic
		}
	}
	return &model.DeadLetterPage{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// normalizeListPaging 校验分页参数并把 db.Paginate 的裸错误映射为 400（GC23；同 user-svc 口径：
// store 层 Paginate 错误无哨兵可辨，故在 service 入口前置校验；归一化后从 limit/offset 反推）。
func normalizeListPaging(page, pageSize int) (int, int, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return 0, 0, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters")
	}
	return offset/limit + 1, limit, nil
}
