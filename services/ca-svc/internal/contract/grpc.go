package contract

import (
	"context"
	"errors"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Service 实现 proto 定义的 ContractServiceServer 接口（四方法）。
// 嵌入 UnimplementedContractServiceServer 保证向前兼容：proto 新增 RPC 不会导致编译错误。
//
// 职责边界（GC25）：本文件是入站薄壳——参数已由既有拦截器链的 protovalidate 校验
// （G6 / P3，不重复装配），壳只做预算检查（仅 SubmitSignature）、领域委托、
// 错误码映射（mapDomainErr）与响应组装；领域流程在 service.go（组件四）。
type Service struct {
	ca.UnimplementedContractServiceServer
	store      Store
	certFinder CertFinder
	verifier   SignatureVerifier
	masterKey  []byte
	withTx     TxFunc
	// maxContentBytes 是渲染产物的体积闸门（CT2）：构造时取登记值
	// defaultMaxContractContentBytes，本包单测直接改字段覆盖超限分支
	// （不用包级可变 var：并行用例下即成数据竞争）。
	maxContentBytes int
}

// NewService 创建 Service 实例，所有依赖由外部注入（位置参数，对齐证书模块范式）。
// masterKey 为 CT4 ③ 的 IP 摘要 HKDF 密钥源（与证书模块加密同一密钥，CA_MASTER_KEY）。
func NewService(store Store, certFinder CertFinder, verifier SignatureVerifier, masterKey []byte, withTx TxFunc) *Service {
	return &Service{
		store:           store,
		certFinder:      certFinder,
		verifier:        verifier,
		masterKey:       masterKey,
		withTx:          withTx,
		maxContentBytes: defaultMaxContractContentBytes,
	}
}

// =============================================================================
// gRPC 入站壳
// =============================================================================

// 壳→映射器的方法标识（MR112）：mapDomainErr 的 NotFound 分支按此分流，
// 裸字面量双处维护会在改名单时静默丢失语义。
const (
	methodRender = "render"
	methodSubmit = "submit"
	methodVoid   = "void"
	methodStatus = "status"
)

// ContractRender 渲染合同（CT2）。以 order_id 幂等：命中既有行返回既有内容（领域层实现）。
func (s *Service) ContractRender(ctx context.Context, req *ca.ContractRenderRequest) (*ca.ContractRenderResponse, error) {
	res, err := s.render(ctx, req)
	if err != nil {
		return nil, mapDomainErr(ctx, methodRender, err)
	}
	return res, nil
}

// SubmitSignature 提交签名（CT3）。预算检查属传输层壳、最先执行（§4.5 超时传播注）——
// 先于重放 / hash 比对 / 状态前置 / 证书归属三步（CT8 的「重放优先」指那三步内部的顺序）。
func (s *Service) SubmitSignature(ctx context.Context, req *ca.SubmitSignatureRequest) (*ca.SubmitSignatureResponse, error) {
	// ctx 已携 deadline 且剩余 ≤ 0 → 直接 DeadlineExceeded，不进验签、不落库、不查重放、不落审计。
	// 不新建子 context.WithTimeout——G2 的 min(existing, configured) 语义下包一层只会把同一 deadline 算两遍。
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 0 {
		return nil, status.Error(codes.DeadlineExceeded, "ca-svc: deadline exceeded before signature processing")
	}
	res, err := s.submit(ctx, req)
	if err != nil {
		return nil, mapDomainErr(ctx, methodSubmit, err)
	}
	return res, nil
}

// VoidContract 作废合同（CT6）。以 order_id 定位，幂等语义在领域层实现。
func (s *Service) VoidContract(ctx context.Context, req *ca.VoidContractRequest) (*ca.VoidContractResponse, error) {
	res, err := s.void(ctx, req)
	if err != nil {
		return nil, mapDomainErr(ctx, methodVoid, err)
	}
	return res, nil
}

// GetContractStatus 查询合同状态（CT10，只读）。
func (s *Service) GetContractStatus(ctx context.Context, req *ca.GetContractStatusRequest) (*ca.GetContractStatusResponse, error) {
	res, err := s.getStatus(ctx, req)
	if err != nil {
		return nil, mapDomainErr(ctx, methodStatus, err)
	}
	return res, nil
}

// =============================================================================
// 错误码映射与纯函数（本文件单测面）
// =============================================================================

// mapDomainErr 将领域错误哨兵映射为 gRPC 状态码——计划组件三错误映射表为唯一口径。
// WARN 在领域分支处落（组件四），壳只做码映射；兜底分支例外：它意味着领域层
// 返回了一个未登记的错误（代码缺陷而非业务分支），必须先 WARN 留原始 err，
// 否则该错误只以一条无文本的 Internal 离开进程、无任何诊断面。
func mapDomainErr(ctx context.Context, method string, err error) error {
	if errors.Is(err, ErrDependency) {
		// 四方法统一：依赖层失败 → Unavailable（fail-closed，绝不伪装成 verified=false / InvalidArgument）
		return status.Error(codes.Unavailable, "ca-svc: contract dependency unavailable")
	}
	switch {
	case errors.Is(err, ErrContractNotFound):
		// 提交 → FailedPrecondition；作废 / 查询 → NotFound（order-svc 据此 404 / 继续取消编排）
		if method == methodVoid || method == methodStatus {
			return status.Error(codes.NotFound, "contract not found")
		}
		return status.Error(codes.FailedPrecondition, "contract not found")
	case errors.Is(err, ErrCertNotFound):
		// 证书记录不存在（submit 归属校验）：与 CA3 ① 记录不存在分支同码，
		// 独立哨兵避免与合同缺席共用语义
		return status.Error(codes.FailedPrecondition, "certificate not found")
	case errors.Is(err, ErrContractVoided):
		return status.Error(codes.FailedPrecondition, "contract voided")
	case errors.Is(err, ErrHashMismatch):
		return status.Error(codes.InvalidArgument, "document hash mismatch")
	case errors.Is(err, ErrCertOwnerMismatch):
		return status.Error(codes.PermissionDenied, "certificate owner mismatch")
	case errors.Is(err, ErrSignedNoSignature):
		return status.Error(codes.FailedPrecondition, "contract signed without signature")
	case errors.Is(err, ErrStoredHashMismatch):
		return status.Error(codes.Internal, "stored contract hash mismatch")
	case errors.Is(err, ErrAmountInconsistent):
		return status.Error(codes.InvalidArgument, "contract amount inconsistent")
	case errors.Is(err, ErrContentTooLarge):
		return status.Error(codes.FailedPrecondition, "contract content too large")
	default:
		logger.LFromContext(ctx).Error("mapDomainErr: unmapped contract error",
			zap.String("method", method),
			zap.Error(err),
		)
		return status.Error(codes.Internal, "ca-svc: unexpected contract error")
	}
}

// contractStatusToProto 将库内状态字面量映射为 proto ContractStatus 枚举（2/3/4，CT5）。
// 1 号与 "DRAFT" 已 reserved 不复用；未知值为防御分支（正常写入不可达）→ UNSPECIFIED + WARN。
// log 由调用方传入（携带 ctx trace_id，不用全局 logger.L()：防御分支的留痕必须在请求链路上）。
func contractStatusToProto(log *zap.Logger, status string) ca.ContractStatus {
	switch status {
	case statusGenerated:
		return ca.ContractStatus_CONTRACT_STATUS_GENERATED
	case statusSigned:
		return ca.ContractStatus_CONTRACT_STATUS_SIGNED
	case statusVoided:
		return ca.ContractStatus_CONTRACT_STATUS_VOIDED
	default:
		log.Warn("contractStatusToProto: unknown contract status", zap.String("status", status))
		return ca.ContractStatus_CONTRACT_STATUS_UNSPECIFIED
	}
}

// tsProto 将可空时间指针转换为 protobuf Timestamp；nil → nil（CT10 可空出参口径）。
func tsProto(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}
