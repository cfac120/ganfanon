# CeramicTrade 项目实施计划

> **计划版本：** v2.0
> **日期：** 2026-06-12
> **基准需求：** `docs/superpowers/requirements.md`（基于 ganfanon.md v3.0）
> **工作模式：** 师父带徒弟（讲解 → 步骤 → 实现 → 审查 → 修改 → 通过）
> **开发纪律：** TDD（先测试再实现，每通过一个功能点 commit）、小步提交

---

## 目录

- [CeramicTrade 项目实施计划](#ceramictrade-项目实施计划)
  - [目录](#目录)
  - [前置说明](#前置说明)
    - [全局约束速查](#全局约束速查)
    - [构建顺序](#构建顺序)
    - [工作模式说明](#工作模式说明)
  - [三、共享包 pkg/](#三共享包-pkg)
    - [3.1 pkg/logger — 统一日志 ✅ 已完成](#31-pkglogger--统一日志--已完成)
    - [3.2 pkg/config — 统一配置 ✅ 已完成](#32-pkgconfig--统一配置--已完成)
    - [3.3 pkg/apperr — 统一错误码 ✅ 已完成](#33-pkgapperr--统一错误码--已完成)
    - [3.4 pkg/health — 健康检查 ✅ 已完成](#34-pkghealth--健康检查--已完成)
    - [3.5 pkg/jwtx — JWT 工具 ✅ 已完成](#35-pkgjwtx--jwt-工具--已完成)
    - [3.6 pkg/grpcx — gRPC 拦截器](#36-pkggrpcx--grpc-拦截器)
      - [讲解](#讲解)
      - [实施步骤](#实施步骤)
    - [3.7 pkg/db — 数据库封装](#37-pkgdb--数据库封装)
    - [3.8 pkg/middleware — HTTP 中间件](#38-pkgmiddleware--http-中间件)
    - [3.9 proto/ — Proto 定义](#39-proto--proto-定义)
    - [3.10 pkg/outbox — Outbox Worker 框架](#310-pkgoutbox--outbox-worker-框架)
    - [3.11 Makefile + CI 骨架](#311-makefile--ci-骨架)
    - [3.12 docker-compose.infra.yml](#312-docker-composeinfrayml)
  - [四、业务服务](#四业务服务)
    - [4.1 user-svc — 用户与权限](#41-user-svc--用户与权限)
    - [4.2 product-svc — 产品](#42-product-svc--产品)
    - [4.3 ca-svc — 模拟 CA](#43-ca-svc--模拟-ca)
    - [4.4 payment-svc — 模拟支付](#44-payment-svc--模拟支付)
    - [4.5 coupon-svc — 优惠券](#45-coupon-svc--优惠券)
    - [4.6 contract-svc — 合同与签章](#46-contract-svc--合同与签章)
    - [4.7 sourcing-svc — 采购寻源竞价](#47-sourcing-svc--采购寻源竞价)
    - [4.8 review-svc — 评价](#48-review-svc--评价)
    - [4.9 order-svc — 订单编排](#49-order-svc--订单编排)
    - [4.10 notify-svc — 通知与实时通信](#410-notify-svc--通知与实时通信)
  - [五、Gateway 网关](#五gateway-网关)
    - [5.1 路由与安全（GW1-GW5）](#51-路由与安全gw1-gw5)
    - [5.2 Dashboard 聚合（GW6-GW8）](#52-dashboard-聚合gw6-gw8)
    - [5.3 SSR 模板渲染（GW9-GW14）](#53-ssr-模板渲染gw9-gw14)
  - [六、前端](#六前端)
    - [6.1 全局前端约束（FW1-FW23）](#61-全局前端约束fw1-fw23)
    - [6.2 客户 Web（CL1-CL57）](#62-客户-webcl1-cl57)
    - [6.3 管理后台 Web（AD1-AD73）](#63-管理后台-webad1-ad73)
    - [6.4 供应商 Web Portal（SP1-SP22）](#64-供应商-web-portalsp1-sp22)
  - [七、部署与基础设施](#七部署与基础设施)

---

## 前置说明

### 全局约束速查

以下约束来自 requirements.md §一，所有模块实现时须遵守。**完整列表见 requirements.md §一**，此处列出高频约束：

| 约束 | 要点 |
|------|------|
| GC1 健康检查 | REST 服务暴露 `GET /health` + `GET /ready`；纯 gRPC 服务用 gRPC Health Checking Protocol |
| GC6 输入校验 | 所有 REST 输入通过 Gin binding 校验 |
| GC7 SQL 安全 | 禁止拼接 SQL，统一参数化查询 |
| GC8 权限校验 | 支付/签章/审批须校验权限 + 资源归属 |
| GC14 TDD | 先写测试再写实现 |
| GC15 Outbox | Outbox 表含 `trace_context` + `delivery_attempts` |
| GC16 Kafka 消费 | `processed_events` 幂等去重 + 指数退避重试 + 手动 commit |
| GC17 Redis Key | 必须带服务前缀 + TTL（CA 证书除外） |
| GC18 target_user_ids | 发布方在发布前完成用户解析 |
| GC19 Kafka Topic | 按服务聚合 8 个 topic，分区按业务实体 ID hash |
| GC20 独立 Database | 每服务独立 DB，禁止跨库 JOIN |
| GC23 REST 分页 | 默认 `page_size=20`，最大 100 |
| GC24 迁移工具 | 统一 `golang-migrate/migrate` |

### 构建顺序

基于 requirements.md §二依赖关系：

```
Phase 1: pkg/ 共享包
  logger → config + errors（并行）→ health / jwtx / grpcx / db（并行）→ middleware → outbox → proto/

Phase 2: 无外部依赖的核心服务（可并行）
  user-svc（→ ca-svc gRPC，注册时 Saga 编排）/ product-svc / ca-svc

Phase 3: 有服务间依赖的业务服务
  payment-svc → coupon-svc → contract-svc → sourcing-svc → review-svc
  order-svc 最后（编排 payment/coupon/contract/product）

Phase 4: 通信层
  notify-svc → gateway

Phase 5: 前端（依赖 gateway + notify-svc WebSocket）

Phase 6: 部署与基础设施（贯穿全流程）
```

### 工作模式说明

**师父带徒弟循环：** 讲解目标与原理 → 给出详细步骤 → 实现 → 审查 → 修改 → 确认通过。审查不通过则回到"修改"继续迭代。

**TDD 三步：** RED（写测试，确认 FAIL）→ GREEN（最小实现，确认 PASS）→ IMPROVE（重构，保持 PASS）。

**小步提交：** 每通过一个功能点（一个需求编号）就 `git commit`。提交信息格式：`feat(pkg/logger): <需求简述>`。

---

## 三、共享包 pkg/

### 3.1 pkg/logger — 统一日志 ✅ 已完成

> 统一的 zap logger 封装：Functional Options 初始化、dev/prod 双输出、lumberjack 轮转、W3C trace 注入、审计日志辅助方法。零内部依赖，所有后续模块的基础。

| 需求 | 状态 | 要点 |
|------|------|------|
| L1-L17 | ✅ | 全部 17 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**文件：** `pkg/logger/` (4 文件)。覆盖率 74.4%。

---

### 3.2 pkg/config — 统一配置 ✅ 已完成

> 统一的 viper 封装：.env 加载、环境变量覆盖、fail-fast 校验、BaseConfig 结构体（DB/Redis/Kafka/JWT/MinIO）。

| 需求 | 状态 | 要点 |
|------|------|------|
| C1-C7 | ✅ | 全部 7 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**文件：** `pkg/config/`。

### 3.3 pkg/apperr — 统一错误码 ✅ 已完成

> AppError 结构体、预定义错误码（40000-50999）、HTTP 状态映射、ErrorResponse JSON、gRPC 错误码映射 + IsTransient 瞬态判断。

| 需求 | 状态 | 要点 |
|------|------|------|
| E1-E8 | ✅ | 全部 8 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**文件：** `pkg/errors/`。

### 3.4 pkg/health — 健康检查 ✅ 已完成

> HealthHandler + ReadyHandler、Checker/NamedChecker 接口、内置 MySQL/Redis/Kafka Checker、gRPC Health Checking Protocol（动态 SERVING/NOT_SERVING 切换）。

| 需求 | 状态 | 要点 |
|------|------|------|
| H1-H6 | ✅ | 全部 6 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**文件：** `pkg/health/`。

### 3.5 pkg/jwtx — JWT 工具 ✅ 已完成

> JWT 签发/验证（HS256，access 15min / refresh 7d）、JWTAuthMiddleware、Refresh Token Rotation + 复用检测（WARN + Prometheus 计数器）+ 异常阈值吊销（5min 内 >3 次 → RevokeAll）。J0 密钥注入约定（统一从 `viper.GetString("jwt.secret")` 读取）。

| 需求 | 状态 | 要点 |
|------|------|------|
| J0-J10 | ✅ | 全部 11 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**已知限制：** `AnomalyDetector` 进程内计数，K8s 多副本下统计可能不准确。MVP 接受，后期考虑 Redis 共享计数。

**文件：** `pkg/jwtx/` (jwt.go + middleware.go + rotation.go + anomaly.go + metrics.go + 测试)。

### 3.6 pkg/grpcx — gRPC 拦截器

#### 讲解

**Why — 为什么需要统一 gRPC 拦截器**

order-svc 同步调用 4 个下游（payment/contract/coupon/product），contract-svc 调 ca-svc，user-svc 调 ca-svc，notify-svc 调 user-svc。如果每个调用方各自实现超时/重试/熔断，会出现配置分散、熔断器不隔离（一个下游故障拖垮所有调用）、重试策略不一致（非幂等支付被误重试）。

`pkg/grpcx` 将弹性策略封装为可组合的 `UnaryClientInterceptor`，调用方一行 `ChainUnaryClient` 组合。各拦截器独立可测，洋葱模型约束组合顺序，防止配置错乱。

**范围限定**：pkg/grpcx **仅提供 `UnaryClientInterceptor`**（调用方拦截器），不提供 `UnaryServerInterceptor`。被调方（如 order-svc 作为 server 被 gateway 调用）的超时/日志/鉴权由 OTel middleware 和 gRPC health 层处理，不在本模块范围内。

**What — 产出什么**

- `pkg/grpcx/timeout.go` — TimeoutInterceptor（G1-G2）
- `pkg/grpcx/circuitbreaker.go` — CircuitBreaker 状态机 + 拦截器（G3-G7）
- `pkg/grpcx/retry.go` — RetryInterceptor + WithRetryable（G8-G10, G12）
- `pkg/grpcx/chain.go` — ChainUnaryClient 组合入口（G11）
- `pkg/grpcx/metrics.go` — Prometheus 指标（熔断状态 + 重试计数）
- 各文件对应测试

**How — 设计原理**

1. **洋葱模型**：`ChainUnaryClient(Timeout, Retry, CB)` → Timeout(外) → Retry(中) → CB(内)。外层超时先触发——单次调用 3s 内无响应即失败，不浪费重试次数；Retry 在中间层，每次重试都经过内层 CB 累计计数；CB 在内层，记录每次实际发出的 gRPC 调用的结果，仅瞬态错误累加失败计数器。

2. **超时策略**：TimeoutInterceptor 在 ctx 无 deadline 时注入默认值（3s）；已有 deadline 时取 `min(remaining, defaultTimeout)`——若上游剩余时间大于默认值，收紧到默认值防止长超时穿透调用链；若上游剩余更短则透传（CLAUDE.md 规则："禁止各服务各自设固定超时"，`min()` 只是给上游 deadline 加安全上限，不是替换）。调用方通过传入更大的 `defaultTimeout`（如 5s）覆盖关键操作（支付/签章）。`context.WithTimeout` 返回的 `cancel` 必须 `defer cancel()` 防止 goroutine 泄漏。

3. **熔断器**：每个下游独立 `CircuitBreaker` 实例（以 `WithService(name)` option 标识）。状态机 Closed → Open（连续 5 次瞬态失败）→ HalfOpen（冷却 30s 后放行 1 次探测，`inProbe atomic.Bool` 保证同一时刻仅 1 个并发请求作为探测，其余请求同 Open 处理直接拒绝）→ Closed（成功）/ Open（失败，重新计时）。连续计数非滑动窗口——与 ganfanon.md §11.4 一致。所有状态变更写 WARN 日志。`sync.Mutex` 保护并发访问（gRPC 客户端多 goroutine 并发调用拦截器）。

**不使用熔断器的场景**：product-svc 按 gRPC 弹性汇总表不设熔断（仅超时），调用方应直接省略 CB 拦截器：`ChainUnaryClient(Timeout(3s), Retry(2))`。ca-svc 调用方（contract-svc/user-svc）使用 `propagated deadline` 而非固定超时，CB 仍适用但 TimeoutInterceptor 在 deadline 传播场景下退化为透传。各服务调用链弹性配置见 requirements.md §一 gRPC 弹性策略汇总表。

4. **瞬态错误分类**：依赖 `pkg/apperr.IsTransient(err)` 统一判定。`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted` 计入熔断；`InvalidArgument`/`NotFound`/`PermissionDenied` 不计入。`DeadlineExceeded` 在嵌套场景可能由上游超时传播引起（非本跳问题），但在本层无法区分来源，统一计入——上游超时也说明该路径耗时过长，熔断可减轻下游压力。

   **C-8 修复（防熔断器传染）**：`ErrCircuitOpen` **不**映射到 gRPC `Unavailable`——否则上游服务的 CB 拦截器会把它识别为瞬态错误并计入自己的 failCount，导致下游熔断触发上游熔断（熔断器传染，ca-svc 熔断后 contract-svc/user-svc 自己的 CB 也会被错误打开）。**`ErrCircuitOpen` 保留为 sentinel error**，由调用方在 CB 拦截器内**直接传出不包装**。外层 CB 拦截器收到 `ErrCircuitOpen` 时通过 `errors.Is(err, ErrCircuitOpen)` 识别 → **不调 RecordFailure**（非本服务失败，是上游熔断信号）。同理 Retry 拦截器收到 `ErrCircuitOpen` 也应直接返回不重试（G5 步骤已实现）。

   **`ErrCircuitOpen` 的 GRPCStatus 仍可返回 `Unavailable`**（作为对外暴露给非 grpcx 消费者的 gRPC code），但**对内（拦截器间传递）必须保持 sentinel error 原样**——这是 CB 拦截器"识别的依据"。

5. **重试**：仅 `WithRetryable(ctx)` 标记的调用可重试。最多 2 次，间隔 100ms ± 50ms 随机抖动（防重试波峰），每次前检查 `ctx.Done()`。**重试前过滤错误**：`ErrCircuitOpen`（电路已断开，重试无意义）或非瞬态错误（`InvalidArgument`/`NotFound`/`PermissionDenied`，调用方错误重试同样错误）直接返回不重试。重试耗尽（2 次均失败）记录 WARN 日志含 `service`/`method`/`error` 字段。调用方负责区分幂等/非幂等：只读操作（ValidateCoupon、VerifySignature、GetProduct）标记 retryable；非幂等写操作（支付、核销、证书签发/吊销）不标记——超时后通过幂等键查询结果。

6. **可观测性**：`grpc_circuit_breaker_state` gauge（按 service/state）供 Grafana 告警熔断状态；`grpc_retry_attempts_total` counter（按 service/method）跟踪重试频率。均注册到 `prometheus.DefaultRegisterer`。

---

#### 实施步骤

**G1：TimeoutInterceptor + deadline 传播**（需求 G1+G2）

> 需求 G1：`TimeoutInterceptor(defaultTimeout time.Duration) grpc.UnaryClientInterceptor` — 默认 3s，关键操作 5s。
> 需求 G2：ctx 已有 deadline 取 `min(remaining, defaultTimeout)`；`context.WithTimeout` 返回的 cancel 必须 defer 调用。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestTimeoutInterceptor_NoDeadline`：`context.Background()` → 拦截器注入 3s deadline。`TestTimeoutInterceptor_ExistingShorterDeadline`：ctx 已有 1s deadline → 保持 1s（min(1s, 3s)=1s）。`TestTimeoutInterceptor_ExistingLongerDeadline`：ctx 已有 10s deadline → 收紧到 3s（min(10s, 3s)=3s）。`TestTimeoutInterceptor_AlreadyExpired`：已过期 ctx → 返回 `DeadlineExceeded` 不 panic。`TestTimeoutInterceptor_CancelCalled`：验证 `context.WithTimeout` 返回的 cancel 被 defer 调用（用 spy context 或检查 goroutine leak）
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `TimeoutInterceptor(defaultTimeout)` → `d, ok := ctx.Deadline()` → !ok: `ctx, cancel := context.WithTimeout(ctx, defaultTimeout); defer cancel()` → `invoker`；ok: `remaining := time.Until(d)`，`if remaining > defaultTimeout` → `ctx, cancel := context.WithTimeout(ctx, defaultTimeout); defer cancel()` → `invoker`；否则直接透传 `invoker(ctx, ...)`（`remaining <= defaultTimeout`，不做二次包装） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): TimeoutInterceptor + deadline 传播（min 语义）` |

**G2：CircuitBreaker 状态机**（需求 G3+G4）

> 需求 G3：`NewCircuitBreaker(failThreshold, openDuration)` — 连续 5 次失败 → 熔断 30s。
> 需求 G4：Closed → (连续 5 次失败) → Open → (30s 冷却) → HalfOpen → (1 次探测成功) → Closed / (探测失败) → Open。HalfOpen 状态通过 `inProbe atomic.Bool` 保证同时仅 1 个请求作为探测，其余请求直接拒绝（同 Open）。提供 `Reset()` 方法手动强制恢复 Closed。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestCircuitBreaker_ClosedToOpen`：`NewCircuitBreaker(3, 100ms)`，记录 3 次失败 → Open。`TestCircuitBreaker_OpenToHalfOpen`：等待冷却后 `Allow()` 返回 true 且状态→HalfOpen。`TestCircuitBreaker_HalfOpenToClosed`：HalfOpen 时 `RecordSuccess()` → Closed。`TestCircuitBreaker_HalfOpenToOpen`：HalfOpen 时 `RecordFailure()` → 立即回 Open。`TestCircuitBreaker_HalfOpenOnlyOneProbe`：HalfOpen 状态下第 1 个 `Allow()` 返回 true，第 2 个并发 `Allow()` 返回 false。`TestCircuitBreaker_Reset`：Open 下调 `Reset()` → Closed + failCount=0 + inProbe=false。`TestErrCircuitOpen_GRPCStatus`：`status.Convert(ErrCircuitOpen).Code()` → `codes.Unavailable`。`TestErrCircuitOpen_IsSentinel`：`errors.Is(someErr, ErrCircuitOpen)` 对包装后的 ErrCircuitOpen 返回 true。`TestCircuitBreaker_Concurrent`：10 goroutine 并发调 `Allow` + `RecordFailure` → 无 data race。**`TestCircuitBreaker_HalfOpenProbeFailure`**：HalfOpen 探测期间 invoker 因 ctx cancel 返回 `context.Canceled` → 拦截器调 `RecordFailure()` → 状态回 Open（探测失败必须被捕获，否则熔断器卡在 HalfOpen） |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `CircuitBreaker` 结构体：`state`/`failCount`/`failThreshold`/`openDuration`/`openedAt`/`inProbe atomic.Bool`/`mu sync.Mutex`。`Allow() bool` — Open 且未到冷却 → false；Open 且冷却到 + `inProbe.CompareAndSwap(false, true)` 成功 → HalfOpen + true；Open 且冷却到但 CAS 失败（已有探测进行中）→ false；HalfOpen 且 `inProbe` 已设置（探测中）→ false；Closed / 无竞争 HalfOpen → true。**`Allow()` 只返回 bool，不返回 error**——`ErrCircuitOpen` 由调用方（G3 拦截器或调用方自身的重试逻辑）构造。`RecordSuccess()`：Closed 时重置 `failCount=0`；HalfOpen 时 → Closed + `inProbe.Store(false)` + WARN 日志（"circuit breaker closed"）。`RecordFailure()`：Closed 时递增 failCount，达阈值 → Open + `openedAt=now` + WARN 日志；HalfOpen 时 → Open + `inProbe.Store(false)` + WARN 日志（探测失败回 Open，包括 ctx cancel 场景）。`Reset()`：`mu.Lock()` → `state=Closed; failCount=0; inProbe.Store(false)` → INFO 日志（运维手动恢复）。**`RecordNonTransientFailure()`**：`mu.Lock()` → if `state==HalfOpen` → 视为探测失败 → 同 `RecordFailure()` 的 HalfOpen 分支；否则 noop（Closed 时不增 failCount，Open 时已被拒）。所有方法加锁保护。同文件定义 `var ErrCircuitOpen` sentinel error，实现 `GRPCStatus() *status.Status` 方法返回 `codes.Unavailable`（仅供**对外** gRPC 响应；**拦截器内部传递保持原样**，由 G3 防传染逻辑识别） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): CircuitBreaker 状态机（HalfOpen 单探测 + Reset）` |

**G3：CircuitBreakerInterceptor + 瞬态错误分类**（需求 G6+G7+C-8 防传染）

> 需求 G6：仅瞬态错误计入熔断计数。
> 需求 G7：InvalidArgument/NotFound/PermissionDenied 不计入。
> C-8 修复：ErrCircuitOpen 不触发外层 CB RecordFailure（防熔断器传染）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestCBInterceptor_RecordsTransient`：表驱动——invoker 返回 `Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted` 各 1 次 → cb 失败计数递增（验证 `RecordFailure` 被调）。`TestCBInterceptor_IgnoresCallerError`：表驱动——invoker 返回 `InvalidArgument`/`NotFound`/`PermissionDenied` 各 1 次 → cb 失败计数**不变**（验证 `RecordNonTransientFailure` 被调——`failCount` 不增不减，**不重置**避免被持续 4xx 清零）。`TestCBInterceptor_OpenCircuit`：cb 已 Open → invoker **不被调用**，返回 `ErrCircuitOpen`（不包装为 gRPC `Unavailable`，保留 sentinel error 供外层 CB 识别——C-8 防传染）。`TestCBInterceptor_NoCBPropagation`：模拟嵌套 CB（外层 A + 内层 B），B 熔断时返回 `ErrCircuitOpen` → A 拦截器收到该 err → **不调 RecordFailure**（`errors.Is(err, ErrCircuitOpen)` 识别） |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `CircuitBreakerInterceptor(cb)` → `cb.Allow()` false → **直接返回 `ErrCircuitOpen`**（不调 `status.Error` 包装）。true → `invoker` → `errors.Is(err, ErrCircuitOpen)` true → 直接返回 err（不 RecordFailure）→ 否则 `pkg/errors.IsTransient(err)` → true 时 `cb.RecordFailure()`，false 时 **`cb.RecordNonTransientFailure()`**（C-3 修复：保持 failCount 不变，不重置，避免攻击者持续 4xx 清零） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): CircuitBreakerInterceptor + 瞬态错误分类（防 4xx 清零 + 防熔断传染）` |

**G2 步骤 3 增补**：CircuitBreaker 结构体增加 `RecordNonTransientFailure()` 方法，**保持 failCount 不变**（与 `RecordFailure` 区分语义——后者递增，前者仅记录但不触发熔断）。

**G4：每下游独立实例 + 状态日志**（需求 G5）

> 需求 G5：每个下游独立熔断器实例，互不影响。状态变更写 WARN 日志含 service 标识。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestCB_PerServiceIsolation`：两个 CB 实例（payment-svc/coupon-svc），payment 熔断后 coupon 仍放行。`TestCB_StateChangeLogs`：zap/observer 验证 Closed→Open WARN 日志含 `"service":"payment-svc"` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | CB 构造函数接收 service name。状态变更处：`logger.L().Warn("circuit breaker opened", zap.String("service", cb.service))`。HalfOpen→Closed 和 HalfOpen→Open 同样 WARN |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): 每下游独立熔断器 + 状态变更日志` |

**G5：WithRetryable + RetryInterceptor**（需求 G8+G9+G10+G12）

> 需求 G8：`RetryInterceptor(maxRetries)` — 最多 2 次重试，仅幂等操作。
> 需求 G9：支付/核销不重试；超时后通过幂等键查询结果（调用方控制，不标记 WithRetryable 即可）。
> 需求 G10：重试间隔 100ms ± 50ms 随机抖动（防 thundering herd），每次前检查 ctx。
> 需求 G12：`WithRetryable(ctx)` 标记可重试；未标记的调用不被重试。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestWithRetryable`：`WithRetryable(ctx)` → `IsRetryable(ctx) == true`。`TestRetryInterceptor_RetriesOnTransient`：标记 retryable + invoker 前 2 次返回 `Unavailable`、第 3 次成功 → invoker 被调 3 次。`TestRetryInterceptor_SkipsCircuitOpen`：标记 retryable + invoker 返回 `ErrCircuitOpen` → 直接返回错误，重试 0 次。`TestRetryInterceptor_SkipsCallerError`：标记 retryable + invoker 返回 `InvalidArgument` → 直接返回错误，重试 0 次。`TestRetryInterceptor_NoRetryWithoutMarker`：未标记 retryable → invoker 失败仅 1 次。`TestRetryInterceptor_CtxCancelled`：标记 retryable 但 ctx 在重试间隔中 cancel → 不再重试。`TestRetryInterceptor_ExhaustionLogs`：标记 retryable + invoker 持续返回 `Unavailable` → 重试 2 次后返回错误 + zap/observer 验证 WARN 日志含 `service`/`method` 字段 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `type retryableKey struct{}` → `WithRetryable`/`IsRetryable`。`RetryInterceptor(maxRetries)` → invoker → 失败时先检查：`errors.Is(err, ErrCircuitOpen)` 或 `!pkg/errors.IsTransient(err)` → 直接返回不重试。`IsRetryable(ctx)` + 未达上限 → `jitter := time.Duration(50+rand.Intn(101)) * time.Millisecond` → `time.Sleep(jitter)` → `ctx.Done()` 检查 → 重试。重试耗尽后 `logger.L().Warn("retry exhausted", zap.String("service", service), zap.String("method", method), zap.Error(lastErr))` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): WithRetryable + RetryInterceptor（错误过滤 + 抖动 + 耗尽日志）` |

**G6：ChainUnaryClient 洋葱组合**（需求 G11）

> 需求 G11：`ChainUnaryClient(interceptors ...) grpc.UnaryClientInterceptor` — 按传入顺序外→内包裹。典型：`ChainUnaryClient(Timeout(3s), Retry(2), CB(cb))`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestChainUnaryClient_Order`：spy interceptor 数组，验证外层先于内层执行（Timeout 先于 Retry 先于 CB）。`TestChainUnaryClient_Integration`：组合真实 Timeout+Retry+CB → 模拟失败场景 → 验证重试次数和熔断计数正确递增 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `ChainUnaryClient(interceptors ...)` → 从右向左 reduce：最右包裹 invoker，依次向左包裹，返回最外层拦截器。执行时顺序为 `interceptors[0](interceptors[1](...(invoker)))` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): ChainUnaryClient 洋葱组合` |

**G7：Prometheus 指标（C-13 补全）**

> 需求：`grpc_circuit_breaker_state` gauge（按 service/state 标签） + `grpc_retry_attempts_total` counter（按 service/method 标签）。What-产出段已声明 `pkg/grpcx/metrics.go`，但 G1-G6 实施步骤遗漏——本步骤补齐。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestMetrics_CBStateGaugeOnTransition`：CB Closed→Open 后 `testutil.ToFloat64(circuitBreakerStateGauge.WithLabelValues("payment-svc","open"))` = 1；`TestMetrics_RetryAttemptsCounter`：RetryInterceptor 第 1 次重试后 `testutil.ToFloat64(retryAttemptsTotal.WithLabelValues("payment-svc","Pay"))` 递增 1 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `pkg/grpcx/metrics.go` 定义：`circuitBreakerStateGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "grpc_circuit_breaker_state", Help: "..."}, []string{"service","state"})` + `retryAttemptsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "grpc_retry_attempts_total", Help: "..."}, []string{"service","method"})` + `init()` 注册到 `prometheus.DefaultRegisterer`。`CircuitBreaker.Allow()` 状态转换（Closed→Open、HalfOpen→Closed/Open）处调 `circuitBreakerStateGauge.WithLabelValues(service, state.String()).Set(1)` + 旧状态 `.Set(0)`。`RetryInterceptor` 重试循环内每次重试 `retryAttemptsTotal.WithLabelValues(service, method).Inc()` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/grpcx): Prometheus 指标（CB 状态 gauge + 重试 counter）` |

依赖：
- `pkg/errors`（`IsTransient(err)` — 瞬态错误判定，供 CB 和 Retry 拦截器使用）
- `pkg/logger`（状态变更 WARN/INFO 日志、重试耗尽 WARN 日志）
- `github.com/prometheus/client_golang`（Prometheus 指标注册与导出）
- `google.golang.org/grpc`（拦截器类型定义、`status`/`codes` 包）

与 health/db 可并行开发。G1 和 G2-G4 可并行；G5 建议在 G1 之后（重试需超时上下文）；G6 在所有拦截器完成后组合；G7 可与 G3/G5 并行。

**调用方连接管理约束已分散到各服务需求章节**（4.1 user-svc / 4.6 contract-svc / 4.9 order-svc / 4.10 notify-svc / 五 Gateway），各服务实施时按各自下游服务列表建立独立连接。3.6 章节仅提供 `pkg/grpcx` 拦截器库本身，不再集中描述。

---

### 3.7 pkg/db — 数据库封装

> 提供 MySQL 连接工厂和基于 `db:` struct tag 的列名→字段映射 Scan，消除手动 `rows.Scan(&a, &b, &c)` 的列顺序错误风险。不引入 ORM。

| 需求 | 实施要点 |
|------|---------|
| D1 NewMySQL | 连接池：MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping |
| D2 ScanRows | 列名→结构体字段映射，dest 为 `*[]*Struct`，基于 `db:` tag |
| D3 ScanRow | 单行版本，传播 `sql.ErrNoRows` |
| D4-D5 | 无匹配列 tag 跳过不报错；无对应列保持零值。仅平铺列→平铺 struct，不支持嵌套 |

依赖：config + logger。

---

### 3.8 pkg/middleware — HTTP 中间件

> 为 gateway 提供令牌桶限流中间件（按 IP + 按角色），防止单个客户端压垮后端。

| 需求 | 实施要点 |
|------|---------|
| M1 IP 限流 | 令牌桶，每 IP 速率可配置（默认 10 req/s，`RATELIMIT_IP_RPS`），超限 429 |
| M2 角色限流 | 按 JWT role 不同速率（`RATELIMIT_ROLE_RPS_<ROLE>`） |
| M3 中间件集成 | `RateLimitMiddleware()` Gin handler，注册到路由 |

依赖：jwtx + logger。

---

### 3.9 proto/ — Proto 定义

> 集中管理所有 gRPC 服务的 Protobuf 契约，通过 buf 编译生成 Go 代码，确保服务间通信契约一致。

| 需求 | 实施要点 |
|------|---------|
| P1-P2 buf 配置 | `buf.yaml`（lint + breaking change）+ `buf.gen.yaml`（Go 代码生成到 `proto/gen/go/`） |
| P3 共享消息 | `common/v1/common.proto`：Pagination / Money / Address |
| P4 服务 proto | 各服务目录：`user/v1/` / `product/v1/` / `order/v1/` / `payment/v1/` / `ca/v1/` / `coupon/v1/` / `contract/v1/` / `sourcing/v1/` / `review/v1/` / `notify/v1/` |
| P5 package 命名 | `ceramic_trade.<service>.v1` |
| P6 make proto | `make proto` 一键生成 |
| P7 gRPC 文档 | `protoc-gen-doc` 生成 Markdown/HTML |
| P8 REST 文档 | swaggo/swag 注解，Swagger UI 挂载 gateway `/api/docs` |
| P9 废弃接口 | `Deprecation: true` + `Sunset: <date>`，保留 30 天（GC5） |

无代码依赖，可与其他所有 pkg 模块并行开发。

---

### 3.10 pkg/outbox — Outbox Worker 框架

> 为 4 个 Outbox 服务（order/product/user/sourcing）提供通用 Worker 框架，封装轮询→Kafka 投递→重试→死信完整链路。各服务仅实现事件序列化接口和表名配置。

| 需求 | 实施要点 |
|------|---------|
| OB1 通用框架 | 封装在 pkg/outbox，4 服务共用 |
| OB2 Outbox 表 | `id`/`aggregate_id`/`event_type`(PascalCase)/`payload`(JSON)/`delivery_attempts`(默认0,上限10)/`trace_context`(TEXT, W3C JSON)/`created_at`/`published_at` |
| OB3 轮询 | 周期读取 `published_at IS NULL`，间隔和批量大小通过配置注入 |
| OB4 Kafka 投递 | 发布到对应 topic，注入 W3C traceparent/tracestate 消息头 |
| OB5 失败重试 | `delivery_attempts` 递增 + 指数退避，耗尽(10次)移入 `outbox_dead_letter` |
| OB6 死信告警 | `outbox_dead_letter_total` 递增 + Grafana 告警 |
| OB7 消费端模式 | `processed_events` 表幂等去重 + 应用层重试(指数退避 1s/2s/4s…上限 30s, 最多 5 次) + 重试耗尽 WARN + `kafka_dlq_total` + 处理成功手动 commit |
| OB8 直接发布 | 非 Outbox 服务（payment/contract/coupon/review）直接发布 Kafka |

`event_type` 双轨制：表内 PascalCase，Kafka dot.case，Worker 内映射。

依赖：logger + config + db。

---

### 3.11 Makefile + CI 骨架

> 提供项目级构建/测试/部署命令入口和 GitHub Actions CI 流水线。

| 需求 | 实施要点 |
|------|---------|
| CI1 make target | `migrate-up`/`migrate-down`/`docker-build`/`docker-push`/`dev-up`。迁移分批执行 |
| CI2 CI 流水线 | `.github/workflows/ci.yml`：checkout→lint(golangci-lint+proto lint)→test(go test -race -cover)→docker build→push GHCR |
| CI3 测试分层 | 单元(commit)→集成(testcontainers-go, PR)→契约(proto lint, PR)→E2E(合并 main 前) |
| CI4 镜像仓库 | `ghcr.io/ceramic-trade/<service>` |

---

### 3.12 docker-compose.infra.yml

> 已完成（commit 88162c0）。提供本地开发基础设施：MySQL/Redis/Kafka/MongoDB/MinIO/ES/Filebeat/Jaeger/Prometheus/Grafana 共 10 个容器。作为后续所有服务本地开发的依赖基础。

---

## 四、业务服务

### 4.1 user-svc — 用户与权限

> 用户注册登录、RBAC 7 角色权限、销售自动分配引擎、供应商能力标签。依赖 ca-svc gRPC（注册时签发证书），数据库 MySQL(user_db)，使用 Outbox 发布 Kafka 事件。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| U1 | 数据库迁移：users / roles / user_roles / supplier_tags / regions / outbox 表 | GC24 |
| U2 | 注册：邮箱 OTP 验证码，区域选择（引用 product-svc PR13 固定区域种子数据存入 `region_id`），bcrypt 密码哈希，默认角色分配 | GC6, GC7 |
| U3 | 销售分配：可选填销售工号→直接绑定，未填→自动分配引擎 | GC8 |
| U0 | gRPC 调用方初始化（pkg/grpcx）：`main` 中为 ca-svc 创建独立长连接 `*grpc.ClientConn`（`defer Close()`），拦截器链 `ChainUnaryClient(Timeout(3s), CB(ca-svc))`——签发/吊销不重试（非幂等） | §3.6 |
| U4 | 注册调 ca-svc gRPC `IssueCertificate` → 成功存 cert_id → 失败 Saga 补偿 `RevokeCertificate` | GC8, §2.1 gRPC 弹性 |
| U5 | 登录：邮箱+密码 → access token(15min) + refresh token(7d) | GC6 |
| U6 | Token 刷新 `POST /api/v1/auth/refresh` + rotation + 复用检测 + 异常吊销 | GC6, J8-J10 |
| U7 | RBAC 7 角色权限中间件 | GC8 |
| U8 | 销售自动分配算法：负载因子(权重最高) + 语言因子 + 业绩因子(微调) | — |
| U9 | 供应商能力标签 CRUD（品类+质量标准），user-svc 为权威数据源 | GC20 |
| U10 | gRPC：`GetUser`/`ListUsers`/`GetSalesList`/`GetUserStats` | — |
| U11 | 审计日志：登录/注册/角色变更/权限变更/销售分配/账号管理 | L14-L17 |
| U12 | Kafka(Outbox)：`user.name.changed` → order-svc 同步冗余字段 | GC15, GC18, GC19 |
| U13 | 证书管理 REST（内部调 ca-svc gRPC）：补发/吊销/调试验签 | GC8 |
| U14 | gRPC `GetUserStats` — Dashboard 聚合 | — |
| U15 | Kafka(Outbox)：`user.supplier_tag.changed` → sourcing-svc 同步标签副本 | GC18, GC19 |
| U16 | 客户管理 REST：列表(搜索/筛选/分页)+详情(基础信息+订单统计) | GC23 |
| U17 | 客户销售绑定/变更 REST | GC8 |
| U18 | 员工管理 REST：列表+详情+创建+编辑+禁用/启用 | GC8 |
| U19 | 供应商管理 REST：列表(搜索/筛选，含能力标签)+详情 | GC23 |
| U20 | 供应商账号创建 REST：管理员创建(邮箱+密码+supplier 角色) | GC8 |

**实施顺序建议：** U1 → U5/U6（认证基础）→ U0（gRPC client 初始化）→ U2/U4（注册+CA 集成）→ U3/U8（销售分配）→ U7（RBAC）→ U9/U15（供应商标签）→ U10/U14（gRPC）→ U12（Kafka Outbox）→ REST API(U16-U20) → U11（审计日志收尾）。

---

### 4.2 product-svc — 产品

> 产品 CRUD、多级分类、区域定价、MinIO 媒体管理、搜索。区域定义为权威数据源（regions 种子数据）。数据库 MySQL(product_db)，使用 Outbox。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| PR1 | 数据库迁移：products / categories / region_prices / media / outbox 表 | GC24 |
| PR2 | 产品 CRUD：状态（草稿/在售/下架） | GC6, GC7 |
| PR3 | 多级分类树 | — |
| PR4 | 区域定价：同一产品按区域不同价格 | GC20 |
| PR5 | MinIO 预签名上传 URL(PUT, 5min)+下载 URL(GET, 1h) | — |
| PR6 | 文件限制：图片≤10MB，视频≤100MB；MIME 白名单 jpeg/png/webp/mp4 | GC6 |
| PR7 | 异步缩略图生成(image→WebP 多尺寸) | — |
| PR8 | 产品搜索：名称+描述搜索，分类筛选，分页 | GC7, GC23 |
| PR9 | gRPC：`GetProduct`/`ListProducts`/`GetProductPrice`/`GetProductStats` | — |
| PR10 | Kafka(Outbox)：`product.name.changed` → order-svc | GC15, GC18, GC19 |
| PR11 | 审计日志：产品创建/修改/删除/区域定价变更 | L14-L17 |
| PR13 | 区域种子数据：固定 8 区域(东亚/东南亚/中东/欧洲/北美/南美/非洲/大洋洲)，含 `coefficient`，随 migration 初始化 | — |

**实施顺序建议：** PR1 → PR2/PR3（产品 CRUD 基础）→ PR13（区域种子数据）→ PR4（区域定价）→ PR5-PR7（媒体管理）→ PR8（搜索）→ PR9/PR10（gRPC + Kafka）→ PR11（审计）。

---

### 4.3 ca-svc — 模拟 CA

> 纯 gRPC 服务（:8086）。自签 CA 根证书、签发 X.509 用户证书、验签、吊销。MySQL 持久化 + Redis 热缓存(Cache-Aside)。不直接面对客户端，不参与 Kafka。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| CA1 | 启动时自签 CA 根证书(RSA 2048)，存 Redis + MySQL | GC17 |
| CA2 | gRPC `IssueCertificate` — 签发 X.509，返回 cert_id+证书 | GC8 |
| CA3 | gRPC `VerifySignature` — 检查 CRL(Redis+MySQL fallback)，已吊销直接拒绝 | GC8 |
| CA4 | gRPC `RevokeCertificate` — MySQL status=revoked + Redis CRL Set，仅对未来生效 | GC8 |
| CA5 | CRL 不可用 → `VerifySignature` 拒绝并返回临时不可用错误(fail-closed) | — |
| CA6 | 审计日志：证书签发/验证/吊销 | L14-L17 |
| CA7 | MySQL 持久化 + Redis 热缓存。读操作(VerifySignature)可重试 2 次，写操作永不重试 | GC1(gRPC Health), §2.1 gRPC 弹性 |

**实施顺序建议：** CA7(DB 迁移) → CA1(CA 根证书) → CA2(签发) → CA4(吊销) → CA3(验签) → CA5(CRL 容错) → CA6(审计 收尾)。

---

### 4.4 payment-svc — 模拟支付

> 纯 gRPC 服务（:8085）。模拟支付（90%成功/10%失败）、幂等键去重、退款。MySQL(payment_db) + Redis(幂等缓存)。只供 order-svc 调用。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| PAY1 | 数据库迁移：transactions 表(含 idempotency_key 唯一索引) | GC24 |
| PAY2-PAY4 | gRPC `Pay`：idempotency_key/order_id/amount/payment_type(DEPOSIT/BALANCE)/payment_method(PAYPAL/ALIPAY/T_T) | GC8 |
| PAY5 | Redis 幂等去重：`pay:idem:{key}` TTL 24h | GC17 |
| PAY6 | 支付模拟：90%成功/10%失败 | — |
| PAY7-PAY8 | gRPC `Refund`：查原交易→创建 REFUND→更新原交易 status=REFUNDED。幂等键 `{order_id}-{payment_type}-REFUND` | GC8 |
| PAY9 | Saga 补偿：订单取消时 order-svc 调 Refund | §2.1 gRPC 弹性 |
| PAY10 | gRPC 仅供 order-svc 调用，客户端不直接访问 | — |
| PAY11-PAY12 | gRPC `QueryPayment`/`QueryRefund` — 超时后查询结果 | §2.1 gRPC 弹性 |
| PAY13 | Kafka(直接)：支付成功/退款成功 → notify-svc | GC18, GC19 |
| PAY14 | 审计日志：支付成功/失败/退款 | L14-L17 |
| PAY15 | gRPC `GetPaymentStats` — Dashboard | — |

**实施顺序建议：** PAY1 → PAY2-PAY6(Pay 核心) → PAY11(QueryPayment) → PAY7-PAY8(Refund) → PAY12(QueryRefund) → PAY9(Saga 补偿) → PAY13(Kafka) → PAY14(审计) → PAY15(Dashboard)。

**关键约束：** gRPC Health Checking Protocol (GC1)。永不重试(非幂等)。独立熔断器(5次→30s)。超时 3s/5s。

---

### 4.5 coupon-svc — 优惠券

> 优惠券模板 CRUD、三种发放模式(定时/行为触发/手动)、核销验证与回滚。MySQL(coupon_db) + Redis(核销去重/领导选举)。gRPC 供 order-svc 调用，Kafka 直接发布通知事件。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| CO1 | 数据库迁移：coupon_templates / coupon_instances / coupon_usages / processed_events 表 | GC24 |
| CO2 | 优惠券模板 CRUD | GC6, GC7 |
| CO3 | 三种发放：定时(goroutine cron + Redis SETNX 领导选举, 锁 TTL 30s + 每 10s 续约)/行为触发(消费 `order.completed`)/手动 | GC16, GC17 |
| CO4 | gRPC `ValidateCoupon`(只读可重试)：有效期/最低消费/区域限制 | §2.1 gRPC 弹性 |
| CO5 | gRPC `RedeemCoupon`(不重试)：Redis SETNX 防并发竞态(TTL 5s) + 行锁 UPDATE status='used' | GC17, §2.1 gRPC 弹性 |
| CO6 | gRPC `RollbackCoupon`(不重试)：订单取消恢复未使用 | §2.1 gRPC 弹性 |
| CO7 | Redis 核销幂等去重：`coupon:idem:{key}` | GC17 |
| CO8 | 核销超时后通过 `QueryCouponOperation` 幂等查询 | §2.1 gRPC 弹性 |
| CO9 | gRPC `QueryCouponOperation` | — |
| CO10 | Kafka(直接)：到期提醒(#25)/新券发放(#26)/核销(#27) → notify-svc | GC18, GC19 |
| CO11 | 审计日志：创建/发放/核销 | L14-L17 |

**实施顺序建议：** CO1 → CO2(模板 CRUD) → CO4(ValidateCoupon) → CO5(核销核心) → CO7(幂等) → CO8-CO9(Query) → CO6(回滚) → CO3(三种发放模式) → CO10(Kafka) → CO11(审计)。

**关键约束：** 不使用 Outbox，需 processed_events 表(消费端幂等，GC16)。核销/回滚不重试。

---

### 4.6 contract-svc — 合同与签章

> 合同 HTML 模板渲染(非 PDF)、签章协调(调 ca-svc 验签)、合同状态机。MySQL(contract_db)。gRPC 供 order-svc 调用，PDF 由浏览器端生成。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| CT1 | 数据库迁移：contracts / signatures 表 | GC24 |
| CT2 | gRPC `RenderContract` — 无状态 HTML 渲染(非 PDF)，接收 order-svc 传入全部数据不回查 | — |
| CT0 | gRPC 调用方初始化（pkg/grpcx）：`main` 中为 ca-svc 创建独立长连接 `*grpc.ClientConn`（`defer Close()`），拦截器链 `ChainUnaryClient(Timeout(propagated), CB(ca-svc))`——VerifySignature 可重试（只读），IssueCertificate/RevokeCertificate 不重试 | §3.6 |
| CT3 | gRPC `CoordinateSignature` — 接收 cert_id/document_hash/signature → 调 ca-svc `VerifySignature` 验签 | GC8, §2.1 gRPC 弹性 |
| CT4 | 签名数据存储：时间戳 + IP | — |
| CT5 | 合同状态机：draft → generated → signed → voided | — |
| CT6 | gRPC `VoidContract`(不重试)：订单取消时标记作废 | §2.1 gRPC 弹性 |
| CT7 | 审计日志：合同生成/签章验证/签章叠加 | L14-L17 |
| CT8 | 签章重试幂等：以 `order_id` 去重，同一订单重复签章返回已有数据 | — |
| CT9 | Kafka(直接)：合同已生成(#5,含合同链接)/合同已签章(#6) → notify-svc | GC18, GC19 |

**实施顺序建议：** CT1 → CT0(gRPC client 初始化) → CT5(状态机) → CT2(RenderContract) → CT3(CoordinateSignature，含 ca-svc 集成) → CT8(幂等) → CT4(签名存储) → CT6(VoidContract) → CT9(Kafka) → CT7(审计)。

**关键约束：** 不生成 PDF(浏览器端完成)。超时传播：order 设 3s → contract 取 `time.Until(deadline)` 调 ca-svc。

---

### 4.7 sourcing-svc — 采购寻源竞价

> 消费 `order.confirmed` 自动生成采购需求、供应商匹配、报价收集与加权评分排序、竞价审批。MySQL(sourcing_db)，Outbox + processed_events。纯 Kafka 异步与 order-svc 通信。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| S1 | 数据库迁移：sourcing_requests / bids / supplier_tags / outbox / processed_events 表 | GC24 |
| S2 | 消费 Kafka `order.confirmed` → 自动生成采购需求单 | GC16, GC19 |
| S3 | 发布 Kafka 通知 #7 → notify-svc → 目标供应商 WebSocket | GC18 |
| S4 | 供应商匹配：品类+质量标准，基于本地标签副本(进行中竞价使用快照) | GC20 |
| S5 | 消费 Kafka `user.supplier_tag.changed` → 同步本地标签副本 | GC16, GC18 |
| S6 | 供应商报价 REST：价格+交货期，校验报价截止时间 | GC6, GC8 |
| S7 | 报价截止：超时自动截止→触发评分排序(S8)。截止前发布 Kafka #8 | GC19 |
| S8-S10 | 加权评分排序：价格 60%+交期 30%+历史质量 10%(MVP NULL→仅价格+交期) | — |
| S11 | 跟单员审阅 Top 3→管理层审批→选定。审阅后发布 #22，审批后 #23 | GC8, GC19 |
| S12-S13 | 异常路径：管理层可不从 Top 3 指定 + 无有效报价时手动选取 | GC8 |
| S14 | 竞价生命周期状态机 | — |
| S15-S16 | 发布 Kafka(Outbox)：`sourcing.review.started`→order-svc 推进 SOURCING_REVIEW；`sourcing.supplier.selected`→order-svc 推进 SUPPLIER_SELECTED | GC15, GC18, GC19 |
| S17 | 补偿：SUPPLIER_SELECTED 后、IN_PRODUCTION 前取消→释放供应商 | — |
| S18 | 与 order-svc 纯 Kafka 异步通信。Dashboard 用 gRPC `GetSourcingStats` | GC20 |
| S19 | 审计日志：寻源发布/报价排序/竞价选定/竞价审批 | L14-L17 |
| S20 | gRPC `GetSourcingStats` — Dashboard | — |
| S21 | 消费 Kafka `order.cancelled` → 中止竞价，通知已报价供应商 | GC16, GC18 |

**实施顺序建议：** S1 → S14(状态机) → S2/S3(Kafka 消费+发布) → S4/S5(供应商匹配+标签同步) → S6/S7(报价收集+截止) → S8-S10(评分排序) → S11(审阅+审批) → S12-S13(异常路径) → S15-S16(Outbox) → S17(补偿) → S20(gRPC) → S21(取消处理) → S19(审计)。

---

### 4.8 review-svc — 评价

> 评价/问答 CRUD、购买资格验证、后台审核。MySQL(review_db)，processed_events。纯 Kafka 消费入站，Kafka 直接发布通知。

| 编号 | 需求 | 关联全局约束 |
|------|------|-------------|
| RV1 | 数据库迁移：reviews / questions / answers / purchases / processed_events 表 | GC24 |
| RV2 | 消费 Kafka `order.completed`(含 product_ids)→按 product_id 粒度写 purchases 表 | GC16, GC18 |
| RV3 | 提交评价查 purchases 验证购买资格。`UNIQUE(user_id, product_id)` 一用户一产品最多一条 | GC6, GC7 |
| RV4 | 后台审核：通过/驳回(审核后评价/回答才公开可见) | GC8 |
| RV5 | 问答：提问(无需审核直接公开)+已购客户回答(查 purchases 验证资格)+后台审核回答 | GC6, GC8 |
| RV6 | 评价图片 MinIO `review-media` bucket 预签名上传。审核通过后才可公开读 | — |
| RV7 | 纯 Kafka 通信(无同步 gRPC 入站) | GC20 |
| RV8 | 审计日志：评价提交/回答提交/评价审核/回答审核 | L14-L17 |
| RV9 | Kafka(直接)：评价待审核(#24)/审核通过(#28)/审核驳回(#29) → notify-svc | GC18, GC19 |

**实施顺序建议：** RV1 → RV2(Kafka 消费+purchases) → RV3(评价提交+资格验证) → RV4(审核) → RV5(问答) → RV6(图片 MinIO) → RV9(Kafka 发布) → RV8(审计)。

---

### 4.9 order-svc — 订单编排

> **最核心服务。** 询盘/报价、12 状态订单状态机、AND 门编排(同步 gRPC 调 payment+coupon+contract+product)、履约流程(生产/质检/出货/尾款)、Kafka Outbox 发布+processed_events 消费。MySQL(order_db)。

**gRPC 调用方初始化（O0）**

| 编号 | 要点 | 关联约束 |
|------|------|--------|
| O0 | `main` 中为 4 个下游分别创建独立长连接（payment/contract/coupon/product，各 `defer Close()`）。拦截器链按 §一 弹性汇总表：payment `Timeout(5s)+CB`；contract `Timeout(3s)+CB+Retry(RenderContract only)`；coupon `Timeout(3s)+CB+Retry(ValidateCoupon only)`；product `Timeout(3s)+Retry(2)`（无 CB） | §3.6 |

**数据库迁移（O1）**

| 编号 | 要点 |
|------|------|
| O1 | orders(order_items/price_adjustments/fulfillment_progress/qc_reports/shipping)/outbox/processed_events。orders 含 `version INT NOT NULL DEFAULT 0` 乐观锁列。`WHERE version = ?` 控制并发，冲突返回 409 (OR14) |

**询盘与报价（INQ1-INQ12）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| INQ1 | 询价车管理：Alpine.js 客户端存储，MVP 不持久化 | — |
| INQ2 | 客户"生成询盘单"→提交选品列表→创建 DRAFT 订单(含快照价格)，关联销售 | GC6, GC7 |
| INQ3 | DRAFT 创建后发布通知 #1 → notify-svc → 绑定销售 | GC19 |
| INQ4-INQ5 | 路径 A(直接确认) / 路径 B(销售改价→price_adjustments 表，original_price 永不变) | GC8 |
| INQ6 | 调价累计控制：≤10% 直接通知客户；>10% 提交主管审批 | GC8 |
| INQ7-INQ9 | 改价通知 #3 / 审批请求 #20 / 审批结果 #21 | GC19 |
| INQ10 | 客户确认 → DRAFT→PENDING | — |
| INQ11 | REST API：客户(询价车/查看 DRAFT/确认)、销售(列表/改价/审批)、主管(审批/驳回) | GC6, GC23 |
| INQ12 | 审计日志：询盘单创建、价格修改、调价审批 | L14-L17 |

**下单与取消（OR1-OR14）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| OR1 | 状态机：`map[Status][]Status` 硬编码。12 状态含 CANCELLED。单一事实来源 | — |
| OR2 | 支付状态独立维度：与订单状态解耦 | — |
| OR3 | 客户视角状态映射：SOURCING/SOURCING_REVIEW/SUPPLIER_SELECTED→"寻源排产中" | — |
| OR4 | **AND 门编排(同步 gRPC, 顺序 coupon→contract→payment)：** 三者均成功→PENDING→CONFIRMED。任一失败触发逆向补偿(OR13)，状态保持 PENDING 客户可重试 | GC8, §2.1 gRPC 弹性 |
| OR5 | 签章幂等：contract-svc 以 order_id 去重 | — |
| OR6 | CONFIRMED→SOURCING：Outbox 发布 `order.confirmed` | GC15 |
| OR7 | **取消 Saga：** CONFIRMED~SUPPLIER_SELECTED→coupon 回滚+payment 退款+contract 作废+发布 `order.cancelled` | §2.1 gRPC 弹性 |
| OR8 | 取消规则按状态分级：DRAFT~PENDING 无条件全额 / CONFIRMED~SUPPLIER_SELECTED 退定金+合同作废 / IN_PRODUCTION~QC_PASSED 不退定金 / SHIPPED 后不可取消 | GC8 |
| OR9 | 发布通知 #30 → 客户+销售+跟单员+供应商 | GC18, GC19 |
| OR10 | gRPC `GetOrderStats` — Dashboard | — |
| OR11 | REST API：客户/销售/跟单员多角色订单管理 | GC6, GC23 |
| OR12 | 审计日志：状态推进/编排步骤/AND 门补偿/取消 | L14-L17 |
| OR13 | **AND 门补偿链(逆序)：** coupon 成功 contract 失败→RollbackCoupon；coupon+contract 成功 payment 失败→VoidContract+RollbackCoupon。补偿失败 ERROR+`and_gate_compensation_failure_total`+告警 | — |
| OR14 | 乐观锁：所有状态推进携带 version，不匹配返回 409 | — |

**履约（FF1-FF11）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| FF1 | 驻场确认生产开始→SUPPLIER_SELECTED→IN_PRODUCTION。通知 #11 | GC8 |
| FF2 | 驻场定期更新生产进度(工序/百分比)→fulfillment_progress。通知 #12 | GC6 |
| FF3-FF6 | 质检流程：IN_PRODUCTION→QC_CHECK→QC_PASSED(通知 #13) 或→IN_PRODUCTION 返工(通知 #14) | GC8, FW13-FW14 |
| FF7 | 跟单员订舱确认→船名/航次/柜号/ETD→shipping 表。通知 #15 | GC6 |
| FF8 | 跟单员生成提单→浏览器端 PDF→确认→QC_PASSED→SHIPPED。通知 #16(邮件+提单)+#17 | — |
| FF9 | 客户验收→调 payment-svc Pay(BALANCE)→SHIPPED→COMPLETED。通知 #19。Outbox `order.completed`→review-svc+coupon-svc | §2.1 gRPC 弹性, GC15 |
| FF10 | REST API：驻场(进度/质检)、跟单员(订舱/提单)、客户(验收) | GC6 |
| FF11 | 审计日志：生产开始、质检结果、订舱确认、提单生成、尾款支付 | L14-L17 |

**事件消费（EV1-EV9）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| EV1-EV2 | 消费 `sourcing.review.started`→SOURCING→SOURCING_REVIEW；`sourcing.supplier.selected`→SUPPLIER_SELECTED | GC16 |
| EV3-EV4 | 消费 `product.name.changed`→更新 product_name；`user.name.changed`→更新 customer_name | GC16, GC18 |
| EV5 | `processed_events` 幂等去重，处理成功手动 commit。重试耗尽 WARN+`kafka_dlq_total` | GC16 |
| EV6-EV7 | Outbox Worker：PascalCase→dot.case 映射，注入 W3C trace header。死信 delivery_attempts=10→outbox_dead_letter | GC15 |
| EV8 | 定时扫描 SOURCING 超 24h 未推进→`order_stuck_total`+告警 | — |
| EV9 | 审计日志：事件消费成功/失败、死信、卡单检测 | L14-L17 |

**实施顺序建议：** O1(迁移+乐观锁) → OR1(状态机) → 询盘 INQ1-INQ12 → O0(gRPC client 初始化) → 下单 OR2-OR6 → AND 门 OR4/OR13 → 取消 OR7-OR8 → Kafka 事件 OR6/EV6-EV7(Outbox) → 履约 FF1-FF11 → 事件消费 EV1-EV5 → 扫描 EV8 → REST API OR11/INQ11/FF10 → gRPC OR10 → 审计 OR12/EV9。

---

### 4.10 notify-svc — 通知与实时通信

> WebSocket 实时推送 + SMTP 邮件 + 站内消息。MongoDB(聊天记录/消息) + Redis Pub/Sub(多副本路由)。消费全部 30 个 Kafka 通知事件，按 `target_user_ids` 路由推送。不反向查询其他服务。

**WebSocket（N1-N6）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| N1-N2 | WebSocket 端点 `GET /ws/chat?token=<JWT>`，握手 JWT 验证(pkg/jwtx 对称密钥) | J11 |
| N3 | 客户-销售一对一聊天：基于 sales_id 路由 | — |
| N4 | Redis Pub/Sub 多副本路由底板：全局频道+本地连接表检查 | GC17 |
| N0 | gRPC 调用方初始化（pkg/grpcx）：`main` 中为 user-svc 创建独立长连接 `*grpc.ClientConn`（`defer Close()`），拦截器链 `ChainUnaryClient(Timeout(3s), CB(user-svc), Retry(GetUser/GetSalesList))` | §3.6 |
| N5 | 用户-销售映射：连接时 gRPC 调 user-svc 查询 sales_id，缓存到连接上下文(仅连接时查询一次) | §2.1 gRPC 弹性 |
| N6 | 供应商 WebSocket：同 JWT 认证，按 `role=supplier` 区分路由 | J11 |

**生命周期（N7-N11）**

| N7-N8 | 心跳：服务端每 30s ping，客户端 pong。60s 无 pong→断开 | — |
| N9 | 断线重连：客户端指数退避 1s/2s/4s/8s…上限 30s | — |
| N10 | 连接上限：单实例最大连接数可配置，超限 503 | — |
| N11 | 多设备登录：同一用户允许多连接，所有活跃连接均收推送 | — |

**事件消费与通知路由（N12-N20）**

| N12 | 消费 30 个通知事件(#1-#30)，按 `target_user_ids` 路由推送 | GC16, GC18 |
| N13-N15 | 三种路由：WebSocket+站内消息(23 个)/WebSocket+站内+邮件(3 个)/仅邮件(3 个) | — |
| N16 | MongoDB：聊天记录/消息历史/站内消息(含 CRUD)；Redis 仅 Pub/Sub | — |
| N17 | MongoDB 索引初始化 | GC24 |
| N18 | 不反向查询其他服务——`target_user_ids` 由发布方解析完成 | GC18 |
| N19-N20 | SMTP 邮件发送：支持附件，失败重试+死信+审计日志(不阻塞主流程) | — |

**实施顺序建议：** N16-N17(MongoDB 初始化) → N0(gRPC client 初始化) → N1-N6(WebSocket 核心+认证+路由) → N7-N11(生命周期管理) → N12(事件消费框架) → N13-N15(路由规则) → N19-N20(邮件)。

**关键约束：** 纯消费方，不发布 Kafka 事件。MongoDB 含 processed_events(event_id 唯一索引，GC16)。Redis 仅 Pub/Sub 路由不存业务数据。

---

## 五、Gateway 网关

> REST API 唯一 HTTP 入口(:8080)。JWT 鉴权、路由转发(`httputil.ReverseProxy`)、限流、Dashboard 聚合(errgroup 并行 gRPC)、SSR 模板渲染(三端)。无数据库，TLS 在 K8s Ingress 终止。

### 5.1 路由与安全（GW1-GW5）

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| GW1 | JWT 鉴权(pkg/jwtx)，验证后注入 `X-User-ID`/`X-User-Role` header 转发后端 | GC6 |
| GW2 | HTTP 路由转发：`httputil.ReverseProxy`，地址环境变量注入，路由表集中定义。不做服务发现 | — |
| GW3 | 令牌桶限流(pkg/middleware)：按 IP + 按角色 | GC17 |
| GW4 | 暴露 `/health` + `/ready` + `/metrics` | GC1 |
| GW5 | 审计日志查询代理：代理 ES 查询，供管理后台使用 | — |

### 5.2 Dashboard 聚合（GW6-GW8）

| GW6 | 管理后台 Dashboard：errgroup 并行 gRPC 调 5 服务统计接口。单服务失败独立报错("—") | — |
| GW7 | 供应商 Portal Dashboard：errgroup 并行调 sourcing-svc REST + order-svc REST | — |
| GW8 | 部分降级：单服务失败不拖垮整页 | — |

### 5.3 SSR 模板渲染（GW9-GW14）

| GW9 | SSR 数据获取：模板渲染前通过 REST 调后端服务。失败渲染错误页面(区分 502 与业务错误) | — |
| GW10 | 模板嵌入：`web/` 目录通过 `go:embed` 编译嵌入二进制 | — |
| GW11 | 布局系统：base 模板定义公共骨架，页面模板继承。三端各一套 base | — |
| GW12 | HTMX partial：检测 `HX-Request` 头 → true 仅渲染目标片段，false 完整页面 | — |
| GW13 | 三端模板：`web/client/` / `web/admin/` / `web/supplier/` | — |
| GW14 | webrender 包内部隔离(仅暴露 `RenderPage`/`RenderPartial`)，后期可迁移为 web-svc | — |

**实施顺序建议：** GW4(健康检查) → GW1(鉴权) → GW2(路由转发) → GW3(限流) → GW10-GW14(SSR 框架) → GW6-GW8(Dashboard) → GW5(ES 代理)。

---

## 六、前端

> 三端(客户/管理后台/供应商)共用一套 REST API + WebSocket。CDN 引入零构建。HTMX 处理服务器交互，Alpine.js 处理客户端 UI 状态，手写 JS 仅 WebSocket 和 Web Crypto API。

### 6.1 全局前端约束（FW1-FW23）

实施时严格遵循技术栈边界(FW1-FW5)、认证与 Token(FW6-FW9)、错误处理与上传(FW10-FW15)、WebSocket(FW16-FW19)、跨端一致性(FW20-FW23)。详见 requirements.md §六。

### 6.2 客户 Web（CL1-CL57）

| 页面 | 核心要点 |
|------|---------|
| 注册/登录 | Web Crypto API 生成 RSA 密钥对，私钥存 IndexedDB，公钥随注册提交。cert_id 存 localStorage。OTP 验证邮箱 |
| 首页 | SSR 产品推荐 + 优惠券 + 客服悬浮按钮 |
| 产品列表/详情 | HTMX 分页+筛选，区域价格自动匹配。详情含评价(已审核)+问答+"加入询价车" |
| 在线客服 | WebSocket 嵌入各页面，sales_id 路由，MongoDB 历史消息加载 |
| 询价车 | Alpine.js 全局 store，切换页面不丢失，刷新丢失(MVP) |
| 询盘单 | 路径 A 直接确认 / 路径 B 调价状态展示 + 通知自动刷新 |
| 下单/支付 | AND 门结果展示 + 尾款入口 |
| 合同签章 | Web Crypto API 签名 + 浏览器端 PDF(jsPDF/window.print()) |
| 我的订单 | 客户视角状态映射 + 时间线 + 取消 + 进度/质检/物流 + 确认验收 |
| 评价 | 已购产品入口 + 评分+图片(MinIO 直传) + 审核状态 |
| 消息中心 | HTMX 分页 + WebSocket 实时推送 + 已读标记 |

### 6.3 管理后台 Web（AD1-AD73）

7 角色 RBAC 控制可见性。17 个页面覆盖完整业务操作：Dashboard(errgroup 并行 5 卡片)、询盘管理、订单管理、进度更新、质检录入、采购寻源、审批中心、产品管理、客户管理、供应商管理、优惠券管理、评价审核、用户管理、审计日志(ES 代理)、证书管理、通知中心(Header 角标+WebSocket 实时)。

### 6.4 供应商 Web Portal（SP1-SP22）

极简功能 6 页面：登录/改密、Dashboard(待报价/中标/进行中订单)、竞价单(报价表单+截止倒计时)、竞价记录(历史+中标)、采购单(生产进度只读+订舱信息)、消息(WebSocket 接收 5 类通知)。

**实施顺序建议：** 全局基础设施(CDN 引入/Tailwind/HTMX/Alpine.js 全局配置) → 客户 Web 认证(注册/登录) → 客户 Web 产品浏览 → 管理后台认证 → 管理后台核心页面 → 供应商 Portal → 客户 Web 完整流程 → 全局打磨。

---

## 七、部署与基础设施

> 贯穿全流程。每完成一个服务即可补充其部署配置。本地开发基于 docker-compose.infra.yml(已完成)。

| 编号 | 要点 |
|------|------|
| DP1 | K8s：11 服务 Deployment + 6 基础设施 StatefulSet + 3 可观测性 Deployment + 1 DaemonSet(Filebeat) |
| DP2 | Helm Chart：单 chart，环境区分 values(dev/staging/prod)，每服务子模板 |
| DP3 | 迁移编排：Helm hook pre-install/upgrade Job，分批执行。Init container 轮询上游 `/ready` |
| DP4 | CD：`.github/workflows/cd.yml`→ArgoCD 同步 |
| DP5 | CI 流水线（见 3.11 节 CI2） |
| DP6 | 可观测性：Prometheus /metrics + Grafana / OpenTelemetry→Jaeger / Filebeat→ES |
| DP7 | 备份：Velero PVC 快照 + MySQL CronJob mysqldump |
| DP8 | 本地开发：已在 3.12 完成 |

---

*计划结束。下一步：从 3.1 pkg/logger 开始，按照 TDD 模式逐需求实现。每完成一个需求编号 commit 一次。*
