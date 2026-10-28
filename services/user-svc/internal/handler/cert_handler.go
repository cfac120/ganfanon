package handler

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
)

// certAdminSvc 窄接口：CertHandler 消费 CertAdminService 的方法子集。
// UserHandler 的补发（Reissue）在 user_handler.go 定义自己的接口（接口在使用处定义）。
type certAdminSvc interface {
	ListCertificates(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error)
	Revoke(ctx context.Context, certID, reason, operatorID string) error
	DebugVerify(ctx context.Context, certID string, docHash, signature []byte, verifyAt *time.Time, operatorID string) (*service.VerifyResponse, error)
}

// CertHandler 证书列表/吊销/调试验签（U13 管理员 REST，RequireRole(admin, senior_admin)）。
type CertHandler struct {
	certAdminSvc certAdminSvc
}

// NewCertHandler 构造 CertHandler。
func NewCertHandler(certAdminSvc certAdminSvc) *CertHandler {
	return &CertHandler{certAdminSvc: certAdminSvc}
}

// certListQuery 证书列表查询参数：共享分页 + cert_status 筛选 + q 模糊搜索。
type certListQuery struct {
	middleware.PagingQuery
	Status string `form:"status" binding:"omitempty,oneof=active revoked"`
	Q      string `form:"q"`
}

// List GET /api/v1/admin/certificates（U21 ①，分页 + cert_status 筛选 + 模糊搜索）。
func (h *CertHandler) List(c *gin.Context) {
	var req certListQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid pagination or filter parameters"))
		return
	}
	resp, err := h.certAdminSvc.ListCertificates(c.Request.Context(), store.CertQuery{
		Search:   req.Q,
		Status:   req.Status,
		Page:     req.Page,
		PageSize: req.PageSize,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

// revokeReq 吊销入参：reason 可选（§9.1 L977：请求体可携 reason，透传
// RevokeCertificate 落 certificates.reason，CA7）。
type revokeReq struct {
	Reason string `json:"reason"`
}

// Revoke POST /api/v1/admin/certificates/:certID/revoke（U13 ②，GC8 敏感操作：
// 操作者角色由路由层 RequireRole 校验，吊销仅对未来生效）。成功 204 无响应体。
func (h *CertHandler) Revoke(c *gin.Context) {
	certID := c.Param("certID")
	var req revokeReq
	// reason 可选：仅“完全空 body”按未提供处理；截断 JSON / 类型错误必须 400，
	// 不得把畸形请求当作无 reason 继续执行不可逆吊销。
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid request body"))
		return
	}
	if err := h.certAdminSvc.Revoke(c.Request.Context(), certID, req.Reason, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// verifyReq 调试验签入参（§9.1 L978：{cert_id, document_hash, signature, verify_at?}——
// 前三项必填；document_hash 为 64 字符小写 hex（SHA-256），user-svc 必须 hex 解码为
// 32 字节再填 proto 请求——原样传 64 字符会被 protovalidate 拒成 InvalidArgument、
// 误报为验签不通过；signature 为 base64 编码的签名字节（≤4096，CA2）；
// verify_at 为 ISO 8601 解析后原样透传 ca-svc（CA9 as-of，未传留空按当前时刻）。
type verifyReq struct {
	CertID       string `json:"cert_id" binding:"required"`
	DocumentHash string `json:"document_hash" binding:"required,len=64"`
	Signature    string `json:"signature" binding:"required"`
	VerifyAt     string `json:"verify_at"`
}

// Verify POST /api/v1/admin/certificates/verify（U21 ② 调试验签）。
// 成功 200 {valid, reason_code?, message?}；错误码经 E7 统一映射
// （Unavailable→503、FailedPrecondition→409，由 service 层 AppError 承载）。
func (h *CertHandler) Verify(c *gin.Context) {
	var req verifyReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("signature verification parameters are required"))
		return
	}
	docHash, err := hex.DecodeString(req.DocumentHash)
	if err != nil || len(docHash) != 32 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("document_hash must be a 64-character hex-encoded SHA-256 digest"))
		return
	}
	signature, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || len(signature) == 0 || len(signature) > 4096 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("signature must be base64-encoded and not exceed 4096 bytes"))
		return
	}
	var verifyAt *time.Time
	if req.VerifyAt != "" {
		t, err := time.Parse(time.RFC3339, req.VerifyAt)
		if err != nil {
			respondError(c, apperr.ErrInvalidParam.WithMessage("verify_at must be an ISO 8601 timestamp"))
			return
		}
		verifyAt = &t
	}
	resp, err := h.certAdminSvc.DebugVerify(c.Request.Context(), req.CertID, docHash, signature, verifyAt, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
