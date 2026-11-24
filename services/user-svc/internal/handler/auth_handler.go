package handler

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/gin-gonic/gin"
)

// authSvc 窄接口：AuthHandler 仅消费 AuthService 的认证域方法。
// 接口定义在使用处（消费方惯例），service 为具体结构体，handler 测试靠窄接口 mock。
type authSvc interface {
	Login(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error)
	Refresh(ctx context.Context, oldRefreshToken string) (accessToken, refreshToken string, err error)
	ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error
	Logout(ctx context.Context, userID string) error
	SendResetOTP(ctx context.Context, email string) error
	ResetPassword(ctx context.Context, email, code, newPassword string) error
}

// registerSvc 窄接口：AuthHandler 消费 RegisterService.Register 与注册 OTP 编排。
type registerSvc interface {
	Register(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error)
	SendRegisterOTP(ctx context.Context, email string) error
}

// challengeSvc 窄接口：注册 PoP nonce 签发。
type challengeSvc interface {
	Create(ctx context.Context) (nonceID, nonce string, err error)
}

// AuthHandler challenge / OTP 发送 / 注册 / 登录 / 刷新 / 改密 / 登出 /
// 密码重置 9 端点（U2/U4/U5/U6）。
// 入站薄壳：binding → 调 service → 错误映射 → 响应，业务逻辑不落本层。
type AuthHandler struct {
	authSvc           authSvc
	registerSvc       registerSvc
	challenge         challengeSvc
	trustedProxyCIDRs []netip.Prefix
}

// NewAuthHandler 构造 AuthHandler（依赖注入即构造函数参数）。
func NewAuthHandler(authSvc authSvc, registerSvc registerSvc, challengeSvc challengeSvc, trustedProxyCIDRs []netip.Prefix) *AuthHandler {
	return &AuthHandler{authSvc: authSvc, registerSvc: registerSvc, challenge: challengeSvc, trustedProxyCIDRs: trustedProxyCIDRs}
}

// Challenge GET /api/v1/auth/challenge（公开，U2）：取注册/补发 PoP nonce，
// 响应 {nonce_id, nonce}——nonce_id 是 Redis 键 user:challenge:{nonce_id} 的定位符，
// 注册 / 补发请求必须回传。
func (h *AuthHandler) Challenge(c *gin.Context) {
	nonceID, nonce, err := h.challenge.Create(c.Request.Context())
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"nonce_id": nonceID, "nonce": nonce})
}

type otpSendReq struct {
	Email string `json:"email" binding:"required,email"`
}

// OTPSend POST /api/v1/auth/otp/send（公开，U2）。成功 204 不返回验证码；
// 已注册邮箱同样 204 但改发「账号已存在」提示邮件（防枚举）。
func (h *AuthHandler) OTPSend(c *gin.Context) {
	var req otpSendReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid email format"))
		return
	}
	if err := h.registerSvc.SendRegisterOTP(c.Request.Context(), req.Email); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type registerReq struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
	Name     string `json:"name" binding:"required"`
	Country  string `json:"country" binding:"required"`
	// 只做 required（存在性）校验，**不在 binding 层写 min/max 值域**：区域值域的唯一
	// 判据是 pkg/locale.ValidRegionIDInt（服务层 register.go 已复查），此处再抄一份
	// `min=1,max=9` 只会形成无同步机制的第一事实源——locale 区域表一旦调整，
	// binding 层会静默放行越界值。
	RegionID     int    `json:"region_id" binding:"required"`
	Language     string `json:"language" binding:"required"`
	PublicKeyPem string `json:"public_key_pem" binding:"required"`
	// role 白名单 customer/supplier（公开端点提权防线），缺省 customer；
	// 内部角色（admin/senior_admin/sales/…）一律 400，员工经 U18 员工创建入口。
	Role            string `json:"role" binding:"omitempty,oneof=customer supplier"`
	SalesEmployeeNo string `json:"sales_employee_no"`
	Code            string `json:"code" binding:"required"`
	// PoP（U2）：nonce_id 必填（服务端凭它 GETDEL 定位 nonce）；pop_signature 为
	// base64 编码的 RSASSA-PKCS1-v1_5 签名（对 SHA-256(email‖pem‖nonce) 摘要签名）。
	NonceID      string `json:"nonce_id" binding:"required"`
	PopSignature string `json:"pop_signature" binding:"required"`
}

// Register POST /api/v1/auth/register（公开，U2/U4）。成功 201，响应
// {user_id, role, status, cert_id, sales_id, sales_bind_fallback}（§9.1 L966）。
func (h *AuthHandler) Register(c *gin.Context) {
	var req registerReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid registration parameters"))
		return
	}
	// 密码强度/姓名服务端复查：与 service 层同规则（单一事实源 model.ValidPassword/MaxNameLen），
	// 提前拦截弱输入（GC6），service 层仍做最终防线。
	if !model.ValidPassword(req.Password) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("password too weak: 10-128 characters containing letters and digits"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required and must not exceed 128 characters"))
		return
	}
	popSig, err := base64.StdEncoding.DecodeString(req.PopSignature)
	if err != nil || len(popSig) == 0 {
		respondError(c, apperr.ErrInvalidParam.WithMessage("pop_signature must be base64-encoded"))
		return
	}
	if req.Role == "" {
		req.Role = jwtx.RoleCustomer
	}
	resp, err := h.registerSvc.Register(c.Request.Context(), service.RegisterReq{
		Email:           req.Email,
		Password:        req.Password,
		Name:            name,
		Country:         req.Country,
		RegionID:        req.RegionID,
		Language:        req.Language,
		PublicKeyPem:    req.PublicKeyPem,
		Role:            req.Role,
		SalesEmployeeNo: req.SalesEmployeeNo,
		Code:            req.Code,
		NonceID:         req.NonceID,
		PopSignature:    popSig,
	})
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusCreated, resp)
}

type loginReq struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
}

// Login POST /api/v1/auth/login（公开，U5）。成功 200
// {access_token, refresh_token, expires_in, must_change_password}（U6 权威清单）。
// clientIP 仅信任受信 gateway 覆盖后的单 IP XFF；非受信直连取真实 TCP 对端，
// 防止伪造头换桶或空 IP 跳过 IP 维度限流。
func (h *AuthHandler) Login(c *gin.Context) {
	var req loginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("email or password is required"))
		return
	}
	clientIP, err := resolveClientIP(c.Request, h.trustedProxyCIDRs)
	if err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid client IP"))
		return
	}
	tokens, err := h.authSvc.Login(c.Request.Context(), req.Email, req.Password, clientIP)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, tokens)
}

// resolveClientIP 只让受信 gateway 使用单 IP XFF；非受信直连忽略转发头。
// 受信对端给出缺失、多段或非法 XFF 时 fail-closed，避免空 IP 跳过登录限流。
func resolveClientIP(r *http.Request, trusted []netip.Prefix) (string, error) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	peerIP := peer.Addr().Unmap()
	trustedPeer := false
	for _, prefix := range trusted {
		if prefix.Contains(peerIP) {
			trustedPeer = true
			break
		}
	}
	if !trustedPeer {
		return peerIP.String(), nil
	}
	raw := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if raw == "" || strings.Contains(raw, ",") {
		return "", apperr.ErrInvalidParam
	}
	clientIP, err := netip.ParseAddr(raw)
	if err != nil {
		return "", apperr.ErrInvalidParam
	}
	return clientIP.Unmap().String(), nil
}

type refreshReq struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

// Refresh POST /api/v1/auth/refresh（公开，U6，豁免 JWTAuth——以请求体 refresh token
// 认证）。成功 200 {access_token, refresh_token, expires_in}（U6 权威清单：
// 不重复下发 must_change_password——该标记以 GET /users/me 为准）。
func (h *AuthHandler) Refresh(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("refresh token is required"))
		return
	}
	accessToken, refreshToken, err := h.authSvc.Refresh(c.Request.Context(), req.RefreshToken)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"expires_in":    service.AccessTokenTTLSeconds,
	})
}

type changePasswordReq struct {
	OldPassword string `json:"old_password" binding:"required"`
	NewPassword string `json:"new_password" binding:"required"`
}

// ChangePassword POST /api/v1/auth/change-password（登录态全角色，U6）。
// user_id 取自认证上下文（self 组挂 M4 JWTAuth 中间件，自行验签），路径无 id。
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		respondError(c, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
		return
	}
	var req changePasswordReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("password is required"))
		return
	}
	if err := h.authSvc.ChangePassword(c.Request.Context(), userID, req.OldPassword, req.NewPassword); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Logout POST /api/v1/auth/logout（登录态全角色，U6）。
// 服务端吊销全部 refresh token，前端清除本地 token（CL5）。
func (h *AuthHandler) Logout(c *gin.Context) {
	userID := middleware.CtxUserID(c)
	if userID == "" {
		respondError(c, apperr.ErrUnauthorized.WithMessage("missing identity headers"))
		return
	}
	if err := h.authSvc.Logout(c.Request.Context(), userID); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type passwordResetOTPSendReq struct {
	Email string `json:"email" binding:"required,email"`
}

// PasswordResetOTPSend POST /api/v1/auth/password-reset/otp/send（公开，U6）：
// 按邮箱发送重置 OTP（复用 U2 两道闸门，purpose=reset）。已注册邮箱才发信，
// 未注册同样返回 204 不发信以维持防枚举。
func (h *AuthHandler) PasswordResetOTPSend(c *gin.Context) {
	var req passwordResetOTPSendReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid email format"))
		return
	}
	if err := h.authSvc.SendResetOTP(c.Request.Context(), req.Email); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type passwordResetReq struct {
	Email       string `json:"email" binding:"required,email"`
	Code        string `json:"code" binding:"required"`
	NewPassword string `json:"new_password" binding:"required"`
}

// PasswordReset POST /api/v1/auth/password-reset（公开，U6）：校验 OTP + 新口令
// （强度同 U25）重置；成功后 RevokeAll 吊销全部会话（fail-closed 同改密时序）。
func (h *AuthHandler) PasswordReset(c *gin.Context) {
	var req passwordResetReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("email, code and new_password are required"))
		return
	}
	if err := h.authSvc.ResetPassword(c.Request.Context(), req.Email, req.Code, req.NewPassword); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
