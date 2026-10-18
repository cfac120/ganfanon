package handler_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// mockCertAdminSvc 实现 handler 包 certAdminSvc 窄接口。
type mockCertAdminSvc struct {
	listFn   func(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error)
	revokeFn func(ctx context.Context, certID, reason, operatorID string) error
	verifyFn func(ctx context.Context, certID string, docHash, signature []byte, operatorID string) (*service.VerifyResponse, error)
}

func (m *mockCertAdminSvc) ListCertificates(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error) {
	return m.listFn(ctx, q)
}
func (m *mockCertAdminSvc) Revoke(ctx context.Context, certID, reason, operatorID string) error {
	return m.revokeFn(ctx, certID, reason, operatorID)
}
func (m *mockCertAdminSvc) DebugVerify(ctx context.Context, certID string, docHash, signature []byte, operatorID string) (*service.VerifyResponse, error) {
	return m.verifyFn(ctx, certID, docHash, signature, operatorID)
}

func newCertHandler(m *mockCertAdminSvc) *handler.CertHandler {
	return handler.NewCertHandler(m)
}

func TestCertHandler_List_Success(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{
		listFn: func(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error) {
			assert.Equal(t, store.CertQuery{Search: "li", Status: "revoked", Page: 2, PageSize: 50}, q)
			return &service.CertListResponse{Items: []service.CertListItem{}, Total: 0, Page: 2, PageSize: 50}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/certificates?page=2&page_size=50&status=revoked&q=li")
	c.Set("user_id", "admin1")

	h.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, float64(2), resp["page"])
	assert.Equal(t, float64(50), resp["page_size"])
	assert.Contains(t, resp, "items")
	assert.Contains(t, resp, "total")
}

// TestCertHandler_List_PageSizeUpperBoundDelegatedToService 锁分页上界的归属：
// binding 只拦负值，page_size>100 由 service 层 db.Paginate 判（映射 400，见
// service 层 TestCertList_PageSizeOverflow），handler 须把越界值原样透传。
func TestCertHandler_List_PageSizeUpperBoundDelegatedToService(t *testing.T) {
	var got store.CertQuery
	h := newCertHandler(&mockCertAdminSvc{
		listFn: func(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error) {
			got = q
			return &service.CertListResponse{}, nil
		},
	})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/certificates?page_size=101")

	h.List(c)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 101, got.PageSize, "上界不由 binding 拦，须原样透传给 service")
}

func TestCertHandler_List_NegativePage(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/certificates?page=-1")

	h.List(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Revoke_Success(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{
		revokeFn: func(ctx context.Context, certID, reason, operatorID string) error {
			assert.Equal(t, "CERT-123", certID)
			assert.Equal(t, "私钥泄露", reason)
			assert.Equal(t, "admin1", operatorID)
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/CERT-123/revoke", `{"reason":"私钥泄露"}`)
	c.Params = gin.Params{{Key: "certID", Value: "CERT-123"}}
	c.Set("user_id", "admin1")

	h.Revoke(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestCertHandler_Revoke_ReasonMissing(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/CERT-123/revoke", `{}`)
	c.Params = gin.Params{{Key: "certID", Value: "CERT-123"}}
	c.Set("user_id", "admin1")

	h.Revoke(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Revoke_NotFound(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{
		revokeFn: func(ctx context.Context, certID, reason, operatorID string) error {
			return apperr.ErrNotFound.WithMessage("证书不存在")
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/CERT-404/revoke", `{"reason":"test"}`)
	c.Params = gin.Params{{Key: "certID", Value: "CERT-404"}}
	c.Set("user_id", "admin1")

	h.Revoke(c)

	assert.Equal(t, http.StatusNotFound, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrNotFound.Code, code)
}

func TestCertHandler_Verify_Success(t *testing.T) {
	docHash := make([]byte, 32)
	for i := range docHash {
		docHash[i] = byte(i + 1)
	}
	sig := []byte("signature-bytes")
	h := newCertHandler(&mockCertAdminSvc{
		verifyFn: func(ctx context.Context, certID string, gotHash, gotSig []byte, _ string) (*service.VerifyResponse, error) {
			assert.Equal(t, "CERT-123", certID)
			assert.Equal(t, docHash, gotHash)
			assert.Equal(t, sig, gotSig)
			return &service.VerifyResponse{Valid: true}, nil
		},
	})
	body := `{"cert_id":"CERT-123","document_hash":"` + base64.StdEncoding.EncodeToString(docHash) + `","signature":"` + base64.StdEncoding.EncodeToString(sig) + `"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)
	c.Set("user_id", "admin1")

	h.Verify(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["valid"])
}

func TestCertHandler_Verify_InvalidHashLength(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	shortHash := base64.StdEncoding.EncodeToString([]byte("too-short"))
	body := `{"cert_id":"CERT-123","document_hash":"` + shortHash + `","signature":"c2ln"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_BadBase64(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", `{"cert_id":"CERT-123","document_hash":"!!not-base64!!","signature":"c2ln"}`)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_CAUnavailable(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{
		verifyFn: func(ctx context.Context, certID string, docHash, signature []byte, _ string) (*service.VerifyResponse, error) {
			return nil, apperr.FromGRPCErrorNoFallback(status.Error(codes.Unavailable, "ca-svc down"))
		},
	})
	docHash := make([]byte, 32)
	body := `{"cert_id":"CERT-123","document_hash":"` + base64.StdEncoding.EncodeToString(docHash) + `","signature":"c2ln"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrServiceUnavailable.Code, code)
}
