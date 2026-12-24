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

## 回归证据事实补记（2026-12-24，阶段 7 复审）

复审发现上文「已回归」所引的回归证据缺少三项事实，补记如下；原失败证据与原成功证据均保留，不改写。

- **修复后的首轮完整运行其实失败**：RunID `s7def004`（2026-12-23，commit `91a1765`，`workspace_dirty: true`，8 个业务镜像与 `s7def005` 的逐个相同）`make e2e` → `TestJourney_ProductPromotion` FAIL（`推荐顺序应为 featured → 新普通产品 → 旧普通产品: 0, 19, 0`），`journey` 1567.2s，`make` Error 1、`EXIT=2`。证据 `tmp/e2e/s7def004`、`tmp/e2e/s7def004.make-e2e.log`。**与本缺陷无关**：被测镜像即含本修复，失败根因在测试自身——该用例用不带筛选的 `sort=newest&limit=20` 断言本轮产品的相对次序，而历史轮次每轮留下一个在售 featured 产品，窗口被它们占满后本轮普通产品被挤出。该测试缺陷已在阶段 7 复审修复批修正（见 `02` 2026-12-24 追记）。
- **两次运行之间清理过数据**：据计划所有者 2026-12-24 说明，`s7def004` 之后因 product 库累积了大量历史测试数据，已批准并实施了清理；`s7def005` 是在清理后的库上通过的。清理不是本登记的动作，具体范围以计划所有者的记录为准；2026-12-24 补数前的只读计数为在售产品 26、在售 featured 1。
- **两轮均无 canary 脱敏扫描记录**：`s7def004`、`s7def005` 都没有对应的 `tmp/e2e/s7-redaction-<RunID>.json`，这两轮的证据只能视为**未扫描**，不得记为 0 命中。（同日较早、早于本修复的 `s7fb481f7` 有扫描记录。）
- **结论**：本缺陷的回归判定维持 `已回归`——失败的那一轮不是本缺陷复现，两轮的被测镜像相同且均含本修复。补记只更正证据链的完整性：首轮失败的事实、运行间的数据清理、两轮证据未经脱敏扫描。
- **2026-12-24 复核轮**：按 CI 口径重建带 revision 标签的 8 个业务镜像后，完整 `make e2e`（RunID `s7r2b0d78e35`，commit `0d78e35`，53 个证据头部均 `workspace_dirty: false`、`image_matches_workspace: true`）全绿，`journey` 1711.1s；被测镜像含本修复，本缺陷未复现。证据 `tmp/e2e/s7r2b0d78e35`、`tmp/e2e/s7r2b0d78e35.make-e2e.log`；脱敏扫描 161 个文件 8052 行 0 命中（canary 8 值）。
