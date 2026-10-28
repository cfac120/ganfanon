package handler_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
	"time"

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
	verifyFn func(ctx context.Context, certID string, docHash, signature []byte, verifyAt *time.Time, operatorID string) (*service.VerifyResponse, error)
}

func (m *mockCertAdminSvc) ListCertificates(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error) {
	return m.listFn(ctx, q)
}
func (m *mockCertAdminSvc) Revoke(ctx context.Context, certID, reason, operatorID string) error {
	return m.revokeFn(ctx, certID, reason, operatorID)
}
func (m *mockCertAdminSvc) DebugVerify(ctx context.Context, certID string, docHash, signature []byte, verifyAt *time.Time, operatorID string) (*service.VerifyResponse, error) {
	return m.verifyFn(ctx, certID, docHash, signature, verifyAt, operatorID)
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

// TestCertHandler_Revoke_ReasonOptional §9.1 L977：reason 可选——空 body / 缺字段
// 均按无 reason 处理放行（透传空串由 ca-svc 兜底），不再 400。
func TestCertHandler_Revoke_ReasonOptional(t *testing.T) {
	var gotReason = "sentinel"
	h := newCertHandler(&mockCertAdminSvc{
		revokeFn: func(ctx context.Context, certID, reason, operatorID string) error {
			gotReason = reason
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/CERT-123/revoke", `{}`)
	c.Params = gin.Params{{Key: "certID", Value: "CERT-123"}}
	c.Set("user_id", "admin1")

	h.Revoke(c)
	c.Writer.WriteHeaderNow()

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, gotReason, "未携 reason 时透传空串")
}

// TestCertHandler_Revoke_MalformedBody 畸形 JSON 必须 400，且不得调用吊销服务。
func TestCertHandler_Revoke_MalformedBody(t *testing.T) {
	calls := 0
	h := newCertHandler(&mockCertAdminSvc{
		revokeFn: func(context.Context, string, string, string) error {
			calls++
			return nil
		},
	})
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/CERT-123/revoke", `{"reason":`)
	c.Params = gin.Params{{Key: "certID", Value: "CERT-123"}}
	c.Set("user_id", "admin1")

	h.Revoke(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Zero(t, calls, "畸形请求不得触发不可逆吊销")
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
	// document_hash 为 64 字符小写 hex（SHA-256，U21 ②）——handler hex 解码为 32 字节
	docHashHex := hex.EncodeToString(make([]byte, 32))
	sig := []byte("signature-bytes")
	h := newCertHandler(&mockCertAdminSvc{
		verifyFn: func(ctx context.Context, certID string, gotHash, gotSig []byte, _ *time.Time, _ string) (*service.VerifyResponse, error) {
			assert.Equal(t, "CERT-123", certID)
			assert.Len(t, gotHash, 32, "hex 必须解码为 32 字节再透传 service")
			assert.Equal(t, sig, gotSig)
			return &service.VerifyResponse{Valid: true}, nil
		},
	})
	body := `{"cert_id":"CERT-123","document_hash":"` + docHashHex + `","signature":"` + base64.StdEncoding.EncodeToString(sig) + `"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)
	c.Set("user_id", "admin1")

	h.Verify(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["valid"])
}

// TestCertHandler_Verify_VerifyAtPassedThrough verify_at 可携 ISO 8601：
// 解析后原样透传 service（CA9 as-of），未传留空。
func TestCertHandler_Verify_VerifyAtPassedThrough(t *testing.T) {
	docHashHex := hex.EncodeToString(make([]byte, 32))
	var gotVerifyAt *time.Time = new(time.Time)
	h := newCertHandler(&mockCertAdminSvc{
		verifyFn: func(ctx context.Context, certID string, _, _ []byte, verifyAt *time.Time, _ string) (*service.VerifyResponse, error) {
			gotVerifyAt = verifyAt
			return &service.VerifyResponse{Valid: true}, nil
		},
	})
	body := `{"cert_id":"CERT-123","document_hash":"` + docHashHex + `","signature":"c2ln","verify_at":"2026-09-01T00:00:00Z"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusOK, w.Code)
	require.NotNil(t, gotVerifyAt)
	assert.Equal(t, "2026-09-01T00:00:00Z", gotVerifyAt.Format(time.RFC3339))

	// 未携 verify_at → nil（按当前时刻）
	gotVerifyAt = new(time.Time)
	body2 := `{"cert_id":"CERT-123","document_hash":"` + docHashHex + `","signature":"c2ln"}`
	c2, w2 := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body2)
	h.Verify(c2)
	assert.Equal(t, http.StatusOK, w2.Code)
	assert.Nil(t, gotVerifyAt, "未携 verify_at 必须留空（nil）")
}

func TestCertHandler_Verify_InvalidHashLength(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	// 非 64 字符 hex（过短）→ 400
	body := `{"cert_id":"CERT-123","document_hash":"abcd","signature":"c2ln"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_NotHex(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	// 64 字符但非 hex（原 base64 口径的输入）→ 400
	body := `{"cert_id":"CERT-123","document_hash":"` + string(make([]byte, 0)) + `zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz","signature":"c2ln"}`

	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_BadBase64Signature(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	docHashHex := hex.EncodeToString(make([]byte, 32))
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", `{"cert_id":"CERT-123","document_hash":"`+docHashHex+`","signature":"!!not-base64!!"}`)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_BadVerifyAt(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{})
	docHashHex := hex.EncodeToString(make([]byte, 32))
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", `{"cert_id":"CERT-123","document_hash":"`+docHashHex+`","signature":"c2ln","verify_at":"not-a-timestamp"}`)

	h.Verify(c)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestCertHandler_Verify_CAUnavailable(t *testing.T) {
	h := newCertHandler(&mockCertAdminSvc{
		verifyFn: func(ctx context.Context, certID string, docHash, signature []byte, _ *time.Time, _ string) (*service.VerifyResponse, error) {
			return nil, apperr.FromGRPCErrorNoFallback(status.Error(codes.Unavailable, "ca-svc down"))
		},
	})
	docHashHex := hex.EncodeToString(make([]byte, 32))
	body := `{"cert_id":"CERT-123","document_hash":"` + docHashHex + `","signature":"c2ln"}`
	c, w := testutil.JSONContext(t, http.MethodPost, "/api/v1/admin/certificates/verify", body)

	h.Verify(c)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	code, _ := errBody(t, w)
	assert.Equal(t, apperr.ErrServiceUnavailable.Code, code)
}
