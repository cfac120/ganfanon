package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// businessServices 是 8 个业务容器（证据绑定被测构建，纪律 9）。
var businessServices = []string{"gateway", "user-svc", "product-svc", "order-svc", "sourcing-svc", "payment-svc", "ca-svc", "notify-svc"}

// EvidenceHeader 是每轮证据头部（RunID/测试名/commit/工作区状态/8 镜像 ID/契约生成物 hash）。
// 镜像落后工作区时 BuildNote 标注——结论只对被测构建成立。
type EvidenceHeader struct {
	RunID              string            `json:"run_id"`
	TestName           string            `json:"test_name"`
	Commit             string            `json:"commit"`
	WorkspaceDirty     bool              `json:"workspace_dirty"`
	BusinessImages     map[string]string `json:"business_images"`
	OpenAPISha256      string            `json:"openapi_sha256"`
	ProtoGenTreeSha256 string            `json:"proto_gen_tree_sha256"`
	BuildNote          string            `json:"build_note,omitempty"`
}

// CollectEvidenceHeader 采集证据头部：git commit/工作区状态、8 业务容器镜像 ID（docker inspect 只读）、
// 契约生成物 hash。取不到镜像 ID 即证据不完整（返回错误，不得标 PASS）。
func CollectEvidenceHeader(runID, testName, repoRoot string) (*EvidenceHeader, error) {
	commit, err := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("git rev-parse: %w", err)
	}
	status, err := exec.Command("git", "-C", repoRoot, "status", "--porcelain").Output()
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	dirty := strings.TrimSpace(string(status)) != ""
	images := map[string]string{}
	for _, svc := range businessServices {
		out, err := exec.Command("docker", "inspect", "-f", "{{.Image}}", "ceramic-"+svc).Output()
		if err != nil {
			return nil, fmt.Errorf("docker inspect ceramic-%s（证据不完整）: %w", svc, err)
		}
		images["ceramic-"+svc] = strings.TrimSpace(string(out))
	}
	openapiSha, err := hashFile(filepath.Join(repoRoot, "docs", "api", "openapi.json"))
	if err != nil {
		return nil, fmt.Errorf("openapi.json hash: %w", err)
	}
	protoSha, err := hashTree(filepath.Join(repoRoot, "proto", "gen"))
	if err != nil {
		return nil, fmt.Errorf("proto/gen hash: %w", err)
	}
	return &EvidenceHeader{
		RunID:              runID,
		TestName:           testName,
		Commit:             strings.TrimSpace(string(commit)),
		WorkspaceDirty:     dirty,
		BusinessImages:     images,
		OpenAPISha256:      openapiSha,
		ProtoGenTreeSha256: protoSha,
		BuildNote:          evidenceBuildNote(dirty),
	}, nil
}

func evidenceBuildNote(dirty bool) string {
	if dirty {
		return "工作区存在未提交改动；须确认 8 个容器镜像已包含当前改动，结论仅对记录的镜像 ID 成立"
	}
	return "结论仅对记录的 8 个容器镜像 ID 与契约生成物 hash 成立"
}

func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// hashTree 对目录下全部文件按**相对路径**排序，依次追加「相对路径 + \0 + 内容」取 SHA-256。
// 口径：proto/gen 全文件树指纹（与覆盖台账 E 段「四服务 git diff + 未跟踪文件」口径不同，
// 不可互相套用）；用相对路径以保证跨克隆路径可复算。
func hashTree(root string) (string, error) {
	var files []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	rels := make([]string, 0, len(files))
	for _, f := range files {
		rel, relErr := filepath.Rel(root, f)
		if relErr != nil {
			return "", relErr
		}
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	h := sha256.New()
	for _, rel := range rels {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "", err
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func headerPath(dir string, h *EvidenceHeader) string {
	name := "header.json"
	if h.TestName != "" {
		name = sanitizeName(h.TestName) + ".header.json"
	}
	return filepath.Join(dir, name)
}

// WriteHeader 把证据头部写入独立文件，避免同 RunID 的测试互相覆盖。
func WriteHeader(dir string, h *EvidenceHeader) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(headerPath(dir, h), data, 0o644)
}
