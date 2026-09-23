package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockAuthSvc / mockRegisterSvc / mockOTPSvc 实现 handler 包窄接口（本测试文件即接口消费者）。
type mockAuthSvc struct {
	loginFn          func(ctx context.Context, email, password string) (*service.LoginTokens, error)
	refreshFn        func(ctx context.Context, oldRefreshToken string) (string, string, error)
	changePasswordFn func(ctx context.Context, userID, oldPassword, newPassword string) error
	logoutFn         func(ctx context.Context, userID string) error
}

func (m *mockAuthSvc) Login(ctx context.Context, email, password string) (*service.LoginTokens, error) {
	return m.loginFn(ctx, email, password)
}
func (m *mockAuthSvc) Refresh(ctx context.Context, oldRefreshToken string) (string, string, error) {
	return m.refreshFn(ctx, oldRefreshToken)
}
func (m *mockAuthSvc) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	return m.changePasswordFn(ctx, userID, oldPassword, newPassword)
}
func (m *mockAuthSvc) Logout(ctx context.Context, userID string) error {
	return m.logoutFn(ctx, userID)
}

type mockRegisterSvc struct {
	registerFn func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error)
}

func (m *mockRegisterSvc) Register(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
	return m.registerFn(ctx, req)
}

type mockOTPSvc struct {
	sendFn func(ctx context.Context, to string) (string, error)
}

func (m *mockOTPSvc) SendOTP(ctx context.Context, to string) (string, error) {
	return m.sendFn(ctx, to)
}

// newAuthHandler 构造带 mock 依赖的 AuthHandler。
func newAuthHandler(a *mockAuthSvc, r *mockRegisterSvc, o *mockOTPSvc) *handler.AuthHandler {
	return handler.NewAuthHandler(a, r, o)
}

// newJSONContext 构造带 JSON body 的测试 gin.Context。
// 实现已上移 pkg/testutil（跨服务单一事实源），此处转发保持既有测试调用稳定；
// 后续新服务直接使用 testutil.JSONContext。
func newJSONContext(t *testing.T, method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	return testutil.JSONContext(t, method, path, body)
}

// errBody 解码 FW10 错误响应体 {code, message, trace_id}。
func errBody(t *testing.T, w *httptest.ResponseRecorder) (code int, message string) {
	t.Helper()
	var resp struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp.Code, resp.Message
}

const validRegisterBody = `{"email":"buyer@example.com","password":"pass1234","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456"}`

func TestAuthHandler_OTPSend_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{
		sendFn: func(ctx context.Context, to string) (string, error) {
			assert.Equal(t, "buyer@example.com", to)
			return "123456", nil
		},
	})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

	h.OTPSend(c)
	c.Writer.WriteHeaderNow() // 直调方法不经 engine，204 状态需手动落头

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_OTPSend_InvalidEmail(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"not-an-email"}`)

	h.OTPSend(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_OTPSend_RateLimited(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{
		sendFn: func(ctx context.Context, to string) (string, error) {
			return "", &apperr.ErrRateLimitExceeded
		},
	})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

	h.OTPSend(c)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrRateLimitExceeded.Code, code)
}

func TestAuthHandler_OTPSend_SMTPDown(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{
		sendFn: func(ctx context.Context, to string) (string, error) {
			return "", apperr.ErrServiceUnavailable.WithMessage("smtp 不可达")
		},
	})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

	h.OTPSend(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrServiceUnavailable.Code, code)
}

func TestAuthHandler_Register_Success(t *testing.T) {
	var gotReq service.RegisterReq
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			gotReq = req
			return &service.RegisterResponse{UserID: "u1", Email: req.Email, CertID: "c1", SalesID: "s1"}, nil
		},
	}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

	h.Register(c)

	assert.Equal(t, http.StatusCreated, w.Code)
	// role 缺省 → customer（公开端点提权防线）
	assert.Equal(t, "customer", gotReq.Role)
	assert.Equal(t, "buyer@example.com", gotReq.Email)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "u1", resp["user_id"])
	assert.Equal(t, "c1", resp["cert_id"])
	assert.Equal(t, "s1", resp["sales_id"])
	assert.Contains(t, resp, "sales_bind_fallback")
}

func TestAuthHandler_Register_BindingInvalid(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", `{"email":"not-an-email"}`)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_Register_WeakPassword(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockOTPSvc{})
	body := `{"email":"buyer@example.com","password":"12345678","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456"}`

	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
	assert.False(t, called, "弱密码应在 binding 层拦截，不得进入 service")
}

func TestAuthHandler_Register_InvalidRole(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockOTPSvc{})
	body := strings.Replace(validRegisterBody, `"code":"123456"}`, `"code":"123456","role":"admin"}`, 1)

	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "非法 role 应在 binding 层拦截（提权防线）")
}

func TestAuthHandler_Register_OTPMissing(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	body := `{"email":"buyer@example.com","password":"pass1234","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY"}`

	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_Register_DuplicateEmail(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			return nil, apperr.ErrFailedPrecondition.WithMessage("邮箱已注册")
		},
	}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

	h.Register(c)

	assert.Equal(t, http.StatusConflict, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrFailedPrecondition.Code, code)
}

func TestAuthHandler_Register_CAFailure(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			return nil, apperr.ErrServiceUnavailable.WithMessage("CA 签发失败")
		},
	}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

	h.Register(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestAuthHandler_Login_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		loginFn: func(ctx context.Context, email, password string) (*service.LoginTokens, error) {
			assert.Equal(t, "buyer@example.com", email)
			assert.Equal(t, "pass1234", password)
			return &service.LoginTokens{AccessToken: "at", RefreshToken: "rt", MustChangePassword: true}, nil
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"buyer@example.com","password":"pass1234"}`)

	h.Login(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "at", resp["access_token"])
	assert.Equal(t, "rt", resp["refresh_token"])
	assert.Equal(t, true, resp["must_change_password"])
}

func TestAuthHandler_Login_WrongPassword(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		loginFn: func(ctx context.Context, email, password string) (*service.LoginTokens, error) {
			return nil, apperr.ErrUnauthorized.WithMessage("凭证错误")
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"buyer@example.com","password":"wrong"}`)

	h.Login(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrUnauthorized.Code, code)
}

func TestAuthHandler_Login_BindingInvalid(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"not-an-email","password":"x"}`)

	h.Login(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_Refresh_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		refreshFn: func(ctx context.Context, oldRefreshToken string) (string, string, error) {
			assert.Equal(t, "old-rt", oldRefreshToken)
			return "new-at", "new-rt", nil
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{"refresh_token":"old-rt"}`)

	h.Refresh(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "new-at", resp["access_token"])
	assert.Equal(t, "new-rt", resp["refresh_token"])
}

func TestAuthHandler_Refresh_MissingToken(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{}`)

	h.Refresh(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAuthHandler_Refresh_ReusedToken(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		refreshFn: func(ctx context.Context, oldRefreshToken string) (string, string, error) {
			return "", "", apperr.ErrUnauthorized.WithMessage("refresh token 复用，已吊销")
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{"refresh_token":"reused"}`)

	h.Refresh(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestAuthHandler_ChangePassword_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		changePasswordFn: func(ctx context.Context, userID, oldPassword, newPassword string) error {
			assert.Equal(t, "u1", userID)
			assert.Equal(t, "old-pass", oldPassword)
			assert.Equal(t, "new-pass1", newPassword)
			return nil
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"old-pass","new_password":"new-pass1"}`)
	c.Set("user_id", "u1")

	h.ChangePassword(c)
	c.Writer.WriteHeaderNow() // 直调方法不经 engine，204 状态需手动落头

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_ChangePassword_WrongOldPassword(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		changePasswordFn: func(ctx context.Context, userID, oldPassword, newPassword string) error {
			return apperr.ErrUnauthorized.WithMessage("旧密码错误")
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"wrong","new_password":"new-pass1"}`)
	c.Set("user_id", "u1")

	h.ChangePassword(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestAuthHandler_ChangePassword_MissingIdentity(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"x","new_password":"new-pass1"}`)

	h.ChangePassword(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestAuthHandler_Logout_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		logoutFn: func(ctx context.Context, userID string) error {
			assert.Equal(t, "u1", userID)
			return nil
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/logout", "")
	c.Set("user_id", "u1")

	h.Logout(c)
	c.Writer.WriteHeaderNow() // 直调方法不经 engine，204 状态需手动落头

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_Logout_RedisDown(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		logoutFn: func(ctx context.Context, userID string) error {
			return apperr.ErrServiceUnavailable.WithMessage("Redis 不可用")
		},
	}, &mockRegisterSvc{}, &mockOTPSvc{})
	c, w := newJSONContext(t, http.MethodPost, "/api/v1/auth/logout", "")
	c.Set("user_id", "u1")

	h.Logout(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}
