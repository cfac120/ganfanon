# E2E-DEF-005　sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见

- **测试批次 / 日期**：阶段 7（核心业务 Journey，批次 s7）／ 2026-12-24（阶段 7 复审 R3 登记；实测依据为 2026-12-22 RunID `s7fyc187cc`）
- **编号**：E2E-DEF-005
- **发现来源**：阶段 7 完成判据 2（核心全链路 Jaeger 覆盖 8 服务 span）的用例 `TestJourney_JaegerCoverage`（`e2e/journey/jaeger_test.go`）。用例文件头自述：trace 头经 Outbox/Kafka 延续、notify-svc 消费侧的 RPC span 出现在触发它的入站请求 trace 下，但**消费 handler 自身不开 span，sourcing-svc 消费侧又没有 RPC**，故 sourcing-svc 只能靠用例补发的同步入站 `GET /api/v1/sourcing/{id}` 覆盖。
- **被测构建**：本地 Compose，8 业务容器镜像 revision `f3588a0`（第四轮 `s7r2f3588a0` 的 53 个证据头部均 `workspace_dirty: false`、`image_matches_workspace: true`）。
- **状态**：`已回归`（2026-12-25，RunID `s7def005`；本条仅覆盖消费侧，定时 / leader 同族事项已拆至 E2E-DEF-006）
- **分级**：**S2 候选（待需求负责人确认）**。§1.2 的 S2 含「主要观测链路缺失」——`order.confirmed` → 寻源单生成这一异步段在 Jaeger 完全不可见；反面理由是本阶段判据 2 已由「trace 并集覆盖 + 补发同步入站请求」达成，且阶段 10 的可观测性判据为「trace 覆盖 gateway+≥3 服务」。若需求负责人认定属阶段 10 的观测深度范围，可改判 S3。
- **范围**：**Kafka 消费侧**（4 个服务、6 个链路头恢复点，直接影响阶段 7 判据 2）。定时 / leader 同族任务已拆至 [E2E-DEF-006](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)；`pkg/outbox` worker 自身不建 span 属既有设计（发布时注入行内 `trace_context`），不列为缺口。

## 现象

`TestJourney_JaegerCoverage` 的 trace ID 并集覆盖 8 个服务，但其中 `sourcing-svc` 的 span 来自用例在订单到 `SOURCING` 后**补发的同步管理端请求** `GET /api/v1/sourcing/{id}`（`jaeger_test.go` 的「寻源纯异步生成（Kafka 消费独立 trace），补一个真实管理端入站请求 … 使 trace 并集覆盖 sourcing 服务」），而不是寻源单生成这一异步消费段本身。计划判据 2 写的前提「异步段沿 Outbox/Kafka trace 头延续」对 sourcing-svc 不成立。

## 配置事实 / 根因（已读源码）

1. `services/sourcing-svc/internal/consumer/`（`order_consumer.go` / `user_consumer.go` / `shared.go`）**不创建任何 span**：`services/sourcing-svc/internal/` 全目录无 `otelx` / `otel.` / `tracer` 引用，tracer provider 仅在 `services/sourcing-svc/cmd/main.go:60` 由 `otelx.InitTracer` 初始化。
2. 该消费路径**不调用 gRPC**（`internal/consumer/*.go` 无 grpc/Client 引用），因此也没有客户端 span 可挂到上游 trace 下——这与 notify-svc 形成对照：notify-svc 消费侧同样不开 handler span，但其 `ListUsersByIDs` 等 RPC 客户端 span 会出现在触发它的入站请求 trace 下。
3. sourcing-svc 的**同步入站**链路有 span：`services/sourcing-svc/internal/handler/router.go:45` 挂 `otelgin.Middleware(deps.ServiceName, otelgin.WithTracerProvider(deps.TracerProvider))`，故补发的 `GET /api/v1/sourcing/{id}` 能产生 sourcing-svc 的 span。
4. **链路头传播已就位，缺的只是「把父 span 用起来」**：发布端 `pkg/outbox/tracing.go:42` `InjectTraceHeader`（outbox worker / `payment-svc` `internal/service/publisher.go:42` / `product-svc` `internal/event/publisher.go:68`）→ Kafka headers → 消费端 6 处 `outbox.ContextFromTraceHeaders`（`sourcing order_consumer.go:155`、`sourcing user_consumer.go:94`、`product order_consumer.go:151`、`order payment_consumer.go:62`、`order sourcing_consumer.go:66`、`notify processor.go:92`）**已把远端父 span 还原进 ctx**；消费侧只是没有据此 `tracer.Start`。

## 证据（只读 / 运行回执）

- 用例自述与补发请求位置：`e2e/journey/jaeger_test.go` 文件头注释与 `s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/sourcing/" + sr.ID, ...})`。
- 2026-12-22 Jaeger 查询实测：RunID `s7fyc187cc`（证据目录 `tmp/e2e/s7fyc187cc`）。
- **2026-12-24 只读复核（最近整轮 `s7r2f3588a0`）**：按 `tmp/e2e/s7r2f3588a0/TestJourney_JaegerCoverage.requests.jsonl` 取本轮 trace 逐条查 Jaeger `GET /api/traces/<trace_id>`（完整响应，非证据里 2048 字节的截断副本）——触发 `order.confirmed` 的收银台 confirm trace `3091171590e8c2a2276bec7bf5e86f1f`（10 span：gateway / notify-svc / order-svc / payment-svc / user-svc）、下单 trace `0881c765e3f35494c1a4f1b565314ad1`、签章 trace `967c47fe35ac42b6d45410ff3c039d02` **均无 sourcing-svc**；本轮唯一含 sourcing-svc 的 trace `da64cc01ca4e47be735c7d61585f4308` 恰是补发的 `GET /api/v1/sourcing/{id}`（2 span：gateway + sourcing-svc，均为 `GET /api/v1/sourcing/:id`）。
- **notify-svc 对照（2026-12-24，只读）**：`ListUsersByIDs` 83 条全有父，消费侧 RPC 挂在远端 trace 下，证明链路头传播可用；sourcing 缺的是本地消费及 DB 段的 span。
- 源码事实：上述三条 `grep` 结果（`services/sourcing-svc/internal/` 无 otel/tracer 引用；consumer 无 gRPC 调用；`router.go:45` 挂 otelgin）。
- 判据 2 现状：`docs/plans/e2e/02-身份冒烟与业务链路.md` 阶段完成判据 2 与 2026-12-24 追记「判据 2（Jaeger 8 服务 span）的达成口径与缺口登记」。

## 影响

- 寻源单生成（`order.confirmed` → sourcing-svc 消费 → 寻源单 + 邀约快照 + `#7`）这一异步段在 Jaeger 不可检索；跨服务排障时该段只能靠 ES 审计与 DB 只读观察账号定位。
- 阶段 7 判据 2 只能以「并集覆盖 8 服务 + sourcing-svc 由补发同步入站请求覆盖」达成，不构成「异步段 trace 延续」的证据。
- 阶段 10（可观测性）与阶段 12（`./timetravel` 截止后链路）的 trace 覆盖结论须按同一口径核对，不得据此宣称异步消费链路已有 span。

## 不影响的

- 业务功能与数据正确性：寻源单、邀约快照、`#7` 通知均正常（`TestJourney_SourcingOpenQuotes` 与四轮整轮全绿）。
- 其余 7 个服务的同步入站 span 与 notify-svc 消费侧的 RPC 客户端 span。
- E2E-DEF-001（OTLP scheme）已修复并回归，8 个业务服务的 trace 导出正常。
- `pkg/outbox` worker 自身不建 span 属既有设计（`worker.go:355` 注释「无 span 的写入路径（span-less 消费 / 测试直插）」；发布时注入的是行内 `trace_context`），不列为缺口。

## 修复方向（供裁决，不在 `e2e/` 内改产品）

### 方案 A（推荐，2026-12-25 已实施）：`pkg/outbox` 加消费 span 原语 + 在 `ProcessedEvents.Process` 内建 span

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


## 修复与回归记录（2026-12-25）

- `pkg/outbox` 新增 `StartConsumerSpan`：有有效父上下文时创建 `<topic> process` / `SpanKindConsumer`，带 Kafka destination、consumer group、operation 与 event type 属性；无父不新建根 trace。`ProcessedEvents.Process` 的去重、重试、终态与 Commit 共用一个 span，重试耗尽即使返回 nil 也将 span 置为 Error。
- notify 在 `Processor.Process` 内复用同一原语，并在建 span 前保存 `traceDoc` 供死信使用；MySQL 五个 `pe.Process` 调用点无需改动，order 运维重放由本地 HTTP 父 span 自动覆盖。
- `TestJourney_JaegerCoverage` 已删除补发的同步 GET：由 `PayDepositResult.TraceID` 锁定成功的 cashier confirm 请求，定向断言该 trace 内 `sourcing-svc` / `sourcing-svc-order` / `order.confirmed` 的 consumer span，再保留原 8 服务并集断言。
- 真实 SDK 单测覆盖远端 / 本地父、无父不建根 span、handler 内 Outbox 父级下移、重试共用一个 span，以及 MySQL / notify 死信 traceparent 不变。
- 验证通过：`pkg`（含 `GOWORK=off`）与 order / product / sourcing / notify 四个服务的构建、consumer `-race` 单测；E2E testkit 单测、`go build ./...`、`go vet ./...`。
- 完整 Journey：RunID `s7def005`，39 个顶层用例通过、0 失败、0 跳过；`TestJourney_JaegerCoverage` 27.84s 通过。证据脱敏扫描 161 个文件、7963 行、0 命中。定时 / leader 同族项不在本次消费侧修复内，已拆至 [E2E-DEF-006](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)，任务清单与 trace 判据见 `docs/plans/e2e/04-时间故障台账与门禁.md` 阶段 12.3。

## 回归方式

- 重跑 `TestJourney_JaegerCoverage`：用例从本轮请求证据锁定成功的 cashier confirm trace，并轮询至其中出现 `sourcing-svc` 的 `order.confirmed` consumer span；同步 GET 或其他 sourcing 消费消息均不能满足该断言。
- 只读核对命令（不触业务写）：按 `tmp/e2e/<RunID>/TestJourney_JaegerCoverage.requests.jsonl` 收集本轮 trace ID，逐条查 Jaeger `GET /api/traces/<trace_id>`，核对 `processes[*].serviceName` 集合与 span 的父子关系。
- **变异校验**：关闭 sourcing 的 `order.confirmed` consumer span → 定向断言应转红；其他 trace 的同步入站或供应商副本消费 span 不影响结论。
- **单测口径**：`cd pkg && GOFLAGS=-mod=readonly go build ./... && go test -race -count=1 ./outbox/...`（另已验证 `GOWORK=off`）；四个服务各自 `go build ./...` + `go test -race -count=1 ./internal/consumer/...`（notify 两个死信子用例已在真实 SDK 下运行）。

## 未确认项

- ~~本轮（`s7r2f3588a0`）未单独复核 Jaeger 查询~~ —— **已复核（2026-12-24，只读）**：见「证据」第三条，本条现象在最近整轮上成立。
- 分级（S2 候选）待需求负责人确认。
- 采样与 Jaeger 存储增量按 `ParentBased(AlwaysSample)` 与第四轮消费量估算，未实测。
- CI 侧未观测（阶段 14）。
