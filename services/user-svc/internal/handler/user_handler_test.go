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
	bindSalesFn      func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) error
	updateUserNameFn func(ctx context.Context, userID, newName string) (string, error)
}

func (m *mockCustomerSvc) ListCustomers(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
	return m.listFn(ctx, q, operatorID, operatorRole)
}
func (m *mockCustomerSvc) GetCustomer(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
	return m.getFn(ctx, customerID, operatorID, operatorRole)
}
func (m *mockCustomerSvc) BindSales(ctx context.Context, customerID, salesID, operatorID, operatorRole string) error {
	return m.bindSalesFn(ctx, customerID, salesID, operatorID, operatorRole)
}
func (m *mockCustomerSvc) UpdateUserName(ctx context.Context, userID, newName string) (string, error) {
	return m.updateUserNameFn(ctx, userID, newName)
}

// mockCertReissueSvc 实现 handler 包 certReissueSvc 窄接口。
type mockCertReissueSvc struct {
	reissueFn func(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error)
}

func (m *mockCertReissueSvc) Reissue(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error) {
	return m.reissueFn(ctx, userID, publicKeyPEM)
}

func newUserHandler(c *mockCustomerSvc, r *mockCertReissueSvc) *handler.UserHandler {
	return handler.NewUserHandler(c, r)
}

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

func TestUserHandler_CertReissue_Success(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error) {
			assert.Equal(t, "u1", userID)
			assert.Equal(t, "PEM-KEY", publicKeyPEM)
			return &service.ReissueResponse{UserID: "u1", CertID: "CERT-2"}, nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "CERT-2", resp["cert_id"])
	assert.Equal(t, "u1", resp["user_id"])
}

func TestUserHandler_CertReissue_NoCert(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error) {
			return nil, apperr.ErrInvalidParam.WithMessage("无证书可补发")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestUserHandler_CertReissue_CAFailure(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{
		reissueFn: func(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error) {
			return nil, apperr.ErrServiceUnavailable.WithMessage("证书补发失败")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY"}`)
	c.Set("user_id", "u1")

	h.CertReissue(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestUserHandler_CertReissue_MissingIdentity(t *testing.T) {
	h := newUserHandler(&mockCustomerSvc{}, &mockCertReissueSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"PEM-KEY"}`)

	h.CertReissue(c)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}
