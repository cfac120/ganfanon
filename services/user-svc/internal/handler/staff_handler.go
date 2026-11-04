package handler

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
)

// staffSvc 窄接口：StaffHandler 消费 StaffService 的方法子集。
type staffSvc interface {
	ListStaff(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error)
	GetStaff(ctx context.Context, userID string) (*service.StaffItem, error)
	ListEmployeeOptions(ctx context.Context, role string) ([]service.EmployeeOptionItem, error)
	Create(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error)
	Update(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) (*service.StaffItem, error)
	SetStatus(ctx context.Context, userID, status, operatorID string) (*service.StaffItem, error)
	ResetPassword(ctx context.Context, userID, operatorID string) error
}

// StaffHandler 员工列表/详情/创建/编辑（含角色变更，AD65）/禁用启用/重置口令/
// 只读选项端点（U18 / U18b，RequireRole(senior_admin)；options 为 A / SA）。
type StaffHandler struct {
	staffSvc staffSvc
}

// NewStaffHandler 构造 StaffHandler。
func NewStaffHandler(staffSvc staffSvc) *StaffHandler {
	return &StaffHandler{staffSvc: staffSvc}
}

// staffListQuery 员工列表查询参数（§9.1 L982）：q（姓名/邮箱/工号模糊）/ role
// （4 个内部角色）/ status / page / page_size。
type staffListQuery struct {
	middleware.PagingQuery
	Q string `form:"q"`
	// oneof 在此**保留**（与下面两处写入门禁不同）：role 过滤值直接透传
	// store.StaffQuery，服务层无 staffRoles 复查（staff.go 只管创建与角色变更），
	// 删掉此 tag 会把非法过滤值从 400 变成静默空列表 + 未校验值下探到 store 层。
	// 代价：字面量须与 pkg/jwtx 角色常量同步——pkg/jwtx/roles.go 要求「各服务不得散落
	// 硬编码角色字符串」，gin tag 无法引用常量，此处是 unavoidable 的折中。
	Role   string `form:"role" binding:"omitempty,oneof=sales inspector admin senior_admin"`
	Status string `form:"status" binding:"omitempty,oneof=active disabled"`
}

// List GET /api/v1/admin/employees（U18 分页列表）。
func (h *StaffHandler) List(c *gin.Context) {
	var req staffListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination or filter parameters"))
		return
	}
	resp, err := h.staffSvc.ListStaff(c.Request.Context(), store.StaffQuery{
		Search:   req.Q,
		Role:     req.Role,
		Status:   req.Status,
		Page:     req.Page,
		PageSize: req.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// staffCreateReq 员工创建入参（U18 请求体字段权威源：{email, name, employee_no,
// role, language, region_id, country, password}——除 language/region_id/country 外
// 均必填，三列 NOT NULL 无默认值、值域经服务层常量校验）。
type staffCreateReq struct {
	Email      string `json:"email" binding:"required,email"`
	Password   string `json:"password" binding:"required"`
	Name       string `json:"name" binding:"required"`
	EmployeeNo string `json:"employee_no" binding:"required"`
	// 只做 required（存在性）校验，**不在 binding 层写 min/max 值域**：区域值域的唯一
	// 判据是 pkg/locale.ValidRegionIDInt（服务层 staff.go 已复查），此处再抄一份
	// `min=1,max=9` 只会形成无同步机制的第一事实源——locale 区域表一旦调整，
	// binding 层会静默放行越界值。
	RegionID int    `json:"region_id" binding:"required"`
	Country  string `json:"country" binding:"required"`
	Language string `json:"language" binding:"required"`
	// oneof 在此**有意与 service 层重复**：这是入参边界的提权防线——handler 必须把
	// customer/supplier 在**递给 service 之前**就拒掉。gin tag 无法引用 pkg/jwtx
	// 常量，字面量须与角色常量人工同步；漂移方向为 fail-closed（改名后此处会拒掉
	// 新值），故接受该重复，不收敛到服务层。
	Role string `json:"role" binding:"required,oneof=sales inspector admin senior_admin"`
}

// Create POST /api/v1/admin/employees（U18）。成功 200、响应体 = 详情结构且
// must_change_password 必为 1（AD1 强制改密跳转依赖此字段随创建响应返回）。
func (h *StaffHandler) Create(c *gin.Context) {
	var req staffCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid staff parameters"))
		return
	}
	if !model.ValidPassword(req.Password) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("password too weak: 10-128 characters containing letters and digits"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required and must not exceed 128 characters"))
		return
	}
	item, err := h.staffSvc.Create(c.Request.Context(), service.StaffCreateReq{
		Email:      req.Email,
		Password:   req.Password,
		Name:       name,
		EmployeeNo: req.EmployeeNo,
		RegionID:   req.RegionID,
		Country:    req.Country,
		Language:   req.Language,
		Role:       req.Role,
	}, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// optionsQuery 员工选项查询参数：role 必填，仅 inspector（§9.1 L985）。
type optionsQuery struct {
	Role string `form:"role" binding:"required,oneof=inspector"`
}

// Options GET /api/v1/admin/employees/options（U18 / OR15 / AD73：指派驻场监造
// 的下拉数据源；A / SA——员工全量列表为 SA 独占，缺此端点则 admin 视角的指派
// 表单无数据可填）。返回 minimal {user_id, name, employee_no}[]、按 name 升序。
func (h *StaffHandler) Options(c *gin.Context) {
	var req optionsQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("role is required and must be inspector"))
		return
	}
	items, err := h.staffSvc.ListEmployeeOptions(c.Request.Context(), req.Role)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

// Get GET /api/v1/admin/employees/:id（U18 详情）。
func (h *StaffHandler) Get(c *gin.Context) {
	item, err := h.staffSvc.GetStaff(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// staffUpdateReq 员工编辑入参（U18 编辑可改字段：name/language/role/region_id/
// country；nil / 缺省 = 不变更——角色与 region_id 变更先 RevokeAll（service 层），
// name 变更同事务发布 UserNameChanged）。
type staffUpdateReq struct {
	Name     *string `json:"name"`
	Language *string `json:"language"`
	Role     string  `json:"role" binding:"omitempty,oneof=sales inspector admin senior_admin"`
	RegionID *int    `json:"region_id"`
	Country  *string `json:"country"`
}

// Update PUT /api/v1/admin/employees/:id（U18 编辑，含角色变更）。成功 200、
// 响应体 = 变更后的详情结构。
func (h *StaffHandler) Update(c *gin.Context) {
	var req staffUpdateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid edit parameters"))
		return
	}
	item, err := h.staffSvc.Update(c.Request.Context(), c.Param("id"), service.StaffUpdateReq{
		Name:     req.Name,
		Language: req.Language,
		Role:     req.Role,
		RegionID: req.RegionID,
		Country:  req.Country,
	}, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// setStatusReq 状态端点入参（§9.1 L987：{status} 枚举 active/disabled 二值必填，
// 另 pending_review 不由本端点设置）。
type setStatusReq struct {
	Status string `json:"status" binding:"required,oneof=active disabled"`
}

// SetStatus POST /api/v1/admin/employees/:id/status（U18 禁用/启用）。成功 200、
// 响应 = 详情结构（含 disabled_at：禁用写入、启用置 NULL）。
func (h *StaffHandler) SetStatus(c *gin.Context) {
	var req setStatusReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("status must be active or disabled"))
		return
	}
	item, err := h.staffSvc.SetStatus(c.Request.Context(), c.Param("id"), req.Status, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// ResetPassword POST /api/v1/admin/employees/:id/reset-password（U18b：生成
// 一次性口令 + 邮件直发 + 置 must_change_password=1 + RevokeAll）。
// 成功 204、无响应体（不返回口令明文，§九 通用约定 ⑦）。
func (h *StaffHandler) ResetPassword(c *gin.Context) {
	if err := h.staffSvc.ResetPassword(c.Request.Context(), c.Param("id"), middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
