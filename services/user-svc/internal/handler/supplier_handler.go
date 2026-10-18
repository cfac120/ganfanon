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
	ListTags(ctx context.Context, supplierID string) ([]model.SupplierTag, error)
	UpsertTag(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error)
	DeleteTag(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error)
	ListSuppliers(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error)
	GetSupplier(ctx context.Context, supplierID string) (*service.SupplierItem, error)
	Review(ctx context.Context, supplierID, action, reason, operatorID string) error
}

// SupplierHandler 供应商标签 CRUD（U9）+ 供应商列表/详情（U19）+ 审核（U20）。
// 全部挂 /api/v1/admin/ 前缀，RequireRole(admin, senior_admin)（AD54-56）。
type SupplierHandler struct {
	supplierSvc supplierSvc
}

// NewSupplierHandler 构造 SupplierHandler。
func NewSupplierHandler(supplierSvc supplierSvc) *SupplierHandler {
	return &SupplierHandler{supplierSvc: supplierSvc}
}

// TagList GET /api/v1/admin/suppliers/:id/tags（U9，按自然键 category 定位，tagID 仅展示）。
func (h *SupplierHandler) TagList(c *gin.Context) {
	tags, err := h.supplierSvc.ListTags(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, tags)
}

// tagUpsertReq 标签 upsert 入参：quality_standard 指针承载——0（NONE）是合法值，
// 非指针 required 会把 0 误判为缺失；范围 0-5 由 binding 拦截，6 值枚举口径与
// model.ValidQualityStandard / sourcing-svc 对齐（U9）。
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
	c.JSON(http.StatusOK, tags)
}

// TagDelete DELETE /api/v1/admin/suppliers/:id/tags/:category（U9，按自然键删除，
// 成功 200 返回剩余全量 tags）。
func (h *SupplierHandler) TagDelete(c *gin.Context) {
	tags, err := h.supplierSvc.DeleteTag(c.Request.Context(), c.Param("id"), c.Param("category"), middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, tags)
}

// supplierListQuery 供应商列表查询参数：共享分页 + q 模糊搜索 + 状态/标签筛选。
type supplierListQuery struct {
	middleware.PagingQuery
	Q      string `form:"q"`
	Tag    string `form:"tag"`
	Status string `form:"status" binding:"omitempty,oneof=pending_review active disabled"`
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
		TagCategory: req.Tag,
		Page:        req.Page,
		PageSize:    req.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// Detail GET /api/v1/admin/suppliers/:id（U19 详情，含能力标签）。
func (h *SupplierHandler) Detail(c *gin.Context) {
	item, err := h.supplierSvc.GetSupplier(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

type reviewReq struct {
	Reason string `json:"reason"`
}

// Review POST /api/v1/admin/suppliers/:id/approve|reject（U20 审核，AD56：
// reject 必填 reason——审计附原因；非 pending_review 由 service 层 409）。
func (h *SupplierHandler) Review(c *gin.Context) {
	action := c.Param("action")
	if action != "approve" && action != "reject" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("action must be one of: approve, reject"))
		return
	}
	var req reviewReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid review parameters"))
		return
	}
	if action == "reject" && req.Reason == "" {
		respondError(c, apperr.ErrInvalidParam.WithMessage("a reason is required when rejecting"))
		return
	}
	if err := h.supplierSvc.Review(c.Request.Context(), c.Param("id"), action, req.Reason, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
