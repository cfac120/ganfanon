package handler_test

import (
	"context"
	"encoding/json"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockAuthSvc / mockRegisterSvc / mockChallengeSvc 实现 handler 包窄接口
// （本测试文件即接口消费者）。
type mockAuthSvc struct {
	loginFn          func(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error)
	refreshFn        func(ctx context.Context, oldRefreshToken string) (string, string, error)
	changePasswordFn func(ctx context.Context, userID, oldPassword, newPassword string) error
	logoutFn         func(ctx context.Context, userID string) error
	sendResetOTPFn   func(ctx context.Context, email string) error
	resetPasswordFn  func(ctx context.Context, email, code, newPassword string) error
}

func (m *mockAuthSvc) Login(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error) {
	return m.loginFn(ctx, email, password, clientIP)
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
func (m *mockAuthSvc) SendResetOTP(ctx context.Context, email string) error {
	return m.sendResetOTPFn(ctx, email)
}
func (m *mockAuthSvc) ResetPassword(ctx context.Context, email, code, newPassword string) error {
	return m.resetPasswordFn(ctx, email, code, newPassword)
}

type mockRegisterSvc struct {
	registerFn        func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error)
	sendRegisterOTPFn func(ctx context.Context, email string) error
}

func (m *mockRegisterSvc) Register(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
	return m.registerFn(ctx, req)
}

func (m *mockRegisterSvc) SendRegisterOTP(ctx context.Context, email string) error {
	return m.sendRegisterOTPFn(ctx, email)
}

// mockChallengeSvc PoP nonce 签发 mock。
type mockChallengeSvc struct {
	createFn func(ctx context.Context) (string, string, error)
}

func (m *mockChallengeSvc) Create(ctx context.Context) (string, string, error) {
	return m.createFn(ctx)
}

// newAuthHandler 构造带 mock 依赖的 AuthHandler。
func newAuthHandler(a *mockAuthSvc, r *mockRegisterSvc, ch *mockChallengeSvc, trusted ...netip.Prefix) *handler.AuthHandler {
	return handler.NewAuthHandler(a, r, ch, trusted)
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

// validRegisterBody 全合法注册体（U2/U25：口令 10–128 含字母+数字；
// nonce_id + pop_signature 为 PoP 必填项——base64 签名串）。
const validRegisterBody = `{"email":"buyer@example.com","password":"Passw0rd123","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456","nonce_id":"n-1","pop_signature":"c2ln"}`

func TestAuthHandler_Challenge_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{
		createFn: func(ctx context.Context) (string, string, error) {
			return "n-1", "nonce-value", nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodGet, "/api/v1/auth/challenge", "")

	h.Challenge(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "n-1", resp["nonce_id"])
	assert.Equal(t, "nonce-value", resp["nonce"])
}

func TestAuthHandler_Challenge_StoreDown(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{
		createFn: func(ctx context.Context) (string, string, error) {
			return "", "", apperr.ErrServiceUnavailable.WithMessage("redis down")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodGet, "/api/v1/auth/challenge", "")

	h.Challenge(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestAuthHandler_OTPSend_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		sendRegisterOTPFn: func(ctx context.Context, email string) error {
			assert.Equal(t, "buyer@example.com", email)
			return nil
		},
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

	h.OTPSend(c)
	c.Writer.WriteHeaderNow() // 直调方法不经 engine，204 状态需手动落头

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_OTPSend_InvalidEmail(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"not-an-email"}`)

	h.OTPSend(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_OTPSend_RateLimited(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		sendRegisterOTPFn: func(ctx context.Context, email string) error {
			// 用副本指针而非 &apperr.ErrX（E1 禁止：那是指向全局可变哨兵的指针）
			rateLimited := apperr.ErrRateLimitExceeded
			return &rateLimited
		},
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

	h.OTPSend(c)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrRateLimitExceeded.Code, code)
}

func TestAuthHandler_OTPSend_SMTPDown(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		sendRegisterOTPFn: func(ctx context.Context, email string) error {
			return apperr.ErrServiceUnavailable.WithMessage("smtp 不可达")
		},
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`)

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
			return &service.RegisterResponse{
				UserID: "u1", Role: jwtx.RoleCustomer, Status: model.UserStatusActive,
				CertID: "c1", SalesID: "s1",
			}, nil
		},
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

	h.Register(c)

	assert.Equal(t, http.StatusCreated, w.Code)
	// role 缺省 → customer（公开端点提权防线）
	assert.Equal(t, "customer", gotReq.Role)
	assert.Equal(t, "buyer@example.com", gotReq.Email)
	// PoP 字段透传（base64 解码后）
	assert.Equal(t, "n-1", gotReq.NonceID)
	assert.Equal(t, "sig", string(gotReq.PopSignature))
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "u1", resp["user_id"])
	assert.Equal(t, "c1", resp["cert_id"])
	assert.Equal(t, "s1", resp["sales_id"])
	assert.Contains(t, resp, "sales_bind_fallback")
	assert.Contains(t, resp, "role")
	assert.Contains(t, resp, "status")
}

func TestAuthHandler_Register_BindingInvalid(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", `{"email":"not-an-email"}`)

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
	}, &mockChallengeSvc{})
	// 纯数字 10 位：长度够但缺字母（U25 强度口径）
	body := `{"email":"buyer@example.com","password":"1234567890","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456","nonce_id":"n-1","pop_signature":"c2ln"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
	assert.False(t, called, "弱口令应在 binding 层拦截，不得进入 service")
}

func TestAuthHandler_Register_ShortPassword(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockChallengeSvc{})
	// 8 位旧口径可过、10 位新口径拒（U25 min 10）
	body := `{"email":"buyer@example.com","password":"pass12345","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456","nonce_id":"n-1","pop_signature":"c2ln"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "min 10 未达标的 8 位口令不得进入 service")
}

func TestAuthHandler_Register_InvalidRole(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockChallengeSvc{})
	body := strings.Replace(validRegisterBody, `"pop_signature":"c2ln"}`, `"pop_signature":"c2ln","role":"admin"}`, 1)

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "非法 role 应在 binding 层拦截（提权防线）")
}

func TestAuthHandler_Register_PoPMissing(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockChallengeSvc{})
	// 缺 nonce_id / pop_signature（U2 PoP 必填项）→ 400 不得进入 service
	body := `{"email":"buyer@example.com","password":"Passw0rd123","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY","code":"123456"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "PoP 字段缺失应在 binding 层拦截")
}

func TestAuthHandler_Register_PopSignatureNotBase64(t *testing.T) {
	called := false
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{
		registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
			called = true
			return &service.RegisterResponse{}, nil
		},
	}, &mockChallengeSvc{})
	body := strings.Replace(validRegisterBody, `"pop_signature":"c2ln"`, `"pop_signature":"!!!not-base64!!!"`, 1)

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

	h.Register(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "非 base64 签名串应在 binding 层拦截")
}

func TestAuthHandler_Register_OTPMissing(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	body := `{"email":"buyer@example.com","password":"Passw0rd123","name":"张三","country":"CN","region_id":1,"language":"zh","public_key_pem":"KEY"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", body)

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
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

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
	}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/register", validRegisterBody)

	h.Register(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestAuthHandler_Login_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		loginFn: func(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error) {
			assert.Equal(t, "buyer@example.com", email)
			assert.Equal(t, "Passw0rd123", password)
			assert.Equal(t, "192.0.2.1", clientIP, "非受信直连无 XFF 时使用真实 TCP 对端")
			return &service.LoginTokens{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 900, MustChangePassword: true}, nil
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"buyer@example.com","password":"Passw0rd123"}`)

	h.Login(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "at", resp["access_token"])
	assert.Equal(t, "rt", resp["refresh_token"])
	assert.Equal(t, float64(900), resp["expires_in"], "U6 权威清单：登录响应含 expires_in=900")
	assert.Equal(t, true, resp["must_change_password"])
}

func TestAuthHandler_Login_ClientIPTrustBoundary(t *testing.T) {
	newLoginHandler := func(gotIP *string, calls *int, trusted ...netip.Prefix) *handler.AuthHandler {
		return newAuthHandler(&mockAuthSvc{
			loginFn: func(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error) {
				*calls++
				*gotIP = clientIP
				return &service.LoginTokens{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 900}, nil
			},
		}, &mockRegisterSvc{}, &mockChallengeSvc{}, trusted...)
	}
	const body = `{"email":"buyer@example.com","password":"x"}`

	t.Run("受信 gateway 使用单 IP XFF 并归一化", func(t *testing.T) {
		var gotIP string
		calls := 0
		h := newLoginHandler(&gotIP, &calls, netip.MustParsePrefix("192.0.2.0/24"))
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", body)
		c.Request.Header.Set("X-Forwarded-For", "::ffff:203.0.113.7")
		h.Login(c)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "203.0.113.7", gotIP)
		assert.Equal(t, 1, calls)
	})

	t.Run("非受信直连忽略伪造 XFF", func(t *testing.T) {
		var gotIP string
		calls := 0
		h := newLoginHandler(&gotIP, &calls)
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", body)
		c.Request.Header.Set("X-Forwarded-For", "203.0.113.7")
		h.Login(c)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "192.0.2.1", gotIP)
		assert.Equal(t, 1, calls)
	})

	for _, tc := range []struct{ name, xff string }{
		{name: "缺失", xff: ""},
		{name: "多段", xff: "203.0.113.7, 10.0.0.1"},
		{name: "非法", xff: "not-an-ip"},
	} {
		t.Run("受信 gateway XFF "+tc.name+" fail-closed", func(t *testing.T) {
			var gotIP string
			calls := 0
			h := newLoginHandler(&gotIP, &calls, netip.MustParsePrefix("192.0.2.0/24"))
			c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", body)
			c.Request.Header.Set("X-Forwarded-For", tc.xff)
			h.Login(c)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Zero(t, calls, "异常转发头不得进入登录及空 IP 降级")
		})
	}

	t.Run("非法 RemoteAddr fail-closed", func(t *testing.T) {
		var gotIP string
		calls := 0
		h := newLoginHandler(&gotIP, &calls)
		c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", body)
		c.Request.RemoteAddr = "invalid"
		h.Login(c)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Zero(t, calls)
	})
}

func TestAuthHandler_Login_WrongPassword(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		loginFn: func(ctx context.Context, email, password, clientIP string) (*service.LoginTokens, error) {
			return nil, apperr.ErrUnauthorized.WithMessage("凭证错误")
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"buyer@example.com","password":"wrong"}`)

	h.Login(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrUnauthorized.Code, code)
}

func TestAuthHandler_Login_BindingInvalid(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/login", `{"email":"not-an-email","password":"x"}`)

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
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{"refresh_token":"old-rt"}`)

	h.Refresh(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "new-at", resp["access_token"])
	assert.Equal(t, "new-rt", resp["refresh_token"])
	assert.Equal(t, float64(900), resp["expires_in"], "U6 权威清单：刷新响应含 expires_in")
	assert.NotContains(t, resp, "must_change_password", "刷新响应不重复下发该标记（以 /users/me 为准）")
}

func TestAuthHandler_Refresh_MissingToken(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{}`)

	h.Refresh(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAuthHandler_Refresh_ReusedToken(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		refreshFn: func(ctx context.Context, oldRefreshToken string) (string, string, error) {
			return "", "", apperr.ErrUnauthorized.WithMessage("refresh token 复用，已吊销")
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/refresh", `{"refresh_token":"reused"}`)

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
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"old-pass","new_password":"new-pass1"}`)
	c.Set("user_id", "u1")

	h.ChangePassword(c)
	c.Writer.WriteHeaderNow() // 直调方法不经 engine，204 状态需手动落头

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_ChangePassword_WrongOldPassword(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		changePasswordFn: func(ctx context.Context, userID, oldPassword, newPassword string) error {
			return apperr.ErrInvalidParam.WithMessage("incorrect old password")
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"wrong","new_password":"new-pass1"}`)
	c.Set("user_id", "u1")

	h.ChangePassword(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAuthHandler_ChangePassword_MissingIdentity(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/change-password", `{"old_password":"x","new_password":"new-pass1"}`)

	h.ChangePassword(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestAuthHandler_Logout_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		logoutFn: func(ctx context.Context, userID string) error {
			assert.Equal(t, "u1", userID)
			return nil
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/logout", "")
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
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/logout", "")
	c.Set("user_id", "u1")

	h.Logout(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

// --- U6 密码自助重置 ---

func TestAuthHandler_PasswordResetOTPSend_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		sendResetOTPFn: func(ctx context.Context, email string) error {
			assert.Equal(t, "buyer@example.com", email)
			return nil
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset/otp/send", `{"email":"buyer@example.com"}`)

	h.PasswordResetOTPSend(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_PasswordResetOTPSend_RateLimited(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		sendResetOTPFn: func(ctx context.Context, email string) error {
			rateLimited := apperr.ErrRateLimitExceeded
			return &rateLimited
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset/otp/send", `{"email":"buyer@example.com"}`)

	h.PasswordResetOTPSend(c)

	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestAuthHandler_PasswordReset_Success(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		resetPasswordFn: func(ctx context.Context, email, code, newPassword string) error {
			assert.Equal(t, "buyer@example.com", email)
			assert.Equal(t, "123456", code)
			assert.Equal(t, "NewPass123", newPassword)
			return nil
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset", `{"email":"buyer@example.com","code":"123456","new_password":"NewPass123"}`)

	h.PasswordReset(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestAuthHandler_PasswordReset_WeakPassword(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		resetPasswordFn: func(ctx context.Context, email, code, newPassword string) error {
			return apperr.ErrInvalidParam.WithMessage("password too weak")
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	// 5 位弱口令：service 层按 U25 拒绝（binding 只做 required）
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset", `{"email":"buyer@example.com","code":"123456","new_password":"abc12"}`)

	h.PasswordReset(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestAuthHandler_PasswordReset_MissingFields(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset", `{"email":"buyer@example.com"}`)

	h.PasswordReset(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestAuthHandler_PasswordReset_OTPInvalid(t *testing.T) {
	h := newAuthHandler(&mockAuthSvc{
		resetPasswordFn: func(ctx context.Context, email, code, newPassword string) error {
			return apperr.ErrInvalidParam.WithMessage("验证码错误")
		},
	}, &mockRegisterSvc{}, &mockChallengeSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/auth/password-reset", `{"email":"buyer@example.com","code":"000000","new_password":"NewPass123"}`)

	h.PasswordReset(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}
