package observability

import (
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestObservability_DisruptiveBlocked 登记 OBS-002/003 中必须停服务/改配置的子用例为 BLOCKED
// （03 阶段 10：入口放 ./disruptive，阶段 12 执行后把结论回填到本套件；不得被 make e2e 间接执行）。
// 本用例只登记依赖与解锁条件，不执行任何破坏性操作，不 Skip。
// 确定性响应细节继续由 gateway 既有测试证明（TestDashboardPartialFailure /
// TestSupplier_SourcingGroupFailureIsolated / TestSupplier_OrderGroupFailureIsolated，已核验存在）。
func TestObservability_DisruptiveBlocked(t *testing.T) {
	kit := testkit.New(t)
	blocked := []struct {
		caseID, name, dependency string
	}{
		{"E2E-OBS-002-D1", "上游失败 502/504 且日志/审计/指标/trace 可关联",
			"须停真实下游构造 502/504（阶段 12 ./disruptive）；解锁：停下游后按同一 trace 关联 gateway 审计 proxy_upstream_error、5xx 指标增量与 Jaeger 错误 span，恢复后回填"},
		{"E2E-OBS-002-D2", "停 Jaeger 不阻断业务且有 WARN、恢复后新链路上报",
			"须停 Jaeger 容器（阶段 12 ./disruptive）；解锁：停 Jaeger 期间业务请求正常 + otelx WARN 降级日志，恢复后新 trace 可查，回填"},
		{"E2E-OBS-002-D3", "停 ES 审计查询 503、Filebeat 恢复采集",
			"须停 ES 容器（阶段 12 ./disruptive）；解锁：停 ES 期间 GW5 审计查询 503，恢复后 Filebeat 续采、积压日志入索引，回填"},
		{"E2E-OBS-003-D1", "Dashboard 部分失败：停一个 Stats 服务，失败卡片 null + 同键 _error{code,message}，其他卡片有数据、整页 200，恢复后卡片恢复",
			"须停 Stats 服务（阶段 12 ./disruptive）；确定性响应细节由 gateway TestDashboardPartialFailure 证明；解锁：真实停服后验外部可见性与恢复，回填"},
		{"E2E-OBS-003-D2", "供应商 Portal 同口径（SP7/GW7/GW8）：停 sourcing-svc 后 /supplier 整页 200，pending-quotes/won-auctions 显示「—」、active-orders 仍数值，恢复后恢复",
			"须停 sourcing-svc（阶段 12 ./disruptive）；确定性响应细节由 gateway TestSupplier_SourcingGroupFailureIsolated / TestSupplier_OrderGroupFailureIsolated 证明；解锁：真实停服后验外部可见性与恢复，回填"},
	}
	for _, b := range blocked {
		if err := kit.SaveState(testkit.StateCurrent, "obs_disruptive_blocked", b.caseID, map[string]any{
			"case_id": b.caseID, "name": b.name, "conclusion": testkit.ConclusionBlocked,
			"profile": "./disruptive", "dependency": b.dependency, "backfill_stage": "阶段 12",
		}); err != nil {
			t.Fatalf("登记 BLOCKED %s: %v", b.caseID, err)
		}
	}
}
