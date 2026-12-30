# E2E-DEF-003　支付同单重试连续两次失败时误返 409（FAILED→FAILED 的 affected rows 语义）

- **编号**：E2E-DEF-003｜**状态**：`已回归`（S3 候选，分级待需求负责人确认）｜**批次**：阶段 7／2026-12-22

> 已回归条目，按登记口径缩减为五字段；原完整登记与运行证据已按计划所有者决定清理（2026-12-29）。

- **问题**：同一支付单、同一 `pay_token` 的第 2 次收银台确认若决策器再次失败，误返 409 `40900 failed precondition`（审计 `confirm_payment result=rejected`）。按 PAY16，FAILED 非终态、可同单同 token 重试，应继续返回 200 + `status=FAILED`；调用方把 409 误解为「不可重试」而放弃，实际资金未动、仍可重试。
- **来源**：阶段 7 整轮 `TestJourney_NotifyInboxOnlyNoFrame` 的 `PayDepositUntilSuccess` 失败（2026-12-22，RunID `s7f41045d`）。触发概率 10%×10%=1%／支付流，整轮约 7%。非本轮 E2E 改动引入。
- **根因**：`payment-svc/internal/service/confirm.go` `markPaymentLinearized` 以 `MarkPaymentFailedTx` 的 `RowsAffected()==1`（`affectedOne`）判成败。MySQL DSN 未启用 `CLIENT_FOUND_ROWS`，第 2 次失败时该行已是 FAILED，`SET status='FAILED'` 列值未变 → affected=0 → 误判 CAS 落败 → `confirmReread` 回 `FailedPrecondition`（409）。payment-svc 全仓 4 条 UPDATE 逐条核查，仅本条存在「列值未变化」可能。既有 fakeStore/sqlmock 桩掉 affected 语义、`TestConfirm_Failed` 只覆盖 INIT→FAILED，故未抓到。
- **处理办法**：方案 A（2026-12-22，最小且不改 affected 全局语义）。锁内复核 `current.Status==FAILED` 且 `latest.Seq==current.Seq` 时置 `done=true`（PAY16 幂等重入，目标状态已达成），不进 `confirmReread`；`store.go` SQL 与 `affectedOne` 全局语义未改，`ClosePayment`/`MarkPaymentSuccessTx` 无需复核。`fakes_test.go` 对齐 MySQL affected 语义；补 `TestConfirm_FailedRetryIsIdempotent` 与真实 MySQL 集成 `TestIntegration_ConfirmFailedRetryIsIdempotent`（固定 FAILED→FAILED→SUCCESS，断言第二次仍 FAILED、两次 `result=failed` 无 `rejected`、第三次 SUCCESS 仅一次成功事件）。
- **处理结果**：`已回归`（2026-12-23）。真实 MySQL 隔离库集成用例执行通过（`pipeline_exit=0`，testcontainers 独立容器、用后清理）；变异校验移除 `done=true` 转红（报生产 `FailedPrecondition`）、还原转绿；`payment-svc` build + `go test -race` 全绿。E2E 整轮 `pay_deposit_attempts` 无 ≥3、未命中原缺陷分支，回归依据为该集成用例而非 E2E。需求侧已核实（`requirements.md` 端点表 + PAY5①）确为产品缺陷，分级保持 S3。
