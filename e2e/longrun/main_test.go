package longrun

import (
	"fmt"
	"os"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestMain 是 ./longrun 的独立启动保护（总述 §4.2 / 04 阶段 11）：进入任何长等待前核验
// E2E_ALLOW_LONG_RUN、loopback、RunID/证据目录、独占环境确认与断点状态可写。任一不满足即
// 退出非零并说明原因，**不 Skip**。场景用例（P1）后续在本包落地，届时由 m.Run() 执行。
func TestMain(m *testing.M) {
	cfg, err := testkit.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "longrun 启动保护: 配置加载失败（不 Skip）:", err)
		os.Exit(1)
	}
	if err := testkit.CheckLongRunStartup(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "longrun 启动保护（不 Skip）:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
