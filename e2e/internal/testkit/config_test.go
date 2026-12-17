package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clearE2EEnv 清空所有 E2E_ 前缀环境变量，保证每个用例从已知态出发。
func clearE2EEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "E2E_") {
			t.Setenv(k, "")
			_ = os.Unsetenv(k)
		}
	}
}

func TestLoad_DefaultBaseURLIsLoopback(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.BaseURL != "http://127.0.0.1:8080" {
		t.Errorf("BaseURL = %q, want http://127.0.0.1:8080", cfg.BaseURL)
	}
}

func TestLoad_RepoRootContainsGoWork(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoRoot, "go.work")); err != nil {
		t.Errorf("RepoRoot %q has no go.work: %v", cfg.RepoRoot, err)
	}
}

func TestLoad_EvidenceDirDefaultsUnderRepoRootTmp(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "testrun")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := filepath.Join(cfg.RepoRoot, "tmp", "e2e", "testrun")
	if cfg.EvidenceDir != want {
		t.Errorf("EvidenceDir = %q, want %q", cfg.EvidenceDir, want)
	}
	if !filepath.IsAbs(cfg.EvidenceDir) {
		t.Errorf("EvidenceDir not absolute: %q", cfg.EvidenceDir)
	}
}

func TestLoad_RelativeEvidenceDirResolvedAgainstRepoRootNotCwd(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_EVIDENCE_DIR", "tmp/e2e/relrun")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := filepath.Join(cfg.RepoRoot, "tmp", "e2e", "relrun")
	if cfg.EvidenceDir != want {
		t.Errorf("EvidenceDir = %q, want %q (repo-root relative, not cwd)", cfg.EvidenceDir, want)
	}
}

func TestLoad_EvidenceDirInsideE2EFails(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_EVIDENCE_DIR", "e2e/tmp/e2e/bad")
	_, err := Load()
	if err == nil {
		t.Fatal("Load() expected error for evidence dir inside e2e/, got nil")
	}
	if !strings.Contains(err.Error(), "e2e") {
		t.Errorf("error %q should mention e2e/ boundary", err)
	}
}

func TestLoad_AbsoluteEvidenceDirInsideE2EFails(t *testing.T) {
	clearE2EEnv(t)
	cfg0, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	t.Setenv("E2E_EVIDENCE_DIR", filepath.Join(cfg0.RepoRoot, "e2e", "tmp", "bad"))
	_, err = Load()
	if err == nil {
		t.Fatal("Load() expected error for absolute evidence dir inside e2e/, got nil")
	}
}

func TestLoad_InvalidBaseURLFails(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_BASE_URL", "://not-a-url")
	_, err := Load()
	if err == nil {
		t.Fatal("Load() expected error for invalid BaseURL, got nil")
	}
}

func TestLoad_URLErrorsOmitCredentials(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_BASE_URL", "http://user:CANARY-PASSWORD@127.0.0.1:8080")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "CANARY-PASSWORD") {
		t.Errorf("URL 配置错误不得泄漏口令: %v", err)
	}
}

func TestLoad_NonLoopbackBaseURLFails(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_BASE_URL", "http://example.com:8080")
	_, err := Load()
	if err == nil {
		t.Fatal("Load() expected error for non-loopback BaseURL, got nil")
	}
}

func TestLoad_APIDocsEnabledDefaultTrue(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.APIDocsEnabled {
		t.Error("APIDocsEnabled default = false, want true")
	}
}

func TestLoad_APIDocsEnabledFalse(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_API_DOCS_ENABLED", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.APIDocsEnabled {
		t.Error("APIDocsEnabled = true, want false when E2E_API_DOCS_ENABLED=false")
	}
}

func TestLoad_RedisCredsNotParsedWithoutDisruption(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_REDIS_PASSWORD", "secret-should-not-load")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RedisPassword != "" {
		t.Error("RedisPassword 在非 disruptive 模式应为空")
	}
}

func TestLoad_RedisCredsParsedWithDisruption(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_DISRUPTION", "true")
	t.Setenv("E2E_REDIS_PASSWORD", "loaded-when-disruption")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RedisPassword != "loaded-when-disruption" {
		t.Error("RedisPassword 在 disruptive 模式未正确加载")
	}
}

func TestLoad_DisruptionRejectsNonLoopbackRedis(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_ALLOW_DISRUPTION", "true")
	for _, addr := range []string{"redis.example.com:6379", "10.0.0.8:6379", "not-an-addr"} {
		t.Setenv("E2E_REDIS_ADDR", addr)
		if _, err := Load(); err == nil {
			t.Errorf("破坏性 Redis 地址 %q 应被拒绝", addr)
		}
	}
	t.Setenv("E2E_REDIS_ADDR", "127.0.0.1:6379")
	if _, err := Load(); err != nil {
		t.Errorf("loopback Redis 地址应合法: %v", err)
	}
}

func TestLoad_RunIDGeneratedWhenAbsent(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RunID == "" {
		t.Error("RunID empty when E2E_RUN_ID absent; want generated")
	}
}

func TestLoad_DefaultsRateLimitAndBudget(t *testing.T) {
	clearE2EEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RateLimitRPS != 8 {
		t.Errorf("RateLimitRPS = %d, want 8", cfg.RateLimitRPS)
	}
	if cfg.NegativeLoginBudget != 15 {
		t.Errorf("NegativeLoginBudget = %d, want 15", cfg.NegativeLoginBudget)
	}
}

func TestLoad_RunIDStableAcrossLoadsInProcess(t *testing.T) {
	clearE2EEnv(t)
	c1, err := Load()
	if err != nil {
		t.Fatalf("Load 1: %v", err)
	}
	c2, err := Load()
	if err != nil {
		t.Fatalf("Load 2: %v", err)
	}
	if c1.RunID != c2.RunID {
		t.Errorf("RunID differs across Loads in one process: %q vs %q (want one RunID per run)", c1.RunID, c2.RunID)
	}
}

func TestGenRunID_ShortAndValidCharset(t *testing.T) {
	id := genRunID()
	if len(id) == 0 || len(id) > 12 {
		t.Errorf("genRunID() = %q (len %d), want 1..12 chars", id, len(id))
	}
	const valid = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	for _, r := range id {
		if !strings.ContainsRune(valid, r) {
			t.Errorf("genRunID() = %q has invalid char %q (want [A-Za-z0-9_-])", id, r)
		}
	}
}

func TestLoad_RejectsUnsupportedURLScheme(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"E2E_BASE_URL", "ftp://127.0.0.1:8080"},
		{"E2E_BASE_URL", "file://localhost/tmp/x"},
		{"E2E_WS_URL", "http://127.0.0.1:8089/ws/chat"},
		{"E2E_ES_URL", "ws://127.0.0.1:9200"},
	} {
		clearE2EEnv(t)
		t.Setenv(tc.key, tc.val)
		if _, err := Load(); err == nil {
			t.Errorf("%s=%q 应被拒绝（协议不在允许列表）", tc.key, tc.val)
		}
	}
	clearE2EEnv(t)
	t.Setenv("E2E_WS_URL", "wss://127.0.0.1:8089/ws/chat")
	t.Setenv("E2E_BASE_URL", "https://LOCALHOST:8080")
	if _, err := Load(); err != nil {
		t.Errorf("wss/https + LOCALHOST 应合法: %v", err)
	}
}

func TestLoad_RejectsOutOfRangeNumericConfig(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"E2E_RATE_LIMIT_RPS", "0"},
		{"E2E_RATE_LIMIT_RPS", "10"},
		{"E2E_RATE_LIMIT_RPS", "-1"},
		{"E2E_ASYNC_TIMEOUT", "0s"},
		{"E2E_ASYNC_TIMEOUT", "-1s"},
	} {
		clearE2EEnv(t)
		t.Setenv(tc.key, tc.val)
		if _, err := Load(); err == nil {
			t.Errorf("%s=%q 应被拒绝", tc.key, tc.val)
		}
	}
	clearE2EEnv(t)
	t.Setenv("E2E_RATE_LIMIT_RPS", "9")
	t.Setenv("E2E_ASYNC_TIMEOUT", "30s")
	if _, err := Load(); err != nil {
		t.Errorf("边界合法值应通过: %v", err)
	}
}
