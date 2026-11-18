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

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const testSecret = "handler-test-secret"

// --- 服务面假实现 ---

type fakeSourcing struct {
	page      *model.SourcingPage
	detail    *model.SourcingDetail
	bid       *model.Bid
	err       error
	calls     []string
	lastActor model.Actor
}

func (f *fakeSourcing) ListSourcing(_ context.Context, a model.Actor, _ model.SourcingListQuery) (*model.SourcingPage, error) {
	f.calls = append(f.calls, "list")
	f.lastActor = a
	if f.err != nil {
		return nil, f.err
	}
	return f.page, nil
}

func (f *fakeSourcing) GetSourcingDetail(_ context.Context, a model.Actor, _ string) (*model.SourcingDetail, error) {
	f.calls = append(f.calls, "detail")
	f.lastActor = a
	if f.err != nil {
		return nil, f.err
	}
	return f.detail, nil
}

func (f *fakeSourcing) SubmitBid(_ context.Context, _, _ string, _ model.BidInput) (*model.Bid, error) {
	f.calls = append(f.calls, "bid")
	if f.err != nil {
		return nil, f.err
	}
	return f.bid, nil
}

func (f *fakeSourcing) SelectSupplier(_ context.Context, _, _ string, _ model.SelectInput) (*model.SourcingDetail, error) {
	f.calls = append(f.calls, "select")
	if f.err != nil {
		return nil, f.err
	}
	return f.detail, nil
}

type fakeSupplier struct {
	bids   *model.MyBidsPage
	roster *model.SupplierPage
	stats  *model.SupplierStatsPage
	err    error
	calls  []string
}

func (f *fakeSupplier) ListMyBids(_ context.Context, _ string, _ model.MyBidsQuery) (*model.MyBidsPage, error) {
	f.calls = append(f.calls, "mybids")
	if f.err != nil {
		return nil, f.err
	}
	return f.bids, nil
}

func (f *fakeSupplier) ListActiveSuppliers(_ context.Context, _, _ int) (*model.SupplierPage, error) {
	f.calls = append(f.calls, "roster")
	if f.err != nil {
		return nil, f.err
	}
	return f.roster, nil
}

func (f *fakeSupplier) GetSupplierBidStats(_ context.Context, _ model.SupplierStatsQuery) (*model.SupplierStatsPage, error) {
	f.calls = append(f.calls, "stats")
	if f.err != nil {
		return nil, f.err
	}
	return f.stats, nil
}

type fakeOps struct {
	page   *model.DeadLetterPage
	replay *model.ReplayResult
	err    error
	calls  []string
}

func (f *fakeOps) ListDeadLetters(_ context.Context, _, _ int) (*model.DeadLetterPage, error) {
	f.calls = append(f.calls, "deadlist")
	if f.err != nil {
		return nil, f.err
	}
	return f.page, nil
}

func (f *fakeOps) ReplayDeadLetter(_ context.Context, _, _ string) (*model.ReplayResult, error) {
	f.calls = append(f.calls, "replay")
	if f.err != nil {
		return nil, f.err
	}
	return f.replay, nil
}

// fakeRevocation 恒未吊销（RevocationChecker 非 nil 契约）。
type fakeRevocation struct{}

func (fakeRevocation) RevokedAt(context.Context, string) (time.Time, error) { return time.Time{}, nil }

func newRouter(t *testing.T, fs *fakeSourcing, fsp *fakeSupplier, fo *fakeOps) *gin.Engine {
	t.Helper()
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	testutil.PinGinTestMode()
	r := NewRouter(Deps{
		ServiceName: "sourcing-svc",
		DB:          db,
		JWTSecret:   testSecret,
		Revocation:  fakeRevocation{},
		SourcingSvc: fs, SupplierSvc: fsp, OpsSvc: fo,
	})
	return r
}

func doRequest(t *testing.T, r http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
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

func tok(t *testing.T, role string) string {
	t.Helper()
	s, err := jwtx.GenerateAccessToken("u1", role, 1, testSecret)
	require.NoError(t, err)
	return s
}

var testTimes = time.Date(2026, 11, 16, 3, 0, 0, 0, time.UTC)

func sampleDetail() *model.SourcingDetail {
	return &model.SourcingDetail{
		Request: model.SourcingRequest{
			ID: "s1", OrderID: "o1", Status: model.StatusOpen, Deadline: testTimes.Add(time.Hour),
			SalesID: strP("sales-1"), Categories: []string{"porcelain"}, QualityStandard: 1,
			Items: []model.SourcingItem{{ProductName: "杯子", Spec: "350ml", Qty: 100}},
		},
		Bids: []model.Bid{{
			ID: "b1", SourcingID: "s1", SupplierID: "u2", QuoteAmount: "10.00", QuoteLeadDays: 15, CreatedAt: testTimes,
		}},
	}
}

func strP(v string) *string { return &v }

// TestRouter_RoleMatrix — §9.4 逐行角色矩阵：允许角色 200 且触达 service；拒绝角色 403；无 token 401。
func TestRouter_RoleMatrix(t *testing.T) {
	fs := &fakeSourcing{
		page:   &model.SourcingPage{Items: []model.SourcingListItem{}, Total: 0, Page: 1, PageSize: 20},
		detail: sampleDetail(),
		bid:    &model.Bid{ID: "b1", SourcingID: "s1", SupplierID: "u1", QuoteAmount: "10.00", QuoteLeadDays: 15, CreatedAt: testTimes},
	}
	fsp := &fakeSupplier{
		bids:   &model.MyBidsPage{Items: []model.SupplierBid{}, Total: 0, Page: 1, PageSize: 20},
		roster: &model.SupplierPage{Items: []model.Supplier{}, Total: 0, Page: 1, PageSize: 20},
		stats:  &model.SupplierStatsPage{Items: []model.SupplierBidStats{}},
	}
	fo := &fakeOps{page: &model.DeadLetterPage{Items: []model.DeadLetterItem{}, Total: 0, Page: 1, PageSize: 20}, replay: &model.ReplayResult{Replayed: true, ID: "d1", Source: "publish"}}
	r := newRouter(t, fs, fsp, fo)

	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		allowed []string
		denied  []string
		call    string
	}{
		{name: "列表", method: "GET", path: "/api/v1/sourcing", allowed: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleSales, jwtx.RoleSupplier}, denied: []string{jwtx.RoleCustomer, jwtx.RoleInspector}, call: "list"},
		{name: "详情", method: "GET", path: "/api/v1/sourcing/s1", allowed: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin, jwtx.RoleSales, jwtx.RoleSupplier}, denied: []string{jwtx.RoleCustomer, jwtx.RoleInspector}, call: "detail"},
		{name: "报价", method: "POST", path: "/api/v1/sourcing/s1/bids", body: `{"quote_amount":"10.00","quote_lead_days":15}`, allowed: []string{jwtx.RoleSupplier}, denied: []string{jwtx.RoleCustomer, jwtx.RoleSales, jwtx.RoleAdmin, jwtx.RoleInspector}, call: "bid"},
		{name: "我的报价", method: "GET", path: "/api/v1/sourcing/bids", allowed: []string{jwtx.RoleSupplier}, denied: []string{jwtx.RoleCustomer, jwtx.RoleSales, jwtx.RoleAdmin}, call: "mybids"},
		{name: "选定", method: "POST", path: "/api/v1/sourcing/s1/select", body: `{"supplier_id":"00000000-0000-0000-0000-000000000001","selection_source":"top3"}`, allowed: []string{jwtx.RoleSeniorAdmin}, denied: []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleCustomer, jwtx.RoleSupplier}, call: "select"},
		{name: "名录", method: "GET", path: "/api/v1/sourcing/suppliers", allowed: []string{jwtx.RoleSeniorAdmin}, denied: []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleCustomer, jwtx.RoleSupplier}, call: "roster"},
		{name: "竞标统计", method: "GET", path: "/api/v1/sourcing/suppliers/stats", allowed: []string{jwtx.RoleAdmin, jwtx.RoleSeniorAdmin}, denied: []string{jwtx.RoleSales, jwtx.RoleCustomer, jwtx.RoleSupplier}, call: "stats"},
		{name: "死信列表", method: "GET", path: "/api/v1/admin/ops/sourcing-svc/dead-letters", allowed: []string{jwtx.RoleSeniorAdmin}, denied: []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleCustomer}, call: "deadlist"},
		{name: "死信重放", method: "POST", path: "/api/v1/admin/ops/sourcing-svc/dead-letters/d1/replay", body: `{}`, allowed: []string{jwtx.RoleSeniorAdmin}, denied: []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleCustomer}, call: "replay"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, role := range tc.allowed {
				before := len(fs.calls) + len(fsp.calls) + len(fo.calls)
				w := doRequest(t, r, tc.method, tc.path, tc.body, tok(t, role))
				require.Equal(t, http.StatusOK, w.Code, "角色 %s 应放行: %s", role, w.Body.String())
				after := len(fs.calls) + len(fsp.calls) + len(fo.calls)
				require.Equal(t, before+1, after, "角色 %s 放行但未触达 service", role)
			}
			for _, role := range tc.denied {
				before := len(fs.calls) + len(fsp.calls) + len(fo.calls)
				w := doRequest(t, r, tc.method, tc.path, tc.body, tok(t, role))
				require.Equal(t, http.StatusForbidden, w.Code, "角色 %s 应 403", role)
				after := len(fs.calls) + len(fsp.calls) + len(fo.calls)
				require.Equal(t, before, after, "角色 %s 被拒绝时不得触达 service", role)
			}
			before := len(fs.calls) + len(fsp.calls) + len(fo.calls)
			w := doRequest(t, r, tc.method, tc.path, tc.body, "")
			require.Equal(t, http.StatusUnauthorized, w.Code, "无 token 应 401")
			after := len(fs.calls) + len(fsp.calls) + len(fo.calls)
			require.Equal(t, before, after, "无 token 不得触达 service")
		})
	}
}

// TestList_FieldWhitelists — SUP 白名单 8 字段、内部 15 字段（§9.4 响应字段集）。
func TestList_FieldWhitelists(t *testing.T) {
	item := model.SourcingListItem{
		SourcingRequest: model.SourcingRequest{
			ID: "s1", OrderID: "o1", Status: model.StatusOpen, Deadline: testTimes,
			SalesID: strP("sales-1"), Categories: []string{"porcelain"}, QualityStandard: 1,
			CreatedAt: testTimes, UpdatedAt: testTimes,
		},
		BidSubmitted: true,
	}
	fs := &fakeSourcing{page: &model.SourcingPage{Items: []model.SourcingListItem{item}, Total: 1, Page: 1, PageSize: 20}}
	r := newRouter(t, fs, &fakeSupplier{}, &fakeOps{})

	t.Run("SUP 白名单恰 8 字段", func(t *testing.T) {
		w := doRequest(t, r, "GET", "/api/v1/sourcing", "", tok(t, jwtx.RoleSupplier))
		require.Equal(t, http.StatusOK, w.Code)
		var env struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
		require.Len(t, env.Items, 1)
		want := []string{"id", "status", "deadline", "categories", "quality_standard", "bid_submitted", "selected_at", "supplier_id"}
		require.ElementsMatch(t, want, mapKeys(env.Items[0]), "SUP 视角不得泄漏内部列")
		require.Equal(t, true, env.Items[0]["bid_submitted"])
	})

	t.Run("内部视角 = 15 字段（无 items/top3）", func(t *testing.T) {
		w := doRequest(t, r, "GET", "/api/v1/sourcing", "", tok(t, jwtx.RoleAdmin))
		require.Equal(t, http.StatusOK, w.Code)
		var env struct {
			Items []map[string]any `json:"items"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &env))
		want := []string{"id", "order_id", "status", "deadline", "quote_deadline_notified_at", "sales_id", "categories", "quality_standard", "supplier_id", "selection_source", "quote_count", "selected_at", "cancelled_at", "created_at", "updated_at"}
		require.ElementsMatch(t, want, mapKeys(env.Items[0]))
	})
}

// TestDetail_Views — SUP 详情裁剪（无 bids/top3、bid 对象或 null）；内部详情含 items/bids/top3。
func TestDetail_Views(t *testing.T) {
	fs := &fakeSourcing{detail: sampleDetail()}
	r := newRouter(t, fs, &fakeSupplier{}, &fakeOps{})

	t.Run("SUP 无报价 → bid=null 且无他人报价", func(t *testing.T) {
		w := doRequest(t, r, "GET", "/api/v1/sourcing/s1", "", tok(t, jwtx.RoleSupplier))
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Contains(t, body, "bid")
		require.Nil(t, body["bid"])
		require.NotContains(t, body, "bids", "SUP 详情不得携带他人报价")
		require.NotContains(t, body, "top3")
		require.NotContains(t, body, "order_id")
	})

	t.Run("内部详情含 items/bids/top3 且金额为字符串", func(t *testing.T) {
		w := doRequest(t, r, "GET", "/api/v1/sourcing/s1", "", tok(t, jwtx.RoleSales))
		require.Equal(t, http.StatusOK, w.Code)
		var body struct {
			Items []model.SourcingItem `json:"items"`
			Bids  []struct {
				ID            string `json:"id"`
				SupplierID    string `json:"supplier_id"`
				QuoteAmount   string `json:"quote_amount"`
				QuoteLeadDays int    `json:"quote_lead_days"`
			} `json:"bids"`
			Top3 []model.RankedBid `json:"top3"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Len(t, body.Items, 1)
		require.Len(t, body.Bids, 1)
		require.Equal(t, "b1", body.Bids[0].ID)
		require.Equal(t, "u2", body.Bids[0].SupplierID)
		require.Equal(t, "10.00", body.Bids[0].QuoteAmount, "金额保持十进制字符串")
	})
}

func TestSelectSupplier_NotFoundEnvelope(t *testing.T) {
	fs := &fakeSourcing{err: errors.Join(apperr.ErrNotFound)}
	r := newRouter(t, fs, &fakeSupplier{}, &fakeOps{})
	w := doRequest(t, r, "POST", "/api/v1/sourcing/missing/select",
		`{"supplier_id":"00000000-0000-0000-0000-000000000001","selection_source":"top3"}`, tok(t, jwtx.RoleSeniorAdmin))
	require.Equal(t, http.StatusNotFound, w.Code)
	var body apperr.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, 40400, body.Code)
}

// TestSubmitBid_Errors — 400 非法 body；403/409 由 service 映射；200 五字段。
func TestSubmitBid_Errors(t *testing.T) {
	t.Run("非法 body → 400 envelope", func(t *testing.T) {
		fs := &fakeSourcing{}
		r := newRouter(t, fs, &fakeSupplier{}, &fakeOps{})
		w := doRequest(t, r, "POST", "/api/v1/sourcing/s1/bids", `{"quote_amount":12.5}`, tok(t, jwtx.RoleSupplier))
		require.Equal(t, http.StatusBadRequest, w.Code)
		var e apperr.ErrorResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e))
		require.Equal(t, 40001, e.Code, "统一 envelope 经 NewErrorResponse")
	})

	t.Run("service 403 / 409 原码透传", func(t *testing.T) {
		fs := &fakeSourcing{err: apperr.ErrForbidden.WithMessage("not invited")}
		r := newRouter(t, fs, &fakeSupplier{}, &fakeOps{})
		w := doRequest(t, r, "POST", "/api/v1/sourcing/s1/bids", `{"quote_amount":"10.00","quote_lead_days":15}`, tok(t, jwtx.RoleSupplier))
		require.Equal(t, http.StatusForbidden, w.Code)
		require.JSONEq(t, `{"code":40300,"message":"not invited","trace_id":""}`, w.Body.String())

		fs.err = apperr.ErrFailedPrecondition.WithMessage("deadline passed")
		w = doRequest(t, r, "POST", "/api/v1/sourcing/s1/bids", `{"quote_amount":"10.00","quote_lead_days":15}`, tok(t, jwtx.RoleSupplier))
		require.Equal(t, http.StatusConflict, w.Code)
	})
}

// TestSupplierStats_NoPagination — stats 全量不分页；非法时间 400。
func TestSupplierStats_NoPagination(t *testing.T) {
	fsp := &fakeSupplier{stats: &model.SupplierStatsPage{Items: []model.SupplierBidStats{{SupplierID: "u1", SupplierName: "甲厂", TotalBids: 2, Wins: 1, WinRate: 0.5}}}}
	r := newRouter(t, &fakeSourcing{}, fsp, &fakeOps{})

	w := doRequest(t, r, "GET", "/api/v1/sourcing/suppliers/stats", "", tok(t, jwtx.RoleAdmin))
	require.Equal(t, http.StatusOK, w.Code)
	var body statsEnvelope
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Items, 1)
	require.NotContains(t, w.Body.String(), `"total"`, "全量不分页：无分页包络字段")

	w = doRequest(t, r, "GET", "/api/v1/sourcing/suppliers/stats?time_from=not-a-time", "", tok(t, jwtx.RoleAdmin))
	require.Equal(t, http.StatusBadRequest, w.Code)

	w = doRequest(t, r, "GET", "/api/v1/sourcing/suppliers/stats?time_from=2026-11-01T00:00:00%2B08:00", "", tok(t, jwtx.RoleAdmin))
	require.Equal(t, http.StatusBadRequest, w.Code, "非 UTC 偏移时间必须拒绝")

	w = doRequest(t, r, "GET", "/api/v1/sourcing/suppliers/stats?time_from=2026-11-01T00:00:00Z", "", tok(t, jwtx.RoleAdmin))
	require.Equal(t, http.StatusOK, w.Code, "UTC 时间必须接受")
}

// TestDeadLetters — service 白名单 400；列表与重放契约（OR20 ④）；
// moved_at 发布侧 = 时刻字符串、消费侧 = 空串（不得 null / 省略）。
func TestDeadLetters(t *testing.T) {
	moved := time.Date(2026, 11, 16, 1, 2, 3, 0, time.UTC)
	fo := &fakeOps{
		page: &model.DeadLetterPage{Items: []model.DeadLetterItem{
			{ID: "d1", Source: "publish", EventID: "evt-1", EventType: "SourcingPublished", Topic: "sourcing-events", Replayable: true, MovedAt: &moved},
			{ID: "d2", Source: "consume", EventID: "evt-2", EventType: "order.confirmed", Topic: "order-events", ConsumerGroup: "sourcing-svc-order", Replayable: true},
		}, Total: 2, Page: 1, PageSize: 20},
		replay: &model.ReplayResult{Replayed: true, ID: "d1", Source: "publish"},
	}
	r := newRouter(t, &fakeSourcing{}, &fakeSupplier{}, fo)

	w := doRequest(t, r, "GET", "/api/v1/admin/ops/order-svc/dead-letters", "", tok(t, jwtx.RoleSeniorAdmin))
	require.Equal(t, http.StatusBadRequest, w.Code, "service 只允许 sourcing-svc")

	w = doRequest(t, r, "POST", "/api/v1/admin/ops/order-svc/dead-letters/d1/replay", `{}`, tok(t, jwtx.RoleSeniorAdmin))
	require.Equal(t, http.StatusBadRequest, w.Code)

	w = doRequest(t, r, "GET", "/api/v1/admin/ops/sourcing-svc/dead-letters", "", tok(t, jwtx.RoleSeniorAdmin))
	require.Equal(t, http.StatusOK, w.Code)
	var dlEnv struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &dlEnv))
	require.Len(t, dlEnv.Items, 2)
	require.Equal(t, moved.Format(time.RFC3339Nano), dlEnv.Items[0]["moved_at"], "发布侧 moved_at = 移入时刻")
	require.Equal(t, "", dlEnv.Items[1]["moved_at"], "消费侧 moved_at 必须空串（OR20 ④，不得 null）")

	w = doRequest(t, r, "POST", "/api/v1/admin/ops/sourcing-svc/dead-letters/d1/replay", `{}`, tok(t, jwtx.RoleSeniorAdmin))
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `{"replayed":true,"id":"d1","source":"publish"}`, w.Body.String())
}

// TestGRPCDispatcher — h2c 分流：HTTP/2 + application/grpc → gRPC server；其余 → Gin。
func TestGRPCDispatcher(t *testing.T) {
	r := newRouter(t, &fakeSourcing{}, &fakeSupplier{}, &fakeOps{})
	grpcHit := false
	grpcHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		grpcHit = true
		w.WriteHeader(http.StatusOK)
	})
	srv := NewServer(r, grpcHandler)

	w := doRequest(t, srv, "POST", "/ceramic_trade.sourcing.v1.SourcingService/GetSourcingStats", "", "")
	require.Equal(t, http.StatusNotFound, w.Code, "非 gRPC 请求走 Gin（未知路径由 engine 兜底 404 = 未达 gRPC）")

	req := httptest.NewRequest("POST", "/ceramic_trade.sourcing.v1.SourcingService/GetSourcingStats", nil)
	req.ProtoMajor = 2
	req.Header.Set("Content-Type", "application/grpc")
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, req)
	require.True(t, grpcHit, "HTTP/2 + application/grpc 必须分流到 gRPC server")
	require.Equal(t, http.StatusOK, w2.Code)
}

// TestProbes — /health 恒 200、/ready 仅 MySQL checker（sqlmock Ping 成功 → 200）、
// /metrics 同端口可见（GC1 / GC52 抓取目标）。
func TestProbes(t *testing.T) {
	r := newRouter(t, &fakeSourcing{}, &fakeSupplier{}, &fakeOps{})

	w := doRequest(t, r, "GET", "/health", "", "")
	require.Equal(t, http.StatusOK, w.Code)

	w = doRequest(t, r, "GET", "/ready", "", "")
	require.Equal(t, http.StatusOK, w.Code)

	w = doRequest(t, r, "GET", "/metrics", "", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "http_request_duration_seconds", "/metrics 必须可见")
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
