package handler

import (
	"context"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
)

// supplierSvc 窄接口：SupplierHandler 消费 SupplierService 的方法子集。
type supplierSvc interface {
	UpsertTag(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error)
	DeleteTag(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error)
	ListSuppliers(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error)
	GetSupplier(ctx context.Context, supplierID string) (*service.SupplierItem, error)
	Edit(ctx context.Context, supplierID string, req service.SupplierUpdateReq, operatorID string) (*service.SupplierItem, error)
	SetStatus(ctx context.Context, supplierID, status, operatorID string) error
	Review(ctx context.Context, supplierID, action, reason, operatorID string) error
}

// SupplierHandler 供应商标签 CRUD（U9）+ 供应商列表/详情/编辑/状态（U19）+
// 审核（U20）。全部挂 /api/v1/admin/ 前缀，RequireRole(admin, senior_admin)（AD54-56）。
type SupplierHandler struct {
	supplierSvc supplierSvc
}

// NewSupplierHandler 构造 SupplierHandler。
func NewSupplierHandler(supplierSvc supplierSvc) *SupplierHandler {
	return &SupplierHandler{supplierSvc: supplierSvc}
}

// tagUpsertReq 标签 upsert 入参：quality_standard 指针承载——0（NONE）是合法值，
// 非指针 required 会把 0 误判为缺失；范围 0-5 由 binding 拦截，6 值枚举口径与
// model.ValidQualityStandard / common.v1.QualityStandard 对齐（U9）。
type tagUpsertReq struct {
	Category        string `json:"category" binding:"required"`
	QualityStandard *int   `json:"quality_standard" binding:"required,min=0,max=5"`
}

// TagUpsert PUT /api/v1/admin/suppliers/:id/tags（U9，创建/更新同端点 upsert 语义，
// 成功 200 返回更新后全量 tags）。
func (h *SupplierHandler) TagUpsert(c *gin.Context) {
	var req tagUpsertReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid tag parameters"))
		return
	}
	tags, err := h.supplierSvc.UpsertTag(c.Request.Context(), c.Param("id"), req.Category, *req.QualityStandard, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"tags": tags})
}

// TagDelete DELETE /api/v1/admin/suppliers/:id/tags/:category（U9，按自然键删除，
// 成功 200 返回剩余全量 tags；category 不存在按幂等成功处理）。
func (h *SupplierHandler) TagDelete(c *gin.Context) {
	tags, err := h.supplierSvc.DeleteTag(c.Request.Context(), c.Param("id"), c.Param("category"), middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"tags": tags})
}

// supplierListQuery 供应商列表查询参数（§9.1 L989）：q（姓名/邮箱模糊）/
// status（含 pending_review 待审核）/ region_id / category（L1 材质 code，命中含
// 该标签者）/ page / page_size。
type supplierListQuery struct {
	middleware.PagingQuery
	Q        string `form:"q"`
	Status   string `form:"status" binding:"omitempty,oneof=pending_review active disabled"`
	RegionID int    `form:"region_id"`
	Category string `form:"category"`
}

// List GET /api/v1/admin/suppliers（U19 分页列表；status=pending_review 支撑
// AD56 待审核列表）。
func (h *SupplierHandler) List(c *gin.Context) {
	var req supplierListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination or filter parameters"))
		return
	}
	resp, err := h.supplierSvc.ListSuppliers(c.Request.Context(), store.SupplierQuery{
		Search:      req.Q,
		Status:      req.Status,
		RegionID:    req.RegionID,
		TagCategory: req.Category,
		Page:        req.Page,
		PageSize:    req.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// Detail GET /api/v1/admin/suppliers/:id（U19 详情，含能力标签；AD56 审核页数据源）。
func (h *SupplierHandler) Detail(c *gin.Context) {
	item, err := h.supplierSvc.GetSupplier(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// supplierEditReq 供应商编辑入参（U19 编辑可改字段白名单：name/country/
// region_id/language；email/role/password/cert_* 不可改；nil / 缺省 = 不变更）。
type supplierEditReq struct {
	Name     *string `json:"name"`
	Country  *string `json:"country"`
	RegionID *int    `json:"region_id"`
	Language *string `json:"language"`
}

// Edit PUT /api/v1/admin/suppliers/:id（U19 编辑）。成功 200、响应体 = 编辑后的
// 详情结构（与列表项同构）。
func (h *SupplierHandler) Edit(c *gin.Context) {
	var req supplierEditReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid supplier parameters"))
		return
	}
	item, err := h.supplierSvc.Edit(c.Request.Context(), c.Param("id"), service.SupplierUpdateReq{
		Name:     req.Name,
		Country:  req.Country,
		RegionID: req.RegionID,
		Language: req.Language,
	}, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// supplierSetStatusReq 状态端点入参（§9.1 L994：{status} 枚举 active/disabled
// 二值必填；作用域仅 active ↔ disabled，pending_review → 409 走审核端点）。
type supplierSetStatusReq struct {
	Status string `json:"status" binding:"required,oneof=active disabled"`
}

// SetStatus POST /api/v1/admin/suppliers/:id/status（U19 禁用/启用）。成功 204
// 无响应体（§九 通用约定 ⑦）。
func (h *SupplierHandler) SetStatus(c *gin.Context) {
	var req supplierSetStatusReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("status must be active or disabled"))
		return
	}
	if err := h.supplierSvc.SetStatus(c.Request.Context(), c.Param("id"), req.Status, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type reviewReq struct {
	Reason string `json:"reason"`
}

// Approve POST /api/v1/admin/suppliers/:id/approve（U20 审核通过：
// pending_review → active，同事务发布 #32 + supplier.changed）。
func (h *SupplierHandler) Approve(c *gin.Context) {
	if err := h.supplierSvc.Review(c.Request.Context(), c.Param("id"), "approve", "", middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Reject POST /api/v1/admin/suppliers/:id/reject（U20 审核拒绝：
// pending_review → disabled，reason 必填——审计附原因）。
func (h *SupplierHandler) Reject(c *gin.Context) {
	var req reviewReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid review parameters"))
		return
	}
	if req.Reason == "" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("a reason is required when rejecting"))
		return
	}
	if err := h.supplierSvc.Review(c.Request.Context(), c.Param("id"), "reject", req.Reason, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
