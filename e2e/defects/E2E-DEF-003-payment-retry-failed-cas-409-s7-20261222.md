# E2E-DEF-003　支付同单重试连续两次失败时误返 409（FAILED→FAILED 的 affected rows 语义）

- **测试批次 / 日期**：阶段 7（核心业务 Journey，批次 s7，RunID `s7f41045d`）／ 2026-12-22
- **编号**：E2E-DEF-003
- **发现来源**：阶段 7 整轮 `e2e/journey` 运行中 `TestJourney_NotifyInboxOnlyNoFrame` 失败（`notify_test.go:485` 的 `of.PayDepositUntilSuccess(ctx, 20)`）。非本轮 E2E 改动引入：payment-svc 代码与 HEAD `50328ed` 无漂移。
- **被测构建**：本地 Compose，8 业务容器镜像 revision `0e483b7`；HEAD `50328ed`，`git status --porcelain -- services pkg proto` 为空（产品代码无未提交改动）。
- **状态**：`已回归`（2026-12-23 经复审补测确认：真实 MySQL 隔离库 `TestIntegration_ConfirmFailedRetryIsIdempotent` 执行通过，回执 `tmp/e2e/payment-retry-integration.log`，`pipeline_exit=0`）
- **分级**：S3 候选（有规避方式的局部问题：不产生数据损坏 / 重复支付 / 退款 / 越权，资金未动，后续重试仍可成功）。若需求负责人认定「支付重试的响应语义」属核心功能错误，可上调 S2。分级待需求负责人确认。

## 现象

同一支付单、同一 `pay_token` 的第 2 次收银台确认：

| 尝试 | 时刻（UTC） | 决策器 | 响应 |
|---|---|---|---|
| 1 | 09:52:39.090 | 失败（10%） | 200，`status=FAILED`；审计 `confirm_payment result=failed` |
| 2 | 09:52:39.101 | 失败（10%） | **409 `code=40900` "failed precondition"**；审计 `confirm_payment result=rejected` |

按 PAY16，FAILED 非终态、出边仅 →SUCCESS、限本单仍为该 `(order_id, payment_type)` 最大 seq，**同单同 token 重试应继续返回 200 + `status=FAILED`**。E2E helper `PayDepositUntilSuccess` 依计划 §7.3「遇 SUCCESS 停止，其他业务/系统错误立即失败」把 409 视为不可重试而立即失败，用例随即失败。

## 配置事实 / 根因（已读源码）

1. `services/payment-svc/internal/service/confirm.go:93-105`：`s.decide()`（`service.go:123` 的 `defaultDecide` 硬编码 90%/10%，无 env 运行期开关）返回 `ok=false` 时走 `s.confirmFailed(ctx, rec)`。
2. `confirm.go:138-155` `confirmFailed` → `markPaymentLinearized(ctx, rec, "", false)`（`confirm.go:159-188`）：同一事务内先 `FindByPaymentNoForUpdate` 锁当前行、再 `FindLatestForUpdate` 锁同 `(order_id, payment_type)` 最新行；当前行为 `INIT`/`FAILED` 且 `latest.Seq == current.Seq` 时调用 `MarkPaymentFailedTx`；`done=false` 转 `confirmReread`。
3. `services/payment-svc/internal/store/store.go:191-199` `MarkPaymentFailedTx`：
   `UPDATE transactions SET status = 'FAILED' WHERE payment_no = ? AND status IN ('INIT','FAILED')`
4. `store.go:223-229` `affectedOne`：以 `res.RowsAffected() == 1` 判成败。
5. **MySQL 语义**：DSN 未启用 `CLIENT_FOUND_ROWS`（无 `clientFoundRows`）时，`RowsAffected()` 返回**实际改变的行数**而非匹配行数。第 2 次尝试时该行已是 `FAILED`，`SET status='FAILED'` 不改变任何列值 → **affected = 0** → `affectedOne` 返回 `false`。
6. `confirm.go:192-203` `confirmReread`：回读状态非 `SUCCESS`（此处为 `FAILED`）→ 审计 `confirm_payment result=rejected` + `codes.FailedPrecondition`；`pkg/apperr/errors.go:63` 映射为 HTTP 409 `code=40900 "failed precondition"`，与实测响应体逐字一致。

**为什么既有测试没抓到**（三处盲区）：

- `services/payment-svc/internal/service/fakes_test.go:148-158` 的 `fakeStore.MarkPaymentFailedTx` 无论列值是否变化都返回 `true`，不模拟 affected rows 语义；
- `services/payment-svc/internal/store/store_cas_test.go` 用 `go-sqlmock` 直接桩掉 `RowsAffected`（用例「MarkPaymentFailed 命中 INIT/FAILED → true」固定 `rows=1`），同样不覆盖 FAILED→FAILED；
- `services/payment-svc/internal/service/confirm_test.go:164` `TestConfirm_Failed` 只覆盖 INIT→FAILED，无 FAILED→FAILED 重入用例。

## 证据（只读 / 运行回执）

- 运行回执：`tmp/e2e/s7-s7f41045d.json`（`go test -json`，RunID `s7f41045d`）——
  `TestJourney_NotifyInboxOnlyNoFrame` `notify_test.go:485: 定金: 收银台付款（尝试 2）: HTTP status = 409, want 200 (body={"code":40900,"message":"failed precondition","trace_id":"81841e41bdae6f9661cc9bcd29ecbd38"})`。
- 审计三行：`docker logs ceramic-payment-svc --since 2026-12-22T09:50:00Z --until 2026-12-22T09:56:00Z 2>&1 | grep PAY20261222QSEZKAMXDT`
  - `09:52:38.523Z create_payment … result=success`
  - `09:52:39.090Z confirm_payment … result=failed`
  - `09:52:39.101Z confirm_payment … result=rejected`
- 只读观察账号（`e2e_ro_payment`，SELECT-only）查该支付单：`seq=1`、`status=FAILED`、`created_at=2026-12-22 09:52:38.517`、`expire_at=2026-12-22 10:22:38.517`；同 `(order_id, payment_type)` 仅此一行 → **排除** `confirm.go:80-83`「已过期」与 `confirm.go:84-91`「非最新 seq」两条 409 分支，锁定 `confirmReread`。

## 影响

- **契约**：违反 PAY16「FAILED 非终态、可同单同 token 重试」的响应口径——第二次失败应 200 + `status=FAILED`，实际 409。
- **业务**：调用方把 409 理解为「状态冲突、不可重试」，可能放弃重试；实际资金未动、支付单仍可继续重试，语义误导。
- **E2E**：阶段 7 中调用 `PayDepositUntilSuccess` 的 7 处均受影响——`notify_test.go:118` / `notify_test.go:484`、`order_payment_test.go:108` / `order_payment_test.go:154`、`coupon_test.go:190`、`sourcing_test.go:42`、`jaeger_test.go:77`。触发概率 = 10% × 10% = **1%／支付流**；7 处调用点 → 整轮约 **7%**。
- 本轮实测：39 个顶层用例 38 PASS / 1 FAIL / 0 SKIP，仅此一处失败。

## 不影响的

- INIT→FAILED 首次失败正常（列值变化，affected=1）。
- FAILED→SUCCESS 重试成功路径正常（`MarkPaymentSuccessTx` 的 `SET status='SUCCESS', trade_no=?` 必然改变列值，affected=1）。
- `ClosePayment`（`store.go:202-210`，只匹配 `INIT`）与 `MarkPaymentSuccessTx`（`store.go:180-188`）不存在「列值未变化」情形，不受此缺陷影响。
- 关单 / 重开竞态与 `TestIntegration_CloseConfirmRace` 等既有断言不受影响。
- 其余 38 个阶段 7 用例本轮通过。

## 修复方向（供裁决，不在 e2e/ 内改产品）

> 核心：`RowsAffected() == 0` 有两种成因——「CAS 落败（状态被并发改走）」与「列值未变化（幂等重入）」，当前实现把后者误判为前者。

- **方案 A（推荐，最小且不改 affected 全局语义）**：`markPaymentLinearized` 已在同一事务内 `SELECT … FOR UPDATE` 锁定当前行与最新行并复核了状态与 seq，语义已由锁保证，故把 `done` 的判定从「UPDATE 的 affected」改为「锁内复核通过」：
  - `MarkPaymentFailedTx` 的 WHERE 收窄为 `status = 'INIT'`（只在 INIT→FAILED 时要求 affected=1）；
  - 锁内复核发现当前行已是 `FAILED` 且 `latest.Seq == current.Seq` 时，直接按幂等重入返回 `done=true`（PAY16 允许同单重试），不进 `confirmReread`。
  - 优点：不动 `affectedOne` 的全局语义，`ClosePayment` / `MarkPaymentSuccessTx` 无需复核；改动集中在 payment-svc。
- **方案 B（改用匹配行数）**：DSN 加 `clientFoundRows=true`（go-sql-driver/mysql 支持），使 `RowsAffected()` 返回 matched rows。
  - 风险：会改变该连接上**所有** UPDATE 的 affected 语义，凡依赖「affected=0 判 CAS 落败」的语句（`ClosePayment`、`MarkPaymentSuccessTx`、退款、幂等等）都需逐一复核；DSN 变更影响 payment-svc 全部 DB 操作，**不建议全局打开**。
- **方案 C（显式区分两种 0，最保守）**：保留 `affectedOne`，但 `MarkPaymentFailedTx` 返回 `false` 时在同一事务内回读当前行——仍是 `FAILED` 且 seq 仍最新则按幂等重入返回 `done=true`；状态 / seq 已变才走 `confirmReread`。代价是多一次回读。

**测试补强（与方案选择无关，均建议做）**：

1. payment-svc 补**真实 DB**（非 sqlmock / fakeStore）集成用例：同一 `payment_no` 连续两次决策失败，断言第二次 200 + `status=FAILED`、审计 `confirm_payment result=failed`（而非 `rejected`）；并补「FAILED → FAILED → SUCCESS」三连用例。
2. `fakes_test.go` 的 `fakeStore.MarkPaymentFailedTx` 增加「列值未变化返回 false」分支（或加 `affectedRowsStrict` 开关），使 service 层单测能覆盖该路径。
3. `store_cas_test.go` 补「MySQL 列值未变化 → affected=0」的用例说明，避免后续把 `rows=1` 误当作 FAILED→FAILED 的事实。

## 修复实施（2026-12-22，采用方案 A；属产品侧改动，经计划所有者授权，不在 `e2e/` 内）

- `services/payment-svc/internal/service/confirm.go` `markPaymentLinearized`：失败分支在 `MarkPaymentFailedTx` 返回 `done=false` 且 `updateErr == nil` 且锁内复核的 `current.Status == model.StatusFailed` 时，置 `done = true`（PAY16 幂等重入：目标状态已达成，不得转 `confirmReread`）。`store.go` 的 SQL 与 `affectedOne` 全局语义未改，`ClosePayment` / `MarkPaymentSuccessTx` 无需复核。
- `services/payment-svc/internal/service/fakes_test.go`：`fakeStore.MarkPaymentFailedTx` 对齐 MySQL affected rows 语义（列值未变化时回 `false`），使 service 层单测能覆盖该路径。
- `services/payment-svc/internal/service/confirm_test.go`：新增 `TestConfirm_FailedRetryIsIdempotent`（INIT→FAILED 后再失败仍 200 + FAILED，且不得落 `rejected` 审计）。
- 验证：`cd services/payment-svc && GOFLAGS=-mod=readonly go build ./... && go test -race -count=1 ./...` 全绿；**变异校验**：移除 `done = true` 后该用例 RED，报的正是生产的 `rpc error: code = FailedPrecondition desc = payment: payment state changed`，还原后 GREEN。
- 镜像：`docker build --label org.opencontainers.image.revision="$(git rev-parse HEAD)" -f services/payment-svc/Dockerfile -t ganfanon-payment-svc:latest .` 后 `docker compose up -d payment-svc`；容器 digest 由 `sha256:7f2423c2…` 变为 `sha256:8af04155d907…`，revision 标签 `50328ed697ca…`。

## 回归方式

- 单测 / 集成：新增 FAILED→FAILED 用例由 RED 转 GREEN；`cd services/payment-svc && GOFLAGS=-mod=readonly go build ./... && go test -race -count=1 ./...` 通过。
- E2E：重跑阶段 7 整轮（`bash tmp/e2e/run-s7.sh`）；因触发概率约 7%／轮，建议**连续 3 轮全绿**才算回归通过；`TestJourney_NotifyInboxOnlyNoFrame` 及全部 7 处 `PayDepositUntilSuccess` 调用点应稳定通过。
- 观测：payment-svc 审计中，在无并发关单 / 重开的前提下 `confirm_payment result=rejected` 应归零（`docker logs ceramic-payment-svc 2>&1 | grep '"action": "confirm_payment"'` 统计）。

**已得回归结果（连续 3 轮全绿，回归通过）**：重建镜像后跑阶段 7 整轮——① `s7fc1fe74`（2026-12-22）：**39 PASS / 0 FAIL / 0 SKIP**，`TestJourney_NotifyInboxOnlyNoFrame` PASS 43.6s，脱敏扫描 119 文件 6365 行 0 命中（canary 8 值）；② `s7f8170d4`（2026-12-23 09:43–10:07）：**39 PASS / 0 FAIL / 0 SKIP**，该用例 PASS 48.4s，`check_go_test.py` OK，脱敏扫描 119 文件 6215 行 0 命中；③ `s7f6ff795`（2026-12-23 10:32–10:57）：**39 PASS / 0 FAIL / 0 SKIP**，该用例 PASS 49.5s，`check_go_test.py` OK，`scan_evidence.py --self-test` OK，脱敏扫描 119 文件 6255 行 0 命中。三轮均 `cd services/payment-svc && GOFLAGS=-mod=readonly go build ./... && go test -race -count=1 ./...` 全绿，且 `payment-svc` 镜像均为修复后的 `sha256:8af04155d907…`（revision 标签 `50328ed697ca…`）。

## 需求依据确认与同类风险核查（2026-12-23）

**需求侧约定（已核实 → 本条确为产品缺陷，不是文档澄清）**

- `docs/superpowers/requirements.md:1081`（REST 端点表 `POST /api/v1/cashier/{payment_no}/confirm` 行）：「**响应 `{payment_no, status}`**（`status` ∈ `SUCCESS` / `FAILED`；PAY6 模拟 90% 成功 / 10% 失败，**`FAILED` 为非终态、可对同一 `payment_no` 重试本端点，PAY16**）；**成功码 200**」。
- `docs/superpowers/requirements/4.4-payment-svc.md` PAY5 ①：「值存在且为**终态**（`SUCCESS` / `CLOSED` / `REFUNDED`——**不含 `FAILED`**：PAY6 / PAY16 定义 FAILED 为非终态、同一支付单可重试扣款，故 FAILED 既不写缓存也不在此短路）」。
- **结论**：需求明确规定「连续两次 FAILED」仍应 **200 + `{payment_no, status: FAILED}`** 并允许继续重试；实现回 `40900 failed precondition` 与需求不符，**确认为产品缺陷**（原「若需求确为 409 则改判文档澄清」的分支不成立）。**分级保持 S3 不动。**

**同类风险核查（payment-svc 全仓写语句）**

非测试代码共 4 条 `UPDATE`，均经 `affectedOne`（`RowsAffected() == 1`）判 CAS；`InsertRefund` 走 `db.InsertRow` 并返回 `error`、不经 `affectedOne`；全仓无 `INSERT … ON DUPLICATE KEY UPDATE` / `DELETE`。逐条判定「列值未变化」可能：

| 语句 | WHERE 现值 | 目标值 | 列值未变化可能 |
|---|---|---|---|
| `SET status='SUCCESS', trade_no=?` | `IN ('INIT','FAILED')` | `SUCCESS` | **无**（目标值必异于现值） |
| `SET status='FAILED'` | `IN ('INIT','FAILED')` | `FAILED` | **有**（现值已 FAILED 时）→ **本条，已按方案 A 修复** |
| `SET status='CLOSED'` | `= 'INIT'` | `CLOSED` | **无** |
| `SET status='REFUNDED'` | `= 'SUCCESS'` | `REFUNDED` | **无** |

**结论**：payment-svc 内**无其他需修的同类 UPDATE**，本条为唯一命中。

## 未确认项

- ~~需求侧是否另有约定「FAILED 重试返回 409」~~ —— **已核实（2026-12-23）**：需求明确 200 + `status=FAILED`，**确认为产品缺陷**（见上「需求依据确认与同类风险核查」）。
- ~~`services/payment-svc` 是否还有其他依赖 `RowsAffected() == 0` 判 CAS 落败、且存在「列值未变化」可能的 UPDATE~~ —— **已核查（2026-12-23）**：4 条 UPDATE 逐条判定，仅本条命中，**无其他需修项**。
- CI 侧未观测（阶段 14）。
- 分级（S3 候选）待需求负责人确认。

## 复审后回归补测（2026-12-23）

复审发现 §“已得回归结果”的三轮虽都是 39 PASS，但 `pay_deposit_attempts` 记录均无 `attempts≥3`，因此没有覆盖“第 2 次仍为 FAILED”的原缺陷触发条件。本条状态由 `已回归` 回退为 `待回归`。

已新增真实 MySQL 集成用例 `TestIntegration_ConfirmFailedRetryIsIdempotent`（`services/payment-svc/internal/integration/confirm_retry_integration_test.go`），固定决策序列 `FAILED → FAILED → SUCCESS`，断言第二次仍返回 `FAILED`、两次失败审计均为 `result=failed` 且无 `rejected`、第三次 `SUCCESS` 且仅一次成功事件。待真实环境执行通过并附同 commit 输出后再恢复 `已回归`。

复核命令：`cd services/payment-svc && go test -tags=integration -count=1 -run '^TestIntegration_ConfirmFailedRetryIsIdempotent$' ./internal/integration`。

**实测结果（2026-12-23）**：同一命令以 `go test -tags=integration -count=1 -v` 执行通过（两次完整运行均 PASS；用于留档的第二次 RunID `payment-retry-20261223T090428Z`），用例耗时 11.74s，包耗时 11.774s，`pipeline_exit=0`。证据文件前三行记录 commit `11c2c59cde5ec3dc5809e2cb42a3b47c4cff760e` 与 `workspace_dirty=true`，文件为 `tmp/e2e/payment-retry-integration.log`。该测试使用 testcontainers 独立 MySQL/Redis 容器和临时数据库并在结束后清理，未清空共享业务库。据此状态恢复为 `已回归`。

## 复核更正（2026-12-24，阶段 7 复审）

只更正两处与现状不符的指引，结论与状态不变。

- **回归入口路径**：§回归方式写的 `bash tmp/e2e/run-s7.sh` 是未入库的本地副本路径。入库入口是 `E2E_ENV_FILE=<本地环境脚本> bash e2e/tools/run_s7.sh`（journey 整轮 + `check_go_test.py` 守卫 + canary 脱敏扫描），完整套件为 `make e2e`。
- **调用点数目**：§回归方式「全部 7 处 `PayDepositUntilSuccess` 调用点」是 2026-12-22 的计数。2026-12-24 复核为 `journey` 8 处（`order_payment_test.go` 2、`notify_test.go` 2，`coupon_test.go` / `jaeger_test.go` / `order_pay_test.go` / `sourcing_test.go` 各 1）与 `timetravel` 1 处。

## E2E 侧尝试数观察（2026-12-24，阶段 7 复审 R2）

复核轮 `s7r2b0d78e35`（commit `0d78e35`，完整 `make e2e`）的 `pay_deposit_attempts` 共 8 条：`attempts=1` 6 条、`attempts=2` 2 条，无 ≥3。`attempts=2` 是一次 FAILED 后同单同 token 重试成功（200 + `FAILED`，随后 200 + `SUCCESS`），不覆盖「第 2 次仍为 FAILED」的原缺陷分支（需 ≥3 次尝试）。结论不变：E2E 不构成本缺陷的回归证据，回归依据仍是 `TestIntegration_ConfirmFailedRetryIsIdempotent`；状态维持 `已回归`。
