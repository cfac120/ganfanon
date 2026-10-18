package client_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// fakeCAService 模拟 ca-svc 服务端：记录收到的调用方身份，
// 缺 x-caller-service 时按 ca-svc CA8 的语义返 PermissionDenied。
type fakeCAService struct {
	ca.UnimplementedCertificateServiceServer
	caller chan string
	// deadline 记录服务端收到请求时 ctx 的 deadline（客户端 TimeoutInterceptor
	// 注入的超时经 wire 传播到服务端）。为 nil 时不记录。
	deadline chan time.Time
}

func (f *fakeCAService) IssueCertificate(ctx context.Context, _ *ca.IssueCertificateRequest) (*ca.IssueCertificateResponse, error) {
	caller := ""
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get(grpcx.MDKeyCallerService); len(vals) > 0 {
			caller = vals[0]
		}
	}
	f.caller <- caller
	if f.deadline != nil {
		if d, ok := ctx.Deadline(); ok {
			f.deadline <- d
		}
	}
	if caller == "" {
		return nil, status.Error(codes.PermissionDenied, "unknown caller")
	}
	return &ca.IssueCertificateResponse{
		CertId: "cert-123",
		Status: ca.CertificateStatus_CERTIFICATE_STATUS_ACTIVE,
	}, nil
}

func (f *fakeCAService) RevokeCertificate(ctx context.Context, _ *ca.RevokeCertificateRequest) (*ca.RevokeCertificateResponse, error) {
	return nil, status.Error(codes.NotFound, "fake-ca: certificate not found")
}

// newTestClient 起一个 bufconn fake ca-svc 并返回经 NewCAConn 装配的 Client。
// 走生产构造函数（拦截器链真实装配），仅 dialer 由测试注入以路由到 bufconn。
func newTestClient(t *testing.T, fake *fakeCAService) client.Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ca.RegisterCertificateServiceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := client.NewCAConn("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return client.NewClient(conn)
}

// TestIssue_MetadataContainsCaller 回归防护：出站请求必须带 x-caller-service=user-svc。
// 不注入调用方身份，ca-svc CA8 会返 PermissionDenied。
func TestIssue_MetadataContainsCaller(t *testing.T) {
	// Arrange：bufconn 内存连接起 fake ca-svc
	fake := &fakeCAService{caller: make(chan string, 1)}
	c := newTestClient(t, fake)

	// Act
	certID, certStatus, err := c.Issue(context.Background(), "user-1", "buyer@example.com", "-----BEGIN PUBLIC KEY-----")

	// Assert
	require.NoError(t, err, "缺 x-caller-service 时 fake server 按 CA8 返 PermissionDenied")
	assert.Equal(t, "user-svc", <-fake.caller, "出站 metadata 必须注入调用方身份")
	assert.Equal(t, "cert-123", certID)
	assert.Equal(t, "active", certStatus, "status 取响应映射值（users.cert_status 字面值，CA2 / U4）")
}

// TestIssue_StatusMapping 断言响应 status 经映射落 users.cert_status 字面值，
// 而非调用方硬编码（CA2「免于硬编码签发即 active 的推断」的落地）。
func TestIssue_StatusMapping(t *testing.T) {
	fake := &fakeCAService{caller: make(chan string, 1)}
	c := newTestClient(t, fake)

	_, certStatus, err := c.Issue(context.Background(), "user-1", "buyer@example.com", "-----BEGIN PUBLIC KEY-----")
	require.NoError(t, err)
	assert.Equal(t, "active", certStatus)
}

// TestIssue_DeadlineApplied 断言出站调用携带 3s deadline。
// 调用方 ctx 不可变（拦截器只能创建派生 ctx），故断言点取服务端收到的
// deadline——grpc-go 经 wire（grpc-timeout）传播到服务端 handler ctx。
func TestIssue_DeadlineApplied(t *testing.T) {
	// Arrange
	fake := &fakeCAService{caller: make(chan string, 1), deadline: make(chan time.Time, 1)}
	c := newTestClient(t, fake)

	// Act
	_, _, err := c.Issue(context.Background(), "user-1", "buyer@example.com", "-----BEGIN PUBLIC KEY-----")
	require.NoError(t, err)

	// Assert：服务端收到的 deadline ≈ 调用时刻 + 3s
	d := <-fake.deadline
	assert.WithinDuration(t, time.Now().Add(3*time.Second), d, 100*time.Millisecond)
}

// TestRevoke_Mapping 断言 status.NotFound 透传不被包装：
// 调用方经 status.Code 仍能拿到原始状态码，service 层据此分支（404/补偿语义）。
func TestRevoke_Mapping(t *testing.T) {
	// Arrange
	fake := &fakeCAService{caller: make(chan string, 1)}
	c := newTestClient(t, fake)

	// Act
	ok, err := c.Revoke(context.Background(), "cert-123", "test")

	// Assert
	assert.False(t, ok)
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}
