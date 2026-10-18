package handler

import (
	"context"
	"encoding/base64"
	"net/http"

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
	DebugVerify(ctx context.Context, certID string, docHash, signature []byte, operatorID string) (*service.VerifyResponse, error)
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

// List GET /api/v1/admin/certificates（U13 ①，分页 + cert_status 筛选 + 模糊搜索）。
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

type revokeReq struct {
	Reason string `json:"reason" binding:"required"`
}

// Revoke POST /api/v1/admin/certificates/:certID/revoke（U13 ②，GC8 敏感操作：
// 操作者角色由路由层 RequireRole 校验，吊销仅对未来生效）。
func (h *CertHandler) Revoke(c *gin.Context) {
	certID := c.Param("certID")
	var req revokeReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("revocation reason is required"))
		return
	}
	if err := h.certAdminSvc.Revoke(c.Request.Context(), certID, req.Reason, middleware.CtxUserID(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// verifyReq 调试验签入参：document_hash（SHA-256 32 字节）/signature（≤4096 字节）
// 经标准 base64 传输，长度口径与 proto buf.validate 注解对齐（CA3）。
type verifyReq struct {
	CertID       string `json:"cert_id" binding:"required"`
	DocumentHash string `json:"document_hash" binding:"required"`
	Signature    string `json:"signature" binding:"required"`
}

// Verify POST /api/v1/admin/certificates/verify（U13 ② 调试验签）。
func (h *CertHandler) Verify(c *gin.Context) {
	var req verifyReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("signature verification parameters are required"))
		return
	}
	docHash, err := base64.StdEncoding.DecodeString(req.DocumentHash)
	if err != nil || len(docHash) != 32 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("document_hash must be base64-encoded SHA-256 (32 bytes)"))
		return
	}
	signature, err := base64.StdEncoding.DecodeString(req.Signature)
	if err != nil || len(signature) == 0 || len(signature) > 4096 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("signature must be base64-encoded and not exceed 4096 bytes"))
		return
	}
	resp, err := h.certAdminSvc.DebugVerify(c.Request.Context(), req.CertID, docHash, signature, middleware.CtxUserID(c))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
