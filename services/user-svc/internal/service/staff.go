package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/jwtx"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// 审计 action（L18 user-svc 组：员工账号管理各动作统一 staff_manage，
// 角色变更独立 role_changed；result 收敛 L19）。
const (
	auditActionStaffManage = "staff_manage"
	auditActionRoleChanged = "role_changed"

	// auditActionEmployeePasswordReset U18b 重置口令（L18；result=reset_by_admin，L19）。
	auditActionEmployeePasswordReset = "employee_password_reset"

	maxEmployeeNoLen = 32 // users.employee_no VARCHAR(32)
)

// staffRoles 4 内部员工角色白名单（创建/角色变更入口校验，U7「内部员工角色为 4 个」；
// 禁止创建或变更为 customer/supplier）。
var staffRoles = map[string]struct{}{
	jwtx.RoleSales:       {},
	jwtx.RoleInspector:   {},
	jwtx.RoleAdmin:       {},
	jwtx.RoleSeniorAdmin: {},
}

func validStaffRole(role string) bool {
	_, ok := staffRoles[role]
	return ok
}

// StaffService 编排员工管理（U18 列表/详情/创建/编辑/禁用启用/重置口令 + seed-admin
// 引导）。tokenStore 用于角色/区域变更与禁用时吊销全部会话（fail-closed）、
// 重置口令时吊销全部会话（U18b）；mailer 为一次性口令邮件通道（U18b：user-svc
// 自身 SMTP 直发，不经 notify-svc）；seed-admin 最小装配可传 nil——SeedAdmin
// 不触碰二者。
type StaffService struct {
	store      store.Store
	tokenStore store.TokenStore
	mailer     Mailer
	withTx     TxFunc
}

func NewStaffService(store store.Store, tokenStore store.TokenStore, mailer Mailer, withTx TxFunc) *StaffService {
	return &StaffService{store: store, tokenStore: tokenStore, mailer: mailer, withTx: withTx}
}

// StaffItem 员工列表/详情项（§9.1 L982/L987 响应字段权威清单：
// {user_id, email, name, role, employee_no, region_id, country, language, status,
// must_change_password, disabled_at, created_at}——不含口令哈希与任何 token）。
type StaffItem struct {
	UserID             string     `json:"user_id"`
	Email              string     `json:"email"`
	Name               string     `json:"name"`
	Role               string     `json:"role"`
	Status             string     `json:"status"`
	EmployeeNo         *string    `json:"employee_no"`
	RegionID           int16      `json:"region_id"`
	Country            string     `json:"country"`
	Language           string     `json:"language"`
	MustChangePassword bool       `json:"must_change_password"`
	DisabledAt         *time.Time `json:"disabled_at"`
	CreatedAt          time.Time  `json:"created_at"`
}

// StaffListResponse 员工分页列表响应（GC23）。
type StaffListResponse struct {
	Items    []StaffItem `json:"items"`
	Total    int64       `json:"total"`
	Page     int         `json:"page"`
	PageSize int         `json:"page_size"`
}

// StaffCreateReq 员工创建请求（U18 请求体字段权威源：{email, name, employee_no,
// role, language, region_id, country, password}——除 language/region_id/country 外
// 均必填，此处由 handler binding 承载必填性；服务层做值域校验）。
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

// StaffUpdateReq 员工编辑请求（U18：含 name/language/role/region_id/country；
// nil 指针 / 空值 = 不变更，§九 通用约定 ⑧② 覆盖语义——重复提交同值幂等且不写审计）。
type StaffUpdateReq struct {
	Name     *string
	Language *string
	Role     string
	RegionID *int
	Country  *string
}

// EmployeeOptionItem 员工选项行（U18 options 端点 minimal 结构）。
type EmployeeOptionItem struct {
	UserID     string  `json:"user_id"`
	Name       string  `json:"name"`
	EmployeeNo *string `json:"employee_no"`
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

// ListStaff 分页查询员工（GC23 服务端分页；LIKE 通配符转义在 store 层；
// 查询参数 q/role/status，§9.1 L982）。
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

// ListEmployeeOptions 员工选项（U18 options 端点：查询参数 role 必填、仅
// inspector——OR15 指派驻场监造的下拉数据源；按 name 升序返回 minimal 结构）。
func (s *StaffService) ListEmployeeOptions(ctx context.Context, role string) ([]EmployeeOptionItem, error) {
	if role != jwtx.RoleInspector {
		return nil, apperr.ErrInvalidParam.WithMessage("role must be inspector")
	}
	rows, err := s.store.ListEmployeeOptions(ctx, role)
	if err != nil {
		return nil, fmt.Errorf("staff: list employee options: %w", err)
	}
	items := make([]EmployeeOptionItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, EmployeeOptionItem{UserID: r.ID, Name: r.Name, EmployeeNo: r.EmployeeNo})
	}
	return items, nil
}

// Create 创建员工（U18）：密码强度/姓名/工号/区域/国家/语言校验 → 角色限定 4 内部
// 角色（禁止 customer/supplier）→ argon2id + must_change_password=1（初始密码
// 由创建者带外交付故首登必换，U6）→ 事务内 CreateUserTx（role 随行写入，
// 单角色模型无独立角色行）。成功 200、响应体 = 详情结构且 must_change_password=1
// （AD1 强制改密跳转依赖此字段随创建响应返回）。
//
// 审计：action=staff_manage，resource=user:{userID}，附 role/operator_id 字段。
func (s *StaffService) Create(ctx context.Context, req StaffCreateReq, operatorID string) (*StaffItem, error) {
	l := logger.LFromContext(ctx)

	if !validStaffRole(req.Role) {
		return nil, apperr.ErrInvalidParam.WithMessage("role must be an internal staff role")
	}
	req.Email = model.NormalizeEmail(req.Email) // 与注册/登录同口径，大小写变体不得绕过 uk_email
	if !model.ValidPassword(req.Password) {
		return nil, apperr.ErrInvalidParam.WithMessage("password must be 10-128 characters and contain letters and digits")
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
	newHash, err := model.HashPassword(req.Password)
	if err != nil {
		return nil, fmt.Errorf("staff: hash password: %w", err)
	}

	u := &model.User{
		ID:                 uuid.NewString(),
		Email:              req.Email,
		Name:               name,
		PasswordHash:       newHash,
		RegionID:           int16(req.RegionID),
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
		l.Error("staff: create failed", zap.String("email", logger.MaskEmail(req.Email)), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to create staff member, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionStaffManage, "user:"+u.ID, "success",
		zap.String("role", req.Role), zap.String("operator_id", operatorID))
	// 创建响应体 = 详情结构（U18），含 created_at：该列由 DB DEFAULT CURRENT_TIMESTAMP(3)
	// 填充（db.InsertRow 跳过零值时间列，D7），内存对象上不存值，故必须回读权威行
	//（与 Update / SetStatus 的同款口径）。
	return s.GetStaff(ctx, u.ID)
}

// Update 编辑员工（U18：name/language/role/region_id/country 局部更新；nil = 不变更）：
//   - 角色或 region_id 变更先 `tokenStore.RevokeAll`（fail-closed 先吊销后落库，对齐
//     改密时序）——吊销写 `user:revoked_at`（TTL 900s）并由 M4 拒绝旧 access token
//     （access 只带签发时的 role/region_id，有效期 15min，不吊销则旧值在窗口内仍生效），
//     同时删除该用户全部 refresh 条目（refresh 每次刷新都按 user_id 重读权威行，
//     不存在"沿用旧 role 存活 7d"的路径）；吊销失败 → 503 且不变更；
//   - 事务内 UpdateProfileTx +（角色变更）UpdateRoleTx；name 变更时同事务写
//     UserNameChanged outbox（审计账——订单冗余名称列为下单时一次性快照，不随
//     事件回写，与 U16 本人改名同口径）；员工亦可经 U16 端点自助改名，两路径并存；
//   - 同值重复提交幂等：无实际变更时不写审计不发事件（§九 通用约定 ⑧②）。
//
// 审计：role 变更 action=role_changed（U11 角色变更口径），否则 staff_manage。
// 返回变更后的详情结构（U18：编辑成功 200、响应体 = 变更后详情）。
func (s *StaffService) Update(ctx context.Context, userID string, req StaffUpdateReq, operatorID string) (*StaffItem, error) {
	l := logger.LFromContext(ctx)

	u, err := s.getStaffUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 值域校验 + 实际变更集计算（同值 → 不变更，幂等口径）
	changes, err := computeStaffChanges(u, req)
	if err != nil {
		return nil, err
	}
	if !changes.any() {
		// 幂等：无实际变更，返回当前详情，不写审计不发事件
		item := staffItemFromUser(u)
		return &item, nil
	}

	// 角色或区域变更先吊销全部会话（fail-closed，U18；JWT role/region_id claim 需失效）
	if changes.roleChanged || changes.regionID != nil {
		// U24：吊销受 2s store 调用预算约束（与 M4 同值），超时按 store 不可用 fail-closed
		lctx, cancel := storeCtx(ctx)
		err := s.tokenStore.RevokeAll(lctx, userID)
		cancel()
		if err != nil {
			l.Error("staff: revoke sessions failed", zap.String("user_id", userID), zap.Error(err))
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update staff member, please try again later")
		}
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.UpdateProfileTx(ctx, tx, userID, changes.name, changes.language, changes.country, changes.regionID, time.Now()); err != nil {
			return err
		}
		if changes.name != nil {
			if err := appendUserNameChanged(ctx, tx, userID, *changes.name); err != nil {
				return err
			}
		}
		if changes.roleChanged {
			return s.store.UpdateRoleTx(ctx, tx, userID, req.Role, time.Now())
		}
		return nil
	}); err != nil {
		l.Error("staff: update failed", zap.String("user_id", userID), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to update staff member, please try again later")
	}

	if changes.name != nil {
		logger.AuditWithFields(l, operatorID, auditActionUserNameChanged, "user:"+userID, "success",
			zap.String("operator_id", operatorID))
	}
	if changes.roleChanged {
		logger.AuditWithFields(l, operatorID, auditActionRoleChanged, "user:"+userID, "success",
			zap.String("role", req.Role), zap.String("operator_id", operatorID))
	}
	if changes.name == nil && !changes.roleChanged {
		logger.AuditWithFields(l, operatorID, auditActionStaffManage, "user:"+userID, "success",
			zap.String("operator_id", operatorID))
	}
	return s.GetStaff(ctx, userID)
}

// SetStatus 禁用/启用员工（U18：请求体 {status}，枚举 active/disabled 二值）。
// 禁用先吊销全部会话再落库（fail-closed：refresh 不校验 status，不吊销则被禁用者
// 既有 refresh 可持续续期 7d；M4 只查 user:revoked_at 不查 status）；落库同语句写
// disabled_at = NOW()。启用不涉及吊销，同语句置 disabled_at = NULL。
// 同值重复提交幂等（不写审计）。返回变更后的详情结构（成功 200）。
func (s *StaffService) SetStatus(ctx context.Context, userID, status, operatorID string) (*StaffItem, error) {
	l := logger.LFromContext(ctx)

	u, err := s.getStaffUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if status != model.UserStatusActive && status != model.UserStatusDisabled {
		return nil, apperr.ErrInvalidParam.WithMessage("status must be active or disabled")
	}
	if u.Status == status {
		// 幂等：状态未变（含员工本就 active 的 enable 重复提交），不写审计
		item := staffItemFromUser(u)
		return &item, nil
	}

	switch status {
	case model.UserStatusDisabled:
		// U24：吊销受 2s store 调用预算约束（与 M4 同值），超时按 store 不可用 fail-closed
		lctx, cancel := storeCtx(ctx)
		err := s.tokenStore.RevokeAll(lctx, userID)
		cancel()
		if err != nil {
			l.Error("staff: revoke sessions failed", zap.String("user_id", userID), zap.Error(err))
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to disable account, please try again later")
		}
		if err := s.store.UpdateStatus(ctx, userID, model.UserStatusDisabled, time.Now()); err != nil {
			l.Error("staff: disable failed", zap.String("user_id", userID), zap.Error(err))
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to disable account, please try again later")
		}
		logger.AuditWithFields(l, operatorID, auditActionStaffManage, "user:"+userID, "success",
			zap.String("operator_id", operatorID))
	case model.UserStatusActive:
		if err := s.store.UpdateStatus(ctx, userID, model.UserStatusActive, time.Now()); err != nil {
			l.Error("staff: enable failed", zap.String("user_id", userID), zap.Error(err))
			return nil, apperr.ErrServiceUnavailable.WithMessage("failed to enable account, please try again later")
		}
		logger.AuditWithFields(l, operatorID, auditActionStaffManage, "user:"+userID, "success",
			zap.String("operator_id", operatorID))
	}
	return s.GetStaff(ctx, userID)
}

var errResetTargetChanged = errors.New("service: staff reset target changed")

// ResetPassword 重置员工口令（U18b，落地 GC33「管理员重置生成一次性口令」）：
// 服务端生成满足 U25 强度的一次性口令 → 经 user-svc 自身 SMTP 直发该员工邮箱
// （不经 notify-svc）→ RevokeAll 吊销该员工全部会话（fail-closed：吊销失败返 503
// 且不落新 hash、不改标记）→ 同事务置 must_change_password=1 + 新 hash。
// 响应不返回口令明文（204 由 handler 承载）。
//
// 重复调用语义：以最后一次为准——每次调用生成新一次性口令并使前一次口令立即
// 失效（旧 hash 被覆盖），每次调用均 RevokeAll 并写审计（result=reset_by_admin），
// 不静默跳过。
// 目标须存在且 status='active'（否则 404 / FailedPrecondition）、仅 4 内部员工
// 角色适用（getStaffUser 已限定）。
func (s *StaffService) ResetPassword(ctx context.Context, userID, operatorID string) error {
	l := logger.LFromContext(ctx)

	u, err := s.getStaffUser(ctx, userID)
	if err != nil {
		return err
	}
	if u.Status != model.UserStatusActive {
		return apperr.ErrFailedPrecondition.WithMessage("target staff member is not active")
	}

	password, err := generateOneTimePassword()
	if err != nil {
		return fmt.Errorf("staff: generate one-time password: %w", err)
	}
	newHash, err := model.HashPassword(password)
	if err != nil {
		return fmt.Errorf("staff: hash one-time password: %w", err)
	}

	// fail-closed：先吊销全部会话，失败 503 且不落新 hash、不改标记（U18b 同款时序）
	// U24：吊销受 2s store 调用预算约束（与 M4 同值）
	lctx, cancel := storeCtx(ctx)
	err = s.tokenStore.RevokeAll(lctx, userID)
	cancel()
	if err != nil {
		l.Error("staff: revoke sessions for password reset failed", zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to reset password, please try again later")
	}

	// 行锁覆盖“落库 + 发信 + 提交”：并发重置按锁获取顺序串行，最后一次提交对应
	// 最后一封邮件；发送失败则回滚，不使旧口令失效。
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		locked, err := s.store.GetUserByIDTx(ctx, tx, userID, true)
		if err != nil {
			return err
		}
		if locked.Status != model.UserStatusActive || !validStaffRole(locked.Role) {
			return errResetTargetChanged
		}
		subject := "Your one-time password"
		body := "Your administrator has reset your password. Your one-time password is: " + password + "\nYou must change it at first sign-in."
		if err := s.mailer.Send(ctx, locked.Email, subject, body); err != nil {
			return fmt.Errorf("staff: send one-time password: %w", err)
		}
		return s.store.UpdatePasswordTx(ctx, tx, userID, newHash, true, time.Now())
	}); err != nil {
		if errors.Is(err, errResetTargetChanged) {
			return apperr.ErrFailedPrecondition.WithMessage("target staff member is no longer active")
		}
		l.Error("staff: reset password failed", zap.String("user_id", userID), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("failed to reset password, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionEmployeePasswordReset, "user:"+userID, "reset_by_admin",
		zap.String("operator_id", operatorID))
	return nil
}

// SeedAdmin 首个 senior_admin 引导（U18a / DP3）：
//   - 任一引导凭证缺失/非法 → fail-fast（env 读取在 cmd 层，不落仓库）；
//   - 已存在 senior_admin → 记 INFO 直接返回（幂等，不覆盖不报错）；
//   - 否则事务创建：argon2id、must_change_password=1（初始密码带外交付首登必换）、
//     cert 三字段 NULL（员工无 CA 证书）、role=senior_admin 随行写入。
//
// 不触碰 tokenStore / mailer（seed-admin 最小装配可传 nil）。
// 审计：action=staff_manage，field=bootstrap。
func (s *StaffService) SeedAdmin(ctx context.Context, cfg SeedAdminConfig) error {
	l := logger.LFromContext(ctx)

	name, employeeNo, err := validateSeedCfg(&cfg)
	if err != nil {
		return err
	}

	// activeOnly：禁用中的 senior_admin 不应阻塞重新引导（引导目的是恢复可用管理员）
	ids, err := s.store.GetUserIDsByRoles(ctx, []string{jwtx.RoleSeniorAdmin}, true)
	if err != nil {
		return fmt.Errorf("seed-admin: check existing senior_admin: %w", err)
	}
	if len(ids) > 0 {
		l.Info("seed-admin: senior_admin 已存在，跳过（幂等）",
			zap.String("existing_id", ids[0]))
		return nil
	}

	newHash, err := model.HashPassword(cfg.Password)
	if err != nil {
		return fmt.Errorf("seed-admin: hash password: %w", err)
	}

	// 无 active senior_admin 时，若同邮箱是禁用的 senior_admin，则恢复原行而非
	// 新插导致 uk_email / uk_employee_no 冲突（U18a：禁用中的不阻塞重新引导）。
	handled, err := s.reactivateSeedAdmin(ctx, cfg, name, employeeNo, newHash)
	if err != nil {
		return err
	}
	if handled {
		return nil
	}

	u := &model.User{
		ID:                 uuid.NewString(),
		Email:              cfg.Email,
		Name:               name,
		PasswordHash:       newHash,
		RegionID:           int16(cfg.RegionID),
		Country:            cfg.Country,
		Language:           cfg.Language,
		Role:               jwtx.RoleSeniorAdmin,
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

	logger.AuditWithFields(l, u.ID, auditActionStaffManage, "user:"+u.ID, "success",
		zap.String("field", "bootstrap"))
	return nil
}

// generateOneTimePassword 生成满足 U25 强度的一次性口令（12 位，保证至少一个
// 字母与一个数字；crypto/rand 无偏采样）。
func generateOneTimePassword() (string, error) {
	// 字母区 48 字符（大小写各 24，去易混淆 l/o/I/O）+ 数字区 8 字符
	const letters = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ"
	const digits = "23456789"
	const length = 12
	out := make([]byte, length)
	for i := range out {
		pool := letters + digits
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(pool))))
		if err != nil {
			return "", err
		}
		out[i] = pool[n.Int64()]
	}
	// 保证字母+数字各至少一位（首位置字母、末位置数字，其余随机）
	first, err := randIndex(len(letters))
	if err != nil {
		return "", err
	}
	last, err := randIndex(len(digits))
	if err != nil {
		return "", err
	}
	out[0] = letters[first]
	out[length-1] = digits[last]
	return string(out), nil
}

func randIndex(n int) (int, error) {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		// 安全凭据生成不得静默降熵：随机源失败必须让调用方感知。
		return 0, fmt.Errorf("staff: crypto/rand index: %w", err)
	}
	return int(v.Int64()), nil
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

// staffChanges 员工编辑的实际变更集（nil = 该字段不变更；roleChanged 单独标记，
// 对应 §九 通用约定 ⑧② 的「同值重复提交幂等」口径）。
type staffChanges struct {
	name        *string
	language    *string
	country     *string
	regionID    *int8
	roleChanged bool
}

// any 是否至少有一个字段实际变更。
func (c staffChanges) any() bool {
	return c.name != nil || c.language != nil || c.country != nil || c.regionID != nil || c.roleChanged
}

// computeStaffChanges 值域校验 + 实际变更集计算（只判定不落库）：字段值域一律委托
// model 层（区域 / 国家 / 语言，单一事实源），角色限 4 个内部员工角色。
func computeStaffChanges(u *model.User, req StaffUpdateReq) (staffChanges, error) {
	var c staffChanges
	if req.Name != nil {
		t := strings.TrimSpace(*req.Name)
		if t == "" || utf8.RuneCountInString(t) > maxNameLen {
			return c, apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
		}
		if t != u.Name {
			c.name = &t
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
	if req.Country != nil {
		if !model.ValidCountry(*req.Country) {
			return c, apperr.ErrInvalidParam.WithMessage("invalid country code")
		}
		if *req.Country != u.Country {
			c.country = req.Country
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
	if req.Role != "" {
		if !validStaffRole(req.Role) {
			return c, apperr.ErrInvalidParam.WithMessage("role must be an internal staff role")
		}
		c.roleChanged = req.Role != u.Role
	}
	return c, nil
}

// validateSeedCfg 校验 BOOTSTRAP_ADMIN_* 七项并就地归一化 email / trim 姓名与工号；
// 值域口径与注册、员工创建同源（U18a / U25），缺失或非法一律 fail-fast。
func validateSeedCfg(cfg *SeedAdminConfig) (name, employeeNo string, err error) {
	if cfg.Email == "" {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_EMAIL 缺失")
	}
	cfg.Email = model.NormalizeEmail(cfg.Email) // 与注册/登录同口径
	if !model.ValidPassword(cfg.Password) {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_PASSWORD 须 10-128 位且包含字母和数字")
	}
	name = strings.TrimSpace(cfg.Name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_NAME 缺失或超长")
	}
	employeeNo = strings.TrimSpace(cfg.EmployeeNo)
	if employeeNo == "" || utf8.RuneCountInString(employeeNo) > maxEmployeeNoLen {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_EMPLOYEE_NO 缺失或超长")
	}
	if !model.ValidRegionIDInt(cfg.RegionID) {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_REGION_ID 非法: %d", cfg.RegionID)
	}
	if !model.ValidCountry(cfg.Country) {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_COUNTRY 非法: %q", cfg.Country)
	}
	if !model.ValidLanguage(cfg.Language) {
		return "", "", fmt.Errorf("seed-admin: BOOTSTRAP_ADMIN_LANGUAGE 非法: %q", cfg.Language)
	}
	return name, employeeNo, nil
}

// reactivateSeedAdmin 恢复被禁用的同邮箱 senior_admin（U18a：新插会撞 uk_email /
// uk_employee_no）。返回 handled=false 表示无同邮箱行，调用方继续走新建。
func (s *StaffService) reactivateSeedAdmin(ctx context.Context, cfg SeedAdminConfig, name, employeeNo, newHash string) (bool, error) {
	existing, getErr := s.store.GetUserByEmail(ctx, cfg.Email)
	if getErr != nil {
		if errors.Is(getErr, model.ErrUserNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("seed-admin: check existing email: %w", getErr)
	}
	if existing.Role != jwtx.RoleSeniorAdmin || existing.Status != model.UserStatusDisabled {
		return false, fmt.Errorf("seed-admin: 邮箱已占用")
	}
	reactivated := false
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		var err error
		reactivated, err = s.store.ReactivateSeedAdminTx(ctx, tx, existing.ID, newHash, name, employeeNo,
			cfg.Country, cfg.Language, int8(cfg.RegionID), time.Now())
		return err
	}); err != nil {
		if errors.Is(err, model.ErrEmployeeNoDuplicate) {
			return true, fmt.Errorf("seed-admin: 工号已占用: %w", err)
		}
		return true, fmt.Errorf("seed-admin: reactivate disabled admin: %w", err)
	}
	if !reactivated {
		return true, fmt.Errorf("seed-admin: 禁用管理员状态已变化，请重试")
	}
	logger.AuditWithFields(logger.LFromContext(ctx), existing.ID, auditActionStaffManage, "user:"+existing.ID, "success",
		zap.String("field", "bootstrap_reactivated"))
	return true, nil
}

// staffItemFromUser 映射 model.User 为员工列表/详情项。
func staffItemFromUser(u *model.User) StaffItem {
	return StaffItem{
		UserID:             u.ID,
		Email:              u.Email,
		Name:               u.Name,
		Role:               u.Role,
		Status:             u.Status,
		EmployeeNo:         u.EmployeeNo,
		RegionID:           u.RegionID,
		Country:            u.Country,
		Language:           u.Language,
		MustChangePassword: u.MustChangePassword,
		DisabledAt:         u.DisabledAt,
		CreatedAt:          u.CreatedAt,
	}
}
