package grpc

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// recordingProductSvc 记录入参的假实现（GetProductPrice 透传断言）。
type recordingProductSvc struct {
	ProductService
	price     string
	err       error
	gotRegion uint32
	gotQual   *uint32
	stats     *product.ProductStatsResp
	statsErr  error
}

func (r *recordingProductSvc) GetProductPrice(ctx context.Context, skuID string, regionID uint32, qualityStd *uint32) (string, error) {
	r.gotRegion = regionID
	r.gotQual = qualityStd
	return r.price, r.err
}

func (r *recordingProductSvc) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (*product.ProductStatsResp, error) {
	return r.stats, r.statsErr
}

// TestGetProductPriceAdapter 锁计价 adapter：入参透传（region/qualityStd）+ Money USD 出参。
func TestGetProductPriceAdapter(t *testing.T) {
	rec := &recordingProductSvc{price: "12.34"}
	srv := newProductServiceServer(rec, "secret", "")

	resp, err := srv.GetProductPrice(t.Context(), &productv1.GetProductPriceRequest{
		SkuId: "s-1", RegionId: 6, QualityStandard: new(uint32),
	})
	require.NoError(t, err)
	require.Equal(t, uint32(6), rec.gotRegion)
	require.NotNil(t, rec.gotQual)
	require.Equal(t, "12.34", resp.Price.Amount)
	require.Equal(t, "USD", resp.Price.CurrencyCode)
}

// TestGetProductPriceAdapter_MapsNotFound 锁 mapServiceError 的 NotFound 分支。
func TestGetProductPriceAdapter_MapsNotFound(t *testing.T) {
	rec := &recordingProductSvc{err: apperr.ErrNotFound}
	srv := newProductServiceServer(rec, "secret", "")
	_, err := srv.GetProductPrice(t.Context(), &productv1.GetProductPriceRequest{SkuId: "s-x", RegionId: 1})
	require.Equal(t, codes.NotFound, status.Code(err))
}

// TestMapServiceError_Branches 锁映射表其余分支（InvalidParam / Unavailable / Internal / 未知）。
func TestMapServiceError_Branches(t *testing.T) {
	cases := []struct {
		name string
		in   error
		want codes.Code
	}{
		{"invalid", apperr.ErrInvalidParam, codes.InvalidArgument},
		{"unavailable", apperr.ErrServiceUnavailable, codes.Unavailable},
		{"internal", apperr.ErrInternal, codes.Internal},
		{"unknown", status.Error(codes.AlreadyExists, "x"), codes.Internal},
		// PR17 锁竞争口径：等待超时 → **Aborted**（瞬态，E8 集合）——order-svc 补偿链据此按
		// 瞬态重试；落成 Internal 会使 E8 判定失效（Internal 不在瞬态集合），锁竞争退化为硬失败。
		{"lock_aborted", coupon.ErrLockAborted, codes.Aborted},
		{"lock_aborted_wrapped", fmt.Errorf("redeem: %w", coupon.ErrLockAborted), codes.Aborted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, status.Code(mapServiceError(tc.in)))
		})
	}
}

// listRecorder 记录 GRPCListProducts 收到的查询（分页钳制断言用）。
type listRecorder struct {
	ProductService
	got product.ListProductsQuery
}

func (l *listRecorder) GRPCListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error) {
	l.got = q
	return &product.ProductListResp{Items: []product.ProductListItem{{
		ProductID: "p-1", Name: "牡丹", Pattern: "blue", Category: "bone-china",
	}}, Total: 1, Page: q.Page, PageSize: q.PageSize}, nil
}

// TestListProducts_PaginationClamped 锁 GC23 gRPC 侧入口钳制（§3.9 P3：`Pagination` 的嵌入面
// 仅限分页 List RPC，全项目当前即本方法）：未设置 → page=1 / page_size=20；越界 →
// InvalidArgument，**不得静默改成 20 条**（否则 proto 的 Pagination 成了死字段、total 与 items 错位）。
func TestListProducts_PaginationClamped(t *testing.T) {
	rec := &listRecorder{}
	srv := newProductServiceServer(rec, "secret", "")

	resp, err := srv.ListProducts(t.Context(), &productv1.ListProductsRequest{})
	require.NoError(t, err)
	require.Equal(t, 1, rec.got.Page, "page 未设置 → 1")
	require.Equal(t, 20, rec.got.PageSize, "page_size 未设置 → 20")
	require.Equal(t, int32(1), resp.Pagination.GetPage())
	require.Equal(t, int32(20), resp.Pagination.GetPageSize())
	require.Len(t, resp.Products, 1)
	require.Equal(t, productv1.ProductStatus_PRODUCT_STATUS_ON_SALE, resp.Products[0].Status, "PR9 列表仅含在售 SPU")

	_, err = srv.ListProducts(t.Context(), &productv1.ListProductsRequest{
		Pagination: &commonv1.Pagination{Page: 2, PageSize: 50},
	})
	require.NoError(t, err)
	require.Equal(t, 2, rec.got.Page, "入参分页须透传")
	require.Equal(t, 50, rec.got.PageSize)

	for _, tc := range []struct {
		name string
		p    *commonv1.Pagination
	}{
		{"page_size 超上界 100", &commonv1.Pagination{Page: 1, PageSize: 101}},
		{"page 负值", &commonv1.Pagination{Page: -1, PageSize: 20}},
		{"page 超上界 1e6", &commonv1.Pagination{Page: 1_000_001, PageSize: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := srv.ListProducts(t.Context(), &productv1.ListProductsRequest{Pagination: tc.p})
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

// TestGetProductStatsAdapter_Success 锁 stats adapter 映射 + time_range 解析 + topN。
func TestGetProductStatsAdapter_Success(t *testing.T) {
	rec := &recordingProductSvc{stats: &product.ProductStatsResp{
		TotalProducts: 10, OnSaleProducts: 7, OffShelfProducts: 2,
		CategoryDistribution: map[string]int64{"bone-china": 7},
	}}
	srv := newProductServiceServer(rec, "secret", "")
	start := time.Now().Add(-time.Hour)
	ctx := statsCtx(t, signed(t, jwtx.RoleSales, "secret"))

	resp, err := srv.GetProductStats(ctx, &productv1.GetProductStatsRequest{
		TimeRange: &commonv1.TimeRange{StartTime: timestamppb.New(start)},
		Options:   &commonv1.StatsOptions{TopN: 5},
	})
	require.NoError(t, err)
	require.Equal(t, int64(10), resp.TotalProducts)
	require.Equal(t, int64(7), resp.OnSaleProducts)
	require.Equal(t, map[string]int64{"bone-china": 7}, resp.CategoryDistribution)
}

// TestGetProductStatsAdapter_InvalidTopN 锁 topN 负值 → InvalidArgument 映射。
func TestGetProductStatsAdapter_InvalidTopN(t *testing.T) {
	rec := &recordingProductSvc{statsErr: apperr.ErrInvalidParam}
	srv := newProductServiceServer(rec, "secret", "")
	ctx := statsCtx(t, signed(t, jwtx.RoleAdmin, "secret"))

	_, err := srv.GetProductStats(ctx, &productv1.GetProductStatsRequest{})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

// TestEnumMappings 锁枚举转换：已知值一一对应、未知值回退 UNSPECIFIED。
func TestEnumMappings(t *testing.T) {
	require.Equal(t, productv1.ProductStatus_PRODUCT_STATUS_ON_SALE, productStatusEnum("on_sale"))
	require.Equal(t, productv1.ProductStatus_PRODUCT_STATUS_UNSPECIFIED, productStatusEnum("bogus"))
	require.Equal(t, productv1.CouponInvalidReason_COUPON_INVALID_REASON_CATEGORY_NOT_MATCHED,
		invalidReasonEnum("CATEGORY_NOT_MATCHED"))
	require.Equal(t, productv1.CouponInvalidReason_COUPON_INVALID_REASON_UNSPECIFIED,
		invalidReasonEnum("bogus"))
	require.Equal(t, productv1.RedeemResult_REDEEM_RESULT_NOT_YET_EFFECTIVE, redeemResultEnum("NOT_YET_EFFECTIVE"))
	require.Equal(t, productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED, redeemResultEnum("bogus"))
	require.Equal(t, productv1.RollbackResult_ROLLBACK_RESULT_FAILED, rollbackResultEnum("FAILED"))
	require.Equal(t, productv1.RollbackResult_ROLLBACK_RESULT_UNSPECIFIED, rollbackResultEnum("bogus"))
}

// TestValidateCouponAdapter_InvalidReason 锁无效分支的 reason 枚举映射（排他清单无 message 字段）。
func TestValidateCouponAdapter_InvalidReason(t *testing.T) {
	fake := &fakeCouponSvc{validate: &coupon.ValidateResp{
		Valid: false, InvalidReason: "EXPIRED", CouponAmount: "0", DiscountRate: "0.05",
	}}
	srv := newCouponServiceServer(fake)

	resp, err := srv.ValidateCoupon(t.Context(), &productv1.ValidateCouponRequest{
		CouponId: "i-1", CustomerId: "c-1", RegionId: 1,
		Items: []*productv1.CouponValidateItem{{
			SkuId: "s-1", Qty: 1,
			OriginalPrice: &commonv1.Money{CurrencyCode: "USD", Amount: "25.00"},
		}},
	})
	require.NoError(t, err)
	require.False(t, resp.Valid)
	require.Equal(t, productv1.CouponInvalidReason_COUPON_INVALID_REASON_EXPIRED, resp.InvalidReason)
	require.Equal(t, "0", resp.CouponAmount.Amount)
}

// TestNewServer_Smoke 锁装配冒烟：真实 validator + fake 端口 → 非空 server 与空操作 cleanup。
func TestNewServer_Smoke(t *testing.T) {
	v, err := grpcx.NewValidator()
	require.NoError(t, err)
	s, cleanup := NewServer(ServerDeps{
		ProdSvc:   &fakeProductSvc{},
		CouponSvc: &fakeCouponSvc{},
		Validator: v,
		JWTSecret: "secret",
	})
	require.NotNil(t, s)
	require.NotPanics(t, func() { cleanup() })
	s.Stop()
}

// TestNewServer_NilValidatorPanics 锁装配 fail-fast：nil validator 由装配层 panic（G13 口径）。
func TestNewServer_NilValidatorPanics(t *testing.T) {
	require.Panics(t, func() {
		NewServer(ServerDeps{ProdSvc: &fakeProductSvc{}, CouponSvc: &fakeCouponSvc{}, Validator: nil, JWTSecret: "secret"})
	})
}

// getProductFake 提供 GetProduct / ListProducts 假实现。
type getProductFake struct {
	ProductService
	detail *product.AdminProductDetailResp
	list   *product.ProductListResp
	err    error
}

func (g *getProductFake) GRPCGetProduct(ctx context.Context, productID string) (*product.AdminProductDetailResp, error) {
	return g.detail, g.err
}

func (g *getProductFake) GRPCListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error) {
	return g.list, g.err
}

// TestGetProductAdapter 锁 GetProduct adapter：SPU 字段 + description + SKU 矩阵 + 状态枚举。
func TestGetProductAdapter(t *testing.T) {
	desc := "图文描述"
	fake := &getProductFake{detail: &product.AdminProductDetailResp{
		ProductDetailResp: product.ProductDetailResp{
			ProductID: "p-1", Name: "牡丹", Pattern: "blue-peony", Category: "bone-china",
			Description: &desc,
			Skus:        []product.DetailSkuItem{{SKUID: "s-1", ShapeCode: "plates", SizeLabel: "10.5\"", Moq: 100}},
		},
		Status: "on_sale",
	}}
	srv := newProductServiceServer(fake, "secret", "")

	resp, err := srv.GetProduct(t.Context(), &productv1.GetProductRequest{ProductId: "p-1"})
	require.NoError(t, err)
	require.Equal(t, "p-1", resp.Product.ProductId)
	require.Equal(t, productv1.ProductStatus_PRODUCT_STATUS_ON_SALE, resp.Product.Status)
	require.Equal(t, "图文描述", resp.Description)
	require.Len(t, resp.Skus, 1)
	require.Equal(t, int64(100), resp.Skus[0].Moq)
}

// TestGetProductAdapter_MapsError 锁 GetProduct 错误映射分支。
func TestGetProductAdapter_MapsError(t *testing.T) {
	srv := newProductServiceServer(&getProductFake{err: apperr.ErrFailedPrecondition}, "secret", "")
	_, err := srv.GetProduct(t.Context(), &productv1.GetProductRequest{ProductId: "p-x"})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// TestListProductsAdapter 锁 ListProducts adapter：列表项 + 分页回带。
func TestListProductsAdapter(t *testing.T) {
	fake := &getProductFake{list: &product.ProductListResp{
		Items: []product.ProductListItem{{ProductID: "p-1", Name: "牡丹", Pattern: "pat", Category: "glass", PriceFrom: "9.99"}},
		Total: 1, Page: 1, PageSize: 20,
	}}
	srv := newProductServiceServer(fake, "secret", "")

	resp, err := srv.ListProducts(t.Context(), &productv1.ListProductsRequest{Keyword: "k"})
	require.NoError(t, err)
	require.Len(t, resp.Products, 1)
	require.Equal(t, int64(1), resp.Pagination.Total)
	require.Equal(t, "p-1", resp.Products[0].ProductId)
}

// TestCouponAdapter_ErrorMapping 锁券 adapter 错误映射分支。
func TestCouponAdapter_ErrorMapping(t *testing.T) {
	srv := newCouponServiceServer(&fakeCouponSvc{err: apperr.ErrFailedPrecondition})
	_, err := srv.RedeemCoupon(t.Context(), &productv1.RedeemCouponRequest{CouponId: "i-1", OrderId: "o-1", CustomerId: "c-1", CouponAmount: &commonv1.Money{Amount: "1.00", CurrencyCode: "USD"}})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = srv.RollbackCoupon(t.Context(), &productv1.RollbackCouponRequest{CouponId: "i-1", OrderId: "o-1"})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = srv.QueryCouponOperation(t.Context(), &productv1.QueryCouponOperationRequest{OrderId: "o-1"})
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}
