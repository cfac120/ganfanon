//go:build integration
// +build integration

package integration_test

import (
	"context"
	"database/sql"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	couponstore "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/store"
	internalgrpc "github.com/cfac120/ganfanon/services/product-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
	productstore "github.com/cfac120/ganfanon/services/product-svc/internal/product/store"
	"github.com/cfac120/ganfanon/services/product-svc/internal/service"
)

// grpcFixture bufconn 装配真实白名单 + protovalidate 链（不含 caller 拦截器的裸客户端可测拒绝）。
type grpcFixture struct {
	database *sql.DB
	prodSvc  *product.Service
	cpnSvc   *coupon.Service
	grpcSrv  *grpc.Server
}

func newGRPCFixture(t *testing.T) *grpcFixture {
	t.Helper()
	database := setupDB(t)
	rdb := newRedis(t)
	bizLoc := service.ShanghaiLocation()
	txRunner := func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		return db.WithTx(ctx, database, fn)
	}
	prodSvc := product.NewService(product.Deps{
		Store: productstore.NewMySQLStore(database), RDB: rdb, Tx: txRunner, RegionDefault: 1, Loc: bizLoc,
	})
	cpnSvc := coupon.NewService(coupon.Deps{
		Store: couponstore.NewMySQLStore(database), RDB: rdb, Tx: txRunner, Loc: bizLoc, Now: time.Now,
		Catalog: prodSvc,
	})
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv, _ := internalgrpc.NewServer(internalgrpc.ServerDeps{
		ProdSvc: prodSvc, CouponSvc: cpnSvc, Validator: validator,
		JWTSecret: "it-secret", JWTSecretPrev: "it-secret-prev",
	})
	return &grpcFixture{database: database, prodSvc: prodSvc, cpnSvc: cpnSvc, grpcSrv: srv}
}

// dial 经 bufconn 拨号；caller 为空 = 不挂 caller 拦截器（裸客户端，测白名单拒绝）。
func (f *grpcFixture) dial(t *testing.T, caller string) productv1.ProductServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	go func() { _ = f.grpcSrv.Serve(lis) }()
	t.Cleanup(func() { f.grpcSrv.Stop() })

	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, s string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	if caller != "" {
		opts = append(opts, grpc.WithChainUnaryInterceptor(
			grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
				CallerService: caller, Downstream: "product-svc", Timeout: 3 * time.Second,
			})...,
		))
	}
	conn, err := grpc.NewClient("passthrough:///bufnet", opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return productv1.NewProductServiceClient(conn)
}

func statsToken(t *testing.T, role, secret string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken("u-1", role, 1, secret)
	require.NoError(t, err)
	return tok
}

// TestBufconn_CallerWhitelist 锁 §2.5 白名单：无 caller → PermissionDenied；order-svc/gateway 放行。
func TestBufconn_CallerWhitelist(t *testing.T) {
	testutil.ObserverLogger(t)
	f := newGRPCFixture(t)
	pid := seedProduct(t, f.prodSvc)
	var skuID string
	require.NoError(t, f.database.QueryRow("SELECT id FROM skus WHERE product_id = ? LIMIT 1", pid).Scan(&skuID))

	// 裸客户端（无 x-caller-service）→ PermissionDenied
	_, err := f.dial(t, "").GetSku(context.Background(), &productv1.GetSkuRequest{SkuId: skuID})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "白名单外拒绝")

	// order-svc 放行
	resp, err := f.dial(t, "order-svc").GetSku(context.Background(), &productv1.GetSkuRequest{SkuId: skuID})
	require.NoError(t, err)
	require.Equal(t, skuID, resp.SkuId)
	require.Equal(t, "bone-china", resp.Category)
}

// TestBufconn_StatsTransparentJWT 锁 GW6：gateway 透传 JWT——sales 通过 / customer 拒绝 / prev 密钥通过。
func TestBufconn_StatsTransparentJWT(t *testing.T) {
	testutil.ObserverLogger(t)
	f := newGRPCFixture(t)
	client := f.dial(t, "gateway")

	ctx := metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer "+statsToken(t, jwtx.RoleSales, "it-secret")))
	_, err := client.GetProductStats(ctx, &productv1.GetProductStatsRequest{})
	require.NoError(t, err, "sales 通过")

	ctx = metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer "+statsToken(t, jwtx.RoleCustomer, "it-secret")))
	_, err = client.GetProductStats(ctx, &productv1.GetProductStatsRequest{})
	require.Equal(t, codes.PermissionDenied, status.Code(err), "customer 拒绝")

	ctx = metadata.NewOutgoingContext(context.Background(),
		metadata.Pairs("authorization", "Bearer "+statsToken(t, jwtx.RoleAdmin, "it-secret-prev")))
	_, err = client.GetProductStats(ctx, &productv1.GetProductStatsRequest{})
	require.NoError(t, err, "prev 密钥轮换期旧 token 通过")
}
