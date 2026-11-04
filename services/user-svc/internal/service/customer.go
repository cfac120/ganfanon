package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// auditActionUserNameChanged 本人/员工改名审计 action（L18 user-svc 组，
// 2026-10-23 裁决登记；customer 与 staff 两路径共用）。
const auditActionUserNameChanged = "user_name_changed"

// maxNameLen 委托 model.MaxNameLen（单一事实源，U16/U18 服务端兜底，GC6）。
const maxNameLen = model.MaxNameLen

// CustomerService 编排客户管理（U16 列表/详情/本人改名 + U17 销售换绑 + U23 当前用户信息）。
// 数据范围：销售仅见本人名下客户（U16 修订口径）；换绑仅 admin/senior_admin
// （U17）；GC8 路由层角色门禁之外的业务级权限判断内聚于此。
type CustomerService struct {
	store  store.Store
	withTx TxFunc
}

func NewCustomerService(store store.Store, withTx TxFunc) *CustomerService {
	return &CustomerService{store: store, withTx: withTx}
}

// CustomerItem 客户列表/详情项（§9.1 L979/L980 响应字段权威清单：
// {user_id, email, name, region_id, country, language, status, sales_id,
// sales_bound_at, created_at}——仅基础信息，不含订单统计）。
type CustomerItem struct {
	UserID       string     `json:"user_id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	RegionID     int16      `json:"region_id"`
	Country      string     `json:"country"`
	Language     string     `json:"language"`
	Status       string     `json:"status"`
	SalesID      *string    `json:"sales_id"`
	SalesBoundAt *time.Time `json:"sales_bound_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

// CustomerListResponse 客户分页列表响应（GC23）。
type CustomerListResponse struct {
	Items    []CustomerItem `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

// ListCustomers 分页查询客户（U16：邮箱/姓名模糊搜索，LIKE 通配符转义在
// store 层完成；GC23 服务端分页；status/region_id/sales_id 筛选，sales_id=unassigned
// 返回待分配清单，U8 / AD51）。
// 数据范围：operatorRole=sales 时强制 q.SalesID=operatorID——销售仅见本人
// 名下客户；但 sales_id=unassigned 不受该归属限制（其本就无归属销售，§9.1 L979）。
func (s *CustomerService) ListCustomers(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*CustomerListResponse, error) {
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	q.Page, q.PageSize = page, pageSize
	if operatorRole == jwtx.RoleSales && !q.SalesIDUnassigned {
		q.SalesID = operatorID
	}

	users, total, err := s.store.ListCustomers(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("customer: list customers: %w", err)
	}

	items := make([]CustomerItem, 0, len(users))
	for _, u := range users {
		items = append(items, customerItemFromUser(u))
	}
	return &CustomerListResponse{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// GetCustomer 查客户详情（U16：仅基础信息，不含订单统计）。
// 不存在或非客户角色 → 404；operatorRole=sales 且非本人名下客户 → 403
// （U16 数据范围：销售仅见本人名下客户）。
func (s *CustomerService) GetCustomer(ctx context.Context, customerID, operatorID, operatorRole string) (*CustomerItem, error) {
	u, err := s.store.GetUserByID(ctx, customerID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("customer does not exist")
		}
		return nil, fmt.Errorf("customer: get customer: %w", err)
	}
	if u.Role != jwtx.RoleCustomer {
		return nil, apperr.ErrNotFound.WithMessage("customer does not exist")
	}
	if operatorRole == jwtx.RoleSales && (u.SalesID == nil || *u.SalesID != operatorID) {
		return nil, apperr.ErrForbidden.WithMessage("not allowed to view this customer")
	}
	item := customerItemFromUser(u)
	return &item, nil
}

// BindSales 为客户换绑销售（U17，旧值简单覆盖；成功 200 由 handler 承载）：
//   - 换绑仅 admin/senior_admin——销售是被分配者不是分配决策者，含本人名下
//     客户一律拒绝（不做资源归属判断，requirements.md U17）；
//   - 客户校验：customerID 必须存在且 role=customer，否则 404（与 GetCustomer
//     同口径）——防止 sales_id 写到非客户行污染路由数据，或手误 ID 静默假成功；
//   - 目标合法性：role=sales AND status=active，否则 400（与 U3 注册显式
//     绑定同口径，防止客户绑到禁用员工/非销售账号破坏 N3/N5 聊天路由与
//     U8 负载统计）；
//   - 绑定/换绑成功同事务写 users.sales_bound_at = NOW()（U17 / U8 业绩因子口径）。
//
// 审计：action=sales_assign，resource=user:{customerID}，附 sales_id/
// operator_id 字段（U11 / L18）。
func (s *CustomerService) BindSales(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*CustomerItem, error) {
	l := logger.LFromContext(ctx)

	if operatorRole != jwtx.RoleAdmin && operatorRole != jwtx.RoleSeniorAdmin {
		return nil, apperr.ErrForbidden.WithMessage("only administrators can change a customer's sales representative")
	}

	// 目标客户必须存在且为客户角色（与 GetCustomer 同口径）：
	// UpdateSalesID 为无条件覆盖，缺此校验会把 sales_id 写到非客户行或静默假成功。
	customer, err := s.store.GetUserByID(ctx, customerID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("customer does not exist")
		}
		return nil, fmt.Errorf("customer: bind sales: get customer: %w", err)
	}
	if customer.Role != jwtx.RoleCustomer {
		return nil, apperr.ErrNotFound.WithMessage("customer does not exist")
	}

	target, err := s.store.GetUserByID(ctx, salesID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrInvalidParam.WithMessage("target sales representative does not exist")
		}
		return nil, fmt.Errorf("customer: bind sales: get target: %w", err)
	}
	if target.Role != jwtx.RoleSales || target.Status != model.UserStatusActive {
		return nil, apperr.ErrInvalidParam.WithMessage("target user is not a valid sales representative")
	}

	// 覆盖语义的同值重放：不刷新 sales_bound_at、不写库、不写审计。
	if customer.SalesID != nil && *customer.SalesID == salesID {
		item := customerItemFromUser(customer)
		return &item, nil
	}

	now := time.Now()
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		updated, err := s.store.UpdateSalesID(ctx, tx, customerID, salesID, now)
		if err != nil {
			return err
		}
		if !updated {
			return errSalesBindingConflict
		}
		return nil
	}); err != nil {
		if errors.Is(err, errSalesBindingConflict) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("sales representative or customer changed concurrently, please retry")
		}
		l.Error("customer: bind sales failed",
			zap.String("customer_id", customerID), zap.String("sales_id", salesID), zap.Error(err))
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to change sales assignment, please try again later")
	}

	logger.AuditWithFields(l, operatorID, auditActionSalesAssigned, "user:"+customerID, "success",
		zap.String("sales_id", salesID), zap.String("operator_id", operatorID))
	customer.SalesID = &salesID
	customer.SalesBoundAt = &now
	item := customerItemFromUser(customer)
	return &item, nil
}

var errSalesBindingConflict = errors.New("service: sales binding changed concurrently")

// UpdateUserName 本人改名（U16 PUT /users/me/name）：存在性校验 → trim 后
// 非空/≤128 校验（GC6 服务端兜底）→ 事务内 UpdateUserNameTx + 同事务写
// UserNameChanged outbox 事件（U12 配套；事件为审计账——订单冗余名称列为
// 下单时一次性快照，不随事件回写）。返回新姓名。
//
// 未命中返哨兵 model.ErrUserNotFound（handler 映射 404）；仅本人端点的权限
// 门禁在 handler 层（路径无 :id，user_id 即操作者）。
func (s *CustomerService) UpdateUserName(ctx context.Context, userID, newName string) (string, error) {
	l := logger.LFromContext(ctx)

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return "", model.ErrUserNotFound
		}
		return "", fmt.Errorf("customer: update name: get user: %w", err)
	}

	newName = strings.TrimSpace(newName)
	if newName == "" || utf8.RuneCountInString(newName) > maxNameLen {
		return "", apperr.ErrInvalidParam.WithMessage("name must not be empty and must not exceed 128 characters")
	}

	// 新旧同名（仅 trim 差异）幂等返回：不落库不发事件，与员工编辑口径一致
	if u.Name == newName {
		return newName, nil
	}

	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if err := s.store.UpdateUserNameTx(ctx, tx, userID, newName, time.Now()); err != nil {
			return err
		}
		return appendUserNameChanged(ctx, tx, userID, newName)
	}); err != nil {
		l.Error("customer: update name failed", zap.String("user_id", userID), zap.Error(err))
		return "", apperr.ErrServiceUnavailable.WithMessage("failed to change name, please try again later")
	}

	logger.Audit(l, userID, auditActionUserNameChanged, "user:"+userID, "success")
	return newName, nil
}

// MeResponse GET /api/v1/users/me 响应（U23 权威字段清单，16 字段）。
// 不返回口令哈希与任何 token；sales_id / cert_* 可空列以 JSON null 表达。
type MeResponse struct {
	UserID             string     `json:"user_id"`
	Email              string     `json:"email"`
	Name               string     `json:"name"`
	Role               string     `json:"role"`
	Language           string     `json:"language"`
	Country            string     `json:"country"`
	RegionID           int16      `json:"region_id"`
	RegionName         string     `json:"region_name"`
	Status             string     `json:"status"`
	MustChangePassword bool       `json:"must_change_password"`
	SalesID            *string    `json:"sales_id"`
	CertID             *string    `json:"cert_id"`
	CertStatus         *string    `json:"cert_status"`
	CertIssuedAt       *time.Time `json:"cert_issued_at"`
	CreatedAt          time.Time  `json:"created_at"`
}

// GetMe 当前用户信息（U23：登录态全 6 角色，仅返回本人）。
// region_name 由 pkg/locale 映射（LO1 唯一权威源，DB 不存区域表）；
// 脏 region_id 记 WARN 并返回空串不报错（U23 口径）。
func (s *CustomerService) GetMe(ctx context.Context, userID string) (*MeResponse, error) {
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("user does not exist")
		}
		return nil, fmt.Errorf("customer: get me: %w", err)
	}
	regionName := ""
	if !model.ValidRegionIDInt(int(u.RegionID)) {
		logger.LFromContext(ctx).Warn("users/me: unknown region id",
			zap.String("user_id", u.ID), zap.Int16("region_id", u.RegionID))
	} else if name, rerr := model.RegionName(int8(u.RegionID)); rerr != nil {
		logger.LFromContext(ctx).Warn("users/me: unknown region id",
			zap.String("user_id", u.ID), zap.Int16("region_id", u.RegionID))
	} else {
		regionName = name
	}
	return &MeResponse{
		UserID:             u.ID,
		Email:              u.Email,
		Name:               u.Name,
		Role:               u.Role,
		Language:           u.Language,
		Country:            u.Country,
		RegionID:           u.RegionID,
		RegionName:         regionName,
		Status:             u.Status,
		MustChangePassword: u.MustChangePassword,
		SalesID:            u.SalesID,
		CertID:             u.CertID,
		CertStatus:         u.CertStatus,
		CertIssuedAt:       u.CertIssuedAt,
		CreatedAt:          u.CreatedAt,
	}, nil
}

// customerItemFromUser 映射 model.User 为客户列表/详情项。
func customerItemFromUser(u *model.User) CustomerItem {
	return CustomerItem{
		UserID:       u.ID,
		Email:        u.Email,
		Name:         u.Name,
		RegionID:     u.RegionID,
		Country:      u.Country,
		Language:     u.Language,
		Status:       u.Status,
		SalesID:      u.SalesID,
		SalesBoundAt: u.SalesBoundAt,
		CreatedAt:    u.CreatedAt,
	}
}
