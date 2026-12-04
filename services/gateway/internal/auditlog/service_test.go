package auditlog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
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
	assert.Equal(t, "success", testutil.AuditField(entries[0], "result"))
	assert.Equal(t, "-", testutil.AuditField(entries[0], "resource"))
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
			assert.Equal(t, "failed", testutil.AuditField(entries[0], "result"))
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
	assert.Equal(t, "1970-01-01T00:00:00Z", page.Items[0].Timestamp)
	assert.Empty(t, page.Items[0].TraceID)
}

func TestService_QueryRecordsActorUserID(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	es := &fakeSearch{status: http.StatusOK, body: esHitsBody}
	svc := NewService(es)
	ctx := auth.WithActor(context.Background(), "sa-actor-1")
	_, appErr := svc.Query(ctx, Query{Page: 1, PageSize: 20})
	require.Nil(t, appErr)
	entries := obs.FilterField(zap.String("action", "audit_query")).All()
	require.Len(t, entries, 1)
	assert.Equal(t, "sa-actor-1", testutil.AuditField(entries[0], "user_id"))
}
