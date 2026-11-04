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

// render 渲染合同主流程（MR110 拆分后只剩编排）：幂等命中 → 金额派生 → 模板渲染 →
// 2MB 闸门 → 落库。错误一律经 renderDepErr 收口（WARN + 审计 failed + ErrDependency 包装）。
func (s *Service) render(ctx context.Context, req *ca.ContractRenderRequest) (*ca.ContractRenderResponse, error) {
	log := logger.LFromContext(ctx)

	// 幂等 = 命中既有行返回既有值（CT2）：不重渲染、不覆盖、不重复审计
	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		return nil, s.renderDepErr(ctx, log, req, "find contract", "render: find contract failed", err)
	}
	if record != nil {
		return s.renderIdempotentHit(log, req, record)
	}

	total, lines, discount, err := s.deriveRenderAmounts(ctx, log, req)
	if err != nil {
		return nil, err
	}
	deposit, balance := depositAndBalance(total)

	content, err := s.buildContractContent(req, lines, total, discount, deposit, balance)
	if err != nil {
		log.Error("render: build contract content failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, err
	}

	// 2MB 闸门（CT2「服务端保证 content ≤ 2MB」→ FailedPrecondition）；阈值取实例字段
	// （登记值 defaultMaxContractContentBytes），不用包级可变 var。
	if len(content) > s.maxContentBytes {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, ErrContentTooLarge
	}

	resp, record, err := s.persistRendered(ctx, log, req, content)
	if err != nil || resp != nil {
		// resp 非空 = 1062 竞态败者走幂等命中出口（已在 renderIdempotentHit 内处置审计）
		return resp, err
	}
	logger.Audit(log, req.CustomerId, "contract_render", "contract:"+record.ID, "success")
	return &ca.ContractRenderResponse{
		ContractId:   record.ID,
		HtmlContent:  content,
		DocumentHash: record.DocumentHash,
	}, nil
}

// renderDepErr 统一渲染依赖故障出口（MR110）：诊断 WARN + 审计 failed + ErrDependency
// 包装，与原三段同构分支逐字一致。
func (s *Service) renderDepErr(ctx context.Context, log *zap.Logger, req *ca.ContractRenderRequest,
	wrapMsg, logMsg string, err error) error {
	log.Error(logMsg,
		zap.String("order_id", req.OrderId),
		zap.Error(err),
	)
	logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
	return fmt.Errorf("%w: %s: %w", ErrDependency, wrapMsg, err)
}

// deriveRenderAmounts 首渲金额派生（MR110 自 render 迁出，分支语义不变）：行金额**一次遍历**
// 解析（不再与 discount 各解析一遍），discount = Σ subtotal − total_amount（CT2 唯一源；
// 负值即金额链不自洽）。失败均已就地 WARN + 审计（金额链不自洽记 rejected，其余走
// renderDepErr）并回传包装错误，调用方直接返回。
func (s *Service) deriveRenderAmounts(ctx context.Context, log *zap.Logger, req *ca.ContractRenderRequest) (*big.Rat, []parsedLine, *big.Rat, error) {
	total, err := parseAmount(req.GetTotalAmount().GetAmount())
	if err != nil {
		log.Warn("render: parse total amount failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, nil, nil, fmt.Errorf("%w: parse total amount: %w", ErrDependency, err)
	}
	lines, sum, err := parseContractLines(req.Items)
	if err != nil {
		// 行金额解析失败属防御分支（protovalidate 金额 pattern 后不可达）：与 total
		// 同口径包 ErrDependency → Unavailable、审计 failed；cause 经 %w 保留链、并经本行
		// log.Warn 留诊断面（否则仅留一条无诊断文本的 result=failed 审计）。
		log.Warn("render: parse line amounts failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, nil, nil, fmt.Errorf("%w: parse line amounts: %w", ErrDependency, err)
	}
	discount, err := discountAmount(sum, total)
	if err != nil {
		// discountAmount 只可能返 ErrAmountInconsistent（MR109：调用点不再保留
		// 不可达的 ErrDependency 兜底分支）。
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "rejected")
		return nil, nil, nil, err
	}
	return total, lines, discount, nil
}

// persistRendered 落库 generated 行（MR110 自 render 迁出）：对外 ID 应用层生成（GC27）；
// 并发首渲 1062 竞态败者回读胜者行后直接走 renderIdempotentHit 出口（含 voided 行的
// rejected 审计，E8：不得误报 Unavailable）——此时 resp 非空且 record 为 nil。
func (s *Service) persistRendered(ctx context.Context, log *zap.Logger, req *ca.ContractRenderRequest, content string) (*ca.ContractRenderResponse, *ContractRecord, error) {
	now := time.Now()
	record := &ContractRecord{
		ID:           uuid.NewString(),
		OrderID:      req.OrderId,
		CustomerID:   req.CustomerId,
		Status:       statusGenerated,
		Content:      content,
		DocumentHash: sha256Hex([]byte(content)),
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := s.store.CreateContract(ctx, record); err != nil {
		if errors.Is(err, ErrDuplicateKey) {
			// 并发首渲竞态败者（uk_contracts_order_id 1062，CT2 幂等的数据库层判据）：
			// 回读既有行按幂等命中返回（不落审计，同上方命中分支）——不得报 Unavailable，
			// 那会把幂等竞态误报成依赖故障、计入调用方熔断（E8）并误落 result=failed 审计。
			existing, rerr := s.store.FindContractByOrderID(ctx, req.OrderId)
			if rerr != nil {
				log.Error("render: re-read contract after duplicate key failed",
					zap.String("order_id", req.OrderId),
					zap.Error(rerr),
				)
				logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
				return nil, nil, fmt.Errorf("%w: re-read contract after duplicate key: %w", ErrDependency, rerr)
			}
			if existing != nil {
				hitResp, hitErr := s.renderIdempotentHit(log, req, existing)
				return hitResp, nil, hitErr
			}
			// 1062 后回读无行（数据不一致，正常不可达）：按依赖故障拒绝
			logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
			return nil, nil, fmt.Errorf("%w: contract missing after duplicate key", ErrDependency)
		}
		log.Error("render: create contract failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, req.CustomerId, "contract_render", "order:"+req.OrderId, "failed")
		return nil, nil, fmt.Errorf("%w: create contract: %w", ErrDependency, err)
	}
	return nil, record, nil
}

// renderIdempotentHit 幂等命中既有合同行的统一出口（CT2）：直接返回既有 content 与
// document_hash、不重渲染、不覆盖、不落审计；命中 voided 行 → FailedPrecondition +
// 审计 rejected（CT7 2026-10-20 登记①）。前置 Find 命中与 1062 竞态回读共用本出口。
func (s *Service) renderIdempotentHit(log *zap.Logger, req *ca.ContractRenderRequest, record *ContractRecord) (*ca.ContractRenderResponse, error) {
	if record.Status == statusVoided {
		logger.AuditFailure(log, req.CustomerId, "contract_render", "contract:"+record.ID, "rejected")
		return nil, ErrContractVoided
	}
	return &ca.ContractRenderResponse{
		ContractId:   record.ID,
		HtmlContent:  record.Content,
		DocumentHash: record.DocumentHash,
	}, nil
}

// buildContractContent 组装渲染视图并执行模板；返回的字节串即 canonical_text（CT2 逐字节原文）。
// 行金额已由 parseContractLines 一次性解析，本函数只做格式化，不再重复 parseAmount。
func (s *Service) buildContractContent(req *ca.ContractRenderRequest, lines []parsedLine, total, discount, deposit, balance *big.Rat) (string, error) {
	items := make([]contractItemView, len(lines))
	for i, ln := range lines {
		it := req.Items[i]
		items[i] = contractItemView{
			ProductName:   it.GetProductName(),
			Specification: it.GetSpecification(),
			Quantity:      it.GetQuantity(),
			UnitPrice:     formatMoney(ln.unit),
			Subtotal:      formatMoney(ln.sub),
		}
	}

	// 质量等级名称取共享枚举（common.v1.QualityStandard_name 唯一源，CT2）——
	// 取值 0–5 全覆盖、经 protovalidate lte:5 校验后查表不可能 miss，不设 fallback（YAGNI）。
	view := contractView{
		SellerLegalName: template.HTML(sellerLegalName),
		PaymentTerms:    template.HTML(paymentTerms),
		DeliveryTerms:   template.HTML(deliveryTerms),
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

// submit 签章主流程（MR100 拆分后只剩编排；CT3 步骤序固定）：重放 → hash 比对 →
// 状态前置（含两类服务端不一致）→ 证书归属 → 进程内验签 → valid=true 时同一事务
// contracts → signed + signatures 一行。预算检查在组件三的壳层（传输层），不在本流程内。
// 各 guard 命中业务出口/拒绝时 (resp, err) 成对返回，调用方直接透传。
func (s *Service) submit(ctx context.Context, req *ca.SubmitSignatureRequest) (*ca.SubmitSignatureResponse, error) {
	log := logger.LFromContext(ctx)

	// ② 重放优先（CT8）：命中既有签名行 → 返回既有签名数据、不回写、不落审计，
	// 且必须先于 hash / 状态前置 / 证书归属三步
	if resp, hit, err := s.checkSignatureReplay(ctx, log, req); hit {
		return resp, err
	}

	// ③ hash 比对：重算输入为库内 contracts.content 本身（CT2 的 content 即 canonical_text
	// 逐字节原文，不得重渲染）；不等即拒、不落库、不验签。②③ 合并在 loadContractForSign。
	record, auditUser, contentHash, resp, err := s.loadContractForSign(ctx, log, req)
	if err != nil || resp != nil {
		return resp, err
	}

	// ④ 状态前置 generated（两类服务端不一致只可能来自外部篡改，正常写入不可达）
	if resp, bad, err := s.checkSignStatus(log, req, record); bad {
		return resp, err
	}

	// ⑤ 证书归属：cert.user_id == contract.customer_id（CT3 ④）
	if resp, bad, err := s.checkCertOwnership(ctx, log, req, record.CustomerID, auditUser); bad {
		return resp, err
	}

	// CT4 审计摘要先行（纯计算，先于事务；失败即防御分支——protovalidate ip:true 后不可达）
	ipDigest, err := ipDigestHMAC(s.masterKey, req.ClientIp)
	if err != nil {
		log.Warn("submit: ip digest failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: ip digest: %w", ErrDependency, err)
	}

	// ⑥ 进程内验签（CA3 四段；证书模块自动落 verify_cert 审计与 ca_signature_verifications_total）
	verifyRes, err := s.verifier.VerifySignature(ctx, &ca.VerifySignatureRequest{
		CertId:       req.CertId,
		DocumentHash: req.DocumentHash,
		Signature:    req.Signature,
	})
	if err != nil {
		log.Error("submit: verify signature failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: verify signature: %w", ErrDependency, err)
	}
	if !verifyRes.Valid {
		// OK + verified=false + reason 原值透传（CT3 登记：与 PR17 同口径，业务失败走状态字段）
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "signature_invalid")
		return &ca.SubmitSignatureResponse{
			Verified: false,
			Reason:   verifyRes.Reason,
		}, nil
	}

	// ⑦ valid=true → 同一事务落定 + signed 审计（逻辑迁至 recordSignature，分支语义不变）
	return s.recordSignature(ctx, log, req, auditUser, contentHash, ipDigest)
}

// checkSignatureReplay ② 重放优先 guard（CT8，MR100 自 submit 迁出）：
// hit=true 时调用方直接透传 (resp, err)——命中既有签名行返回既有数据、不回写、
// 不落审计；查重放失败按依赖故障包装。不命中时三值为 (nil, false, nil)。
func (s *Service) checkSignatureReplay(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest) (*ca.SubmitSignatureResponse, bool, error) {
	existing, err := s.store.FindSignatureByOrderID(ctx, req.OrderId)
	if err != nil {
		// 合同行尚未读到、无属主可取 → user_id 记 `-`（L26 第三情形）
		log.Error("submit: find signature failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "failed")
		return nil, true, fmt.Errorf("%w: find signature: %w", ErrDependency, err)
	}
	if existing != nil {
		return &ca.SubmitSignatureResponse{
			Verified:    true,
			SignatureId: existing.ID,
			Timestamp:   tsProto(&existing.SignedAt),
		}, true, nil
	}
	return nil, false, nil
}

// loadContractForSign ③ hash 比对 guard（MR100 自 submit 迁出）：读合同全行并双重比对。
// 审计 user_id = 合同行 customer_id（CT7 2026-10-21 修订口径：签章者即合同客户——
// CT3 ④ 归属校验强制 cert.user_id == contract.customer_id；SubmitSignatureRequest 无
// customer_id 字段，本行是唯一可达取值源）。
// CT3 ② 必须先于客户端哈希比对：库内 content 重算 ≠ document_hash 列属服务端数据
// 损坏，即使客户端哈希同时不符也必须返 Internal，不得误报为 InvalidArgument。
// resp 非空 = 命中拒绝出口，调用方直接透传。
func (s *Service) loadContractForSign(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest) (*ContractRecord, string, string, *ca.SubmitSignatureResponse, error) {
	record, err := s.store.FindContractByOrderID(ctx, req.OrderId)
	if err != nil {
		log.Error("submit: find contract failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "failed")
		return nil, "", "", nil, fmt.Errorf("%w: find contract: %w", ErrDependency, err)
	}
	if record == nil {
		// 合同记录缺席：无属主可取 → `-`（L26 第三情形）
		logger.AuditFailure(log, "-", "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, "", "", nil, ErrContractNotFound
	}
	auditUser := record.CustomerID

	contentHash := sha256Hex([]byte(record.Content))
	if contentHash != record.DocumentHash {
		log.Warn("submit: stored document_hash mismatch", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, auditUser, "", nil, ErrStoredHashMismatch
	}
	if contentHash != hex.EncodeToString(req.DocumentHash) {
		log.Warn("submit: document hash mismatch", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "hash_mismatch")
		return nil, auditUser, "", nil, ErrHashMismatch
	}
	return record, auditUser, contentHash, nil, nil
}

// checkSignStatus ④ 状态前置 guard（MR100 自 submit 迁出）：非 generated 的两类
// 服务端不一致分支（voided 拒绝 / signed 无签名行）。
func (s *Service) checkSignStatus(log *zap.Logger, req *ca.SubmitSignatureRequest, record *ContractRecord) (*ca.SubmitSignatureResponse, bool, error) {
	switch record.Status {
	case statusVoided:
		logger.AuditFailure(log, record.CustomerID, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, true, ErrContractVoided
	case statusSigned:
		// CT3 ①：signed 但无签名行（重放分支已查过）→ FailedPrecondition + WARN，
		// 不得当作首次签章重写签名（否则补写出第二条签名、突破 order_id UNIQUE）
		log.Warn("submit: contract signed without signature row", zap.String("order_id", req.OrderId))
		logger.AuditFailure(log, record.CustomerID, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, true, ErrSignedNoSignature
	}
	return nil, false, nil
}

// checkCertOwnership ⑤ 证书归属 guard（CT3 ④，MR100 自 submit 迁出）：
// 查找失败/记录不存在/归属不符三类的审计与错误均就地落定。
func (s *Service) checkCertOwnership(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest, customerID, auditUser string) (*ca.SubmitSignatureResponse, bool, error) {
	cert, err := s.certFinder.FindByCertID(ctx, req.CertId)
	if err != nil {
		log.Error("submit: find certificate failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, true, fmt.Errorf("%w: find certificate: %w", ErrDependency, err)
	}
	if cert == nil {
		// 证书记录不存在 → FailedPrecondition（与 CA3 ① 记录不存在分支同码），审计 rejected。
		// 独立哨兵 ErrCertNotFound：不与合同缺席共用 ErrContractNotFound 语义。
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, true, ErrCertNotFound
	}
	if cert.UserID != customerID {
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "cert_owner_mismatch")
		return nil, true, ErrCertOwnerMismatch
	}
	return nil, false, nil
}

// recordSignature ⑦ 事务落定（MR100 自 submit 迁出，逐分支语义不变）：
// contracts generated→signed + 插入 signatures 行同一事务（CT3 ①）；
// 落库值一律服务端计算（CT4）：document_hash 为服务端计算 hex、signature 为 base64
// 标准编码无换行（CT1）、signed_ip 存明文真实 IP（CT4）。
func (s *Service) recordSignature(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest,
	auditUser, contentHash, ipDigest string) (*ca.SubmitSignatureResponse, error) {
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
		inTx, txErr := s.store.FindSignatureByOrderIDTx(ctx, tx, req.OrderId)
		if txErr != nil {
			return fmt.Errorf("%w: find signature (tx): %w", ErrDependency, txErr)
		}
		if inTx != nil {
			return replayOutcome{sig: inTx}
		}

		if txErr := s.store.MarkSignedTx(ctx, tx, req.OrderId, signedAt); txErr != nil {
			if errors.Is(txErr, ErrStatusNotChanged) {
				// CAS 未命中：回滚后新读分类（见 statusChangedOutcome 注释）
				return statusChangedOutcome{}
			}
			return fmt.Errorf("%w: mark contract signed: %w", ErrDependency, txErr)
		}

		if txErr := s.store.InsertSignatureTx(ctx, tx, sigRecord); txErr != nil {
			if errors.Is(txErr, ErrDuplicateKey) {
				// 唯一索引兜底：并发插入竞态 → 回滚后读回、幂等返回既有
				return replayOutcome{}
			}
			return fmt.Errorf("%w: insert signature: %w", ErrDependency, txErr)
		}
		return nil
	})
	if txErr != nil {
		if _, ok := errors.AsType[statusChangedOutcome](txErr); ok {
			return s.classifyStatusChanged(ctx, log, req, auditUser)
		}
		if replay, ok := errors.AsType[replayOutcome](txErr); ok {
			sigRow := replay.sig
			if sigRow == nil {
				// InsertSignatureTx 命中 1062 后事务已回滚，胜者行需非事务新读
				var rerr error
				sigRow, rerr = s.store.FindSignatureByOrderID(ctx, req.OrderId)
				if rerr != nil {
					log.Error("submit: re-read signature after rollback failed",
						zap.String("order_id", req.OrderId),
						zap.Error(rerr),
					)
					logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
					return nil, fmt.Errorf("%w: re-read signature after rollback: %w", ErrDependency, rerr)
				}
				if sigRow == nil {
					logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
					return nil, fmt.Errorf("%w: signature missing after duplicate key rollback", ErrDependency)
				}
			}
			// 幂等返回既有（不落审计，同重放分支）
			return &ca.SubmitSignatureResponse{
				Verified:    true,
				SignatureId: sigRow.ID,
				Timestamp:   tsProto(&sigRow.SignedAt),
			}, nil
		}
		// 剩余 txErr 集合恒为依赖故障：事务闭包只可能返回 ErrDependency 包装或两个
		// outcome 哨兵（后者已在上方先行分流），故 db.WithTx 自身的 BeginTx / Commit /
		// rollback 失败一并按依赖故障处理——§4.5 弹性注「MySQL 不可用 / 写入失败一律
		// Unavailable」与 CT7「依赖层失败记 failed」；不得落 Internal + rejected，那会把
		// 基础设施故障记成业务拒绝，并令调用方失去重试与熔断计数（Internal ∉ E8 瞬态集合）。
		log.Error("submit: transaction failed",
			zap.String("order_id", req.OrderId),
			zap.Error(txErr),
		)
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: signature transaction: %w", ErrDependency, txErr)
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
// 本路径只需状态与 id，走元数据投影（不取 content LONGTEXT）。
func (s *Service) classifyStatusChanged(ctx context.Context, log *zap.Logger, req *ca.SubmitSignatureRequest, auditUser string) (*ca.SubmitSignatureResponse, error) {
	current, rerr := s.store.FindContractMetaByOrderID(ctx, req.OrderId)
	if rerr != nil {
		log.Error("submit: re-read contract after CAS miss failed",
			zap.String("order_id", req.OrderId),
			zap.Error(rerr),
		)
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: re-read contract after CAS miss: %w", ErrDependency, rerr)
	}
	switch {
	case current == nil:
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	case current.Status == statusVoided:
		logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractVoided
	case current.Status == statusSigned:
		sigRow, rerr := s.store.FindSignatureByOrderID(ctx, req.OrderId)
		if rerr != nil {
			log.Error("submit: re-read signature after CAS miss failed",
				zap.String("order_id", req.OrderId),
				zap.Error(rerr),
			)
			logger.AuditFailure(log, auditUser, "sign_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: re-read signature after CAS miss: %w", ErrDependency, rerr)
		}
		if sigRow != nil {
			// 并发签章的胜者已落库 → 幂等返回既有（不落审计，同重放分支）
			return &ca.SubmitSignatureResponse{
				Verified:    true,
				SignatureId: sigRow.ID,
				Timestamp:   tsProto(&sigRow.SignedAt),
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
// 全程只需元数据（id / status），走显式列投影、不取 content LONGTEXT。
func (s *Service) void(ctx context.Context, req *ca.VoidContractRequest) (*ca.VoidContractResponse, error) {
	log := logger.LFromContext(ctx)

	record, err := s.store.FindContractMetaByOrderID(ctx, req.OrderId)
	if err != nil {
		log.Error("void: find contract failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
		return nil, fmt.Errorf("%w: find contract: %w", ErrDependency, err)
	}
	if record == nil {
		logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "rejected")
		return nil, ErrContractNotFound
	}
	if record.Status == statusVoided {
		// 已 voided → 幂等成功，重放留痕（CT7 审计表）
		logger.Audit(log, "-", "void_contract", "contract:"+record.ID, "success")
		return &ca.VoidContractResponse{Success: true}, nil
	}

	if err := s.store.VoidContract(ctx, req.OrderId, time.Now()); err != nil {
		if !errors.Is(err, ErrStatusNotChanged) {
			log.Error("void: void contract failed",
				zap.String("order_id", req.OrderId),
				zap.Error(err),
			)
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: void contract: %w", ErrDependency, err)
		}
		// CAS 未命中（并发窗口）：重读分类——已 voided 幂等 / 不存在 NotFound
		current, rerr := s.store.FindContractMetaByOrderID(ctx, req.OrderId)
		if rerr != nil {
			log.Error("void: re-read contract failed",
				zap.String("order_id", req.OrderId),
				zap.Error(rerr),
			)
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "failed")
			return nil, fmt.Errorf("%w: re-read contract: %w", ErrDependency, rerr)
		}
		if current == nil {
			logger.AuditFailure(log, "-", "void_contract", "order:"+req.OrderId, "rejected")
			return nil, ErrContractNotFound
		}
		if current.Status != statusVoided {
			log.Error("void: contract status unchanged after failed CAS",
				zap.String("order_id", req.OrderId),
				zap.String("current_status", current.Status),
			)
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
// order-svc 本地 orders.contract_signed_at）。取元数据投影、不拉 content。
func (s *Service) getStatus(ctx context.Context, req *ca.GetContractStatusRequest) (*ca.GetContractStatusResponse, error) {
	log := logger.LFromContext(ctx)

	record, err := s.store.FindContractMetaByOrderID(ctx, req.OrderId)
	if err != nil {
		// 只读查询无审计落点（CT7 未登记），依赖故障的诊断信息仅经本行 log.Error 保留
		log.Error("status: find contract failed",
			zap.String("order_id", req.OrderId),
			zap.Error(err),
		)
		return nil, fmt.Errorf("%w: find contract: %w", ErrDependency, err)
	}
	if record == nil {
		return nil, ErrContractNotFound
	}
	return &ca.GetContractStatusResponse{
		Status:       contractStatusToProto(log, record.Status),
		DocumentHash: record.DocumentHash,
		SignedAt:     tsProto(record.SignedAt),
		VoidedAt:     tsProto(record.VoidedAt),
	}, nil
}
