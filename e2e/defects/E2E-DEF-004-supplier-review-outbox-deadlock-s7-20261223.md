# E2E-DEF-004　供应商审核事务与 Outbox 写入并发出现 MySQL 1213 死锁并返回 503

- **编号**：E2E-DEF-004
- **发现来源**：阶段 7 修复后完整 `make e2e` 第三轮（RunID `s7f8a3b06`）`TestJourney_NotifyFrameNegatives` 的 fixture 供应商 approve。
- **被测构建**：`ganfanon-user-svc` 当前 Compose 镜像（运行时 commit `11c2c59cde5ec3dc5809e2cb42a3b47c4cff760e`，工作区 dirty；证据头部绑定镜像 ID）。
- **状态**：`已回归`（2026-12-23 修复并通过完整 `make e2e`：RunID `s7def005`，`journey` 全部通过、`EXIT=0`；原失败证据保留于 `tmp/e2e/s7f8a3b06` 与 `tmp/e2e/s7f8a3b06.make-e2e.log`，不在测试内静默重试掩盖）。
- **分级**：S3 候选（事务完整回滚、无半批状态，重试可恢复；是否上调由需求负责人确认）。

## 现象

`POST /api/v1/admin/suppliers/{id}/approve` 返回 503 `50300` `failed to review supplier, please try again later`。请求 trace_id 为 `790e5b318877b410c083d2fe0e0e695f`，时间 `2026-12-23T10:15:57.831Z`。

user-svc 日志根因：

`outbox: insert record 0bdce2da-45dc-48fe-b786-59677d348c00: Error 1213 (40001): Deadlock found when trying to get lock; try restarting transaction`

## 回滚与数据完整性核查（只读）

- `user_db.users` 目标行 `status='pending_review'`、`must_change_password=0`；
- `user_db.outbox` 中该供应商 `event_type='UserSupplierReviewCompleted'` 的行为 0；
- 因此未出现“审核状态已翻转但事件缺失”或半批写入。

## 影响

共享历史数据与后台 Outbox/worker 并发负载下，供应商审核存在间歇性 503，fixture 会中断后续完整 journey。当前未修改测试为吞错重试，保留原失败证据 `tmp/e2e/s7f8a3b06` 与 `tmp/e2e/s7f8a3b06.make-e2e.log`。

## 修复方向（交独立修复流程）

核查审核事务与 Outbox 写入/后台发布的锁顺序与索引竞争，必要时在事务边界做有界死锁重试（仅限 1213，事务整体重放，不拆半事务）并补真实 MySQL 并发回归；修复后重跑供应商审核与完整 journey。

## 修复实施（2026-12-23）

- `pkg/outbox/worker.go`：`claim` 改用 `READ COMMITTED` 事务并对 `predecessor` 使用 `FORCE INDEX (idx_aggregate_pending)`。
- `pkg/outbox/ddl.go` 与 `services/{user-svc,order-svc,sourcing-svc}/migrations/000004_add_outbox_aggregate_pending_index.{up,down}.sql`：新增 outbox 认领前序检查覆盖索引 `(aggregate_id, published_at, created_at, id)`；Helm 迁移副本、`expectedVersions`（三服务 3→4）与 CI `check *_db 4` 同步更新。
- 新增真实 MySQL 并发回归 `services/user-svc/internal/integration/outbox_test.go::TestIntegration_SupplierReview_ConcurrentWithOutboxClaim`：Worker 持续认领积压行期间并发执行 16 个供应商审核 approve 事务，全部成功且每个事务两条 Outbox 事件完整落库。
- 已验证：`pkg/outbox` / `pkg` / user-svc / order-svc / sourcing-svc 单元测试、三服务迁移 up/down、user-svc 集成回归、sourcing-svc Outbox 聚合顺序回归均通过；重建并重启三服务后完整 `make e2e`（RunID `s7def005`）全绿，`e2e/internal/testkit`、`e2e/smoke`、`e2e/journey` 全部通过，`EXIT=0`（证据 `tmp/e2e/s7def005`、`tmp/e2e/s7def005.make-e2e.log`）。
