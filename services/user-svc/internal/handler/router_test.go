package handler_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/user-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace"
)

// fakeChecker 可注入成功/失败的 NamedChecker，用于 /ready 测试。
type fakeChecker struct {
	name string
	err  error
}

func (f fakeChecker) Name() string                    { return f.name }
func (f fakeChecker) Check(ctx context.Context) error { return f.err }

// noopRevocation 为零值吊销来源（从不吊销）：M4 的 JWTAuthWithRevocation 要求非 nil
// store（nil 会在装配期 fail-fast——GC37 校验侧不得被静默降级绕过）。
type noopRevocation struct{}

func (noopRevocation) RevokedAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

// testJWTSecret 与各 Deps.JWTSecret 同值：测试身份经 M4 中间件自行验签（不信任 X-User-* 头）。
const testJWTSecret = "test_secret"

// mustToken 为测试签发 access token（M4）。
func mustToken(t *testing.T, userID, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken(userID, role, 1, testJWTSecret)
	require.NoError(t, err)
	return tok
}

// newTestRouter 构造零依赖 router（仅探针路由，不触发 MySQL/Redis checker）。
func newTestRouter() http.Handler {
	return handler.NewRouter(handler.Deps{JWTSecret: testJWTSecret, Revocation: noopRevocation{}, TracerProvider: trace.NewTracerProvider()})
}

func TestHealth(t *testing.T) {
	engine := newTestRouter()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)

	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

// TestReady_RouterWiringFailingMySQL 经 router 走真实 checker：mysql 失败 → 503。
func TestReady_RouterWiringFailingMySQL(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	mock.ExpectPing().WillReturnError(errors.New("mysql down"))

	m := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: m.Addr()})
	defer func() { _ = rdb.Close() }()

	engine := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		DB:             db,
		RDB:            rdb,
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)

	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "not ready")
	assert.Contains(t, body, "mysql")
}

// TestReady_AllCheckersPass 注入全部通过的 fake checker → 200。
func TestReady_AllCheckersPass(t *testing.T) {
	r := gin.New()
	r.GET("/ready", health.ReadyHandler(fakeChecker{name: "mysql"}, fakeChecker{name: "redis"}))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)

	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ready"}`, w.Body.String())
}

// TestReady_FailingChecker 注入失败 fake checker → 503 且 errors 含依赖名。
func TestReady_FailingChecker(t *testing.T) {
	r := gin.New()
	r.GET("/ready", health.ReadyHandler(
		fakeChecker{name: "mysql"},
		fakeChecker{name: "redis", err: errors.New("redis down")},
	))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)

	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"status":"not ready","errors":["redis: redis down"]}`, w.Body.String())
}

// TestGRPCDispatch_NoGRPCServer HTTP/2 + application/grpc 请求进入 gRPC 分流，
// grpcServer 未装配（nil）→ 503 占位响应（非 Gin 404）。
func TestGRPCDispatch_NoGRPCServer(t *testing.T) {
	h := handler.NewServer(handler.NewRouter(handler.Deps{JWTSecret: testJWTSecret, Revocation: noopRevocation{}, TracerProvider: trace.NewTracerProvider()}), nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.ProtoMajor = 2
	req.Header.Set("Content-Type", "application/grpc")

	h.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}

// TestGRPCDispatch_HTTP1ToGin HTTP/1.1 请求不走分流，进入 Gin 引擎。
func TestGRPCDispatch_HTTP1ToGin(t *testing.T) {
	h := handler.NewServer(handler.NewRouter(handler.Deps{JWTSecret: testJWTSecret, Revocation: noopRevocation{}, TracerProvider: trace.NewTracerProvider()}), nil)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)

	h.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

// TestRoutes_RequireRoleMatrix_Auth 门禁矩阵首版（auth 端点）：4 公开路由无身份头可达、
// 2 self 路由缺身份头 401。员工/客户/供应商/证书门禁断言随各自 handler 步追加。
func TestRoutes_RequireRoleMatrix_Auth(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		AuthSvc: &mockAuthSvc{
			loginFn: func(ctx context.Context, email, password string) (*service.LoginTokens, error) {
				return &service.LoginTokens{AccessToken: "at", RefreshToken: "rt"}, nil
			},
			refreshFn: func(ctx context.Context, oldRefreshToken string) (string, string, error) {
				return "at", "rt", nil
			},
			changePasswordFn: func(ctx context.Context, userID, oldPassword, newPassword string) error {
				return nil
			},
			logoutFn: func(ctx context.Context, userID string) error {
				return nil
			},
		},
		RegisterSvc: &mockRegisterSvc{
			registerFn: func(ctx context.Context, req service.RegisterReq) (*service.RegisterResponse, error) {
				return &service.RegisterResponse{}, nil
			},
		},
		OTPSvc: &mockOTPSvc{
			sendFn: func(ctx context.Context, to string) (string, error) {
				return "123456", nil
			},
		},
	})

	publicCases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, "/api/v1/auth/otp/send", `{"email":"buyer@example.com"}`, http.StatusNoContent},
		{http.MethodPost, "/api/v1/auth/register", validRegisterBody, http.StatusCreated},
		{http.MethodPost, "/api/v1/auth/login", `{"email":"buyer@example.com","password":"pass1234"}`, http.StatusOK},
		{http.MethodPost, "/api/v1/auth/refresh", `{"refresh_token":"x"}`, http.StatusOK},
	}
	for _, tc := range publicCases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		assert.Equalf(t, tc.want, w.Code, "公开端点 %s %s 不应要求身份头", tc.method, tc.path)
	}

	for _, path := range []string{"/api/v1/auth/change-password", "/api/v1/auth/logout"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"old_password":"a","new_password":"b"}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusUnauthorized, w.Code, "self 端点 %s 缺身份头应 401", path)
	}
}

// TestRoutes_RequireRoleMatrix_Cert 证书管理端点门禁：admin/senior_admin 可达，customer 403。
func TestRoutes_RequireRoleMatrix_Cert(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		CertAdminSvc: &mockCertAdminSvc{
			listFn: func(ctx context.Context, q store.CertQuery) (*service.CertListResponse, error) {
				return &service.CertListResponse{}, nil
			},
			revokeFn: func(ctx context.Context, certID, reason, operatorID string) error {
				return nil
			},
			verifyFn: func(ctx context.Context, certID string, docHash, signature []byte, _ string) (*service.VerifyResponse, error) {
				return &service.VerifyResponse{Valid: true}, nil
			},
		},
	})

	hash := base64.StdEncoding.EncodeToString(make([]byte, 32))
	cases := []struct {
		method, path, body string
		wantAdmin          int
	}{
		{http.MethodGet, "/api/v1/admin/certificates", "", http.StatusOK},
		{http.MethodPost, "/api/v1/admin/certificates/CERT-1/revoke", `{"reason":"test"}`, http.StatusNoContent},
		{http.MethodPost, "/api/v1/admin/certificates/verify", `{"cert_id":"CERT-1","document_hash":"` + hash + `","signature":"c2ln"}`, http.StatusOK},
	}
	for _, tc := range cases {
		for _, role := range []string{"admin", "senior_admin"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
			r.ServeHTTP(w, req)
			assert.Equalf(t, tc.wantAdmin, w.Code, "%s %s 以 %s 身份应 %d", tc.method, tc.path, role, tc.wantAdmin)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u2", "customer"))
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusForbidden, w.Code, "%s %s 以 customer 身份应 403", tc.method, tc.path)
	}
}

// TestRoutes_RequireRoleMatrix_UserSelf self 组仅本人端点：登录态可达（无角色门禁），缺身份 401。
func TestRoutes_RequireRoleMatrix_UserSelf(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		CustomerSvc: &mockCustomerSvc{
			updateUserNameFn: func(ctx context.Context, userID, newName string) (string, error) {
				return newName, nil
			},
		},
		CertReissueSvc: &mockCertReissueSvc{
			reissueFn: func(ctx context.Context, userID, publicKeyPEM string) (*service.ReissueResponse, error) {
				return &service.ReissueResponse{CertID: "CERT-2"}, nil
			},
		},
	})

	cases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, "/api/v1/users/me/name", `{"name":"李四"}`, http.StatusOK},
		{http.MethodPost, "/api/v1/users/me/certificate/reissue", `{"public_key_pem":"KEY"}`, http.StatusOK},
	}
	for _, tc := range cases {
		// 有身份（customer）→ 可达
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", "customer"))
		r.ServeHTTP(w, req)
		assert.Equalf(t, tc.want, w.Code, "self 端点 %s %s 登录态应可达", tc.method, tc.path)
		// 缺身份 → 401
		w = httptest.NewRecorder()
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusUnauthorized, w.Code, "self 端点 %s %s 缺身份头应 401", tc.method, tc.path)
	}
}

// TestRoutes_RequireRoleMatrix_Customer 客户管理门禁：列表/详情 sales/admin/senior_admin；
// 换绑仅 admin/senior_admin（U17 修订口径）。
func TestRoutes_RequireRoleMatrix_Customer(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		CustomerSvc: &mockCustomerSvc{
			listFn: func(ctx context.Context, q store.CustomerQuery, operatorID, operatorRole string) (*service.CustomerListResponse, error) {
				return &service.CustomerListResponse{}, nil
			},
			getFn: func(ctx context.Context, customerID, operatorID, operatorRole string) (*service.CustomerItem, error) {
				return &service.CustomerItem{}, nil
			},
			bindSalesFn: func(ctx context.Context, customerID, salesID, operatorID, operatorRole string) error {
				return nil
			},
		},
	})

	// 列表/详情：sales/admin/senior_admin 可达，customer 403
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/admin/customers"},
		{http.MethodGet, "/api/v1/admin/customers/c1"},
	} {
		for _, role := range []string{"sales", "admin", "senior_admin"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
			r.ServeHTTP(w, req)
			assert.Equalf(t, http.StatusOK, w.Code, "%s %s 以 %s 身份应可达", tc.method, tc.path, role)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", "customer"))
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusForbidden, w.Code, "%s %s 以 customer 身份应 403", tc.method, tc.path)
	}

	// 换绑：仅 admin/senior_admin；sales 亦 403（路由层门禁，service 层另有归属校验兜底）
	for _, role := range []string{"admin", "senior_admin"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/customers/c1/sales", strings.NewReader(`{"sales_id":"s9"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusNoContent, w.Code, "换绑以 %s 身份应可达", role)
	}
	for _, role := range []string{"sales", "customer"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/customers/c1/sales", strings.NewReader(`{"sales_id":"s9"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusForbidden, w.Code, "换绑以 %s 身份应 403", role)
	}
}

// TestRoutes_RequireRoleMatrix_Staff 员工管理门禁：仅 senior_admin（AD63），admin/sales/customer 均 403。
func TestRoutes_RequireRoleMatrix_Staff(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		StaffSvc: &mockStaffSvc{
			listFn: func(ctx context.Context, q store.StaffQuery) (*service.StaffListResponse, error) {
				return &service.StaffListResponse{}, nil
			},
			getFn: func(ctx context.Context, userID string) (*service.StaffItem, error) {
				return &service.StaffItem{}, nil
			},
			createFn: func(ctx context.Context, req service.StaffCreateReq, operatorID string) (*service.StaffItem, error) {
				return &service.StaffItem{}, nil
			},
			updateFn: func(ctx context.Context, userID string, req service.StaffUpdateReq, operatorID string) error {
				return nil
			},
			setStatusFn: func(ctx context.Context, userID, action, operatorID string) error {
				return nil
			},
		},
	})

	cases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/v1/admin/staff", "", http.StatusOK},
		{http.MethodPost, "/api/v1/admin/staff", validStaffCreateBody, http.StatusCreated},
		{http.MethodGet, "/api/v1/admin/staff/s1", "", http.StatusOK},
		{http.MethodPut, "/api/v1/admin/staff/s1", `{"name":"赵六","language":"zh"}`, http.StatusNoContent},
		{http.MethodPost, "/api/v1/admin/staff/s1/disable", "", http.StatusNoContent},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", "senior_admin"))
		r.ServeHTTP(w, req)
		assert.Equalf(t, tc.want, w.Code, "%s %s 以 senior_admin 身份应 %d", tc.method, tc.path, tc.want)

		for _, role := range []string{"admin", "sales", "customer"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
			r.ServeHTTP(w, req)
			assert.Equalf(t, http.StatusForbidden, w.Code, "%s %s 以 %s 身份应 403（仅 senior_admin）", tc.method, tc.path, role)
		}
	}
}

// TestRoutes_RequireRoleMatrix_Supplier 供应商管理门禁：admin/senior_admin 可达，customer 403。
func TestRoutes_RequireRoleMatrix_Supplier(t *testing.T) {
	r := handler.NewRouter(handler.Deps{
		JWTSecret:      testJWTSecret,
		Revocation:     noopRevocation{},
		TracerProvider: trace.NewTracerProvider(),
		SupplierSvc: &mockSupplierSvc{
			listTagsFn: func(ctx context.Context, supplierID string) ([]model.SupplierTag, error) {
				return []model.SupplierTag{}, nil
			},
			upsertTagFn: func(ctx context.Context, supplierID, category string, qualityStandard int, operatorID string) ([]model.SupplierTag, error) {
				return []model.SupplierTag{}, nil
			},
			deleteTagFn: func(ctx context.Context, supplierID, category, operatorID string) ([]model.SupplierTag, error) {
				return []model.SupplierTag{}, nil
			},
			listFn: func(ctx context.Context, q store.SupplierQuery) (*service.SupplierListResponse, error) {
				return &service.SupplierListResponse{}, nil
			},
			getFn: func(ctx context.Context, supplierID string) (*service.SupplierItem, error) {
				return &service.SupplierItem{}, nil
			},
			reviewFn: func(ctx context.Context, supplierID, action, reason, operatorID string) error {
				return nil
			},
		},
	})

	cases := []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/v1/admin/suppliers", "", http.StatusOK},
		{http.MethodGet, "/api/v1/admin/suppliers/sup1", "", http.StatusOK},
		{http.MethodPost, "/api/v1/admin/suppliers/sup1/approve", `{}`, http.StatusNoContent},
		{http.MethodGet, "/api/v1/admin/suppliers/sup1/tags", "", http.StatusOK},
		{http.MethodPut, "/api/v1/admin/suppliers/sup1/tags", `{"category":"quality_standard","quality_standard":1}`, http.StatusOK},
		{http.MethodDelete, "/api/v1/admin/suppliers/sup1/tags/quality_standard", "", http.StatusOK},
	}
	for _, tc := range cases {
		for _, role := range []string{"admin", "senior_admin"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", role))
			r.ServeHTTP(w, req)
			assert.Equalf(t, tc.want, w.Code, "%s %s 以 %s 身份应 %d", tc.method, tc.path, role, tc.want)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+mustToken(t, "u1", "customer"))
		r.ServeHTTP(w, req)
		assert.Equalf(t, http.StatusForbidden, w.Code, "%s %s 以 customer 身份应 403", tc.method, tc.path)
	}
}
