# CLAUDE.md

CeramicTrade — 陶瓷餐具外贸管理系统。Go monorepo，11 微服务，gRPC + Kafka 事件驱动。

**权威方案：** `ganfanon.md`。冲突时以它为准。架构决策理由见 `docs/adr/`。

## 工作原则（全过程）

### 角色模式

师父带徒弟。每阶段遵循循环：**讲解目标与原理 → 给出详细步骤 → 实现 → 审查 → 修改 → 确认通过**。审查不通过则回到"修改"继续迭代。

### 任务展开模式

每个 Phase / 任务按四步展开：
- **Why** — 为什么这一步在这个位置，对整个项目的作用
- **What** — 具体要做什么，产出什么
- **How** — 涉及的知识点讲解、设计要点
- **Steps** — 详细步骤，按 2-5 分钟/步的粒度

### 开发纪律

- **TDD** — 先写测试，再写实现。测试帮你先想清楚接口应该怎么用
- **小步提交** — 每通过一个功能点就 `git commit`
- **审查 Checklist** — 正确性、Go 惯用法、测试覆盖、安全、结构

## 架构指针

- 服务拓扑 → §二 (2.2, 2.3)
- 服务职责 / DB 归属 → §二 (2.2)
- 跨服务查询策略 → §十二
- 分布式事务（Outbox + Saga）→ §十一
- 技术栈详情 → §一 (1.3)
- WebSocket 认证与路由 → §六

## 关键设计规则

每条规则违反会导致 bug 或架构错误。完整细节见对应章节。

- **TLS 终止在 Ingress，gateway 不管证书。** 永远不要在 gateway 配 TLS。—— §二 (2.3)
- **WebSocket 由 notify-svc 独立管理，不经过 gateway。** —— §六
- **无库存概念**（下单后排产），不需要实时库存同步。—— §十二 (12.3)
- REST 错误格式：`{"code": 40001, "message": "...", "trace_id": "..."}` —— §十三 (13.2)
- 支付必须带 `idempotency_key`，payment-svc 以 Redis 去重。—— §十一 (11.3)
- gRPC 熔断只计入瞬态错误（`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`）；`InvalidArgument`/`NotFound`/`PermissionDenied` **不计入**。—— §十一 (11.4)
- 仅幂等操作重试；支付/核销不重试。超时后通过幂等键查询结果，不盲重试。—— §十一 (11.4)
- CA 吊销仅对未来生效，历史已签章合同不受影响。—— §五 (5.3)
- Refresh token 复用检测：同一用户 5 分钟内 ≥3 次 → 吊销全部 token。—— §十三 (13.5)
- 审计日志格式：`[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]` —— §十三 (13.12)
- API 版本化：URL `/api/v1/`，gRPC package + 目录版本化。—— §十三 (13.4)
- Dashboard 聚合部分降级：单服务失败独立报错，不拖垮整个页面。—— §十二 (12.2)
- Outbox 表含 `trace_context` 列，Worker 投递 Kafka 时注入 W3C trace header。—— §十一 (11.2)
- 每个服务暴露 `GET /health` 和 `GET /ready`（K8s 探针）。—— §十三 (13.1)
