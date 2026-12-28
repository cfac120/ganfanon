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
	RunID          string            `json:"run_id"`
	TestName       string            `json:"test_name"`
	Commit         string            `json:"commit"`
	WorkspaceDirty bool              `json:"workspace_dirty"`
	BusinessImages map[string]string `json:"business_images"`
	// ImageRevisions 是 8 个业务容器镜像的 OCI `org.opencontainers.image.revision` 实测值
	// （纪律 9：Compose 下另只读采集；缺标签记 "unknown"）——布尔结论之外另落原值，供事后核对。
	ImageRevisions        map[string]string `json:"image_revisions"`
	ImageRevisionKnown    bool              `json:"image_revision_known"`
	ImageMatchesWorkspace bool              `json:"image_matches_workspace"`
	OpenAPISha256         string            `json:"openapi_sha256"`
	ProtoGenTreeSha256    string            `json:"proto_gen_tree_sha256"`
	BuildNote             string            `json:"build_note,omitempty"`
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
	commitID := strings.TrimSpace(string(commit))
	images := map[string]string{}
	revisions := map[string]string{}
	revisionKnown := true
	revisionMatches := true
	for _, svc := range businessServices {
		container := "ceramic-" + svc
		out, err := exec.Command("docker", "inspect", "-f", "{{.Image}}", container).Output()
		if err != nil {
			return nil, fmt.Errorf("docker inspect %s（证据不完整）: %w", container, err)
		}
		imageID := strings.TrimSpace(string(out))
		if imageID == "" {
			return nil, fmt.Errorf("docker inspect %s 返回空镜像 ID（证据不完整）", container)
		}
		images[container] = imageID
		revision, err := exec.Command("docker", "inspect", "-f", `{{if .Config.Labels}}{{index .Config.Labels "org.opencontainers.image.revision"}}{{end}}`, imageID).CombinedOutput()
		if err != nil {
			if isDockerImageMissing(revision, err) {
				revisionKnown = false
				revisions[container] = "unknown"
				continue
			}
			return nil, fmt.Errorf("读取 %s 镜像 revision（证据不完整）: %w", container, err)
		}
		rev := strings.TrimSpace(string(revision))
		if rev == "" || rev == "<no value>" {
			revisionKnown = false
			revisions[container] = "unknown"
			continue
		}
		revisions[container] = rev
		if rev != commitID {
			revisionMatches = false
		}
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
		RunID:                 runID,
		TestName:              testName,
		Commit:                commitID,
		WorkspaceDirty:        dirty,
		BusinessImages:        images,
		ImageRevisions:        revisions,
		ImageRevisionKnown:    revisionKnown,
		ImageMatchesWorkspace: !dirty && revisionKnown && revisionMatches,
		OpenAPISha256:         openapiSha,
		ProtoGenTreeSha256:    protoSha,
		BuildNote:             evidenceBuildNote(dirty, revisionKnown, revisionMatches),
	}, nil
}

func evidenceBuildNote(dirty, revisionKnown, revisionMatches bool) string {
	if dirty {
		return "工作区存在未提交改动；镜像不能代表完整工作区，结论仅对记录的镜像 ID 成立"
	}
	if !revisionKnown {
		return "至少一个镜像缺 revision 标签，无法确认与工作区一致；结论仅对记录的镜像 ID 成立"
	}
	if !revisionMatches {
		return "镜像 revision 与当前 commit 不一致，镜像偏离工作区；结论仅对记录的镜像 ID 成立"
	}
	return "8 个镜像 revision 均与当前 commit 一致；结论同时绑定镜像 ID 与契约生成物 hash"
}

func isDockerImageMissing(output []byte, err error) bool {
	return err != nil && strings.Contains(string(output), "no such object")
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
