package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

const (
	auditActionTagCreate        = "tag_create"
	auditActionTagUpdate        = "tag_update"
	auditActionTagDelete        = "tag_delete"
	auditActionSupplierApproved = "supplier_approved"
	auditActionSupplierRejected = "supplier_rejected"

	reviewActionApprove  = "approve"
	reviewActionReject   = "reject"
	reviewResultApproved = "approved"
	reviewResultRejected = "rejected"
)

// SupplierService 编排供应商管理（U9 能力标签 CRUD + U19 列表/详情 + U20 审核）。
// 标签为权威源变更，每次 upsert/delete 与 SupplierTagChanged 事件同事务发布；
// GC8 操作者角色校验由路由层 RequireRole 承担。
type SupplierService struct {
	store  store.Store
	withTx TxFunc
}

func NewSupplierService(store store.Store, withTx TxFunc) *SupplierService {
	return &SupplierService{store: store, withTx: withTx}
}

// errSupplierNotPending 审核事务内条件更新未命中（并发下已被他人审核）的哨兵。
var errSupplierNotPending = errors.New("service: supplier not pending review")

// validCategory 校验品类 trim 后在固定 5 值 L1 材质白名单内（U9/PR3，
// model.ValidCategory，与 product-svc categories 种子同步），返回 trim 后的品类。
func validCategory(category string) (string, bool) {
	category = strings.TrimSpace(category)
	return category, model.ValidCategory(category)
}

// requireSupplier 供应商存在性/角色前置校验（U9 标签操作与 U20 审核共用）：
// 不存在或非 supplier 角色 → 404（防孤儿标签经事件传播到 sourcing-svc，
// 也保证 /admin/suppliers/:id 路径对象恒为供应商）。
func (s *SupplierService) requireSupplier(ctx context.Context, supplierID string) (*model.User, error) {
	u, err := s.store.GetUserByID(ctx, supplierID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("supplier does not exist")
		}
		return nil, fmt.Errorf("supplier: get supplier: %w", err)
	}
	if u.Role != model.RoleSupplier {
		return nil, apperr.ErrNotFound.WithMessage("supplier does not exist")
	}
	return u, nil
}

// UpsertTag 按自然键 (supplier_id, category) upsert 能力标签（U9）：
// 同品类重复提交=更新。事务内 UpsertSupplierTagTx + 事务内读变更后全量标签 +
// 同事务 AppendSupplierTagChanged；返回全量 tags（handler 直接作为响应体，
// HTMX 重渲染列表省一次请求）。
func (s *SupplierService) UpsertTag(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
	l := logger.LFromContext(ctx)

	var ok bool
	if category, ok = validCategory(category); !ok {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid category, must be one of the 5 fixed materials")
	}
	if !model.ValidQualityStandard(qualityStandard) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid quality standard")
	}
	if _, err := s.requireSupplier(ctx, supplierID); err != nil {
		return nil, err
	}

	// tag ID 应用层生成（INSERT 路径 PK；UPDATE 路径按自然键，ID 不参与）
	tag := &model.SupplierTag{
		ID:              uuid.NewString(),
		SupplierID:      supplierID,
		Category:        category,
		QualityStandard: qualityStandard,
	}

	var (
		tags    []model.SupplierTag
		created bool
	)
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		if created, err = s.store.UpsertSupplierTagTx(ctx, tx, tag); err != nil {
			return err
		}
		if tags, err = s.store.GetSupplierTagsTx(ctx, tx, supplierID); err != nil {
			return err
		}
		return appendSupplierTagChanged(ctx, tx, supplierID, tags)
	}); err != nil {
		l.Error("supplier: upsert tag failed",
			zap.String("supplier_id", supplierID), zap.String("category", category), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update tags, please try again later")
	}

	action := auditActionTagUpdate
	if created {
		action = auditActionTagCreate
	}
	logger.AuditWithFields(l, operatorID, action, "supplier:"+supplierID, "success",
		zap.String("field", category))
	return tags, nil
}

// DeleteTag 按自然键删除能力标签（U9），同事务发布 SupplierTagChanged
// （payload 为删除后剩余全量），返回剩余全量 tags。删除不存在的自然键为
// 幂等空操作（payload 为未变全量，sourcing-svc 覆盖同步无害）。
func (s *SupplierService) DeleteTag(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
	l := logger.LFromContext(ctx)

	var ok bool
	if category, ok = validCategory(category); !ok {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid category, must be one of the 5 fixed materials")
	}
	if _, err := s.requireSupplier(ctx, supplierID); err != nil {
		return nil, err
	}

	var tags []model.SupplierTag
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.DeleteSupplierTagTx(ctx, tx, supplierID, category); err != nil {
			return err
		}
		var err error
		if tags, err = s.store.GetSupplierTagsTx(ctx, tx, supplierID); err != nil {
			return err
		}
		return appendSupplierTagChanged(ctx, tx, supplierID, tags)
	}); err != nil {
		l.Error("supplier: delete tag failed",
			zap.String("supplier_id", supplierID), zap.String("category", category), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to delete tag, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionTagDelete, "supplier:"+supplierID, "success",
		zap.String("field", category))
	return tags, nil
}

// ListTags 查供应商全部能力标签（只读，无审计）。与 UpsertTag/DeleteTag/Detail
// 同口径：不存在/非 supplier → 404（否则空数组与"ID 手误"无法区分）。
func (s *SupplierService) ListTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
	if _, err := s.requireSupplier(ctx, supplierID); err != nil {
		return nil, err
	}
	tags, err := s.store.GetSupplierTags(ctx, supplierID)
	if err != nil {
		return nil, fmt.Errorf("supplier: list tags: %w", err)
	}
	return tags, nil
}

// SupplierItem 供应商列表/详情项（U19 基础信息 + 能力标签，AD54/AD56）。
// SupplierItem 供应商列表/详情行（含能力标签）。json tag 即 REST 响应契约（U19/AD54）。
type SupplierItem struct {
	ID        string              `json:"id"`
	Email     string              `json:"email"`
	Name      string              `json:"name"`
	Status    string              `json:"status"`
	Country   string              `json:"country"`
	RegionID  int8                `json:"region_id"`
	Language  string              `json:"language"`
	CreatedAt time.Time           `json:"created_at"`
	Tags      []model.SupplierTag `json:"tags"`
}

// SupplierListResponse 供应商分页列表响应（GC23）。
type SupplierListResponse struct {
	Items    []SupplierItem `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

// ListSuppliers 分页查询供应商（U19：搜索/状态/标签筛选，GC23 分页；
// status=pending_review 支撑 AD56 待审核列表；列表项含能力标签——store 按页内
// supplier_id 集合批量聚合，非逐行 N+1）。
func (s *SupplierService) ListSuppliers(ctx context.Context, q store.SupplierQuery) (*SupplierListResponse, error) {
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	q.Page, q.PageSize = page, pageSize

	rows, total, err := s.store.ListSuppliers(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("supplier: list suppliers: %w", err)
	}

	items := make([]SupplierItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, supplierItemFromRow(r))
	}
	return &SupplierListResponse{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// GetSupplier 查供应商详情（U19，含能力标签）；非供应商或不存在 → 404。
func (s *SupplierService) GetSupplier(ctx context.Context, supplierID string) (*SupplierItem, error) {
	row, err := s.store.GetSupplierByID(ctx, supplierID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("supplier does not exist")
		}
		return nil, fmt.Errorf("supplier: get supplier: %w", err)
	}
	item := supplierItemFromRow(*row)
	return &item, nil
}

// supplierItemFromRow 映射 store.SupplierRow 为列表/详情项；
// tags nil → 空切片（JSON 序列化为 [] 而非 null）。
func supplierItemFromRow(r store.SupplierRow) SupplierItem {
	return SupplierItem{
		ID:        r.User.ID,
		Email:     r.User.Email,
		Name:      r.User.Name,
		Status:    r.User.Status,
		Country:   r.User.Country,
		RegionID:  r.User.RegionID,
		Language:  r.User.Language,
		CreatedAt: r.User.CreatedAt,
		Tags:      tagsOrEmpty(r.Tags),
	}
}

func tagsOrEmpty(tags []model.SupplierTag) []model.SupplierTag {
	if tags == nil {
		return []model.SupplierTag{}
	}
	return tags
}

// Review 供应商注册审核（U20）：approve → active / reject → disabled（附原因），
// 事务内 status 变更与 SupplierReviewCompleted 事件（target_user_ids=［供应商本人］，
// 事务前经 requireSupplier 解析）。
//
// 重复审核双防线：事务外读 status 非 pending_review → 409（快速失败）；事务内
// 条件更新（WHERE status='pending_review'）未命中 → 409（并发 TOCTOU 防线，
// 防止两个并发审核各自写入并发布冲突事件）。
func (s *SupplierService) Review(ctx context.Context, supplierID, action, reason, operatorID string) error {
	l := logger.LFromContext(ctx)

	if action != reviewActionApprove && action != reviewActionReject {
		return apperr.ErrInvalidParam.WithMessage("invalid review action")
	}
	if action == reviewActionReject && strings.TrimSpace(reason) == "" {
		return apperr.ErrInvalidParam.WithMessage("a reason is required when rejecting")
	}

	u, err := s.requireSupplier(ctx, supplierID)
	if err != nil {
		return err
	}
	if u.Status != model.UserStatusPendingReview {
		return apperr.ErrFailedPrecondition.WithMessage("only suppliers pending review can be reviewed")
	}

	status, result := model.UserStatusActive, reviewResultApproved
	if action == reviewActionReject {
		status, result = model.UserStatusDisabled, reviewResultRejected
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		updated, err := s.store.UpdateStatusTx(ctx, tx, supplierID, model.UserStatusPendingReview, status)
		if err != nil {
			return err
		}
		if !updated {
			return errSupplierNotPending
		}
		return appendSupplierReviewCompleted(ctx, tx, supplierID, result, u.ID)
	}); err != nil {
		if errors.Is(err, errSupplierNotPending) {
			return apperr.ErrFailedPrecondition.WithMessage("only suppliers pending review can be reviewed")
		}
		l.Error("supplier: review failed",
			zap.String("supplier_id", supplierID), zap.String("action", action), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to review supplier, please try again later")
	}

	auditAction, field := auditActionSupplierApproved, operatorID
	if action == reviewActionReject {
		auditAction, field = auditActionSupplierRejected, strings.TrimSpace(reason)
	}
	logger.AuditWithFields(l, operatorID, auditAction, "supplier:"+supplierID, "success",
		zap.String("field", field))
	return nil
}
