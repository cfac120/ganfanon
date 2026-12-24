# E2E-DEF-005　sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见

- **测试批次 / 日期**：阶段 7（核心业务 Journey，批次 s7）／ 2026-12-24（阶段 7 复审 R3 登记；实测依据为 2026-12-22 RunID `s7fyc187cc`）
- **编号**：E2E-DEF-005
- **发现来源**：阶段 7 完成判据 2（核心全链路 Jaeger 覆盖 8 服务 span）的用例 `TestJourney_JaegerCoverage`（`e2e/journey/jaeger_test.go`）。用例文件头自述：trace 头经 Outbox/Kafka 延续、notify-svc 消费侧的 RPC span 出现在触发它的入站请求 trace 下，但**消费 handler 自身不开 span，sourcing-svc 消费侧又没有 RPC**，故 sourcing-svc 只能靠用例补发的同步入站 `GET /api/v1/sourcing/{id}` 覆盖。
- **被测构建**：本地 Compose，8 业务容器镜像 revision `f3588a0`（第四轮 `s7r2f3588a0` 的 53 个证据头部均 `workspace_dirty: false`、`image_matches_workspace: true`）。
- **状态**：`未修复`（登记待裁决；不在 `e2e/` 内改产品）
- **分级**：**S2 候选（待需求负责人确认）**。§1.2 的 S2 含「主要观测链路缺失」——`order.confirmed` → 寻源单生成这一异步段在 Jaeger 完全不可见；反面理由是本阶段判据 2 已由「trace 并集覆盖 + 补发同步入站请求」达成，且阶段 10 的可观测性判据为「trace 覆盖 gateway+≥3 服务」。若需求负责人认定属阶段 10 的观测深度范围，可改判 S3。
- **范围**：① **Kafka 消费侧**（4 个服务、6 个链路头恢复点，本条主因，直接影响阶段 7 判据 2）；② **同族的定时 / leader 任务**（sourcing 截止周期、product 券 cron、order leader、user 供应商快照、三个消费侧的 `processed_events` 清理循环）。两类可分开实施，**消费侧优先**；`pkg/outbox` worker 自身不建 span 属既有设计（发布时注入行内 `trace_context`），不列为缺口。

## 现象

`TestJourney_JaegerCoverage` 的 trace ID 并集覆盖 8 个服务，但其中 `sourcing-svc` 的 span 来自用例在订单到 `SOURCING` 后**补发的同步管理端请求** `GET /api/v1/sourcing/{id}`（`jaeger_test.go` 的「寻源纯异步生成（Kafka 消费独立 trace），补一个真实管理端入站请求 … 使 trace 并集覆盖 sourcing 服务」），而不是寻源单生成这一异步消费段本身。计划判据 2 写的前提「异步段沿 Outbox/Kafka trace 头延续」对 sourcing-svc 不成立。

## 配置事实 / 根因（已读源码）

1. `services/sourcing-svc/internal/consumer/`（`order_consumer.go` / `user_consumer.go` / `shared.go`）**不创建任何 span**：`services/sourcing-svc/internal/` 全目录无 `otelx` / `otel.` / `tracer` 引用，tracer provider 仅在 `services/sourcing-svc/cmd/main.go:60` 由 `otelx.InitTracer` 初始化。
2. 该消费路径**不调用 gRPC**（`internal/consumer/*.go` 无 grpc/Client 引用），因此也没有客户端 span 可挂到上游 trace 下——这与 notify-svc 形成对照：notify-svc 消费侧同样不开 handler span，但其 `ListUsersByIDs` 等 RPC 客户端 span 会出现在触发它的入站请求 trace 下。
3. sourcing-svc 的**同步入站**链路有 span：`services/sourcing-svc/internal/handler/router.go:45` 挂 `otelgin.Middleware(deps.ServiceName, otelgin.WithTracerProvider(deps.TracerProvider))`，故补发的 `GET /api/v1/sourcing/{id}` 能产生 sourcing-svc 的 span。
4. **链路头传播已就位，缺的只是「把父 span 用起来」**：发布端 `pkg/outbox/tracing.go:42` `InjectTraceHeader`（outbox worker / `payment-svc` `internal/service/publisher.go:42` / `product-svc` `internal/event/publisher.go:68`）→ Kafka headers → 消费端 6 处 `outbox.ContextFromTraceHeaders`（`sourcing order_consumer.go:155`、`sourcing user_consumer.go:94`、`product order_consumer.go:151`、`order payment_consumer.go:62`、`order sourcing_consumer.go:66`、`notify processor.go:92`）**已把远端父 span 还原进 ctx**；消费侧只是没有据此 `tracer.Start`。
5. **同族的定时 / leader 任务自身同样不建 span**（`services/*/internal/service`、`internal/order`、`internal/coupon` 下无 tracer 引用）：`services/sourcing-svc/internal/service/cron.go`（`DeadlineCron`，`lock:cron-leader-sourcing`，60s 周期，寻源截止 + `#8` 提醒）、`services/product-svc/internal/coupon/cron.go`（`Cron`，任务 A 每日 00:30 到期提醒 + expired 翻转 / 任务 B 定时发放 / 任务 C 24h 未回流媒体清理，`expiryLimit=1000`）、`services/order-svc/internal/order/leader.go`（`LeaderWorker`：10s 争锁续约 / 1s `RunDueSaga` / 60s `scanStuck` EV8 四档 + PENDING 48h 自动取消 + `media.CleanupExpired`）、`services/user-svc/internal/service/cron.go`（`SupplierSnapshotCron`，`lock:cron-leader-user`），以及三个消费侧的 OB9 清理循环（`order-svc/internal/consumer/shared.go:89-93`、`product-svc/internal/consumer/order_consumer.go:69/196`、`sourcing-svc/internal/consumer/shared.go:63/69`，每小时清 7 天前 `processed_events`）。这些任务的 ctx 来自启动 ctx 或 `context.Background()`（如 `sourcing cron.go:207`），**没有远端父 span**——与消费侧的处置口径不同（见「修复方向」同族小节）。**注意「任务自身无 span」不等于「完全不可见」**：任务调用的被仪表化下游（gRPC / HTTP 客户端）仍会产出 span，只是没有父，形成**孤儿根 trace**（product-svc 定时发放已有实测，见「证据」第四条）；纯 DB 路径的任务在无业务副作用时才是完全不可见。

## 证据（只读 / 运行回执）

- 用例自述与补发请求位置：`e2e/journey/jaeger_test.go` 文件头注释与 `s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/sourcing/" + sr.ID, ...})`。
- 2026-12-22 Jaeger 查询实测：RunID `s7fyc187cc`（证据目录 `tmp/e2e/s7fyc187cc`）。
- **2026-12-24 只读复核（最近整轮 `s7r2f3588a0`）**：按 `tmp/e2e/s7r2f3588a0/TestJourney_JaegerCoverage.requests.jsonl` 取本轮 trace 逐条查 Jaeger `GET /api/traces/<trace_id>`（完整响应，非证据里 2048 字节的截断副本）——触发 `order.confirmed` 的收银台 confirm trace `3091171590e8c2a2276bec7bf5e86f1f`（10 span：gateway / notify-svc / order-svc / payment-svc / user-svc）、下单 trace `0881c765e3f35494c1a4f1b565314ad1`、签章 trace `967c47fe35ac42b6d45410ff3c039d02` **均无 sourcing-svc**；本轮唯一含 sourcing-svc 的 trace `da64cc01ca4e47be735c7d61585f4308` 恰是补发的 `GET /api/v1/sourcing/{id}`（2 span：gateway + sourcing-svc，均为 `GET /api/v1/sourcing/:id`）。
- **2026-12-24 只读实测（同族：定时 / leader 任务；Jaeger `/api/traces?service=<svc>&lookback=6h&limit=3000`，不依赖阶段 12——这些任务常驻运行）**：
  - **product-svc**：`ceramic_trade.user.v1.UserService/ListUserIDsByRole` 客户端 span **274 条、其中 269 条无父（root）**；抽查 18 条时间戳 `14:55:06 → 15:12:06` **严格 60s 间隔**，与 `services/product-svc/internal/coupon/cron.go:57` `taskInterval = 60 * time.Second`、`:116 taskLoop → :282 runScheduledIssues → :303 resolveScheduledRecipients → internal/client/user.go:107 ListUserIDsByRole`（PR14 ①③ 接收人解析）吻合；每条 trace 仅 2 span（product-svc 客户端 + user-svc 服务端）→ **孤儿根 trace**，既无任务边界也无法关联触发原因。
  - **order-svc / sourcing-svc / user-svc**：非探针 span 只有 E2E 轮的业务调用（order：QueryPayment 8 / ContractRender 4 / cancel 2 / Refund 2 …；sourcing：`POST /api/v1/sourcing/:id/bids` 2；user：`ListUserIDsByRole` 333 条**全有父**，是 product 那侧的 server 端），**无父根 span 为 0** → `LeaderWorker`（1s saga / 60s 卡单+媒体清理）、`DeadlineCron`（60s）、`SupplierSnapshotCron` 在这 6h 内**零 span**（纯 DB 路径、无业务副作用）。
  - **notify-svc**：`ListUsersByIDs` 83 条**全有父**（消费侧 RPC 挂在远端 trace 下，与本条主因的对照一致）；`GET /ws/chat` 24 条无父属 WS 握手入站根，正常。
- 源码事实：上述三条 `grep` 结果（`services/sourcing-svc/internal/` 无 otel/tracer 引用；consumer 无 gRPC 调用；`router.go:45` 挂 otelgin）。
- 判据 2 现状：`docs/plans/e2e/02-身份冒烟与业务链路.md` 阶段完成判据 2 与 2026-12-24 追记「判据 2（Jaeger 8 服务 span）的达成口径与缺口登记」。

## 影响

- 寻源单生成（`order.confirmed` → sourcing-svc 消费 → 寻源单 + 邀约快照 + `#7`）这一异步段在 Jaeger 不可检索；跨服务排障时该段只能靠 ES 审计与 DB 只读观察账号定位。
- 阶段 7 判据 2 只能以「并集覆盖 8 服务 + sourcing-svc 由补发同步入站请求覆盖」达成，不构成「异步段 trace 延续」的证据。
- 阶段 10（可观测性）与阶段 12（`./timetravel` 截止后链路）的 trace 覆盖结论须按同一口径核对，不得据此宣称异步消费链路已有 span。
- 定时 / leader 任务触发的业务副作用（寻源截止转评审、`#8` / `#25` 通知、PENDING 48h 自动取消、券 expired 翻转、24h 未回流媒体清理）**在 Jaeger 的可见性分三种**：① 任务自身无 span；② 有被仪表化下游调用的分支以**孤儿根 trace** 出现（product 定时发放实测 269/274 无父），既无任务边界也无法关联触发原因；③ 纯 DB 路径在无业务副作用时**完全不可见**。`04` 阶段 12 的时间推进场景与覆盖台账 D 段的执行证据目前只能靠 DB 只读与 ES 审计。

## 不影响的

- 业务功能与数据正确性：寻源单、邀约快照、`#7` 通知均正常（`TestJourney_SourcingOpenQuotes` 与四轮整轮全绿）。
- 其余 7 个服务的同步入站 span 与 notify-svc 消费侧的 RPC 客户端 span。
- E2E-DEF-001（OTLP scheme）已修复并回归，8 个业务服务的 trace 导出正常。
- `pkg/outbox` worker 自身不建 span 属既有设计（`worker.go:355` 注释「无 span 的写入路径（span-less 消费 / 测试直插）」；发布时注入的是行内 `trace_context`），不列为缺口。

## 修复方向（供裁决，不在 `e2e/` 内改产品）

### 方案 A（推荐）：`pkg/outbox` 加消费 span 原语 + 在 `ProcessedEvents.Process` 内建 span

- **落点**：`pkg/outbox/tracing.go` 新增导出原语（与既有 `TraceContextFromCtx` / `InjectTraceHeader` / `ContextFromTraceHeaders` 同处，w3c propagator 唯一实现不变），并在 `pkg/outbox/consumer.go:264` `ProcessedEvents.Process` 内部 `tracer.Start` 一个 consumer span（`trace.WithSpanKind(trace.SpanKindConsumer)`，属性取 `ProcessParams` 已有的 `Topic` / `ConsumerGroup` / `EventType`）。`semconv` 属 `go.opentelemetry.io/otel v1.44.0` 子包、`sarama v1.50.3` 与 4 个服务对 `pkg` 的依赖均已就位——**无需新增依赖、无 DB / proto / Kafka 契约改动**。
- **服务侧改动**：5 个 `pe.Process(...)` 调用点（`order payment_consumer.go:64` / `order sourcing_consumer.go:68` / `product order_consumer.go:153` / `sourcing order_consumer.go:157` / `sourcing user_consumer.go:95`）**零改动**；`order-svc/internal/consumer/replay.go:48` 的 ops 重放自动覆盖（父 = 运维请求的 otelgin 入站 span）。
- **死信语义不变（落点 A 的关键收益）**：`ProcessParams.TraceContext` 是调用方已算好的入参（如 `sourcing order_consumer.go:180`），span 建在 `Process` 内部**不会**改变 `consumer_dead_letter.trace_context`（仍记远端父）；而 handler 内新写的 outbox 行（`pkg/outbox/types.go:65` `TraceContextFromCtx(ctx)`）父 span 变为消费 span、**trace ID 不变** → 下游消费仍挂同一 trace，只多一层。消费侧 gRPC 客户端 span（如 notify 的 `ListUsersByIDs`）父 span 同理上移一层。
- **notify-svc 需单独处理**（它不用 `Process`，自研 `Processor.Process`，`processor.go:91`）：
  - 死信 `trace_context` 由 `processor.go:146` `TraceContext: traceDocument(ctx)` 写入（`traceDocument` 在 `:208` 调 `TraceContextFromCtx`）。若在 `Process` 顶部建 span 且死信仍用带 span 的 ctx，`services/notify-svc/internal/consumer/processor_test.go` 的 `TestProcessor_DeadLetterStoresDocumentAndTrace` **两个子用例都会红**——`with_traceparent` 用 `require.JSONEq(t, '{"traceparent":"'+tp+'"}', ...)` 断言与入站 traceparent **全等（含 span ID）**，`without_traceparent_is_null` 断言无 traceparent 时为 NULL。
  - 规避：在 `processor.go:92` `ContextFromTraceHeaders` 之后**立刻**取一份 `traceDoc := traceDocument(ctx)` 供死信用，span 只包业务重试段。
- **守卫：仅当远端父有效时才建 span**（`trace.SpanContextFromContext(ctx).IsValid()`）。否则无 traceparent 的消息会新建根 span，使原本 NULL 的 `trace_context` 变成新 trace、并新增孤儿根 trace（`pkg/otelx/otelx.go:115` 未设 `WithSampler` → 默认 `ParentBased(AlwaysSample)`：有父时沿用父的采样决定，不改变既有 trace 的采样）。
- **粒度**：每条**消费消息**一个 span，**不得按收件人建**（`#31` 单条消息可扇出 1964 条 inbox）；一个 span 覆盖 `Process` 的 5 次重试与死信落盘（`defer span.End()` 包住 `Process`），不按 attempt 拆子 span（那要侵入 `RunTx` 闭包）。
- **存储量**：第四轮量级 `sourcing_db.processed_events=893` + `user_db.outbox=1220` → 每轮约 +1~2k span，可忽略。
- **需求回写**：OT2 / OT4 / OB7 与相关 4.x 条目补「消费侧建 consumer span、以消息 W3C trace 头为父、无父不建根 span」。
- **单测**：`pkg/outbox/tracing_test.go` 现有 6 个用例不应受影响（单测无 `InitTracer` → 全局 noop → `TraceContextFromCtx` 仍返回 nil）；新增原语的单测覆盖「有父 → 子 span / 无父 → 不建 span / 死信 `trace_context` 不变」。


### 同族：定时 / leader 任务的 span（可与方案 A 分开实施，建议作第二阶段）

- **现状（2026-12-24 只读实测，见「证据」第四条）**：任务自身无 span；product 定时发放每 60s 产生一条**孤儿根 trace**（269/274 无父），order / sourcing / user 的任务在 6h 内**零 span**。即「任务自身无 span」≠「完全不可见」——取决于该分支是否调用被仪表化的下游。
- **与消费侧的差别**：这些任务**没有远端父 span**（ctx 来自启动 ctx 或 `context.Background()`），所以方案 A 的「无父不建 span」守卫对它们不适用——需要**按任务一次运行建根 span**（每 tick / 每 `RunOnce` 一个），有副作用的处理行再挂子 span（例如 `order leader.go:140` `scanStuck` 逐行 `runCancel`、`product coupon/cron.go` 任务 A 的 `expiryLimit=1000` 批量、sourcing `DeadlineCron.RunOnce`）。
- **影响**：修复后 product 那类孤儿根 trace 会挂到任务根 span 下（不再孤儿、可关联触发原因）；纯 DB 任务从「完全不可见」变为「每 tick 一条任务根 trace」（默认 `AlwaysSample` → 每 tick 一条，属预期）；`processed_events` 清理循环（每小时、无业务副作用）可只建任务级 span 或按需省略。
- **建议**：先做消费侧（方案 A，直接闭合判据 2 与本条主因），定时 / leader 侧作为第二阶段一并实施或另立条目；实施后 `04` 阶段 12 的时间推进场景（`./timetravel` / `./disruptive`）应能提供这些任务的 trace 证据。

## 回归方式

- 修复后重跑 `TestJourney_JaegerCoverage`，并按 trace 并集逐条检索确认 `sourcing-svc` 的 span 出现在**未补发同步请求**的 trace 下（即由 `order.confirmed` 触发的那条 trace）。
- 只读核对命令（不触业务写）：按 `tmp/e2e/<RunID>/TestJourney_JaegerCoverage.requests.jsonl` 收集本轮 trace ID，逐条查 Jaeger `GET /api/traces/<trace_id>`，核对 `processes[*].serviceName` 集合与 span 的父子关系。
- **变异校验**：把消费 span 关掉 → `TestJourney_JaegerCoverage` 应转红（异步段无 sourcing-svc）；补发的 `GET /api/v1/sourcing/{id}` 保留也不影响结论（只是多一条 span），修复后可删。
- **单测口径**：`cd pkg && GOFLAGS=-mod=readonly go build ./... && go test -race -count=1 ./outbox/...`；四个服务各自 `go build ./...` + `go test -race -count=1 ./internal/consumer/...`（notify 的两个死信子用例按方案 A 的规避方式处理）。
- **定时 / leader 侧**：按 `04` 阶段 12 的时间推进用例执行后，核对对应任务的根 span 与子 span（寻源截止转评审、券 expired 翻转、PENDING 48h 自动取消各至少一条）。**现状基线不必等阶段 12**：只读查 Jaeger 即可复核（product 的 60s 孤儿根 trace 应消失，order / sourcing / user 应出现任务根 span）。

## 未确认项

- ~~本轮（`s7r2f3588a0`）未单独复核 Jaeger 查询~~ —— **已复核（2026-12-24，只读）**：见「证据」第三条，本条现象在最近整轮上成立。
- 分级（S2 候选）待需求负责人确认。
- ~~定时 / leader 任务侧未做 Jaeger 实测复核~~ —— **已复核（2026-12-24，只读，6h / `limit=3000`）**：见「证据」第四条——product 定时发放为孤儿根 trace（269/274 无父），order / sourcing / user 任务零 span。任务清单仍按源码枚举（见「配置事实 / 根因」第 5 条），实施前须逐个确认是否需要 span（无业务副作用的清理类可只建任务级 span 或省略）。
- **需阶段 12 才能定的**：要时间推进才触发的分支的 span 形态——寻源截止转评审（回拨 `deadline`）、`#8` 提醒（回拨进 `NOW`～`NOW+2h`）、券到期提醒 + expired 翻转（上海时间 ≥00:30 或重启 product-svc）、PENDING 48h 自动取消（回拨 `created_at`）、24h 未回流媒体清理（回拨）。其中 order 的 `runCancel` 会调 payment / ca gRPC，**预计**为孤儿根客户端 span，属推断、未实测。
- 采样与 Jaeger 存储增量按 `ParentBased(AlwaysSample)` 与第四轮消费量估算，未实测。
- CI 侧未观测（阶段 14）。
