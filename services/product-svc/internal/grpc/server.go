package grpc

import (
	"context"
	"errors"
	"time"

	protovalidate "buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	productmodel "github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

// ServerDeps 是被调装配的显式依赖（ST8）。
type ServerDeps struct {
	ProdSvc       ProductService
	CouponSvc     CouponService
	Validator     protovalidate.Validator
	JWTSecret     string
	JWTSecretPrev string
}

// NewServer 装配被调 gRPC server（白名单拓扑契约代码内声明，§2.5 / GC50）。
// 返回的 cleanup 恒为空操作：本服务不注册 gRPC health（§3.4 H 表 product-svc 行
// readiness「不适用」，K8s 探针为 restProbe）——签名与 user-svc 对齐，组件⑨ 统一调用不分支。
func NewServer(d ServerDeps) (*grpc.Server, func()) {
	// 装配期指标注册校验（G15 fail-fast，user-svc 同款）。
	if err := grpcx.ValidateRegistration(); err != nil {
		panic("product-svc: grpcx metrics registration: " + err.Error())
	}
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		// GC53 gRPC 侧硬化（user-svc 同口径）：入站消息上限 1MB + Keepalive。
		grpc.MaxRecvMsgSize(1024*1024),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: 5 * time.Second,
		}),
		grpc.ChainUnaryInterceptor(
			// 白名单 = §2.5 拓扑表：order-svc（下单链路）+ gateway（GetProductStats 聚合）。
			grpcx.NewServerUnaryInterceptors(
				[]string{"order-svc", "gateway"}, d.Validator)...,
		),
	)
	productv1.RegisterProductServiceServer(s, newProductServiceServer(d.ProdSvc, d.JWTSecret, d.JWTSecretPrev))
	productv1.RegisterCouponServiceServer(s, newCouponServiceServer(d.CouponSvc))
	return s, func() {}
}

// mapServiceError 将 service 层哨兵错误映射为 gRPC status（AppError 无 GRPCStatus 实现，
// 出站适配层显式分支；未识别一律 Internal，不泄露内部细节）。
func mapServiceError(err error) error {
	switch {
	case errors.Is(err, coupon.ErrLockAborted):
		// PR17 锁竞争口径：等待超时 → **Aborted**（瞬态，E8 集合）——order-svc 补偿链据此按瞬态重试；
		// 落成 Internal 会使 E8 判定失效（Internal 不在瞬态集合），锁竞争退化为硬失败。
		return status.Error(codes.Aborted, err.Error())
	case errors.Is(err, apperr.ErrFailedPrecondition):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, apperr.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, apperr.ErrInvalidParam):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, apperr.ErrServiceUnavailable):
		return status.Error(codes.Unavailable, err.Error())
	case errors.Is(err, apperr.ErrInternal):
		return status.Error(codes.Internal, err.Error())
	default:
		return status.Error(codes.Internal, "product-svc: internal error")
	}
}

// --- 产品被调 handler 薄壳 ---

type productServiceServer struct {
	productv1.UnimplementedProductServiceServer
	svc       ProductService
	statsAuth *grpcx.StatsAuthenticator
}

// newProductServiceServer 构造产品被调 handler。jwtSecret / jwtSecretPrev 只服务于
// GetProductStats 的 GW6 透传鉴权——角色集（4 个内部角色）与验签面一律取自
// grpcx.StatsViewerRoles / grpcx.NewStatsAuthenticator（G16），不在本服务复制一份；
// 空 secret 属装配错误，构造期 panic。
func newProductServiceServer(svc ProductService, jwtSecret, jwtSecretPrev string) *productServiceServer {
	return &productServiceServer{
		svc: svc,
		statsAuth: grpcx.NewStatsAuthenticator(
			"product-svc", jwtSecret, jwtSecretPrev, grpcx.StatsViewerRoles()...),
	}
}

func (s *productServiceServer) GetProduct(ctx context.Context, in *productv1.GetProductRequest) (*productv1.GetProductResponse, error) {
	detail, err := s.svc.GRPCGetProduct(ctx, in.ProductId)
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.GetProductResponse{
		Product: &productv1.Product{
			ProductId: detail.ProductID,
			Name:      detail.Name,
			Pattern:   detail.Pattern,
			Category:  detail.Category,
			Status:    productStatusEnum(detail.Status),
		},
		Description: derefString(detail.Description),
		Skus:        detailSkusToProto(detail.Skus),
	}, nil
}

func (s *productServiceServer) GetSku(ctx context.Context, in *productv1.GetSkuRequest) (*productv1.GetSkuResponse, error) {
	snap, err := s.svc.GetSkuSnapshot(ctx, in.SkuId)
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.GetSkuResponse{
		SkuId:       snap.SKUID,
		ProductId:   snap.ProductID,
		Category:    snap.Category,
		ProductName: snap.ProductName,
		Spec:        snap.Spec,
		Moq:         int64(snap.Moq),
		Pattern:     snap.Pattern,
	}, nil
}

func (s *productServiceServer) ListProducts(ctx context.Context, in *productv1.ListProductsRequest) (*productv1.ListProductsResponse, error) {
	page, pageSize, err := clampPagination(in.GetPagination())
	if err != nil {
		return nil, err
	}
	resp, err := s.svc.GRPCListProducts(ctx, product.ListProductsQuery{
		Keyword:      in.Keyword,
		CategoryCode: in.GetCategoryId(),
		Page:         page,
		PageSize:     pageSize,
	})
	if err != nil {
		return nil, mapServiceError(err)
	}
	items := make([]*productv1.Product, 0, len(resp.Items))
	for _, it := range resp.Items {
		items = append(items, &productv1.Product{
			ProductId: it.ProductID,
			Name:      it.Name,
			Pattern:   it.Pattern,
			Category:  it.Category,
			Status:    productv1.ProductStatus_PRODUCT_STATUS_ON_SALE,
		})
	}
	return &productv1.ListProductsResponse{
		Products:   items,
		Pagination: &commonv1.Pagination{Page: int32(resp.Page), PageSize: int32(resp.PageSize), Total: resp.Total},
	}, nil
}

func (s *productServiceServer) GetProductPrice(ctx context.Context, in *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
	price, err := s.svc.GetProductPrice(ctx, in.SkuId, in.RegionId, in.QualityStandard)
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.GetProductPriceResponse{
		Price: &commonv1.Money{CurrencyCode: "USD", Amount: price},
	}, nil
}

func (s *productServiceServer) GetProductStats(ctx context.Context, in *productv1.GetProductStatsRequest) (*productv1.GetProductStatsResponse, error) {
	// GW6 透传鉴权（G16 公共件）：验签失败 / 角色不符 → PermissionDenied，不降级返回全量。
	if _, err := s.statsAuth.Authenticate(ctx); err != nil {
		return nil, err
	}
	var start, end *time.Time
	if tr := in.GetTimeRange(); tr != nil {
		if tr.StartTime != nil {
			start = ptr(tr.StartTime.AsTime())
		}
		if tr.EndTime != nil {
			end = ptr(tr.EndTime.AsTime())
		}
	}
	topN := int(in.GetOptions().GetTopN())
	stats, err := s.svc.GetProductStats(ctx, start, end, topN)
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.GetProductStatsResponse{
		TotalProducts:        stats.TotalProducts,
		OnSaleProducts:       stats.OnSaleProducts,
		OffShelfProducts:     stats.OffShelfProducts,
		CategoryDistribution: stats.CategoryDistribution,
	}, nil
}

// clampPagination GC23 gRPC 侧入口钳制（全项目唯一的 gRPC 分页承载点 = 本方法，§3.9 P3）。
// 数值一律取自 pkg/db D5（**权威源**：page 0/未设置→1、<0 → InvalidArgument、上界 1e6；
// page_size ≤0 → 20、>100 → InvalidArgument），不得在本处再写一份字面量（M6：两份同值靠注释
// 同步即漂移源）；归一后的 page 由 limit/offset 反推，与 user-svc normalizeListPaging 同款。
func clampPagination(p *commonv1.Pagination) (int, int, error) {
	limit, offset, err := db.Paginate(int(p.GetPage()), int(p.GetPageSize()))
	if err != nil {
		return 0, 0, status.Error(codes.InvalidArgument, err.Error())
	}
	return offset/limit + 1, limit, nil
}

// --- 优惠券被调 handler 薄壳 ---

type couponServiceServer struct {
	productv1.UnimplementedCouponServiceServer
	svc CouponService
}

func newCouponServiceServer(svc CouponService) *couponServiceServer {
	return &couponServiceServer{svc: svc}
}

func (s *couponServiceServer) ValidateCoupon(ctx context.Context, in *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
	items := make([]coupon.SkuQty, 0, len(in.Items))
	for _, it := range in.Items {
		items = append(items, coupon.SkuQty{SKUID: it.SkuId, Qty: it.Qty})
	}
	resp, err := s.svc.ValidateCoupon(ctx, coupon.ValidateReq{
		CouponID:        in.CouponId,
		CustomerID:      in.CustomerId,
		RegionID:        int8(in.RegionId),
		QualityStandard: in.QualityStandard,
		Items:           items,
	})
	if err != nil {
		return nil, mapServiceError(err)
	}
	amount := resp.CouponAmount
	return &productv1.ValidateCouponResponse{
		Valid:         resp.Valid,
		CouponAmount:  &commonv1.Money{CurrencyCode: "USD", Amount: amount},
		InvalidReason: invalidReasonEnum(resp.InvalidReason),
		DiscountRate:  resp.DiscountRate,
	}, nil
}

func (s *couponServiceServer) RedeemCoupon(ctx context.Context, in *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
	resp, err := s.svc.RedeemCoupon(ctx, coupon.RedeemReq{
		CouponID:     in.CouponId,
		OrderID:      in.OrderId,
		CustomerID:   in.CustomerId,
		CouponAmount: in.CouponAmount.GetAmount(),
		CurrencyCode: in.CouponAmount.GetCurrencyCode(),
	})
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.RedeemCouponResponse{
		Result:   redeemResultEnum(resp.Result),
		RedeemId: resp.RedeemID,
	}, nil
}

func (s *couponServiceServer) RollbackCoupon(ctx context.Context, in *productv1.RollbackCouponRequest) (*productv1.RollbackCouponResponse, error) {
	resp, err := s.svc.RollbackCoupon(ctx, coupon.RollbackReq{CouponID: in.CouponId, OrderID: in.OrderId})
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.RollbackCouponResponse{
		Result: rollbackResultEnum(resp.Result),
	}, nil
}

func (s *couponServiceServer) QueryCouponOperation(ctx context.Context, in *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
	resp, err := s.svc.QueryCouponOperation(ctx, in.OrderId)
	if err != nil {
		return nil, mapServiceError(err)
	}
	return &productv1.QueryCouponOperationResponse{
		Result:   redeemResultEnum(resp.Result),
		RedeemId: resp.RedeemID,
	}, nil
}

// --- 枚举与形状转换 ---

func productStatusEnum(s string) productv1.ProductStatus {
	switch s {
	case productmodel.StatusDraft:
		return productv1.ProductStatus_PRODUCT_STATUS_DRAFT
	case productmodel.StatusOnSale:
		return productv1.ProductStatus_PRODUCT_STATUS_ON_SALE
	case productmodel.StatusOffShelf:
		return productv1.ProductStatus_PRODUCT_STATUS_OFF_SHELF
	default:
		return productv1.ProductStatus_PRODUCT_STATUS_UNSPECIFIED
	}
}

func invalidReasonEnum(s string) productv1.CouponInvalidReason {
	if v, ok := productv1.CouponInvalidReason_value["COUPON_INVALID_REASON_"+s]; ok {
		return productv1.CouponInvalidReason(v)
	}
	return productv1.CouponInvalidReason_COUPON_INVALID_REASON_UNSPECIFIED
}

func redeemResultEnum(s string) productv1.RedeemResult {
	if v, ok := productv1.RedeemResult_value["REDEEM_RESULT_"+s]; ok {
		return productv1.RedeemResult(v)
	}
	return productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED
}

func rollbackResultEnum(s string) productv1.RollbackResult {
	if v, ok := productv1.RollbackResult_value["ROLLBACK_RESULT_"+s]; ok {
		return productv1.RollbackResult(v)
	}
	return productv1.RollbackResult_ROLLBACK_RESULT_UNSPECIFIED
}

func detailSkusToProto(in []product.DetailSkuItem) []*productv1.Sku {
	out := make([]*productv1.Sku, 0, len(in))
	for _, it := range in {
		out = append(out, &productv1.Sku{
			SkuId:     it.SKUID,
			ShapeCode: it.ShapeCode,
			SizeLabel: it.SizeLabel,
			SpecsJson: string(it.Specs),
			Moq:       int64(it.Moq),
		})
	}
	return out
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ptr[T any](v T) *T { return &v }
