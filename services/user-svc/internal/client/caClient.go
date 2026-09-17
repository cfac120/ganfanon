// Package client 是 user-svc 对 ca-svc 的出站适配层。
//
// U0（实施计划 §4.2）：独立长连接 + 调用方身份注入（x-caller-service）+ 3s 超时，
// 无重试无熔断（requirements.md §4.1 调用方连接管理）。
// 服务层依赖 Client 接口，不依赖具体连接实现，便于 mock。
package client

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Client 是 user-svc 使用的 ca-svc 出站接口（实施计划 §4.2 U0）。
type Client interface {
	// Issue 为 userID 签发证书，返回证书 ID。
	Issue(ctx context.Context, userID, email, publicKeyPEM string) (string, error)
	Verify(ctx context.Context, certID string, docHash, signature []byte) (bool, string, error)
	Revoke(ctx context.Context, certID, reason, operatorID string) (bool, error)
}

// grpcClient 包装生成的 CertificateServiceClient，完成领域类型 ↔ proto 转换。
type grpcClient struct {
	cc cav1.CertificateServiceClient
}

// NewClient 将已建立的 gRPC 连接包装为 Client。
func NewClient(conn grpc.ClientConnInterface) Client {
	return &grpcClient{cc: cav1.NewCertificateServiceClient(conn)}
}

// NewCAConn 建立到 ca-svc 的长连接，调用方身份由拦截器自动注入。
// opts 供测试注入 bufconn dialer 等；生产调用只传 target。
func NewCAConn(target string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(
			grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("user-svc"), grpcx.TimeoutInterceptor(3*time.Second)),
		),
	}, opts...)
	return grpc.NewClient(target, opts...)
}

// Issue 签发证书，返回证书 ID。
func (c *grpcClient) Issue(ctx context.Context, userID, email, publicKeyPEM string) (string, error) {
	resp, err := c.cc.IssueCertificate(ctx, &cav1.IssueCertificateRequest{
		UserId:       userID,
		Email:        email,
		PublicKeyPem: publicKeyPEM,
	})
	if err != nil {
		return "", fmt.Errorf("ca client: issue certificate: %w", err)
	}
	return resp.GetCertId(), nil
}

// Verify 调试验签。错误透传：service 层经 status.Code 分支。
func (c *grpcClient) Verify(ctx context.Context, certID string, docHash, signature []byte) (bool, string, error) {
	resp, err := c.cc.VerifySignature(ctx, &cav1.VerifySignatureRequest{
		CertId:       certID,
		DocumentHash: docHash,
		Signature:    signature,
	})
	if err != nil {
		return false, "", err
	}
	return resp.Valid, resp.Reason, nil
}

// Revoke 吊销证书。错误透传（不包装）：NotFound 是 service 层的分支条件
// （补偿幂等判定 / 404 映射），出站适配层不翻译错误语义。
// 统一错误映射用 pkg/apperr.FromGRPCError，在 handler 层调用。
func (c *grpcClient) Revoke(ctx context.Context, certID, reason, operatorID string) (bool, error) {
	resp, err := c.cc.RevokeCertificate(ctx, &cav1.RevokeCertificateRequest{
		CertId:     certID,
		Reason:     reason,
		OperatorId: operatorID,
	})
	if err != nil {
		return false, err
	}
	return resp.Success, nil
}
