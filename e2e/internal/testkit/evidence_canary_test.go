package testkit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestEvidenceDirCanarySearch 对真实证据目录跑 GC46 canary 值检索（阶段 1 判据的 canary 口径 / 总述 §7）：
// 请求证据（<测试名>.requests.jsonl）与失败现场状态证据（<测试名>.state.jsonl）都不得残留 canary 值。
// 响应头与响应体副本、快照与内嵌 JSON 字符串三条路径各喂一枚 canary。
func TestEvidenceDirCanarySearch(t *testing.T) {
	canaries := []string{
		"CANARY-ACCESS", "CANARY-REFRESH", "CANARY-COOKIE", "CANARY-PASSWORD", "012345", "canary@e2e.invalid",
		"CANARY-TRUNC-AT", "CANARY-TRUNC-PW",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/truncated" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"CANARY-TRUNC-AT","password":"CANARY-TRUNC-PW`))
			return
		}
		w.Header().Set("Set-Cookie", "session=CANARY-COOKIE")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"CANARY-ACCESS","refresh_token":"CANARY-REFRESH",` +
			`"password":"CANARY-PASSWORD","email":"canary@e2e.invalid","code":"012345"}`))
	}))
	t.Cleanup(srv.Close)

	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "canaryrun")
	dir := t.TempDir()
	t.Setenv("E2E_EVIDENCE_DIR", dir)
	t.Setenv("E2E_BASE_URL", srv.URL)
	kit := New(t)

	for _, path := range []string{"/api/v1/users/me", "/api/v1/truncated"} {
		if _, err := kit.HTTP.Do(context.Background(), RequestSpec{Method: http.MethodGet, Path: path}); err != nil {
			t.Fatalf("Do(%s): %v", path, err)
		}
	}
	if err := kit.SaveState(StateCurrent, "login", "ORD-1", map[string]any{
		"access_token": "CANARY-ACCESS",
		"password":     "CANARY-PASSWORD",
		"email":        "canary@e2e.invalid",
	}); err != nil {
		t.Fatalf("SaveState(current): %v", err)
	}
	if err := kit.SaveState(StateLastPoll, "poll", "ORD-1",
		`{"refresh_token":"CANARY-REFRESH","email":"canary@e2e.invalid","code":"012345"}`); err != nil {
		t.Fatalf("SaveState(last_poll): %v", err)
	}

	for _, name := range []string{
		sanitizeName(t.Name()) + ".requests.jsonl",
		sanitizeName(t.Name()) + ".state.jsonl",
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("读证据 %s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("证据 %s 为空（canary 检索无意义）", name)
		}
		for i, canary := range canaries {
			if ContainsCanary(data, canary) {
				t.Errorf("%s 残留第 %d 个 canary", name, i)
			}
		}
	}
}
