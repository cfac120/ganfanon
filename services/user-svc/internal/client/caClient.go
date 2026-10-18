// Package client 是 user-svc 对 ca-svc 的出站适配层。
//
// U0（实施计划 §4.2）：独立长连接 + 调用方身份注入（x-caller-service）+ 3s 超时
// + RetryInterceptor(2)（无 CB；requirements.md §4.1 调用方连接管理）。
// RetryInterceptor 仅对标记 grpcx.WithRetryable(ctx) 的只读调用（VerifySignature）生效；
// IssueCertificate / RevokeCertificate 不标记、永不重试。
// 服务层依赖 Client 接口，不依赖具体连接实现，便于 mock。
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

// Client 是 user-svc 使用的 ca-svc 出站接口（实施计划 §4.2 U0）。
type Client interface {
	// Issue 为 userID 签发证书，返回证书 ID 与签发后状态（取
	// IssueCertificateResponse.status 并映射为 users.cert_status 的 ENUM 字面值，
	// 签发即 active，CA2——调用方不硬编码「签发即 active」的推断，直接落库，U4）。
	Issue(ctx context.Context, userID, email, publicKeyPEM string) (certID string, status string, err error)
	Verify(ctx context.Context, certID string, docHash, signature []byte) (bool, string, error)
	Revoke(ctx context.Context, certID, reason string) (bool, error)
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
	// 客户端标准链经共享装配点（G11 层序：身份 → Timeout → Retry，无 CB——
	// requirements.md §4.1 调用方连接管理），不再手写各层参数。
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// OT3 client 侧：出站 span + traceparent 注入（传播器读 otelx 全局 W3C 设置）。
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithUnaryInterceptor(
			grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
				CallerService: "user-svc",
				Downstream:    "ca-svc",
				Timeout:       3 * time.Second,
				MaxRetries:    2,
			})...),
		),
	}, opts...)
	return grpc.NewClient(target, opts...)
}

// Issue 签发证书，返回证书 ID 与签发后状态（users.cert_status 字面值，CA2 / U4）。
func (c *grpcClient) Issue(ctx context.Context, userID, email, publicKeyPEM string) (string, string, error) {
	resp, err := c.cc.IssueCertificate(ctx, &cav1.IssueCertificateRequest{
		UserId:       userID,
		Email:        email,
		PublicKeyPem: publicKeyPEM,
	})
	if err != nil {
		return "", "", fmt.Errorf("ca client: issue certificate: %w", err)
	}
	status, err := certStatusToDB(resp.GetStatus())
	if err != nil {
		return "", "", err
	}
	return resp.GetCertId(), status, nil
}

// certStatusToDB 把 proto CertificateStatus 映射为 users.cert_status 的 ENUM
// 字面值（U1 / CA7 同取值域）。UNSPECIFIED 或未知值属响应契约破坏，fail-closed
// 返回错误——不回退硬编码 "active"（那正是 CA2 要求消除的调用方推断）。
func certStatusToDB(s cav1.CertificateStatus) (string, error) {
	switch s {
	case cav1.CertificateStatus_CERTIFICATE_STATUS_ACTIVE:
		return "active", nil
	case cav1.CertificateStatus_CERTIFICATE_STATUS_REVOKED:
		return "revoked", nil
	default:
		return "", fmt.Errorf("ca client: unexpected certificate status in IssueCertificate response: %s", s)
	}
}

// Verify 调验签（只读，可重试）：标记 WithRetryable，链上 RetryInterceptor 对瞬态错误重试 2 次。
// 错误透传：service 层经 status.Code 分支。
func (c *grpcClient) Verify(ctx context.Context, certID string, docHash, signature []byte) (bool, string, error) {
	ctx = grpcx.WithRetryable(ctx)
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
// 发起人不作入参（CA4）：proto 已 reserved operator_id，无终端用户身份通道——
// 管理员身份由 user-svc 自己的审计行以 operator_id 附加字段承载（U11 / L18）。
// 统一错误映射用 pkg/apperr.FromGRPCError，在 handler 层调用。
func (c *grpcClient) Revoke(ctx context.Context, certID, reason string) (bool, error) {
	resp, err := c.cc.RevokeCertificate(ctx, &cav1.RevokeCertificateRequest{
		CertId: certID,
		Reason: reason,
	})
	if err != nil {
		return false, err
	}
	return resp.Success, nil
}
