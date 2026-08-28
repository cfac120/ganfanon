# CeramicTrade 需求分解

> **定位：** 方案文档（ganfanon.md）的任务分解。按业务模块组织，编制实施计划时的唯一参考源。
> **更新规则：** 方案变更 → 先更新本文件 → 再修订计划。
> **方案版本：** ganfanon.md v3.0（2026-06-10）
> **基准来源：** 基于 requirements-extraction.md 重构，差异处已回查方案文档补充。

---

## 目录

- [一、全局约束](#一全局约束)
- [二、模块依赖关系](#二模块依赖关系)
- [三、共享包 pkg/](#三共享包-pkg)
- [四、业务服务](#四业务服务)
- [五、Gateway 网关](#五gateway-网关)
- [六、前端](#六前端)
- [七、部署与基础设施](#七部署与基础设施)

---

## 一、全局约束

所有模块实现时须遵守以下约束。

| # | 约束 | 适用范围 |
|---|------|---------|
| GC1 | 健康检查：REST 服务暴露 `GET /health`（200=`{"status":"ok"}`）+ `GET /ready`（检查 DB/Redis/Kafka 连通性；**例外：发布走 Outbox 的服务（如 user-svc）Kafka 不纳入 ready**——事件先落 MySQL，Kafka 短时故障不应摘除 Pod）；纯 gRPC 服务（payment-svc、ca-svc）使用 gRPC Health Checking Protocol，K8s 通过 `exec` + `grpc_health_probe` | 全部 11 服务 |
| GC5 | 废弃接口设 `Deprecation: true` + `Sunset: <date>` 响应头，旧版本保留 30 天 | 9 个 REST 服务 |
| GC6 | 所有 REST 输入通过 Gin binding 校验 | 9 个 REST 服务 |
| GC7 | 禁止拼接 SQL，统一参数化查询 | 10 个有 DB 的服务 |
| GC8 | 敏感操作（支付/签章/审批）必须校验权限 + 资源归属 | order-svc、user-svc、sourcing-svc 等 |
| GC14 | TDD：先写测试再写实现，每通过一个功能点就 commit | 全部 |
| GC15 | Outbox 表含 `trace_context`（TEXT, W3C JSON）+ `delivery_attempts`（默认 0，上限 10） | 4 个 Outbox 服务 |
| GC16 | **Kafka 消费端通用模式：** `processed_events` 表 event_id 幂等去重 + 应用层重试（指数退避 1s/2s/4s…上限 30s，最多 5 次）+ 重试耗尽 WARN + `kafka_dlq_total` + 处理成功后手动 commit offset。notify-svc 使用 MongoDB，在自身 `internal/` 中实现等效去重（MongoDB 集合 `processed_events`，event_id 唯一索引），不使用 pkg/outbox 的 MySQL 版 ProcessedEvents | 4 个 MySQL Kafka 消费服务 + notify-svc（MongoDB 自行实现） |
| GC17 | **Redis key 命名前缀：** `ca:cert:{id}` / `ca:crl` / `user:refresh:{id}` / `user:revoked_at:{user_id}` / `user:otp:{email}` / `user:otp:tries:{email}` / `user:otp:send:{email}` / `user:otp:send:daily:{email}` / `pay:idem:{key}` / `ratelimit:{type}:{id}` / `lock:{name}` / `coupon:idem:{key}`。所有 key 必须带 TTL（CA 证书除外），禁止裸 key | 5 个 Redis 使用服务 |
| GC18 | **Kafka 事件 Payload `target_user_ids`：** 发布方在发布前完成用户解析，notify-svc 仅据此路由推送。服务间事件消息体由发布方携带最新字段值，消费方直接更新冗余字段不回查 | 6 个 Kafka 发布服务 |
| GC19 | **Kafka Topic 按服务聚合：** 8 个 topic（`order-events` / `sourcing-events` / `product-events` / `user-events` / `payment-events` / `contract-events` / `coupon-events` / `review-events`），分区按业务实体 ID hash，保留 7 天。Consumer Group 命名 `{service}-{purpose}` | 8 个 Kafka 参与服务 |
| GC20 | 每服务独立 Database，禁止跨库 JOIN。跨服务数据通过冗余字段 + Kafka 同步，实时数据 gRPC 单次调用 | 9 个 MySQL 服务 |
| GC23 | REST 分页：默认 `page_size=20`，最大 100，超限返回 400。响应含 `total`/`page`/`page_size`。SQL 必须 `LIMIT OFFSET` | 6 个含列表接口的服务 |
| GC24 | 迁移工具统一 `golang-migrate/migrate`，文件命名 `000001_xxx.up.sql` / `.down.sql`。本地 `make migrate-up` 逐服务执行，K8s 通过 Helm hook Job 单实例执行 | 9 个 MySQL + MongoDB 服务 |
| GC25 | **分层架构（user-svc 范式）：** model 零依赖纯领域模型、store 仅持久化不含业务规则、handler/grpc 入站薄壳（参数绑定 + 错误码映射）、client 出站适配，业务逻辑与事务编排只允许在 service 层 | 10 个业务服务（gateway 除外） |

### 审计日志汇总

各服务审计操作汇总，每条已在对应模块需求中定义，此处不引入新需求。格式由 pkg/logger 审计方法统一保证。

| 服务 | 审计操作 |
|------|---------|
| gateway | 鉴权失败(401/403)、限流触发(429)、路由转发异常(502/504)，stdout 输出 |
| user-svc | 登录、注册、角色变更、权限变更、销售分配、账号管理（创建/编辑/禁用） |
| product-svc | 产品创建/修改/删除、区域定价变更 |
| order-svc | 调价、状态推进、审批、提单录入、AND 门补偿操作、取消操作 |
| contract-svc | 合同生成、签章验证、签章叠加 |
| sourcing-svc | 寻源发布、报价排序、竞价选定、竞价审批 |
| payment-svc | 支付成功/失败、退款 |
| ca-svc | 证书签发、验证、吊销 |
| coupon-svc | 创建/发放/核销 |
| review-svc | 评价提交、回答提交、评价审核（通过/驳回） |
| notify-svc | WebSocket 连接/断开、消息投递成功/失败、邮件发送 |

### gRPC 弹性策略汇总

各 gRPC 调用路径的弹性配置汇总，已在对应模块中定义。

| 下游 | 调用方 | 熔断 | 重试 | 超时 |
|------|--------|------|------|------|
| payment-svc | order-svc | 独立实例 | 永不（非幂等） | 3s/5s |
| contract-svc | order-svc | 独立实例 | RenderContract 可重试 / CoordinateSignature+VoidContract 永不 | 3s |
| coupon-svc | order-svc | 独立实例 | ValidateCoupon 可重试 / RedeemCoupon+RollbackCoupon 永不 | 3s |
| product-svc | order-svc | 无（仅超时） | 可重试（只读） | 3s |
| ca-svc | contract-svc | 独立实例 | VerifySignature 可重试（只读） | propagated deadline |
| ca-svc | user-svc | 无（非幂等写不熔断） | IssueCertificate+RevokeCertificate 永不（非幂等） | 3s |
| user-svc | notify-svc | 独立实例 | GetUser 可重试（只读） | 3s |

计入熔断的 gRPC 状态码：`Unavailable` / `DeadlineExceeded` / `ResourceExhausted` / `Aborted`

---

## 二、模块依赖关系

### 2.1 同步依赖（gRPC 调用）

调用方 → 被调用方。超时/熔断/重试策略详见 §一 gRPC 弹性策略汇总表。

| 调用方 | → | 被调用方 | 调用接口 |
|--------|:-:|----------|----------|
| order-svc | → | payment-svc | `Pay` / `Refund` / `QueryPayment` / `QueryRefund` |
| order-svc | → | coupon-svc | `ValidateCoupon` / `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation` |
| order-svc | → | contract-svc | `RenderContract` / `CoordinateSignature` / `VoidContract` |
| order-svc | → | product-svc | `GetProduct` / `GetProductPrice` |
| contract-svc | → | ca-svc | `VerifySignature` |
| user-svc | → | ca-svc | `IssueCertificate` / `RevokeCertificate` |
| notify-svc | → | user-svc | `GetUser` |
| gateway | → | order/user/product/payment/sourcing-svc | `Get*Stats`（Dashboard 聚合，errgroup 并行） |

gRPC 调用链深度：gateway → order-svc → contract-svc → ca-svc（最深 3 跳，deadline 逐层传播）。

### 2.2 异步依赖（Kafka 事件）

发布方 → 消费方。Outbox = 使用 Outbox Worker 框架（pkg/outbox），直接 = 直接发布。

| 发布方 | 事件 | 消费方 | 发布方式 |
|--------|------|--------|----------|
| order-svc | `order.confirmed` | sourcing-svc | Outbox |
| order-svc | `order.completed` | review-svc、coupon-svc | Outbox |
| order-svc | `order.cancelled` | sourcing-svc | Outbox |
| sourcing-svc | `sourcing.review.started` | order-svc、notify-svc | Outbox |
| sourcing-svc | `sourcing.supplier.selected` | order-svc、notify-svc | Outbox |
| product-svc | `product.name.changed` | —（不消费，改名事件保留为审计账） | Outbox |
| user-svc | `user.name.changed` | —（不消费，改名事件保留为审计账） | Outbox |
| user-svc | `user.supplier_tag.changed` | sourcing-svc | Outbox |
| user-svc | `user.supplier_registration.submitted`（#31 供应商注册待审核） | notify-svc | Outbox |
| user-svc | `user.supplier_review.completed`（#32 供应商审核结果） | notify-svc | Outbox |
| payment-svc | 支付成功 / 退款成功 | notify-svc | 直接 |
| coupon-svc | 到期提醒 / 新券发放 / 核销 | notify-svc | 直接 |
| contract-svc | 合同已生成 / 合同已签章 | notify-svc | 直接 |
| review-svc | 评价待审核 / 审核结果 | notify-svc | 直接 |

notify-svc 是纯消费方（32 个通知事件，#1-#32），不发布 Kafka 事件。

### 2.3 共享包依赖

| 共享包 | 依赖 | 被依赖方 |
|--------|------|----------|
| pkg/logger | 无（最先实现） | 全部 11 服务 + 其他 pkg |
| pkg/config | logger | 全部 11 服务 |
| pkg/apperr | 无内部 pkg 依赖（OTel SDK + 标准库） | 全部 11 服务 |
| pkg/health | logger | 全部 11 服务 |
| pkg/jwtx | 无外部 pkg 依赖 | gateway、user-svc、notify-svc |
| pkg/grpcx | logger、errors | order-svc、contract-svc（gRPC 调用方） |
| pkg/db | config、logger | 10 个 MySQL 服务（notify-svc 用 MongoDB） |
| pkg/middleware | jwtx、logger、apperr | gateway |
| pkg/outbox | logger、config、db | order-svc、product-svc、user-svc、sourcing-svc |
| proto/ | 无代码依赖 | 全部 gRPC 服务 |

### 2.4 构建顺序

基于以上依赖，模块构建顺序为：

```
Phase 1: pkg/ 共享包
  logger → config + errors（并行）→ health/jwtx/grpcx/db（可并行）→ middleware → outbox → proto/

Phase 2: 无外部依赖的核心服务
  ca-svc（零服务依赖，最先完成）
  user-svc（→ ca-svc gRPC，注册时 Saga 编排，集成测试需 ca-svc 先行）/ product-svc（可并行）

Phase 3: 有服务间依赖的业务服务
  payment-svc → coupon-svc → contract-svc（→ ca-svc）→ sourcing-svc → review-svc
  order-svc 最后（编排 payment/coupon/contract/product 四个下游）

Phase 4: 通信层
  notify-svc（消费全部 Kafka 事件）
  gateway（路由到全部服务 + Dashboard 聚合）

Phase 5: 前端（依赖 gateway + notify-svc WebSocket）
```

### 2.5 服务间 gRPC 认证（Phase 4+）

当前阶段 gRPC 调用基于平面信任模型，无调用方身份校验。Phase 4+ 通过 `pkg/grpcx` 的 `ServiceAuthInterceptor` / `CallerServiceClientInterceptor` 实现服务间认证。

**Metadata 约定：** 调用方注入 `x-caller-service`（常量 `grpcx.MDKeyCallerService`），被调方校验白名单。拦截器实现参见 `pkg/grpcx/auth.go`。

| 服务（被调方） | 白名单 | 服务（调用方） | metadata 注入 |
|---------------|--------|---------------|--------------|
| ca-svc | user-svc, contract-svc | user-svc → ca-svc | `CallerServiceClientInterceptor("user-svc")` |
| | | contract-svc → ca-svc | `CallerServiceClientInterceptor("contract-svc")` |
| payment-svc | order-svc, gateway | order-svc → payment-svc | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → payment-svc | `CallerServiceClientInterceptor("gateway")` |
| contract-svc | order-svc | order-svc → contract-svc | `CallerServiceClientInterceptor("order-svc")` |
| coupon-svc | order-svc | order-svc → coupon-svc | 同上 |
| user-svc | notify-svc, gateway | notify-svc → user-svc | `CallerServiceClientInterceptor("notify-svc")` |
| | | gateway → user-svc | `CallerServiceClientInterceptor("gateway")` |
| product-svc | order-svc, gateway | order-svc → product-svc | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → product-svc | `CallerServiceClientInterceptor("gateway")` |
| sourcing-svc | order-svc, gateway | order-svc → sourcing-svc | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → sourcing-svc | `CallerServiceClientInterceptor("gateway")` |
| order-svc | gateway | gateway → order-svc | `CallerServiceClientInterceptor("gateway")` |
| review-svc | — (纯 Kafka + REST，RV7 无 gRPC 入站) | — | — |
| notify-svc | — (WebSocket + Kafka，无 gRPC server 被调) | — | — |

各服务具体职责描述见 §四对应小节。

---

## 三、共享包 pkg/

### 3.1 pkg/logger — 统一日志

| # | 需求 |
|---|------|
| L1 | `New(opts ...WithOption) (func(), error)` functional options 模式初始化 |
| L2 | `WithMode("development"\|"production")` — dev=console(彩色)+JSON 文件，prod=仅 JSON 文件 |
| L3 | `WithServiceName(string)` — 注入 `"service"` 字段到每条日志 |
| L4 | `WithLogDir(string)` — 日志文件目录，默认 `./logs` |
| L5 | `WithLevel("debug"\|"info"\|"warn"\|"error")` — 独立于 mode |
| L6 | `WithRotation(maxSizeMB, maxBackups, maxAgeDays)` — lumberjack 轮转，默认(100,10,30) |
| L7 | 双输出（dev）：stderr console + 文件 JSON（ndjson）；prod 仅文件 |
| L8 | `L()` / `S()` 全局单例访问 |
| L9 | `MustNew(opts ...WithOption) func()` — panic-on-error 便捷包装 |
| L10 | `NewFromEnv()` 从环境变量读取配置，委托给 `New()` |
| L11 | cleanup 函数用 `sync.Once` 包装 `Sync()`，多次调用不 panic |
| L12 | `LFromContext(ctx) *zap.Logger` — 自动提取 W3C trace_id/span_id 注入 logger（实际函数名 LFromContext，与实现一致） |
| L13 | `LFromContext` 优雅降级：无有效 span 上下文（含 nil ctx）返回 base logger 不 panic；logger 未初始化时 panic（须先 `MustNew`） |
| L14 | `Audit(l, userID, action, resource, result)` — Info 级别（l 为 logger，常取 `LFromContext(ctx)`，与实现一致） |
| L15 | `AuditFailure(l, userID, action, resource, result)` — Warn 级别 |
| L16 | `AuditWithFields(l, userID, action, resource, result, fields ...zap.Field)` |
| L17 | 审计字段名强制一致：`user_id`/`action`/`resource`/`result` |

零内部依赖，最先实现。日志每行合法 JSON（ndjson 供 Filebeat）。不用 `zap.NewDevelopment()`/`NewProduction()`，手动构建 core。无效 mode/level 返回 error。options 结构体不导出。

### 3.2 pkg/config — 统一配置

| # | 需求 |
|---|------|
| C1 | `Load(".env")` 加载 .env 文件 |
| C2 | `AutomaticEnv()` 自动绑定环境变量 |
| C3 | 环境变量覆盖 .env 文件值（支持 K8s Secret/ConfigMap 注入） |
| C4 | `Validate(keys []string)` 缺失关键配置项时启动失败（fail-fast） |
| C5 | `BaseConfig` 结构体含 DB/Redis/Kafka/JWT 等共享基础配置 |
| C6 | `UnmarshalBaseConfig()` 将 viper 解析为结构体 |
| C7 | S3/MinIO 配置项：`S3_ENDPOINT`/`S3_ACCESS_KEY`/`S3_SECRET_KEY`/`S3_BUCKET_PREFIX` |

### 3.3 pkg/apperr — 统一错误码

| # | 需求 |
|---|------|
| E1 | `AppError` 结构体：`Code int` / `Message string` / `HTTPStatus int` |
| E2 | 客户端错误码段 40000-40999：`ErrInvalidParam=40001` 等 |
| E3 | 服务端错误码段 50000-50999：`ErrInternal=50000` |
| E4 | `HTTPStatus(code) int` 错误码 → HTTP 状态映射 |
| E5 | `ErrorResponse`：`Code`/`Message`/`TraceID`（含 `json` tag），提供 `NewErrorResponse(appErr, traceID)` 构造函数；序列化使用 `json.Marshal` |
| E6 | `TraceIDFromCtx(ctx) string` 从 OTel span context 提取 trace_id |
| E7 | gRPC 错误码映射：InvalidArgument→400, Unauthenticated→401, PermissionDenied→403, NotFound→404, AlreadyExists→409, Internal→500 |
| E8 | `IsTransient(err) bool` — Unavailable/DeadlineExceeded/ResourceExhausted/Aborted |

### 3.4 pkg/health — 健康检查端点

| # | 需求 |
|---|------|
| H1 | `HealthHandler()` — `GET /health` 返回 `{"status":"ok"}` + 200，不做依赖检查 |
| H2 | `ReadyHandler(deps ...Checker)` — 全部通过返回 `{"status":"ready"}` + 200 |
| H3 | 任一 Checker 失败返回 `{"status":"not ready","errors":[...]}` + 503 |
| H4 | `Checker` 接口：`Check(ctx context.Context) error`，每 Checker 超时 2s |
| H5 | 内置 Checker：MySQLChecker / RedisChecker / KafkaChecker |
| H6 | `RegisterGRPCHealth(server *grpc.Server)` — 为纯 gRPC 服务注册 gRPC Health Checking Protocol |

### 3.5 pkg/jwtx — JWT 工具

| # | 需求 |
|---|------|
| J0 | **JWT_SECRET 注入约定**：所有服务从 `viper.GetString("jwt.secret")` 读取密钥；`pkg/jwtx` 所有函数接收 `secret string` 参数，不持有全局状态、不读环境变量；禁止调用方传入字面量 |
| J1 | `GenerateAccessToken(userID, role, secret)` — HS256，15 分钟 |
| J2 | `ValidateAccessToken(tokenString, secret)` — 返回 Claims 或区分过期/签名无效/格式错误 |
| J3 | `GenerateRefreshToken(userID, role, secret)` — HS256，7 天 |
| J4 | `ValidateRefreshToken(tokenString, secret)` |
| J5 | `UserIDFromToken()` / `RoleFromToken()` 便捷提取 |
| J6 | `JWTAuthMiddleware(secret) gin.HandlerFunc` — Bearer token 验证，失败返回 401 |
| J7 | 验证通过后设 `user_id` 和 `role` 到 Gin context |
| J8 | Refresh token rotation：旧 token 立即失效 |
| J9 | 复用检测：旧 token 被使用 → WARN + `refresh_token_reuse_total` 递增 |
| J10 | 异常阈值：同一用户 5min 内 >3 次**复用**（已使用过的）refresh token 尝试 → 吊销全部 refresh token + 告警（触发点为复用检测而非签名过期，与 pkg/jwtx `RotateRefreshToken` 实现对齐） |
| J11 | WebSocket 认证共享：notify-svc 使用同一对称密钥验签 |

> **已知限制**：
> - **J10 `AnomalyDetector` 进程内计数**：K8s 多副本部署下统计可能不准确（每副本独立计数，3 副本每副本 1 次 = 实际 3 次但每副本都 < 4）。MVP 接受此限制；后期可考虑 Redis 共享计数（`pkg/redis` + Lua 脚本原子 INCR + EXPIRE）。此限制在 user-svc 集成时（4.1 U6 实施步骤）需在文档中标注。

### 3.6 pkg/grpcx — gRPC 拦截器

| # | 需求 |
|---|------|
| G1 | `TimeoutInterceptor(defaultTimeout)` — 默认 3s，关键操作（支付/签章）5s |
| G2 | 嵌套 deadline 传播：已有 deadline 取 `min(existing, configured)` |
| G3 | `NewCircuitBreaker(failThreshold, openDuration)` — 连续 5 次失败 → 熔断 30s |
| G4 | 熔断状态机：Closed → Open → HalfOpen → Closed/Open |
| G5 | 每个下游独立熔断器实例 |
| G6 | 熔断仅计入瞬态错误（Unavailable/DeadlineExceeded/ResourceExhausted/Aborted） |
| G7 | 不计入：InvalidArgument/NotFound/PermissionDenied |
| G8 | `RetryInterceptor(maxRetries)` — 最多 2 次重试，仅幂等操作 |
| G9 | 支付/核销不重试；超时后通过幂等键查询结果 |
| G10 | 重试间隔 100ms ± 50ms 随机抖动（防 thundering herd），每次前检查 ctx |
| G11 | `ChainUnaryClient(...)` 洋葱模型：**Timeout(外) → Retry(中) → CircuitBreaker(内)**，连续计数 |
| G12 | `WithRetryable(ctx)` 标记可重试；未标记的调用不被重试 |

### 3.7 pkg/db — 数据库轻量封装

| # | 需求 |
|---|------|
| D1 | `NewMySQL(dsn) (*sql.DB, error)` — 连接池：MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping |
| D2 | `ScanRows(rows, dest)` — 列名→结构体字段映射，dest 为 `*[]*Struct` |
| D3 | 无匹配列的 tag 跳过不报错；无对应列保持零值 |
| D4 | 仅平铺列→平铺 struct，不支持嵌套/关联。不引入 ORM |
| D5 🆕 | `Paginate(page, pageSize int) (limit, offset int, error)` — 分页参数标准化：默认 pageSize=20，最大 100，超限返回 error（400）。响应须含 `total`/`page`/`page_size`（调用方负责 COUNT 查询获取 total） |
| D6 🆕 | `InClause(prefix string, values []any) (query string, args []any, err error)` — IN 子句展开：自动生成 `?` 占位符并拼接 args，消除占位符数量不匹配 bug。空 values 返回 error |
| D7 🆕 | `InsertRow[T any](ctx context.Context, exec Execer, table string, src *T) (sql.Result, error)` — 基于 `db:` tag 反射生成 `INSERT INTO table (cols) VALUES (?,...)`；`Execer` 接口（`ExecContext`）由 `*sql.DB` 与 `*sql.Tx` 共同实现，故普通写入与 `WithTx` 事务内写入（如注册同事务写 users + outbox）用同一函数。**零值字段（0 / "" / false / nil 指针 / 零值 time.Time）跳过不写入**，交由数据库默认值（如 `TIMESTAMP DEFAULT CURRENT_TIMESTAMP`）填充，避免严格模式下零值时间 INSERT 失败；NOT NULL 且无默认值的列调用方必须显式赋非零值。返回 `sql.Result` 供调用方取 `LastInsertId()` |
| D8 🆕 | `WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error` — 事务辅助：自动 Begin/Commit/Rollback，fn 返回 nil 才 Commit，否则 Rollback 并传播 error。panic 时仍 Rollback |
| D9 🆕 | `UpdateWithVersion(ctx context.Context, db *sql.DB, opt UpdateVersionOpt, args ...any) (bool, error)` — 乐观锁更新：`UpdateVersionOpt{Table, Set, Where, Version}` 显式组装 SQL，自动注入 `SET version = version + 1` 和 `AND version = ?`。`RowsAffected==0` 返回 `(false, nil)`（版本冲突，非错误） |

### 3.8 pkg/middleware — HTTP 中间件

| # | 需求 |
|---|------|
| M1 | 令牌桶 IP 限流：每 IP 速率可配置（默认 10 req/s，`RATELIMIT_IP_RPS`），超限 429 |
| M2 | 令牌桶角色限流：按 JWT role 不同速率（`RATELIMIT_ROLE_RPS_<ROLE>`） |
| M3 | `RateLimitMiddleware()` Gin handler |

### 3.9 proto/ — Proto 定义 + buf 配置

| # | 需求 |
|---|------|
| P1 | `proto/buf.yaml` — lint + breaking change 检测 |
| P2 | `proto/buf.gen.yaml` — Go 代码生成到 `proto/gen/go/`（.gitignore） |
| P3 | `proto/common/v1/` — 共享消息：Pagination / Money / Address/ TimeRange |
| P4 | 各服务 proto 目录：`user/v1/`, `product/v1/`, `order/v1/`, `payment/v1/`, `ca/v1/` 等 |
| P5 | gRPC package 命名：`ceramic_trade.<service>.v1` |
| P6 | `make proto` 一键生成 |
| P7 | gRPC 文档：`protoc-gen-doc` 生成 Markdown/HTML，CI 自动产出 |
| P8 | REST API 文档：swaggo/swag 注解（OpenAPI 3.0），Swagger UI 挂载 gateway `/api/docs` |
| P9 | 废弃接口 `Deprecation: true` + `Sunset: <date>`，旧版本保留 30 天 |

### 3.10 pkg/outbox — Outbox Worker 框架

| # | 需求 |
|---|------|
| OB1 | 通用 Worker 框架封装在 `pkg/outbox`，**4 个服务**（order/product/user/sourcing）共用，各服务仅实现事件序列化接口和表名配置 |
| OB2 | Outbox 表：`id`/`aggregate_id`/`event_type`(PascalCase)/`payload`(JSON)/`delivery_attempts`(默认 0, 上限 10)/`trace_context`(TEXT, W3C JSON)/`created_at`/`published_at`(nullable) |
| OB3 | 轮询：Worker 周期读取未发布记录（`published_at IS NULL`），间隔和批量大小通过配置注入 |
| OB4 | Kafka 投递：发布到对应 topic，注入 W3C `traceparent`/`tracestate` 消息头 |
| OB5 | 失败重试：`delivery_attempts` 递增 + 指数退避，耗尽（10 次）移入 `outbox_dead_letter` 表 |
| OB6 | 死信：移入后 `outbox_dead_letter_total` 递增，Grafana 告警 |
| OB7 | 消费端通用模式（pkg/outbox 提供 MySQL 版）：`processed_events` 表幂等去重 + 应用层重试（指数退避 1s/2s/4s…上限 30s，最多 5 次）+ 重试耗尽 WARN + `kafka_dlq_total` + 处理成功手动 commit。notify-svc 在自身 `internal/` 中实现 MongoDB 等效版本 |
| OB8 | 不使用 Outbox 的服务（payment/contract/coupon/review）：Kafka 事件仅用于通知，直接发布 |

`event_type` 命名双轨制：表内 PascalCase（`ProductNameChanged`），Kafka dot.case（`product.name.changed`），Worker 内映射。ca-svc 有 MySQL 但不参与 Kafka，不涉及 Outbox。

### 3.11 Makefile + CI 骨架

| # | 需求 |
|---|------|
| CI1 | `make migrate-up`/`migrate-down`/`docker-build`/`docker-push`/`dev-up`。本地迁移分批：batch 1（user/product/coupon/payment/ca 并行）→ batch 2（order→sourcing→contract→review→notify 串行），notify-svc 为 MongoDB 索引初始化 |
| CI2 | `.github/workflows/ci.yml`：checkout → lint(golangci-lint+proto lint) → test(`go test -race -cover`) → docker build → push GHCR |
| CI3 | 测试分层：单元测试(每次 commit)、集成测试(testcontainers-go, PR)、契约测试(proto lint, PR)、E2E(合并 main 前) |
| CI4 | 镜像仓库：`ghcr.io/ceramic-trade/<service>`，后缀与服务目录名一致 |

### 3.12 docker-compose.infra.yml — 基础设施（已完成）

---

## 四、业务服务

### 4.1 user-svc — 用户与权限（:8081）

| # | 需求 |
|---|------|
| U1 | 数据库迁移：users / **regions** / supplier_tags / outbox / outbox_dead_letter 表（**不设 roles/user_roles 表**：单角色模型——每用户恒一角色，多角色 MVP 不支持，users 直存 `role VARCHAR(32) NOT NULL` 角色名（与 JWT claims、gateway X-User-Role、GW3b 限流角色名、AD2 权限矩阵同值），固定 7 角色由 model.Role* 常量 + ValidRole 白名单校验承载；角色变更就是一条 UPDATE。**建 regions 表（9 行种子）**：user-svc 为区域定义（ID↔名称）权威源（迁移 000004），与 model 层固定常量映射同源同步；users.region_id 引用 regions.id，服务端仍按常量校验；product-svc 不建 regions 表，region_prices 仅作 region→价格系数映射，见 PR13）。users 表含证书冗余字段 `cert_id` / `cert_status`(`active`/`revoked`,NULL=未签发）/ `cert_issued_at`(NULL=未签发），作为管理后台证书列表的权威查询源（GC20 禁止跨库查 ca_db）；另含 `language VARCHAR(8) NOT NULL`（**必填无默认值**——销售语言匹配必要条件，注册/员工创建表单必填，见 U8）、`country CHAR(2)`（ISO 3166-1 alpha-2 国家码，注册时采集，见 U2；proto User.country 与前端 CL1 依赖）与 `employee_no VARCHAR(32)`（员工工号 UNIQUE，仅员工角色持有，U18 创建时指定，U3 显式绑定按此列查询；客户/供应商为 NULL）、`must_change_password TINYINT(1)`（员工账号首次登录强制改密标记，仅员工适用，见 U6/U18） |
| U2 | 注册：邮箱 OTP 验证码——先调 `POST /api/v1/auth/otp/send`（入参 email，6 位 OTP TTL 5min，Redis 限频 60s/次 + 10 次/日；**验证限错：同一 OTP 最多 3 次验证失败，超限即作废该码需重新发送**——发送限频只限发送不限验证，挡不住对已发出验证码的在线爆破），**OTP 邮件由 user-svc 自身 SMTP 直发，不经 notify-svc**（OTP 是同步时效敏感的认证因子，发送失败需同步反馈；notify-svc 是异步业务通知消费方）；选择国家（ISO 3166-1 alpha-2，存入 `country`，服务端白名单校验，前端国家列表静态渲染）；选择区域（固定 9 区域，区域定义权威源为 user-svc（U1 regions 表），无 ListRegions 端点；前端根据所选国家自动填入区域、可手动改（CL63）；服务端按固定区域 ID↔名称映射常量校验，存入 `region_id`）；选择语言（**必填**，存入 `language`，见 U8 语言匹配分配；**固定支持 13 种主要语言**（ISO 639-1：zh/en/es/de/ru/hi/fr/id/pt/ja/it/bn/ar），model 层白名单校验 `ValidLanguage`）；选择姓名（**必填**，存入 `name`——订单/合同抬头必需，users.name NOT NULL；改名走 U16 本人端点）；bcrypt 密码哈希（**密码强度：min 8 位且含字母+数字**，与 U18 员工创建同款，前端 CL1 同步校验）；默认角色分配（customer；supplier 角色同流程注册含即时 CA 签发，唯一差异为 status='pending_review' 待审核，见 U20；**注册不采集能力标签**——标签由管理员后台维护，见 U9）。登录维持邮箱+密码，不加 OTP（见 U5） |
| U3 | 注册时可选填销售工号（即员工 users.employee_no，U18 创建员工时指定）：填了→按工号查 role=sales 且 active 的员工直接绑定（**工号无效（不存在/非销售/已禁用）不返 400——WARN + 回退自动分配，不阻塞注册**；注册响应携带 sales_bind_fallback 回退标志供前端提示用户，见前端 CL62），没填→自动分配引擎 |
| U4 | 注册时调用 ca-svc gRPC 签发证书（`IssueCertificate`，传入 user_id/email/public_key），签发成功返回 cert_id+证书，写 user 记录（存 `cert_id` + `cert_status='active'` + `cert_issued_at`）；user 写入失败须 Saga 补偿：调 ca-svc `RevokeCertificate` 吊销。吊销成功（含管理后台吊销与补偿吊销）须同步更新 users 记录 `cert_status='revoked'`；补发为用户自助（见 U21）：先签发新证覆盖三个证书字段，再吊销旧证（旧证已吊销时幂等跳过；吊销失败不回滚新证，ERROR + 补偿指标 + 审计） |
| U5 | 登录：邮箱+密码验证，返回 access token(15min) + refresh token(7d)。**每自然日输错密码 5 次锁定至次日零点**（Redis `user:login_fail:{email}` INCR + EXPIREAT 次日零点自动解锁；仅“邮箱不存在/密码错”计入，状态拒绝（禁用/待审核）不计数，对存在/不存在邮箱行为一致不破坏防枚举；登录成功清零计数；**fail-open**：Redis 故障仅记日志放行，可用性优先，gateway IP 限流兜底）。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥，禁止字面量 |
| U6 | Token 刷新 `POST /api/v1/auth/refresh`，rotation + 复用检测 + 异常吊销（J10 吊销对该用户**全部** refresh token 生效，含当前持有的活 token；吊销后重新登录获得的新 token 不受影响）。遵从 **J0** 密钥注入约定。另提供改密 `POST /api/v1/auth/change-password`（登录态，校验旧密码后更新 bcrypt hash，成功后吊销该用户全部 refresh token，全部会话强制重新登录；**改密同样每自然日旧密码输错 5 次锁定至次日**（`user:pwd_fail:{userID}`，锁定拒绝不吊销不落库，成功改密清零计数，fail-open 同 U5）；**时序为 fail-closed：先写吊销时间戳再落新 hash，吊销失败→报错且不落新 hash（旧密码仍有效可重试）——反向时序若落库后吊销失败，旧会话 refresh token 将存活至 7d**）；另提供登出 `POST /api/v1/auth/logout`（登录态，**全部 7 角色可用**；服务端 `RevokeAll` 吊销该用户全部 refresh token（revoked-at 时间戳，同改密机制，fail-closed：吊销失败直接返错），不改变密码，前端清除本地 token）；users 表 `must_change_password` 标记**仅适用于管理员创建的员工账号**（U18 创建时置 1，改密成功置 0），登录响应返回该标记供前端强制跳转 |
| U7 | RBAC：**7 角色**（客户/销售/跟单员/驻场监造/管理/高级管理/供应商），权限中间件 |
| U8 | 销售自动分配算法（**语言为必要条件（两级匹配），非打分因子**——销售与客户语言不通无法服务）：候选 = `role=sales AND status=active` 员工。语言两级匹配：先取 `language` 与客户一致的销售；无匹配则回退英语销售（`language='en'`，国际通用语言）；再无 → 不分配（sales_id NULL + WARN，后台人工后补）。得分 = 负载因子（当前绑定 active 客户数，权重最高）+ 业绩因子（微调；数据源为 user-svc 本地代理指标＝近 90 天新绑定客户数（users.sales_id+created_at 聚合），真实成交业绩二期经 Kafka 冗余字段引入；GC20 禁止跨库查 order_db）。显式绑定（U3 客户填 sales_no）不做语言校验——客户指定人选；工号无效时不阻塞注册，WARN + 回退自动分配（前端提示见 CL62） |
| U9 | 供应商能力标签 CRUD，user-svc 为权威数据源。**标签语义**：每供应商每品类一行（自然键 `(supplier_id, category)`），含义为"该供应商在该品类下能达到的质量资质"。**打标粒度固定为 L1 材质**（业务口径：供应商能做某材质即视为能做该材质下所有器型，器型细分不参与打标），category 存 product-svc 品类树 **L1 材质 code——固定 5 值枚举**（bone-china 骨瓷 / porcelain 瓷 / stoneware 炻器 / earthenware 陶 / glass 玻璃，见 PR3），user-svc model 常量白名单校验，与 product-svc categories 种子数据同步维护（同 quality_standard 的两服务枚举同步口径）；前端 AD55 从 product-svc 拉品类树 L1 节点渲染下拉。**quality_standard 为可比较大小的固定枚举**（服务端常量校验，`TINYINT UNSIGNED`，前端 AD55 下拉渲染）：0 NONE（常规品质，无特定认证）< 1 SGS（第三方检验/验厂）< 2 ISO9001（质量管理体系）< 3 CE（欧盟合规）< 4 FDA（美国食品接触）< 5 LFGB（德国食品接触，最严）；**必填**（含 NONE=0）。**录入方为管理员**（admin/senior_admin，管理后台 AD55 维护），**注册不采集标签**（见 U2/U20）；**upsert 语义**：同品类重复提交=更新；标签操作前校验供应商存在（不存在/非供应商 → 404，防孤儿标签经事件传播 sourcing-svc）。同品类多认证 MVP 取最高等级单值（二期可扩展）。变更经 `user.supplier_tag.changed`（U15）同步 sourcing-svc |
| U10 | gRPC：`GetUser`（含 `sales_id` 字段，供 notify-svc 查询客户绑定的销售）/`GetUserStats` |
| U11 | 审计日志：登录/注册/角色变更/权限变更/销售分配/账号管理 |
| U12 | Kafka（Outbox）：`user.name.changed {user_id, new_name}`——事件保留为审计账；订单冗余名称列为下单时一次性快照，order-svc 不消费本事件 |
| U13 | 证书管理通过 user-svc REST 间接完成，内部持有 ca-svc gRPC client：管理后台负责列表/吊销/调试验签，**补发为用户自助**（公钥只能来自用户自己的浏览器，CL2 私钥托管模型，见 U21/前端 CL58；管理员对问题证书的处置是吊销，用户自行补发）。**证书列表不调用 ca-svc**（ca-svc 不提供 List/Get RPC）：直接分页查询 user_db 的 users 表冗余字段，返回 cert_id / 所属 user / cert_status / cert_issued_at 等关键信息 |
| U14 | gRPC `GetUserStats` — Dashboard 聚合（用户数/角色分布） |
| U15 | Kafka（Outbox）：`user.supplier_tag.changed` → sourcing-svc 同步标签副本。变更仅对新寻源生效，进行中竞价使用快照 |
| U16 | 客户管理 REST：列表（搜索/筛选/分页）+ 详情（**仅基础信息**：sales_id/region/注册时间等；**不含订单统计**——user-svc 无 order-svc 调用路径（§2.1），订单统计与订单历史由 gateway SSR 层聚合或前端按 customer_id 二次请求 order-svc 订单列表接口）；姓名变更 `PUT /api/v1/users/me/name`（登录态全角色，**仅本人由路径构造保证**——路径无 id，user_id 取自认证上下文，无资源归属校验：binding name required/trim/≤128、404 用户不存在、200 返回新 name、审计 user_name_changed；管理员改员工名走 U18 员工编辑，两条路径均同事务发布 UserNameChanged（审计账；订单冗余名称列为下单时一次性快照，不随事件回写，ganfanon.md S4/S5 快照口径）） |
| U17 | 客户销售绑定/变更 REST：**仅管理/高级管理可分配或更换绑定销售**——销售无权换绑客户销售（含本人名下客户；业务口径：销售是被分配者，不是分配决策者）。销售对客户列表/详情的查看权限不受影响（U16：仅见本人名下客户） |
| U18 | 员工管理 REST：列表+详情+创建+编辑+禁用/启用；创建时含工号 employee_no（管理员指定，全局唯一，重复工号 409）、language 字段（**必填**，见 U8 语言匹配——列 NOT NULL 无默认值）、region_id/country（管理员指定，同注册常量校验——两列均 NOT NULL 无默认值，不可缺省）、初始密码（同注册强度校验：min 8 位含字母+数字，前端 AD63 同步校验）并置 `must_change_password=1`（见 U6）。**编辑**（含 name/language/role；**name 变更时同事务发布 UserNameChanged 事件**——事件为审计账，订单冗余名称列为下单时一次性快照不随事件回写，ganfanon.md S4/S5 快照口径，与 U16 本人改名同口径）。**首个管理员引导（bootstrap）**：创建员工要求操作者为 senior_admin，而 senior_admin 本身也只能由本端点创建，存在引导死锁，故系统首个 senior_admin 经带外 CLI 子命令 `user-svc seed-admin` 创建：email/password 等经 K8s Secret 环境变量注入（不落仓库），幂等（已存在 senior_admin 则跳过，不覆盖不报错），置 must_change_password=1（初始密码带外交付，首登必换），cert 三字段 NULL（员工无 CA 证书）；部署时迁移完成后一次性 Job 或手工执行（见 DP3） |
| U19 | 供应商管理 REST：列表（搜索/筛选，含能力标签）+ 详情 |
| U20 | 供应商账号：供应商自注册（与客户注册同流程：邮箱+OTP+区域+提交公钥+即时 CA 签发），**唯一差异**为注册后 status='pending_review'；管理员审核 REST `POST /api/v1/admin/suppliers/:id/approve\|reject`：通过→status='active'，拒绝→status='disabled'（附审计原因）；**重复审核（非待审核状态，含并发双审核）→ 409**（事务内条件更新兜底，防发布冲突审核事件）。待审核账号登录拒绝并提示审核中。注册提交与审核结果分别发布通知事件 #31/#32（见 §七 通知矩阵，经 Outbox → notify-svc）。**审核与标签维护解耦**：审核仅变更账号状态；能力标签由管理员在审核前/后任意时刻维护（见 U9），无标签供应商不参与 sourcing 匹配（见 S4），业务自洽 |
| U21 | **证书管理 REST**（管理/高级管理，落地 U13）：① 证书列表 `GET /api/v1/admin/certificates` —— 分页查询 users 表冗余字段（见 U1），仅列出 `cert_id IS NOT NULL` 的记录，返回 `cert_id`/`cert_status`/`cert_issued_at` + 所属 user 邮箱/姓名，支持按 cert_status 筛选与用户邮箱/姓名模糊搜索（`q` 参数，SQL `LIKE`，与客户列表 U16 同款；列表为服务端分页，搜索必须是后端参数，前端无全量数据不可本地过滤）；分页遵守 GC23（默认 `page_size=20`、上限 100、响应含 `total`/`page`/`page_size`、SQL `LIMIT OFFSET`，使用 `pkg/db.Paginate`）。② 吊销/调试验签为管理员 REST 端点对 ca-svc gRPC 的编排，属敏感操作，按 GC8 校验操作者角色（管理/高级管理）。③ 补发为用户自助端点 `POST /api/v1/users/me/certificate/reissue`（登录态、仅本人、无角色门禁；入参 public_key_pem 为用户浏览器重新生成的新公钥）：先签发新证并覆盖 users 三字段，再吊销旧证（幂等；失败 ERROR + 补偿指标 + 审计，不影响成功响应）；无证可补 → 400。ca-svc client 连接见 §2.5、签发/吊销后 users 表同步逻辑见 U4、审计日志见 U11 |

> **进程崩溃边界：** 若 user-svc 在 ca-svc 签发成功后、写 user 记录前崩溃，Saga 补偿无法执行，ca-svc MySQL 中留下孤儿证书。可通过定时扫描清理（二期考虑）。

> **gRPC 调用方连接管理**：
> - 下游服务：**ca-svc**（`IssueCertificate` 写操作，非幂等，**永不重试**）
> - 连接方式：在 `main` 中为 ca-svc 创建**独立长连接** `*grpc.ClientConn`（`grpc.NewClient`），`defer Close()`，服务生命周期内复用同一连接（gRPC 连接创建含 TLS 握手 + HTTP/2 协商，必须复用而非每次请求新建）
> - **调用方认证：** gRPC client 拦截器链含 `grpcx.CallerServiceClientInterceptor("user-svc")`，自动注入 `x-caller-service` metadata
> - 拦截器链：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("user-svc"), grpcx.TimeoutInterceptor(3s))`（**无 Retry 拦截器**——`IssueCertificate`/`RevokeCertificate` 非幂等不重试；**无熔断器**——非幂等写操作熔断无意义）
> - K8s 部署：ca-svc 配 headless Service + `dns://ca-svc-headless.ceramic-trade.svc.cluster.local:8086` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - 超时：错误传递——3s 固定超时（ca-svc 内部沿用 propagated deadline）
> - **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[notify-svc, gateway]`。提供 `GetUser`/`GetUserStats`。

### 4.2 product-svc — 产品（:8082）

| # | 需求 |
|---|------|
| PR1 | 数据库迁移：products / categories / region_prices / media / outbox / outbox_dead_letter 表。**products 粒度为货号级**（材质×器型×确定规格×花色 = 一行，B2B 询盘报价制/订单生产制，无库存变体概念）：含 `base_price`（参考价，区域展示价 = base_price × region_prices 系数，见 PR13）/ `moq`（起订量，外贸报价第一要素）/ `specs JSON`（确定值结构化规格：直径/容量/高/重/装箱量等；承接浅盘/深盘、咖啡杯/茶杯等器型细分与筛选，不进分类树）；同款花色多尺寸 = 多个货号行，媒体经 media 表复用；**categories 为两级分类树**（结构与种子数据见 PR3） |
| PR2 | 产品 CRUD：状态（草稿/在售/下架） |
| PR3 | 两级分类树（categories 表 `parent_id` 邻接表，迁移随附种子数据，预留三级扩展不改表结构）：**L1 材质固定 5 类**——bone-china 骨瓷 / porcelain 瓷（含白瓷、新骨瓷、强化瓷）/ stoneware 炻器 / earthenware 陶 / glass 玻璃；**L2 功能器型 5 类（每材质下同款）**——plates 盘碟（餐盘/点心盘/浅盘/深盘/汤盘）/ bowls 碗（饭碗/汤碗/面碗/沙拉碗）/ cups-mugs 杯（咖啡杯/茶杯/马克杯/浓缩杯）/ sets 套装（餐具套组/咖啡茶具套组，外贸大单品类单列）/ serving 服务器皿（大浅盘/鱼盘/汤盅/糖缸奶盅/茶壶咖啡壶）。**节点标识用稳定英文 code（slug），展示名多语言独立存列**；产品 products.category_id 挂 L2 节点；**L1 材质 code 同时是供应商打标与寻源匹配的统一口径**（U9/S1/S4）；提供品类树查询 REST（客户端筛选、管理端产品表单与打标下拉数据源，见 AD47/AD55） |
| PR4 | 区域定价：同一产品按区域不同价格，客户端按区域自动展示 |
| PR5 | 媒体管理：MinIO 预签名上传 URL（PUT, 5min 过期），浏览器直传；预签名下载 URL（GET, 1h 过期） |
| PR6 | 文件限制：图片 ≤10MB，视频 ≤100MB；MIME 白名单 jpeg/png/webp/mp4 |
| PR7 | 异步缩略图生成（image→WebP 多尺寸） |
| PR8 | 产品搜索：名称+描述搜索，分类筛选（任意节点及其子树——选 L1 材质即覆盖其下全部器型），分页 |
| PR9 | gRPC：`GetProduct`/`ListProducts`/`GetProductPrice`/`GetProductStats` |
| PR10 | Kafka（Outbox）：`product.name.changed {product_id, new_name}`——事件保留为审计账；订单冗余 product_name 为下单时一次性快照，order-svc 不消费本事件（ganfanon.md S4 快照口径） |
| PR11 | 审计日志：产品创建/修改/删除/区域定价变更 |
| PR13 | 区域价格系数种子数据：全球按地理区域划分为固定9区域（东亚/东南亚/中东/西欧/中东欧/北美/南美/非洲/大洋洲），区域定义（ID↔名称）权威源在 user-svc（U1 regions 表）；product-svc 不建 regions 表，随 migration 初始化写入 `region_prices` 映射表（region_id + 每区域价格系数 `coefficient DECIMAL(5,2)`），仅为 region→价格系数的权威数据源，region_id 与 user-svc regions.id 对齐 |

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, gateway]`。提供 `GetProduct`/`ListProducts`/`GetProductPrice`/`GetProductStats`。

### 4.3 ca-svc — 模拟 CA 证书（:8086，纯 gRPC）

不直接面对客户端。注册/吊销由 user-svc 编排，验签由 contract-svc 编排。

| # | 需求 |
|---|------|
| CA1 | 启动时自签 CA 根证书（RSA 2048），证书 + AES-256-GCM 加密私钥持久化于 MySQL `ca_root` 表（权威源），启动时解密加载到进程内存；不设 Redis 缓存（每进程生命周期仅启动时读取一次，缓存无收益） |
| CA2 | gRPC `IssueCertificate` — 签发 X.509，接收 PEM 公钥，写 MySQL（不写 Redis 证书缓存，验签热路径 MySQL-first），返回 cert_id+证书 |
| CA3 | gRPC `VerifySignature` — 接收 cert_id+document_hash+signature，查 MySQL 证书记录后实时检查 CRL（Redis `ca:crl` Set 优先 + MySQL status 兜底），已吊销直接拒绝 |
| CA4 | gRPC `RevokeCertificate` — 更新 MySQL status=revoked + 同步 Redis CRL（Set），仅对未来生效 |
| CA5 | **CRL fail-closed 安全模型**：MySQL 不可用时 `VerifySignature` 拒绝并返回 gRPC `Unavailable`（绝不伪装成 `valid=false` 业务否定）；Redis CRL 不可用但 MySQL 正常时降级为纯 MySQL status 检查（WARN + `ca_crl_fallback_total` 递增）；两者均不可用 → 拒绝，不降级放行 |
| CA6 | 审计日志：证书签发/验证/吊销 |
| CA7 | MySQL 持久化：cert_id/user_id/public_key/status/issued_at/revoked_at/reason；Redis 仅承载 `ca:crl` 吊销集合（TOCTOU 窗口收窄，非性能加速，无 TTL），验签直接查 MySQL |
| CA8 | **gRPC 被调方认证：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[user-svc, contract-svc]`。不在白名单的调用方收到 `PermissionDenied` |

存储 MySQL+Redis（MySQL 权威源）。不参与 Kafka。gRPC Health Checking Protocol——**健康检查仅将 MySQL 作为硬依赖**：CA5 允许 Redis 故障时降级继续服务，Redis checker 不得纳入 gRPC 健康状态（否则 Redis 故障会导致 NOT_SERVING 甚至被 liveness 探针重启，与降级模型矛盾）。读操作（VerifySignature）可重试 2 次，写操作永不重试。

> **证书列表归属：** ca-svc 不提供 List/Get 类 RPC。管理后台"证书管理"页面的证书列表由 user-svc users 表冗余字段（`cert_id`/`cert_status`/`cert_issued_at`，见 U1/U4/U13/U21）直接查询支撑，ca-svc 仅负责签发/验签/吊销三个写读原语。
>
> **user-svc 侧配套落地项（Phase 2 实现 user-svc 时执行）：**
> 1. 迁移：users 表按 U1 新增 `cert_id` / `cert_status` / `cert_issued_at` 三列；
> 2. 同步逻辑：注册签发（U4）、管理后台吊销、用户自助补发（U21）在 ca-svc 调用成功后同步更新 users 表对应字段；
> 3. 证书列表 REST：按 U21 实现，分页查 users 表（GC23），不调用 ca-svc。

### 4.4 payment-svc — 模拟支付（:8085，纯 gRPC）

| # | 需求 |
|---|------|
| PAY1 | 数据库迁移：transactions 表（含 idempotency_key 唯一索引） |
| PAY2 | gRPC `Pay` — `idempotency_key`/`order_id`/`amount`/`payment_type`/`payment_method`。幂等键由 order-svc 按 `{order_id}-{payment_type}` 生成 |
| PAY3 | `payment_type` = DEPOSIT（定金）/ BALANCE（尾款） |
| PAY4 | `payment_method` = PAYPAL / ALIPAY / T_T |
| PAY5 | Redis 幂等去重：`idempotency_key` 为键，命中返回原结果（TTL 24h） |
| PAY6 | 支付模拟：90% 成功 / 10% 失败 |
| PAY7 | gRPC `Refund` — `idempotency_key`/`order_id`/`payment_type` |
| PAY8 | Refund 实现：查原支付记录 → 创建 REFUND 交易 → 更新原支付 status=REFUNDED。幂等键 `{order_id}-{payment_type}-REFUND` |
| PAY9 | Saga 补偿：订单取消时由 order-svc 调 Refund 退定金/尾款 |
| PAY10 | gRPC 接口仅供 order-svc 调用，客户端不直接访问 |
| PAY11 | gRPC `QueryPayment` — 超时后查询支付结果（区分"超时但成功"和"超时但失败"） |
| PAY12 | gRPC `QueryRefund` — 超时后查询退款结果 |
| PAY13 | Kafka（直接发布）：定金支付成功(#4) / 尾款支付成功(#18) / 退款成功 → notify-svc |
| PAY14 | 审计日志：支付成功/失败/退款 |
| PAY15 | gRPC `GetPaymentStats` — Dashboard（支付金额/成功率/退款金额/数量） |

gRPC Health Checking Protocol。超时 3s/5s。独立熔断器（5 次→30s）。永不重试（非幂等）。

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, gateway]`。提供 `Pay`/`Refund`/`QueryPayment`/`QueryRefund`/`GetPaymentStats`。

### 4.5 coupon-svc — 优惠券（:8087）

| # | 需求 |
|---|------|
| CO1 | 数据库迁移：coupon_templates / coupon_instances / coupon_usages / processed_events 表 |
| CO2 | 优惠券模板 CRUD |
| CO3 | 三种发放模式：定时（goroutine cron，Redis SETNX 领导选举，锁 TTL 30s + leader 每 10s 续约）/ 行为触发（消费 Kafka `order.completed`）/ 手动（后台） |
| CO4 | gRPC `ValidateCoupon`（只读可重试）：有效期/最低消费/区域限制 |
| CO5 | gRPC `RedeemCoupon`（不重试）：Redis SETNX 原子加锁防并发核销竞态（TTL 5s），行锁 `UPDATE status='used'` |
| CO6 | gRPC `RollbackCoupon`（不重试）：订单取消时恢复未使用 |
| CO7 | Redis 核销幂等去重 |
| CO8 | 核销超时后通过 `QueryCouponOperation` 幂等查询结果 |
| CO9 | gRPC `QueryCouponOperation` — 超时后查询核销/核验结果 |
| CO10 | Kafka（直接发布）：到期提醒(#25) / 新券发放(#26) / 核销(#27) → notify-svc |
| CO11 | 审计日志：创建/发放/核销 |

不使用 Outbox，但需 processed_events 表用于消费端幂等。

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc]`。

### 4.6 contract-svc — 合同与签章（:8090）

| # | 需求 |
|---|------|
| CT1 | 数据库迁移：contracts / signatures 表 |
| CT2 | gRPC `RenderContract` — 无状态合同 HTML 渲染（非 PDF）。order-svc 传入全部数据（客户名/地址/销售名/产品名/规格/单价/数量/总金额/支付条款），contract-svc 直接渲染不回查其他服务 |
| CT3 | gRPC `CoordinateSignature` — 接收 `{cert_id, document_hash, signature}` → 调 ca-svc `VerifySignature` 验签 |
| CT4 | 签名数据存储：时间戳 + IP |
| CT5 | 合同状态机：`draft → generated → signed → voided` |
| CT6 | gRPC `VoidContract`（不重试）：订单取消时标记作废 |
| CT7 | 审计日志：合同生成、签章验证、签章叠加 |
| CT8 | 签章重试幂等：以 `order_id` 去重，同一订单重复签章返回已有签名数据 |
| CT9 | Kafka（直接发布）：合同已生成(#5, 含合同链接) / 合同已签章(#6) → notify-svc |

PDF 在浏览器端生成（jsPDF/window.print()）。超时传播：order 设 3s → contract 取 `time.Until(deadline)` 调 ca-svc。

> **gRPC 调用方连接管理**：
> - 下游服务：**ca-svc**（`VerifySignature` 只读可重试，`CoordinateSignature` 内部调用验签）
> - 连接方式：在 `main` 中为 ca-svc 创建**独立长连接** `*grpc.ClientConn`（`grpc.Dial`），`defer Close()`，服务生命周期内复用同一连接
> - **调用方认证：** gRPC client 拦截器链含 `grpcx.CallerServiceClientInterceptor("contract-svc")`，自动注入 `x-caller-service` metadata
> - 拦截器链：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("contract-svc"), grpcx.TimeoutInterceptor(0), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))`（**TimeoutInterceptor 传 0** 触发 propagated deadline 模式——上游 deadline 透传，contract-svc 不固定超时；**Retry**——VerifySignature 只读可重试 2 次；**CB**——每下游独立实例）
> - 调用前 `ctx = grpcx.WithRetryable(ctx)` 标记只读操作可重试
> - K8s 部署：ca-svc 配 headless Service + `dns://ca-svc-headless.ceramic-trade.svc.cluster.local:8086` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - 与自身 gRPC server（`RenderContract`/`CoordinateSignature`/`VoidContract`）共用 `*grpc.Server`，无需额外连接管理
> - **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc]`

### 4.7 sourcing-svc — 采购寻源竞价（:8084）

| # | 需求 |
|---|------|
| S1 | 数据库迁移：sourcing_requests（含 `status VARCHAR(32) NOT NULL DEFAULT 'OPEN'` 竞价状态列 + **`category VARCHAR(64) NOT NULL` 目标品类（L1 材质 code，与供应商标签同粒度，见 U9/S4） + `quality_standard TINYINT UNSIGNED NOT NULL DEFAULT 0` 质量要求**——枚举与 user-svc U9 同款 6 值，消费 order.confirmed 自动生成时默认 0（无特定质量要求），跟单员手动发布时可指定更高要求）/ bids / supplier_tags（**副本表**：`supplier_id`/`category`/`quality_standard TINYINT UNSIGNED`/`updated_at`，PK `(supplier_id, category)`，消费 S5 全量覆盖同步，无 id 无 status——标签仅由管理员在审核后维护（user-svc U9/U20），副本中仅已打标签供应商，无需 status 过滤）/ outbox / outbox_dead_letter / processed_events 表 |
| S2 | 消费 Kafka `order.confirmed` → 自动生成采购需求单（按订单明细逐行生成，category 取明细快照的 L1 材质 code，见 O1） |
| S3 | 生成采购需求单后发布 Kafka 通知 #7（采购需求已发布）→ notify-svc → 目标供应商 WebSocket |
| S4 | 供应商匹配：**category 精确匹配（双方均为 L1 材质 code——打标粒度见 U9，寻源单粒度见 S1）+ quality_standard ≥ 需求要求**（质量等级覆盖，非精确匹配——供应商等级高于等于订单要求即匹配），基于本地供应商标签副本；标签变更仅对新寻源生效，进行中竞价使用快照。无标签供应商不被匹配（标签由管理员在审核后维护，见 user-svc U9/U20） |
| S5 | 消费 Kafka `user.supplier_tag.changed` → 同步本地供应商标签副本 |
| S6 | 供应商报价 REST：价格+交货期，校验报价截止时间 |
| S7 | 报价截止：超时自动截止 → 触发评分排序（S8）。截止前发布 Kafka 通知 #8（报价即将截止）→ notify-svc |
| S8 | 加权评分排序：**价格 60% + 交货期 30% + 历史质量 10%** |
| S9 | MVP 历史质量 DEFAULT NULL → 回退为仅价格+交货期评分 |
| S10 | Schema 预置：`on_time_rate DECIMAL(3,2) DEFAULT NULL` / `quality_pass_rate DECIMAL(3,2) DEFAULT NULL` |
| S11 | 跟单员审阅 Top 3 → 管理层审批 → 选定供应商。审阅提交后发布通知 #22（竞价审批请求），审批后 #23（竞价审批结果）→ notify-svc |
| S12 | 异常路径 1：管理层可不从 Top 3 选定，直接指定（`selection_source=management_directed`） |
| S13 | 异常路径 2：无有效报价 → 跟单员手动选取（`selection_source=manual`）→ 管理层审批 |
| S14 | 竞价生命周期状态机（独立于 order-svc，通过 Kafka 事件同步）。5 状态：`OPEN`（接受报价）→ `CLOSED`（报价截止评分中）→ `UNDER_REVIEW`（Top 3 审阅）→ `SUPPLIER_SELECTED`（供应商选定）→ 终态；`CANCELLED` 为取消终态 |
| S15 | 发布 Kafka `sourcing.review.started`（Outbox）→ order-svc 推进至 SOURCING_REVIEW；notify-svc 以不同 consumer group 消费推送 #9（报价已截止）通知 |
| S16 | 发布 Kafka `sourcing.supplier.selected`（Outbox，含 supplier_id）→ order-svc 推进至 SUPPLIER_SELECTED；notify-svc 推送 #10 通知 |
| S17 | 订单取消处理：消费 Kafka `order.cancelled`——`status` 在 `[OPEN, CLOSED, UNDER_REVIEW]` → 设为 `CANCELLED` + 通知已报价供应商；`status=SUPPLIER_SELECTED` 且未进入 `IN_PRODUCTION` → 释放供应商并通知中标方；`IN_PRODUCTION` 起不释放，`SHIPPED` 后不可取消；`status=CANCELLED` → 幂等忽略 |
| S18 | 与 order-svc 纯 Kafka 异步通信（无同步 gRPC）。里程碑事件一次 publish + 两个 consumer group。Dashboard 用 gRPC `GetSourcingStats` |
| S19 | 审计日志：寻源发布/报价排序/竞价选定/竞价审批 |
| S20 | gRPC `GetSourcingStats` — Dashboard 聚合接口（竞价状态概览 / 供应商参与度 / 完成质量 / 供应商分布） |
| S21 | REST `GET /api/v1/sourcing/suppliers/stats` — 供应商个体竞标成功率（supplier_id / total_bids / wins / win_rate），前端管理后台供应商管理模块展示。数据来源为 sourcing-svc 本地 bids 表 + `sourcing.supplier.selected` 事件，无需跨库 |

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, gateway]`。提供 `GetSourcingStats`。

### 4.8 review-svc — 评价（:8088）

| # | 需求 |
|---|------|
| RV1 | 数据库迁移：reviews / questions / answers / purchases / processed_events 表。评价/提问/回答分表存储 |
| RV2 | 消费 Kafka `order.completed` → 按 product_id 粒度写 purchases 表（`{user_id, product_id, order_id, purchased_at}`） |
| RV3 | 提交评价查 purchases 验证购买资格，`UNIQUE(user_id, product_id)` 确保一用户一产品最多一条评价 |
| RV4 | 后台审核：通过/驳回（审核后评价/回答才公开可见） |
| RV5 | 问答：客户提问（无需审核直接公开）+ 已购客户回答（查 purchases 验证资格）+ 后台审核回答 |
| RV6 | 评价图片通过 MinIO `review-media` bucket 上传；审核通过后才可公开读 |
| RV7 | 纯 Kafka 通信（无同步 gRPC 入站） |
| RV8 | 审计日志：评价提交/回答提交/评价审核/回答审核 |
| RV9 | Kafka（直接发布）：评价待审核(#24) / 审核通过(#28) / 审核驳回(#29) → notify-svc |

`order.completed` 事件须携带 `product_ids` 列表，供拆分为逐行购买记录。

> **gRPC 被调方：** review-svc 纯 Kafka 通信（RV7），无同步 gRPC 入站——暂不适用服务间认证拦截器。

### 4.9 order-svc — 订单编排核心（:8083）

#### 数据库

| # | 需求 |
|---|------|
| O1 | 迁移：orders / order_items / price_adjustments / fulfillment_progress / qc_reports / shipping / outbox / outbox_dead_letter / processed_events 表。orders 含 `version INT NOT NULL DEFAULT 0` 乐观锁列，所有状态推进和关键更新通过 `WHERE version = ?` 控制并发，版本冲突返回 409。**order_items 冗余 `product_name` 与 `category VARCHAR(64) NOT NULL`（产品所属 L1 材质 code）均为下单时一次性快照**——category 随 order.confirmed 事件携带，供寻源匹配（S1/S2），ganfanon.md 快照口径 |

#### 询盘与报价（inquiry）

| # | 需求 |
|---|------|
| INQ1 | 询价车管理：加/删/改数量。Alpine.js 客户端存储选品列表（product_id/quantity/snapshot_price），MVP 不持久化到服务端 |
| INQ2 | 客户"生成询盘单" → 提交选品列表 → 创建 DRAFT 订单（orders+order_items，含快照价格），关联绑定销售 |
| INQ3 | DRAFT 创建后发布通知 #1（新询盘）→ notify-svc → 绑定销售 |
| INQ4 | 路径 A（直接确认）：客户已通过在线客服和销售确认 → DRAFT → PENDING |
| INQ5 | 路径 B（销售改价）：销售在 DRAFT 上修改价格/条款 → price_adjustments 表（original_price 永不变） |
| INQ6 | 调价累计控制：`(current - original) / original × 100%`。≤10% 直接通知客户；>10% 提交主管审批 |
| INQ7 | 改价后发布通知 #3（询盘单价格已更新）→ 客户 |
| INQ8 | 调价 >10% 发布通知 #20（调价审批请求）→ 高级管理 |
| INQ9 | 审批完成发布通知 #21（调价审批结果）→ 销售 |
| INQ10 | 客户确认 DRAFT 价格 → DRAFT → PENDING |
| INQ11 | REST API：客户管理询价车/查看 DRAFT/确认价格、销售查看 DRAFT 列表/改价/提交审批、主管审批/驳回 |
| INQ12 | 审计日志：询盘单创建、价格修改、调价审批 |

#### 下单与取消（order）

| # | 需求 |
|---|------|
| OR1 | 状态机：`map[Status][]Status` 硬编码。12 状态含 CANCELLED。所有模块引用此定义作为单一事实来源 |
| OR2 | 支付状态独立维度：DRAFT 未支付 / PENDING 等待定金 / CONFIRMED~SHIPPED 定金已付 / COMPLETED 全款已付。与订单状态解耦 |
| OR3 | 客户视角状态映射：SOURCING/SOURCING_REVIEW/SUPPLIER_SELECTED → 统一"寻源排产中"。映射仅在 handler 层 |
| OR4 | **PENDING → CONFIRMED AND 门编排（同步 gRPC，顺序：coupon→contract→payment）：** 调 coupon-svc 核验/核销 + 调 contract-svc 签章 + 调 payment-svc 付定金。三者均成功才推进，任一失败触发已完成步骤的逆向补偿（OR13），补偿后状态保持 PENDING 客户可重试 |
| OR5 | 签章幂等：contract-svc 以 `order_id` 去重 |
| OR6 | CONFIRMED → SOURCING：写入 outbox 发布 `order.confirmed`，自身同步推进至 SOURCING |
| OR7 | 取消编排（Saga）：CONFIRMED~SUPPLIER_SELECTED → coupon 回滚 + payment 退款（幂等键 `{order_id}-{payment_type}-REFUND`）+ contract 作废 + 发布 `order.cancelled` → sourcing-svc 中止竞价。IN_PRODUCTION~QC_PASSED → 仅 contract 作废，不退定金不发 cancelled |
| OR8 | 取消规则：DRAFT~PENDING 无条件全额退款 / CONFIRMED~SUPPLIER_SELECTED 退定金+合同作废+中止竞价 / IN_PRODUCTION~QC_PASSED 不退定金+合同作废 / SHIPPED 后不可取消 |
| OR9 | 发布通知 #30（订单已取消）→ 客户+销售+跟单员+相关供应商 |
| OR10 | gRPC `GetOrderStats` — Dashboard（订单数/销售额） |
| OR11 | REST API：客户确认价格/查看订单列表详情（含状态时间线+支付状态）、销售/跟单员订单管理 |
| OR12 | 审计日志：状态推进、编排各步骤、AND 门补偿、取消操作 |
| OR13 | **AND 门部分失败补偿链（逆序补偿）：** coupon 成功但 contract 失败 → `RollbackCoupon`；coupon + contract 成功但 payment 失败 → `VoidContract` + `RollbackCoupon`。补偿失败 ERROR + `and_gate_compensation_failure_total` 递增 + 告警人工介入 |
| OR14 | 乐观并发控制：所有状态推进和关键更新携带当前 version，版本不匹配返回 409 |

#### 履约（fulfillment）

SUPPLIER_SELECTED 之后的物理流程：生产跟踪、质检、出货、尾款。sourcing-svc 选定后生命周期结束，后续全由 order-svc fulfillment 管理。

| # | 需求 |
|---|------|
| FF1 | 驻场监造确认生产开始 → SUPPLIER_SELECTED → IN_PRODUCTION。发布通知 #11（生产单已下发）→ 供应商+驻场 |
| FF2 | 驻场监造定期更新生产进度（工序/百分比），写入 fulfillment_progress。发布通知 #12（生产进度更新）→ 跟单员+销售 |
| FF3 | 生产完成 → 驻场质检 → IN_PRODUCTION → QC_CHECK |
| FF4 | 质检结果录入：通过/不通过 + 质检报告上传（MinIO `order-media` 预签名上传） |
| FF5 | 质检通过 → QC_CHECK → QC_PASSED。发布通知 #13（质检通过可安排出货）→ 跟单员。QC_PASSED 即货物备齐可出运 |
| FF6 | 质检不通过 → QC_CHECK → IN_PRODUCTION（返工）。发布通知 #14（质检不通过）→ 跟单员 |
| FF7 | 跟单员订舱确认 → 录入船名/航次/柜号/ETD → shipping 表。发布通知 #15（订舱已确认）→ 供应商+驻场 |
| FF8 | 跟单员"生成提单" → 根据 shipping+订单明细组装 → 浏览器端渲染 PDF（jsPDF/window.print()）→ 确认 → QC_PASSED → SHIPPED。发布通知 #16（邮件含提单）→ 客户；#17（订单已出运）→ 全部 |
| FF9 | 客户验收 → 调 payment-svc `Pay`（BALANCE）→ SHIPPED → COMPLETED。发布通知 #19（订单完成）→ 全部。写入 outbox `order.completed` → review-svc 记录已购资格 + coupon-svc 触发行为发券 |
| FF10 | REST API：驻场监造进度更新/质检录入、跟单员订舱确认/生成提单、客户确认验收 |
| FF11 | 审计日志：生产开始、质检结果、订舱确认、提单生成、尾款支付 |

#### 事件消费（event）

| # | 需求 |
|---|------|
| EV1 | 消费 `sourcing.review.started` → SOURCING → SOURCING_REVIEW |
| EV2 | 消费 `sourcing.supplier.selected` → SOURCING_REVIEW → SUPPLIER_SELECTED |
| EV3-EV4 | ~~消费 `product.name.changed`/`user.name.changed` 回写冗余名称列~~（2026-08-23 快照口径取消）：订单冗余名称列（product_name/customer_name/sales_name）为下单时一次性快照，不随改名事件回写；order-svc 不订阅这两个事件 |
| EV5 | `processed_events` 表幂等去重，处理成功手动 commit。重试耗尽 WARN + `kafka_dlq_total` |
| EV6 | Outbox Worker：轮询 outbox 表，PascalCase→dot.case 映射，注入 W3C trace header。使用 pkg/outbox 框架 |
| EV7 | 死信：delivery_attempts 达 10 → outbox_dead_letter + `outbox_dead_letter_total` 递增 |
| EV8 | 定时扫描：SOURCING 超 24h 未推进 → `order_stuck_total` 递增 + 告警 |
| EV9 | 审计日志：事件消费成功/失败、死信产生、卡单检测 |

> **gRPC 调用方连接管理**（4 个下游，最复杂）：
> - 下游服务：**payment-svc** / **contract-svc** / **coupon-svc** / **product-svc**
> - 连接方式：在 `main` 中为**每个下游**各创建**独立长连接** `*grpc.ClientConn`，`defer Close()`，服务生命周期内复用——4 个独立连接（不能共享——熔断器按下游隔离，且 K8s pod 路由可能不同）
> - **各下游独立熔断器实例**（`grpcx.NewCircuitBreaker(5, 30*time.Second)`，按 service name 标识）
> - 拦截器链配置（**各下游不同**）：
>   - `payment-svc`：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("order-svc"), grpcx.TimeoutInterceptor(3s))`（**无 Retry 无 CB**——`Pay`/`Refund` 非幂等，**永不可重试**且熔断器会让前端拿不到 idempotency_key 查询结果；关键路径 `Pay(BALANCE)` 用 5s 覆盖——通过 `ctx, cancel = context.WithTimeout(parent, 5*time.Second)` 在调用前手动覆盖 deadline，`TimeoutInterceptor` 取 `min` 即生效）
>   - `contract-svc`：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("order-svc"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))`（**`RenderContract` 可重试，`CoordinateSignature` + `VoidContract` 永不**——调用方按方法标记 `WithRetryable(ctx)` 区分）
>   - `coupon-svc`：同 contract-svc 配置（**`ValidateCoupon` 可重试，`RedeemCoupon` + `RollbackCoupon` 永不**）
>   - `product-svc`：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("order-svc"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2))`（**无 CB**——product-svc 按弹性策略表不设熔断；只读操作全可重试）
> - K8s 部署：每个下游配 headless Service + `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - **调用方认证：** 4 个 gRPC client 各含 `grpcx.CallerServiceClientInterceptor("order-svc")`，自动注入 `x-caller-service` metadata
> - 与自身 gRPC server（`GetOrderStats`）共用 `*grpc.Server`，无需额外连接管理
> - **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[gateway]`。提供 `GetOrderStats`。

### 4.10 notify-svc — 通知与实时通信（:8089）

#### WebSocket

| # | 需求 |
|---|------|
| N1 | WebSocket 端点 `GET /ws/chat?token=<JWT>`，握手阶段 JWT 验证 |
| N2 | 使用 pkg/jwtx 对称密钥验签，提取 user_id+role，拒绝无效 token。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥 |
| N3 | 客户-销售一对一聊天：基于 sales_id 路由 |
| N4 | Redis Pub/Sub 多副本路由底板：全局频道 + 本地连接表检查 |
| N5 | 用户-销售映射：WebSocket 连接建立时 gRPC 调 user-svc 查询 sales_id，缓存到连接上下文。仅连接时查询一次 |
| N6 | 供应商 WebSocket 使用相同 JWT 认证，按 `role=supplier` 区分路由 |

#### WebSocket 生命周期

| # | 需求 |
|---|------|
| N7 | 心跳：服务端每 30s ping，客户端 pong |
| N8 | 超时断开：60s 无 pong |
| N9 | 断线重连：客户端指数退避（1s/2s/4s/8s…上限 30s） |
| N10 | 连接上限：单实例最大连接数可配置，超限 503 |
| N11 | 多设备登录：同一用户允许多连接，所有活跃连接均收推送 |

#### 事件消费与通知路由

| # | 需求 |
|---|------|
| N12 | 消费 32 个通知事件（#1-#32，其中 #2 为 WebSocket 直传不经 Kafka），按 `target_user_ids` 路由推送 |
| N13 | 路由规则 — WebSocket+站内消息：#1, #4, #6, #8, #9, #10, #11, #12, #13, #14, #15, #17, #18, #19, #20, #21, #22, #23, #24, #27, #28, #29, #30, #31(供应商注册待审核，target 由 user-svc 本地解析全部管理/高级管理) |
| N14 | 路由规则 — WebSocket+站内消息+邮件：#3(询盘单价格更新), #5(合同生成,含合同链接), #7(采购需求发布), #32(供应商审核结果，审核通过时供应商尚无在线会话，邮件必达) |
| N15 | 路由规则 — 仅邮件：#16(提单录入,含电子提单附件), #25(优惠券到期), #26(新券发放) |
| N16 | MongoDB 存聊天记录/消息历史/站内消息（含 CRUD）；Redis 仅用于 Pub/Sub 路由 |
| N17 | MongoDB 索引初始化脚本（在 migrations/ 目录） |
| N18 | 不反向查询其他服务——所有事件 `target_user_ids` 由发布方解析完成 |
| N19 | SMTP 邮件发送：N15 三类纯邮件事件通过 SMTP 投递，支持附件 |
| N20 | 邮件发送失败处理：重试 + 死信 + 审计日志记录（不阻塞主流程） |

MongoDB 集合含 processed_events（event_id 唯一索引，Kafka 消费端幂等去重）。

> **gRPC 调用方连接管理**：
> - 下游服务：**user-svc**（N5 WebSocket 连接时调 `GetUser` 查询 sales_id；只读操作）
> - 连接方式：在 `main` 中为 user-svc 创建**独立长连接** `*grpc.ClientConn`（`grpc.Dial`），`defer Close()`，服务生命周期内复用同一连接
> - **调用方认证：** gRPC client 拦截器链含 `grpcx.CallerServiceClientInterceptor("notify-svc")`，自动注入 `x-caller-service` metadata
> - 拦截器链：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("notify-svc"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))`（只读操作全可重试 2 次；CB 独立实例；3s 固定超时）
> - 调用前 `ctx = grpcx.WithRetryable(ctx)` 标记可重试
> - K8s 部署：user-svc 配 headless Service + `dns://user-svc-headless.ceramic-trade.svc.cluster.local:8081` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - 注：N5 明确"仅连接时查询一次"——gRPC 调用低频（每个 WebSocket 连接 1 次），连接复用与查询频率解耦
> - **gRPC 被调方：** notify-svc 无 gRPC server 入站（仅 WebSocket + Kafka + SMTP），不适用服务间认证拦截器

---

## 五、Gateway 网关

### 5.1 路由与安全（:8080）

| # | 需求 |
|---|------|
| GW1 | JWT 鉴权（pkg/jwtx）保护所有受保护路由。验证后从 claims 提取 `user_id` 和 `role`，转发前**先剥离前端传入的同名 header 再注入** `X-User-ID` 和 `X-User-Role`（不剥离则前端可伪造身份），后端从 header 读取，不依赖前端传入。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥，禁止字面量 |
| GW2 | HTTP 路由转发：`httputil.ReverseProxy`，服务地址通过环境变量注入，路由表代码中集中定义。不做服务发现 |
| GW3 | 令牌桶限流（pkg/middleware）：按 IP + 按角色 |
| GW4 | 暴露 `/health` + `/ready` + `/metrics` |
| GW5 | 审计日志查询代理：代理 Elasticsearch 查询，供管理后台使用 |

**pkg/middleware 使用约定**（GW3 补充）

| # | 约定 |
|---|------|
| GW3a | 环境变量：IP 限流 `RATELIMIT_IP_RPS`（默认 10）；角色限流 `RATELIMIT_ROLE_RPS_<ROLE>`（role 取大写，如 `RATELIMIT_ROLE_RPS_CUSTOMER=5`） |
| GW3b | 推荐默认速率：customer 5 / supplier 10 / sales 15 / order_tracker 15 / inspector 10 / admin 20 / senior_admin 20 |
| GW3c | 角色限流不区分端点——所有 API 共享同一令牌桶。如需按端点差异化（如 `/api/v1/orders` vs `/api/v1/products`），创建多个 `RateLimitMiddleware` 实例通过 Gin Group 分别应用 |
| GW3d | burst 默认 `rps × 2`（2 秒突发窗口）。调用方可按需显式传入更大 burst（如 Dashboard 并发场景 `WithIPLimit(10, 30)`）。**必须确保 `burst ≥ rps`**，否则令牌桶永远无法使用超出 burst 的令牌 |
| GW3e | 集成测试须覆盖 jwtx → middleware 完整链路：设置 JWT secret、签发 token、通过 middleware 发起请求、验证角色限流生效。防止 jwtx context key 名变更导致角色限流静默失效 |

**健康端点豁免**（GW4 补充）

`/health`、`/ready`、`/metrics` 使用独立 Gin Group，不挂载 `RateLimitMiddleware`（这些端点是 K8s 探针和 Prometheus 抓取目标，被限流会导致 Pod 误杀或指标缺失）。

### 5.2 Dashboard 聚合

| # | 需求 |
|---|------|
| GW6 | 管理后台 Dashboard：errgroup 并行 gRPC 调用各服务统计接口。order-svc GetOrderStats、user-svc GetUserStats、product-svc GetProductStats、payment-svc GetPaymentStats、sourcing-svc GetSourcingStats。各服务统计按卡片独立渲染 |
| GW7 | 供应商 Portal Dashboard：Gateway SSR 渲染时 errgroup 并行调 sourcing-svc REST（按 supplier_id 过滤）+ order-svc REST。不经过管理后台 gRPC 路径 |
| GW8 | 部分降级：单服务失败独立报错（卡片显示"—"），不拖垮整页 |

> **gRPC 调用方连接管理**（Dashboard 聚合专用）：
> - 下游服务：**5 个 Dashboard 统计接口**——order-svc `GetOrderStats`、user-svc `GetUserStats`、product-svc `GetProductStats`、payment-svc `GetPaymentStats`、sourcing-svc `GetSourcingStats`（GW6）
> - 连接方式：在 `main` 中为**每个下游**各创建**独立长连接** `*grpc.ClientConn`，`defer Close()`，服务生命周期内复用——5 个独立连接（Dashboard 聚合并行调用，每服务独立熔断）
> - 拦截器链配置：5 个下游均为只读统计接口，**统一配置**：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("gateway"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))` + `ctx = grpcx.WithRetryable(ctx)` 标记
> - 各服务独立熔断器实例（`grpcx.NewCircuitBreaker(5, 30*time.Second)`，按 service name 标识）——GW8 部分降级依赖：单服务熔断不影响其他服务卡片
> - K8s 部署：每个下游配 headless Service + `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - 注：GW6 errgroup 并行 5 个 gRPC 调用时，**每个调用共享 3s 超时**（总耗时 ≤ 3s 而非 15s）——因 `TimeoutInterceptor` 注入 ctx deadline 后，5 个调用各自独立计时
> - GW7 供应商 Portal Dashboard 走 REST 路径，不经过本连接管理约束

### 5.3 SSR 模板渲染

| # | 需求 |
|---|------|
| GW9 | SSR 数据获取：模板渲染前通过 REST 调用后端服务获取数据（复用已有 REST API）。获取失败渲染错误页面（区分 502 与业务错误） |
| GW10 | 模板嵌入：`web/` 目录通过 `go:embed` 编译嵌入二进制 |
| GW11 | 布局系统：base 模板定义公共骨架，各页面模板继承。三端各一套 base |
| GW12 | HTMX partial 响应：检测 `HX-Request` 头，true 时仅渲染目标片段，false 时渲染完整页面 |
| GW13 | 三端模板组织：`web/client/`（客户）/ `web/admin/`（管理后台）/ `web/supplier/`（供应商） |
| GW14 | webrender 包内部隔离（仅暴露 `RenderPage`/`RenderPartial`），不依赖其他 gateway 包。后期可整体迁移为 web-svc |

WebSocket 不处理（notify-svc 独立管理）。TLS 不配置（K8s Ingress 终止）。无数据库。

---

## 六、前端

> 前端详细需求见 [requirements-frontend.md](requirements-frontend.md)，本章仅列页面总览与全局约束。

### 6.1 全局前端约束

适用于全部三端（客户/管理后台/供应商）。

**技术栈边界**

| # | 约束 |
|---|------|
| FW1 | CDN 引入，零构建，无 npm/webpack。JS/CSS 库通过 `<script>`/`<link>` 引入（HTMX/Alpine.js/Tailwind CSS/jsPDF） |
| FW2 | HTMX 处理服务器交互（表单/分页/筛选/状态更新），Alpine.js 处理纯客户端 UI 状态（弹窗/下拉/Tab）。不互相侵入 |
| FW3 | 手写原生 JS 仅限 WebSocket 客户端和 Web Crypto API 签章 |
| FW4 | 所有前端通过 gateway 统一访问 REST API。当前 SSR 同源不触发 CORS，Gateway CORS 为后续 web-svc 拆分预留；MinIO 直传依赖 MinIO CORS |
| FW5 | SSR 规则：首次加载走 SSR（完整 HTML），HTMX 局部刷新返回 partial。页面间 `hx-boost` 无刷新跳转 |

**认证与 Token**

| # | 约束 |
|---|------|
| FW6 | access token 存内存，refresh token 存 localStorage。过期自动续期，失败清存储跳登录 |
| FW7 | HTMX 请求自动携带 JWT（`hx-headers` 全局配置） |
| FW8 | 401 全局拦截：HTMX 请求 401 → refresh → 失败跳登录。WebSocket 401 → 断连 |
| FW9 | 前端不构造 `X-User-ID`/`X-User-Role`，由 Gateway 鉴权后注入 |

**错误处理与上传**

| # | 约束 |
|---|------|
| FW10 | 统一错误展示：解析 `message` 展示提示，`trace_id` 展示在详情中 |
| FW11 | 网络异常降级：超时/502 显示"服务不可用" + 重试按钮 |
| FW12 | 表单校验：客户端优先（Alpine.js/HTML5），服务端为最终防线 |
| FW13 | 文件校验：图片 ≤10MB，视频 ≤100MB，前端选择时即拦截 |
| FW14 | MinIO 直传：请求预签名 PUT URL（5min）→ 浏览器直传 → 成功后提交 object_key |
| FW15 | 图片预览：文件选择后 FileReader 本地缩略图，上传成功替换为 MinIO URL |

**WebSocket 与跨端**

| # | 约束 |
|---|------|
| FW16 | WebSocket URL：`wss://<host>/ws/chat?token=<JWT>`，notify-svc 握手验签 |
| FW17 | 心跳：客户端响应 30s ping 发送 pong。客户端侧 60s 无消息视为断线 |
| FW18 | 断线重连：指数退避 1s/2s/4s/8s…上限 30s，UI 显示连接状态 |
| FW19 | 多 Tab 共享连接：MVP 允许多连接，后期 SharedWorker |
| FW20 | 富文本渲染前 XSS 过滤（服务端为主） |
| FW21 | 三端共用同一套 REST API（`/api/v1/`），后期 Flutter 零后端改动 |
| FW22 | 日期 ISO 8601，前端按用户时区本地化 |
| FW23 | 金额统一最小单位（分/cent）传输，前端÷100 加货币符号 |

### 6.2 客户 Web — 完整产品形态

| 页面 | 核心功能 | 关联后端需求 |
|------|---------|-------------|
| 注册 | 邮箱+密码+国家+区域（按国家自动填，CL63）+语言+销售工号(可选，工号无效时系统自动分配并提示，CL62)+OTP。Web Crypto API 生成 RSA 密钥对，私钥存 IndexedDB，公钥随注册提交。cert_id 存 localStorage | U1-U5, CA1-CA4 |
| 登录 | 邮箱+密码 → JWT。自动续期 | U5-U6, J1-J11 |
| 账号安全（改密 + 补发证书） | 自主改密（U6）+ 私钥丢失/换设备/证书被吊销后自助重生成密钥对补发（公钥只能来自用户浏览器），供应商 Portal 同此流程 | U6, U21, CA2 |
| 首页 | SSR 产品推荐(新品/热销) + 优惠券展示 + 公告 + 客服悬浮按钮 | PR1, CO2 |
| 产品列表 | 分类筛选+搜索+分页(HTMX)，区域价格自动展示 | PR2, PR4, PR8 |
| 产品详情 | 图文+视频+评价(已审核)+问答+"加入询价车"按钮 | PR6-PR8, RV1-RV5, INQ1 |
| 在线客服 | WebSocket 聊天组件(各页面嵌入)，sales_id 路由，MongoDB 历史消息 | N1-N5, N16 |
| 询价车 | Alpine.js 全局 store 存储选品+优惠券选择+生成询盘单。切换页面不丢失，刷新丢失（MVP 不持久化） | INQ1-INQ2, CO4 |
| 询盘单 | DRAFT 详情+路径A直接确认+路径B调价状态展示+通知自动刷新 | INQ4-INQ10 |
| 下单/支付 | 订单确认页+支付方式选择+AND门结果展示+尾款入口 | OR4, PAY2-PAY4, FF9 |
| 合同签章 | 查看合同HTML+Web Crypto签名+提交+浏览器端 PDF+签章状态 | CT2-CT5, CT8 |
| 我的订单 | 订单列表(HTMX分页)+客户视角状态映射+详情(时间线+支付+产品)+取消+进度+质检+物流+确认验收 | OR1-OR3, OR8, OR11, FF1-FF10 |
| 评价 | 已购产品评价入口+评分+文字+图片(MinIO直传)+状态+问答 | RV2-RV6 |
| 消息中心 | 站内消息列表(HTMX)+详情+WebSocket实时推送+已读标记 | N12-N16 |

**安全约束：** Web Crypto API RSA 密钥对，私钥永不出浏览器（IndexedDB）；cert_id 存 localStorage；私钥读取需用户确认（MVP 点击确认即可）。

### 6.3 管理后台 Web — 功能优先

7 角色 RBAC 控制页面可见性和操作权限。

| 页面 | 使用角色 | 核心功能 | 关联后端 |
|------|----------|---------|----------|
| Dashboard | 全部(按权限) | 5服务统计卡片(errgroup并行，单服务降级)+按角色过滤数据 | OR10, PAY15, U14, PR9, S20 |
| 询盘管理 | 销售 | DRAFT列表+详情+在线客服+改价+调价累计+审批跟踪 | INQ1-INQ12 |
| 订单管理 | 销售/跟单/驻场/管理 | 多角色视图+详情+状态推进+取消+调价+角色过滤 | OR1-OR12, FF1-FF10, INQ5-INQ9 |
| 进度更新 | 驻场监造 | 生产开始确认+进度表单+历史时间线 | FF1-FF2 |
| 质检录入 | 驻场监造 | 质检表单+报告上传(MinIO)+通过/不通过 | FF3-FF6 |
| 采购寻源 | 跟单员 | 采购需求列表+报价收集+截止倒计时+评分结果+Top3审阅+异常路径2条+状态跟踪 | S2-S14, S17 |
| 审批中心 | 高级管理 | 调价审批+竞价审批分Tab+通过/驳回+历史归档 | INQ8-INQ9, S11-S13 |
| 产品管理 | 管理 | CRUD+区域定价+媒体上传+搜索 | PR1-PR9 |
| 客户管理 | 销售/管理 | 列表+详情+订单历史+销售绑定变更 | U16-U17 |
| 供应商管理 | 管理 | 列表+能力标签编辑+注册审核（供应商自注册+通过/拒绝） | U9, U15, U19-U20 |
| 优惠券管理 | 管理 | 模板CRUD+手动发放+统计 | CO1-CO11 |
| 评价审核 | 管理 | 待审评价/回答列表+通过/驳回 | RV4-RV5 |
| 用户管理 | 高级管理 | 员工账号CRUD+角色分配 | U7-U8, U18 |
| 审计日志 | 高级管理 | gateway代理ES查询+只读展示+HTMX分页 | §13.12 |
| 证书管理 | 管理/高级管理 | 证书列表+吊销+调试验签（补发为用户自助，见 U21/前端 CL58） | U13, U21, CA2-CA5 |
| 通知中心 | 全部 | Header角标+通知列表+WebSocket实时。销售收 #1/#3/#4/#18/#21/#30；跟单员收 #4/#9/#10/#13/#14/#15/#18；驻场监造收 #11/#15；高级管理收 #18/#20/#22/#23/#31；管理收 #18/#24/#28/#29/#31；供应商收 #32 | N12-N15 |

### 6.4 供应商 Web Portal — 功能优先

供应商自注册（与客户同流程，含即时 CA 签发），管理员审核通过后账号生效。仅查看与自己相关的数据（supplier_id 过滤）。

| 页面 | 核心功能 | 关联后端 |
|------|---------|----------|
| 注册/登录/改密 | 自注册（待审核提示）+邮箱密码登录（审核中 403 提示）+自主改密 | U2, U4-U6, U20 |
| Dashboard | 待报价数+中标数+进行中订单数（Gateway SSR errgroup 并行调 REST，单服务降级） | S6, S16, FF1-FF9, GW7 |
| 竞价单 | 待报价列表+详情+报价表单(价格+交期)+截止前可修改+截止通知 | S3, S6-S7 |
| 竞价记录 | 历史报价列表+中标记录+链接 | S6, S15-S16 |
| 采购单 | 已中标列表+详情+生产进度(只读)+订舱信息+出货通知 | FF1-FF2, FF7-FF8 |
| 消息 | WebSocket连接(role=supplier)+接收6类通知(#7/#11/#15/#17/#30/#32)+消息列表(只读) | N6, N12-N15 |

---

## 七、部署与基础设施

| # | 需求 |
|---|------|
| DP1 | K8s：11服务 Deployment + 6基础设施 StatefulSet（MySQL/Redis/Kafka/MongoDB/MinIO/ES）+ 3 Deployment（Jaeger/Prometheus/Grafana）+ 1 DaemonSet（Filebeat）。NetworkPolicy（集群内网最小放行）：user-svc :8081 仅放行 gateway/notify-svc（REST/gRPC 同端口，header 信任模型的身份防伪生产边界，见 GW1/FW9），ca-svc :8086 仅放行 user-svc/contract-svc，payment-svc :8085 仅放行 order-svc；各服务 metrics 端口仅放行 Prometheus |
| DP2 | Helm Chart：单 chart，环境区分 values（dev/staging/prod），每服务子模板 |
| DP3 | 迁移编排：Helm hook post-install/pre-upgrade Job 按序执行（pre-install 阶段 infra 尚未创建，不可用）；分批：batch 1（user/product/coupon/payment/ca）→ batch 2（sourcing→order→contract→review→notify 串行，对齐 §13.10）；notify-svc 为 MongoDB 索引初始化；Init container 轮询 MySQL 端口就绪；user-svc 首个 senior_admin 引导：迁移完成后一次性执行 `user-svc seed-admin`（见 U18，幂等） |
| DP4 | CD：`.github/workflows/cd.yml` 触发 ArgoCD 同步，ArgoCD 监控 helm/ 自动同步 k3s |
| DP5 | CI 流水线见 3.11 节 CI2 |
| DP6 | 可观测性：Prometheus /metrics + Grafana / OpenTelemetry→Jaeger / Filebeat→ES |
| DP7 | 备份：Velero PVC 快照 + MySQL CronJob mysqldump |
| DP8 | 本地开发：docker-compose.infra.yml + .env → viper；.env 中 localhost，容器内通过 compose environment 覆盖为容器名 |

---

*文档结束。*
