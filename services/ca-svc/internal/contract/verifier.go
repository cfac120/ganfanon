package contract

import (
	"context"

	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
)

// 窄接口（由消费方定义，Go 惯用法：接口定义在使用处）：
// 合同模块对证书模块只依赖两个能力——按 cert_id 读记录（归属校验，CT3 ④）与
// 进程内验签（CA3 四段判定，CT3 ⑥）。证书模块的 *certificate.mysqlStore 与
// *certificate.Service 天然满足两接口，main.go 直接传入、无需适配器（计划组件六）。

// CertFinder 按 cert_id 查询证书记录（未找到返回 (nil, nil)，同证书模块 FindByCertID 范式）。
type CertFinder interface {
	FindByCertID(ctx context.Context, certID string) (*certificate.CertRecord, error)
}

// SignatureVerifier 进程内调用证书模块验签（本模块不作为 gRPC 调用方，CT2 抬头）。
type SignatureVerifier interface {
	VerifySignature(ctx context.Context, req *ca.VerifySignatureRequest) (*ca.VerifySignatureResponse, error)
}
