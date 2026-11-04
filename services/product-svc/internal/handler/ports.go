// Package handler 承载 REST 入站薄壳：参数绑定 + 调 service + 错误映射。
package handler

import (
	"context"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// ProductService 是 handler 只依赖的产品域窄接口（组件④ 实现满足；测试注入 mock）。
type ProductService interface {
	CreateProduct(ctx context.Context, in product.CreateProductReq) (*product.AdminProductDetailResp, error)
	UpdateProduct(ctx context.Context, id string, in product.CreateProductReq) (*product.AdminProductDetailResp, error)
	DeleteProduct(ctx context.Context, id string) error
	SetProductStatus(ctx context.Context, id, status string) (*product.AdminProductDetailResp, error)
	ListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error)
	GetProductDetail(ctx context.Context, regionID int8, qualityStd uint32, id, customerID string) (*product.ProductDetailResp, error)
	GetAdminProduct(ctx context.Context, id string) (*product.AdminProductDetailResp, error)
	ListAdminProducts(ctx context.Context, q product.ListProductsQuery) (*product.AdminProductListResp, error)
	ListCategories(ctx context.Context, userID string) ([]product.CategoryItem, error)
	ListPromotions(ctx context.Context) ([]product.PromotionItem, error)
	PresignMedia(ctx context.Context, userID string, in product.PresignMediaReq) (*product.PresignMediaResp, error)
	SubmitMedia(ctx context.Context, userID string, in product.SubmitMediaReq) (*product.SubmitMediaResp, error)
}

// CouponService 是 handler 只依赖的优惠券域窄接口（组件④ 实现满足；测试注入 mock）。
type CouponService interface {
	CreateTemplate(ctx context.Context, in coupon.TemplateCreateReq) (*coupon.TemplateResp, error)
	UpdateTemplate(ctx context.Context, id string, in coupon.TemplateUpdateReq) (*coupon.TemplateResp, error)
	DeleteTemplate(ctx context.Context, id string) error
	ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) (*coupon.TemplateListResp, error)
	IssueCoupons(ctx context.Context, operatorID string, in coupon.IssueReq) (*coupon.IssueResp, error)
	IssueCouponForSales(ctx context.Context, salesID string, in coupon.SalesIssueReq) (*coupon.SalesIssueResp, error)
	ListAvailable(ctx context.Context, customerID string) ([]coupon.AvailableCoupon, error)
	CouponStats(ctx context.Context, q coupon.StatsQuery) (*coupon.StatsResp, error)
	ListUsages(ctx context.Context, page, pageSize int) (*coupon.UsagesResp, error)
	ListDeadLetters(ctx context.Context, page, pageSize int) (*coupon.DeadLetterListResp, error)
	ReplayDeadLetter(ctx context.Context, operatorID, id string) error
}
