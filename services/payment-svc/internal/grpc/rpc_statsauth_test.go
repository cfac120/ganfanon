package grpc

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// statsCtx 构造带 GW6 透传 JWT 的入站 metadata ctx（GC50：身份走 metadata，不入消息字段）。
func statsCtx(t *testing.T, role, secret string) context.Context {
	t.Helper()
	token, err := jwtx.GenerateAccessToken("U-op", role, 1, secret)
	require.NoError(t, err)
	return metadata.NewIncomingContext(t.Context(), metadata.Pairs(grpcx.MDKeyAuthorization, "Bearer "+token))
}

// TestRPC_StatsAuth — GetPaymentStats 方法入口第一行经 grpcx.StatsAuthenticator
// 执行 GW6 透传鉴权（PAY15 / GC50 / GW6）：缺 JWT / 异密钥 JWT / 非内部角色（customer）
// → PermissionDenied 且不进入业务（Store 零调用）；四个内部角色验签通过后进入业务层。
func TestRPC_StatsAuth(t *testing.T) {
	auth := grpcx.NewStatsAuthenticator("payment-svc", testJWTSecret, "", grpcx.StatsViewerRoles()...)
	st := newFakeStore()
	svc := newTestSvc(t, st, newFakeIdem())
	srv := NewPaymentServer(svc, auth)
	req := &paymentv1.GetPaymentStatsRequest{}

	t.Run("无 JWT → PermissionDenied 且 Store 零调用", func(t *testing.T) {
		_, err := srv.GetPaymentStats(t.Context(), req)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.False(t, st.statsCalled)
	})

	t.Run("异密钥签发的 JWT → PermissionDenied", func(t *testing.T) {
		_, err := srv.GetPaymentStats(statsCtx(t, jwtx.RoleAdmin, "another-secret-another-secret-another-1"), req)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.False(t, st.statsCalled)
	})

	t.Run("customer 角色 → PermissionDenied", func(t *testing.T) {
		_, err := srv.GetPaymentStats(statsCtx(t, jwtx.RoleCustomer, testJWTSecret), req)
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.False(t, st.statsCalled)
	})

	t.Run("四个内部角色进入业务层", func(t *testing.T) {
		for _, role := range grpcx.StatsViewerRoles() {
			resp, err := srv.GetPaymentStats(statsCtx(t, role, testJWTSecret), req)
			require.NoError(t, err, "role=%s", role)
			assert.NotNil(t, resp)
			assert.True(t, st.statsCalled, "role=%s 应越过鉴权进入业务", role)
		}
	})
}
