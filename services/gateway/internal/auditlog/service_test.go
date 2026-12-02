package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/middleware"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// esCall 记录一次 ES 请求的索引、body 与 deadline。
type esCall struct {
	index    string
	body     []byte
	deadline bool
}

type fakeSearch struct {
	mu     sync.Mutex
	calls  []esCall
	status int
	body   string
	err    error
}

func (f *fakeSearch) Search(ctx context.Context, index string, body []byte) (*http.Response, error) {
	_, ok := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, esCall{index: index, body: append([]byte(nil), body...), deadline: ok})
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{
		StatusCode: f.status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(f.body)),
	}, nil
}

func (f *fakeSearch) recorded() []esCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]esCall(nil), f.calls...)
}

const esHitsBody = `{"hits":{"total":{"value":2},"hits":[
 {"_source":{"ts":1767225600123,"service":"order-svc","user_id":"u1","action":"create_order","resource":"order:1","result":"success","trace_id":"tr1","audit_id":"a1","extra":"leak"}},
 {"_source":{"ts":1767225600456,"service":"user-svc","user_id":"u2","action":"login","resource":"-","result":"success","trace_id":"tr2","audit_id":"a2"}}
]}}`

func TestService_QuerySuccess(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	svc := NewService(es)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	page, appErr := svc.Query(ctx, Query{Service: "order-svc", Action: "create_order", Page: 1, PageSize: 20})
	require.Nil(t, appErr)
	assert.Equal(t, int64(2), page.Total)
	assert.Equal(t, 1, page.Page)
	assert.Equal(t, 20, page.PageSize)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "2026-01-01T00:00:00.123Z", page.Items[0].Timestamp)
	assert.Equal(t, "order-svc", page.Items[0].Service)
	assert.Equal(t, "tr1", page.Items[0].TraceID)

	// AD67 七字段白名单：不含 audit_id，也不反射透传 _source 额外字段。
	raw, err := json.Marshal(page)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "audit_id")
	assert.NotContains(t, string(raw), "leak")
	assert.NotContains(t, string(raw), "extra")
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &envelope))
	assert.Len(t, envelope, 4)
	for _, k := range []string{"total", "page", "page_size", "items"} {
		assert.Contains(t, envelope, k)
	}
	var items []map[string]any
	require.NoError(t, json.Unmarshal(envelope["items"], &items))
	require.Len(t, items, 2)
	assert.Len(t, items[0], 7, "AD67 恰七字段")

	entries := obs.FilterField(zap.String("action", "audit_query")).All()
	require.Len(t, entries, 1)
	assert.Equal(t, "success", auditString(entries[0], "result"))
	assert.Equal(t, "-", auditString(entries[0], "resource"))
	assert.Equal(t, zapcore.InfoLevel, entries[0].Level)
}

func TestService_QueryBodyConstruction(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: `{"hits":{"total":{"value":0},"hits":[]}}`}
	svc := NewService(es)
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, appErr := svc.Query(ctx, Query{
		TimeFrom: &from, TimeTo: &to,
		Service: "order-svc", Action: "create_order", UserID: "u1", Resource: "order:1", Result: "success",
		Page: 3, PageSize: 20,
	})
	require.Nil(t, appErr)
	calls := es.recorded()
	require.Len(t, calls, 1)
	assert.Equal(t, "logs-audit-*", calls[0].index, "只读 logs-audit-*")
	assert.True(t, calls[0].deadline)

	var body map[string]any
	require.NoError(t, json.Unmarshal(calls[0].body, &body))
	assert.Equal(t, float64(40), body["from"], "from=(page-1)*pageSize")
	assert.Equal(t, float64(20), body["size"])

	sortSpec, ok := body["sort"].([]any)
	require.True(t, ok)
	require.Len(t, sortSpec, 5, "固定五项排序")
	wantOrder := []struct{ field, order string }{
		{"ts", "desc"}, {"trace_id", "asc"}, {"action", "asc"}, {"resource", "asc"}, {"audit_id", "asc"},
	}
	for i, want := range wantOrder {
		entry, ok := sortSpec[i].(map[string]any)
		require.True(t, ok, "sort[%d] 形态", i)
		spec, ok := entry[want.field].(map[string]any)
		require.True(t, ok, "sort[%d] 必须是 %s", i, want.field)
		assert.Equal(t, want.order, spec["order"])
	}

	// bool filter + term 精确匹配 + range epoch ms；不得出现 match / prefix / query_string。
	assert.NotContains(t, string(calls[0].body), `"match"`)
	assert.NotContains(t, string(calls[0].body), `"prefix"`)
	assert.NotContains(t, string(calls[0].body), `query_string`)
	query := body["query"].(map[string]any)
	boolQ := query["bool"].(map[string]any)
	filters := boolQ["filter"].([]any)
	terms := map[string]string{}
	var rangeSpec map[string]any
	for _, f := range filters {
		fm := f.(map[string]any)
		if tm, ok := fm["term"].(map[string]any); ok {
			for k, v := range tm {
				terms[k] = v.(string)
			}
		}
		if rm, ok := fm["range"].(map[string]any); ok {
			rangeSpec = rm
		}
	}
	assert.Equal(t, map[string]string{
		"service": "order-svc", "action": "create_order", "user_id": "u1",
		"resource": "order:1", "result": "success",
	}, terms)
	require.NotNil(t, rangeSpec)
	tsRange := rangeSpec["ts"].(map[string]any)
	assert.Equal(t, float64(from.UnixMilli()), tsRange["gte"])
	assert.Equal(t, float64(to.UnixMilli()), tsRange["lte"])
}

func TestService_QueryFailuresAre503(t *testing.T) {
	tests := []struct {
		name string
		es   *fakeSearch
	}{
		{name: "连接失败", es: &fakeSearch{err: errors.New("dial tcp: connection refused")}},
		{name: "预算到期", es: &fakeSearch{err: apperr.ErrStatusGatewayTimeout}},
		{name: "ES 非 2xx", es: &fakeSearch{status: http.StatusServiceUnavailable, body: `{"error":"unavailable"}`}},
		{name: "ES 403", es: &fakeSearch{status: http.StatusForbidden, body: `{"error":"forbidden"}`}},
		{name: "坏 JSON", es: &fakeSearch{status: http.StatusOK, body: `{not-json`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			svc := NewService(tt.es)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			page, appErr := svc.Query(ctx, Query{Page: 1, PageSize: 20})
			require.NotNil(t, appErr)
			assert.Equal(t, 50300, appErr.Code)
			assert.Equal(t, 503, appErr.HTTPStatus)
			assert.Empty(t, page.Items)
			assert.NotEmpty(t, obs.FilterLevelExact(zapcore.WarnLevel).All(), "失败必须 WARN")
			entries := obs.FilterField(zap.String("action", "audit_query")).All()
			require.Len(t, entries, 1)
			assert.Equal(t, "failed", auditString(entries[0], "result"))
			assert.Equal(t, zapcore.WarnLevel, entries[0].Level)
			assert.Empty(t, obs.FilterField(zap.String("result", "success")).All(), "失败路径不得误写成功审计")
		})
	}
}

func TestService_MissingFieldsZeroValue(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: `{"hits":{"hits":[{"_source":{"action":"login"}}]}}`}
	svc := NewService(es)
	page, appErr := svc.Query(context.Background(), Query{Page: 1, PageSize: 20})
	require.Nil(t, appErr)
	assert.Equal(t, int64(0), page.Total)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "login", page.Items[0].Action)
	assert.Empty(t, page.Items[0].Timestamp)
	assert.Empty(t, page.Items[0].TraceID)
}

func TestNewESSearchClient_RequestShape(t *testing.T) {
	var gotPath, gotAuth, gotMethod, gotCT string
	var gotBody []byte
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotMethod, gotCT = r.URL.Path, r.Header.Get("Authorization"), r.Method, r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"hits":{"total":{"value":0},"hits":[]}}`)
	})
	client, err := NewESSearchClient(srv.URL, "es-secret-key")
	require.NoError(t, err)
	resp, err := client.Search(context.Background(), "logs-audit-*", []byte(`{"size":1}`))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "/logs-audit-*/_search", gotPath)
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Equal(t, "ApiKey es-secret-key", gotAuth)
	assert.Equal(t, "application/json", gotCT)
	assert.Equal(t, `{"size":1}`, string(gotBody))
}

func TestNewESSearchClient_InvalidURL(t *testing.T) {
	for _, u := range []string{"", "ftp://localhost:9200", "localhost:9200", "http://localhost:9200/base"} {
		_, err := NewESSearchClient(u, "k")
		assert.Error(t, err, "非法 ES_URL %q", u)
	}
}

func TestHandler_NonSeniorAdminNeverTouchesES(t *testing.T) {
	for _, role := range []string{jwtx.RoleAdmin, jwtx.RoleSales, jwtx.RoleInspector, jwtx.RoleCustomer, jwtx.RoleSupplier, ""} {
		t.Run("role_"+role, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
			h := NewHandler(NewService(es), 5*time.Second)
			c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs")
			c.Set(middleware.CtxKeyUserID, "u1")
			c.Set(middleware.CtxKeyRole, role)

			h.Query(c, PageModeJSON)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, w.Body.String(), `"code":40300`)
			assert.Empty(t, es.recorded(), "非 SA 不得触 ES")
			assert.Empty(t, obs.FilterField(zap.String("action", "audit_query")).All())
			entries := obs.FilterField(zap.String("action", "auth_failed")).All()
			require.Len(t, entries, 1)
			assert.Equal(t, "rejected", auditString(entries[0], "result"))
			assert.Equal(t, "403", auditString(entries[0], "http_status"))
		})
	}
}

func TestHandler_SeniorAdminJSON(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20")
	c.Set(middleware.CtxKeyUserID, "u1")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)

	h.Query(c, PageModeJSON)
	require.Equal(t, http.StatusOK, w.Code)
	var page Page
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &page))
	assert.Equal(t, int64(2), page.Total)
	assert.Len(t, es.recorded(), 1)
	assert.True(t, es.recorded()[0].deadline, "Handler 必须以 UPSTREAM_TIMEOUT 派生 deadline")
	assert.Len(t, obs.FilterField(zap.String("action", "audit_query")).All(), 1)
}

func TestHandler_HTMLModesHandOffLocally(t *testing.T) {
	for _, mode := range []PageMode{PageModeFull, PageModePartial} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
		testutil.ObserverLogger(t)
		es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
		h := NewHandler(NewService(es), 5*time.Second)
		gin.SetMode(gin.TestMode)
		r := gin.New()
		var handedOff, gotPage bool
		var total int64
		r.GET("/api/v1/admin/audit-logs",
			func(c *gin.Context) { c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin); c.Next() },
			func(c *gin.Context) { h.Query(c, mode) },
			func(c *gin.Context) {
				handedOff = true
				page, ok := CtxPage(c)
				gotPage = ok
				total = page.Total
				c.Status(http.StatusOK)
			})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs", nil))
		assert.True(t, handedOff, "HTML 模式必须交本地渲染器")
		assert.True(t, gotPage, "Page 必须经上下文交出")
		assert.Equal(t, int64(2), total)
		assert.Empty(t, w.Body.String(), "Handler 自身不写 HTML")
		})
	}
}

func TestHandler_InvalidQueryIs400BeforeES(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs?page_size=101")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)
	h.Query(c, PageModeJSON)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40001`)
	assert.Empty(t, es.recorded())
}

func TestHandler_ESFailureIs503Envelope(t *testing.T) {
	testutil.ObserverLogger(t)
	es := &fakeSearch{err: errors.New("es down")}
	h := NewHandler(NewService(es), 5*time.Second)
	c, w := testutil.QueryContext(t, http.MethodGet, "/api/v1/admin/audit-logs")
	c.Set(middleware.CtxKeyRole, jwtx.RoleSeniorAdmin)
	h.Query(c, PageModeJSON)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"code":50300,"message":"service unavailable","trace_id":""}`, w.Body.String())
}

// newTestServer 起一个 httptest 上游并注册 cleanup。
func newTestServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// auditString 取审计字段值的字符串形态（http_status 为 int，统一转字符串）。
func auditString(e observer.LoggedEntry, key string) string {
	switch v := e.ContextMap()[key].(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}