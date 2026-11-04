package handler

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
)

// customerSvc 窄接口：UserHandler 消费 UpdateUserName 与 GetMe（U16 / U23），
// CustomerHandler 消费列表/详情/换绑。接口定义在最先出现的使用处，
// *service.CustomerService 整体满足。
type customerSvc interface {
	ListCustomers(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error)
	GetCustomer(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error)
	BindSales(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error)
	UpdateUserName(ctx context.Context, userID, newName string) (string, error)
	GetMe(ctx context.Context, userID string) (*service.MeResponse, error)
}

// certReissueSvc 窄接口：UserHandler 仅消费 CertAdminService.Reissue（U21 自助补发）。
type certReissueSvc interface {
	Reissue(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error)
}

// UserHandler 当前用户信息（U23）/ 姓名变更（U16 仅本人）+ 证书自助补发（U21 仅本人）
// 3 端点。登录态、无角色门禁：路径无 id，user_id 取自认证上下文（无资源归属校验）。
type UserHandler struct {
	customerSvc customerSvc
	certSvc     certReissueSvc
}

// NewUserHandler 构造 UserHandler。
func NewUserHandler(customerSvc customerSvc, certSvc certReissueSvc) *UserHandler {
	return &UserHandler{customerSvc: customerSvc, certSvc: certSvc}
}

// Me GET /api/v1/users/me（U23：登录态全 6 角色，仅返回本人）。
// SSR 每次渲染的权威取数入口（Header 用户名 / 账号安全页 / CL58 证书状态 /
// AD1 强制改密拦截刷新后仍生效）；不返回口令哈希与任何 token。
func (h *UserHandler) Me(c *gin.Context) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		respondError(c, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
		return
	}
	resp, err := h.customerSvc.GetMe(c.Request.Context(), userID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

type updateMyNameReq struct {
	Name string `json:"name" binding:"required"`
}

// UpdateMyName PUT /api/v1/users/me/name（U16，登录态全角色——仅本人由路径构造保证）。
func (h *UserHandler) UpdateMyName(c *gin.Context) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		respondError(c, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
		return
	}
	var req updateMyNameReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required and must not exceed 128 characters"))
		return
	}
	newName, err := h.customerSvc.UpdateUserName(c.Request.Context(), userID, name)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"name": newName})
}

type reissueReq struct {
	PublicKeyPem string `json:"public_key_pem" binding:"required"`
	// PoP（U21 ③ 强制，与注册同口径）：先 GET /auth/challenge 取 nonce，
	// 签名 SHA-256(email ‖ public_key_pem ‖ nonce)；nonce_id 即请求级幂等键
	//（GETDEL 单次消耗）。
	NonceID      string `json:"nonce_id" binding:"required"`
	PopSignature string `json:"pop_signature" binding:"required"`
}

// CertReissue POST /api/v1/users/me/certificate/reissue（U21 ③，登录态仅本人——
// 公钥只能来自用户自己的浏览器，CL2 私钥托管模型；customer 与 supplier 均可，
// 员工角色 cert 三字段 NULL → 400）。
func (h *UserHandler) CertReissue(c *gin.Context) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		respondError(c, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
		return
	}
	var req reissueReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("public_key_pem, nonce_id and pop_signature are required"))
		return
	}
	popSig, err := base64.StdEncoding.DecodeString(req.PopSignature)
	if err != nil || len(popSig) == 0 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("pop_signature must be base64-encoded"))
		return
	}
	resp, err := h.certSvc.Reissue(c.Request.Context(), userID, req.PublicKeyPem, req.NonceID, popSig)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
