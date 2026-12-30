package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DirectEvidenceIndexRel 是 tools/rpc_evidence.py 每轮重取的 RPC/集成直接证据索引（make e2e 依赖 e2e-rpc-evidence）。
const DirectEvidenceIndexRel = "tmp/e2e/s8-direct/evidence.json"

type directEvidenceRun struct {
	Group        string `json:"group"`
	Cmd          string `json:"cmd"`
	Log          string `json:"log"`
	TopLevelPass int    `json:"top_level_pass"`
	Failed       int    `json:"failed"`
	Skipped      int    `json:"skipped"`
	ExitCode     int    `json:"exit_code"`
}

type directEvidenceIndex struct {
	Commit            string              `json:"git_commit"`
	WorkspaceClean    bool                `json:"workspace_clean"`
	DirtyPaths        []string            `json:"dirty_paths"`
	ServicesUnchanged bool                `json:"services_unchanged"`
	Runs              []directEvidenceRun `json:"runs"`
}

// VerifyDirectEvidenceGroup 按当前 commit 核验某一组直接证据（commit 一致、services/ 未改、命令与登记一致、
// 退出码/失败/跳过、逐包口径计数、点名用例确有 pass 事件），返回仓库相对日志路径与顶层通过数。
// 供阶段 9 第 8 类等「并发语义由同 commit 集成证据承接」的场景随轮核验（不硬编码 commit 与计数）。
func (k *Kit) VerifyDirectEvidenceGroup(group, wantCmd string, required ...string) (string, int, error) {
	path := filepath.Join(k.Cfg.RepoRoot, filepath.FromSlash(DirectEvidenceIndexRel))
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, fmt.Errorf("读直接证据索引（先跑 make e2e-rpc-evidence）: %w", err)
	}
	var doc directEvidenceIndex
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", 0, fmt.Errorf("解析直接证据索引: %w", err)
	}
	if doc.Commit != k.Header.Commit {
		return "", 0, fmt.Errorf("%s 组直接证据 commit 陈旧: evidence=%s current=%s", group, doc.Commit, k.Header.Commit)
	}
	if !doc.ServicesUnchanged {
		return "", 0, fmt.Errorf("%s 组直接证据生成时 services/ 有未提交改动，无法归属 commit %s：%v", group, k.Header.Commit, doc.DirtyPaths)
	}
	for _, run := range doc.Runs {
		if run.Group != group {
			continue
		}
		if run.Cmd != wantCmd {
			return "", 0, fmt.Errorf("直接证据 %s 组命令不符:\n  索引 %s\n  期望 %s", group, run.Cmd, wantCmd)
		}
		if run.ExitCode != 0 || run.Failed != 0 || run.Skipped != 0 {
			return "", 0, fmt.Errorf("直接证据 %s 不是全通过结果: %+v", group, run)
		}
		if !strings.HasPrefix(run.Log, "tmp/e2e/s8-direct/") {
			return "", 0, fmt.Errorf("直接证据 %s 日志路径不在本轮目录: %s", group, run.Log)
		}
		logData, err := os.ReadFile(filepath.Join(k.Cfg.RepoRoot, filepath.FromSlash(run.Log)))
		if err != nil {
			return "", 0, fmt.Errorf("读直接证据 %s: %w", group, err)
		}
		passed, err := ParseGoTestPassed(logData)
		if err != nil {
			return "", 0, fmt.Errorf("直接证据 %s 日志不可用: %w", group, err)
		}
		if passed.Total != run.TopLevelPass {
			return "", 0, fmt.Errorf("直接证据 %s 计数不符: 索引 %d, 日志 %d", group, run.TopLevelPass, passed.Total)
		}
		for _, name := range required {
			if !passed.ByName[name] {
				return "", 0, fmt.Errorf("直接证据 %s 组承接用例 %s 未通过", group, name)
			}
		}
		return run.Log, passed.Total, nil
	}
	return "", 0, fmt.Errorf("直接证据缺 %s 组（先跑 make e2e-rpc-evidence）", group)
}
