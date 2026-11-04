package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// statsFake 是仅统计方法可用的假 ProductService。
type statsFake struct {
	ProductService
}

func (statsFake) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (*product.ProductStatsResp, error) {
	return &product.ProductStatsResp{}, nil
}

func statsCtx(t *testing.T, token string) context.Context {
	t.Helper()
	md := metadata.New(map[string]string{"authorization": "Bearer " + token})
	return metadata.NewIncomingContext(t.Context(), md)
}

func signed(t *testing.T, role, secret string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken("u-1", role, 1, secret)
	require.NoError(t, err)
	return tok
}

// TestStatsAuth_MissingMetadata 锁 GW6 透传鉴权 fail-closed：无 authorization → PermissionDenied。
func TestStatsAuth_MissingMetadata(t *testing.T) {
	srv := newProductServiceServer(statsFake{}, "secret", "")
	_, err := srv.GetProductStats(t.Context(), &productv1.GetProductStatsRequest{})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsAuth_BadJWT 锁坏 token → PermissionDenied。
func TestStatsAuth_BadJWT(t *testing.T) {
	srv := newProductServiceServer(statsFake{}, "secret", "")
	_, err := srv.GetProductStats(statsCtx(t, "garbage"), &productv1.GetProductStatsRequest{})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsAuth_CustomerRejected 锁角色门禁：customer 不在统计角色集 → PermissionDenied（GW6）。
func TestStatsAuth_CustomerRejected(t *testing.T) {
	srv := newProductServiceServer(statsFake{}, "secret", "")
	_, err := srv.GetProductStats(statsCtx(t, signed(t, jwtx.RoleCustomer, "secret")), &productv1.GetProductStatsRequest{})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsAuth_SalesAllowed 锁统计角色集放行（sales 是四角色之一）。
func TestStatsAuth_SalesAllowed(t *testing.T) {
	srv := newProductServiceServer(statsFake{}, "secret", "")
	resp, err := srv.GetProductStats(statsCtx(t, signed(t, jwtx.RoleSales, "secret")), &productv1.GetProductStatsRequest{})
	require.NoError(t, err)
	require.NotNil(t, resp)
}

// TestStatsAuth_PrevSecretRotation 锁 J12 双密钥轮换：prev secret 签的旧 token 仍通过。
func TestStatsAuth_PrevSecretRotation(t *testing.T) {
	srv := newProductServiceServer(statsFake{}, "new-secret", "old-secret")
	_, err := srv.GetProductStats(statsCtx(t, signed(t, jwtx.RoleAdmin, "old-secret")), &productv1.GetProductStatsRequest{})
	require.NoError(t, err)
}
