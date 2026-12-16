package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNew_NamespaceCombinesRunIDAndTestName(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "nsrun")
	t.Setenv("E2E_EVIDENCE_DIR", t.TempDir())
	kit := New(t)
	if kit.RunID != "nsrun" {
		t.Errorf("RunID = %q, want nsrun", kit.RunID)
	}
	if kit.TestName != t.Name() {
		t.Errorf("TestName = %q, want %q", kit.TestName, t.Name())
	}
	if kit.Namespace != "nsrun/"+t.Name() {
		t.Errorf("Namespace = %q, want nsrun/%s", kit.Namespace, t.Name())
	}
}

// TestNew_CreatesEvidenceDir New 须创建证据目录。目录显式指向 TempDir：单测不得往仓库真实的
// tmp/e2e/ 写入（会被误当成真实轮次的证据目录）；默认位置 <仓库根>/tmp/e2e/<RunID> 由 config_test 在 Load 层验证。
func TestNew_CreatesEvidenceDir(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "kdir")
	dir := t.TempDir()
	t.Setenv("E2E_EVIDENCE_DIR", dir)
	kit := New(t)
	if !filepath.IsAbs(kit.EvidenceDir) {
		t.Errorf("EvidenceDir not absolute: %q", kit.EvidenceDir)
	}
	if kit.EvidenceDir != dir {
		t.Errorf("EvidenceDir = %q, want %q", kit.EvidenceDir, dir)
	}
	if fi, err := os.Stat(kit.EvidenceDir); err != nil || !fi.IsDir() {
		t.Errorf("EvidenceDir not created: %v", err)
	}
	if insideDir(kit.EvidenceDir, filepath.Join(kit.Cfg.RepoRoot, "tmp")) {
		t.Errorf("单测证据不得落在仓库真实证据树 tmp/ 下: %q", kit.EvidenceDir)
	}
}

func TestNew_HTTPClientWired(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_EVIDENCE_DIR", t.TempDir())
	kit := New(t)
	if kit.HTTP == nil {
		t.Fatal("kit.HTTP is nil; want wired client")
	}
}

func TestNew_CleanupClosesEvidence(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "cleanuprun")
	t.Setenv("E2E_EVIDENCE_DIR", t.TempDir())
	var kit *Kit
	t.Run("inner", func(it *testing.T) {
		kit = New(it)
	})
	// inner 的 t.Cleanup 已执行 → 证据文件应已关闭，再写应失败。
	if err := kit.evidence.Record(RequestEvidence{Method: "GET", Path: "/x", Status: 200}); err == nil {
		t.Error("expected Record to fail after cleanup closed evidence; cleanup not registered?")
	}
}

// TestNew_WritesEvidenceHeaderAndWiresBudget 证据头部与预算必须由 New 接线（纪律 9 / 纪律 2）。
func TestNew_WritesEvidenceHeaderAndWiresBudget(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "hdrun")
	dir := t.TempDir()
	t.Setenv("E2E_EVIDENCE_DIR", dir)
	kit := New(t)

	if kit.Header == nil || kit.Budget == nil {
		t.Fatal("Header/Budget 未接线")
	}
	if kit.Header.RunID != "hdrun" || kit.Header.TestName != t.Name() {
		t.Errorf("header RunID/TestName = %q/%q, want hdrun/%s", kit.Header.RunID, kit.Header.TestName, t.Name())
	}
	if len(kit.Header.BusinessImages) != 8 {
		t.Errorf("须 8 业务镜像 ID, got %d", len(kit.Header.BusinessImages))
	}
	if kit.Header.Commit == "" || kit.Header.OpenAPISha256 == "" || kit.Header.ProtoGenTreeSha256 == "" {
		t.Error("header commit/契约生成物 hash 为空（证据不完整）")
	}

	data, err := os.ReadFile(headerPath(dir, kit.Header))
	if err != nil {
		t.Fatalf("header.json 未落盘: %v", err)
	}
	var got EvidenceHeader
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("header.json 非 JSON: %v", err)
	}
	if got.RunID != "hdrun" || got.TestName != t.Name() || len(got.BusinessImages) != 8 {
		t.Errorf("落盘 header 不符: %+v", got)
	}

	// 预算状态文件跨轮累计，余量不得超过配置额度（不假定初始为满）。
	if rem := kit.Budget.RemainingNegativeLogin(); rem < 0 || rem > kit.Cfg.NegativeLoginBudget {
		t.Errorf("预算余量 = %d, 须在 [0, %d]", rem, kit.Cfg.NegativeLoginBudget)
	}
}
