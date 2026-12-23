package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 阶段 7 审查修复的单测：审计等待的本轮定位键与 L17 四字段校验（P-06）、Kit.Eventually 超时附
// 最后一次请求的 trace ID（P-16）、WS 握手状态 helper 不外泄 token（P-19）。均不访问共享环境。

// TestCheckAuditLocator 只靠 service/action/result 的过滤被拒绝（可被历史轮次满足）；含本轮定位键才放行。
func TestCheckAuditLocator(t *testing.T) {
	for _, tc := range []struct {
		name string
		must map[string]string
		ok   bool
	}{
		{"only service/action/result", map[string]string{"service": "user-svc", "action": "register", "result": "pop_invalid"}, false},
		{"resource placeholder dash", map[string]string{"action": "readonly_reject", "resource": "-"}, false},
		{"trace_id", map[string]string{"trace_id": "0af7651916cd43dd8448eb211c80319c", "action": "register"}, true},
		{"resource", map[string]string{"resource": "cert:c1", "action": "revoke_cert"}, true},
		{"user_id", map[string]string{"user_id": "u1", "action": "readonly_reject"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkAuditLocator(tc.must)
			if tc.ok && err != nil {
				t.Fatalf("含本轮定位键应放行: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatalf("缺本轮定位键应拒绝: %v", tc.must)
			}
		})
	}
}

// TestCheckAuditL17 四字段齐备（含 `-` 占位）放行；缺键、空值、非字符串拒绝。
func TestCheckAuditL17(t *testing.T) {
	if err := CheckAuditL17([]map[string]any{
		{"user_id": "-", "action": "readonly_reject", "resource": "-", "result": "moq_not_met"},
		{"audit_id": "a", "user_id": "u1", "action": "revoke_cert", "resource": "cert:c", "result": "revoked", "operator_id": "op"},
	}); err != nil {
		t.Fatalf("四字段齐备应通过: %v", err)
	}
	for name, docs := range map[string][]map[string]any{
		"missing result": {{"user_id": "u1", "action": "a", "resource": "r"}},
		"empty result":   {{"user_id": "u1", "action": "a", "resource": "r", "result": ""}},
		"non-string":     {{"user_id": "u1", "action": "a", "resource": "r", "result": 7}},
		"missing user":   {{"action": "a", "resource": "r", "result": "x"}},
	} {
		if err := CheckAuditL17(docs); err == nil {
			t.Errorf("%s: 应拒绝", name)
		}
	}
}

// TestWaitAuditLog_RejectsVacuousWaits min<1（恒真）与缺本轮定位键的等待在发请求前即拒绝，不触达 ES。
func TestWaitAuditLog_RejectsVacuousWaits(t *testing.T) {
	k := &Kit{} // 无 evidence / state：若走到轮询会 panic，故必须在入口返回
	if _, err := k.WaitAuditLog(context.Background(), "x", "b", map[string]string{"resource": "cert:c"}, time.Time{}, 0, time.Second); err == nil || !strings.Contains(err.Error(), "min") {
		t.Errorf("min=0 应被拒绝，得 %v", err)
	}
	if _, err := k.WaitAuditLog(context.Background(), "x", "b", map[string]string{"service": "order-svc", "action": "readonly_reject", "result": "moq_not_met"}, time.Time{}, 1, time.Second); err == nil || !strings.Contains(err.Error(), "定位键") {
		t.Errorf("缺本轮定位键应被拒绝，得 %v", err)
	}
}

// TestKitEventually_TimeoutCarriesLastRequestTrace 超时错误与 last_poll 现场都带最后一次请求的
// method/path/status/trace_id（判据 3）；LastRequest 不暴露响应体与头。
func TestKitEventually_TimeoutCarriesLastRequestTrace(t *testing.T) {
	dir := t.TempDir()
	ev, err := NewEvidenceWriter(dir, "t")
	if err != nil {
		t.Fatalf("NewEvidenceWriter: %v", err)
	}
	st, err := NewStateWriter(dir, "t")
	if err != nil {
		t.Fatalf("NewStateWriter: %v", err)
	}
	t.Cleanup(func() { _ = ev.Close(); _ = st.Close() })
	k := &Kit{T: t, evidence: ev, state: st}

	if _, ok := ev.LastRequest(); ok {
		t.Fatalf("尚无请求时 LastRequest 应 ok=false")
	}
	const trace = "0af7651916cd43dd8448eb211c80319c"
	if err := ev.Record(RequestEvidence{
		Method: "POST", Path: "/api/v1/orders", BusinessID: "o1", Status: 409, TraceID: trace,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    `{"code":40900,"message":"x","trace_id":"t"}`,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	err = k.Eventually(context.Background(), "寻源单生成", "o1", 10*time.Millisecond, func() (bool, string, error) {
		return false, "not found", nil
	})
	if err == nil {
		t.Fatalf("probe 恒 false 应超时")
	}
	for _, want := range []string{"寻源单生成", "business_id=o1", "最后一次请求 POST /api/v1/orders status=409", "trace_id=" + trace, "最后快照 not found"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("超时错误缺 %q: %v", want, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "t.state.jsonl"))
	if err != nil {
		t.Fatalf("读状态证据: %v", err)
	}
	if !strings.Contains(string(data), `"trace_id":"`+trace+`"`) {
		t.Errorf("last_poll 现场应带 trace_id: %s", data)
	}
	lr, ok := ev.LastRequest()
	if !ok || lr.TraceID != trace || lr.Method != "POST" || lr.Status != 409 {
		t.Errorf("LastRequest 定位字段不符: %+v", lr)
	}
	if lr.Body != "" || lr.Headers != nil {
		t.Errorf("LastRequest 不应带响应体与头: body=%q headers=%v", lr.Body, lr.Headers)
	}
}

// TestWSHandshakeStatus 握手状态 helper：成功 101 并关闭连接、非升级响应返回其状态码、拨号失败不回显 token。
func TestWSHandshakeStatus(t *testing.T) {
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/chat", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("token") {
		case "":
			http.Error(w, "authorization token required", http.StatusUnauthorized)
		case "good":
			c, err := up.Upgrade(w, r, nil)
			if err == nil {
				_ = c.Close()
			}
		default:
			http.Error(w, "forbidden", http.StatusForbidden)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/chat"
	ctx := context.Background()

	if st, err := WSHandshakeStatus(ctx, wsURL, "good"); err != nil || st != http.StatusSwitchingProtocols {
		t.Errorf("合法 token 握手应 101: status=%d err=%v", st, err)
	}
	if st, err := WSHandshakeStatus(ctx, wsURL, "bad"); err != nil || st != http.StatusForbidden {
		t.Errorf("被拒握手应返回 403: status=%d err=%v", st, err)
	}
	if _, err := WSHandshakeStatus(ctx, wsURL, ""); err == nil {
		t.Errorf("缺 token 应报错")
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	addr := closed.URL
	closed.Close()
	_, err := WSHandshakeStatus(ctx, "ws"+strings.TrimPrefix(addr, "http")+"/ws/chat", "CANARY-WS-HANDSHAKE-TOKEN")
	if err == nil {
		t.Fatalf("已关闭端口拨号应失败")
	}
	if strings.Contains(err.Error(), "CANARY-WS-HANDSHAKE-TOKEN") {
		t.Errorf("拨号失败错误回显了 token: %v", err)
	}
}
