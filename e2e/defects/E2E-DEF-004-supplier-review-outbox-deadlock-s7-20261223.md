# E2E-DEF-004　供应商审核事务与 Outbox 写入并发出现 MySQL 1213 死锁并返回 503

- **编号**：E2E-DEF-004｜**状态**：`已回归`（S3 候选，分级待需求负责人确认）｜**批次**：阶段 7／2026-12-23

> 已回归条目，按登记口径缩减为五字段；原完整登记与运行证据已按计划所有者决定清理（2026-12-29）。

- **问题**：`POST /api/v1/admin/suppliers/{id}/approve` 间歇返回 503 `50300 failed to review supplier, please try again later`，user-svc 日志根因为 `outbox: insert record …: Error 1213 (40001): Deadlock found when trying to get lock`。事务完整回滚、无半批写入（目标行仍 `pending_review`、对应 Outbox 事件 0 行），重试可恢复；共享历史数据与后台 Outbox/worker 并发负载下 fixture 会中断后续完整 journey。
- **来源**：阶段 7 修复后完整 `make e2e` 第三轮（RunID `s7f8a3b06`）`TestJourney_NotifyFrameNegatives` 的 fixture 供应商 approve（2026-12-23）。
- **根因**：Outbox worker `claim` 与供应商审核事务的锁顺序/索引竞争；`claim` 对 `predecessor` 的检查未用覆盖索引，锁范围大，与审核事务并发触发 1213 死锁。
- **处理办法**：`pkg/outbox/worker.go` `claim` 改用 `READ COMMITTED` 事务并对 `predecessor` 使用 `FORCE INDEX (idx_aggregate_pending)`；`pkg/outbox/ddl.go` 与 user/order/sourcing 三服务 `migrations/000004_add_outbox_aggregate_pending_index` 新增覆盖索引 `(aggregate_id, published_at, created_at, id)`，Helm 迁移副本、`expectedVersions`（三服务 3→4）与 CI `check *_db 4` 同步。补真实 MySQL 并发回归 `TestIntegration_SupplierReview_ConcurrentWithOutboxClaim`（worker 持续认领积压行期间并发 16 个 approve 事务，全部成功且每事务两条 Outbox 事件完整落库）。
- **处理结果**：`已回归`（2026-12-23）。完整 `make e2e`（RunID `s7def005`）journey 全绿、`EXIT=0`；2026-12-24 复核轮 `s7r2b0d78e35`（commit `0d78e35`，镜像含本修复）全绿，166 次供应商 approve 全 204、证据内 0 个 5xx、8 服务日志无 1213/Deadlock，未复现。补记：修复后首轮 `s7def004` 的 `TestJourney_ProductPromotion` FAIL 属测试自身缺陷（`sort=newest&limit=20` 窗口被历史 featured 占满），与本缺陷无关、已另修；`s7def004`/`s7def005` 两轮无 canary 脱敏扫描记录，视为未扫描。
