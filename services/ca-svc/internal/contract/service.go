package contract

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"math/big"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// 本文件承载四条主流程（组件四）：错误一律返回 errors.go 哨兵（依赖层错误经
// ErrDependency 包装）；全部审计落点在本层（CT7 审计表为唯一口径——user_id：渲染 /
// 签章取 req.CustomerId、作废记 `-`；GetContractStatus 无审计）。WARN 落点随领域分支
// （组件三的壳只做码映射）。

// =============================================================================
// ContractRender（CT2）
// =============================================================================

// render 渲染合同主流程：幂等命中 → discount 派生 → 模板渲染 → 2MB 闸门 → 落库。
func (s *Service) render(ctx context.Context, req *ca.ContractRenderRequest) (*ca.ContractRenderResponse, error) {
	log := logger.LFromContext(ctx)

	// 幂等 = 命中既有行返回既有值（CT2）：不重渲染、不覆盖、不重复审计
	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find contract: %v", ErrDependency, err)
	}
	if record != nil {
		if record.Status == StatusVoided {
			// CT7 2026-10-20 登记：voided 命中既有行 → FailedPrecondition + 审计 rejected
			logger.AuditFailure(log, req.CustomerId, "contract_render", "contract:"+record.ID, "rejected")
			return nil, ErrContractVoided
		}
		return &ca.ContractRenderResponse{
			ContractId:   record.ID,
			HtmlContent:  record.Content,
			DocumentHash: record.DocumentHash,
		}, nil
	}

	// 首渲：discount = Σ items[].subtotal − total_amount（CT2 唯一源；负值即金额链不自洽）
	total, err := parseAmount(req.GetTotalAmount().GetAmount())
	if err != nil {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: parse total amount: %v", ErrDependency, err)
	}
	discount, err := discountAmount(req.Items, total)
	if err != nil {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "rejected")
		return nil, err
	}
	deposit, balance := depositAndBalance(total)

	content, err := s.buildContractContent(req, total, discount, deposit, balance)
	if err != nil {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, err
	}

	// 2MB 闸门（CT2「服务端保证 content ≤ 2MB」→ FailedPrecondition）
	if len(content) > maxContractContentBytes {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, ErrContentTooLarge
	}

	// 落库 generated（CT2）；对外 ID 应用层生成（GC27）
	now := time.Now()
	record = &ContractRecord{
		ID:           uuid.NewString(),
		OrderID:      req.OrderId,
		CustomerID:   req.CustomerId,
		Status:       StatusGenerated,
		Content:      content,
		DocumentHash: sha256Hex([]byte(content)),
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.store.CreateContract(ctx, record); err != nil {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: create contract: %v", ErrDependency, err)
	}

	logger.Audit(log, req.CustomerId, "contract_render", "contract:"+record.ID, "success")
	return &ca.ContractRenderResponse{
		ContractId:   record.ID,
		HtmlContent:  content,
		DocumentHash: record.DocumentHash,
	}, nil
}

// buildContractContent 组装渲染视图并执行模板；返回的字节串即 canonical_text（CT2 逐字节原文）。
func (s *Service) buildContractContent(req *ca.ContractRenderRequest, total, discount, deposit, balance *big.Rat) (string, error) {
	items := make([]contractItemView, len(req.Items))
	for i, it := range req.Items {
		unit, err := parseAmount(it.GetUnitPrice().GetAmount())
		if err != nil {
			return "", fmt.Errorf("%w: parse unit price: %v", ErrDependency, err)
		}
		sub, err := parseAmount(it.GetSubtotal().GetAmount())
		if err != nil {
			return "", fmt.Errorf("%w: parse subtotal: %v", ErrDependency, err)
		}
		items[i] = contractItemView{
			ProductName:   it.GetProductName(),
			Specification: it.GetSpecification(),
			Quantity:      it.GetQuantity(),
			UnitPrice:     formatMoney(unit),
			Subtotal:      formatMoney(sub),
		}
	}

	// 质量等级名称取共享枚举（common.v1.QualityStandard_name 唯一源，CT2）——
	// 取值 0–5 全覆盖、经 protovalidate lte:5 校验后查表不可能 miss，不设 fallback（YAGNI）。
	view := contractView{
		SellerLegalName: template.HTML(SellerLegalName),
		PaymentTerms:    template.HTML(PaymentTerms),
		DeliveryTerms:   template.HTML(DeliveryTerms),
		BuyerName:       req.GetBuyer().GetName(),
		BuyerAddress:    req.GetBuyer().GetAddress(),
		SalesName:       req.GetSalesName(),
		// contract_date 渲染为 UTC 日期部分（CT2 2026-10-19 登记口径：字段语义为订单创建
		// 自然日〔Asia/Shanghai〕的 UTC 零点，取 UTC 日部分即该自然日）
		ContractDate:    req.GetContractDate().AsTime().UTC().Format("2006-01-02"),
		Items:           items,
		Discount:        formatMoney(discount),
		TotalAmount:     formatMoney(total),
		Deposit:         formatMoney(deposit),
		Balance:         formatMoney(balance),
		QualityStandard: commonv1.QualityStandard_name[int32(req.GetQualityStandard())],
	}

	return executeContractTemplate(view)
}

// =============================================================================
// SubmitSignature（CT3 / CT8）
// =============================================================================

// replayOutcome 是签章事务闭包的内部信号：并发窗口内另一请求已完成签章，
// 事务回滚后按 CT8 幂等返回既有签名数据（不落审计）。
type replayOutcome struct {
	sig *SignatureRecord // nil = 回滚后需非事务读回（InsertSignatureTx 1062 分支）
}

func (replayOutcome) Error() string { return "contract: signature replay in transaction" }

// statusChangedOutcome 是签章事务闭包的内部信号：MarkSignedTx 的 CAS 未命中
// （并发窗口内合同状态已变）。分类必须在回滚后用非事务新读执行——
// REPEATABLE READ 下事务内一致读看到的是事务开始时的快照，重读仍会是旧状态
// （集成测试 TestIntegration_ConcurrentSignSingleRow 实证：「still generated after
// failed CAS」即为事务内重读撞上旧快照）。
type statusChangedOutcome struct{}

func (statusChangedOutcome) Error() string { return "contract: contract status changed concurrently" }

// submit 签章主流程（CT3 步骤序固定）：重放 → hash 比对 → 状态前置（含两类服务端不一致）→
// 证书归属 → 进程内验签 → valid=true 时同一事务 contracts → signed + signatures 一行。
// 预算检查在组件三的壳层（传输层），不在本流程内。
func (s *Service) submit(ctx context.Context, req *ca.SubmitSignatureRequest) (*ca.SubmitSignatureResponse, error) {
	log := logger.LFromContext(ctx)

	// ② 重放优先（CT8）：命中既有签名行 → 返回既有签名数据、不回写、不落审计，
	// 且必须先于 hash / 状态前置 / 证书归属三步
	existing, err := s.store.FindSignatureByOrderID(ctx, req.OrderId)
	if err != nil {
		// 合同行尚未读到、无属主可取 → user_id 记 `-`（L26 第三情形）
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find signature: %v", ErrDependency, err)
	}
	if existing != nil {
		return &ca.SubmitSignatureResponse{
			Verified:    true,
			SignatureId: existing.ID,
			Timestamp:   tsProto(&existing.SignedAt),
		}, nil
	}

	// ③ hash 比对：重算输入为库内 contracts.content 本身（CT2 的 content 即 canonical_text
	// 逐字节原文，不得重渲染）；不等即拒、不落库、不验签
	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find contract: %v", ErrDependency, err)
	}
	if record == nil {
		// 合同记录缺席：无属主可取 → `-`（L26 第三情形）
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	}

	// 审计 user_id = 合同行 customer_id（CT7 语义：签章者即合同客户——CT3 ④ 归属校验
	// 强制 cert.user_id == contract.customer_id；SubmitSignatureRequest 无 customer_id
	// 字段，本行是唯一可达取值源。CT7 现措辞「请求内 customer_id」引用 CT3 不成立，
	// 待人工回写需求文档）。
	auditUser := record.CustomerID

	contentHash := sha256Hex([]byte(record.Content))
	if contentHash != hex.EncodeToString(req.DocumentHash) {
		log.Warn("submit: document hash mismatch", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "hash_mismatch")
		return nil, ErrHashMismatch
	}

	// ④ 状态前置 generated（两类服务端不一致只可能来自外部篡改，正常写入不可达）
	switch record.Status {
	case StatusVoided:
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractVoided
	case StatusSigned:
		// CT3 ①：signed 但无签名行（重放分支已查过）→ FailedPrecondition + WARN，
		// 不得当作首次签章重写签名（否则补写出第二条签名、突破 order_id UNIQUE）
		log.Warn("submit: contract signed without signature row", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrSignedNoSignature
	}
	if contentHash != record.DocumentHash {
		// CT3 ②：库内 content 重算 ≠ document_hash 列 → Internal + WARN，
		// 不得返 hash_mismatch / InvalidArgument（会把服务端数据损坏误报成客户端提错哈希）
		log.Warn("submit: stored document_hash mismatch", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, ErrStoredHashMismatch
	}

	// ⑤ 证书归属：cert.user_id == contract.customer_id（CT3 ④）
	cert, err := s.certFinder.FindByCertID(ctx, req.CertId)
	if err != nil {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find certificate: %v", ErrDependency, err)
	}
	if cert == nil {
		// 证书记录不存在 → FailedPrecondition（与 CA3 ① 记录不存在分支同码），审计 rejected
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	}
	if cert.UserID != record.CustomerID {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "cert_owner_mismatch")
		return nil, ErrCertOwnerMismatch
	}

	// CT4 审计摘要先行（纯计算，先于事务；失败即防御分支——protovalidate ip:true 后不可达）
	ipDigest, err := ipDigestHMAC(s.masterKey, req.ClientIp)
	if err != nil {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: ip digest: %v", ErrDependency, err)
	}

	// ⑥ 进程内验签（CA3 四段；证书模块自动落 verify_cert 审计与 ca_signature_verifications_total）
	verifyRes, err := s.verifier.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       req.CertId,
		DocumentHash: req.DocumentHash,
		Signature:    req.Signature,
	})
	if err != nil {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: verify signature: %v", ErrDependency, err)
	}
	if !verifyRes.Valid {
		// OK + verified=false + reason 原值透传（CT3 登记：与 PR17 同口径，业务失败走状态字段）
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "signature_invalid")
		return &ca.SubmitSignatureResponse{
			Verified: false,
			Reason:   verifyRes.Reason,
		}, nil
	}

	// ⑦ valid=true → 同一事务 contracts generated→signed + 插入 signatures 行（CT3 ①）；
	// 落库值一律服务端计算（CT4）：document_hash 为服务端计算 hex、signature 为 base64
	// 标准编码无换行（CT1）、signed_ip 存明文真实 IP（CT4）
	signedAt := time.Now()
	sigID := uuid.NewString()
	sigRecord := &SignatureRecord{
		ID:           sigID,
		OrderID:      req.OrderId,
		CertID:       req.CertId,
		DocumentHash: contentHash,
		Signature:    base64.StdEncoding.EncodeToString(req.Signature),
		SignedIP:     req.ClientIp,
		SignedAt:     signedAt,
	}

	txErr := s.withTx(ctx, func(tx *sql.Tx) error {
		// 并发窗口防线：tx 内重查签名行（应用层防线；order_id UNIQUE 是数据库层权威判据）
		existing, txErr := s.store.FindSignatureByOrderIDTx(ctx, tx, req.OrderId)
		if txErr != nil {
			return fmt.Errorf("%w: find signature (tx): %v", ErrDependency, txErr)
		}
		if existing != nil {
			return replayOutcome{sig: existing}
		}

		if txErr := s.store.MarkSignedTx(ctx, tx, req.OrderId, signedAt); txErr != nil {
			if errors.Is(txErr, ErrStatusNotChanged) {
				// CAS 未命中：回滚后新读分类（见 statusChangedOutcome 注释）
				return statusChangedOutcome{}
			}
			return fmt.Errorf("%w: mark contract signed: %v", ErrDependency, txErr)
		}

		if txErr := s.store.InsertSignatureTx(ctx, tx, sigRecord); txErr != nil {
			if errors.Is(txErr, ErrDuplicateKey) {
				// 唯一索引兜底：并发插入竞态 → 回滚后读回、幂等返回既有
				return replayOutcome{}
			}
			return fmt.Errorf("%w: insert signature: %v", ErrDependency, txErr)
		}
		return nil
	})
	if txErr != nil {
		if _, ok := errors.AsType[statusChangedOutcome](txErr); ok {
			return s.classifyStatusChanged(ctx, log, req, auditUser)
		}
		if replay, ok := errors.AsType[replayOutcome](txErr); ok {
			existing := replay.sig
			if existing == nil {
				// 注意：必须用 `=` 写回外层 existing（`:=` 会遮蔽、块外仍为 nil）
				var rerr error
				existing, rerr = s.store.FindSignatureByOrderID(ctx, req.OrderId)
				if rerr != nil {
					logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
					return nil, fmt.Errorf("%w: re-read signature after rollback: %v", ErrDependency, rerr)
				}
				if existing == nil {
					logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
					return nil, fmt.Errorf("%w: signature missing after duplicate key rollback", ErrDependency)
				}
			}
			// 幂等返回既有（不落审计，同重放分支）
			return &ca.SubmitSignatureResponse{
				Verified:    true,
				SignatureId: existing.ID,
				Timestamp:   tsProto(&existing.SignedAt),
			}, nil
		}
		auditResult := "rejected"
		if errors.Is(txErr, ErrDependency) {
			auditResult = "failed"
			log.Error("submit: transaction failed",
				zap.String("order_id", req.OrderId),
				zap.Error(txErr),
			)
		}
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, auditResult)
		return nil, txErr
	}

	// CT7：signed 审计 + CT4 附加字段 ip_digest（hex，附于 result=signed 行）
	logger.AuditWithFields(log, auditUser, "sign_contract", "order:"+req.OrderId, "signed",
		zap.String("ip_digest", ipDigest))
	return &ca.SubmitSignatureResponse{
		Verified:    true,
		SignatureId: sigID,
		Timestamp:   timestamppb.New(signedAt),
	}, nil
}

// classifyStatusChanged 在签章事务回滚后以新鲜快照分类 CAS 未命中的并发结果
// （回滚后每条语句各自开新事务，一致读不再受旧快照影响）：
// 已 voided → 409 拒绝；已 signed 且有签名行 → CT8 幂等重放（不落审计）；
// 已 signed 无签名行 → CT3 ①；缺席 → 409；仍 generated → 服务端异常。
func (s *Service) classifyStatusChanged(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest, auditUser string) (*ca.SubmitSignatureResponse, error) {
	current, rerr := s.store.FindContractByOrderID(ctx, req.OrderId)
	if rerr != nil {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: re-read contract after CAS miss: %v", ErrDependency, rerr)
	}
	switch {
	case current == nil:
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	case current.Status == StatusVoided:
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractVoided
	case current.Status == StatusSigned:
		existing, rerr := s.store.FindSignatureByOrderID(ctx, req.OrderId)
		if rerr != nil {
			logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: re-read signature after CAS miss: %v", ErrDependency, rerr)
		}
		if existing != nil {
			// 并发签章的胜者已落库 → 幂等返回既有（不落审计，同重放分支）
			return &ca.SubmitSignatureResponse{
				Verified:    true,
				SignatureId: existing.ID,
				Timestamp:   tsProto(&existing.SignedAt),
			}, nil
		}
		log.Warn("submit: contract signed without signature row", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrSignedNoSignature
	default:
		log.Error("submit: contract still generated after failed CAS", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: contract still generated after failed CAS", ErrDependency)
	}
}

// =============================================================================
// VoidContract（CT6）
// =============================================================================

// void 作废主流程：以 order_id 定位——已 voided 幂等成功（重放留痕）；generated / signed
// CAS 置 voided；不存在 → NotFound（order-svc 据此视为空操作继续取消编排）。
func (s *Service) void(ctx context.Context, req *ca.VoidContractRequest) (*ca.VoidContractResponse, error) {
	log := logger.LFromContext(ctx)

	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find contract: %v", ErrDependency, err)
	}
	if record == nil {
		logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	}
	if record.Status == StatusVoided {
		// 已 voided → 幂等成功，重放留痕（CT7 审计表）
		logger.Audit(log, "-", "void_contract", "contract:"+record.ID, "success")
		return &ca.VoidContractResponse{Success: true}, nil
	}

	if err := s.store.VoidContract(ctx, req.OrderId, time.Now()); err != nil {
		if !errors.Is(err, ErrStatusNotChanged) {
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: void contract: %v", ErrDependency, err)
		}
		// CAS 未命中（并发窗口）：重读分类——已 voided 幂等 / 不存在 NotFound
		current, rerr := s.store.FindContractByOrderID(ctx, req.OrderId)
		if rerr != nil {
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: re-read contract: %v", ErrDependency, rerr)
		}
		if current == nil {
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "rejected")
			return nil, ErrContractNotFound
		}
		if current.Status != StatusVoided {
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: contract status unchanged after failed CAS", ErrDependency)
		}
		logger.Audit(log, "-", "void_contract", "contract:"+current.ID, "success")
		return &ca.VoidContractResponse{Success: true}, nil
	}

	logger.Audit(log, "-", "void_contract", "contract:"+record.ID, "success")
	return &ca.VoidContractResponse{Success: true}, nil
}

// =============================================================================
// GetContractStatus（CT10）
// =============================================================================

// getStatus 只读查询：审计 / 对账 / 争议查询与 §9.3 合同页三态展示取数。
// 无审计落点（CT7 未登记）；不在消费热路径上（PENDING → CONFIRMED 判据为
// order-svc 本地 orders.contract_signed_at）。
func (s *Service) getStatus(ctx context.Context, req *ca.GetContractStatusRequest) (*ca.GetContractStatusResponse, error) {
	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		return nil, fmt.Errorf("%w: find contract: %v", ErrDependency, err)
	}
	if record == nil {
		return nil, ErrContractNotFound
	}
	return &ca.GetContractStatusResponse{
		Status:       contractStatusToProto(record.Status),
		DocumentHash: record.DocumentHash,
		SignedAt:     tsProto(record.SignedAt),
		VoidedAt:     tsProto(record.VoidedAt),
	}, nil
}
