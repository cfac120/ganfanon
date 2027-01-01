package observability

import (
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestObservability_EvidenceCanarySweep 是包内最后一个用例（zz_zz_ 前缀排在 zz_l18 之后）：
// GC46 按文件名序是包内首个用例，其证据目录扫早于 OBS-001/OBS-002/BLOCKED/L18 的写盘，
// 本用例用同一批 canary 值（仅内存持有）对整轮证据目录再全量扫一次，补齐证据层覆盖。
// 命中须 = 0；值不回显（纪律 5）。
func TestObservability_EvidenceCanarySweep(t *testing.T) {
	kit := testkit.New(t)
	if len(roundCanaryValues) == 0 {
		t.Fatalf("本轮未收集到 canary 值（GC46 未运行），整轮证据全量扫无意义")
	}
	hits, files := scanEvidenceDir(t, kit.Cfg.EvidenceDir, roundCanaryValues)
	if hits != 0 {
		t.Fatalf("整轮证据目录 canary 命中 %d 处（值不回显）", hits)
	}
	if err := kit.SaveState(testkit.StateCurrent, "gc46_evidence_sweep", kit.RunID, map[string]any{
		"verdict": "PASS", "canary_values": len(roundCanaryValues),
		"evidence_files_scanned": files, "evidence_hits": hits,
	}); err != nil {
		t.Fatalf("写整轮证据全量扫记录: %v", err)
	}
}
