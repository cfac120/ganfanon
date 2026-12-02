package handler

// The exported empty functions in this file are swag documentation anchors.
// Shared dead-letter operations are declared once by order-svc.

// @Summary List public products
// @Tags products
// @Produce json
// @Param category query string false "Material category code"
// @Param quality_standard query int false "Quality standard, 0 through 5"
// @Param sort query string false "Sort order"
// @Param limit query int false "Homepage result limit"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/products [get]
func DocProducts() {}

// @Summary Public product detail
// @Tags products
// @Produce json
// @Param id path string true "Product ID"
// @Param quality_standard query int false "Quality standard, 0 through 5"
// @Success 200 {object} object
// @Router /api/v1/products/{id} [get]
func DocProductDetail() {}

// @Summary List material categories
// @Tags categories
// @Produce json
// @Success 200 {array} array
// @Router /api/v1/categories [get]
func DocCategories() {}

// @Summary List promotion images
// @Tags products
// @Produce json
// @Success 200 {object} object
// @Router /api/v1/promotions [get]
func DocPromotions() {}

// @Summary List currently available coupons
// @Tags coupons
// @Produce json
// @Security BearerAuth
// @Success 200 {array} array
// @Router /api/v1/coupons/available [get]
func DocAvailableCoupons() {}

// @Summary List or create administrative products
// @Tags products-admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param category query string false "Material category code"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param body body object false "SPU and SKU creation data; POST only"
// @Success 200 {object} object
// @Router /api/v1/admin/products [get]
// @Router /api/v1/admin/products [post]
func DocAdminProducts() {}

// @Summary Get or edit administrative product
// @Tags products-admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Product ID"
// @Param body body object false "SPU and full SKU replacement; PUT only"
// @Success 200 {object} object
// @Router /api/v1/admin/products/{id} [get]
// @Router /api/v1/admin/products/{id} [put]
func DocAdminProductDetail() {}

// @Summary Delete administrative product
// @Tags products-admin
// @Security BearerAuth
// @Param id path string true "Product ID"
// @Success 204
// @Router /api/v1/admin/products/{id} [delete]
func DocAdminProductDelete() {}

// @Summary Set product sale status
// @Tags products-admin
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Product ID"
// @Param body body object true "on_sale or off_shelf"
// @Success 200 {object} object
// @Router /api/v1/admin/products/{id}/status [post]
func DocAdminProductStatus() {}

// @Summary Presign media upload
// @Tags media
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "Bucket, product, kind and content type"
// @Success 200 {object} object
// @Router /api/v1/admin/media/presign [post]
func DocAdminMediaPresign() {}

// @Summary Submit uploaded media for verification
// @Tags media
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "Object key and registration fields"
// @Success 200 {object} object
// @Router /api/v1/admin/media [post]
func DocAdminMedia() {}

// @Summary List or create coupon templates
// @Tags coupon-templates
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param body body object false "Template creation data; POST only"
// @Success 200 {object} object
// @Router /api/v1/admin/coupon-templates [get]
// @Router /api/v1/admin/coupon-templates [post]
func DocAdminCouponTemplates() {}

// @Summary Edit coupon template
// @Tags coupon-templates
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Coupon template ID"
// @Param body body object true "Complete template fields"
// @Success 200 {object} object
// @Router /api/v1/admin/coupon-templates/{id} [put]
func DocAdminCouponTemplateEdit() {}

// @Summary Soft-delete coupon template
// @Tags coupon-templates
// @Security BearerAuth
// @Param id path string true "Coupon template ID"
// @Success 204
// @Router /api/v1/admin/coupon-templates/{id} [delete]
func DocAdminCouponTemplateDelete() {}

// @Summary Issue coupons as administrator
// @Tags coupons
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "Template ID and optional customer IDs"
// @Success 200 {object} object
// @Router /api/v1/admin/coupons/issue [post]
func DocAdminCouponsIssue() {}

// @Summary Issue coupon to bound customer as sales
// @Tags coupons
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body object true "Template ID and customer ID"
// @Success 200 {object} object
// @Router /api/v1/sales/coupons/issue [post]
func DocSalesCouponsIssue() {}

// @Summary List enabled coupon templates for sales
// @Tags coupon-templates
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/sales/coupon-templates [get]
func DocSalesCouponTemplates() {}

// @Summary Coupon issuance statistics
// @Tags coupons
// @Produce json
// @Security BearerAuth
// @Param template_id query string false "Coupon template ID"
// @Param issued_from query string false "ISO 8601 UTC lower bound"
// @Param issued_to query string false "ISO 8601 UTC upper bound"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/admin/coupons/stats [get]
func DocAdminCouponStats() {}

// @Summary Coupon redemption records
// @Tags coupons
// @Produce json
// @Security BearerAuth
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Success 200 {object} object
// @Router /api/v1/admin/coupons/usages [get]
func DocAdminCouponUsages() {}
