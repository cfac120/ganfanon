package testkit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestJaegerTraceSpans_ParsesReferences 验证 spanID 与 CHILD_OF 父引用解析（OBS-001 ②
// 父子拓扑断言用）：有 references 取首个 CHILD_OF 的 spanID；无 references 父为空。
func TestJaegerTraceSpans_ParsesReferences(t *testing.T) {
	startMicros := int64(1_700_000_000_000_000)
	resp := map[string]any{
		"data": []any{
			map[string]any{
				"traceID": "tref",
				"spans": []any{
					map[string]any{
						"traceID": "tref", "spanID": "parent1", "operationName": "POST /api/v1/orders",
						"processID": "p1", "startTime": startMicros, "duration": int64(100_000),
						"tags": []any{map[string]any{"key": "span.kind", "value": "server"}},
					},
					map[string]any{
						"traceID": "tref", "spanID": "child1", "operationName": "ceramic_trade.ca.v1.ContractService/SubmitSignature",
						"processID": "p2", "startTime": startMicros + 1_000, "duration": int64(50_000),
						"tags": []any{map[string]any{"key": "span.kind", "value": "server"}},
						"references": []any{
							map[string]any{"refType": "CHILD_OF", "traceID": "tref", "spanID": "parent1"},
						},
					},
				},
				"processes": map[string]any{
					"p1": map[string]any{"serviceName": "order-svc"},
					"p2": map[string]any{"serviceName": "ca-svc"},
				},
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	k := &Kit{Cfg: &Config{BaseURL: "http://127.0.0.1:8080", JaegerURL: srv.URL}}
	spans, err := k.JaegerTraceSpans(context.Background(), "tref")
	if err != nil {
		t.Fatalf("JaegerTraceSpans: %v", err)
	}
	if len(spans) != 2 {
		t.Fatalf("应 2 个 span，得 %d", len(spans))
	}
	byID := map[string]JaegerSpan{}
	for _, sp := range spans {
		byID[sp.SpanID] = sp
	}
	parent, ok := byID["parent1"]
	if !ok {
		t.Fatalf("缺 spanID=parent1 的 span（SpanID 未解析）")
	}
	if parent.ParentSpanID != "" {
		t.Errorf("无 references 的 span 父应为空, got %q", parent.ParentSpanID)
	}
	child, ok := byID["child1"]
	if !ok {
		t.Fatalf("缺 spanID=child1 的 span")
	}
	if child.ParentSpanID != "parent1" {
		t.Errorf("CHILD_OF 父 spanID = %q, want parent1", child.ParentSpanID)
	}
	if child.ServiceName != "ca-svc" || child.Kind != "server" {
		t.Errorf("child service/kind 不符: %+v", child)
	}
	if !child.StartTime.Equal(time.UnixMicro(startMicros + 1_000).UTC()) {
		t.Errorf("child StartTime 不符: %v", child.StartTime)
	}
}

// TestESAppSearch 验证 logs-app-* 检索（OBS-001 ③）：term 过滤 + since 下界 + 解码 _source。
func TestESAppSearch(t *testing.T) {
	var gotBody map[string]any
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":{"hits":[{"_source":{"msg":"request","trace_id":"t1","service":"gateway"}}]}}`))
	}))
	t.Cleanup(srv.Close)
	k := &Kit{Cfg: &Config{BaseURL: "http://127.0.0.1:8080", ESURL: srv.URL}}
	since := time.Unix(1_700_000_000, 0).UTC()
	docs, err := k.ESAppSearch(context.Background(), map[string]string{"trace_id": "t1"}, since, 10)
	if err != nil {
		t.Fatalf("ESAppSearch: %v", err)
	}
	if gotPath != "/logs-app-*/_search" {
		t.Errorf("检索路径 = %q, want /logs-app-*/_search", gotPath)
	}
	if len(docs) != 1 || docs[0]["trace_id"] != "t1" {
		t.Fatalf("命中文档不符: %+v", docs)
	}
	// since 下界进入 range 子句（epoch 毫秒）。
	body, _ := json.Marshal(gotBody)
	if !strings.Contains(string(body), `"gte":1700000000000`) {
		t.Errorf("since 下界未进入查询: %s", body)
	}
}

// TestESCanarySearch 验证 canary 全索引检索（GC46）：query_string 短语转义、两索引合计命中数。
func TestESCanarySearch(t *testing.T) {
	var gotQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		q, _ := body["query"].(map[string]any)
		qs, _ := q["query_string"].(map[string]any)
		query, _ := qs["query"].(string)
		gotQueries = append(gotQueries, r.URL.Path+"|"+query)
		w.Header().Set("Content-Type", "application/json")
		// 第一索引命中 2，第二索引命中 0。
		if r.URL.Path == "/logs-app-*/_search" {
			_, _ = w.Write([]byte(`{"hits":{"total":{"value":2}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":0}}}`))
	}))
	t.Cleanup(srv.Close)
	k := &Kit{Cfg: &Config{BaseURL: "http://127.0.0.1:8080", ESURL: srv.URL}}
	n, err := k.ESCanarySearch(context.Background(), `a+b/c=d`)
	if err != nil {
		t.Fatalf("ESCanarySearch: %v", err)
	}
	if n != 2 {
		t.Errorf("命中数 = %d, want 2（两索引合计）", n)
	}
	if len(gotQueries) != 2 {
		t.Fatalf("应检索两个索引, got %v", gotQueries)
	}
	// 特殊字符须转义（+ / = 是 query_string 语法字符），且为短语形态。
	for _, g := range gotQueries {
		if !strings.Contains(g, `a\+b\/c\=d`) {
			t.Errorf("canary 特殊字符未转义: %s", g)
		}
	}
}
