package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon"
	"github.com/cfac120/ganfanon/services/product-svc/internal/product"
)

// --- mock svc ---

type mockProductSvc struct {
	ProductService
	gotRegion     int8
	gotQuality    uint32
	gotCustomerID string
	gotPageSize   int
	detail        *product.ProductDetailResp
}

// ListProducts 不做任何分页判定——上界映射属 service 层职责（M6 / D5 / GC23），
// mock 内不得复制一份（否则 handler 层测试会给假绿，真实 service 穿透 500 也测不出来）。
func (m *mockProductSvc) ListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error) {
	m.gotRegion = q.RegionID
	m.gotPageSize = q.PageSize
	if q.QualityStandard != nil {
		m.gotQuality = *q.QualityStandard
	} else {
		m.gotQuality = 1
	}
	return &product.ProductListResp{Items: []product.ProductListItem{}, Total: 0, Page: 1, PageSize: 20}, nil
}

func (m *mockProductSvc) GetProductDetail(ctx context.Context, regionID int8, qualityStd uint32, id, customerID string) (*product.ProductDetailResp, error) {
	m.gotRegion = regionID
	m.gotQuality = qualityStd
	m.gotCustomerID = customerID
	if m.detail != nil {
		return m.detail, nil
	}
	return &product.ProductDetailResp{ProductID: id, Skus: []product.DetailSkuItem{}, GalleryImages: []product.GalleryImage{}}, nil
}
func (m *mockProductSvc) ListCategories(ctx context.Context, userID string) ([]product.CategoryItem, error) {
	return []product.CategoryItem{}, nil
}
func (m *mockProductSvc) ListPromotions(ctx context.Context) ([]product.PromotionItem, error) {
	return []product.PromotionItem{}, nil
}
func (m *mockProductSvc) ListAdminProducts(ctx context.Context, q product.ListProductsQuery) (*product.AdminProductListResp, error) {
	return &product.AdminProductListResp{Items: []product.AdminProductListItem{}, Page: 1, PageSize: 20}, nil
}
func (m *mockProductSvc) GetAdminProduct(ctx context.Context, id string) (*product.AdminProductDetailResp, error) {
	return &product.AdminProductDetailResp{}, nil
}
func (m *mockProductSvc) CreateProduct(ctx context.Context, in product.CreateProductReq) (*product.AdminProductDetailResp, error) {
	return &product.AdminProductDetailResp{}, nil
}
func (m *mockProductSvc) UpdateProduct(ctx context.Context, id string, in product.CreateProductReq) (*product.AdminProductDetailResp, error) {
	return &product.AdminProductDetailResp{}, nil
}
func (m *mockProductSvc) DeleteProduct(ctx context.Context, id string) error { return nil }
func (m *mockProductSvc) SetProductStatus(ctx context.Context, id, status string) (*product.AdminProductDetailResp, error) {
	return &product.AdminProductDetailResp{ProductDetailResp: product.ProductDetailResp{}, Status: status}, nil
}
func (m *mockProductSvc) PresignMedia(ctx context.Context, userID string, in product.PresignMediaReq) (*product.PresignMediaResp, error) {
	return &product.PresignMediaResp{ObjectKey: "k-1", UploadURL: "https://s3/k-1"}, nil
}
func (m *mockProductSvc) SubmitMedia(ctx context.Context, userID string, in product.SubmitMediaReq) (*product.SubmitMediaResp, error) {
	return &product.SubmitMediaResp{ObjectKey: in.ObjectKey, Usable: true}, nil
}

type mockCouponSvc struct {
	CouponService
}

func (m *mockCouponSvc) ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) (*coupon.TemplateListResp, error) {
	return &coupon.TemplateListResp{Items: []coupon.TemplateResp{}, Total: 0, Page: page, PageSize: pageSize}, nil
}

func (m *mockCouponSvc) ListAvailable(ctx context.Context, customerID string) ([]coupon.AvailableCoupon, error) {
	return []coupon.AvailableCoupon{}, nil
}
func (m *mockCouponSvc) CreateTemplate(ctx context.Context, in coupon.TemplateCreateReq) (*coupon.TemplateResp, error) {
	return &coupon.TemplateResp{ID: "t-1", Name: in.Name}, nil
}
func (m *mockCouponSvc) UpdateTemplate(ctx context.Context, id string, in coupon.TemplateUpdateReq) (*coupon.TemplateResp, error) {
	return &coupon.TemplateResp{ID: id, Name: in.Name}, nil
}
func (m *mockCouponSvc) DeleteTemplate(ctx context.Context, id string) error { return nil }
func (m *mockCouponSvc) IssueCoupons(ctx context.Context, operatorID string, in coupon.IssueReq) (*coupon.IssueResp, error) {
	return &coupon.IssueResp{IssuedCount: 1, CouponIDs: []string{"i-1"}}, nil
}
func (m *mockCouponSvc) IssueCouponForSales(ctx context.Context, salesID string, in coupon.SalesIssueReq) (*coupon.SalesIssueResp, error) {
	return &coupon.SalesIssueResp{CouponID: "i-1"}, nil
}
func (m *mockCouponSvc) CouponStats(ctx context.Context, q coupon.StatsQuery) (*coupon.StatsResp, error) {
	return &coupon.StatsResp{Items: []coupon.IssueStatItem{}, Page: 1, PageSize: 20}, nil
}
func (m *mockCouponSvc) ListUsages(ctx context.Context, page, pageSize int) (*coupon.UsagesResp, error) {
	return &coupon.UsagesResp{Items: []coupon.UsageItem{}, Page: 1, PageSize: 20}, nil
}
func (m *mockCouponSvc) ListDeadLetters(ctx context.Context, page, pageSize int) (*coupon.DeadLetterListResp, error) {
	return &coupon.DeadLetterListResp{Items: []coupon.DeadLetterItem{}, Page: 1, PageSize: 20}, nil
}
func (m *mockCouponSvc) ReplayDeadLetter(ctx context.Context, operatorID, id string) error {
	return nil
}

// --- 装配 ---

type noopRevocation struct{}

func (noopRevocation) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	return time.Time{}, nil
}

func newTestRouter(t *testing.T, prod ProductService, cpn CouponService) *gin.Engine {
	t.Helper()
	testutil.PinGinTestMode()
	r := NewRouter(Deps{
		ServiceName: "product-svc", TracerProvider: otel.GetTracerProvider(),
		JWTSecret: "test-secret", Revocation: noopRevocation{},
		ProductSvc: prod, CouponSvc: cpn,
	})
	return r
}

func signedToken(t *testing.T, role string, region int8) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken("u-1", role, region, "test-secret")
	require.NoError(t, err)
	return tok
}

func doReq(t *testing.T, r *gin.Engine, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestRouter_ProductsPublicAnonymous 锁公开匿名计价：无 token → 200，region=默认（DEFAULT_REGION_ID=1 由 service 兜底，此处 svc 收到 0 后自行兜底）。
func TestRouter_ProductsPublicAnonymous(t *testing.T) {
	svc := &mockProductSvc{}
	r := newTestRouter(t, svc, &mockCouponSvc{})
	w := doReq(t, r, "GET", "/api/v1/products?keyword=", "", "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, int8(0), svc.gotRegion, "匿名 region=0 → service 按 DEFAULT_REGION_ID 兜底")
}

// TestRouter_ProductsInvalidToken401 锁 M7：携带坏 token → 401（不得静默降级匿名计价）。
func TestRouter_ProductsInvalidToken401(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	w := doReq(t, r, "GET", "/api/v1/products", "garbage", "")
	require.Equal(t, 401, w.Code)
}

// TestRouter_ProductsValidTokenUsesClaimRegion 锁 M7 登录态：JWT region_id claim → svc 收到。
func TestRouter_ProductsValidTokenUsesClaimRegion(t *testing.T) {
	svc := &mockProductSvc{}
	r := newTestRouter(t, svc, &mockCouponSvc{})
	w := doReq(t, r, "GET", "/api/v1/products", signedToken(t, jwtx.RoleCustomer, 3), "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, int8(3), svc.gotRegion)
}

// TestRouter_PromotionsNoAuth 锁 M7 适用面：/promotions 纯公开（无身份依赖）。
func TestRouter_PromotionsNoAuth(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	require.Equal(t, 200, doReq(t, r, "GET", "/api/v1/promotions", "", "").Code)
}

// TestRouter_QualityStandardPresence 锁 presence 语义：显式 quality_standard=0 → svc 收到 0（NONE），非缺省。
func TestRouter_QualityStandardPresence(t *testing.T) {
	svc := &mockProductSvc{}
	r := newTestRouter(t, svc, &mockCouponSvc{})
	w := doReq(t, r, "GET", "/api/v1/products?quality_standard=0", "", "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, uint32(0), svc.gotQuality)

	w = doReq(t, r, "GET", "/api/v1/products?quality_standard=6", "", "")
	require.Equal(t, 400, w.Code, "0–5 值域外 400")

	w = doReq(t, r, "GET", "/api/v1/products", "", "")
	require.Equal(t, 200, w.Code)
	require.Equal(t, uint32(1), svc.gotQuality, "未传 = SGS(1)")
}

// TestRouter_Bindings 锁请求体 binding：base_price=0/负 → 400；skus[] 空 → 400；
// limit=21 → 400；keyword 超 100 → 400。
func TestRouter_Bindings(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	admin := signedToken(t, jwtx.RoleAdmin, 1)

	w := doReq(t, r, "POST", "/api/v1/admin/products", admin,
		`{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"0","moq":10}]}`)
	require.Equal(t, 400, w.Code, "base_price=0")

	w = doReq(t, r, "POST", "/api/v1/admin/products", admin,
		`{"name":"n","category":"bone-china","pattern":"p","skus":[]}`)
	require.Equal(t, 400, w.Code, "skus 空数组")

	w = doReq(t, r, "GET", "/api/v1/products?limit=21", "", "")
	require.Equal(t, 400, w.Code, "limit 上界 20")

	w = doReq(t, r, "GET", "/api/v1/products?keyword="+strings.Repeat("a", 101), "", "")
	require.Equal(t, 400, w.Code, "keyword 上限 100")

	w = doReq(t, r, "POST", "/api/v1/admin/products", admin,
		`{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"-1","moq":10}]}`)
	require.Equal(t, 400, w.Code, "base_price 负")

	for _, price := range []string{"1/3", "1.234", "10000000000.00", "01.00"} {
		w = doReq(t, r, "POST", "/api/v1/admin/products", admin,
			`{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"`+price+`","moq":10}]}`)
		require.Equal(t, 400, w.Code, "base_price 非规范 DECIMAL(12,2)：%s", price)
	}

	w = doReq(t, r, "POST", "/api/v1/admin/products", admin,
		`{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"set","size_label":"16头","specs":{"composition":"4 plates"},"base_price":"10.0","moq":1}]}`)
	require.Equal(t, 200, w.Code, "specs 接受 JSON 对象，base_price 接受同值规范形")
}

// TestRouter_RoleMatrix 锁 24 行角色矩阵（逐行断言；admin 隐含 SA 由 pkg 保证）。
func TestRouter_RoleMatrix(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	admin := signedToken(t, jwtx.RoleAdmin, 1)
	customer := signedToken(t, jwtx.RoleCustomer, 1)
	sales := signedToken(t, jwtx.RoleSales, 1)

	cases := []struct {
		name   string
		method string
		path   string
		token  string
		body   string
		want   int
	}{
		{"admin list products", "GET", "/api/v1/admin/products", admin, "", 200},
		{"admin list products 无 token", "GET", "/api/v1/admin/products", "", "", 401},
		{"admin detail customer 401", "GET", "/api/v1/admin/products/p-1", customer, "", 403},
		{"create admin ok", "POST", "/api/v1/admin/products", admin, `{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"1.00","moq":10}]}`, 200},
		{"update sales 403", "PUT", "/api/v1/admin/products/p-1", sales, `{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"1.00","moq":10}]}`, 403},
		{"delete products 204", "DELETE", "/api/v1/admin/products/p-1", admin, "", 204},
		{"status binding 非法值", "POST", "/api/v1/admin/products/p-1/status", admin, `{"status":"draft"}`, 400},
		{"status on_sale ok", "POST", "/api/v1/admin/products/p-1/status", admin, `{"status":"on_sale"}`, 200},
		{"presign ok", "POST", "/api/v1/admin/media/presign", admin, `{"bucket":"product-media","product_id":"p-1","kind":"gallery","content_type":"image/jpeg"}`, 200},
		{"media submit ok", "POST", "/api/v1/admin/media", admin, `{"object_key":"k","bucket":"product-media","product_id":"p-1","kind":"gallery"}`, 200},
		{"coupons available customer", "GET", "/api/v1/coupons/available", customer, "", 200},
		{"coupons available 匿名 401", "GET", "/api/v1/coupons/available", "", "", 401},
		{"templates list admin", "GET", "/api/v1/admin/coupon-templates", admin, "", 200},
		{"templates create admin", "POST", "/api/v1/admin/coupon-templates", admin, `{"name":"VIP","discount_rate":"0.05","valid_from":"2026-11-01T00:00:00Z","valid_to":"2026-12-01T00:00:00Z","schedule_type":"none","trigger_type":"none","target_scope":"all_customer","enabled":true}`, 200},
		{"templates update admin", "PUT", "/api/v1/admin/coupon-templates/t-1", admin, `{"name":"VIP","discount_rate":"0.05","valid_from":"2026-11-01T00:00:00Z","valid_to":"2026-12-01T00:00:00Z","schedule_type":"none","trigger_type":"none","target_scope":"all_customer","enabled":true}`, 200},
		{"templates delete 204", "DELETE", "/api/v1/admin/coupon-templates/t-1", admin, "", 204},
		{"issue admin ok", "POST", "/api/v1/admin/coupons/issue", admin, `{"template_id":"t-1","customer_ids":["c-1"]}`, 200},
		{"sales issue customer 403", "POST", "/api/v1/sales/coupons/issue", customer, `{"template_id":"t-1","customer_id":"c-1"}`, 403},
		{"sales issue sales ok", "POST", "/api/v1/sales/coupons/issue", sales, `{"template_id":"t-1","customer_id":"c-1"}`, 200},
		{"sales templates sales ok", "GET", "/api/v1/sales/coupon-templates", sales, "", 200},
		{"stats admin ok", "GET", "/api/v1/admin/coupons/stats", admin, "", 200},
		{"usages admin ok", "GET", "/api/v1/admin/coupons/usages", admin, "", 200},
		{"dead letters admin 403", "GET", "/api/v1/admin/ops/product-svc/dead-letters", admin, "", 403},
		{"dead letters SA ok", "GET", "/api/v1/admin/ops/product-svc/dead-letters", signedToken(t, jwtx.RoleSeniorAdmin, 1), "", 200},
		{"dead letters 非法 service", "GET", "/api/v1/admin/ops/order-svc/dead-letters", signedToken(t, jwtx.RoleSeniorAdmin, 1), "", 400},
		{"replay SA ok", "POST", "/api/v1/admin/ops/product-svc/dead-letters/d-1/replay", signedToken(t, jwtx.RoleSeniorAdmin, 1), "", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doReq(t, r, tc.method, tc.path, tc.token, tc.body)
			require.Equal(t, tc.want, w.Code, "body: %s", w.Body.String())
		})
	}
}

// TestRouter_Pagination 锁 M6 分层：binding tag 只拦下界（负值 → 400），**上界不在 handler 拦**、
// 原样透传给 service（由 service.CheckPaging → db.Paginate 判定并映射 400）。
// 真实映射由 service 层测试锁：product.TestListProducts_PagingOverLimit400 /
// coupon.TestListTemplates_PagingOverLimit400。
func TestRouter_Pagination(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	require.Equal(t, 200, doReq(t, r, "GET", "/api/v1/products?page=1&page_size=0", "", "").Code)
	require.Equal(t, 200, doReq(t, r, "GET", "/api/v1/products?limit=21&page=1&page_size=10", "", "").Code, "分页参数存在时 limit 必须忽略")
	require.Equal(t, 400, doReq(t, r, "GET", "/api/v1/products?page=1&page_size=-1", "", "").Code, "binding 拦下界")

	svc := &mockProductSvc{}
	r2 := newTestRouter(t, svc, &mockCouponSvc{})
	require.Equal(t, 200, doReq(t, r2, "GET", "/api/v1/products?page=1&page_size=101", "", "").Code)
	require.Equal(t, 101, svc.gotPageSize, "上界交 service 层判定（M6 / D5），handler 不自行拦")
}

// TestRouter_ProductDetailCustomerID 锁详情端登录 customer 时透传 user_id（SV102 数据源）。
func TestRouter_ProductDetailCustomerID(t *testing.T) {
	svc := &mockProductSvc{}
	r := newTestRouter(t, svc, &mockCouponSvc{})
	doReq(t, r, "GET", "/api/v1/products/p-1", signedToken(t, jwtx.RoleCustomer, 1), "")
	require.Equal(t, "u-1", svc.gotCustomerID)

	svc2 := &mockProductSvc{}
	r2 := newTestRouter(t, svc2, &mockCouponSvc{})
	doReq(t, r2, "GET", "/api/v1/products/p-1", "", "")
	require.Empty(t, svc2.gotCustomerID, "匿名 → customerID 空")
}

// TestRouter_ErrorEnvelope 锁 E5/E12：错误响应 envelope 三字段（非 gin.H 手拼）。
func TestRouter_ErrorEnvelope(t *testing.T) {
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	w := doReq(t, r, "GET", "/api/v1/admin/products", signedToken(t, jwtx.RoleCustomer, 1), "")
	require.Equal(t, 403, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Contains(t, body, "code")
	require.Contains(t, body, "message")
	require.Contains(t, body, "trace_id")
}

// --- 错误映射与剩余分支 ---

// errMock 从所有方法返回固定错误。
type errMock struct {
	ProductService
	err error
}

func (m *errMock) GetAdminProduct(ctx context.Context, id string) (*product.AdminProductDetailResp, error) {
	return nil, m.err
}
func (m *errMock) ListProducts(ctx context.Context, q product.ListProductsQuery) (*product.ProductListResp, error) {
	return nil, m.err
}
func (m *errMock) ListCategories(ctx context.Context, userID string) ([]product.CategoryItem, error) {
	return nil, m.err
}
func (m *errMock) ListPromotions(ctx context.Context) ([]product.PromotionItem, error) {
	return nil, m.err
}
func (m *errMock) DeleteProduct(ctx context.Context, id string) error { return m.err }
func (m *errMock) CreateProduct(ctx context.Context, in product.CreateProductReq) (*product.AdminProductDetailResp, error) {
	return nil, m.err
}
func (m *errMock) ListAdminProducts(ctx context.Context, q product.ListProductsQuery) (*product.AdminProductListResp, error) {
	return nil, m.err
}
func (m *errMock) UpdateProduct(ctx context.Context, id string, in product.CreateProductReq) (*product.AdminProductDetailResp, error) {
	return nil, m.err
}
func (m *errMock) SetProductStatus(ctx context.Context, id, status string) (*product.AdminProductDetailResp, error) {
	return nil, m.err
}
func (m *errMock) PresignMedia(ctx context.Context, userID string, in product.PresignMediaReq) (*product.PresignMediaResp, error) {
	return nil, m.err
}
func (m *errMock) SubmitMedia(ctx context.Context, userID string, in product.SubmitMediaReq) (*product.SubmitMediaResp, error) {
	return nil, m.err
}
func (m *errMock) GetProductDetail(ctx context.Context, regionID int8, qualityStd uint32, id, customerID string) (*product.ProductDetailResp, error) {
	return nil, m.err
}

// TestRouter_ServiceErrors 锁错误映射：AppError → 对应状态码 + envelope；非 AppError → 500。
func TestRouter_ServiceErrors(t *testing.T) {
	admin := signedToken(t, jwtx.RoleAdmin, 1)
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"not found 404", apperr.ErrNotFound, 404},
		{"failed precondition 409", apperr.ErrFailedPrecondition, 409},
		{"raw error 500", errors.New("boom"), 500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t, &errMock{err: tc.err}, &mockCouponSvc{})
			w := doReq(t, r, "GET", "/api/v1/admin/products/p-1", admin, "")
			require.Equal(t, tc.want, w.Code)
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Contains(t, body, "code")
			require.Contains(t, body, "trace_id")
		})
	}
}

// TestRouter_CategoriesAndPromotions 锁剩余公开端点成功路径（listCategories/getAdminProduct/updateProduct）。
func TestRouter_CategoriesAndPromotions(t *testing.T) {
	admin := signedToken(t, jwtx.RoleAdmin, 1)
	r := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})
	require.Equal(t, 200, doReq(t, r, "GET", "/api/v1/categories", "", "").Code)
	require.Equal(t, 200, doReq(t, r, "GET", "/api/v1/admin/products/p-1", admin, "").Code)
	w := doReq(t, r, "PUT", "/api/v1/admin/products/p-1", admin,
		`{"name":"n","category":"bone-china","pattern":"p","skus":[{"shape_code":"plates","size_label":"s","base_price":"1.00","moq":10}]}`)
	require.Equal(t, 200, w.Code)
}

// TestGrpcDispatcher 锁 h2c 分流（照 user-svc 口径）：HTTP/2+grpc → gRPC；nil → 503；HTTP/1 → Gin。
func TestGrpcDispatcher(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := newTestRouter(t, &mockProductSvc{}, &mockCouponSvc{})

	// nil grpc server + grpc 请求 → 503
	d := NewServer(engine, nil)
	req := httptest.NewRequest("POST", "/product.v1.ProductService/GetSku", nil)
	req.ProtoMajor = 2
	req.Header.Set("Content-Type", "application/grpc")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, req)
	require.Equal(t, 503, w.Code)

	// 真实 grpc handler → 透传
	fakeGRPC := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	d2 := NewServer(engine, fakeGRPC)
	w2 := httptest.NewRecorder()
	d2.ServeHTTP(w2, req)
	require.Equal(t, 200, w2.Code)

	// HTTP/1.1 → Gin 引擎
	req3 := httptest.NewRequest("GET", "/health", nil)
	w3 := httptest.NewRecorder()
	d2.ServeHTTP(w3, req3)
	require.Equal(t, 200, w3.Code)
}

// TestRespondError_NonAppError 锁 500 兜底（respondError 本体）。
func TestRespondError_NonAppError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/x", nil)
	respondError(c, errors.New("boom"))
	require.Equal(t, 500, c.Writer.Status())
}

// --- 全端点错误路径扫尾（每 handler 的 respondError 分支） ---

type couponErrMock struct {
	CouponService
	err error
}

func (m *couponErrMock) ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) (*coupon.TemplateListResp, error) {
	return nil, m.err
}
func (m *couponErrMock) CreateTemplate(ctx context.Context, in coupon.TemplateCreateReq) (*coupon.TemplateResp, error) {
	return nil, m.err
}
func (m *couponErrMock) UpdateTemplate(ctx context.Context, id string, in coupon.TemplateUpdateReq) (*coupon.TemplateResp, error) {
	return nil, m.err
}
func (m *couponErrMock) DeleteTemplate(ctx context.Context, id string) error { return m.err }
func (m *couponErrMock) IssueCoupons(ctx context.Context, operatorID string, in coupon.IssueReq) (*coupon.IssueResp, error) {
	return nil, m.err
}
func (m *couponErrMock) IssueCouponForSales(ctx context.Context, salesID string, in coupon.SalesIssueReq) (*coupon.SalesIssueResp, error) {
	return nil, m.err
}
func (m *couponErrMock) ListAvailable(ctx context.Context, customerID string) ([]coupon.AvailableCoupon, error) {
	return nil, m.err
}
func (m *couponErrMock) CouponStats(ctx context.Context, q coupon.StatsQuery) (*coupon.StatsResp, error) {
	return nil, m.err
}
func (m *couponErrMock) ListUsages(ctx context.Context, page, pageSize int) (*coupon.UsagesResp, error) {
	return nil, m.err
}
func (m *couponErrMock) ListDeadLetters(ctx context.Context, page, pageSize int) (*coupon.DeadLetterListResp, error) {
	return nil, m.err
}
func (m *couponErrMock) ReplayDeadLetter(ctx context.Context, operatorID, id string) error {
	return m.err
}

func TestRouter_CouponErrorPaths(t *testing.T) {
	admin := signedToken(t, jwtx.RoleAdmin, 1)
	sales := signedToken(t, jwtx.RoleSales, 1)
	customer := signedToken(t, jwtx.RoleCustomer, 1)
	sa := signedToken(t, jwtx.RoleSeniorAdmin, 1)
	tpl := `{"name":"VIP","discount_rate":"0.05","valid_from":"2026-11-01T00:00:00Z","valid_to":"2026-12-01T00:00:00Z","schedule_type":"none","trigger_type":"none","target_scope":"all_customer","enabled":true}`

	cases := []struct {
		name, method, path, token, body string
		want                            int
	}{
		{"available", "GET", "/api/v1/coupons/available", customer, "", 500},
		{"templates list", "GET", "/api/v1/admin/coupon-templates", admin, "", 500},
		{"templates create", "POST", "/api/v1/admin/coupon-templates", admin, tpl, 500},
		{"templates update", "PUT", "/api/v1/admin/coupon-templates/t-1", admin, tpl, 500},
		{"templates delete", "DELETE", "/api/v1/admin/coupon-templates/t-1", admin, "", 500},
		{"issue", "POST", "/api/v1/admin/coupons/issue", admin, `{"template_id":"t-1"}`, 500},
		{"sales issue", "POST", "/api/v1/sales/coupons/issue", sales, `{"template_id":"t-1","customer_id":"c-1"}`, 500},
		{"stats", "GET", "/api/v1/admin/coupons/stats", admin, "", 500},
		{"usages", "GET", "/api/v1/admin/coupons/usages", admin, "", 500},
		{"dead letters", "GET", "/api/v1/admin/ops/product-svc/dead-letters", sa, "", 500},
		{"replay", "POST", "/api/v1/admin/ops/product-svc/dead-letters/d-1/replay", sa, "", 500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t, &mockProductSvc{}, &couponErrMock{err: errors.New("boom")})
			w := doReq(t, r, tc.method, tc.path, tc.token, tc.body)
			require.Equal(t, tc.want, w.Code)
		})
	}
}

// TestRouter_ProductErrorPaths 产品 handler 错误分支扫尾。
func TestRouter_ProductErrorPaths(t *testing.T) {
	admin := signedToken(t, jwtx.RoleAdmin, 1)
	r := newTestRouter(t, &errMock{err: apperr.ErrNotFound}, &mockCouponSvc{})
	require.Equal(t, 404, doReq(t, r, "GET", "/api/v1/products", "", "").Code)
	require.Equal(t, 404, doReq(t, r, "GET", "/api/v1/products/p-1", "", "").Code)
	require.Equal(t, 404, doReq(t, r, "GET", "/api/v1/categories", "", "").Code)
	require.Equal(t, 404, doReq(t, r, "GET", "/api/v1/promotions", "", "").Code)
	require.Equal(t, 404, doReq(t, r, "GET", "/api/v1/admin/products", admin, "").Code)
	require.Equal(t, 404, doReq(t, r, "DELETE", "/api/v1/admin/products/p-1", admin, "").Code)
}
