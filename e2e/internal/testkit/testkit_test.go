package testkit

import (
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

func TestNew_EvidenceDirCreatedAndAbsolute(t *testing.T) {
	clearE2EEnv(t)
	t.Setenv("E2E_RUN_ID", "kdir")
	kit := New(t)
	if !filepath.IsAbs(kit.EvidenceDir) {
		t.Errorf("EvidenceDir not absolute: %q", kit.EvidenceDir)
	}
	want := filepath.Join(kit.Cfg.RepoRoot, "tmp", "e2e", "kdir")
	if kit.EvidenceDir != want {
		t.Errorf("EvidenceDir = %q, want %q", kit.EvidenceDir, want)
	}
	if fi, err := os.Stat(kit.EvidenceDir); err != nil || !fi.IsDir() {
		t.Errorf("EvidenceDir not created: %v", err)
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
