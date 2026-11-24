package client

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// productChainOpt §一弹性表 product-svc 行（G14）：价格路径与券路径共用同一物理
// 连接——Timeout 3s、MaxRetries 2、不设熔断（下单必经）。
func productChainOpt() grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "order-svc",
		Downstream:    "product-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
	}
}

// NewProductConn 创建到 product-svc 的独立物理连接（组件⑨装配，四条之一；
// ProductCatalogClient 与 CouponClient 共用本连接，不得另建第五条）。
func NewProductConn(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(productChainOpt())...),
	}
	conn, err := grpc.NewClient(addr, append(defaults, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("product client: dial: %w", err)
	}
	return conn, nil
}

// ProductCatalogClient 价格路径窄端口（CR2 ②：GetSku / GetProductPrice，均可重试）。
type ProductCatalogClient struct {
	client productv1.ProductServiceClient
}

// NewProductCatalogClient 由连接构造生产客户端。
func NewProductCatalogClient(conn *grpc.ClientConn) *ProductCatalogClient {
	return newProductCatalogClient(productv1.NewProductServiceClient(conn))
}

func newProductCatalogClient(c productv1.ProductServiceClient) *ProductCatalogClient {
	return &ProductCatalogClient{client: c}
}

// GetSku SKU 快照要素（product_id / product_name / spec / category / pattern / moq，PR9）。
func (c *ProductCatalogClient) GetSku(ctx context.Context, req *productv1.GetSkuRequest) (*productv1.GetSkuResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*productv1.GetSkuResponse, error) {
		return c.client.GetSku(ctx, req)
	})
}

// GetProductPrice 区域实时价（original_price = ROUND(base×区域系数×质量系数,2)，PR13/PR23）。
func (c *ProductCatalogClient) GetProductPrice(ctx context.Context, req *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*productv1.GetProductPriceResponse, error) {
		return c.client.GetProductPrice(ctx, req)
	})
}

// CouponClient 券路径窄端口（CR2 ③ / OR4 / OR7 / PR17–PR19）。
type CouponClient struct {
	client productv1.CouponServiceClient
}

// NewCouponClient 由连接构造生产客户端（与 catalog 共用 product 连接）。
func NewCouponClient(conn *grpc.ClientConn) *CouponClient {
	return newCouponClient(productv1.NewCouponServiceClient(conn))
}

func newCouponClient(c productv1.CouponServiceClient) *CouponClient {
	return &CouponClient{client: c}
}

// ValidateCoupon 只读核验（不核销；可重试）。
func (c *CouponClient) ValidateCoupon(ctx context.Context, req *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*productv1.ValidateCouponResponse, error) {
		return c.client.ValidateCoupon(ctx, req)
	})
}

// RedeemCoupon 核销（永不盲重试；瞬态错误先 QueryCouponOperation 裁决，OR4）。
func (c *CouponClient) RedeemCoupon(ctx context.Context, req *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*productv1.RedeemCouponResponse, error) {
		return c.client.RedeemCoupon(ctx, req)
	})
}

// RollbackCoupon 幂等回滚（永不盲重试；结果未知先 QueryCouponOperation，PR19）。
func (c *CouponClient) RollbackCoupon(ctx context.Context, req *productv1.RollbackCouponRequest) (*productv1.RollbackCouponResponse, error) {
	return call(ctx, false, func(ctx context.Context) (*productv1.RollbackCouponResponse, error) {
		return c.client.RollbackCoupon(ctx, req)
	})
}

// QueryCouponOperation 核销结果幂等查询（可重试；超时后裁决通道，PR18）。
func (c *CouponClient) QueryCouponOperation(ctx context.Context, req *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*productv1.QueryCouponOperationResponse, error) {
		return c.client.QueryCouponOperation(ctx, req)
	})
}
