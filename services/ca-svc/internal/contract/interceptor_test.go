package contract

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// 本文件（bufconn，无 build tag、随 -short 执行）验证与 main.go 同款装配：
// 同一 *grpc.Server 注册合同 + 证书双 service（ST4 / §4.5 抬头）、完整拦截器链
// （grpcx.NewServerUnaryInterceptors，白名单 [order-svc, user-svc]）、gRPC Health。

const bufSize = 1024 * 1024

// stubCertService 返回固定验签响应——证明同进程双 service 共 server（组件五 Step 1 ③）。
type stubCertService struct {
	ca.UnimplementedCertificateServiceServer
}

func (stubCertService) VerifySignature(context.Context, *ca.VerifySignatureRequest) (*ca.VerifySignatureResponse, error) {
	return &ca.VerifySignatureResponse{Valid: true}, nil
}

// newBufconnServer 装配与 main.go 同款拦截器链 + 双 service + health。
// 合同 service 预置一份命中合同，供白名单用例走业务响应路径。
func newBufconnServer(t *testing.T) *bufconn.Listener {
	t.Helper()
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			grpcx.NewServerUnaryInterceptors([]string{"order-svc", "user-svc"}, validator)...,
		),
	)

	store := &fakeContractStore{}
	presetContract(store, "order-bc", "cust-bc")
	ca.RegisterContractServiceServer(server, testService(store, nil, nil))
	ca.RegisterCertificateServiceServer(server, stubCertService{})
	health.RegisterGRPCHealth(server)

	lis := bufconn.Listen(bufSize)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	return lis
}

// bufconnDial 以 caller 身份建立连接；caller 为空时不挂身份注入拦截器（模拟无 caller 调用方）。
func bufconnDial(t *testing.T, lis *bufconn.Listener, caller string) *grpc.ClientConn {
	t.Helper()
	opts := []grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	if caller != "" {
		opts = append(opts, grpc.WithChainUnaryInterceptor(
			grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
				CallerService: caller,
				Downstream:    "ca-svc",
				Timeout:       3 * time.Second,
			})...))
	}
	conn, err := grpc.NewClient("passthrough:///bufnet", opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// TestBufconn_CallerWhitelist 覆盖 CA8 / §2.5：白名单 [order-svc, user-svc] 之外
// （含无 x-caller-service）一律 PermissionDenied。
func TestBufconn_CallerWhitelist(t *testing.T) {
	lis := newBufconnServer(t)

	tests := []struct {
		name   string
		caller string
		want   codes.Code
	}{
		{"无 x-caller-service → PermissionDenied", "", codes.PermissionDenied},
		{"gateway → PermissionDenied", "gateway", codes.PermissionDenied},
		{"order-svc → 业务响应", "order-svc", codes.OK},
		{"user-svc → 业务响应", "user-svc", codes.OK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := ca.NewContractServiceClient(bufconnDial(t, lis, tt.caller))
			res, err := client.ContractRender(context.Background(),
				renderReq("order-bc", "cust-bc", []string{"1.00"}, "1.00"))
			if tt.want == codes.OK {
				require.NoError(t, err)
				require.NotNil(t, res)
				assert.NotEmpty(t, res.ContractId)
			} else {
				require.Error(t, err)
				assert.Equal(t, tt.want, status.Code(err))
			}
		})
	}
}

// TestBufconn_Protovalidate 覆盖 G13 / P3：proto 注解经既有装配点（不重复装配）生效。
func TestBufconn_Protovalidate(t *testing.T) {
	lis := newBufconnServer(t)
	client := ca.NewContractServiceClient(bufconnDial(t, lis, "order-svc"))
	ctx := context.Background()

	t.Run("render 缺 unit_price（required）", func(t *testing.T) {
		req := renderReq("order-bc", "cust-bc", []string{"1.00"}, "1.00")
		req.Items[0].UnitPrice = nil
		_, err := client.ContractRender(ctx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("client_ip 非法（ip:true）", func(t *testing.T) {
		req := submitReq(t, "order-bc", "CERT-x", "x", []byte("sig"))
		req.ClientIp = "not-an-ip"
		_, err := client.SubmitSignature(ctx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("document_hash 长度 ≠ 32（len:32）", func(t *testing.T) {
		req := submitReq(t, "order-bc", "CERT-x", "x", []byte("sig"))
		req.DocumentHash = make([]byte, 16)
		_, err := client.SubmitSignature(ctx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("quality_standard=6（lte:5）", func(t *testing.T) {
		req := renderReq("order-bc", "cust-bc", []string{"1.00"}, "1.00")
		req.QualityStandard = 6
		_, err := client.ContractRender(ctx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("total_amount 超精度（金额 pattern）", func(t *testing.T) {
		req := renderReq("order-bc", "cust-bc", []string{"1.00"}, "1.00")
		req.TotalAmount = money("1.234")
		_, err := client.ContractRender(ctx, req)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

// TestBufconn_DualServiceSameServer 证明同一 server 上合同与证书 service 共存可达。
func TestBufconn_DualServiceSameServer(t *testing.T) {
	lis := newBufconnServer(t)
	certClient := ca.NewCertificateServiceClient(bufconnDial(t, lis, "order-svc"))

	res, err := certClient.VerifySignature(context.Background(), &ca.VerifySignatureRequest{
		CertId:       "CERT-x",
		DocumentHash: make([]byte, 32),
		Signature:    []byte("sig"),
	})
	require.NoError(t, err)
	assert.True(t, res.Valid)
}

// TestBufconn_HealthExempt 回归：不带 x-caller-service 调 gRPC Health → SERVING
// （ServiceAuthInterceptor 对 health 方法路径前缀豁免，否则 K8s gRPC 探针恒被拒）。
func TestBufconn_HealthExempt(t *testing.T) {
	lis := newBufconnServer(t)
	hc := healthpb.NewHealthClient(bufconnDial(t, lis, ""))

	res, err := hc.Check(context.Background(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, res.Status)
}
