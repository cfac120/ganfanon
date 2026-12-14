package testkit

import (
	"sync"
	"testing"
)

// sharedRateLimiter 每进程一个两层限速器：所有 HTTP（含 fixture 准备）统一经过（纪律 2）。
var sharedRateLimiter = sync.OnceValue(DefaultRateLimiter)

// Kit 是单个测试的命名空间与底座句柄（总述 §5.3 / 阶段 1 步骤 3）。
type Kit struct {
	T           *testing.T
	Cfg         *Config
	RunID       string
	TestName    string
	Namespace   string // runID/testName，唯一命名空间
	EvidenceDir string
	HTTP        *Client

	evidence *EvidenceWriter
}

// New 加载配置（失败即 Fatal，不 Skip）、生成唯一命名空间、建证据写入器与 HTTP 客户端，
// 并注册 t.Cleanup 关闭证据文件。
func New(t *testing.T) *Kit {
	t.Helper()
	cfg, err := Load()
	if err != nil {
		t.Fatalf("E2E 配置加载失败（检查 E2E_ 环境变量与全栈准备链）: %v", err)
	}

	ev, err := NewEvidenceWriter(cfg.EvidenceDir, t.Name())
	if err != nil {
		t.Fatalf("创建证据写入器失败: %v", err)
	}
	client, err := NewClient(cfg.BaseURL, ev)
	if err != nil {
		t.Fatalf("创建 HTTP 客户端失败: %v", err)
	}
	client.WithRateLimiter(sharedRateLimiter(), "anonymous")

	kit := &Kit{
		T:           t,
		Cfg:         cfg,
		RunID:       cfg.RunID,
		TestName:    t.Name(),
		Namespace:   cfg.RunID + "/" + t.Name(),
		EvidenceDir: cfg.EvidenceDir,
		HTTP:        client,
		evidence:    ev,
	}
	t.Cleanup(func() { _ = ev.Close() })
	return kit
}
