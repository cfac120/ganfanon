package service

import (
	"context"
	"errors"
	"fmt"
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

// compensateRevoke 是 CA 补偿吊销的统一出口（注册 Saga 步骤⑤ 失败与
// certadmin 补发路径共用）：调 ca-svc Revoke，成功返 nil（业务失败审计由
// 调用方按自身业务原因补记）；失败记 user_ca_compensation_failure_total +
// ERROR 日志 + compensation_revoke_failed 审计后返回 err（孤儿证书二期定时
// 清理，requirements.md §4.1 崩溃边界）。ctx 由调用方以 WithoutCancel 剥离
// 请求取消——补偿必须独立完成（3s 上限由 client 拦截器兜底）。
func compensateRevoke(ctx context.Context, ca client.Client, certID, reason, operatorID, auditAction, resource string, extraFields ...zap.Field) error {
	l := logger.LFromContext(ctx)
	ok, err := ca.Revoke(ctx, certID, reason)
	if err == nil && !ok {
		err = errors.New("ca client: revoke returned success=false")
	}
	if err != nil {
		UserCACompensationFailureTotal.Inc()
		fields := append([]zap.Field{
			zap.String("cert_id", certID),
			zap.String("reason", reason),
			zap.Error(err),
		}, extraFields...)
		l.Error(auditAction+": compensation revoke failed", fields...)
		logger.AuditFailure(l, operatorID, auditAction, resource, "compensation_revoke_failed")
		return err
	}
	return nil
}

// normalizeListPaging 校验分页参数并把 db.Paginate 的裸错误映射为 400（GC23）。
// 归一化后的 page/page_size 直接从 limit/offset 反推（pageSize=limit，
// page=offset/limit+1），不重复 Paginate 内部已有的归一化逻辑。
// 列表类 service（U13/U16/U18/U19）共用；store 层 Paginate 错误无哨兵可辨，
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
	store store.Store
	ca    client.Client
}

func NewCertAdminService(store store.Store, ca client.Client) *CertAdminService {
	return &CertAdminService{store: store, ca: ca}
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

// ListCertificates 分页查询已签发证书（U13：仅 cert_id IS NOT NULL 行，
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

// Revoke 管理员吊销证书（U13）：先调 ca-svc 吊销（NotFound → 404）→
// 经 cert_id 定位 users 行同步 cert_status（双向幂等：ca-svc 对已吊销返
// success，users 同步亦幂等，可安全重试）。
func (s *CertAdminService) Revoke(ctx context.Context, certID, reason, operatorID string) error {
	l := logger.LFromContext(ctx)

	ok, err := s.ca.Revoke(ctx, certID, reason)
	if err != nil {
		logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failure")
		// E11：未登记 code 兜底必须留 WARN 痕迹（原始 error 走配对业务日志，trace_id 关联）
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			l.Warn("certadmin: revoke fell back to ErrInternal", zap.Error(err))
		}
		return appErr.WithMessage("failed to revoke certificate")
	}
	if !ok {
		// ca-svc 返 success=false 且无 error：不得继续同步 users（证书实际未吊销，
		// users 先行置 revoked 会造成账面吊销而证书仍可用的分裂态）
		logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failure")
		return apperr.ErrServiceUnavailable.WithMessage("failed to revoke certificate")
	}

	auditUserID := operatorID
	u, err := s.store.GetUserByCertID(ctx, certID)
	switch {
	case errors.Is(err, model.ErrUserNotFound):
		// 孤儿证书（注册补偿残留等）：CA 已吊销而 users 无对应行，仅 WARN 不阻断
		l.Warn("certadmin: revoke: no user row for cert", zap.String("cert_id", certID))
	case err != nil:
		logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failure")
		return fmt.Errorf("certadmin: revoke: lookup user by cert: %w", err)
	default:
		auditUserID = u.ID
		// cert_issued_at 正常路径必有；nil 为数据异常态，原样传 nil 写回 NULL，
		// 不得用 time.Now() 伪造签发时间（审查 L12）
		if err := s.store.UpdateCertFields(ctx, u.ID, certID, certStatusRevoked, u.CertIssuedAt); err != nil {
			logger.AuditFailure(l, operatorID, auditActionCertRevoked, "cert:"+certID, "failure")
			return fmt.Errorf("certadmin: revoke: sync cert fields: %w", err)
		}
	}

	logger.AuditWithFields(l, auditUserID, auditActionCertRevoked, "cert:"+certID, "success",
		zap.String("operator_id", operatorID))
	return nil
}

// ReissueResponse 补发成功响应（新证书信息）。
type ReissueResponse struct {
	UserID       string    `json:"user_id"`
	CertID       string    `json:"cert_id"`
	CertIssuedAt time.Time `json:"cert_issued_at"`
}

// Reissue 用户自助补发证书（U21，公钥只能来自用户自己的浏览器，CL2 私钥
// 托管模型）：先签发新证 → 三字段覆盖落库 → 再吊销旧证，顺序保证无
// "无有效证书"窗口。
//
// 失败语义（与注册 Saga 同款补偿模式）：
//   - Issue 失败 → 旧证不动，无副作用；
//   - UpdateCertFields 落库失败 → Revoke 新证补偿（补偿失败记指标 + ERROR
//     审计）→ 503，旧证三字段未动仍有效；
//   - 旧证吊销失败 → 不影响成功响应（用户已持有新证，ca-svc 吊销幂等，
//     旧证残留交审计/告警跟进）。
func (s *CertAdminService) Reissue(ctx context.Context, userID, publicKeyPEM string) (*ReissueResponse, error) {
	l := logger.LFromContext(ctx)

	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, model.ErrUserNotFound) {
			return nil, apperr.ErrNotFound.WithMessage("user does not exist")
		}
		return nil, fmt.Errorf("certadmin: reissue: get user: %w", err)
	}
	if u.CertID == nil || *u.CertID == "" {
		// 防御性：注册 Saga 保证正常用户必有证
		return nil, apperr.ErrInvalidParam.WithMessage("no certificate to reissue")
	}
	oldCertID := *u.CertID

	// ① 签发新证（事务外；失败无副作用，旧证不动）
	newCertID, newCertStatus, err := s.ca.Issue(ctx, userID, u.Email, publicKeyPEM)
	if err != nil {
		logger.AuditFailure(l, userID, auditActionCertReissued, "user:"+userID, "issue_certificate_failed")
		// E11：未登记 code 兜底必须留 WARN 痕迹（原始 error 走配对业务日志，trace_id 关联）
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			l.Warn("certadmin: reissue fell back to ErrInternal", zap.Error(err))
		}
		return nil, appErr.WithMessage("failed to reissue certificate")
	}

	// ② 三字段覆盖为新证（cert_status 取签发响应 status，CA2 / U4 同口径；
	// 落库失败 → 补偿吊销新证，杜绝"新孤儿证+账面旧证"不一致）
	issuedAt := time.Now()
	if err := s.store.UpdateCertFields(ctx, userID, newCertID, newCertStatus, &issuedAt); err != nil {
		if compensateRevoke(context.WithoutCancel(ctx), s.ca, newCertID, revokeReasonUserWriteFailed, userID,
			auditActionCertReissued, "user:"+userID, zap.String("email", u.Email)) == nil {
			logger.AuditFailure(l, userID, auditActionCertReissued, "user:"+userID, "update_cert_fields_failed")
		}
		return nil, apperr.ErrServiceUnavailable.WithMessage("failed to reissue certificate, please try again later")
	}

	// ③ 吊销旧证（复用 compensateRevoke 统一补偿出口：失败记指标 + ERROR 审计，
	// 不影响成功响应）
	_ = compensateRevoke(context.WithoutCancel(ctx), s.ca, oldCertID, revokeReasonReissued, userID,
		auditActionCertReissued, "user:"+userID, zap.String("email", u.Email))

	logger.Audit(l, userID, auditActionCertReissued, "user:"+userID, "success")
	return &ReissueResponse{UserID: userID, CertID: newCertID, CertIssuedAt: issuedAt}, nil
}

// VerifyResponse 调试验签结果（ca-svc 透传）。
type VerifyResponse struct {
	Valid  bool   `json:"valid"`
	Reason string `json:"reason"`
}

// DebugVerify 调试验签（U13 管理员），client.Verify 透传：
// valid/invalid 均为正常业务结果（INFO 审计），ca-svc 调用失败才记失败审计。
// operatorID 由 handler 从认证上下文传入，审计可追责到操作者。
func (s *CertAdminService) DebugVerify(ctx context.Context, certID string, docHash, signature []byte, operatorID string) (*VerifyResponse, error) {
	l := logger.LFromContext(ctx)

	valid, reason, err := s.ca.Verify(ctx, certID, docHash, signature)
	if err != nil {
		logger.AuditFailure(l, operatorID, auditActionCertVerify, "cert:"+certID, "failure")
		// E11：未登记 code 兜底必须留 WARN 痕迹（原始 error 走配对业务日志，trace_id 关联）
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			l.Warn("certadmin: verify fell back to ErrInternal", zap.Error(err))
		}
		return nil, appErr.WithMessage("signature verification failed")
	}

	result := "invalid"
	if valid {
		result = "valid"
	}
	logger.Audit(l, operatorID, auditActionCertVerify, "cert:"+certID, result)
	return &VerifyResponse{Valid: valid, Reason: reason}, nil
}
