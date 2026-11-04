package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
)

// listAvailable GET /api/v1/coupons/available（C；§9.2 谓词全量不分页）。
func listAvailable(c *gin.Context, svc CouponService) {
	items, err := svc.ListAvailable(c.Request.Context(), middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

// templateReq POST/PUT /admin/coupon-templates 请求体（PR12 全字段，无 id/created_at）。
// `schedule_type` / `trigger_type` / `target_scope` / `enabled` 不下 `required`：§9.2「请求体 = PR12
// 全部字段」指**字段集**而非逐字段必填，省略即取 PR12 / PR1 登记的缺省
// （none / none / all_customer / 1），由 service 层 withCreateDefaults / withUpdateDefaults 补齐。
type templateReq struct {
	Name          string    `json:"name" binding:"required"`
	DiscountRate  string    `json:"discount_rate" binding:"required"`
	CategoryScope []string  `json:"category_scope"`
	Pattern       *string   `json:"pattern"`
	MinOrderQty   *uint32   `json:"min_order_qty"`
	CustomerScope []string  `json:"customer_scope"`
	RegionScope   []int8    `json:"region_scope"`
	ValidFrom     time.Time `json:"valid_from" binding:"required"`
	ValidTo       time.Time `json:"valid_to" binding:"required"`
	Quota         *uint32   `json:"quota"`
	ScheduleType  string    `json:"schedule_type"`
	ScheduleAt    *string   `json:"schedule_at"`
	TriggerType   string    `json:"trigger_type"`
	TargetScope   string    `json:"target_scope"`
	Enabled       *bool     `json:"enabled"`
}

func (r *templateReq) toService() coupon.TemplateCreateReq {
	return coupon.TemplateCreateReq{
		Name: r.Name, DiscountRate: r.DiscountRate, CategoryScope: r.CategoryScope,
		Pattern: r.Pattern, MinOrderQty: r.MinOrderQty, CustomerScope: r.CustomerScope,
		RegionScope: r.RegionScope, ValidFrom: r.ValidFrom, ValidTo: r.ValidTo,
		Quota: r.Quota, ScheduleType: r.ScheduleType, ScheduleAt: r.ScheduleAt,
		TriggerType: r.TriggerType, TargetScope: r.TargetScope, Enabled: r.Enabled,
	}
}

// listTemplates GET /admin/coupon-templates（A/SA 全量含软删）与 /sales/coupon-templates（S 仅 enabled）。
func listTemplates(c *gin.Context, svc CouponService, onlyEnabled bool) {
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.ListTemplates(c.Request.Context(), onlyEnabled, q.Page, q.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// couponAuditCtx 把 JWT 身份注入券域审计上下文（L26 / GC46：PR12 券模板维护为 GC8 敏感操作，
// `user_id` 不得留空）。发券 / 重放类端点已以 operatorID 显式入参传递，不经本 helper。
func couponAuditCtx(c *gin.Context) context.Context {
	return coupon.WithAuditUser(c.Request.Context(), middleware.CtxUserID(c))
}

// createTemplate POST /api/v1/admin/coupon-templates（PR12；成功 200、响应完整模板）。
func createTemplate(c *gin.Context, svc CouponService) {
	var req templateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.CreateTemplate(couponAuditCtx(c), req.toService())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// updateTemplate PUT /api/v1/admin/coupon-templates/{id}（含 enabled 软删恢复）。
func updateTemplate(c *gin.Context, svc CouponService) {
	var req templateReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.UpdateTemplate(couponAuditCtx(c), c.Param("id"), req.toService())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// deleteTemplate DELETE /api/v1/admin/coupon-templates/{id}（软删；§九 ⑦：204 无响应体）。
func deleteTemplate(c *gin.Context, svc CouponService) {
	if err := svc.DeleteTemplate(couponAuditCtx(c), c.Param("id")); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// issueCoupons POST /api/v1/admin/coupons/issue（PR14 ③；SV104 清单校验）。
func issueCoupons(c *gin.Context, svc CouponService) {
	var req struct {
		TemplateID  string   `json:"template_id" binding:"required"`
		CustomerIDs []string `json:"customer_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.IssueCoupons(c.Request.Context(), middleware.CtxUserID(c), coupon.IssueReq{
		TemplateID: req.TemplateID, CustomerIDs: req.CustomerIDs,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// issueCouponForSales POST /api/v1/sales/coupons/issue（PR15 单发；归属校验在 service）。
func issueCouponForSales(c *gin.Context, svc CouponService) {
	var req struct {
		TemplateID string `json:"template_id" binding:"required"`
		CustomerID string `json:"customer_id" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.IssueCouponForSales(c.Request.Context(), middleware.CtxUserID(c), coupon.SalesIssueReq{
		TemplateID: req.TemplateID, CustomerID: req.CustomerID,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// couponStats GET /api/v1/admin/coupons/stats（§9.2 查询参数：template_id/issued_from/issued_to）。
func couponStats(c *gin.Context, svc CouponService) {
	var q struct {
		middleware.PagingQuery
		TemplateID string     `form:"template_id"`
		IssuedFrom *time.Time `form:"issued_from" time_format:"2006-01-02T15:04:05Z07:00"`
		IssuedTo   *time.Time `form:"issued_to" time_format:"2006-01-02T15:04:05Z07:00"`
	}
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.CouponStats(c.Request.Context(), coupon.StatsQuery{
		TemplateID: q.TemplateID, IssuedFrom: q.IssuedFrom, IssuedTo: q.IssuedTo,
		Page: q.Page, PageSize: q.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// listUsages GET /api/v1/admin/coupons/usages（核销记录分页）。
func listUsages(c *gin.Context, svc CouponService) {
	var q middleware.PagingQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.ListUsages(c.Request.Context(), q.Page, q.PageSize)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
