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
- 注册先调 ca-svc 签发证书，再写 user 记录；user 写入失败须 Saga 补偿吊销证书。顺序反了会产生无证书用户。—— §五 (5.1)
- Refresh token rotation：旧 token 被复用 → WARN + 计数器递增；同一用户 5min 内 >3 次过期 token 尝试 → 吊销全部 refresh token + 告警。—— §十三 (13.5)
- 审计日志格式：`[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]` —— §十三 (13.12)
- API 版本化：URL `/api/v1/`，gRPC package + 目录版本化。—— §十三 (13.4)
- Dashboard 聚合部分降级：单服务失败独立报错，不拖垮整个页面。—— §十二 (12.2)
- Outbox 表含 `trace_context` 列，Worker 投递 Kafka 时注入 W3C trace header。—— §十一 (11.2)
- 除纯 gRPC 服务（payment-svc、ca-svc）外，每个服务暴露 `GET /health` 和 `GET /ready`（K8s 探针）。纯 gRPC 服务用 gRPC Health Checking Protocol。—— §十三 (13.1)
- Kafka 消费端幂等：`processed_events` 表 event_id 去重 + 指数退避重试（上限 30s/5 次）+ 重试耗尽 WARN + `kafka_dlq_total` 指标，处理成功手动 commit offset。—— §十一 (11.5)
- Redis key 必须带服务前缀，禁止裸 key。所有 key 必须设 TTL（CA 证书缓存除外）。—— §十三 (13.15)
- 所有 REST 输入必须通过 Gin binding 校验，禁止拼接 SQL，统一参数化查询。—— §十三 (13.6)
- 敏感操作（支付/签章/审批）必须校验权限 + 资源归属。—— §十三 (13.6)
- REST 分页：默认 `page_size=20`，最大 100，超限返回 400；SQL 必须 `LIMIT OFFSET`。
- Gateway 用 `httputil.ReverseProxy` 转发，服务地址从环境变量读取，不做服务发现。—— §二 (2.2)
- Kafka 按服务聚合 topic（每服务一个），按业务实体 ID 分区保证有序。—— §二 (2.3)
- Outbox Worker 使用 `pkg/outbox` 共享框架，4 个服务不各自实现。—— ADR-002 决策 2
- 容器内服务连接地址通过 docker-compose `environment` 覆盖（`mysql` 而非 `localhost`）。—— §十三 (13.9)
- **每服务独立 Database，禁止跨库 JOIN。** 跨服务数据通过冗余字段 + Kafka 事件同步，实时数据通过 gRPC 单次调用。—— §一 (1.3)、§十二
- **前端三件套职责边界：** HTMX 处理服务器交互（表单/分页/筛选），Alpine.js 处理纯客户端 UI 状态（弹窗/下拉/Tab），手写 JS 仅限 WebSocket 和 Web Crypto API。CDN 引入，零构建，无 npm/webpack。—— §一 (1.3)
- **contract-svc 不生成 PDF。** 合同 HTML 模板渲染 + 签章协调，PDF 渲染和签名可视化在浏览器端完成（jsPDF/window.print()）。—— §五 (5.2)、ADR-002 决策 6
- **Kafka 事件须携带 `target_user_ids`，** 由发布方在发布前完成用户解析。notify-svc 仅做路由推送，不反向查询其他服务。—— §七
- **gRPC 嵌套调用必须传播 deadline。** 调下游前取 `time.Until(deadline)` 作为子超时，禁止每个服务各自设固定超时。—— §十一 (11.4)
- **事件命名双轨制：** Outbox 表内 `event_type` 用 PascalCase（`ProductNameChanged`），Kafka topic 用 dot.case（`product.name.changed`），Outbox worker 内做映射。—— §十二 (12.3)
- **分层架构（user-svc 范式）：model 纯领域模型、不依赖 service/store/handler 等上层包（可引用 pkg 共享词汇，见下文服务模板节），store 纯持久化不含业务规则，handler/grpc 入站薄壳只做参数绑定与错误码映射，client 出站适配——业务逻辑与事务编排只允许出现在 service 层。**—— 实施计划 §4.2

## 服务模板与共享基础设施

user-svc 是第一个要素齐全的参考实现，后续服务以它为模板。**权威约定见 `docs/service-template.md`**，本节只列必须遵守的硬规则。核心原则：**服务无关的横切件一律从 pkg 取、不得复制；领域相关的代码留在服务 internal 内。**

### pkg 取用表（禁止自行复制实现）

| 能力 | 位置 |
|---|---|
| REST 身份/角色门禁（`AuthFromHeaders`/`RequireRole`/`CtxUserID`/`CtxUserRole`）、分页参数（`PagingQuery`）、限流 | `pkg/middleware` |
| 角色词汇（7 角色单一事实源，禁散落硬编码 `"sales"` 等字符串） | `pkg/jwtx/roles.go` |
| 地域词汇（国家码 ISO 3166-1 全集 249 / 9 区域 / 语言 ISO 639-1 子集 13） | `pkg/locale` |
| OTel 三件套（`InitTracer`/`InitMeter`/`StartMetricsServer`） | `pkg/otelx` |
| 探针（REST `HealthHandler`/`ReadyHandler`；gRPC `RegisterGRPCHealth`） | `pkg/health` |
| 纯技术测试 helper（`JSONContext`/`QueryContext`/`ObserverLogger`） | `pkg/testutil` |
| 事件投递（Outbox worker/信封）、错误映射、限流、DB/Redis/gRPC 基建 | `pkg/outbox`、`pkg/apperr`、`pkg/db`、`pkg/grpcx` |

补充规则：

- **region_id 入参必须先按 int 值域校验**（`locale.ValidRegionIDInt`）再收窄 int8——int8() 位截断存在绕过（`int8(264)=8` 会命中合法区域）。
- 纯持久化组件归 store 层，含 Redis 实现（如 user-svc 的 `internal/store/token_store.go`——jwtx.TokenStore 实现，不挂 MySQL 聚合接口 `store.Store`）；service 层只做业务编排。
- 服务内引用 pkg 共享词汇时，用常量别名/单行转发保持本包调用方稳定（user-svc `internal/model` 的角色/地域转发层即范式）。

### 服务专项配置（svcConfig 约定）

- 每个服务在 `cmd/config.go` 定义 **`svcConfig` struct + `loadSvcConfig()`**：服务专属 env 的 BindEnv、缺省值、解码（如 base64 master key）全部集中于此，**禁止 `viper.GetString` 散落 main**。
- env 键名与 helm `deployments.yaml` 注入保持一致：统一用 `HTTP_PORT`/`METRICS_PORT`/`DB_NAME`——**纯 gRPC 服务同用 `HTTP_PORT`，勿另造 `GRPC_PORT`**；缺省值与 `values.yaml` 对齐仅供本地裸跑。
- 敏感项（密钥/密码）可入 svcConfig；但**调用方白名单等安全边界是拓扑契约，留代码内，不进 env**。
- 一次性 Job（seed/迁移辅助）用独立 `cmd/<job>/main.go` binary，**禁止主 main 的 `os.Args` 分支**；Dockerfile 与 Makefile 需同步构建（`-o` 目标在多 main 包下必须逐包构建）。
- main.go 只做显式依赖组装与生命周期，**不上 DI 框架**（wire/fx）；关停顺序：主服务 graceful → outbox worker → metrics 最后停。
