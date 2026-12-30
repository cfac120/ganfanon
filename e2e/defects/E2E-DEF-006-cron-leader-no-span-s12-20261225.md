# E2E-DEF-006　定时 / leader 任务自身不开 span，后台业务段缺少任务边界

- **测试批次 / 日期**：阶段 12 登记／2026-12-25；由 E2E-DEF-005 的同族范围拆出，历史实测为 2026-12-24。
- **编号**：E2E-DEF-006。
- **发现来源**：E2E-DEF-005 源码复核与 Jaeger 只读实测；执行任务与证据判据见 `docs/plans/e2e/04-时间故障台账与门禁.md` 阶段 12.3。
- **被测构建**：历史基线为本地 Compose 8 业务容器镜像 revision `f3588a0`（RunID `s7r2f3588a0`）。
- **状态**：**`待阶段12取得证据后再修复`**。既有 Jaeger 数据只作为基线；阶段 12 覆盖时间推进业务分支并归档基线证据前，不进入产品修复。
- **分级**：**S3 候选（待需求负责人确认）**，属阶段 10 / 12 的后台任务可观测深度；业务功能与数据正确性不受影响。
- **范围**：sourcing 截止周期、product 券 cron、order leader、user 供应商快照，以及 order / product / sourcing 三侧 `processed_events` 清理循环。消费侧 consumer span 已由 E2E-DEF-005 修复；`pkg/outbox` worker 发布时注入行内 `trace_context`，不列为本条缺口。

## 现象

定时 / leader 任务自身不创建 span，其业务可见性分三种：

1. 任务没有表示执行边界的根 span，无法直接回答任务何时运行、耗时多少、因何触发。
2. 调用被仪表化下游的分支会产生**孤儿根 trace**。下游 gRPC / HTTP span 没有任务父级，无法关联对应的 cron / leader 运行。
3. 纯 DB 路径在没有业务副作用或下游调用时完全不可见，只能依赖 DB 只读证据与 ES 审计。

## 代码事实 / 根因


以下任务的 ctx 来自启动 ctx 或 `context.Background()`，没有远端父 span；任务实现自身未调用 tracer：

- `services/sourcing-svc/internal/service/cron.go`：`DeadlineCron`，`lock:cron-leader-sourcing`，60s 周期，负责 `#8` 提醒与截止转评审。
- `services/product-svc/internal/coupon/cron.go`：任务 A 每日 00:30 到期提醒 + `FlipExpired`（`expiryLimit=1000`）；任务 B 每 60s 定时发放；任务 C 每 60s 清理 24h 未回流媒体。
- `services/order-svc/internal/order/leader.go`：`LeaderWorker`，10s 争锁续约、1s `RunDueSaga`、60s `scanStuck`（EV8 四档 + PENDING 48h 自动取消）与 `media.CleanupExpired`。
- `services/user-svc/internal/service/cron.go`：`SupplierSnapshotCron`，`lock:cron-leader-user`，60s 检查，每日 00:00 实际执行全量快照。
- OB9 `processed_events` 清理：`order-svc/internal/consumer/shared.go`、`product-svc/internal/consumer/order_consumer.go`、`sourcing-svc/internal/consumer/shared.go`，均每小时清理 7 天前记录；sourcing 两个 consumer 共用同一清理实现，不是两项独立业务清理。

消费侧的「无有效父就不建根 span」守卫不适用于这些任务：它们本来就没有上游父级，需要按实际任务运行建立根 span。

## 历史基线证据（2026-12-24，只读）

查询 Jaeger `/api/traces?service=<svc>&lookback=6h&limit=3000`：

- **product-svc**：`ceramic_trade.user.v1.UserService/ListUserIDsByRole` 客户端 span 274 条，其中 269 条无父；抽查 18 条时间戳 `14:55:06 → 15:12:06` 为严格 60s 间隔，与 `coupon/cron.go` 的 `taskInterval`、`runScheduledIssues`、`resolveScheduledRecipients` 调用链吻合。每条 trace 仅 product 客户端与 user 服务端两个 span，形成孤儿根 trace。
- **order-svc / sourcing-svc / user-svc**：未发现对应任务自身的根 span。user 的 `ListUserIDsByRole` 333 条全有父，是 product 侧调用的 server span，不是 user 快照任务 span。
- **notify-svc**：`ListUsersByIDs` 83 条全有父，属于当时消费消息恢复出的远端 trace，不是定时任务边界。

这些证据已证明常驻循环的基线形态，但尚未覆盖阶段 12 时间推进后的具体业务分支，不能替代本条的执行取证。

## 影响

- 寻源截止转评审、`#8` / `#25` 通知、PENDING 48h 自动取消、券 expired 翻转、定时发券、供应商全量快照与 24h 媒体清理缺少可关联的任务 trace。
- product 定时发放的 user-svc 调用以孤儿根 trace 出现，不能关联触发任务。
- 阶段 12 时间推进场景与覆盖台账 D 段目前只能凭 DB / ES 证明业务结果，不能据此宣称后台任务 trace 已覆盖。

## 阶段 12 取证与修复顺序

1. **先取基线**：按阶段 12.3 的任务清单执行对应 `./timetravel` / `./disruptive` / 长时运行场景，保存 RunID、业务 ID、任务 tick、Jaeger 查询位置及当前父子关系。重点确认时间推进分支的任务零 span、product 孤儿根 trace，以及 order `runCancel` 的实际形态。
2. **再定实现口径**：逐项裁定任务粒度、空轮次与未持锁检查是否省略、OB9 清理是否豁免，并记录 OT6 全量采样下的任务 / 子 span 数量与存储量级。
3. **基线归档后实施修复**：在基线证据与实现口径齐全前不改产品代码。
4. **同场景回归**：重跑对应阶段 12 场景，保存修复前后的对照 trace，完成判据以阶段 12.3 为准。

## 修复方向（待基线证据齐备后执行）

- 每次实际任务运行建立一个根 span，使用稳定的任务名，并记录 RunID / 业务 ID 等关联属性；未持锁检查和空轮次是否省略按第 2 步裁定。
- 对有意义的业务操作或批次建立子 span：例如 order 自动取消的订单级 `runCancel`、sourcing 的提醒 / 截止轮次、product 的批次处理。payment / ca / user gRPC 与 Outbox 下游 consumer span 应归入同一任务 trace。
- 不按收件人、券、通知或 DB 行机械创建无界子 span；`expiryLimit=1000` 是批次上限，order 的 1s Saga tick 也不能按零成本处理。
- OB9 清理可选择任务级 span 或明确豁免；豁免必须保留 DB 删除证据和理由，不得按删除行建 span。
- 修复后 product 的 `ListUserIDsByRole` 等客户端 span 应挂到定时发放任务根 span 下，不再以无任务父级的孤儿根 trace 出现。

## 回归判据

- 阶段 12.3 六类任务逐项有裁定、基线和修复后执行记录；需建 span 的任务附任务根 span、业务子 span / 下游调用的 trace ID 与父子关系。
- 寻源截止转评审、券 expired 翻转、PENDING 48h 自动取消、定时发券、供应商快照与媒体清理至少各有一条对应任务 trace；`#8` / `#25` / `#26` 等下游消费沿同一 trace 延续。
- 双副本场景只由实际持锁并执行的一方产生该次业务任务 span，不重复。
- OB9 清理如选择豁免，须登记理由及三库 DB 删除证据；只查 `serviceName` 或只看到下游 gRPC / notify span 不算任务已覆盖。

## 未确认项

- 历史 `269/274` 与 6h 零 span 计数需在阶段 12 基线轮重新核对，不能直接当作新轮次结果。
- order `runCancel` 会调用 payment / ca gRPC，当前预计为孤儿根客户端 span，仍待时间推进实测。
- 寻源截止转评审、`#8`、PR10 到期提醒与 expired 翻转、PENDING 48h 自动取消、24h 媒体清理的实际 span 形态，须由对应时间推进分支确认。
- 采样与 Jaeger 存储增量未实测；CI 侧证据归阶段 14。
