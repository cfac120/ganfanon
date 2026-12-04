# CLAUDE.md

CeramicTrade — 陶瓷餐具外贸管理系统。Go monorepo，**8 个微服务**（gateway / user-svc / product-svc〔含优惠券模块〕/ order-svc / sourcing-svc / payment-svc / ca-svc〔CA + 合同双模块〕/ notify-svc），gRPC + Kafka 事件驱动；**6 个 MySQL 库 + 1 个 MongoDB**（notify-svc）。

**口径基线：** 8 服务 / 6 角色（customer·sales·inspector·admin·senior_admin·supplier）/ 10 订单状态（无草稿态）/ 19 条通知（WS 仅 5 条）/ 5 个 Kafka topic / **议价唯一路径为优惠券**（无改价、无审批链路）/ **供应商公开自助注册 + 管理审核** / 无评价域 / 无库存概念（下单后排产）。

## 权威源与文档地图

- **唯一事实源 = 需求文档**：`docs/superpowers/requirements.md`（主文件）+ `requirements/4.x-*.md`（7 个服务件）+ `requirements-frontend.md`（前端三端）。
- 与 `ganfanon.md`（方案 v4.6）冲突 → **以需求文档为准**（除非需求明显错误）；**粒度差异不动方案文档**。`docs/superpowers/plans/` 为历史产物、不作依据。
- 改法：**服务细节改 `requirements/4.x-*.md`；跨服务口径（§一 / §二 / §三 / §九）改主文件；前端页面与交互改 `requirements-frontend.md`。**
- 写入边界：方案只写"做什么 + 为什么"；Redis key/TTL、超时重试熔断数值、表结构、env、端点、事件 payload、指标阈值、部署网络一律写需求文档——**同一口径只允许一处权威源**，另一处写"以 X 为权威源"。

| 想查什么 | 去哪 |
|---|---|
| 目录 / 编号段 / 快速定位 | `requirements-index.md`（**先查索引，禁止全量通读**） |
| 全局约束与附表（Redis key / env / 指标 / 审计 / gRPC 弹性 / 必测场景） | 主文件 §一 GC1–GC56 |
| 同步 gRPC / 异步 Kafka / 共享包 / 构建顺序 / 调用方标识 | 主文件 §二 / §三 |
| 服务细节（4.1 user … 4.8 notify） | `requirements/4.x-*.md` |
| gateway、后端必须满足的前端契约 | 主文件 §五 / §六 |
| 部署与目录布局 | 主文件 §七 / §八 |
| REST 端点（**120** 行，唯一定义处；计数以 `doclint` H4 实测为准，勿在本文件维护第二份） | 主文件 §九 |

**编号纪律：** 缺号**封存不复用、不重编号**；删除条目一律"留号 + 标注原因"；引用方案事件编号须带「方案」前缀（如 方案 SE9）。
**机械门禁：** 每次改完需求文档跑 `python3 scripts/review/doclint.py`——退出码 0（定义 / 撞号 / 悬空引用 / 表格列数 / 裸竖线 / 缺号台账 / SE# 前缀 + H 段交叉不变量）才算通过。改完端点或 OpenAPI 注解另跑 `make swag && python3 scripts/review/openapi_diff.py docs/api/openapi.json`——§九 端点总表 ↔ 聚合 OpenAPI **双向差集为空**才算通过（P8；排除项与 `{service}` 展开规则以脚本为准）。

## 工作原则（全过程）

**角色模式：** 师父带徒弟。每阶段循环：讲解目标与原理 → 给出详细步骤 → 实现 → 审查 → 修改 → 确认通过。

**任务展开（四步）：** **Why**（为什么在此位置）/ **What**（做什么、产出什么）/ **How**（知识点与设计要点）/ **Steps**（2–5 分钟/步的粒度）。

**开发纪律：** TDD（先测试后实现）；**提交节奏 = 整个模块全部实现且测试通过后再 `git commit`**（新项目无需逐步提交）；审查 Checklist（正确性 / Go 惯用法 / 测试覆盖 / 安全 / 结构）。**并发竞态与自愈类场景为必测强制项**（GC32 附表）。

## 关键设计规则

违反即产生 bug 或架构错误。**细节一律以所标需求编号为准，本文件只留判据。**

**身份、权限与前端边界**
- 鉴权唯一依据 = 各业务服务端用 `JWT_SECRET` **自行验签**的 JWT（M4 `JWTAuth`）；gateway 注入的 `X-User-*` 仅供日志与链路标注、不参与鉴权，客户端自带的先剥离；gRPC `x-caller-service` 只是**声明、非认证**。—— M4 / GW1 / GC50 / CA8
- `admin` 隐含放行 `senior_admin`（`RequireRole` 统一处理，路由不必逐个补写）；其余 5 角色两两互不包含。—— GC54
- 敏感操作须校验**角色 + 资源归属**：支付 / 签章 / 取消订单 / 选定供应商 / 审计查询 / 媒体与预签名 / 进度质检 / 出运提单 / 证书吊销补发 / 员工与供应商账号管理 / 供应商审核 / 券模板与区域定价——该清单为最小集，凡端点声明 `RequireRole` 且涉跨用户资源者一律另做归属校验。—— GC8
- 前端三件套：HTMX（服务器交互）/ Alpine.js **CSP 构建**（客户端 UI 状态）/ 手写 JS 仅 WS 与 Web Crypto。**零构建、无 npm，vendor 四个业务库**（HTMX / Alpine / Tailwind 3.4.16 预编译 CSS / jsPDF）自托管 `web/vendor/` → gateway embed → `/static/vendor/*`（不挂鉴权与限流），**禁止任何 CDN**；**另加 Swagger UI 5.18.2 三个运行文件 + LICENSE**（P8 API 文档专用，同款自托管、**不计入四个业务库**），`/api/docs` 与 `/api/docs/openapi.json` 仅 `API_DOCS_ENABLED=true` 时注册、否则两者 404。CSP `script-src` 仅 `'self'` + 已登记接受项 `'unsafe-inline'`（与"refresh token 存 localStorage"组合评估）。—— FW1 / FE6 / GC49 / P8
- SSR 凭据通道：gateway 拦截登录 / 刷新响应补发 HttpOnly SSR 会话 cookie（`SSR_COOKIE_KEY`），gateway 以它取数并把终端用户 JWT 以 `Authorization` 透传下游；cookie 过期按未登录渲染后由前端 refresh 局部重建，不整页 reload。—— GC55 / GW9 / FW6
- 错误响应统一 `{"code","message","trace_id"}`；日期一律 ISO 8601 UTC；HTML 表示**只对页面表登记的 GET 路径**且带 `HX-Request: true` 或 `Accept` 含 `text/html` 时产出，**非 GET 一律反代 JSON**（即使带 `HX-Request`；唯一例外 = GW15 的 CORS 预检在 gateway 终结），服务层零适配。—— E5 / GC2 / FE11 / GC21 / GW12
- WebSocket 由 notify-svc 独立管理（`/ws/chat` 直连、不经 gateway，Ingress 单列该路径）；**TLS 在 Ingress 终止，gateway 不配证书**。—— N1 / DP1b / GC40

**金额、价格与议价**
- 金额 `DECIMAL(12,2)`、四舍五入到分，**不用浮点、不转「分」的 int64**；MVP 单币种 USD（列统一 `currency_code CHAR(3)`）；JSON 传输口径由 GC26 单点择定，前端只格式化、**禁止乘除 100**。—— GC26 / FE1 / FW23
- 单价唯一公式 `original_price = ROUND(base_price × 区域系数 × 质量系数, 2)`，两张系数表由 product-svc 独占；order-svc 只透传 `quality_standard`，前端不持有系数表。—— PR13 / PR23 / GC26
- 下单无草稿态：`POST /api/v1/orders` 一次性创建 `PENDING`，落库**前**以服务端实时价复核（errgroup 并行 + 整体 deadline 10s），不一致即**阻断**——不落库、不消耗幂等键、回带逐行最新价；落库即冻结，合同渲染前不二次校验。**禁止静默沿用或覆盖客户端价**。—— CR1–CR4 / OR16 / E2
- 议价唯一路径是优惠券（仅单价折扣券；**定金支付成功后**才核销，取消回滚）；**无满减、无叠加、无改价、无审批、无 `price_adjustments` 表**。—— PR12 / PR17 / PR19 / CR7

**幂等、重试与事务**
- 支付 / 核销幂等：权威判据是 MySQL UNIQUE（`transactions.biz_no` / `refunds.refund_no` / `coupon_usages.idempotency_key`），Redis 仅加速；取消类退款用**确定性** `{biz_no}-REFUND-CANCEL`；**幂等键 ≠ 重开**——重开须新 `biz_no`（`seq` 由 order-svc 依 `order_payments` 递增，累计上限 5）。—— PAY5 / PAY7 / PAY17 / PR18
- 下单幂等 = `Idempotency-Key` 头 + `orders.idempotency_key` UNIQUE（**不用 Redis**）；命中按 `prepared_at` 分支返回首结果或续跑编排；**同键不同请求体 → 400，绝不返回旧订单**。—— OR16 / CR4
- 仅幂等操作重试且须标记 `grpcx.WithRetryable(ctx)`；支付 / 核销 / 证书签发吊销**永不盲重试**，超时改走幂等查询。熔断只计入瞬态错误，**仅三处独立实例**：order-svc→ca-svc（合同）、notify-svc→user-svc、gateway→5 个 `Get*Stats`；payment / product / user（下单必经）**不设熔断**。—— §一 弹性汇总表 / G6–G12
- 消费端：`processed_events` 去重 + 应用层退避 + **库表死信**（发布侧 `outbox_dead_letter`、消费侧 `consumer_dead_letter`），手动 commit；**无 Kafka DLQ topic**（`kafka_dlq_total` 恒 0、不告警）。—— OB5 / OB7 / GC16 / GC52 / N37
- Outbox 仅 order / user / sourcing 三服务（worker `FOR UPDATE SKIP LOCKED`、不依赖 leader）；payment 与 product 券模块直接发布，**ca-svc 不接 Kafka**。—— OB1 / OB8 / EV6
- 进程内定时任务一律 Redis `SETNX` leader 选举（`lock:cron-leader-{product,sourcing,order,user}`，30s TTL + 每 10s 续约 + Lua 校验 value 释放）。—— GC28
- Redis：key / TTL / ACL 以 GC17 附表 A、B 为唯一源；除 `ca:crl` 与 Pub/Sub 频道外必须带 TTL；`maxmemory-policy=noeviction`。**IP 登录锁用独立键 `user:login_lock_ip`（900s）**，不得用 1h 计数键兼任。—— GC17 / U5

**订单、寻源与通知**
- 订单 10 态以 OR1 为单一事实源，非法迁移统一 `FailedPrecondition`（409）；推进走 `version` 乐观锁；9 个状态时间戳列是状态时间线唯一数据源。—— OR1 / OR14 / O1
- orders 必须有 `sales_id` / `supplier_id` / `inspector_id` 三个"当前负责人"列（发布方据此预解析 `target_user_ids`），**无 `coordinator_id`**；三列与 `customer_name` / `sales_name` 的一次性快照口径相反（改名事件仅审计账、不回写）。驻场监造指派窗口 = CONFIRMED 至 IN_PRODUCTION（含两端）五态，未指派则 FF1 拒绝且不推 #11 / #17。—— O1 / GC18 / EV3 / OR15 / FF1
- 一个订单只允许一个供应商：寻源按订单粒度生成单个，匹配 = 材质全量覆盖 + 副本 `status='active'` + 所涉材质行**最低**质量等级 ≥ 要求；结果在生成时落 `sourcing_invitations` 快照（后续标签 / 账号变更不回溯）。—— S1 / S2 / S4
- 通知目标双轨制：`target_user_ids`（发布方解析）/ `target_roles`（仅 #22，notify-svc 经 `ListUserIDsByRole` 解析）；notify-svc **不反向查询业务实体**。`event_id` = Outbox 行 id 或直接发布方 UUID，随 payload 顶层传递，是 `processed_events` 与 inbox `{event_id,target_user_id}` 幂等键的取值源。—— GC18 / N18 / N21 / §2.2
- #30（订单已取消）单一投递：一律由 `order.cancelled.notified` 承载，服务间 `order.cancelled` 只有 sourcing-svc 消费；**不得为已具名事件另发独立通知**（新 `event_id` 会突破 inbox 幂等）。—— OR9 / S17 / §2.2
- 供应商视角裁剪金额（剔除 `original_price` / `coupon_amount` / `total_amount` 与支付金额）；供应商公开自助注册 + 管理审核，无管理代建入口，`pending_review` 不可登录。—— OR11 / U20

**证书、合同与文件**
- 注册 / 补发强制 PoP（challenge nonce + 双重哈希验签，user-svc 侧执行）；`user_id` 须在事务**前**由应用层 `uuid.NewString()` 预生成——**对外 ID 一律应用层生成，禁自增主键**；user 写失败须 Saga 补偿吊销证书。吊销仅对未来生效，历史已签合同不变。—— U2 / U4 / U21 / GC27 / CA4
- 合同模块**自行重算** `document_hash`（canonical_text 的 SHA-256）并与客户端比对，落服务端计算值；另校验证书归属；ca-svc **不生成 PDF**（浏览器端 jsPDF）、不接 Kafka、不设 Redis 证书缓存（CRL 仅 `ca:crl` 集合，MySQL-first；**MySQL 不可用 → `Unavailable`，绝不伪装 `valid=false`**）。—— CT3 / CT11 / CT9 / CA3 / CA5
- 3 个 bucket，`order-media` 私有（预签名 GET 1h + 归属校验，**#16 邮件附件 24h 是唯一例外**）；上传 = 服务端生成 key + 预签名 PUT(5min) → 直传 → 回流 `HeadObject` 复核**存在性 / 大小 / MIME**，不合规 `DeleteObject` + 拒绝入库；**双端点**：SDK 用 `S3_ENDPOINT`、预签名一律 `S3_PUBLIC_ENDPOINT`。—— GC29 / GC39 / GC47 / FF8

**架构与工程**
- 分层（user-svc 范式）：model 纯领域 / store 纯持久化 / handler、grpc 入站薄壳 / 业务逻辑与事务编排只在 service 层。—— GC25
- 每服务独立 Database，**禁止跨库 JOIN**；跨服务数据靠冗余字段 + Kafka，实时数据靠 gRPC 单次调用。—— GC20
- env 名以 GC43 为唯一源：**`DB_NAME`（各服务自己的库名）、禁 `REDIS_HOST` / `MONGO_HOST` / `CA_ADDRESS` 别名**；纯 gRPC 服务同用 `HTTP_PORT` 注入 gRPC 端口，`/metrics` 走 `METRICS_PORT`。—— GC43 / GC27
- 探针：liveness → `/health`、readiness → `/ready`，**禁把 liveness 指向 `/ready`**；纯 gRPC 服务为 Health Checking Protocol（无 `/ready`），另起 `METRICS_PORT` 暴露 `/metrics`（**user-svc 因 `:8081` 是 REST+gRPC h2c 混合端口亦独立，:9081**）。**gateway 例外：`/health` / `/ready` 只注册在 `ADMIN_PORT`（9080）独立监听器，对外 `:8080` 禁注册这两个端点**（Ingress 以 `path: /` Prefix 把任意路径转到 8080）；`/metrics` 仍在 `:8080`，但**经受信代理转入的请求访问它一律 404**（仅内网可达，`TRUSTED_PROXY_CIDRS` 为空的本地不做此拒绝）。—— GC1 / H1–H6 / GW17
- gRPC 嵌套调用传播 deadline（取 `time.Until(deadline)` 作子超时）；Outbox 表含 `trace_context`，投递时注入 W3C header；`event_type` 表内 PascalCase、Kafka dot.case。—— G2 / OB2 / OB4 / EV6
- Dashboard 聚合部分降级（单服务失败独立报错，不拖垮整页），5 个 `Get*Stats` 一律透传并验签终端用户 JWT。—— GW6 / GW8
- testcontainers **禁用 bitnami 镜像**（2025-08-28 起历史 tag 下架，CI 必失败），改用官方镜像（如 `apache/kafka:4.2.0`，env 前缀 `KAFKA_`）。
- synctest bubble 测试禁用 development 文件 logger（lumberjack mill goroutine 首次写入时惰性 spawn 成永不退出 bubble goroutine、必判死锁），一律用 `testutil.BubbleSafeLogger(t)`；需要读文件断言日志内容的测试不进 bubble。

## 服务模板与共享基础设施

user-svc 是要素齐全的参考实现，后续服务以它为模板；**完整约定见需求文档 §八 ST1–ST12**（服务布局 / `cmd` 形态 / 关停顺序 / 明确不做 / 新服务 checklist / `web/` 独立 module），此处只列硬规则。核心：**服务无关的横切件一律从 pkg 取、不得复制；领域代码留在服务 internal。**

| 能力 | 位置 |
|---|---|
| REST 身份 / 角色门禁（`JWTAuth` 自行验签 / `RequireRole` / `CtxUserID` / `CtxUserRole`）、`PagingQuery`、限流 | `pkg/middleware` |
| 角色词汇（6 角色单一事实源，禁硬编码 `"sales"`） | `pkg/jwtx/roles.go` |
| 地域词汇（国家 249 / 区域 9 / 语言 13） | `pkg/locale` |
| 审计字段固定取值（`AuditResourceNone` / `AuditUserAnonymous` 恒 `"-"`，禁留空；result 为 `ResultSuccess` / `ResultFailed` / `ResultRejected`；各服务以常量别名引用，禁散落同值字面量） | `pkg/logger/audit.go` |
| 证书验签 `reason` → `reason_code` / 文案（user-svc 与 order-svc 共用） | `pkg/certreason` |
| 探针（REST `HealthHandler` / `ReadyHandler`；gRPC `RegisterGRPCHealth`） | `pkg/health` |
| 链路追踪（`Init(ctx, serviceName, endpoint)`，**失败降级 noop、不阻断启动**） | `pkg/otelx` |
| 事件投递（Outbox worker / 信封）、错误映射（E1–E13）与链上 `AppError` 提取（`As`，指针形态优先）、DB / Redis / gRPC 基建 | `pkg/outbox`、`pkg/apperr`、`pkg/db`、`pkg/grpcx` |
| 纯技术测试 helper（`JSONContext` / `QueryContext` / `ObserverLogger` / `BubbleSafeLogger` / `AuditField`） | `pkg/testutil` |

硬规则：

- `region_id` 入参**先按 int 值域校验**（`locale.ValidRegionIDInt`）再收窄 int8——`int8(264)=8` 可绕过值域。—— LO1
- 每服务 `cmd/config.go` 集中 `svcConfig` + `loadSvcConfig()`（env 名与 helm 注入一致），**禁止 `viper.GetString` 散落 main**；一次性 Job 用独立 `cmd/<job>/main.go` binary。
- main.go 只做显式依赖组装与生命周期，**不上 DI 框架**；关停顺序：主服务 graceful → outbox worker；仅独立 `METRICS_PORT` 三服务的 metrics 最后停，业务端口同 listener 的 `/metrics` 随主 HTTP 停止。
- 纯持久化组件（含 Redis 实现）归 store 层；服务内引用 pkg 共享词汇用常量别名 / 单行转发保持本包稳定。
- 迁移遵循 **expand-contract**（同一发布只加表 / 加列 / 加索引，删除类变更隔一发布周期）；就绪门经 `MIGRATION_EXPECTED_VERSION`（helm `migration.expectedVersion` 注入）。—— DP3 / DP3a / DP3b
- `web/` 是**独立 Go module**（`web/go.mod` + `embed.go`，经 `go.work` 引入，gateway `go.mod` 另以 `replace` 兜底单模块构建），**全项目只有 gateway import 它**，它自身不 import `pkg/` 与任何 `services/`、无业务逻辑。配套硬约束：**8 个 Dockerfile 都须 `COPY web/`**（它在 `go.work` 内，缺它任何服务的 workspace 构建都失败）、`.dockerignore` 不得排除 `web/`、`.gitignore` 的 Go vendor 规则只匹配仓库根 `/vendor/`（写成 `vendor/` 会连带忽略必须入库的 `web/vendor/`）；生成物（`docs/api/` 的 OpenAPI）**不放进 `web/`**。—— ST12
