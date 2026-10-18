package handler

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/gin-gonic/gin"
)

// authSvc 窄接口：AuthHandler 仅消费 AuthService 的 4 个方法。
// 接口定义在使用处（消费方惯例），service 为具体结构体，handler 测试靠窄接口 mock。
type authSvc interface {
	Login(ctx context.Context, email, password string) (*service.LoginTokens, error)
	Refresh(ctx context.Context, oldRefreshToken string) (accessToken, refreshToken string, err error)
	ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error
	Logout(ctx context.Context, userID string) error
}

// registerSvc 窄接口：AuthHandler 仅消费 RegisterService.Register。
type registerSvc interface {
	Register(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error)
}

// otpSvc 窄接口：AuthHandler 仅消费 OTPService.SendOTP。
type otpSvc interface {
	SendOTP(ctx context.Context, to string) (string, error)
}

// AuthHandler 登录/刷新/改密/登出/OTP 发送/注册 6 端点（U2/U4/U5/U6）。
// 入站薄壳：binding → 调 service → 错误映射 → 响应，业务逻辑不落本层。
type AuthHandler struct {
	authSvc     authSvc
	registerSvc registerSvc
	otpSvc      otpSvc
}

// NewAuthHandler 构造 AuthHandler（依赖注入即构造函数参数）。
func NewAuthHandler(authSvc authSvc, registerSvc registerSvc, otpSvc otpSvc) *AuthHandler {
	return &AuthHandler{authSvc: authSvc, registerSvc: registerSvc, otpSvc: otpSvc}
}

type otpSendReq struct {
	Email string `json:"email" binding:"required,email"`
}

// OTPSend POST /api/v1/auth/otp/send（公开，U2）。成功 204 不返回验证码。
func (h *AuthHandler) OTPSend(c *gin.Context) {
	var req otpSendReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid email format"))
		return
	}
	if _, err := h.otpSvc.SendOTP(c.Request.Context(), req.Email); err != nil {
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
	// `min=1,max=9` 只会形成无同步机制的第二事实源——locale 区域表一旦调整，
	// binding 层会静默放行越界值。
	RegionID     int    `json:"region_id" binding:"required"`
	Language     string `json:"language" binding:"required"`
	PublicKeyPem string `json:"public_key_pem" binding:"required"`
	// role 白名单 customer/supplier（公开端点提权防线），缺省 customer；
	// 内部角色（admin/senior_admin/sales/…）一律 400，员工经 U18 员工创建入口。
	Role    string `json:"role" binding:"omitempty,oneof=customer supplier"`
	SalesNO string `json:"sales_no"`
	Code    string `json:"code" binding:"required"`
}

// Register POST /api/v1/auth/register（公开，U4）。成功 201。
func (h *AuthHandler) Register(c *gin.Context) {
	var req registerReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("invalid registration parameters"))
		return
	}
	// 密码强度/姓名服务端复查：与 service 层同规则（单一事实源 model.ValidPassword/MaxNameLen），
	// 提前拦截弱输入（GC6），service 层仍做最终防线。
	if !model.ValidPassword(req.Password) {
		respondError(c, apperr.ErrInvalidParam.WithMessage("password too weak: at least 8 characters containing letters and digits"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > model.MaxNameLen {
		respondError(c, apperr.ErrInvalidParam.WithMessage("name is required and must not exceed 128 characters"))
		return
	}
	if req.Role == "" {
		req.Role = model.RoleCustomer
	}
	resp, err := h.registerSvc.Register(c.Request.Context(), service.RegisterReq{
		Email:        req.Email,
		Password:     req.Password,
		Name:         name,
		Country:      req.Country,
		RegionID:     req.RegionID,
		Language:     req.Language,
		PublicKeyPem: req.PublicKeyPem,
		Role:         req.Role,
		SalesNO:      req.SalesNO,
		Code:         req.Code,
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

// Login POST /api/v1/auth/login（公开，U5）。成功 200 {access_token, refresh_token, must_change_password}。
func (h *AuthHandler) Login(c *gin.Context) {
	var req loginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, apperr.ErrInvalidParam.WithMessage("email or password is required"))
		return
	}
	tokens, err := h.authSvc.Login(c.Request.Context(), req.Email, req.Password)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, tokens)
}

type refreshReq struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

// Refresh POST /api/v1/auth/refresh（公开，U6）。成功 200 {access_token, refresh_token}。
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
	c.JSON(http.StatusOK, gin.H{"access_token": accessToken, "refresh_token": refreshToken})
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
// 服务端吊销全部 refresh token（revoked-at 时间戳），前端清除本地 token（CL5）。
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
