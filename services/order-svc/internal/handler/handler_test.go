package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/order-svc/internal/fulfillment"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "handler-test-secret"

// —— mock 端口（函数字段覆写，默认零值成功）——

type mockOrders struct {
	create    func(context.Context, order.CreateOrderInput) (*order.CreateOrderResult, error)
	getOrder  func(context.Context, string, model.Actor) (*order.OrderDetailView, error)
	list      func(context.Context, model.OrderListFilter) ([]model.Order, int64, error)
	cancel    func(context.Context, string, model.Actor) (*model.OrderDetail, error)
	contract  func(context.Context, string, string) (*order.ContractView, error)
	signature func(context.Context, string, string, order.SignatureInput) (*order.SignatureResult, error)
	snapshot  func(context.Context, string) (*string, *string)
}

func (m *mockOrders) CreateOrder(ctx context.Context, in order.CreateOrderInput) (*order.CreateOrderResult, error) {
	if m.create != nil {
		return m.create(ctx, in)
	}
	return &order.CreateOrderResult{Order: model.OrderDetail{Order: model.Order{ID: "o1", Status: model.StatusPending}}, PaymentNo: "PAY-1", PayToken: "tok"}, nil
}
func (m *mockOrders) GetContract(ctx context.Context, id, actorID string) (*order.ContractView, error) {
	if m.contract != nil {
		return m.contract(ctx, id, actorID)
	}
	return &order.ContractView{Status: "generated", HTML: "<html>", DocumentHash: strings.Repeat("ab", 32)}, nil
}
func (m *mockOrders) SubmitSignature(ctx context.Context, id, actorID string, in order.SignatureInput) (*order.SignatureResult, error) {
	if m.signature != nil {
		return m.signature(ctx, id, actorID, in)
	}
	return &order.SignatureResult{Verified: true, SignatureID: "sig1"}, nil
}
func (m *mockOrders) ListOrders(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error) {
	if m.list != nil {
		return m.list(ctx, f)
	}
	return []model.Order{{ID: "o1", Status: model.StatusSourcing, CustomerID: "u1", TotalAmount: "100.00", CouponAmount: "0.00"}}, 1, nil
}
func (m *mockOrders) GetOrder(ctx context.Context, id string, a model.Actor) (*order.OrderDetailView, error) {
	if m.getOrder != nil {
		return m.getOrder(ctx, id, a)
	}
	no := "PAY-1"
	return &order.OrderDetailView{
		OrderDetail: model.OrderDetail{Order: model.Order{ID: "o1", Status: model.StatusInProduction, CustomerID: "u1", TotalAmount: "100.00", CouponAmount: "5.00"},
			Items:     []model.OrderItem{{SkuID: "s1", OriginalPrice: "10.00", Qty: 10}},
			QCReports: []model.QCReport{{Result: "passed", ReportObjectKeys: []string{"k1"}}}},
		PaymentNo: &no, PaymentStatus: "SUCCESS",
	}, nil
}
func (m *mockOrders) CancelOrder(ctx context.Context, id string, a model.Actor) (*model.OrderDetail, error) {
	if m.cancel != nil {
		return m.cancel(ctx, id, a)
	}
	return &model.OrderDetail{Order: model.Order{ID: "o1", Status: model.StatusCancelled}}, nil
}
func (m *mockOrders) PaymentSnapshot(ctx context.Context, id string) (*string, *string) {
	if m.snapshot != nil {
		return m.snapshot(ctx, id)
	}
	return nil, nil
}

type mockPayments struct {
	reopen  func(context.Context, string, model.PaymentType, model.Actor) (*order.PaymentCredentials, error)
	latest  func(context.Context, string, model.PaymentType, model.Actor) (*order.PaymentView, error)
	byNo    func(context.Context, string, model.Actor) (*order.CashierView, error)
	confirm func(context.Context, string, string, model.Actor) (*order.PaymentView, error)
	close   func(context.Context, string, model.Actor) (*order.PaymentView, error)
	accept  func(context.Context, string, model.Actor) (*order.PaymentCredentials, error)
	finish  func(context.Context, string, model.Actor) (*order.FinishResult, error)
}

func (m *mockPayments) AcceptOrder(ctx context.Context, id string, a model.Actor) (*order.PaymentCredentials, error) {
	if m.accept != nil {
		return m.accept(ctx, id, a)
	}
	return &order.PaymentCredentials{PaymentNo: "PAY-B"}, nil
}
func (m *mockPayments) ReopenPayment(ctx context.Context, id string, k model.PaymentType, a model.Actor) (*order.PaymentCredentials, error) {
	if m.reopen != nil {
		return m.reopen(ctx, id, k, a)
	}
	return &order.PaymentCredentials{PaymentNo: "PAY-1", BizNo: "o1-DEPOSIT-1", Seq: 1}, nil
}
func (m *mockPayments) LatestPayment(ctx context.Context, id string, k model.PaymentType, a model.Actor) (*order.PaymentView, error) {
	if m.latest != nil {
		return m.latest(ctx, id, k, a)
	}
	return &order.PaymentView{PaymentNo: "PAY-1", Status: "SUCCESS", PaymentType: string(k), OrderID: id}, nil
}
func (m *mockPayments) GetPaymentByNo(ctx context.Context, no string, a model.Actor) (*order.CashierView, error) {
	if m.byNo != nil {
		return m.byNo(ctx, no, a)
	}
	return &order.CashierView{PaymentView: order.PaymentView{PaymentNo: no, Status: "INIT"}, PayToken: "tok"}, nil
}
func (m *mockPayments) ConfirmPay(ctx context.Context, no, token string, a model.Actor) (*order.PaymentView, error) {
	if m.confirm != nil {
		return m.confirm(ctx, no, token, a)
	}
	return &order.PaymentView{PaymentNo: no, Status: "SUCCESS"}, nil
}
func (m *mockPayments) ClosePay(ctx context.Context, no string, a model.Actor) (*order.PaymentView, error) {
	if m.close != nil {
		return m.close(ctx, no, a)
	}
	return &order.PaymentView{PaymentNo: no, Status: "CLOSED"}, nil
}
func (m *mockPayments) ManualFinish(ctx context.Context, id string, a model.Actor) (*order.FinishResult, error) {
	if m.finish != nil {
		return m.finish(ctx, id, a)
	}
	return &order.FinishResult{OrderID: id, Status: "COMPLETED"}, nil
}

type mockFulfillment struct {
	assign func(context.Context, string, model.Actor, string) (*model.OrderDetail, error)
	prod   func(context.Context, string, model.Actor) (*model.OrderDetail, error)
	prog   func(context.Context, string, model.Actor, fulfillment.ProgressInput) (*model.OrderDetail, error)
	qc     func(context.Context, string, model.Actor, fulfillment.QCInput) (*model.OrderDetail, error)
	ship   func(context.Context, string, model.Actor, fulfillment.ShipmentInput) (*fulfillment.ShipmentView, error)
	bl     func(context.Context, string, model.Actor, string) (*fulfillment.BLView, error)
}

func (m *mockFulfillment) AssignInspector(ctx context.Context, id string, a model.Actor, i string) (*model.OrderDetail, error) {
	if m.assign != nil {
		return m.assign(ctx, id, a, i)
	}
	return &model.OrderDetail{Order: model.Order{ID: id}}, nil
}
func (m *mockFulfillment) StartProduction(ctx context.Context, id string, a model.Actor) (*model.OrderDetail, error) {
	if m.prod != nil {
		return m.prod(ctx, id, a)
	}
	return &model.OrderDetail{Order: model.Order{ID: id}}, nil
}
func (m *mockFulfillment) AddProgress(ctx context.Context, id string, a model.Actor, in fulfillment.ProgressInput) (*model.OrderDetail, error) {
	if m.prog != nil {
		return m.prog(ctx, id, a, in)
	}
	return &model.OrderDetail{Order: model.Order{ID: id}}, nil
}
func (m *mockFulfillment) RecordQC(ctx context.Context, id string, a model.Actor, in fulfillment.QCInput) (*model.OrderDetail, error) {
	if m.qc != nil {
		return m.qc(ctx, id, a, in)
	}
	return &model.OrderDetail{Order: model.Order{ID: id}}, nil
}
func (m *mockFulfillment) BookShipment(ctx context.Context, id string, a model.Actor, in fulfillment.ShipmentInput) (*fulfillment.ShipmentView, error) {
	if m.ship != nil {
		return m.ship(ctx, id, a, in)
	}
	return &fulfillment.ShipmentView{OrderID: id, Status: "QC_PASSED", VesselName: "v"}, nil
}
func (m *mockFulfillment) SubmitBL(ctx context.Context, id string, a model.Actor, key string) (*fulfillment.BLView, error) {
	if m.bl != nil {
		return m.bl(ctx, id, a, key)
	}
	return &fulfillment.BLView{OrderID: id, Status: "SHIPPED", BlObjectKey: key}, nil
}

type mockMedia struct {
	presign  func(context.Context, string, model.Actor, string, string) (*order.PresignResult, error)
	download func(context.Context, string, string, model.Actor) (*order.DownloadResult, error)
}

func (m *mockMedia) Presign(ctx context.Context, id string, a model.Actor, p, ct string) (*order.PresignResult, error) {
	if m.presign != nil {
		return m.presign(ctx, id, a, p, ct)
	}
	return &order.PresignResult{ObjectKey: "order-media/o1/x.png", UploadURL: "http://up"}, nil
}
func (m *mockMedia) Download(ctx context.Context, id, key string, a model.Actor) (*order.DownloadResult, error) {
	if m.download != nil {
		return m.download(ctx, id, key, a)
	}
	return &order.DownloadResult{DownloadURL: "http://down"}, nil
}

type mockOps struct {
	sagaList func(context.Context, int, int, string) ([]model.SagaOpsItem, int64, error)
	replay   func(context.Context, string, string) error
	reopen   func(context.Context, int, int) ([]model.ReopenExhaustedItem, int64, error)
	stuck    func(context.Context, int, int) ([]model.StuckOrder, int64, error)
	dlList   func(context.Context, int, int) ([]model.DeadLetterItem, int64, error)
	dlReplay func(context.Context, string, string, model.Actor) (*order.ReplayResult, error)
}

func (m *mockOps) ListSagaOps(ctx context.Context, p, ps int, st string) ([]model.SagaOpsItem, int64, error) {
	if m.sagaList != nil {
		return m.sagaList(ctx, p, ps, st)
	}
	return nil, 0, nil
}
func (m *mockOps) ReplaySaga(ctx context.Context, id, actorID string) error {
	if m.replay != nil {
		return m.replay(ctx, id, actorID)
	}
	return nil
}
func (m *mockOps) ListReopenExhausted(ctx context.Context, p, ps int) ([]model.ReopenExhaustedItem, int64, error) {
	if m.reopen != nil {
		return m.reopen(ctx, p, ps)
	}
	return nil, 0, nil
}
func (m *mockOps) ListStuckOrders(ctx context.Context, p, ps int) ([]model.StuckOrder, int64, error) {
	if m.stuck != nil {
		return m.stuck(ctx, p, ps)
	}
	return nil, 0, nil
}
func (m *mockOps) ListDeadLetters(ctx context.Context, p, ps int) ([]model.DeadLetterItem, int64, error) {
	if m.dlList != nil {
		return m.dlList(ctx, p, ps)
	}
	return nil, 0, nil
}
func (m *mockOps) ReplayDeadLetter(ctx context.Context, svc, id string, a model.Actor) (*order.ReplayResult, error) {
	if m.dlReplay != nil {
		return m.dlReplay(ctx, svc, id, a)
	}
	return &order.ReplayResult{Replayed: true, ID: id, Source: "publish"}, nil
}

// fakeRevocation 从未吊销（GC37 校验侧测试桩）。
type fakeRevocation struct{}

func (fakeRevocation) RevokedAt(context.Context, string) (time.Time, error) {
	return time.Time{}, nil
}

func newRouter(t *testing.T, mo *mockOrders, mp *mockPayments, mf *mockFulfillment, mm *mockMedia, mop *mockOps, trusted ...netip.Prefix) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	return NewRouter(Deps{
		ServiceName: "order-svc", JWTSecret: testSecret, Revocation: fakeRevocation{}, TrustedProxyCIDRs: trusted,
		Orders: mo, Payments: mp, Fulfillment: mf, Media: mm, Ops: mop,
	})
}

func doReq(r *gin.Engine, method, path, role, body string, headers map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if role != "" {
		tok, _ := jwtx.GenerateAccessToken("u1", role, 1, testSecret)
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestRouteMatrix — §9.3 恰 27 行：逐行允许角色 200 / 拒绝角色 403 / 无 token 401。
func TestRouteMatrix(t *testing.T) {
	mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
	r := newRouter(t, mo, mp, mf, mm, mop)
	all := []string{"customer", "sales", "inspector", "supplier", "admin", "senior_admin"}
	cases := []struct {
		method, path string
		allowed      []string
		body         string
		headers      map[string]string
	}{
		{"POST", "/api/v1/orders", []string{"customer"}, `{"items":[{"sku_id":"s1","qty":1,"snapshot_price":"10.00"}],"delivery_address":"a"}`, map[string]string{"Idempotency-Key": "11111111-1111-4111-8111-111111111111"}},
		{"GET", "/api/v1/orders", all, "", nil},
		{"GET", "/api/v1/orders/o1", all, "", nil},
		{"POST", "/api/v1/orders/o1/cancel", []string{"customer", "admin", "senior_admin"}, "", nil},
		{"GET", "/api/v1/orders/o1/contract", []string{"customer"}, "", nil},
		{"POST", "/api/v1/orders/o1/contract/signatures", []string{"customer"}, `{"cert_id":"c1","document_hash":"` + strings.Repeat("ab", 32) + `","signature":"c2ln"}`, map[string]string{"X-Forwarded-For": "203.0.113.7, 10.0.0.1"}},
		{"POST", "/api/v1/orders/o1/payments", []string{"customer"}, `{}`, nil},
		{"GET", "/api/v1/orders/o1/payments/latest", all, "", nil},
		{"GET", "/api/v1/payments/PAY-1", []string{"customer"}, "", nil},
		{"POST", "/api/v1/cashier/PAY-1/confirm", []string{"customer"}, `{"pay_token":"tok"}`, nil},
		{"POST", "/api/v1/cashier/PAY-1/cancel", []string{"customer"}, "", nil},
		{"POST", "/api/v1/orders/o1/acceptance", []string{"customer"}, "", nil},
		{"PUT", "/api/v1/orders/o1/assignment", []string{"admin", "senior_admin"}, `{"inspector_id":"i1"}`, nil},
		{"POST", "/api/v1/orders/o1/production", []string{"inspector"}, "", nil},
		{"POST", "/api/v1/orders/o1/progress", []string{"inspector"}, `{"stage_name":"s","percent":50}`, nil},
		{"POST", "/api/v1/orders/o1/qc", []string{"inspector"}, `{"result":"passed","report_object_keys":["k1"]}`, nil},
		{"POST", "/api/v1/orders/o1/shipment", []string{"sales", "admin", "senior_admin"}, `{"vessel_name":"v","voyage_no":"voy","container_no":"c","etd":"2026-12-01T00:00:00Z"}`, nil},
		{"POST", "/api/v1/orders/o1/shipment/bl", []string{"sales", "admin", "senior_admin"}, `{"object_key":"order-media/o1/bl.pdf"}`, nil},
		{"POST", "/api/v1/orders/o1/media/presign", []string{"inspector", "sales", "admin", "senior_admin"}, `{"purpose":"qc_report","content_type":"image/png"}`, nil},
		{"GET", "/api/v1/orders/o1/media/download?object_key=k1", all, "", nil},
		{"GET", "/api/v1/admin/ops/saga-compensations", []string{"senior_admin"}, "", nil},
		{"POST", "/api/v1/admin/ops/saga-compensations/sg1/replay", []string{"senior_admin"}, "", nil},
		{"GET", "/api/v1/admin/ops/payment-reopen-exhausted", []string{"senior_admin"}, "", nil},
		{"GET", "/api/v1/admin/ops/stuck-orders", []string{"senior_admin"}, "", nil},
		{"POST", "/api/v1/admin/ops/stuck-orders/o1/finish", []string{"senior_admin"}, "", nil},
		{"GET", "/api/v1/admin/ops/order-svc/dead-letters", []string{"senior_admin"}, "", nil},
		{"POST", "/api/v1/admin/ops/order-svc/dead-letters/d1/replay", []string{"senior_admin"}, "", nil},
	}
	require.Len(t, cases, 27)
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			allowedSet := map[string]bool{}
			for _, a := range tc.allowed {
				allowedSet[a] = true
			}
			for _, role := range all {
				w := doReq(r, tc.method, tc.path, role, tc.body, tc.headers)
				if allowedSet[role] {
					assert.Equal(t, http.StatusOK, w.Code, "role %s should be allowed", role)
				} else {
					assert.Equal(t, http.StatusForbidden, w.Code, "role %s should be denied", role)
				}
			}
			w := doReq(r, tc.method, tc.path, "", tc.body, tc.headers)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "no token → 401")
		})
	}
}

// TestHandler_Binding — 关键 binding / 错误分支。
func TestHandler_Binding(t *testing.T) {
	mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
	r := newRouter(t, mo, mp, mf, mm, mop)
	t.Run("Create 缺 Idempotency-Key → 400", func(t *testing.T) {
		w := doReq(r, "POST", "/api/v1/orders", "customer", `{"items":[],"delivery_address":"a"}`, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("Download 缺 object_key → 400", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders/o1/media/download", "customer", "", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("ReopenPayments 非法 payment_type → 400", func(t *testing.T) {
		w := doReq(r, "POST", "/api/v1/orders/o1/payments", "customer", `{"payment_type":"REFUND"}`, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("LatestPayment 缺省 DEPOSIT", func(t *testing.T) {
		var got model.PaymentType
		mp.latest = func(_ context.Context, _ string, k model.PaymentType, _ model.Actor) (*order.PaymentView, error) {
			got = k
			return &order.PaymentView{}, nil
		}
		w := doReq(r, "GET", "/api/v1/orders/o1/payments/latest", "customer", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, model.PaymentDeposit, got)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	})
	t.Run("DeadLetterList service 非 order-svc → 400", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/admin/ops/payment-svc/dead-letters", "senior_admin", "", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("page_size 超限 → 400", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders?page_size=101", "admin", "", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("CashierConfirm 缺 pay_token → 400", func(t *testing.T) {
		w := doReq(r, "POST", "/api/v1/cashier/PAY-1/confirm", "customer", `{}`, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
	t.Run("签章客户端 IP 信任边界", func(t *testing.T) {
		newCapture := func(trusted ...netip.Prefix) (*gin.Engine, *string, *int) {
			mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
			gotIP := ""
			calls := 0
			mo.signature = func(_ context.Context, _, _ string, in order.SignatureInput) (*order.SignatureResult, error) {
				calls++
				gotIP = in.ClientIP
				return &order.SignatureResult{Verified: true}, nil
			}
			return newRouter(t, mo, mp, mf, mm, mop, trusted...), &gotIP, &calls
		}
		body := `{"cert_id":"c1","document_hash":"` + strings.Repeat("ab", 32) + `","signature":"c2ln"}`
		t.Run("受信 gateway 单 IP XFF", func(t *testing.T) {
			r, gotIP, _ := newCapture(netip.MustParsePrefix("192.0.2.0/24"))
			w := doReq(r, "POST", "/api/v1/orders/o1/contract/signatures", "customer", body,
				map[string]string{"X-Forwarded-For": "203.0.113.7"})
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "203.0.113.7", *gotIP)
		})
		t.Run("非受信直连伪造 XFF 被忽略", func(t *testing.T) {
			r, gotIP, _ := newCapture()
			w := doReq(r, "POST", "/api/v1/orders/o1/contract/signatures", "customer", body,
				map[string]string{"X-Forwarded-For": "203.0.113.7"})
			require.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, "192.0.2.1", *gotIP, "httptest 默认 RemoteAddr 是直连真实对端")
		})
		t.Run("受信 gateway 多段或非法 XFF fail-closed", func(t *testing.T) {
			for _, xff := range []string{"203.0.113.7, 10.0.0.1", "not-an-ip", ""} {
				r, _, calls := newCapture(netip.MustParsePrefix("192.0.2.0/24"))
				w := doReq(r, "POST", "/api/v1/orders/o1/contract/signatures", "customer", body,
					map[string]string{"X-Forwarded-For": xff})
				require.Equal(t, http.StatusBadRequest, w.Code, "xff=%q", xff)
				assert.Zero(t, *calls)
			}
		})
	})
	t.Run("Get / GetPayment / Download no-store", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders/o1", "customer", "", nil)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		w = doReq(r, "GET", "/api/v1/payments/PAY-1", "customer", "", nil)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		w = doReq(r, "GET", "/api/v1/orders/o1/media/download?object_key=k1", "customer", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"), "Download 响应为 1h 签名 URL")
	})
}

// TestHandler_Views — 供应商裁剪 / 客户状态映射 / OR11 字段集。
func TestHandler_Views(t *testing.T) {
	mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
	r := newRouter(t, mo, mp, mf, mm, mop)
	t.Run("供应商详情裁剪", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders/o1", "supplier", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var v map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		assert.NotContains(t, v, "total_amount")
		assert.NotContains(t, v, "coupon_amount")
		assert.NotContains(t, v, "customer_id")
		assert.NotContains(t, v, "customer_name")
		assert.NotContains(t, v, "sales_id")
		items := v["order_items"].([]any)
		assert.NotContains(t, items[0], "original_price")
		qc := v["qc_reports"].([]any)
		assert.NotContains(t, qc[0], "report_object_keys")
		assert.Contains(t, v, "quality_standard")
		assert.Contains(t, v, "prepared_at")
	})
	t.Run("客户视角状态映射（OR3/CL42）", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders", "customer", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var v map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		items := v["items"].([]any)
		assert.Equal(t, "寻源排产中", items[0].(map[string]any)["status"])
		// 内部角色保留 10 态。
		w = doReq(r, "GET", "/api/v1/orders", "admin", "", nil)
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		items = v["items"].([]any)
		assert.Equal(t, "SOURCING", items[0].(map[string]any)["status"])
	})
	t.Run("客户详情含支付字段与时间戳组", func(t *testing.T) {
		w := doReq(r, "GET", "/api/v1/orders/o1", "customer", "", nil)
		var v map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &v))
		assert.Equal(t, "PAY-1", v["payment_no"])
		assert.Equal(t, "SUCCESS", v["payment_status"])
		assert.Contains(t, v, "confirmed_at")
		assert.Contains(t, v, "shipping")
		assert.Contains(t, v, "total_amount")
	})
}

func TestHandler_ResponseContracts(t *testing.T) {
	t.Run("SC120 创建响应采用返回的支付状态", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		mo.create = func(context.Context, order.CreateOrderInput) (*order.CreateOrderResult, error) {
			return &order.CreateOrderResult{Order: model.OrderDetail{}, PaymentNo: "PAY-1", PaymentStatus: "SUCCESS"}, nil
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "POST", "/api/v1/orders", "customer", `{"items":[],"delivery_address":"a"}`, map[string]string{"Idempotency-Key": "11111111-1111-4111-8111-111111111111"})
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "SUCCESS", body["order"].(map[string]any)["payment_status"])
	})
	t.Run("写端点快照台账读失败 → payment_status 为 null 而非空串", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		mo.snapshot = func(context.Context, string) (*string, *string) { return nil, nil }
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "POST", "/api/v1/orders/o1/production", "inspector", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Contains(t, body, "payment_status", "字段仍下发")
		assert.Nil(t, body["payment_status"])
	})
	t.Run("写端点快照尚无支付单 → payment_status 仍为空串", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		mo.snapshot = func(context.Context, string) (*string, *string) {
			empty := ""
			return nil, &empty
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "POST", "/api/v1/orders/o1/production", "inspector", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "", body["payment_status"], "既有响应不变")
	})

	t.Run("SC101 供应商 latest 真正省略 amount", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		mp.latest = func(context.Context, string, model.PaymentType, model.Actor) (*order.PaymentView, error) {
			return &order.PaymentView{PaymentNo: "PAY-1", Amount: "12.34", CurrencyCode: "USD", Status: "INIT"}, nil
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "GET", "/api/v1/orders/o1/payments/latest", "supplier", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.NotContains(t, body, "amount")
		w = doReq(r, "GET", "/api/v1/orders/o1/payments/latest", "customer", "", nil)
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "12.34", body["amount"])
	})

	t.Run("SC102 signing_payload 与 document_hash 同 hex", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "GET", "/api/v1/orders/o1/contract", "customer", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, body["document_hash"], body["signing_payload"])
	})

	t.Run("SC123 Reopen 仅 EOF 缺省 DEPOSIT", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		var got model.PaymentType
		calls := 0
		mp.reopen = func(_ context.Context, _ string, kind model.PaymentType, _ model.Actor) (*order.PaymentCredentials, error) {
			calls++
			got = kind
			return &order.PaymentCredentials{}, nil
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "POST", "/api/v1/orders/o1/payments", "customer", `{"payment_type":`, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Zero(t, calls)
		w = doReq(r, "POST", "/api/v1/orders/o1/payments", "customer", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, model.PaymentDeposit, got)
		assert.Equal(t, 1, calls)
	})

	t.Run("SC132 percent 必填且显式 0 合法", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		var got int
		calls := 0
		mf.prog = func(_ context.Context, _ string, _ model.Actor, in fulfillment.ProgressInput) (*model.OrderDetail, error) {
			calls++
			got = in.Percent
			return &model.OrderDetail{}, nil
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		w := doReq(r, "POST", "/api/v1/orders/o1/progress", "inspector", `{"stage_name":"s","percent":0}`, nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Zero(t, got)
		assert.Equal(t, 1, calls)
		w = doReq(r, "POST", "/api/v1/orders/o1/progress", "inspector", `{"stage_name":"s"}`, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Equal(t, 1, calls)
	})

	t.Run("SC133 customer_id 仅 S/A/SA 可传", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		r := newRouter(t, mo, mp, mf, mm, mop)
		for _, role := range []string{"customer", "inspector", "supplier"} {
			w := doReq(r, "GET", "/api/v1/orders?customer_id=c1", role, "", nil)
			assert.Equal(t, http.StatusBadRequest, w.Code, role)
		}
		for _, role := range []string{"sales", "admin", "senior_admin"} {
			w := doReq(r, "GET", "/api/v1/orders?customer_id=c1", role, "", nil)
			assert.Equal(t, http.StatusOK, w.Code, role)
		}
	})

	t.Run("SC134 非数字分页 400 且零值归一化", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		r := newRouter(t, mo, mp, mf, mm, mop)
		for _, query := range []string{"page=nope", "page_size=nope"} {
			w := doReq(r, "GET", "/api/v1/orders?"+query, "admin", "", nil)
			assert.Equal(t, http.StatusBadRequest, w.Code, query)
		}
		mo.list = func(_ context.Context, f model.OrderListFilter) ([]model.Order, int64, error) {
			assert.Equal(t, 1, f.Page)
			assert.Equal(t, 20, f.PageSize)
			return nil, 0, nil
		}
		w := doReq(r, "GET", "/api/v1/orders?page=0&page_size=0", "admin", "", nil)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, float64(1), body["page"])
		assert.Equal(t, float64(20), body["page_size"])
	})

	t.Run("SC122 SC135 三组运维列表 snake_case 且 Saga 缺省 FAILED", func(t *testing.T) {
		mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
		mop.sagaList = func(_ context.Context, _, _ int, status string) ([]model.SagaOpsItem, int64, error) {
			assert.Equal(t, "FAILED", status)
			return []model.SagaOpsItem{{ID: "s1", OrderNo: "o1", Action: model.SagaCancelPending, PaymentBizNo: "b1", Attempts: 10, Status: model.SagaFailed}}, 1, nil
		}
		mop.reopen = func(context.Context, int, int) ([]model.ReopenExhaustedItem, int64, error) {
			return []model.ReopenExhaustedItem{{OrderID: "o1", OrderNo: "n1", PaymentType: model.PaymentDeposit, PaymentCount: 5}}, 1, nil
		}
		mop.stuck = func(context.Context, int, int) ([]model.StuckOrder, int64, error) {
			return []model.StuckOrder{{OrderID: "o1", OrderNo: "n1", Status: model.StatusPending}}, 1, nil
		}
		r := newRouter(t, mo, mp, mf, mm, mop)
		cases := []struct {
			path      string
			forbidden []string
			required  []string
		}{
			{"/api/v1/admin/ops/saga-compensations", []string{"ID", "OrderNo", "UpdatedAt", "updated_at"}, []string{"id", "order_no", "payment_biz_no"}},
			{"/api/v1/admin/ops/payment-reopen-exhausted", []string{"OrderID", "OrderNo", "PaymentType", "PaymentCount"}, []string{"order_id", "order_no", "payment_type", "payment_count"}},
			{"/api/v1/admin/ops/stuck-orders", []string{"OrderID", "OrderNo", "CreatedAt", "StuckSince"}, []string{"order_id", "order_no", "created_at", "stuck_since"}},
		}
		for _, tc := range cases {
			w := doReq(r, "GET", tc.path, "senior_admin", "", nil)
			require.Equal(t, http.StatusOK, w.Code)
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			item := body["items"].([]any)[0].(map[string]any)
			for _, key := range tc.forbidden {
				assert.NotContains(t, item, key, tc.path)
			}
			for _, key := range tc.required {
				assert.Contains(t, item, key, tc.path)
			}
		}
	})
}

// TestProbes — /health 恒 200、/ready 仅 MySQL、/metrics 同端口。
func TestProbes(t *testing.T) {
	mo, mp, mf, mm, mop := &mockOrders{}, &mockPayments{}, &mockFulfillment{}, &mockMedia{}, &mockOps{}
	r := newRouter(t, mo, mp, mf, mm, mop)
	w := doReq(r, "GET", "/health", "", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	w = doReq(r, "GET", "/metrics", "", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
}

// TestH2CDispatch — HTTP/2 + application/grpc → gRPC，其余 → Gin。
func TestH2CDispatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/ping", func(c *gin.Context) { c.String(200, "pong") })
	grpcCalled := false
	grpcHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { grpcCalled = true })
	srv := NewServer(engine, grpcHandler)

	req := httptest.NewRequest("GET", "/ping", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	assert.Equal(t, "pong", w.Body.String())
	assert.False(t, grpcCalled)

	req = httptest.NewRequest("POST", "/ceramic_trade.order.v1.OrderService/GetOrderStats", nil)
	req.ProtoMajor = 2
	req.Header.Set("Content-Type", "application/grpc")
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	assert.True(t, grpcCalled)
}
