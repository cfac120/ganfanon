package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// TestKitProbeClient_RecordsEvidenceAndTargetsGivenBase 观测连通性探针（阶段 6 第 7 条）须经
// 独立 base URL 发真实请求，并把请求记入本测试的证据文件——与 gateway client 同一脱敏通道，
// 不得因为是探针而不留痕。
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
	// gateway base 须与探针端口不同：ProbeClient 拒绝指向 gateway（本探针走 httptest 随机端口）。
	kit := &Kit{T: t, evidence: ev, Cfg: &Config{BaseURL: "http://127.0.0.1:1"}}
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

// TestKitProbeClient_RejectsGatewayBase 探针 client 不挂两层限速器，指向 gateway 即绕过纪律 2：
// 与 gateway base 同为本机端口即拒绝——同端口的不同写法（localhost / 127.0.0.1 / 不同 scheme）同样拒绝，
// 且不发任何请求。
func TestKitProbeClient_RejectsGatewayBase(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	kit := &Kit{T: t, Cfg: &Config{BaseURL: srv.URL}}
	for _, base := range []string{
		srv.URL,                        // 与 gateway base 逐字相同
		"http://localhost:" + u.Port(), // 同端口、主机换 localhost 写法
		"https://" + u.Host,            // 同端口、仅 scheme 不同
	} {
		client, err := kit.ProbeClient(base)
		if err == nil {
			t.Errorf("ProbeClient(%q) 指向 gateway 端口应拒绝", base)
		}
		if client != nil {
			t.Errorf("ProbeClient(%q) 拒绝时不得返回 client", base)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("被拒绝的探针仍发出 %d 个请求, want 0", n)
	}
}

// TestKitProbeClient_RequiresGatewayBase 缺配置或 gateway base 不可用，即无从确认探针不指向 gateway，
// 一律拒绝（fail-closed）。
func TestKitProbeClient_RequiresGatewayBase(t *testing.T) {
	for name, kit := range map[string]*Kit{
		"cfg nil":         {},
		"base url empty":  {Cfg: &Config{}},
		"base url remote": {Cfg: &Config{BaseURL: "http://192.0.2.10:8080"}},
	} {
		if client, err := kit.ProbeClient("http://127.0.0.1:9200"); err == nil || client != nil {
			t.Errorf("%s: ProbeClient 应拒绝（err=%v client 是否为空=%v）", name, err, client == nil)
		}
	}
}
