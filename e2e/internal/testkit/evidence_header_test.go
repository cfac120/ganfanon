package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvidenceHeader_WriteRead(t *testing.T) {
	h := &EvidenceHeader{
		RunID: "run1", TestName: "TestX", Commit: "abc123", WorkspaceDirty: false,
		BusinessImages:     map[string]string{"ceramic-gateway": "sha256:img"},
		ImageRevisionKnown: true, ImageMatchesWorkspace: true,
		OpenAPISha256: "oa", ProtoGenTreeSha256: "pg", BuildNote: "note",
	}
	dir := t.TempDir()
	if err := WriteHeader(dir, h); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	data, err := os.ReadFile(headerPath(dir, h))
	if err != nil {
		t.Fatal(err)
	}
	var got EvidenceHeader
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.RunID != "run1" || got.TestName != "TestX" || got.Commit != "abc123" || got.OpenAPISha256 != "oa" || got.ProtoGenTreeSha256 != "pg" || !got.ImageRevisionKnown || !got.ImageMatchesWorkspace {
		t.Errorf("header 字段不符: %+v", got)
	}
}

func TestWriteHeader_PerTestFilesDoNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"TestA", "TestB"} {
		h := &EvidenceHeader{RunID: "run1", TestName: name}
		if err := WriteHeader(dir, h); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"TestA", "TestB"} {
		data, err := os.ReadFile(headerPath(dir, &EvidenceHeader{TestName: name}))
		if err != nil {
			t.Fatalf("读取 %s 证据头: %v", name, err)
		}
		var got EvidenceHeader
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.TestName != name {
			t.Errorf("证据头 test_name = %q, want %q", got.TestName, name)
		}
	}
}

func TestEvidenceBuildNoteMarksDirtyWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name            string
		dirty           bool
		revisionKnown   bool
		revisionMatches bool
		want            string
	}{
		{"dirty", true, true, true, "未提交改动"},
		{"unknown", false, false, false, "无法确认"},
		{"mismatch", false, true, false, "不一致"},
		{"match", false, true, true, "均与当前 commit 一致"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if note := evidenceBuildNote(tc.dirty, tc.revisionKnown, tc.revisionMatches); !strings.Contains(note, tc.want) {
				t.Errorf("BuildNote = %q, 缺少 %q", note, tc.want)
			}
		})
	}
}

func TestIsDockerImageMissing(t *testing.T) {
	if !isDockerImageMissing([]byte("error: no such object: sha256:abc"), fmt.Errorf("exit status 1")) {
		t.Error("容器仍在但镜像对象已清理时应识别为缺失")
	}
	if isDockerImageMissing([]byte("permission denied"), fmt.Errorf("exit status 1")) {
		t.Error("权限等其它 Docker 错误不得当成镜像缺失")
	}
	if isDockerImageMissing(nil, nil) {
		t.Error("无错误不得识别为镜像缺失")
	}
}

// TestCollectEvidenceHeader_RealEnv 实测：采集当前 commit/工作区/8 镜像 ID/契约 hash（须全栈运行 + 生成物在）。
// 采集失败即证据不完整，Fatal 不 Skip（纪律 9 / 阶段 4.3）。
func TestCollectEvidenceHeader_RealEnv(t *testing.T) {
	root, err := findRepoRoot()
	if err != nil {
		t.Fatalf("无仓库根: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "api", "openapi.json")); err != nil {
		t.Fatalf("openapi.json 未生成（先 make swag）: %v", err)
	}
	h, err := CollectEvidenceHeader("run1", "TestX", root)
	if err != nil {
		t.Fatalf("采集失败（须全栈运行；证据不完整不得标 PASS）: %v", err)
	}
	if h.Commit == "" {
		t.Error("commit 空")
	}
	if len(h.BusinessImages) != 8 {
		t.Errorf("须 8 业务镜像 ID, got %d", len(h.BusinessImages))
	}
	for _, svc := range businessServices {
		if h.BusinessImages["ceramic-"+svc] == "" {
			t.Errorf("缺镜像 ID ceramic-%s", svc)
		}
	}
	if h.OpenAPISha256 == "" || h.ProtoGenTreeSha256 == "" {
		t.Error("契约生成物 hash 空")
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" && (!h.ImageRevisionKnown || !h.ImageMatchesWorkspace) {
		t.Error("CI 镜像必须携带与当前 merge commit 一致的 revision 标签")
	}
}
