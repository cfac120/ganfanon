package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockCustomerSvc 实现 handler 包 customerSvc 窄接口（user/customer 两步共用）。
type mockCustomerSvc struct {
	listFn           func(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error)
	getFn            func(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error)
	bindSalesFn      func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error)
	updateUserNameFn func(ctx context.Context, userID, newName string) (string, error)
	getMeFn          func(ctx context.Context, userID string) (*service.MeResponse, error)
}

func (m *mockCustomerSvc) ListCustomers(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
	return m.listFn(ctx, q, operatorID, operatorRole)
}
func (m *mockCustomerSvc) GetCustomer(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
	return m.getFn(ctx, customerID, operatorID, operatorRole)
}
func (m *mockCustomerSvc) BindSales(ctx context.Context, customerID, salesID, operatorID, operatorRole string) (*service.CustomerItem, error) {
	return m.bindSalesFn(ctx, customerID, salesID, operatorID, operatorRole)
}
func (m *mockCustomerSvc) UpdateUserName(ctx context.Context, userID, newName string) (string, error) {
	return m.updateUserNameFn(ctx, userID, newName)
}
func (m *mockCustomerSvc) GetMe(ctx context.Context, userID string) (*service.MeResponse, error) {
	return m.getMeFn(ctx, userID)
}

// mockCertReissueSvc 实现 handler 包 certReissueSvc 窄接口。
type mockCertReissueSvc struct {
	reissueFn func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error)
}

func (m *mockCertReissueSvc) Reissue(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
	return m.reissueFn(ctx, userID, publicKeyPEM, nonceID, popSignature)
}

func newUserHandler(c *mockCustomerSvc, r *mockCertReissueSvc) *handler.UserHandler {
	return handler.NewUserHandler(c, r)
}

// --- U23 GET /api/v1/users/me ---

func TestUserHandler_Me_Success(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{
		getMeFn: func(ctx context.Context, userID string) (*service.MeResponse, error) {
			assert.Equal(t, "u1", userID)
			return &service.MeResponse{UserID: "u1", Email: "a@b.com", Name: "张三", Role: "customer"}, nil
		},
	}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodGet, "/api/v1/users/me", "")
	c.Set("user_id", "u1")

	h.Me(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "u1", resp["user_id"])
	assert.NotContains(t, resp, "password_hash")
	assert.NotContains(t, resp, "token")
}

func TestUserHandler_Me_NotFound(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{
		getMeFn: func(ctx context.Context, userID string) (*service.MeResponse, error) {
			return nil, apperr.ErrNotFound.WithMessage("用户不存在")
		},
	}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodGet, "/api/v1/users/me", "")
	c.Set("user_id", "ghost")

	h.Me(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestUserHandler_Me_MissingIdentity(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodGet, "/api/v1/users/me", "")

	h.Me(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// --- U16 PUT /api/v1/users/me/name ---

func TestUserHandler_UpdateMyName_Success(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{
		updateUserNameFn: func(ctx context.Context, userID, newName string) (string, error) {
			assert.Equal(t, "u1", userID)
			assert.Equal(t, "李四", newName)
			return "李四", nil
		},
	}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{"name":"李四"}`)
	c.Set("user_id", "u1")

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "李四", resp["name"])
}

func TestUserHandler_UpdateMyName_MissingName(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{}`)
	c.Set("user_id", "u1")

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUserHandler_UpdateMyName_WhitespaceName(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{"name":"   "}`)
	c.Set("user_id", "u1")

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrInvalidParam.Code, code)
}

func TestUserHandler_UpdateMyName_TooLong(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	long := strings.Repeat("长", 129)
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{"name":"`+long+`"}`)
	c.Set("user_id", "u1")

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUserHandler_UpdateMyName_NotFound(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{
		updateUserNameFn: func(ctx context.Context, userID, newName string) (string, error) {
			return "", apperr.ErrNotFound.WithMessage("用户不存在")
		},
	}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{"name":"李四"}`)
	c.Set("user_id", "ghost")

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestUserHandler_UpdateMyName_MissingIdentity(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPut, "/api/v1/users/me/name", `{"name":"李四"}`)

	h.UpdateMyName(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// --- U21 ③ POST /api/v1/users/me/certificate/reissue（PoP 强制） ---

func TestUserHandler_CertReissue_Success(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
			assert.Equal(t, "u1", userID)
			assert.Equal(t, "PEM-KEY", publicKeyPEM)
			assert.Equal(t, "n-1", nonceID)
			assert.Equal(t, "sig", string(popSignature), "base64 解码后透传")
			return &service.ReissueResponse{UserID: "u1", CertID: "CERT-2"}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY","nonce_id":"n-1","pop_signature":"c2ln"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "CERT-2", resp["cert_id"])
	assert.Equal(t, "u1", resp["user_id"])
}

// TestUserHandler_CertReissue_PoPMissing PoP 字段缺失（U21 ③ 强制）→ 400 不进 service。
func TestUserHandler_CertReissue_PoPMissing(t *testing.T) {
	called := false
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
			called = true
			return &service.ReissueResponse{}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "缺 nonce_id / pop_signature 应在 binding 层拦截")
}

func TestUserHandler_CertReissue_PopSignatureNotBase64(t *testing.T) {
	called := false
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
			called = true
			return &service.ReissueResponse{}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY","nonce_id":"n-1","pop_signature":"!!!not-base64!!!"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, called, "非 base64 签名串应在 binding 层拦截")
}

func TestUserHandler_CertReissue_NoCert(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
			return nil, apperr.ErrInvalidParam.WithMessage("无证书可补发")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY","nonce_id":"n-1","pop_signature":"c2ln"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUserHandler_CertReissue_CAFailure(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM, nonceID string, popSignature []byte) (*service.ReissueResponse, error) {
			return nil, apperr.ErrServiceUnavailable.WithMessage("证书补发失败")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY","nonce_id":"n-1","pop_signature":"c2ln"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestUserHandler_CertReissue_MissingIdentity(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY","nonce_id":"n-1","pop_signature":"c2ln"}`)

	h.CertReissue(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}
