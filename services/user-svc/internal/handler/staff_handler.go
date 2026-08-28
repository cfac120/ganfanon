package handler

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/pkg/middleware"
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
	Q    string `form:"q"`
	Role string `form:"role" binding:"omitempty,oneof=sales order_tracker inspector admin senior_admin"`
}

// List GET /api/v1/admin/staff（U18 分页列表）。
func (h *StaffHandler) List(c *gin.Context) {
	var req staffListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("分页或筛选参数无效"))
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
	// min/max 在 binding 层拦截越界值（int8 截断绕过的第一道防线，service 层复查兜底）
	RegionID   int    `json:"region_id" binding:"required,min=1,max=9"`
	Country    string `json:"country" binding:"required"`
	Language   string `json:"language" binding:"required"`
	Role       string `json:"role" binding:"required,oneof=sales order_tracker inspector admin senior_admin"`
}

// Create POST /api/v1/admin/staff（U18）。成功 201。
func (h *StaffHandler) Create(c *gin.Context) {
	var req staffCreateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("员工参数无效"))
		return
	}
	if !model.ValidPassword(req.Password) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("密码强度不足：至少 8 位且含字母+数字"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("姓名必填且不超过 128 字符"))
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
	Role     string `json:"role" binding:"omitempty,oneof=sales order_tracker inspector admin senior_admin"`
}

// Update PUT /api/v1/admin/staff/:id（U18 编辑，含角色变更）。成功 204。
func (h *StaffHandler) Update(c *gin.Context) {
	var req staffUpdateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("编辑参数无效"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("姓名必填且不超过 128 字符"))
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
		respondError(c, apperr.ErrInvalidParam.WithMessage("action 仅支持 disable|enable"))
		return
	}
	if err := h.staffSvc.SetStatus(c.Request.Context(), c.Param("id"), action, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
