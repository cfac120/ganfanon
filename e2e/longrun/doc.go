// Package longrun 是跨天/准点长时运行 profile 的独立入口（总述 §5.2 ./longrun，04 阶段 11）。
//
// 阶段 11 只建**能力**：独立包 + E2E_ALLOW_LONG_RUN 启动保护（见 TestMain）。覆盖台账 D.2 的
// 7 项跨天/准点场景（PR10 准点、U22 跨天不重复、PR14 yearly/跨日不补发、登录锁定次日零点解锁、
// OR18 订单号跨日重置、日配额跨天重置、券 expired 翻转）为 P1 异步补证，其用例与 ≥48h 执行
// 在后续阶段落地；本阶段不执行场景。监控能力（有界轮询、按 RunID 断点续跑、恰好一次、tick 持久化）
// 由 internal/testkit/longrun.go 提供并有单测。
//
// 启动保护（TestMain）：E2E_ALLOW_LONG_RUN=true、全部目标 loopback、明确 RunID/证据目录、
// 独占环境确认（E2E_ENV_EXCLUSIVE=true）、断点续跑状态可写。任一不满足即失败并说明原因，不 Skip。
// 它不解锁 DB bootstrap、时间回拨或 disruptive 能力。CI 不适用（runner 临时环境），场景在 CI 标 NOT_RUN。
package longrun
