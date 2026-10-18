package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

const (
	auditActionStaffCreated  = "staff_created"
	auditActionStaffUpdated  = "staff_updated"
	auditActionStaffDisabled = "staff_disabled"
	auditActionStaffEnabled  = "staff_enabled"
	auditActionRoleChanged   = "role_changed"

	maxEmployeeNoLen = 32 // users.employee_no VARCHAR(32)
)

// staffRoles 5 内部员工角色白名单（创建/角色变更入口校验，
// 禁止创建或变更为 customer/supplier）。
var staffRoles = map[string]struct{}{
	model.RoleSales:       {},
	model.RoleInspector:   {},
	model.RoleAdmin:       {},
	model.RoleSeniorAdmin: {},
}

func validStaffRole(role string) bool {
	_, ok := staffRoles[role]
	return ok
}

// validPassword 密码强度校验：委托 model.ValidPassword（单一事实源，注册/员工创建/前端 CL1 同款）。
func validPassword(pw string) bool {
	return model.ValidPassword(pw)
}

// StaffService 编排员工管理（U18 列表/详情/创建/编辑/禁用启用 + seed-admin
// 引导）。tokenStore 用于角色变更/禁用时吊销全部会话（fail-closed）；
// seed-admin 最小装配可传 nil——SeedAdmin 不触碰 tokenStore。
type StaffService struct {
	store      store.Store
	tokenStore store.TokenStore
	withTx     TxFunc
}

func NewStaffService(store store.Store, tokenStore store.TokenStore, withTx TxFunc) *StaffService {
	return &StaffService{store: store, tokenStore: tokenStore, withTx: withTx}
}

// StaffItem 员工列表/详情项（密码哈希/证书字段不外露）。
// StaffItem 员工列表/详情行。json tag 即 REST 响应契约
// （不含 password_hash——service 层组装时已剔除敏感字段）。
type StaffItem struct {
	ID                 string    `json:"id"`
	Email              string    `json:"email"`
	Name               string    `json:"name"`
	Role               string    `json:"role"`
	Status             string    `json:"status"`
	EmployeeNo         *string   `json:"employee_no"`
	Country            string    `json:"country"`
	RegionID           int8      `json:"region_id"`
	Language           string    `json:"language"`
	MustChangePassword bool      `json:"must_change_password"`
	CreatedAt          time.Time `json:"created_at"`
}

// StaffListResponse 员工分页列表响应（GC23）。
type StaffListResponse struct {
	Items    []StaffItem `json:"items"`
	Total    int64       `json:"total"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
}

// StaffCreateReq 员工创建请求（handler 层 binding 后传入）。
type StaffCreateReq struct {
	Email      string
	Password   string
	Name       string
	EmployeeNo string
	RegionID   int
	Country    string
	Language   string
	Role       string
}

// StaffUpdateReq 员工编辑请求：Name/Language 必填整体更新，
// Role 非空表示角色变更（AD65 角色分配经编辑端点承载，无独立端点）。
type StaffUpdateReq struct {
	Name     string
	Language string
	Role     string
}

// SeedAdminConfig 首个 senior_admin 引导配置（对应 BOOTSTRAP_ADMIN_* 7 个
// env，cmd 层读取后传入，不落仓库）。
type SeedAdminConfig struct {
	Email      string
	Password   string
	Name       string
	EmployeeNo string
	RegionID   int
	Country    string
	Language   string
}

// ListStaff 分页查询员工（GC23 服务端分页；LIKE 通配符转义在 store 层）。
func (s *StaffService) ListStaff(ctx context.Context, q store.StaffQuery) (*StaffListResponse, error) {
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	q.Page, q.PageSize = page, pageSize

	users, total, err := s.store.ListStaff(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("staff: list staff: %w", err)
	}

	items := make([]StaffItem, 0, len(users))
	for _, u := range users {
		items = append(items, staffItemFromUser(u))
	}
	return &StaffListResponse{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// GetStaff 查员工详情。不存在或非员工角色 → 404（路径对象恒为员工，
// 同 customer/supplier 详情口径）。
func (s *StaffService) GetStaff(ctx context.Context, userID string) (*StaffItem, error) {
	u, err := s.getStaffUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	item := staffItemFromUser(u)
	return &item, nil
}

// Create 创建员工：密码强度/姓名/工号/区域/国家/语言校验 → 角色限定 5 内部
// 角色（禁止 customer/supplier）→ bcrypt + must_change_password=1（初始密码
// 由创建者指定故首登必换，requirements.md U18/U6）→ 事务内 CreateUserTx
// （role 随行写入，单角色模型无独立角色行）。
//
// 审计：action=staff_created，resource=user:{userID}，附 role/operator_id 字段。
func (s *StaffService) Create(ctx context.Context, req StaffCreateReq, operatorID string) (*StaffItem, error) {
	l := logger.LFromContext(ctx)

	if !validStaffRole(req.Role) {
		return nil, apperr.ErrInvalidParam.WithMessage("role must be an internal staff role")
	}
	req.Email = model.NormalizeEmail(req.Email) // 与注册/登录同口径，大小写变体不得绕过 uk_email
	if !validPassword(req.Password) {
		return nil, apperr.ErrInvalidParam.WithMessage("password must be at least 8 characters and contain letters and digits")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return nil, apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}
	employeeNo := strings.TrimSpace(req.EmployeeNo)
	if employeeNo == "" || utf8.RuneCountInString(employeeNo) > maxEmployeeNoLen {
		return nil, apperr.ErrInvalidParam.WithMessage("employee_no must not be empty and must not exceed 32 characters")
	}
	// region_id/country/language 同注册常量校验——三列 NOT NULL 无默认值不可缺省。
	// 先按 int 值域校验再收窄 int8（int8() 位截断会绕过：int8(264)=8 命中区域 8）
	if !model.ValidRegionIDInt(req.RegionID) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid region_id")
	}
	if !model.ValidCountry(req.Country) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid country code")
	}
	if !model.ValidLanguage(req.Language) {
		return nil, apperr.ErrInvalidParam.WithMessage("invalid language")
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		return nil, apperr.ErrInvalidParam.WithMessage("password is too long (72 bytes max)")
	}

	u := &model.User{
		ID:                 uuid.NewString(),
		Email:              req.Email,
		Name:               name,
		PasswordHash:       string(newHash),
		RegionID:           int8(req.RegionID),
		Country:            req.Country,
		Language:           req.Language,
		Role:               req.Role,
		Status:             model.UserStatusActive,
		EmployeeNo:         &employeeNo,
		MustChangePassword: true,
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.CreateUserTx(ctx, tx, u)
	}); err != nil {
		if errors.Is(err, model.ErrEmailDuplicate) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("email already exists")
		}
		if errors.Is(err, model.ErrEmployeeNoDuplicate) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("employee_no already exists")
		}
		l.Error("staff: create failed", zap.String("email", req.Email), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create staff member, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionStaffCreated, "user:"+u.ID, "success",
		zap.String("role", req.Role), zap.String("operator_id", operatorID))
	item := staffItemFromUser(u)
	return &item, nil
}

// Update 编辑员工（name/language 整体更新；role 非空时角色变更，AD65）：
//   - 角色变更先 `tokenStore.RevokeAll`（fail-closed 先吊销后落库，对齐改密
//     时序）——吊销写 `user:revoked_at`（TTL 900s）并由 M4 拒绝旧 access token
//     （access 只带签发时的 role，有效期 15min，不吊销则旧角色在窗口内仍生效），
//     同时删除该用户全部 refresh 条目（refresh 每次刷新都按 user_id 重读权威
//     role，不存在"沿用旧 role 存活 7d"的路径）；吊销失败 → 503 且角色不变更。
//     吊销成功后落库失败为混合状态（会话已吊销但角色未变），重试可恢复。
//   - 事务内 UpdateUserTx；name 变更时同事务写 UserNameChanged outbox（审计
//     账——订单冗余名称列为下单时一次性快照，不随事件回写，ganfanon.md S4/S5
//     快照口径，与 U16 本人改名同口径）；角色变更同事务 UpdateRoleTx。
//
// 审计：role 变更 action=role_changed（U11 角色变更口径），否则 staff_updated。
func (s *StaffService) Update(ctx context.Context, userID string, req StaffUpdateReq, operatorID string) error {
	l := logger.LFromContext(ctx)

	u, err := s.getStaffUser(ctx, userID)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}
	if !model.ValidLanguage(req.Language) {
		return apperr.ErrInvalidParam.WithMessage("invalid language")
	}
	roleChanged := req.Role != ""
	if roleChanged && !validStaffRole(req.Role) {
		return apperr.ErrInvalidParam.WithMessage("role must be an internal staff role")
	}

	if roleChanged {
		if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
			l.Error("staff: revoke sessions failed", zap.String("user_id", userID), zap.Error(err))
			return apperr.ErrServiceUnavailable.WithMessage("failed to change role, please try again later")
		}
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.UpdateUserTx(ctx, tx, userID, name, req.Language); err != nil {
			return err
		}
		if name != u.Name {
			if err := appendUserNameChanged(ctx, tx, userID, name); err != nil {
				return err
			}
		}
		if roleChanged {
			return s.store.UpdateRoleTx(ctx, tx, userID, req.Role)
		}
		return nil
	}); err != nil {
		l.Error("staff: update failed", zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to update staff member, please try again later")
	}

	if roleChanged {
		logger.AuditWithFields(l, operatorID, auditActionRoleChanged, "user:"+userID, "success",
			zap.String("role", req.Role), zap.String("operator_id", operatorID))
	} else {
		logger.AuditWithFields(l, operatorID, auditActionStaffUpdated, "user:"+userID, "success",
			zap.String("operator_id", operatorID))
	}
	return nil
}

// SetStatus 禁用/启用员工。禁用先吊销全部会话再置 disabled（fail-closed：
// refresh 不校验 status，不吊销则被禁用者既有 refresh 可持续续期 7d；
// 吊销失败 → 503 且状态不变）；启用不吊销。
// 审计：staff_disabled / staff_enabled。
func (s *StaffService) SetStatus(ctx context.Context, userID, action, operatorID string) error {
	l := logger.LFromContext(ctx)

	if _, err := s.getStaffUser(ctx, userID); err != nil {
		return err
	}

	switch action {
	case "disable":
		if err := s.tokenStore.RevokeAll(ctx, userID); err != nil {
			l.Error("staff: revoke sessions failed", zap.String("user_id", userID), zap.Error(err))
			return apperr.ErrServiceUnavailable.WithMessage("failed to disable account, please try again later")
		}
		if err := s.store.UpdateStatus(ctx, userID, model.UserStatusDisabled); err != nil {
			l.Error("staff: disable failed", zap.String("user_id", userID), zap.Error(err))
			return apperr.ErrServiceUnavailable.WithMessage("failed to disable account, please try again later")
		}
		logger.Audit(l, operatorID, auditActionStaffDisabled, "user:"+userID, "success")
	case "enable":
		if err := s.store.UpdateStatus(ctx, userID, model.UserStatusActive); err != nil {
			l.Error("staff: enable failed", zap.String("user_id", userID), zap.Error(err))
			return apperr.ErrServiceUnavailable.WithMessage("failed to enable account, please try again later")
		}
		logger.Audit(l, operatorID, auditActionStaffEnabled, "user:"+userID, "success")
	default:
		return apperr.ErrInvalidParam.WithMessage("invalid operation")
	}
	return nil
}

// SeedAdmin 首个 senior_admin 引导（requirements.md U18/DP3）：
//   - 任一引导凭证缺失/非法 → fail-fast（env 读取在 cmd 层，不落仓库）；
//   - 已存在 senior_admin → 记 INFO 直接返回（幂等，不覆盖不报错）；
//   - 否则事务创建：bcrypt、must_change_password=1（初始密码带外交付首登必换）、
//     cert 三字段 NULL（员工无 CA 证书）、role=senior_admin 随行写入。
//
// 不触碰 tokenStore（seed-admin 最小装配可传 nil）。
// 审计：action=staff_created，field=bootstrap。
func (s *StaffService) SeedAdmin(ctx context.Context, cfg SeedAdminConfig) error {
	l := logger.LFromContext(ctx)

	if cfg.Email == "" {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_EMAIL 缺失")
	}
	cfg.Email = model.NormalizeEmail(cfg.Email) // 与注册/登录同口径
	if !validPassword(cfg.Password) {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_PASSWORD 须至少 8 位且包含字母和数字")
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_NAME 缺失或超长")
	}
	employeeNo := strings.TrimSpace(cfg.EmployeeNo)
	if employeeNo == "" || utf8.RuneCountInString(employeeNo) > maxEmployeeNoLen {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_EMPLOYEE_NO 缺失或超长")
	}
	if !model.ValidRegionIDInt(cfg.RegionID) {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_REGION_ID 非法: %d", cfg.RegionID)
	}
	if !model.ValidCountry(cfg.Country) {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_COUNTRY 非法: %q", cfg.Country)
	}
	if !model.ValidLanguage(cfg.Language) {
		return fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_LANGUAGE 非法: %q", cfg.Language)
	}

	// activeOnly：禁用中的 senior_admin 不应阻塞重新引导（引导目的是恢复可用管理员）
	ids, err := s.store.GetUserIDsByRoles(ctx, []string{model.RoleSeniorAdmin}, true)
	if err != nil {
		return fmt.Errorf("seed-admin: check existing senior_admin: %w", err)
	}
	if len(ids) > 0 {
		l.Info("seed-admin: senior_admin 已存在，跳过（幂等）",
			zap.String("existing_id", ids[0]))
		return nil
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(cfg.Password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("seed-admin: password 过长（最多 72 字节）: %w", err)
	}
	u := &model.User{
		ID:                 uuid.NewString(),
		Email:              cfg.Email,
		Name:               name,
		PasswordHash:       string(newHash),
		RegionID:           int8(cfg.RegionID),
		Country:            cfg.Country,
		Language:           cfg.Language,
		Role:               model.RoleSeniorAdmin,
		Status:             model.UserStatusActive,
		EmployeeNo:         &employeeNo,
		MustChangePassword: true,
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return s.store.CreateUserTx(ctx, tx, u)
	}); err != nil {
		if errors.Is(err, model.ErrEmailDuplicate) {
			return fmt.Errorf("seed-admin: 邮箱已占用: %w", err)
		}
		if errors.Is(err, model.ErrEmployeeNoDuplicate) {
			return fmt.Errorf("seed-admin: 工号已占用: %w", err)
		}
		return fmt.Errorf("seed-admin: create user: %w", err)
	}

	logger.AuditWithFields(l, u.ID, auditActionStaffCreated, "user:"+u.ID, "success",
		zap.String("field", "bootstrap"))
	return nil
}

// getStaffUser 查用户并限定为员工角色：不存在或非员工 → 404。
func (s *StaffService) getStaffUser(ctx context.Context, userID string) (*model.User, error) {
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("staff member does not exist")
		}
		return nil, fmt.Errorf("staff: get user: %w", err)
	}
	if !validStaffRole(u.Role) {
		return nil, apperr.ErrNotFound.WithMessage("staff member does not exist")
	}
	return u, nil
}

// staffItemFromUser 映射 model.User 为员工列表/详情项。
func staffItemFromUser(u *model.User) StaffItem {
	return StaffItem{
		ID:                 u.ID,
		Email:              u.Email,
		Name:               u.Name,
		Role:               u.Role,
		Status:             u.Status,
		EmployeeNo:         u.EmployeeNo,
		Country:            u.Country,
		RegionID:           u.RegionID,
		Language:           u.Language,
		MustChangePassword: u.MustChangePassword,
		CreatedAt:          u.CreatedAt,
	}
}
