package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/client"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

const (
	// action 取值以需求 L18（user-svc 组）为唯一源：吊销 / 验签行与 ca-svc 同名、按行内 service 区分。
	auditActionCertRevoked  = "revoke_cert"
	auditActionCertReissued = "reissue_cert"
	auditActionCertVerify   = "verify_cert"

	// revokeReasonReissued：补发流程吊销旧证下发 ca-svc 的 reason，取 `superseded`（CA4 / CA7 / U21 ③
	// 登记的取值约定，承接方案 §5.1）
	revokeReasonReissued = "superseded"

	// certStatusRevoked：吊销落定后回写 users.cert_status 的字面值（U4 守卫条件
	// 路径）；签发侧 status 一律取 IssueCertificate 响应（CA2），不设 active 常量。
	certStatusRevoked = "revoked"
)

// compensateTarget 补偿吊销的目标证书与审计落点（字段具名构造，避免同型实参错位）。
type compensateTarget struct {
	certID   string
	reason   string
	operator string // 审计 user_id（补偿路径记发起人，便于追踪）
	action   string // 审计 action（L18 user-svc 组取值）
	resource string // 审计 resource
	extra    []zap.Field
}

// auditGRPCFailure E9/E11：gRPC 出站错误映射为 AppError 并落失败审计。
// 未登记 code 兜底（fellBack）时输出携带原始 error 的审计；否则输出普通失败审计。
// 注册 Saga 与 certadmin 的吊销 / 补发 / 验签四条路径共用（审计字段与级别一致）。
func auditGRPCFailure(l *zap.Logger, subjectID, action, resource string, err error) *apperr.AppError {
	appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
	if fellBack {
		logger.AuditFailureWithFields(l, subjectID, action, resource, "failed", zap.Error(err))
		return appErr
	}
	logger.AuditFailure(l, subjectID, action, resource, "failed")
	return appErr
}

// compensateRevoke 是 CA 补偿吊销的统一出口（注册 Saga 步骤⑥ 失败与
// certadmin 补发路径共用）：调 ca-svc Revoke，成功返 nil（业务失败审计由
// 调用方按自身业务原因补记）；失败先经 GetCertificate（CA10）分类——已 revoked
// → 幂等跳过（U21 ③「吊销超时经 GetCertificate 查询结果」），仍 active →
// 记 user_ca_compensation_failure_total + ERROR 日志 + 审计（result=failed）后
// 返回 err（孤儿证书 MVP 接受残留）。ctx 由调用方以 WithoutCancel 剥离
// 请求取消——补偿必须独立完成（3s 上限由 client 拦截器兜底）。
func compensateRevoke(ctx context.Context, ca client.Client, t compensateTarget) error {
	l := logger.LFromContext(ctx)
	ok, err := ca.Revoke(ctx, t.certID, t.reason)
	if err == nil && !ok {
		err = errors.New("ca client: revoke returned success=false")
	}
	if err != nil {
		// 吊销超时/失败：经 GetCertificate（CA10，可重试）查询结果分类（U21 ③）
		if st, gerr := ca.GetCertificate(ctx, t.certID); gerr == nil && st == certStatusRevoked {
			l.Info("certadmin: revoke already landed on ca-svc, skip compensation",
				zap.String("cert_id", t.certID))
			return nil
		}
		UserCACompensationFailureTotal.Inc()
		fields := append([]zap.Field{
			zap.String("cert_id", t.certID),
			zap.String("reason", t.reason),
			zap.Error(err),
		}, t.extra...)
		l.Error(t.action+": compensation revoke failed", fields...)
		logger.AuditFailure(l, t.operator, t.action, t.resource, "failed")
		return err
	}
	return nil
}

// normalizeListPaging 校验分页参数并把 db.Paginate 的裸错误映射为 400（GC23）。
// 归一化后的 page/page_size 直接从 limit/offset 反推（pageSize=limit，
// page=offset/limit+1），不重复 Paginate 内部已有的归一化逻辑。
// 列表类 service（U16/U18/U19/U21①/OR20）共用；store 层 Paginate 错误无哨兵可辨，
// 故在 service 入口前置校验。
func normalizeListPaging(page, pageSize int) (int, int, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return 0, 0, apperr.ErrInvalidParam.WithMessage("invalid pagination parameters")
	}
	return offset/limit + 1, limit, nil
}

// CertAdminService 编排证书生命周期管理（U13 管理员列表/吊销/调试验签 +
// U21 用户自助补发）。列表查 users 冗余字段（不调 ca-svc，GC20/GC23）；
// 吊销/补发/验签编排 ca-svc，GC8 操作者角色校验由路由层 RequireRole 承担。
type CertAdminService struct {
	store     store.Store
	ca        client.Client
	challenge challengeConsumer
}

func NewCertAdminService(store store.Store, ca client.Client, challenge challengeConsumer) *CertAdminService {
	return &CertAdminService{store: store, ca: ca, challenge: challenge}
}

// CertListItem 证书列表行（users 冗余三字段 + 邮箱/姓名，AD68）。
// json tag 即 REST 响应契约（U21 ①：cert_id/cert_status/cert_issued_at + 所属 user）。
type CertListItem struct {
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	CertID       string    `json:"cert_id"`
	CertStatus   string    `json:"cert_status"`
	CertIssuedAt time.Time `json:"cert_issued_at"`
}

// CertListResponse 证书分页列表响应（GC23 服务端分页）。
type CertListResponse struct {
	Items    []CertListItem `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
}

// ListCertificates 分页查询已签发证书（U21 ①：仅 cert_id IS NOT NULL 行，
// 支持状态筛选与邮箱/姓名模糊搜索，LIKE 通配符转义在 store 层完成）。
func (s *CertAdminService) ListCertificates(ctx context.Context, q store.CertQuery) (*CertListResponse, error) {
	page, pageSize, err := normalizeListPaging(q.Page, q.PageSize)
	if err != nil {
		return nil, err
	}
	q.Page, q.PageSize = page, pageSize

	rows, total, err := s.store.ListCertificates(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("certadmin: list certificates: %w", err)
	}

	items := make([]CertListItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, CertListItem{
			UserID:       r.UserID,
			Email:        r.Email,
			Name:         r.Name,
			CertID:       r.CertID,
			CertStatus:   r.CertStatus,
			CertIssuedAt: r.CertIssuedAt,
		})
	}
	return &CertListResponse{Items: items, Total: total, Page: page, PageSize: pageSize}, nil
}

// Revoke 管理员吊销证书（U13 ② / §9.1 L977）：先调 ca-svc 吊销（幂等——已吊销
// 重复调用返成功）→ 经 MarkCertRevoked 守卫回写 users.cert_status（仅当
// users.cert_id 仍等于被吊销 cert_id 时写入，U4 守卫条件；不匹配 = 用户已换发
// 新证，只 WARN 不回写，防「补发即作废」）。
// 审计（§9.1 L977 落点）：action=revoke_cert / resource=cert:{cert_id}，
// user_id 取证书属主 UUID（孤儿证书无从定位属主时取操作者）、附加字段 operator_id。
func (s *CertAdminService) Revoke(ctx context.Context, certID, reason, operatorID string) error {
	l := logger.LFromContext(ctx)

	ok, err := s.ca.Revoke(ctx, certID, reason)
	if err != nil {
		// E11：未登记 code 兜底必须输出携带原始 error 的审计（E9），单条落盘、随审计分流归档。
		return auditGRPCFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, err).
			WithMessage("failed to revoke certificate")
	}
	if !ok {
		// ca-svc 返 success=false 且无 error：不得继续同步 users（证书实际未吊销，
		// users 先行置 revoked 会造成账面吊销而证书仍可用的分裂态）
		logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failed")
		return apperr.ErrServiceUnavailable.WithMessage("failed to revoke certificate")
	}

	auditUserID := operatorID
	u, err := s.store.GetUserByCertID(ctx, certID)
	switch {
	case errors.Is(err, model.ErrUserNotFound):
		// 孤儿证书（注册补偿残留等）：CA 已吊销而 users 无对应行，仅 WARN 不阻断
		l.Warn("certadmin: revoke: no user row for cert", zap.String("cert_id", certID))
	case err != nil:
		logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failed")
		return fmt.Errorf("certadmin: revoke: lookup user by cert: %w", err)
	default:
		auditUserID = u.ID
		// U4 守卫条件：仅当 users.cert_id 仍等于本次被吊销的 cert_id 才回写。
		// marked=false = 用户已补发换证（cert_id 指向新证），只 WARN 不回写三字段。
		marked, err := s.store.MarkCertRevoked(ctx, certID, time.Now())
		if err != nil {
			logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failed")
			return fmt.Errorf("certadmin: revoke: mark cert revoked: %w", err)
		}
		if !marked {
			l.Warn("certadmin: revoke: cert_id guard mismatch (user reissued), skip users write",
				zap.String("cert_id", certID))
		}
	}

	logger.AuditWithFields(l, auditUserID, auditActionCertRevoked, "cert:"+certID, "revoked",
		zap.String("operator_id", operatorID))
	return nil
}

// ReissueResponse 补发成功响应（新证书信息）。
type ReissueResponse struct {
	UserID       string    `json:"user_id"`
	CertID       string    `json:"cert_id"`
	CertIssuedAt time.Time `json:"cert_issued_at"`
}

// Reissue 用户自助补发证书（U21 ③，公钥只能来自用户自己的浏览器，CL2 私钥
// 托管模型）。强制 PoP，与注册同口径：GETDEL 单次消耗 nonce + 公钥校验 +
// 双重哈希验签（nonce_id 即本端点的请求级幂等键——同一 nonce_id 重复提交不再次
// 签发；已被消费 → 400）。先签发新证并覆盖 users 三字段（cert_status 取签发
// 响应，CA2），再吊销旧证（reason=superseded；吊销不回写 users——受 U4 守卫
// 保护，users.cert_id 已指向新证；吊销超时经 GetCertificate 分类：已 revoked
// 幂等跳过 / 仍 active 记补偿指标 + 审计，不回滚新证、不影响成功响应）。
//
// 失败语义（与注册 Saga 同款补偿模式）：
//   - PoP 失败 → 400 + 审计 result=pop_invalid，无副作用；
//   - Issue 失败 → 旧证不动，无副作用；
//   - SetCertFields 落库失败 → Revoke 新证补偿（补偿失败记指标 + 审计）
//     → 503，旧证三字段未动仍有效。
func (s *CertAdminService) Reissue(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*ReissueResponse, error) {
	l := logger.LFromContext(ctx)

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("user does not exist")
		}
		return nil, fmt.Errorf("certadmin: reissue: get user: %w", err)
	}
	if u.CertID == nil || *u.CertID == "" {
		// 无证可补（员工角色 cert 三字段恒 NULL；客户/供应商注册即签发，U2/U4）
		return nil, apperr.ErrInvalidParam.WithMessage("no certificate to reissue")
	}
	oldCertID := *u.CertID

	// PoP（U21 ③ 强制，与注册同口径）：GETDEL 单次消耗 + 验签失败 400 + 审计 pop_invalid
	if nonceID == "" {
		return nil, apperr.ErrInvalidParam.WithMessage("nonce_id is required")
	}
	nonce, ok, err := s.challenge.Consume(ctx, nonceID)
	if err != nil {
		return nil, fmt.Errorf("certadmin: reissue: consume nonce: %w", err)
	}
	if !ok {
		return nil, apperr.ErrInvalidParam.WithMessage("nonce_id is invalid or has been consumed")
	}
	if err := VerifyPoP(u.Email, publicKeyPEM, nonce, popSignature); err != nil {
		logger.AuditFailure(l, userID, auditActionCertReissued, "user:"+userID, "pop_invalid")
		return nil, apperr.ErrInvalidParam.WithMessage("invalid proof of possession")
	}

	// ① 签发新证（事务外；失败无副作用，旧证不动）
	newCertID, newCertStatus, err := s.ca.Issue(ctx, userID, u.Email, publicKeyPEM)
	if err != nil {
		// E11：未登记 code 兜底必须输出携带原始 error 的审计（E9），单条落盘。
		return nil, auditGRPCFailure(l, userID, auditActionCertReissued, "user:"+userID, err).
			WithMessage("failed to reissue certificate")
	}

	// ② 三字段覆盖为新证（cert_status 取签发响应 status，CA2 / U4 同口径；
	// 落库失败 → 补偿吊销新证，杜绝"新孤儿证+账面旧证"不一致）
	issuedAt := time.Now()
	updated, err := s.store.SetCertFields(ctx, userID, oldCertID, newCertID, newCertStatus, &issuedAt, time.Now())
	if err != nil {
		s.compensateNewCert(ctx, userID, newCertID, u.Email)
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to reissue certificate, please try again later")
	}
	if !updated {
		// 并发补发已把 users.cert_id 换走：补偿吊销本次新证，避免孤儿 active 证书。
		s.compensateNewCert(ctx, userID, newCertID, u.Email)
		return nil, apperr.ErrFailedPrecondition.WithMessage("certificate changed concurrently, please retry")
	}

	// ③ 吊销旧证（reason=superseded；不回写 users 三字段——U4 守卫：users.cert_id
	// 已指向新证 ≠ 被吊销旧证，回写会把新证误标 revoked，等同「补发即作废」。
	// 复用 compensateRevoke 统一出口：失败记指标 + 审计，不影响成功响应。）
	_ = compensateRevoke(context.WithoutCancel(ctx), s.ca, compensateTarget{
		certID:   oldCertID,
		reason:   revokeReasonReissued,
		operator: userID,
		action:   auditActionCertReissued,
		resource: "user:" + userID,
		extra:    []zap.Field{zap.String("email", logger.MaskEmail(u.Email))},
	})

	logger.Audit(l, userID, auditActionCertReissued, "user:"+userID, "success")
	return &ReissueResponse{UserID: userID, CertID: newCertID, CertIssuedAt: issuedAt}, nil
}

// compensateNewCert 补发落库失败后的补偿：吊销本次新证（补偿失败由 compensateRevoke
// 记指标 + 审计），随后按业务原因补记失败审计。
func (s *CertAdminService) compensateNewCert(ctx context.Context, userID, certID, email string) {
	if compensateRevoke(context.WithoutCancel(ctx), s.ca, compensateTarget{
		certID:   certID,
		reason:   revokeReasonUserWriteFailed,
		operator: userID,
		action:   auditActionCertReissued,
		resource: "user:" + userID,
		extra:    []zap.Field{zap.String("email", logger.MaskEmail(email))},
	}) == nil {
		logger.AuditFailure(logger.LFromContext(ctx), userID, auditActionCertReissued, "user:"+userID, "failed")
	}
}

// VerifyResponse 调试验签响应（§9.1 L978：{valid, reason_code?, message?}——
// reason_code / message 仅 valid=false 时下发，与 reason_code 同源）。
type VerifyResponse struct {
	Valid      bool   `json:"valid"`
	ReasonCode string `json:"reason_code,omitempty"`
	Message    string `json:"message,omitempty"`
}

// mapReasonCode ca-svc VerifySignatureResponse.reason 自由文本 → reason_code 的
// 最佳努力 substring 映射（U21 ② 唯一登记处；未命中一律 other 兜底，不得因未命中
// 而失败或拒绝响应）。CA3 明令调用方不得按文案分支——本表仅做展示映射。
func mapReasonCode(reason string) string {
	r := strings.ToLower(reason)
	switch {
	case strings.Contains(r, "certificate revoked"):
		return "certificate_revoked"
	case strings.Contains(r, "certificate expired"):
		return "cert_expired"
	case strings.Contains(r, "certificate not yet valid"):
		return "cert_not_yet_valid"
	case strings.Contains(r, "signature verification failed"):
		return "signature_verification_failed"
	default:
		return "other"
	}
}

// reasonCodeMessage reason_code 同源的稳定英文文案（E10：契约文案一律英文；
// 前端仅据 HTTP 503 与 valid=false 分支（AD69），reason_code/message 仅供展示）。
func reasonCodeMessage(code string) string {
	switch code {
	case "certificate_revoked":
		return "certificate has been revoked"
	case "cert_expired":
		return "certificate has expired"
	case "cert_not_yet_valid":
		return "certificate is not yet valid"
	case "signature_verification_failed":
		return "signature verification failed"
	default:
		return "verification failed"
	}
}

// DebugVerify 调试验签（U21 ②，管理员）：document_hash 已由 handler 侧 hex 解码为
// 32 字节、verify_at 已解析为 Timestamp（§9.1 L978 入参解码与透传义务）；本层
// 原样透传 ca-svc（未传则留空由 ca-svc 按当前时刻判定，CA9 as-of）。
// 审计（U11 收敛口径）：验签通过 result=success、不通过 rejected、调用失败 failed。
func (s *CertAdminService) DebugVerify(ctx context.Context, certID string, docHash, signature []byte, verifyAt *time.Time, operatorID string) (*VerifyResponse, error) {
	l := logger.LFromContext(ctx)

	valid, reason, err := s.ca.Verify(ctx, certID, docHash, signature, verifyAt)
	if err != nil {
		// E11：未登记 code 兜底必须输出携带原始 error 的审计（E9），单条落盘。
		return nil, auditGRPCFailure(l, operatorID, auditActionCertVerify, "cert:"+certID, err).
			WithMessage("signature verification failed")
	}

	result := "rejected"
	if valid {
		result = "success"
	}
	logger.Audit(l, operatorID, auditActionCertVerify, "cert:"+certID, result)

	resp := &VerifyResponse{Valid: valid}
	if !valid {
		code := mapReasonCode(reason)
		resp.ReasonCode = code
		resp.Message = reasonCodeMessage(code)
	}
	return resp, nil
}
