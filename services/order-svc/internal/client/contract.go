package client

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// caChainOpt §一弹性表 ca-svc 合同路径行（G14）：Timeout 5s、MaxRetries 2、
// 唯一独立熔断实例（连续失败 5 次 → 熔断 30s；四方法均幂等可重试）。
// breaker 在 NewCAConn 构造时创建一次，不得按调用重建。
func caChainOpt() grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "order-svc",
		Downstream:    "ca-svc",
		Timeout:       5 * time.Second,
		MaxRetries:    2,
		Breaker:       grpcx.NewCircuitBreaker("ca-svc", 5, 30*time.Second),
	}
}

// NewCAConn 创建到 ca-svc 的独立物理连接（组件⑨装配，四条之一）。
func NewCAConn(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(caChainOpt())...),
	}
	conn, err := grpc.NewClient(addr, append(defaults, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("ca client: dial: %w", err)
	}
	return conn, nil
}

// ContractClient ca-svc 合同模块四方法窄端口（CR4 ④ / CR5 / OR7 / OR19）。
type ContractClient struct {
	client cav1.ContractServiceClient
}

// NewContractClient 由连接构造生产客户端。
func NewContractClient(conn *grpc.ClientConn) *ContractClient {
	return newContractClient(cav1.NewContractServiceClient(conn))
}

func newContractClient(c cav1.ContractServiceClient) *ContractClient {
	return &ContractClient{client: c}
}

// ContractRender 合同 HTML 渲染（order_id 幂等；可重试）。
func (c *ContractClient) ContractRender(ctx context.Context, req *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*cav1.ContractRenderResponse, error) {
		return c.client.ContractRender(ctx, req)
	})
}

// SubmitSignature 提交签名（order_id 幂等；可重试；verified=false 携 reason 自由文本）。
func (c *ContractClient) SubmitSignature(ctx context.Context, req *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*cav1.SubmitSignatureResponse, error) {
		return c.client.SubmitSignature(ctx, req)
	})
}

// VoidContract 作废合同（幂等；NotFound = 无合同空操作，由 service 判定）。
func (c *ContractClient) VoidContract(ctx context.Context, req *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*cav1.VoidContractResponse, error) {
		return c.client.VoidContract(ctx, req)
	})
}

// GetContractStatus 合同状态查询（只读；不在推进热路径——本地 contract_signed_at 为判据）。
func (c *ContractClient) GetContractStatus(ctx context.Context, req *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*cav1.GetContractStatusResponse, error) {
		return c.client.GetContractStatus(ctx, req)
	})
}
