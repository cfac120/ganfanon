package contract

import "errors"

// 领域错误哨兵：组件四的领域方法（render / submit / void / getStatus）返回，
// 组件三的壳经 mapDomainErr 映射为 gRPC 状态码（错误映射表为唯一口径）。
// 错误码一律 status.Error(codes.X) 直映（对齐证书模块范式，CT2 抬头）——
// 本模块为纯 gRPC 被调方，不引入 pkg/apperr 哨兵；E7 的 gRPC→REST 映射由调用方承担。
var (
	// ErrContractNotFound 表示按 order_id 未找到合同记录（提交/作废/查询分支各异，见映射表）。
	ErrContractNotFound = errors.New("contract: not found")

	// ErrCertNotFound 表示归属校验时证书记录不存在（CT3 ④ 前置）。独立哨兵：与合同缺席
	// （ErrContractNotFound）语义不同源，不共用；映射同码 FailedPrecondition（与 CA3 ① 同码）。
	ErrCertNotFound = errors.New("contract: cert not found")

	// ErrContractVoided 表示合同已作废（渲染与签章拒绝；作废本身对 voided 幂等成功、不产生本错误）。
	ErrContractVoided = errors.New("contract: voided")

	// ErrHashMismatch 表示客户端提交的 document_hash 与库内 content 重算值不等（CT3 ②）。
	ErrHashMismatch = errors.New("contract: hash mismatch")

	// ErrCertOwnerMismatch 表示证书记录的 user_id 与合同 customer_id 不符（CT3 ④）。
	ErrCertOwnerMismatch = errors.New("contract: cert owner mismatch")

	// ErrSignedNoSignature 表示 contracts.status='signed' 但 signatures 无行（CT3 ① 服务端不一致，
	// 同一事务写入下正常不可达，只可能来自外部篡改——不得补写签名）。
	ErrSignedNoSignature = errors.New("contract: signed without signature")

	// ErrStoredHashMismatch 表示库内 content 重算哈希与 document_hash 列不等（CT3 ② 服务端不一致，
	// 不得返 hash_mismatch / InvalidArgument——那会把服务端数据损坏误报成客户端提错哈希）。
	ErrStoredHashMismatch = errors.New("contract: stored hash mismatch")

	// ErrAmountInconsistent 表示 discount = Σ subtotal − total_amount < 0（CT2 金额链不自洽）。
	ErrAmountInconsistent = errors.New("contract: amount inconsistent")

	// ErrContentTooLarge 表示渲染产物超过 2MB 闸门（CT2「服务端保证 content ≤ 2MB」）。
	ErrContentTooLarge = errors.New("contract: content too large")

	// ErrDependency 表示 MySQL 等依赖层失败（store / verifier 错误经 %w 包装）。
	// 统一映射 Unavailable（fail-closed，CT3 抬头「依赖故障的返回码（四方法统一）」）——
	// 绝不伪装成 verified=false / InvalidArgument 或其他业务否定。
	ErrDependency = errors.New("contract: dependency failure")
)
