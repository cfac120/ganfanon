package handler

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/gin-gonic/gin"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// listProductsQuery 是 GET /products 查询绑定（PR8 限长 100 唯一登记处；quality_standard
// 用 *uint8 presence 承载——nil=未传→SGS(1)、显式 0=NONE，与 PR9 gRPC 同构）。
type listProductsQuery struct {
	middleware.PagingQuery
	Keyword         string `form:"keyword" binding:"omitempty,max=100"`
	Category        string `form:"category"`
	QualityStandard *uint8 `form:"quality_standard" binding:"omitempty,lte=5"`
	Sort            string `form:"sort" binding:"omitempty,oneof=newest"`
	Limit           int    `form:"limit"`
}

// validListLimit 实现 PR22：page/page_size 任一显式出现时忽略 limit，否则独立 limit 上限 20。
func validListLimit(c *gin.Context, q *listProductsQuery) bool {
	query := c.Request.URL.Query()
	_, hasPage := query["page"]
	_, hasPageSize := query["page_size"]
	if hasPage || hasPageSize {
		q.Limit = 0
		return true
	}
	return q.Limit <= 20
}

// listProducts GET /api/v1/products（PR8 / PR22：keyword 可选缺省、category L1 白名单）。
func listProducts(c *gin.Context, svc ProductService) {
	var q listProductsQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	if !validListLimit(c, &q) {
		respondError(c, errInvalidParam(nil))
		return
	}
	region := int8(middleware.CtxRegionID(c))
	resp, err := svc.ListProducts(c.Request.Context(), product.ListProductsQuery{
		Keyword:         q.Keyword,
		CategoryCode:    q.Category,
		Page:            q.Page,
		PageSize:        q.PageSize,
		Sort:            q.Sort,
		Limit:           q.Limit,
		QualityStandard: u8toU32Ptr(q.QualityStandard),
		RegionID:        region,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// getProductDetail GET /api/v1/products/{id}（PR4 / SV102：customer 登录态回带可用券计数）。
func getProductDetail(c *gin.Context, svc ProductService) {
	var q struct {
		QualityStandard *uint8 `form:"quality_standard" binding:"omitempty,lte=5"`
	}
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	region := int8(middleware.CtxRegionID(c))
	quality := service.QualitySGS
	if q.QualityStandard != nil {
		quality = uint32(*q.QualityStandard)
	}
	customerID := ""
	if middleware.CtxUserRole(c) == jwtx.RoleCustomer {
		customerID = middleware.CtxUserID(c)
	}
	resp, err := svc.GetProductDetail(c.Request.Context(), region, quality, c.Param("id"), customerID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// listCategories GET /api/v1/categories（PR3 登录态语言取数）。
func listCategories(c *gin.Context, svc ProductService) {
	userID := middleware.CtxUserID(c)
	items, err := svc.ListCategories(c.Request.Context(), userID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

// listPromotions GET /api/v1/promotions（PR22 纯公开）。
func listPromotions(c *gin.Context, svc ProductService) {
	items, err := svc.ListPromotions(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"items": items})
}

// listAdminProducts GET /api/v1/admin/products（全状态，PR9）。
func listAdminProducts(c *gin.Context, svc ProductService) {
	var q listProductsQuery
	if err := c.ShouldBindQuery(&q); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	if !validListLimit(c, &q) {
		respondError(c, errInvalidParam(nil))
		return
	}
	resp, err := svc.ListAdminProducts(c.Request.Context(), product.ListProductsQuery{
		Keyword: q.Keyword, CategoryCode: q.Category, Page: q.Page, PageSize: q.PageSize, Sort: q.Sort, Limit: q.Limit,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// getAdminProduct GET /api/v1/admin/products/{id}（管理端详情，含 SKU 行）。
func getAdminProduct(c *gin.Context, svc ProductService) {
	resp, err := svc.GetAdminProduct(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// createProductReq POST /admin/products 请求体（PR2：skus[] 至少 1 行）。
type createProductReq struct {
	Name        string          `json:"name" binding:"required"`
	Description *string         `json:"description"`
	Category    string          `json:"category" binding:"required"`
	Pattern     string          `json:"pattern" binding:"required"`
	Featured    bool            `json:"featured"`
	Skus        []productSkuReq `json:"skus" binding:"required,min=1,dive"`
}

// productSkuReq SKU 行请求体（base_price 字符串、binding 正数校验，PR1）。
type productSkuReq struct {
	ShapeCode string          `json:"shape_code" binding:"required"`
	SizeLabel string          `json:"size_label" binding:"required"`
	Specs     json.RawMessage `json:"specs"`
	BasePrice string          `json:"base_price" binding:"required"`
	Moq       uint32          `json:"moq" binding:"required,gt=0"`
}

func (r *createProductReq) toService() product.CreateProductReq {
	out := product.CreateProductReq{
		Name: r.Name, Description: r.Description, Category: r.Category,
		Pattern: r.Pattern, Featured: r.Featured,
		Skus: make([]product.SkuInput, 0, len(r.Skus)),
	}
	for _, s := range r.Skus {
		out.Skus = append(out.Skus, product.SkuInput{
			ShapeCode: s.ShapeCode, SizeLabel: s.SizeLabel,
			Specs: s.Specs, BasePrice: s.BasePrice, Moq: s.Moq,
		})
	}
	return out
}

// validateSkus 校验 SKU 行（PR1：base_price 十进制且 > 0——0 与负值 400）。
func validateSkus(skus []productSkuReq) bool {
	for _, s := range skus {
		if _, err := product.NormalizeBasePrice(s.BasePrice); err != nil {
			return false
		}
	}
	return true
}

// auditCtx 把 JWT 身份注入审计上下文（L26 / GC46：管理端敏感操作的 `user_id` 不得留空）。
// product 与 coupon 两域各持一个 ctx key 类型，故两个 handler 文件各有一份同款 helper。
func auditCtx(c *gin.Context) context.Context {
	return product.WithAuditUser(c.Request.Context(), middleware.CtxUserID(c))
}

// createProduct POST /api/v1/admin/products（§9.2；成功 200）。
func createProduct(c *gin.Context, svc ProductService) {
	var req createProductReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	if !validateSkus(req.Skus) {
		respondError(c, errInvalidParam(nil))
		return
	}
	resp, err := svc.CreateProduct(auditCtx(c), req.toService())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// updateProduct PUT /api/v1/admin/products/{id}（skus[] 全量覆盖）。
func updateProduct(c *gin.Context, svc ProductService) {
	var req createProductReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	if !validateSkus(req.Skus) {
		respondError(c, errInvalidParam(nil))
		return
	}
	resp, err := svc.UpdateProduct(auditCtx(c), c.Param("id"), req.toService())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// deleteProduct DELETE /api/v1/admin/products/{id}（§九 ⑦：无响应体 204）。
func deleteProduct(c *gin.Context, svc ProductService) {
	if err := svc.DeleteProduct(auditCtx(c), c.Param("id")); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// setProductStatus POST /api/v1/admin/products/{id}/status（on_sale / off_shelf 二值）。
func setProductStatus(c *gin.Context, svc ProductService) {
	var req struct {
		Status string `json:"status" binding:"required,oneof=on_sale off_shelf"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.SetProductStatus(auditCtx(c), c.Param("id"), req.Status)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// presignMedia POST /api/v1/admin/media/presign（GC29a 双闸门；响应 expires_at ISO 8601）。
func presignMedia(c *gin.Context, svc ProductService) {
	var req struct {
		Bucket      string `json:"bucket" binding:"required"`
		ProductID   string `json:"product_id"`
		Kind        string `json:"kind" binding:"required"`
		ContentType string `json:"content_type" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.PresignMedia(c.Request.Context(), middleware.CtxUserID(c), product.PresignMediaReq{
		Bucket: req.Bucket, ProductID: req.ProductID, Kind: req.Kind, ContentType: req.ContentType,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// submitMedia POST /api/v1/admin/media（回流复核；userID = 预签名人 pend 键记账方）。
func submitMedia(c *gin.Context, svc ProductService) {
	var req struct {
		ObjectKey string `json:"object_key" binding:"required"`
		Bucket    string `json:"bucket" binding:"required"`
		ProductID string `json:"product_id"`
		Kind      string `json:"kind" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, errInvalidParam(err))
		return
	}
	resp, err := svc.SubmitMedia(auditCtx(c), middleware.CtxUserID(c), product.SubmitMediaReq{
		ObjectKey: req.ObjectKey, Bucket: req.Bucket, ProductID: req.ProductID, Kind: req.Kind,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
