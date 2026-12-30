package resilience

import (
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 7 类：同目标并发选定供应商（S14/S12，均幂等成功但只一条事件）。
// 选定需寻源截止后的 UNDER_REVIEW 状态，PR 线不可达（SOURCING_QUOTE_WINDOW_HOURS=72h，不改运行配置）——
// 按 03 阶段 9 完成判据放 ./timetravel，由定时线运行、阶段 12 执行后回填；回填前 PR 线标 BLOCKED 并写明依赖。
// 本用例仅登记 BLOCKED 落位（非 t.Skip 一个可运行用例）；真实并发选定用例随阶段 12 在 ./timetravel 实现。

func TestResilience_ConcurrentSelect(t *testing.T) {
	kit := testkit.New(t)
	if err := kit.BindBlocked("E2E-RS-CONCURRENT-SELECT", "POST", "/api/v1/sourcing/{id}/select",
		"./timetravel",
		"阶段 9 第 7 类并发选定需寻源截止后 UNDER_REVIEW 状态（PR 线不可达）；阶段 12 ./timetravel 执行后回填重放/并发终态结论"); err != nil {
		t.Fatalf("登记并发选定 BLOCKED: %v", err)
	}
}
