//go:build integration

package certificate_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type trackingCertificateServer struct {
	ca.CertificateServiceServer
	verifyCalls int
}

func (s *trackingCertificateServer) VerifySignature(ctx context.Context, req *ca.VerifySignatureRequest) (*ca.VerifySignatureResponse, error) {
	s.verifyCalls++
	return s.CertificateServiceServer.VerifySignature(ctx, req)
}

func TestIntegration_CertificateNotFound_NoRetryNoCircuitCount(t *testing.T) {
	skipIfShort(t)
	svc, _, _, _ := integrationService(t)
	tracker := &trackingCertificateServer{CertificateServiceServer: svc}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	ca.RegisterCertificateServiceServer(srv, tracker)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	breaker := grpcx.NewCircuitBreaker("ca-svc-not-found-it", 3, time.Minute)
	interceptors := grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
		CallerService: "user-svc", Downstream: "ca-svc", Timeout: 3 * time.Second, MaxRetries: 2, Breaker: breaker,
	})
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpcx.ChainUnaryClient(interceptors...)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := ca.NewCertificateServiceClient(conn)
	ctx := grpcx.WithRetryable(context.Background())

	breaker.RecordFailure(ctx)
	breaker.RecordFailure(ctx)
	_, err = client.VerifySignature(ctx, &ca.VerifySignatureRequest{CertId: "CERT-not-found", DocumentHash: make([]byte, 32)})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, tracker.verifyCalls, "业务拒绝不得重试")
	assert.True(t, breaker.Allow(ctx), "两次既有失败后，非瞬态拒绝不得触发第三次计数或清零计数")

	breaker.RecordFailure(ctx)
	assert.False(t, breaker.Allow(ctx), "下一次真实瞬态失败才达到熔断阈值")
}
