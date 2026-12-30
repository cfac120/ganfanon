# E2E-DEF-005　sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见

- **编号**：E2E-DEF-005｜**状态**：`已回归`（S2 候选，分级待需求负责人确认）｜**批次**：阶段 7 复审 R3／2026-12-24

> 已回归条目，按登记口径缩减为五字段；原完整登记与运行证据已按计划所有者决定清理（2026-12-29）。本条仅覆盖 Kafka 消费侧；定时/leader 同族事项见 [E2E-DEF-006](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)（未回归）。

- **问题**：`order.confirmed` → 寻源单生成这一异步消费段在 Jaeger 完全不可见。`TestJourney_JaegerCoverage` 的 trace 并集虽覆盖 8 服务，但 `sourcing-svc` 的 span 来自用例补发的同步入站 `GET /api/v1/sourcing/{id}`，而非异步消费段本身；计划判据 2「异步段沿 Outbox/Kafka trace 头延续」对 sourcing-svc 不成立。跨服务排障时该段只能靠 ES 审计与 DB 只读观察账号定位。
- **来源**：阶段 7 完成判据 2（核心全链路 Jaeger 覆盖 8 服务 span）用例 `TestJourney_JaegerCoverage`（`e2e/journey/jaeger_test.go`）；2026-12-22 Jaeger 查询实测（RunID `s7fyc187cc`），2026-12-24 只读复核最近整轮 `s7r2f3588a0`（confirm/下单/签章三条 trace 均无 sourcing-svc，唯一含它的是补发的同步 GET）。
- **根因**：`services/sourcing-svc/internal/` 全目录无 otel/tracer 引用（tracer provider 仅在 `cmd/main.go` 初始化），消费路径不创建 span 且不调用 gRPC（无客户端 span 可挂上游 trace）；同步入站由 `internal/handler/router.go` 的 `otelgin.Middleware` 产生 span。链路头传播已就位——发布端 `InjectTraceHeader` → Kafka headers → 消费端 6 处 `outbox.ContextFromTraceHeaders` 已还原远端父 span，缺的只是据此 `tracer.Start`。
- **处理办法**：方案 A（2026-12-25）。`pkg/outbox` 新增 `StartConsumerSpan`：仅当远端父有效（`SpanContext.IsValid()`）时建 `<topic> process`／`SpanKindConsumer` span（带 Kafka destination/consumer group/operation/event type 属性），无父不新建根 trace；`ProcessedEvents.Process` 内建 span 包住去重/重试/终态/Commit，重试耗尽置 Error。notify 自研 `Processor.Process` 复用同一原语，并在建 span 前保存 `traceDoc` 供死信使用（保 `consumer_dead_letter.trace_context` 的 traceparent 不变）；MySQL 五个 `pe.Process` 调用点零改动，order 运维重放由本地 HTTP 父 span 自动覆盖。E2E 删除补发同步 GET，改由 `PayDepositResult.TraceID` 锁定成功的 cashier confirm trace、定向断言其中 sourcing-svc 的 `order.confirmed` consumer span，再保留 8 服务并集断言。需求 OT2/OT4/OB7 回写「消费侧建 consumer span、以消息 W3C trace 头为父、无父不建根 span」。
- **处理结果**：`已回归`（2026-12-25，RunID `s7def005`）。完整 Journey 39/39 PASS、`TestJourney_JaegerCoverage` 27.84s；`pkg`（含 `GOWORK=off`）与 order/product/sourcing/notify 四服务 build、consumer `-race` 单测通过（覆盖远端/本地父、无父不建根、handler 内 Outbox 父级下移、重试共用一个 span、MySQL/notify 死信 traceparent 不变）。`pkg/outbox` worker 自身不建 span 属既有设计（发布时注入行内 `trace_context`），不列为缺口。
