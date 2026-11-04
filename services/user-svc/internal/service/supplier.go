package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/jwtx"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// 审计 action（L18 user-svc 组；result 收敛 L19：审核 approve=approved /
// reject=rejected、标签与主数据变更 success、启用恢复 recovered_from_rejected）。
const (
	auditActionSupplierTagChanged     = "supplier_tag_changed"
	auditActionSupplierMasterChanged  = "supplier_master_changed"
	auditActionSupplierReviewApproved = "supplier_review_approved"
	auditActionSupplierReviewRejected = "supplier_review_rejected"
	auditActionSupplierEnabled        = "supplier_enabled"

	reviewActionApprove  = "approve"
	reviewActionReject   = "reject"
	reviewResultApproved = "approved"
	reviewResultRejected = "rejected"
)

// SupplierService 编排供应商管理（U9 能力标签 CRUD + U19 列表/详情/编辑/禁用启用
// + U20 审核）。标签与主数据为权威源变更，与对应 outbox 事件同事务发布；
// GC8 操作者角色校验由路由层 RequireRole 承担。tokenStore 用于 region_id 变更与
// 禁用时吊销全部会话（fail-closed，U19）。
type SupplierService struct {
	store      store.Store
	tokenStore store.TokenStore
	withTx     TxFunc
}

func NewSupplierService(store store.Store, tokenStore store.TokenStore, withTx TxFunc) *SupplierService {
	return &SupplierService{store: store, tokenStore: tokenStore, withTx: withTx}
}

// errStatusConflict 事务内条件更新（CAS）未命中的哨兵：并发下状态已被他人变更
// （审核双防线 U20 / 状态迁移 U19）。调用方一律映射 FailedPrecondition（409，
// §九 通用约定 ⑧③ 状态机兜底 / GC2），不得映射 5xx。
var errStatusConflict = errors.New("service: account status conflict")

// validCategory 校验品类 trim 后在固定 5 值 L1 材质白名单内（U9/PR3，
// model.ValidCategory，与 product-svc categories 种子同步），返回 trim 后的品类。
func validCategory(category string) (string, bool) {
	category = strings.TrimSpace(category)
	return category, model.ValidCategory(category)
}

// requireSupplier 供应商存在性/角色前置校验（U9 标签操作、U19/U20 全部端点共用）：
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
	if u.Role != jwtx.RoleSupplier {
		return nil, apperr.ErrNotFound.WithMessage("supplier does not exist")
	}
	return u, nil
}

// UpsertTag 按自然键 (supplier_id, category) upsert 能力标签（U9）：
// 同品类重复提交=更新（幂等口径由 ON DUPLICATE KEY 承载）。事务内
// UpsertSupplierTagTx + 同事务 AppendSupplierTagChanged（单行增量载荷，U15：
// {supplier_id, category, quality_standard}）+ 事务内读变更后全量标签；
// 返回全量 tags（U9：两个写端点响应均返回更新后的全量标签列表，供 AD55 重渲染）。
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

	qs := qualityStandard
	var tags []model.SupplierTag
	changed := false
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		existing, err := s.store.GetSupplierTagsTx(ctx, tx, supplierID)
		if err != nil {
			return err
		}
		for _, tag := range existing {
			if tag.Category == category && tag.QualityStandard == qualityStandard {
				tags = existing // 同值重放：不写库、不发事件、不写审计
				return nil
			}
		}
		if err := s.store.UpsertSupplierTagTx(ctx, tx, supplierID, category, qualityStandard, time.Now()); err != nil {
			return err
		}
		if err := appendSupplierTagChanged(ctx, tx, supplierID, category, &qs); err != nil {
			return err
		}
		tags, err = s.store.GetSupplierTagsTx(ctx, tx, supplierID)
		changed = err == nil
		return err
	}); err != nil {
		l.Error("supplier: upsert tag failed",
			zap.String("supplier_id", supplierID), zap.String("category", category), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update tags, please try again later")
	}

	if changed {
		logger.AuditWithFields(l, operatorID, auditActionSupplierTagChanged, "supplier:"+supplierID, "success",
			zap.String("category", category))
	}
	return tags, nil
}

// DeleteTag 按自然键删除能力标签（U9），同事务发布 SupplierTagChanged
// （U15 载荷权威源：删除该品类时 quality_standard 携 NULL，消费端据此删除副本行）。
// DELETE 的幂等口径：category 不存在按幂等成功处理——返回删除后的全量 tags，
// 不报错、不写审计、不发事件；supplier_id 不存在或非供应商仍 404（同 upsert 前置校验）。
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
	deleted := false
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		deleted, err = s.store.DeleteSupplierTagTx(ctx, tx, supplierID, category)
		if err != nil {
			return err
		}
		if deleted {
			// 仅实际删除才发事件（幂等删除不重复发，U9）
			if err := appendSupplierTagChanged(ctx, tx, supplierID, category, nil); err != nil {
				return err
			}
		}
		tags, err = s.store.GetSupplierTagsTx(ctx, tx, supplierID)
		return err
	}); err != nil {
		l.Error("supplier: delete tag failed",
			zap.String("supplier_id", supplierID), zap.String("category", category), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to delete tags, please try again later")
	}

	// 幂等删除（deleted=false）不写审计；实际删除落 supplier_tag_changed 审计（U9 / L18）
	if deleted {
		logger.AuditWithFields(l, operatorID, auditActionSupplierTagChanged, "supplier:"+supplierID, "success",
			zap.String("category", category))
	}
	return tags, nil
}

// SupplierItem 供应商列表/详情项（§9.1 L989/L990 响应字段权威清单：
// {user_id, email, name, country, region_id, language, status, created_at,
// tags[{category, quality_standard}]}——与列表项同构，AD56 审核页数据源）。
type SupplierItem struct {
	UserID    string              `json:"user_id"`
	Email     string              `json:"email"`
	Name      string              `json:"name"`
	Country   string              `json:"country"`
	RegionID  int16               `json:"region_id"`
	Language  string              `json:"language"`
	Status    string              `json:"status"`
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

// ListSuppliers 分页查询供应商（U19：搜索/状态/区域/标签筛选，GC23 分页；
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

// SupplierUpdateReq 供应商编辑请求（U19 编辑可改字段白名单：name/country/
// region_id/language；email/role/password/cert_* 不可改，status 只能经审核端点
// 或 /status 变更，能力标签只能经 /tags）。nil 指针 = 不变更。
type SupplierUpdateReq struct {
	Name     *string
	Country  *string
	RegionID *int
	Language *string
}

// Edit 编辑供应商（U19）：region_id 变更须先 RevokeAll 吊销该用户全部会话再落库
// （JWT region_id claim 需失效，J12 / U18 同款时序，fail-closed：吊销失败 503 且
// 不变更）；name 变更同事务发布 UserNameChanged（审计账）+ UserSupplierChanged
// （U22 副本同步）；其余字段变更同事务发布 UserSupplierChanged。同值重复提交幂等
// （不写审计不发事件，§九 通用约定 ⑧②）。成功 200、响应体 = 编辑后的同一结构。
func (s *SupplierService) Edit(ctx context.Context, supplierID string, req SupplierUpdateReq, operatorID string) (*SupplierItem, error) {
	l := logger.LFromContext(ctx)

	u, err := s.requireSupplier(ctx, supplierID)
	if err != nil {
		return nil, err
	}

	// 值域校验 + 实际变更集计算
	changes, err := computeSupplierChanges(u, req)
	if err != nil {
		return nil, err
	}
	if !changes.any() {
		// 幂等：无实际变更，返回当前详情
		return s.GetSupplier(ctx, supplierID)
	}

	// region_id 变更先吊销全部会话（fail-closed，U19）
	if changes.regionID != nil {
		// U24：吊销受 2s store 调用预算约束（与 M4 同值），超时按 store 不可用 fail-closed
		lctx, cancel := storeCtx(ctx)
		err := s.tokenStore.RevokeAll(lctx, supplierID)
		cancel()
		if err != nil {
			l.Error("supplier: revoke sessions for region change failed",
				zap.String("supplier_id", supplierID), zap.Error(err))
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update supplier, please try again later")
		}
	}

	newName := u.Name
	if changes.name != nil {
		newName = *changes.name
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.UpdateProfileTx(ctx, tx, supplierID, changes.name, changes.language, changes.country, changes.regionID, time.Now()); err != nil {
			return err
		}
		if changes.name != nil {
			if err := appendUserNameChanged(ctx, tx, supplierID, newName); err != nil {
				return err
			}
		}
		// U22：编辑触发 supplier.changed 副本同步（事务内读全量标签保证快照一致）；
		// 仅 pending_review 不发布（未过审不进寻源名录，U20 / S4）；disabled 编辑照常发布——
		// 仅落主数据变更与改名审计账。
		// 锁住当前行后取事件快照，确保与并发禁用/改名串行，杜绝旧状态事件回退副本。
		current, err := s.store.GetUserByIDTx(ctx, tx, supplierID, true)
		if err != nil {
			return err
		}
		if current.Status == model.UserStatusPendingReview {
			return nil
		}
		tags, err := s.store.GetSupplierTagsTx(ctx, tx, supplierID)
		if err != nil {
			return err
		}
		return appendSupplierChanged(ctx, tx, supplierID, current.Name, current.Status, tags, false)
	}); err != nil {
		l.Error("supplier: edit failed", zap.String("supplier_id", supplierID), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update supplier, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionSupplierMasterChanged, "supplier:"+supplierID, "success",
		zap.String("operator_id", operatorID))
	return s.GetSupplier(ctx, supplierID)
}

// SetStatus 禁用/启用供应商（U19：请求体 {status}，作用域仅 active ↔ disabled）：
//   - 目标为 pending_review → FailedPrecondition（409，"account is under review;
//     use the approve/reject endpoints"，E10 ⑫）——否则绕过 U20 审核并发防线且不发 #32；
//   - 禁用须先 RevokeAll 吊销全部会话并写 user:revoked_at 再落库（fail-closed，
//     同 U18 员工禁用时序；吊销失败 503 且状态不变更；落库写 disabled_at）；
//   - 启用不涉及吊销，置 disabled_at = NULL，同事务发布 #32（result=approved，
//     让恢复的供应商知道可以登录了）+ UserSupplierChanged（U22）；U20 恢复路径
//     审计 action=supplier_enabled result=recovered_from_rejected；
//   - 同值重复提交幂等（不写审计不发事件）；成功 204（无响应体，§九 ⑦）。
func (s *SupplierService) SetStatus(ctx context.Context, supplierID, status, operatorID string) error {
	u, err := s.requireSupplier(ctx, supplierID)
	if err != nil {
		return err
	}
	if status != model.UserStatusActive && status != model.UserStatusDisabled {
		return apperr.ErrInvalidParam.WithMessage("status must be active or disabled")
	}
	if u.Status == model.UserStatusPendingReview {
		return apperr.ErrFailedPrecondition.WithMessage("account is under review; use the approve/reject endpoints")
	}
	if u.Status == status {
		return nil // 幂等：状态未变，不写审计不发事件
	}

	now := time.Now()
	switch status {
	case model.UserStatusDisabled:
		return s.disableSupplier(ctx, u, operatorID, now)
	case model.UserStatusActive:
		return s.enableSupplier(ctx, u, operatorID, now)
	}
	return nil
}

// disableSupplier active → disabled：先 RevokeAll（fail-closed，同 U18 员工禁用时序），
// 再事务内 CAS 落库并发布 supplier.changed（U22）。
func (s *SupplierService) disableSupplier(ctx context.Context, u *model.User, operatorID string, now time.Time) error {
	l := logger.LFromContext(ctx)
	// U24：吊销受 2s store 调用预算约束（与 M4 同值），超时按 store 不可用 fail-closed
	lctx, cancel := storeCtx(ctx)
	err := s.tokenStore.RevokeAll(lctx, u.ID)
	cancel()
	if err != nil {
		l.Error("supplier: revoke sessions for disable failed",
			zap.String("supplier_id", u.ID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to disable supplier, please try again later")
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		updated, err := s.store.UpdateStatusTx(ctx, tx, u.ID, u.Status, model.UserStatusDisabled, now)
		if err != nil {
			return err
		}
		if !updated {
			return errStatusConflict
		}
		current, err := s.store.GetUserByIDTx(ctx, tx, u.ID, true)
		if err != nil {
			return err
		}
		tags, err := s.store.GetSupplierTagsTx(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		return appendSupplierChanged(ctx, tx, u.ID, current.Name, model.UserStatusDisabled, tags, false)
	}); err != nil {
		if errors.Is(err, errStatusConflict) {
			// 并发/重复状态迁移按状态机兜底返 409（§九 通用约定 ⑧③ / GC2）。
			// 文案取哨兵默认值：E1 禁对包级哨兵取地址，只能经 WithMessage 拿副本指针。
			return apperr.ErrFailedPrecondition.WithMessage("failed precondition")
		}
		l.Error("supplier: disable failed", zap.String("supplier_id", u.ID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to disable supplier, please try again later")
	}
	logger.AuditWithFields(l, operatorID, auditActionSupplierMasterChanged, "supplier:"+u.ID, "success",
		zap.String("operator_id", operatorID))
	return nil
}

// enableSupplier disabled → active（U20 恢复路径）：不区分禁用来源，统一发 #32
// （result=approved，目标=供应商本人）+ supplier.changed 全量同步（2026-10-26 裁决）。
func (s *SupplierService) enableSupplier(ctx context.Context, u *model.User, operatorID string, now time.Time) error {
	l := logger.LFromContext(ctx)
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		updated, err := s.store.UpdateStatusTx(ctx, tx, u.ID, model.UserStatusDisabled, model.UserStatusActive, now)
		if err != nil {
			return err
		}
		if !updated {
			return errStatusConflict
		}
		current, err := s.store.GetUserByIDTx(ctx, tx, u.ID, true)
		if err != nil {
			return err
		}
		if err := appendSupplierReviewCompleted(ctx, tx, u.ID, reviewResultApproved, u.ID); err != nil {
			return err
		}
		tags, err := s.store.GetSupplierTagsTx(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		return appendSupplierChanged(ctx, tx, u.ID, current.Name, model.UserStatusActive, tags, false)
	}); err != nil {
		if errors.Is(err, errStatusConflict) {
			// 并发/重复状态迁移按状态机兜底返 409（§九 通用约定 ⑧③ / GC2）。
			// 文案取哨兵默认值：E1 禁对包级哨兵取地址，只能经 WithMessage 拿副本指针。
			return apperr.ErrFailedPrecondition.WithMessage("failed precondition")
		}
		l.Error("supplier: enable failed", zap.String("supplier_id", u.ID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to enable supplier, please try again later")
	}
	logger.AuditWithFields(l, operatorID, auditActionSupplierEnabled, "supplier:"+u.ID, "recovered_from_rejected",
		zap.String("operator_id", operatorID))
	return nil
}

// Review 供应商注册审核（U20）：approve → active / reject → disabled（附原因）。
// approve 同事务发布 #32（target=供应商本人）+ UserSupplierChanged（供应商首次进入
// sourcing 副本，U22）；reject 同事务仅发布 #32（disabled 不发 supplier.changed，
// U22）。并发双防线：事务外读 status 非 pending_review → 409（快速失败）；事务内
// 条件更新（WHERE status='pending_review'）未命中 → 409（并发 TOCTOU 防线，
// 防止两个并发审核各自写入并发布冲突事件）。成功 204（§九 ⑦）。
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

	now := time.Now()
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		updated, err := s.store.UpdateStatusTx(ctx, tx, supplierID, model.UserStatusPendingReview, status, now)
		if err != nil {
			return err
		}
		if !updated {
			return errStatusConflict
		}
		current, err := s.store.GetUserByIDTx(ctx, tx, supplierID, true)
		if err != nil {
			return err
		}
		if err := appendSupplierReviewCompleted(ctx, tx, supplierID, result, u.ID); err != nil {
			return err
		}
		if action == reviewActionApprove {
			// U22：审核通过首次进入 sourcing 副本——同事务发布 supplier.changed
			tags, err := s.store.GetSupplierTagsTx(ctx, tx, supplierID)
			if err != nil {
				return err
			}
			return appendSupplierChanged(ctx, tx, supplierID, current.Name, status, tags, false)
		}
		return nil
	}); err != nil {
		if errors.Is(err, errStatusConflict) {
			return apperr.ErrFailedPrecondition.WithMessage("only suppliers pending review can be reviewed")
		}
		l.Error("supplier: review failed",
			zap.String("supplier_id", supplierID), zap.String("action", action), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to review supplier, please try again later")
	}

	if action == reviewActionApprove {
		logger.AuditWithFields(l, operatorID, auditActionSupplierReviewApproved, "supplier:"+supplierID, "approved",
			zap.String("operator_id", operatorID))
	} else {
		logger.AuditWithFields(l, operatorID, auditActionSupplierReviewRejected, "supplier:"+supplierID, "rejected",
			zap.String("reason", strings.TrimSpace(reason)), zap.String("operator_id", operatorID))
	}
	return nil
}

// supplierChanges 供应商编辑的实际变更集（nil = 该字段不变更）。
type supplierChanges struct {
	name     *string
	country  *string
	language *string
	regionID *int8
}

// any 是否至少有一个字段实际变更。
func (c supplierChanges) any() bool {
	return c.name != nil || c.country != nil || c.language != nil || c.regionID != nil
}

// computeSupplierChanges 值域校验 + 实际变更集计算（只判定不落库）：字段值域一律委托
// model 层（区域 / 国家 / 语言，单一事实源），同值不计入变更集（§九 ⑧② 幂等口径）。
func computeSupplierChanges(u *model.User, req SupplierUpdateReq) (supplierChanges, error) {
	var c supplierChanges
	if req.Name != nil {
		t := strings.TrimSpace(*req.Name)
		if t == "" || utf8.RuneCountInString(t) > model.MaxNameLen {
			return c, apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
		}
		if t != u.Name {
			c.name = &t
		}
	}
	if req.Country != nil {
		if !model.ValidCountry(*req.Country) {
			return c, apperr.ErrInvalidParam.WithMessage("invalid country code")
		}
		if *req.Country != u.Country {
			c.country = req.Country
		}
	}
	if req.Language != nil {
		if !model.ValidLanguage(*req.Language) {
			return c, apperr.ErrInvalidParam.WithMessage("invalid language")
		}
		if *req.Language != u.Language {
			c.language = req.Language
		}
	}
	if req.RegionID != nil {
		if !model.ValidRegionIDInt(*req.RegionID) {
			return c, apperr.ErrInvalidParam.WithMessage("invalid region_id")
		}
		if int16(*req.RegionID) != u.RegionID {
			r := int8(*req.RegionID)
			c.regionID = &r
		}
	}
	return c, nil
}

// supplierItemFromRow 映射 store.SupplierRow 为列表/详情项；
// tags nil → 空切片（JSON 序列化为 [] 而非 null）。
func supplierItemFromRow(r store.SupplierRow) SupplierItem {
	return SupplierItem{
		UserID:    r.User.ID,
		Email:     r.User.Email,
		Name:      r.User.Name,
		Country:   r.User.Country,
		RegionID:  r.User.RegionID,
		Language:  r.User.Language,
		Status:    r.User.Status,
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
