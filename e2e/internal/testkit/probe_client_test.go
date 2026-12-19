package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKitProbeClient_RecordsEvidenceAndTargetsGivenBase 观测连通性探针（阶段 6 第 7 条）须经
// 独立 base URL 发真实请求，并把请求记入本测试的证据文件——与 gateway client 同一脱敏通道，
// 不得因「可选」而不留痕。
func TestKitProbeClient_RecordsEvidenceAndTargetsGivenBase(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	ev, err := NewEvidenceWriter(dir, "probe")
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{T: t, evidence: ev}
	client, err := kit.ProbeClient(srv.URL)
	if err != nil {
		t.Fatalf("ProbeClient: %v", err)
	}
	resp, err := client.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/query"})
	if err != nil {
		t.Fatalf("探针请求: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.Status)
	}
	if gotPath != "/api/v1/query" {
		t.Errorf("请求落在 %q, want /api/v1/query（探针须用给定 base，不是 gateway base）", gotPath)
	}
	if err := ev.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "probe.requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"/api/v1/query"`) {
		t.Errorf("证据未记录探针请求: %s", data)
	}
}

// TestKitProbeClient_RejectsInvalidBase 非法 base URL 即报错，不静默回落到 gateway。
func TestKitProbeClient_RejectsInvalidBase(t *testing.T) {
	kit := &Kit{T: t}
	if _, err := kit.ProbeClient("://not-a-url"); err == nil {
		t.Fatal("非法 base URL 应报错")
	}
}

// TestKitProbeClient_RejectsNonLoopbackBase 探针入口不得成为绕过启动保护的旁路：
// 非 loopback 主机一律拒绝（总述 §5.4：默认只允许本地，远程复用须单独显式许可）。
func TestKitProbeClient_RejectsNonLoopbackBase(t *testing.T) {
	kit := &Kit{T: t}
	for _, base := range []string{
		"http://192.0.2.10:9200",     // 远程 IP（TEST-NET-1）
		"https://example.com:9090",   // 远程域名
		"ftp://127.0.0.1:9200",       // 非 http(s) 协议
		"http://127.0.0.1:9200/?x=1", // 携带 query
	} {
		if _, err := kit.ProbeClient(base); err == nil {
			t.Errorf("ProbeClient(%q) 应拒绝", base)
		}
	}
}
