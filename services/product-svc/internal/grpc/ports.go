// Package grpc 承载被调 gRPC 装配：入站窄接口（打破对组件④ service 的反向依赖）、
// handler 薄壳（proto ↔ 服务 DTO 转换）、白名单与 stats 透传鉴权。
package grpc

import (
	"context"
	"time"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// ProductService 是组件④ product.Service 的入站窄接口（组件③自有）。
type ProductService interface {
	GetSkuSnapshot(ctx context.Context, skuID string) (*product.SkuSnapshot, error)
	GetProductPrice(ctx context.Context, skuID string, regionID uint32, qualityStd *uint32) (string, error)
	GRPCGetProduct(ctx context.Context, productID string) (*product.AdminProductDetailResp, error)
	GRPCListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error)
	GetProductStats(ctx context.Context, start, end *time.Time, topN int) (*product.ProductStatsResp, error)
}

// CouponService 是组件④ coupon.Service 的入站窄接口（组件③自有）。
type CouponService interface {
	ValidateCoupon(ctx context.Context, in coupon.ValidateReq) (*coupon.ValidateResp, error)
	RedeemCoupon(ctx context.Context, in coupon.RedeemReq) (*coupon.RedeemResp, error)
	RollbackCoupon(ctx context.Context, in coupon.RollbackReq) (*coupon.RollbackResp, error)
	QueryCouponOperation(ctx context.Context, orderID string) (*coupon.QueryResp, error)
}
