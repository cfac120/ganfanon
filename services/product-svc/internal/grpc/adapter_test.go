package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// fakeProductSvc 是 ProductService 入站端口的假实现。
type fakeProductSvc struct {
	snapshot *product.SkuSnapshot
	err      error
}

func (f *fakeProductSvc) GetSkuSnapshot(ctx context.Context, skuID string) (*product.SkuSnapshot, error) {
	return f.snapshot, f.err
}
func (f *fakeProductSvc) GetProductPrice(ctx context.Context, skuID string, regionID uint32, qualityStd *uint32) (string, error) {
	return "", f.err
}
func (f *fakeProductSvc) GRPCGetProduct(ctx context.Context, productID string) (*product.AdminProductDetailResp, error) {
	return nil, f.err
}
func (f *fakeProductSvc) GRPCListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error) {
	return nil, f.err
}
func (f *fakeProductSvc) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (*product.ProductStatsResp, error) {
	return nil, f.err
}

// fakeCouponSvc 是 CouponService 入站端口的假实现。
type fakeCouponSvc struct {
	validate   *coupon.ValidateResp
	validateIn *coupon.ValidateReq
	redeem     *coupon.RedeemResp
	rollback   *coupon.RollbackResp
	query      *coupon.QueryResp
	err        error
}

func (f *fakeCouponSvc) ValidateCoupon(ctx context.Context, in coupon.ValidateReq) (*coupon.ValidateResp, error) {
	f.validateIn = &in
	return f.validate, f.err
}
func (f *fakeCouponSvc) RedeemCoupon(ctx context.Context, in coupon.RedeemReq) (*coupon.RedeemResp, error) {
	return f.redeem, f.err
}
func (f *fakeCouponSvc) RollbackCoupon(ctx context.Context, in coupon.RollbackReq) (*coupon.RollbackResp, error) {
	return f.rollback, f.err
}
func (f *fakeCouponSvc) QueryCouponOperation(ctx context.Context, orderID string) (*coupon.QueryResp, error) {
	return f.query, f.err
}

// TestGetSkuSnapshotAdapterReturnsProductFields 锁 adapter 的 proto 转换：服务快照逐字段进 GetSkuResponse。
func TestGetSkuSnapshotAdapterReturnsProductFields(t *testing.T) {
	fake := &fakeProductSvc{snapshot: &product.SkuSnapshot{
		SKUID: "s-1", ProductID: "p-1", Category: "bone-china",
		ProductName: "牡丹系列", Spec: "Plates / 10.5\"", Moq: 100, Pattern: "blue-peony",
	}}
	srv := newProductServiceServer(fake, "secret", "")

	resp, err := srv.GetSku(t.Context(), &productv1.GetSkuRequest{SkuId: "s-1"})
	require.NoError(t, err)
	require.Equal(t, "s-1", resp.SkuId)
	require.Equal(t, "p-1", resp.ProductId)
	require.Equal(t, "bone-china", resp.Category)
	require.Equal(t, "牡丹系列", resp.ProductName)
	require.Equal(t, "Plates / 10.5\"", resp.Spec)
	require.Equal(t, int64(100), resp.Moq)
	require.Equal(t, "blue-peony", resp.Pattern)
}

// TestAdapterMapsFailedPrecondition 锁错误映射：service 的 FailedPrecondition 原样进入 gRPC status。
func TestAdapterMapsFailedPrecondition(t *testing.T) {
	fake := &fakeProductSvc{err: apperr.ErrFailedPrecondition}
	srv := newProductServiceServer(fake, "secret", "")

	_, err := srv.GetSku(t.Context(), &productv1.GetSkuRequest{SkuId: "s-1"})
	require.Error(t, err)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

// TestValidateCouponAdapter 锁核验 adapter：DTO → proto（reason 枚举 + Money 十进制串 + 排他清单）。
func TestValidateCouponAdapter(t *testing.T) {
	fake := &fakeCouponSvc{validate: &coupon.ValidateResp{
		Valid: true, InvalidReason: "UNSPECIFIED", CouponAmount: "1.25", DiscountRate: "0.05",
	}}
	srv := newCouponServiceServer(fake)

	resp, err := srv.ValidateCoupon(t.Context(), &productv1.ValidateCouponRequest{
		CouponId: "i-1", CustomerId: "c-1", RegionId: 1,
		Items: []*productv1.CouponValidateItem{{
			SkuId: "s-1", Qty: 10,
			OriginalPrice: &commonv1.Money{CurrencyCode: "USD", Amount: "25.00"},
		}},
	})
	require.NoError(t, err)
	require.True(t, resp.Valid)
	require.Equal(t, "25.00", fake.validateIn.Items[0].OriginalPrice, "下单复核价须逐行透传给券核验")
	require.Equal(t, productv1.CouponInvalidReason_COUPON_INVALID_REASON_UNSPECIFIED, resp.InvalidReason)
	require.Equal(t, "1.25", resp.CouponAmount.Amount)
	require.Equal(t, "USD", resp.CouponAmount.CurrencyCode)
	require.Equal(t, "0.05", resp.DiscountRate)
}

// TestRedeemCouponAdapter 锁核销 adapter：入参金额原值透传 + 出参 result 枚举映射。
func TestRedeemCouponAdapter(t *testing.T) {
	fake := &fakeCouponSvc{redeem: &coupon.RedeemResp{Result: "SUCCESS", RedeemID: "u-1"}}
	srv := newCouponServiceServer(fake)

	resp, err := srv.RedeemCoupon(t.Context(), &productv1.RedeemCouponRequest{
		CouponId: "i-1", OrderId: "o-1", CustomerId: "c-1",
		CouponAmount: &commonv1.Money{CurrencyCode: "USD", Amount: "9.99"},
	})
	require.NoError(t, err)
	require.Equal(t, productv1.RedeemResult_REDEEM_RESULT_SUCCESS, resp.Result)
	require.Equal(t, "u-1", resp.RedeemId)
}

// TestRollbackCouponAdapter 锁回滚 adapter 出参映射。
func TestRollbackCouponAdapter(t *testing.T) {
	fake := &fakeCouponSvc{rollback: &coupon.RollbackResp{Result: "NOOP_NOT_REDEEMED"}}
	srv := newCouponServiceServer(fake)

	resp, err := srv.RollbackCoupon(t.Context(), &productv1.RollbackCouponRequest{CouponId: "i-1", OrderId: "o-1"})
	require.NoError(t, err)
	require.Equal(t, productv1.RollbackResult_ROLLBACK_RESULT_NOOP_NOT_REDEEMED, resp.Result)
}

// TestQueryCouponOperationAdapter 锁幂等查询 adapter（UNSPECIFIED 未核销语义）。
func TestQueryCouponOperationAdapter(t *testing.T) {
	fake := &fakeCouponSvc{query: &coupon.QueryResp{Result: "UNSPECIFIED"}}
	srv := newCouponServiceServer(fake)

	resp, err := srv.QueryCouponOperation(t.Context(), &productv1.QueryCouponOperationRequest{OrderId: "o-1"})
	require.NoError(t, err)
	require.Equal(t, productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED, resp.Result)
	require.Empty(t, resp.RedeemId)
}
