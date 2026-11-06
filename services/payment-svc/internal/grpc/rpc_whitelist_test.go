package grpc

import (
	"testing"

	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// TestRPC_Whitelist — 标准一元链的白名单（PAY10 / §二 2.5）：
// 无 caller 或非白名单 caller → PermissionDenied；白名单 [order-svc, gateway]
// 放行至业务层；健康探针（无 caller）经 /grpc.health.v1.Health/ 豁免认证且 SERVING。
func TestRPC_Whitelist(t *testing.T) {
	conn := startTestServer(t, nil)
	client := paymentv1.NewPaymentServiceClient(conn)
	healthClient := grpc_health_v1.NewHealthClient(conn)
	ctx := t.Context()

	t.Run("无 caller → PermissionDenied", func(t *testing.T) {
		_, err := client.CreatePayment(ctx, validCreateRequest())
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("非白名单 caller → PermissionDenied", func(t *testing.T) {
		_, err := client.CreatePayment(callerCtx(ctx, "mallory"), validCreateRequest())
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("白名单 caller 放行至业务层", func(t *testing.T) {
		for _, caller := range []string{"order-svc", "gateway"} {
			resp, err := client.CreatePayment(callerCtx(ctx, caller), validCreateRequest())
			// 业务已实现（组件④）：关键断言是已越过白名单并受理成功——不是 PermissionDenied。
			require.NoError(t, err, "caller=%s 应放行至业务层", caller)
			assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, resp.Status)
		}
	})

	t.Run("健康探针无 caller 豁免认证且 SERVING", func(t *testing.T) {
		resp, err := healthClient.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
		require.NoError(t, err)
		assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, resp.Status)
	})
}
