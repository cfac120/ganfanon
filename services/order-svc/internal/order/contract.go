package order

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"regexp"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/certreason"
	"github.com/cfac120/ganfanon/pkg/logger"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"go.uber.org/zap"
)

// ContractView GET /orders/{id}/contract 响应数据（§9.3：html / signing_payload /
// document_hash / status / signed_at / voided_at；voided 空 HTML）。
type ContractView struct {
	Status       string
	HTML         string
	DocumentHash string
	SignedAt     *time.Time
	VoidedAt     *time.Time
}

// SignatureInput POST /orders/{id}/contract/signatures 入参（CR5 / CT3：
// document_hash 64 位小写 hex、signature 标准 base64、client_ip XFF 首段）。
type SignatureInput struct {
	CertID       string
	DocumentHash string
	Signature    string
	ClientIP     string
}

// SignatureResult 签章响应（verified=false 携 reason_code，200 业务分支）。
type SignatureResult struct {
	Verified    bool
	SignatureID string
	SignedAt    *time.Time
	ReasonCode  string
}

var hexHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// GetContract CR5 取数机制：先 GetContractStatus（CT10）——NotFound 404；
// voided 不调 ContractRender、直接空 HTML + 原样 signed_at/voided_at/document_hash；
// generated/signed 经幂等 ContractRender 回放取 HTML（CT2 幂等命中不重渲染）。
func (s *OrderService) GetContract(ctx context.Context, orderID, actorID string) (*ContractView, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, err
	}
	if o == nil {
		return nil, apperr.ErrNotFound
	}
	if o.CustomerID != actorID {
		return nil, apperr.ErrForbidden
	}
	st, err := s.deps.Contracts.GetContractStatus(ctx, &cav1.GetContractStatusRequest{OrderId: orderID})
	if err != nil {
		if errors.Is(err, apperr.ErrNotFound) {
			return nil, apperr.ErrNotFound
		}
		return nil, err
	}
	view := &ContractView{DocumentHash: st.GetDocumentHash()}
	if st.GetSignedAt() != nil {
		t := st.GetSignedAt().AsTime()
		view.SignedAt = &t
	}
	if st.GetVoidedAt() != nil {
		t := st.GetVoidedAt().AsTime()
		view.VoidedAt = &t
	}
	switch st.GetStatus() {
	case cav1.ContractStatus_CONTRACT_STATUS_VOIDED:
		view.Status = "voided"
		return view, nil
	case cav1.ContractStatus_CONTRACT_STATUS_GENERATED, cav1.ContractStatus_CONTRACT_STATUS_SIGNED:
		detail, err := s.deps.Store.GetOrderDetail(ctx, orderID)
		if err != nil {
			return nil, err
		}
		renderReq, err := buildContractRenderRequest(o, detail.Items)
		if err != nil {
			return nil, err
		}
		render, err := s.deps.Contracts.ContractRender(ctx, renderReq)
		if err != nil {
			return nil, err
		}
		if st.GetStatus() == cav1.ContractStatus_CONTRACT_STATUS_SIGNED {
			view.Status = "signed"
		} else {
			view.Status = "generated"
		}
		view.HTML = render.GetHtmlContent()
		return view, nil
	default:
		return nil, apperr.ErrNotFound
	}
}

// SubmitSignature CR5 签章（PENDING 内部独立请求，不构成状态转换）。
// 本地已签不重写不重发 #6（CA CT8 幂等返回既有签名数据）；CA 已签本地 NULL
// 属崩溃自愈，时间严格取 SubmitSignatureResponse.timestamp；写时间 + #6 同事务；
// verified=false 返 200 + reason_code（只经 pkg/certreason.Map，无本地副本）。
func (s *OrderService) SubmitSignature(ctx context.Context, orderID, actorID string, in SignatureInput) (*SignatureResult, error) {
	hash, sig, err := validateSignatureInput(in)
	if err != nil {
		return nil, err
	}
	o, localSigned, err := s.signatureOrder(ctx, orderID, actorID)
	if err != nil {
		return nil, err
	}

	resp, err := s.deps.Contracts.SubmitSignature(ctx, &cav1.SubmitSignatureRequest{
		OrderId: orderID, CertId: in.CertID, DocumentHash: hash, Signature: sig, ClientIp: in.ClientIP,
	})
	if err != nil {
		return nil, err
	}
	if !resp.GetVerified() {
		// 200 业务分支：不写时间、不发 #6；reason_code 只经 certreason.Map（U21 ②）。
		logger.Audit(logger.LFromContext(ctx), actorID, ActionSubmitSignature, orderResource(o.OrderNo), ResultSignatureInvalid)
		return &SignatureResult{Verified: false, ReasonCode: certreason.Map(resp.GetReason())}, nil
	}

	if resp.GetTimestamp() == nil {
		return nil, apperr.ErrInternal
	}
	signedAt := resp.GetTimestamp().AsTime()
	if !localSigned {
		// 崩溃自愈与首签同口径：本地列取 CA timestamp（不得用本地 Clock 当前值），
		// 与 #6 Outbox 同一 DB 事务（本地 NULL 即证明 #6 尚未提交，恢复不重复通知）。
		err := s.deps.Tx(ctx, func(tx *sql.Tx) error {
			ok, err := s.deps.Store.WriteContractSignedAtTx(ctx, tx, orderID, o.Version, signedAt)
			if err != nil {
				return err
			}
			if !ok {
				return apperr.ErrFailedPrecondition
			}
			if targets := SalesTargetsOrWarn(ctx, o); len(targets) > 0 {
				return s.deps.insertEvent(ctx, tx, orderID, event.TypeContractSigned, model.ContractSignedEvent{
					OrderID: orderID, TargetUserIDs: targets,
				})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		logger.Audit(logger.LFromContext(ctx), actorID, ActionSubmitSignature, orderResource(o.OrderNo), ResultSigned)
	}
	// 补推进触发点（CR5：经 QueryPayment 确认 SUCCESS → 仅 coupon_id 非空时
	// RedeemCoupon → 乐观锁推进 CONFIRMED → 发布 #4）：复用 OR4 查单兜底统一裁决
	// （逐行 QueryPayment + 台账回写 + 推进），覆盖「先付款后签章」且支付事件丢失 /
	// 在途、本地台账仍 INIT 的情形——不得只以本地台账 status 裁决。
	if _, err := NewPaymentCoordinator(s.deps).QueryAndReconcile(ctx, orderID, model.PaymentDeposit); err != nil {
		return nil, err
	}
	return &SignatureResult{Verified: true, SignatureID: resp.GetSignatureId(), SignedAt: &signedAt}, nil
}

// signatureOrder 签章前置校验；localSigned 决定本地幂等重放是否跳过 CA 状态门禁。
func (s *OrderService) signatureOrder(ctx context.Context, orderID, actorID string) (*model.Order, bool, error) {
	o, err := s.deps.Store.GetOrder(ctx, orderID)
	if err != nil {
		return nil, false, err
	}
	if o == nil {
		return nil, false, apperr.ErrNotFound
	}
	if o.CustomerID != actorID {
		return nil, false, apperr.ErrForbidden
	}
	localSigned := o.ContractSignedAt != nil
	if o.CancelRequestedAt != nil {
		return nil, false, apperr.ErrFailedPrecondition
	}
	if o.Status != model.StatusPending && !localSigned {
		return nil, false, apperr.ErrFailedPrecondition
	}
	if !localSigned {
		// 首签允许 generated；CA 已 signed 而本地 NULL 属崩溃自愈，也须放行到幂等提交。
		// voided / 无合同记录一律 409；本地已签的幂等重放优先于本前置校验。
		st, stErr := s.deps.Contracts.GetContractStatus(ctx, &cav1.GetContractStatusRequest{OrderId: orderID})
		if stErr != nil {
			if errors.Is(stErr, apperr.ErrNotFound) {
				return nil, false, apperr.ErrFailedPrecondition
			}
			return nil, false, stErr
		}
		status := st.GetStatus()
		if status != cav1.ContractStatus_CONTRACT_STATUS_GENERATED && status != cav1.ContractStatus_CONTRACT_STATUS_SIGNED {
			return nil, false, apperr.ErrFailedPrecondition
		}
	}
	return o, localSigned, nil
}

// validateSignatureInput CR5 / CT3 格式校验（任一非法 400，不得透传 hex 文本）。
func validateSignatureInput(in SignatureInput) (hash, sig []byte, err error) {
	if in.CertID == "" || len(in.CertID) > 41 {
		return nil, nil, apperr.ErrInvalidParam
	}
	if !hexHashPattern.MatchString(in.DocumentHash) {
		return nil, nil, apperr.ErrInvalidParam
	}
	hash, err = hex.DecodeString(in.DocumentHash)
	if err != nil || len(hash) != 32 {
		return nil, nil, apperr.ErrInvalidParam
	}
	sig, err = base64.StdEncoding.DecodeString(in.Signature)
	if err != nil || len(sig) == 0 || len(sig) > 4096 {
		return nil, nil, apperr.ErrInvalidParam
	}
	if _, err := netip.ParseAddr(in.ClientIP); err != nil {
		return nil, nil, apperr.ErrInvalidParam
	}
	return hash, sig, nil
}

// SalesTargetsOrWarn 绑定销售接收人（#4 / #6 / #12 / #13）。sales_id 为空时返回空
// 并记 WARN，调用方据此跳过该通知事件——O1 表 sales_id 行：「sales_id 为空时上述
// 通知跳过并记 WARN（无路由目标，N5；按 CR2 ① 该情形不可达，防御性口径）」；
// 空投递会违反 GC18「事件必须携带 target_user_ids 或 target_roles 二者之一」。
func SalesTargetsOrWarn(ctx context.Context, o *model.Order) []string {
	targets := model.SalesTargets(o)
	if len(targets) == 0 {
		logger.LFromContext(ctx).Warn("order: sales notification skipped: sales_id is empty",
			zap.String("order_id", o.ID))
	}
	return targets
}
