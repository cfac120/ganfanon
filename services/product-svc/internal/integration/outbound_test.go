//go:build integration
// +build integration

package integration_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/cfac120/ganfanon/services/product-svc/internal/client"
)

// fakeUserServer 断言 caller metadata 并控制失败次数（重试上限验证）。
type fakeUserServer struct {
	userv1.UnimplementedUserServiceServer
	callers  []string
	failures atomic.Int32
	limit    int32
}

func (f *fakeUserServer) ListUserIDsByRole(ctx context.Context, in *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	for _, v := range md.Get("x-caller-service") {
		f.callers = append(f.callers, v)
	}
	if f.failures.Add(1) <= f.limit {
		return nil, status.Error(codes.Unavailable, "flaky")
	}
	return &userv1.ListUserIDsByRoleResponse{UserIds: []string{"c-1"}}, nil
}

// TestOutboundUserCallerMetadataAndRetry 锁出站契约：x-caller-service=product-svc、
// 瞬态错误经 WithRetryable 重试（上限 2 次）后成功。
func TestOutboundUserCallerMetadataAndRetry(t *testing.T) {
	fake := &fakeUserServer{limit: 2} // 前 2 次失败，第 3 次成功（重试 2 次 = 共 3 次调用）
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	userv1.RegisterUserServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := client.NewUserConn("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, s string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	uc := client.NewUserClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctx = grpcx.WithRetryable(ctx)
	ids, err := uc.ListUserIDsByRole(ctx, "customer", 0)
	require.NoError(t, err)
	require.Equal(t, []string{"c-1"}, ids)
	require.Len(t, fake.callers, 3, "重试 2 次 = 共 3 次调用（§一 弹性表 MaxRetries 2）")
	for _, c := range fake.callers {
		require.Equal(t, "product-svc", c, "caller metadata 恒为 product-svc")
	}
}
