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
	Create(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error)
	Update(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error
	SetStatus(ctx context.Context, userID, action, operatorID string) error
}

// StaffHandler 员工列表/详情/创建/编辑（含角色变更，AD65）/禁用启用（U18，
// RequireRole(senior_admin)，AD63）。
type StaffHandler struct {
	staffSvc staffSvc
}

// NewStaffHandler 构造 StaffHandler。
func NewStaffHandler(staffSvc staffSvc) *StaffHandler {
	return &StaffHandler{staffSvc: staffSvc}
}

// staffListQuery 员工列表查询参数：共享分页 + q 邮箱/姓名模糊搜索 + role 精确过滤（仅 5 员工角色）。
type staffListQuery struct {
	middleware.PagingQuery
	Q string `form:"q"`
	// oneof 在此**保留**（与下面两处写入门禁不同）：role 过滤值直接透传
	// store.StaffQuery，服务层无staffRoles 复查（staff.go:161/251 只管创建与角色变更），
	// 删掉此tag 会把非法过滤值从 400 变成静默空列表 + 未校验值下探到store 层。
	// 代价：字面量须与 pkg/jwtx 角色常量同步——pkg/jwtx/roles.go 要求「各服务不得散落
	// 硬编码角色字符串」，gin tag 无法引用常量，此处是 unavoidable 的折中。
	Role string `form:"role" binding:"omitempty,oneof=sales inspector admin senior_admin"`
}

// List GET /api/v1/admin/staff（U18 分页列表）。
func (h *StaffHandler) List(c *gin.Context) {
	var req staffListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination or filter parameters"))
		return
	}
	resp, err := h.staffSvc.ListStaff(c.Request.Context(), store.StaffQuery{
		Search:   req.Q,
		Role:     req.Role,
		Page:     req.Page,
		PageSize: req.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// staffCreateReq 员工创建入参：角色限定 5 内部角色（禁止 customer/supplier——
// 公开注册/供应商注册专属，创建内部员工不得走公开角色）。
type staffCreateReq struct {
	Email      string `json:"email" binding:"required,email"`
	Password   string `json:"password" binding:"required"`
	Name       string `json:"name" binding:"required"`
	EmployeeNo string `json:"employee_no" binding:"required"`
	// 只做 required（存在性）校验，**不在 binding 层写 min/max 值域**：区域值域的唯一
	// 判据是 pkg/locale.ValidRegionIDInt（服务层 staff.go 已复查），此处再抄一份
	// `min=1,max=9` 只会形成无同步机制的第二事实源——locale 区域表一旦调整，
	// binding 层会静默放行越界值。
	RegionID int    `json:"region_id" binding:"required"`
	Country  string `json:"country" binding:"required"`
	Language string `json:"language" binding:"required"`
	// oneof 在此**有意与 service 层重复**：这是入参边界的提权防线——handler 必须把
	// customer/supplier 在**递给 service 之前**就拒掉（TestStaffHandler_Create_InvalidRole
	// 断言 `called == false`），service/staff.go:161 的 validStaffRole 只是第二道。
	// gin tag 无法引用 pkg/jwtx 常量，字面量须与角色常量人工同步；漂移方向为 fail-closed
	// （改名后此处会拒掉新值），故接受该重复，不收敛到服务层。
	Role string `json:"role" binding:"required,oneof=sales inspector admin senior_admin"`
}

// Create POST /api/v1/admin/staff（U18）。成功 201。
func (h *StaffHandler) Create(c *gin.Context) {
	var req staffCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid staff parameters"))
		return
	}
	if !model.ValidPassword(req.Password) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("password too weak: at least 8 characters containing letters and digits"))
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
	c.JSON(http.StatusCreated, item)
}

// Get GET /api/v1/admin/staff/:id（U18 详情）。
func (h *StaffHandler) Get(c *gin.Context) {
	item, err := h.staffSvc.GetStaff(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// staffUpdateReq 员工编辑入参：name/language 必填整体更新；role 非空表示角色变更
// （AD65 角色分配经编辑端点承载，无独立 role 端点）。
type staffUpdateReq struct {
	Name     string `json:"name" binding:"required"`
	Language string `json:"language" binding:"required"`
	// 同 staffCreateReq：oneof 是入参边界的角色白名单防线（拒 customer/supplier），
	// 有意与 service/staff.go:251 的 validStaffRole 重复；字面量须与 pkg/jwtx 角色常量同步。
	Role string `json:"role" binding:"omitempty,oneof=sales inspector admin senior_admin"`
}

// Update PUT /api/v1/admin/staff/:id（U18 编辑，含角色变更）。成功 204。
func (h *StaffHandler) Update(c *gin.Context) {
	var req staffUpdateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid edit parameters"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required and must not exceed 128 characters"))
		return
	}
	if err := h.staffSvc.Update(c.Request.Context(), c.Param("id"), service.StaffUpdateReq{
		Name:     name,
		Language: req.Language,
		Role:     req.Role,
	}, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// SetStatus POST /api/v1/admin/staff/:id/disable|enable（U18 禁用/启用）。成功 204。
func (h *StaffHandler) SetStatus(c *gin.Context) {
	action := c.Param("action")
	if action != "disable" && action != "enable" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("action must be one of: disable, enable"))
		return
	}
	if err := h.staffSvc.SetStatus(c.Request.Context(), c.Param("id"), action, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
