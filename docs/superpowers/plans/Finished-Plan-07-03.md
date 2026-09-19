# CeramicTrade 项目实施计划 — 已完成模块

> **原始计划版本：** v2.0 (2026-06-12)
> **本文件：** 已完成的所有模块详细实施计划归档,非实施过程的参考
> **主计划：** `ceramic-trade-implementation-plan.md`（精简后的提纲）
> **口径更新（2026-09-18）：** 本文件内 logger 相关条目（尤其 L2 / L7）的 ✅ 描述为**改造前实现快照**——现行为「dev=console+JSON 文件（本地 compose）；prod=JSON 单流 stdout（K8s 容器日志）」，权威口径见 `requirements.md` 的 L2 / L7 / GC43 / GC46 / INF7 / INF8。

---

## 目录

- [CeramicTrade 项目实施计划 — 已完成模块](#ceramictrade-项目实施计划--已完成模块)
  - [目录](#目录)
  - [前置说明](#前置说明)
    - [全局约束速查](#全局约束速查)
    - [构建顺序](#构建顺序)
    - [工作模式说明](#工作模式说明)
  - [三、共享包 pkg/](#三共享包-pkg)
    - [3.1 pkg/logger — 统一日志 ✅ 已完成](#31-pkglogger--统一日志--已完成)
    - [3.2 pkg/config — 统一配置  ✅ 已完成](#32-pkgconfig--统一配置---已完成)
      - [讲解](#讲解)
      - [实施步骤](#实施步骤)
    - [3.3 pkg/apperr — 统一错误码  ✅ 已完成](#33-pkgapperr--统一错误码---已完成)
      - [讲解](#讲解-1)
      - [实施步骤](#实施步骤-1)
    - [3.4 pkg/health — 健康检查  ✅ 已完成](#34-pkghealth--健康检查---已完成)
      - [讲解](#讲解-2)
      - [实施步骤](#实施步骤-2)
    - [3.5 pkg/jwtx — JWT 工具  ✅ 已完成](#35-pkgjwtx--jwt-工具---已完成)
      - [讲解](#讲解-3)
      - [实施步骤](#实施步骤-3)
    - [3.6 pkg/grpcx — gRPC 拦截器  ✅ 已完成](#36-pkggrpcx--grpc-拦截器---已完成)
      - [讲解](#讲解-4)
      - [实施步骤](#实施步骤-4)
    - [3.7 pkg/db — 数据库轻量封装  ✅ 已完成](#37-pkgdb--数据库轻量封装)
      - [讲解](#讲解-5)
      - [实施步骤](#实施步骤-5)
    - [3.8 pkg/middleware — HTTP 中间件 ✅ 已完成](#38-pkgmiddleware--http-中间件--已完成)
    - [3.9 proto/ — Proto 定义 ✅ 已完成](#39-proto--proto-定义--已完成)
    - [3.10 pkg/outbox — Outbox Worker 框架 ✅ 已完成](#310-pkgoutbox--outbox-worker-框架--已完成)
      - [讲解](#讲解-6)
      - [实施步骤](#实施步骤-6)
    - [3.11 Makefile + CI 骨架 ✅ 已完成](#311-makefile--ci-骨架--已完成)
  - [四、业务服务](#四业务服务)
    - [4.1 ca-svc — 模拟 CA ✅ 已完成](#41-ca-svc--模拟-ca--已完成)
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

> 为全部 11 个服务提供统一的 zap logger 封装：Functional Options 初始化、dev/prod 双输出模式、lumberjack 轮转、W3C trace 注入、审计日志辅助方法。零内部依赖，所有后续模块的基础。

| 需求 | 状态 | 实现要点 |
|------|------|---------|
| L1 | ✅ | `New(opts ...WithOption) (func(), error)` — functional options 模式，返回 cleanup + error |
| L2 | ✅ | `WithMode("development"\|"production")` — dev=console+JSON 双输出，prod=仅 JSON 文件 |
| L3 | ✅ | `WithServiceName(string)` — 注入 `"service"` 字段到每条日志 |
| L4 | ✅ | `WithLogDir(string)` — 日志文件目录，默认 `./logs` |
| L5 | ✅ | `WithLevel("debug"\|"info"\|"warn"\|"error")` — 独立于 mode，未设时 dev→debug/prod→info |
| L6 | ✅ | `WithRotation(maxSizeMB, maxBackups, maxAgeDays)` — lumberjack 轮转，默认(100,10,30) |
| L7 | ✅ | 双输出：dev stderr console + 文件 JSON（ndjson）；prod 仅文件 |
| L8 | ✅ | `L()` / `S()` 全局单例访问，未初始化 panic |
| L9 | ✅ | `MustNew(opts ...WithOption) func()` — panic-on-error 便捷包装 |
| L10 | ✅ | `NewFromEnv()` 从环境变量读取配置，委托给 `New()` |
| L11 | ✅ | cleanup 用 `sync.Once` 包装 `Sync()`，多次调用不 panic |
| L12 | ✅ | `LFromContext(ctx)` — 自动提取 W3C trace_id/span_id（实现命名为 LFromContext） |
| L13 | ✅ | nil context 优雅降级不 panic |
| L14 | ✅ | `Audit(ctx, userID, action, resource, result)` — Info 级别 |
| L15 | ✅ | `AuditFailure(ctx, userID, action, resource, result)` — Warn 级别 |
| L16 | ✅ | `AuditWithFields(ctx, userID, action, resource, result, fields ...zap.Field)` |
| L17 | ✅ | 审计字段名强制一致：`user_id`/`action`/`resource`/`result` |

**文件：** `pkg/logger/logger.go` (301 行) + `pkg/logger/audit.go` (40 行) + 测试 2 文件 (545 行)。覆盖率 74.4%（核心路径 80-100%，未覆盖为 `WithRotation`/`rotationFromEnv` 参数校验边界和 `SFromContext` 便捷包装）。

---

### 3.2 pkg/config — 统一配置  ✅ 已完成

#### 讲解

**Why — 为什么需要统一配置层**

每个服务都需要加载配置（DB/Redis/Kafka/JWT 等）。如果各自写 viper 初始化，会出现重复代码、配置项命名不一致、.env 解析不统一。`pkg/config` 提供统一的 viper 封装，确保 11 个服务的配置加载行为一致。

它还承担一个关键安全角色：**fail-fast 校验**。服务启动时如果缺少必需配置（如数据库连接串），应立即失败并给出明确错误，而不是运行到一半才 panic。

依赖 logger（加载配置过程需要打印日志，如加载成功/失败 info 日志），所以在 logger 之后实现。C1 步骤中 `Load()` 成功后通过 logger 输出配置源信息。

**What — 产出什么**

- `pkg/config/config.go` — viper 封装 + BaseConfig 结构体
- `pkg/config/config_test.go`

**How — 设计原理**

1. **配置优先级**：环境变量 > .env 文件。利用 viper 的 `AutomaticEnv()` 机制——文件先加载，环境变量后绑定自动覆盖。这对 K8s 部署至关重要：本地开发用 .env，K8s 通过 Secret/ConfigMap 注入环境变量覆盖。

2. **BaseConfig 结构体**：包含所有服务的通用配置（DB/Redis/Kafka/JWT/MinIO），各服务嵌入或引用。不是每个服务都要全部字段，但统一结构体保证命名一致。

3. **Validate 函数**：启动时检查关键配置项是否已设置（`viper.IsSet()`），缺失收集到 `[]string` 返回 `error`。由调用方（各服务 main）决定 `os.Exit(1)` 或日志输出后退出——pkg 内不直接 `os.Exit`，保持可测试性。

---

#### 实施步骤

**C1：加载 .env 文件**

> 需求：`Load(".env")` 加载 .env 文件。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestLoad_ReadsEnvFile`：创建临时 .env 文件写入 `KEY=value`，调用 `Load()` 后验证 `viper.GetString("KEY")` 返回 `"value"`。同时验证加载成功后 logger 输出了配置源信息 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `Load(path)` → `viper.SetConfigFile(path)` → `viper.ReadInConfig()` → 成功时 `logger.L().Info("config loaded", ...)` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/config): .env 文件加载` |

**C2 + C3：自动绑定环境变量 + 覆盖优先级**

> 需求：`AutomaticEnv()` 自动绑定；环境变量覆盖 .env 文件值。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestLoad_EnvVarOverride`：.env 设 `DB_HOST=file_val`，环境变量设 `DB_HOST=env_val`，验证读取结果为 `env_val`。`TestLoad_AutomaticEnv`：仅设环境变量不设 .env，验证能读取 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `Load()` 中 `.env` 先加载，然后 `viper.AutomaticEnv()`。viper 的 AutomaticEnv 优先级高于文件 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/config): 环境变量绑定 + 覆盖优先级` |

**C4：必需配置校验**

> 需求：`Validate(keys []string)` 缺失关键配置项时启动失败。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestValidate_AllPresent`：全部 key 已设置 → 返回 nil。`TestValidate_MissingKey`：缺失某个 key → 返回 error 且包含缺失 key 名 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `Validate(keys)` 遍历 keys `viper.IsSet(k)`，缺失的收集到 `[]string`，全部缺失返回 `fmt.Errorf("missing config keys: %v", missing)` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/config): fail-fast 配置校验` |

**C5 + C6：BaseConfig 结构体 + Unmarshal**

> 需求：`BaseConfig` 含共享基础配置；`UnmarshalBaseConfig()` 将 viper 解析为结构体。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestUnmarshalBaseConfig`：设置 DB_HOST/DB_PORT/REDIS_ADDR/KAFKA_BROKERS/JWT_SECRET 环境变量，调用 `UnmarshalBaseConfig()`，验证结构体各字段匹配 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义 `BaseConfig`（DB/Redis/Kafka/JWT/MinIO 字段）。`UnmarshalBaseConfig()` → `viper.Unmarshal(&cfg)` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/config): BaseConfig + UnmarshalBaseConfig` |

**C7：S3/MinIO 配置项**

> 需求：`S3_ENDPOINT`/`S3_ACCESS_KEY`/`S3_SECRET_KEY`/`S3_BUCKET_PREFIX` 配置项。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 扩展 `TestUnmarshalBaseConfig`：设置 MinIO 环境变量，验证 BaseConfig 中 MinIO 字段正确 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | BaseConfig 补充 MinIO 字段：`S3Endpoint`/`S3AccessKey`/`S3SecretKey`/`S3BucketPrefix` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/config): MinIO 配置项` |

---

### 3.3 pkg/apperr — 统一错误码  ✅ 已完成

#### 讲解

**Why — 为什么需要统一错误码**

REST API 错误格式在 ganfanon.md §13.2 中定义：`{"code": 40001, "message": "...", "trace_id": "..."}`。如果每个服务各自定义错误码，会出现码值冲突、格式不一致、缺失 trace_id。gRPC 端也需要将业务错误码映射为标准 gRPC status code。

更关键的是，gRPC 弹性策略（pkg/grpcx）需要区分瞬态错误（可重试/可熔断）和调用方错误（不重试/不熔断）。`IsTransient(err)` 是这个判断的统一入口，各服务不能在各自代码里硬编码 gRPC status code 判断。

**What — 产出什么**

- `pkg/errors/errors.go` — AppError 结构体 + 预定义错误码 + 辅助函数（含 `WithMessage` 实例化方法）
- `pkg/errors/grpc.go` — gRPC 错误码映射 + IsTransient
- `pkg/errors/errors_test.go` / `pkg/errors/grpc_test.go`

**How — 设计原理**

1. **错误码分段**：
   - 40000-40999：客户端错误（参数校验、认证、授权、资源不存在等）
   - 50000-50999：服务端错误（内部错误、DB 故障、上游超时等）

2. **错误码 → HTTP 状态映射**：按千位段映射（40xxx→400，401xx→401，403xx→403，404xx→404，409xx→409，50xxx→500）。

3. **gRPC 错误码映射**（独立文件 `grpc.go`）：`InvalidArgument→400`，`Unauthenticated→401`，`PermissionDenied→403`，`NotFound→404`，`AlreadyExists→409`，`Internal→500`。`IsTransient()` 判断 `Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted` 为瞬态（用于熔断/重试决策）。

4. **ErrorResponse**：统一的 JSON 响应结构，含 `Code`/`Message`/`TraceID`。`TraceIDFromCtx(ctx)` 从 OTel span context 提取。

5. **WithMessage 实例化方法**：`AppError.WithMessage(msg string) *AppError` 基于预定义错误码生成带自定义消息的实例（如 `ErrInvalidParam.WithMessage("email format invalid")`），避免各服务硬编码错误码。

---

#### 实施步骤

**E1：AppError 类型定义**

> 需求：`AppError` 结构体含 `Code int` / `Message string` / `HTTPStatus int`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestAppError_Error`：创建 `AppError{Code: 40001, Message: "invalid param", HTTPStatus: 400}`，验证 `.Error()` 返回格式化字符串。`TestAppError_ImplementsError`：验证 `*AppError` 实现 `error` 接口。`TestAppError_WithMessage`：验证 `ErrInvalidParam.WithMessage("email bad")` 返回新实例，Code 不变、Message 更新、原实例不受影响 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义 `AppError` 结构体 + `Error()` 方法（返回 `fmt.Sprintf("[%d] %s", e.Code, e.Message)`）+ `WithMessage(msg string) *AppError`（复制结构体、替换 Message、返回新指针） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): AppError 类型定义 + WithMessage` |

**E2 + E3：预定义错误码常量**

> 需求：客户端错误码段 40000-40999，服务端错误码段 50000-50999。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestPredefinedErrors`：表驱动验证 — `ErrInvalidParam.Code == 40001`，`ErrUnauthorized.Code == 40100`，`ErrForbidden.Code == 40300`，`ErrNotFound.Code == 40400`，`ErrConflict.Code == 40900`，`ErrInternal.Code == 50000`，`ErrServiceUnavailable.Code == 50300` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义所有预置 `AppError` 变量，按分段组织。至少含：`ErrInvalidParam(40001)`/`ErrUnauthorized(40100)`/`ErrForbidden(40300)`/`ErrNotFound(40400)`/`ErrConflict(40900)`/`ErrInternal(50000)`/`ErrServiceUnavailable(50300)` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): 预定义错误码常量` |

**E4：错误码 → HTTP 状态映射**

> 需求：`HTTPStatus(code int) int` 错误码 → HTTP 状态映射。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestHTTPStatus`：40001→400，40100→401，40300→403，40400→404，40900→409，50000→500，99999→500（未知默认为 500） |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `HTTPStatus(code)` 按千位段取整返回 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): 错误码 HTTP 状态映射` |

**E5：ErrorResponse 结构体**

> 需求：`ErrorResponse` 含 `Code`/`Message`/`TraceID`，`ToJSON()` 序列化。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestErrorResponse_ToJSON`：创建 `ErrorResponse{Code: 40001, Message: "bad request", TraceID: "abc123"}`，`ToJSON()` 返回合法 JSON 字符串且三个字段正确 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义 `ErrorResponse` + `ToJSON()`（`json.Marshal`）。提供 `NewErrorResponse(appErr *AppError, traceID string)` 构造函数 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): ErrorResponse JSON 序列化` |

**E6：从 context 提取 trace_id**

> 需求：`TraceIDFromCtx(ctx context.Context) string` 从 OTel span context 提取 trace_id。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestTraceIDFromCtx_Valid`：带 span 的 ctx 返回非空 trace_id。`TestTraceIDFromCtx_NoSpan`：`context.Background()` 返回空字符串不 panic |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `TraceIDFromCtx(ctx)` → `trace.SpanContextFromContext(ctx)` → `spanCtx.TraceID().String()`。Invalid 返回 `""` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): TraceIDFromCtx 提取` |

依赖：无内部 pkg 依赖（E1-E6 使用 OTel SDK 和标准库，不依赖 logger）。gRPC 映射（E7-E8）使用 google.golang.org/grpc/status 和 codes。可与 jwtx 并行实现。

**E7：gRPC 错误码映射**

> 需求：gRPC status code → HTTP 状态码映射。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestGRPCCodeToHTTP`：表驱动验证每种 gRPC Code 映射到正确的 HTTP 状态 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `GRPCCodeToHTTP(code codes.Code) int` 用 switch 映射 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): gRPC 错误码映射` |

**E8：IsTransient 瞬态错误判断**

> 需求：`IsTransient(err) bool` — Unavailable/DeadlineExceeded/ResourceExhausted/Aborted 为瞬态。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestIsTransient`：`status.Error(codes.Unavailable, "")` → true；`status.Error(codes.InvalidArgument, "")` → false；非 gRPC 错误 → false |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `IsTransient(err)` → 用 `status.Code(err)` 提取 gRPC status code，在瞬态集合中返回 true |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/errors): IsTransient 瞬态错误判断` |

---

### 3.4 pkg/health — 健康检查  ✅ 已完成

#### 讲解

**Why — 为什么需要统一健康检查**

K8s 依赖 liveness/readiness 探针决定是否重启 Pod、是否将 Pod 加入 Service 端点。如果每个服务各自实现 `/health` 和 `/ready`，会出现格式不一致（有的返回 HTML 有的返回 JSON）、检查逻辑不完整（有的只 ping 了 DB 忘了 Redis）。`pkg/health` 提供统一的探针 handler 和 Checker 抽象，11 个服务只需注册依赖即可。

此外，payment-svc 和 ca-svc 是纯 gRPC 服务，不启动 HTTP server，需要用 gRPC Health Checking Protocol 暴露健康状态。`pkg/health` 同时提供 gRPC 健康服务注册。

**What — 产出什么**

- `pkg/health/health.go` — HealthHandler + ReadyHandler + Checker 接口
- `pkg/health/checkers.go` — MySQLChecker / RedisChecker / KafkaChecker 内置实现
- `pkg/health/grpc_health.go` — RegisterGRPCHealth
- `pkg/health/health_test.go` / `pkg/health/checkers_test.go`

**How — 设计原理**

1. **Checker 接口 + 名称**：`type Checker interface { Check(ctx context.Context) error }` + `type NamedChecker interface { Checker; Name() string }`。
   ReadyHandler 仅接收 `...NamedChecker`（`ReadyHandler(checkers ...NamedChecker)`）。**Checker 必须有名字**——
   错误响应中 `"mysql: dial timeout"` 的 `"mysql"` 段来自 `NamedChecker.Name()`，没有名字的 Checker 无法被正确归因。
   `pkg/health` 内置的 `NewMySQLChecker/NewRedisChecker/NewKafkaChecker` 全部返回 `NamedChecker`，
   名称硬编码为 `"mysql"`/`"redis"`/`"kafka"`。各服务可自定义名称（如 `"mysql:order_db"`），但默认统一为小写服务/依赖名。
   这样 H3 步骤 3 的 errors 列表拼接才可实现（`fmt.Sprintf("%s: %v", checker.Name(), err)`）。

2. **Checker 超时**：每个 Checker 独立执行，超时 2s（`context.WithTimeout(ctx, 2s)`）。这样 DB 慢查询不会拖死整个 readiness 检查。

3. **ReadyHandler 聚合逻辑**：遍历所有 NamedChecker，任一失败则返回 503 + `{"status":"not ready","errors":["mysql: dial timeout","redis: connection refused"]}`（错误格式 `<name>: <error_msg>`，name 来自 `NamedChecker.Name()`）。全部通过返回 200 + `{"status":"ready"}`。HealthHandler 不检查依赖，始终返回 200 + `{"status":"ok"}`。

4. **内置 Checker**：MySQL 用 `db.PingContext(ctx)`，Redis 用 `client.Ping(ctx)`，Kafka 用 `sarama.Client` 获取 metadata。Checker 在构造时注入连接对象，不持有全局状态。**`sarama.Client` 必须由调用方创建并复用**——同一服务进程内 Kafka producer/consumer/health checker 共享同一 `sarama.Client`（避免重复 broker 连接）。`NewKafkaChecker(client sarama.Client) NamedChecker` 接受调用方传入的 client，不在内部创建。

5. **gRPC 健康检查**：使用 `google.golang.org/grpc/health/grpc_health_v1` 标准实现，`RegisterGRPCHealth(server)` 返回 `*health.Server`（不只注册）。调用方：
   - 启动时 `hs.SetServingStatus("", SERVING)`
   - 集成 ReadyHandler 失败时（DB/Redis/Kafka 不可用）`hs.SetServingStatus("", NOT_SERVING)`
   - 恢复时直接 `hs.SetServingStatus("", SERVING)`（`health.Server` 支持 SERVING/NOT_SERVING 之间反复切换，**不要调 `Shutdown()`**——`Shutdown()` 是不可逆的优雅关闭，调用后 Server 停止服务且无法复用）
   
   K8s 探针建议：
   - liveness 用 HTTP `/health`（pkg/health.HealthHandler，进程活即返回 200）
   - readiness 用 gRPC `grpc_health_probe` 检查 `service=""`（pkg/health 动态切换 SERVING/NOT_SERVING，依赖就绪才加入 Service 端点）

   `payment-svc`/`ca-svc` 是纯 gRPC 服务（无 HTTP），K8s 探针必须用 `grpc_health_probe` 而非 HTTP。
   仅启动时一次 `SetServingStatus(SERVING)` 会让 grpc_health_probe 形同虚设（即使 DB 挂了 K8s 也不会移除 Pod 端点），
   因此**必须实现动态切换**——但 K8s 探针响应有时延（默认 10s），建议 `notReadyThreshold=3` 连续失败才剔除端点。

6. **依赖**：logger（健康检查失败时记录 Warn 日志）、gin（仅用于 handler 注册）、`IBM/sarama`（KafkaChecker 使用，由调用方创建并注入）。可与 jwtx/grpcx/db 并行开发。

---

#### 实施步骤

**H1：HealthHandler — 存活探针**

> 需求：`GET /health` 返回 `{"status":"ok"}` + 200。不检查任何依赖，只要进程活着就返回 200。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestHealthHandler_ReturnsOK`：调用 `HealthHandler()` 返回的 `gin.HandlerFunc`，验证响应码 200，body `{"status":"ok"}` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `HealthHandler() gin.HandlerFunc` → `c.JSON(200, gin.H{"status": "ok"})` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/health): HealthHandler 存活探针` |

**H2：Checker 接口 + NamedChecker**

> 需求：`Check(ctx context.Context) error` 用于统一抽象各依赖的健康检查。
> `Name() string` 用于在 ReadyHandler 错误响应中标识失败的依赖（"mysql: dial timeout"）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestNamedChecker_ImplementsChecker`：定义 mock `namedChecker` 同时实现 `Check` 和 `Name`；断言 `var _ NamedChecker = namedChecker{}` 编译期检查（runtime 用 `assert.Implements` 二次验证） |
| 2 | 确认 FAIL（mock 未实现接口） | |
| 3 | **GREEN** | `type Checker interface { Check(ctx context.Context) error }` + `type NamedChecker interface { Checker; Name() string }` |
| 4 | 确认编译通过 + mock 实现 NamedChecker |
| 5 | commit | `feat(pkg/health): Checker + NamedChecker 接口定义` |

**H3 + H4：ReadyHandler — 就绪探针**

> 需求：接收 `...NamedChecker`，全部通过返回 `{"status":"ready"}` + 200；
> 任一失败返回 `{"status":"not ready","errors":["<name>: <err>"]}` + 503。
> 每个 Checker 超时 2s。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestReadyHandler_AllPass`：两个 mock NamedChecker（Name 分别为 "mysql"/"redis"）均返回 nil，验证 200 + `{"status":"ready"}`。`TestReadyHandler_OneFails`：名为 "redis" 的 mock 返回 error，名为 "mysql" 的 mock 返回 nil，验证 503 + `{"status":"not ready","errors":["redis: timeout"]}`（**字符串拼接**：`fmt.Sprintf("%s: %v", checker.Name(), err)`）。`TestReadyHandler_Timeout`：mock Check 阻塞 3s，验证 503 + errors 含 "context deadline exceeded" |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `ReadyHandler(checkers ...NamedChecker) gin.HandlerFunc` → 对每个 checker 创建 `context.WithTimeout(ctx, 2s)` → 调用 `Check(ctx)` → 收集 errors（`fmt.Sprintf("%s: %v", c.Name(), err)`）→ 全部 nil 则 200，否则 503 + errors 列表 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/health): ReadyHandler 就绪探针` |

**H5：内置 Checker**

> 需求：MySQLChecker 用 `db.PingContext`，RedisChecker 用 `client.Ping`，KafkaChecker 用 sarama Client 获取 metadata。
> 三个 Checker 全部实现 `NamedChecker`，名称硬编码为 `"mysql"`/`"redis"`/`"kafka"`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestMySQLChecker_Healthy`：用 `go-sqlmock` 模拟 MySQL，验证 ping 成功返回 nil。`TestMySQLChecker_Name`：断言 `c.Name() == "mysql"`。`TestRedisChecker_Healthy`：用 `miniredis` 模拟 Redis，验证返回 nil。`TestKafkaChecker_Healthy`：mock sarama.Client `Brokers()` 返回非空，验证返回 nil |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `NewMySQLChecker(db *sql.DB) NamedChecker` → `Check` 内 `db.PingContext(ctx)`。`NewRedisChecker(client *redis.Client) NamedChecker` → `Check` 内 `client.Ping(ctx).Err()`。`NewKafkaChecker(client sarama.Client) NamedChecker` → `Check` 内 `client.Brokers()` + `broker.Connected()`（不获取 metadata，避免依赖 zk/KRaft 额外连接）。**sarama.Client 由调用方创建并复用**（同进程内 Kafka producer/consumer/health checker 共享） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/health): 内置 MySQL/Redis/Kafka NamedChecker` |

**H6：gRPC 健康检查**

> 需求：`RegisterGRPCHealth(server)` 为纯 gRPC 服务注册 gRPC Health Checking Protocol。
> **必须返回 `*health.Server`** 而非仅注册——调用方需持有引用以便在依赖就绪状态变化时动态切换 SERVING/NOT_SERVING
> （见 How §4 设计原理，否则 K8s 探针形同虚设）。默认状态设为 `SERVING`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestRegisterGRPCHealth_DefaultServing`：创建 gRPC server → `hs := RegisterGRPCHealth(s)` → 通过 `grpc_health_v1.NewHealthClient` 调 `Check`，验证返回 `SERVING` 且 `hs != nil`（`hs` 可用于后续 `SetServingStatus` 切换状态）。`TestRegisterGRPCHealth_DynamicNotServing`：`hs.SetServingStatus("", NOT_SERVING)` → 验证 `Check` 返回 `NOT_SERVING` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `RegisterGRPCHealth(server *grpc.Server) *health.Server` → `hs := health.NewServer()` → `hs.SetServingStatus("", SERVING)` → `grpc_health_v1.RegisterHealthServer(server, hs)` → 返回 `hs` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/health): gRPC Health Checking Protocol 注册（返回 Server 支持动态切换）` |

---

### 3.5 pkg/jwtx — JWT 工具  ✅ 已完成

#### 讲解

**Why — 为什么需要统一 JWT 工具**

gateway、user-svc、notify-svc 三处都需要签发或验证 JWT。如果各自直接调 `golang-jwt/jwt`，会出现密钥管理不一致（有的读环境变量有的读文件）、Claims 结构不同（user_id 字段名不统一）、错误处理标准不一致（有的返回 401 有的返回 403）。`pkg/jwtx` 提供统一的签发、验证、中间件，三处只需注入同一把 secret。

Refresh token rotation 的安全逻辑（旧 token 复用检测、异常阈值吊销）如果散落在 user-svc 的业务代码里极易遗漏。封装在 jwtx 中，调用方只需实现 `TokenStore` 接口即可获得完整的安全防护。

**What — 产出什么**

- `pkg/jwtx/jwt.go` — Claims 定义 + Generate/Validate Access/Refresh Token
- `pkg/jwtx/middleware.go` — JWTAuthMiddleware + 便捷提取函数
- `pkg/jwtx/rotation.go` — TokenStore 接口 + Rotation 逻辑 + 复用检测
- `pkg/jwtx/jwt_test.go` / `pkg/jwtx/middleware_test.go` / `pkg/jwtx/rotation_test.go`

**How — 设计原理**

1. **Claims 结构**：`CustomClaims` 嵌入 `jwt.RegisteredClaims`，扩展 `UserID string` + `Role string` + `TokenID string`（签发时用 UUID 填充，rotation 时用作 `TokenStore.MarkUsed`/`IsTokenUsed` 的 key）。access token 和 refresh token 共用同一结构，通过 `jwt.RegisteredClaims` 的 `ExpiresAt` 区分时效。

2. **错误区分**：`ValidateAccessToken` 不直接返回"无效 token"，而是返回不同的 sentinel error（`ErrTokenExpired`/`ErrTokenInvalidSignature`/`ErrTokenMalformed`），调用方可以据此做不同处理（过期→提示刷新，签名无效→安全告警）。

3. **中间件设计**：`JWTAuthMiddleware(secret)` 从 `Authorization: Bearer <token>` 提取 token → 验证 → 将 `user_id` 和 `role` 注入 `gin.Context`（`c.Set("user_id", ...)`），下游 handler 通过 `UserIDFromToken(c)` / `RoleFromToken(c)` 读取。验证失败直接返回 401 JSON 错误响应。

4. **Refresh Token Rotation**：每次刷新时旧 token 立即失效（通过 `TokenStore.MarkUsed(tokenID)`），新 token 写入存储。若旧 token 被复用（攻击者持有），`IsTokenUsed(tokenID)` 返回 true → 触发 WARN 日志 + `refresh_token_reuse_total++`。同一个 user 在 5 分钟内 >3 次过期 token 尝试 → `TokenStore.RevokeAll(userID)` 吊销全部 refresh token + 告警。TokenStore 由 user-svc 实现（Redis 存储），jwtx 只定义接口和检测逻辑。

依赖：`golang-jwt/jwt`（JWT 签发/验证）、`gin-gonic/gin`（中间件）、`prometheus/client_golang`（J9 复用计数器）、`pkg/logger`（J9 复用检测 WARN）、`pkg/config`（**JWT_SECRET 注入**——见 J0 约定）。无内部 pkg 业务依赖，可与 health/grpcx/db 并行开发。

**J0：JWT_SECRET 注入约定（隐式前置约束）**

需求 J11 要求 notify-svc 复用同一把对称密钥签 WebSocket JWT。如果密钥注入路径不统一，notify-svc 与 user-svc 的密钥可能不一致 → 验签失败。

**约定**：
- 所有需要 JWT 签发/验证的服务（user-svc/notify-svc/gateway）**必须**从 `viper.GetString("jwt.secret")` 读取密钥
- `pkg/jwtx` 的所有函数接收 `secret string` 参数，**不持有全局状态、不读环境变量**
- 密钥本身从 `JWT_SECRET` env var 注入（K8s Secret / `.env` 文件，详见 §3.2 C1-C3）
- **禁止**调用方传入字面量（如 `pkg/jwtx.GenerateAccessToken(uid, role, "my-secret")`）——必须从 viper 读取

**未明确写测试**，但 J11 在 user-svc 集成时（4.1 实施步骤）会因密钥不一致而失败，故 J0 是**预防性约定**。

---

#### 实施步骤

**J1：GenerateAccessToken**

> 需求：`GenerateAccessToken(userID, role, secret string) (string, error)` — HS256，15 分钟有效期。Claims 含 `user_id` + `role`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestGenerateAccessToken`：生成 token → 用 `jwt.ParseWithClaims` 解析 → 验证 `user_id`/`role` 匹配，`ExpiresAt` 在 ~15 分钟后。同时验证 `jwt.SigningMethodHS256` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义 `CustomClaims`（嵌入 `jwt.RegisteredClaims` + `UserID`/`Role`/`TokenID`，签发时 `TokenID` 用 UUID 填充）。`GenerateAccessToken` → 构造 claims → `jwt.NewWithClaims(HS256, claims)` → `SignedString([]byte(secret))` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): GenerateAccessToken` |

**J2：ValidateAccessToken**

> 需求：`ValidateAccessToken(tokenString, secret string) (*CustomClaims, error)` — 返回 Claims 或区分过期/签名无效/格式错误的 sentinel error。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 表驱动：有效 token → 返回正确 claims；过期 token → `ErrTokenExpired`；错误签名 → `ErrTokenInvalidSignature`；格式错误 → `ErrTokenMalformed` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `ValidateAccessToken` → `jwt.ParseWithClaims(token, &CustomClaims{}, keyFunc)` → 用 `errors.Is` 区分 `jwt.ErrTokenExpired`/`jwt.ErrSignatureInvalid` 等，映射为 sentinel errors |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): ValidateAccessToken` |

**J3 + J4：GenerateRefreshToken + ValidateRefreshToken**

> 需求：Refresh Token 有效期 7 天，签发和验证逻辑同 access token（共用 `CustomClaims` 结构）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestGenerateRefreshToken`：验证 7 天有效期。`TestValidateRefreshToken`：验证过期/签名无效/格式错误 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `GenerateRefreshToken` → 同 J1 但 `ExpiresAt` 设为 7 天。`ValidateRefreshToken` → 委托 `ValidateAccessToken`（内部逻辑相同） |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): GenerateRefreshToken + ValidateRefreshToken` |

**J5 + J6：JWTAuthMiddleware**

> 需求：`JWTAuthMiddleware(secret string) gin.HandlerFunc` — 从 `Authorization: Bearer <token>` 提取并验证 token，失败返回 401 JSON 错误响应。成功将 `user_id` 和 `role` 注入 Gin context。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestJWTAuthMiddleware_ValidToken`：带有效 Bearer token 的请求 → 200，context 含 `user_id`/`role`。`TestJWTAuthMiddleware_MissingHeader`：无 Authorization header → 401 + JSON body 含错误码。`TestJWTAuthMiddleware_InvalidToken`：错误签名 → 401 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `JWTAuthMiddleware(secret)` → 从 header 提取 token → `ValidateAccessToken` → `c.Set("user_id", claims.UserID)` + `c.Set("role", claims.Role)` → `c.Next()`。失败时 `c.AbortWithStatusJSON(401, ...)` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): JWTAuthMiddleware + 便捷提取` |

**J7：便捷提取函数**

> 需求：`UserIDFromToken(c *gin.Context) string` / `RoleFromToken(c *gin.Context) string` 从 Gin context 读取中间件注入的值。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestUserIDFromToken`：中间件设值后提取正确。`TestUserIDFromToken_NotSet`：未设值时返回空字符串不 panic |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `UserIDFromToken(c)` → `c.GetString("user_id")`。`RoleFromToken(c)` → `c.GetString("role")` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): UserIDFromToken + RoleFromToken` |

**J8：TokenStore 接口 + Rotation 基础逻辑**

> 需求：`TokenStore` 接口（`MarkUsed(tokenID)` / `IsTokenUsed(tokenID)` / `RevokeAll(userID)`）。`RotateRefreshToken` 刷新时旧 token 立即失效，返回新 token pair。
>
> **J8 不负责复用检测的 WARN 日志和计数器**——这是 J9 的职责。J8 仅返回 `ErrTokenReused` sentinel error。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestRotateRefreshToken_HappyPath`：用 mock TokenStore 验证旧 token 被 `MarkUsed`、新 token pair 返回（claims 解析后 user_id/role 与旧 token 一致）。`TestRotateRefreshToken_TokenAlreadyUsed`：旧 token `IsTokenUsed=true` → 返回 `ErrTokenReused`（不调 MarkUsed，不调 WARN 日志，**不调计数器**——J8 步骤不引入 logger/prometheus 依赖） |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 定义 `TokenStore` 接口。`RotateRefreshToken(store TokenStore, oldToken, secret string) (access, refresh string, error)` → `ValidateRefreshToken(oldToken)` 获取 `claims` → `tokenID := claims.TokenID` → `store.IsTokenUsed(tokenID)` → true 则返回 `ErrTokenReused` → `store.MarkUsed(tokenID)` → 签发新 token pair（新 token 的 `TokenID` 用新 UUID）。**J8 不输出 logger/prometheus 调用**——这些副作用在 J9 添加 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): TokenStore 接口 + RotateRefreshToken 基础逻辑` |

**J9：复用检测 + WARN 日志 + Prometheus 计数器**

> 需求 J9 字面：旧 token 被复用时记录 WARN 日志 + `refresh_token_reuse_total` 递增。
> 步骤 3 之前"不引入 Prometheus 计数器"的描述与需求 J9 字面冲突，必须按需求实现计数器。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestRotateRefreshToken_ReuseIncrementsCounter`：mock TokenStore `IsTokenUsed=true` → 调 `RotateRefreshToken` → 验证 `refreshTokenReuseTotal`（`prometheus.Counter`）递增 1。`TestRotateRefreshToken_ReuseLogsWarn`：使用 `zap/observer` 测试 logger 验证 WARN 级别 + `user_id`/`token_id` 字段 |
| 2 | 确认 FAIL（counter 字段未声明） | |
| 3 | **GREEN** | `pkg/jwtx/metrics.go` 定义 `var refreshTokenReuseTotal = prometheus.NewCounter(prometheus.CounterOpts{Name: "refresh_token_reuse_total", Help: "..."})` + `init()` 注册到 `prometheus.DefaultRegisterer`。`RotateRefreshToken` 中检测到复用：`logger.L().Warn("refresh token reused", ...)` + `refreshTokenReuseTotal.Inc()` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): refresh token 复用检测 WARN + Prometheus 计数器` |

**J10：异常阈值检测**

> 需求：同一用户 5min 内 >3 次过期 token 尝试 → 吊销全部 refresh token + 告警。
>
> **API 职责（设计修正，2026-06-23）**：
> - `RecordExpiredAttempt` 由 `RotateRefreshToken` **内部调用**——复用检测是唯一知道"过期尝试"的地方，拆分出去调用方拿不到 userID，也容易忘记调。
> - `RotateRefreshToken(store, detector, oldToken, secret)` —— `detector` 为 `nil` 时跳过异常检测（向后兼容）。
> - 达到阈值时 `RotateRefreshToken` 内部调 `store.RevokeAll(userID)` + `logger.Error(...)`，返回 `ErrAnomalyDetected`。
> - `RecordExpiredAttempt` 保留为 public 方法，供单元测试直接验证计数逻辑。
> - 调用方只需检查 `err`：`ErrTokenReused` = 单次复用，`ErrAnomalyDetected` = 阈值突破已自动吊销。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestDetectAnomaly_BelowThreshold`：带 detector 调 `RotateRefreshToken` 3 次 → 每次返回 `ErrTokenReused`，`store.RevokeAll` 调用 0 次。`TestDetectAnomaly_ThresholdExceeded`：调 4 次 → 前 3 次返回 `ErrTokenReused`，第 4 次返回 `ErrAnomalyDetected`，`store.RevokeAll` 被调 1 次且参数为正确 userID，ERROR 日志存在。`TestDetectAnomaly_WindowSlides`：`WithClock` 注入假时钟，第 1 次调 → 推进 6min → 第 2 次调 → 返回 `ErrTokenReused`（窗口外，旧计数过期），再调 3 次触发 `ErrAnomalyDetected`。`TestDetectAnomaly_PerUser`：u1 第 4 次返回 `ErrAnomalyDetected` 时 u2 仍返回 `ErrTokenReused`（独立计数） |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | `NewAnomalyDetector(window time.Duration, threshold int, opts ...DetectorOption) *AnomalyDetector`，支持 `WithClock(func() time.Time)` option。`RecordExpiredAttempt(userID string) bool`：维护 `map[userID][]time.Time`，清理过期条目后追加当前时间戳，`len > threshold` 时清空列表返回 `true`。`RotateRefreshToken` 新增 `detector *AnomalyDetector` 参数；复用分支内先调 `detector.RecordExpiredAttempt`，达阈值则 `store.RevokeAll` + ERROR 日志 + 返回 `ErrAnomalyDetected`；未达阈值走原有 WARN + 计数器 + `ErrTokenReused` |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/jwtx): J10 异常阈值检测集成到 RotateRefreshToken 内部` |

**已知限制（实施时标注）**：
- `AnomalyDetector` 进程内计数，K8s 多副本部署下统计可能不准确（每副本独立计数，3 副本每副本 1 次 = 实际 3 次但每副本都 < 4）
- MVP 接受此限制；后期可考虑 Redis 共享计数（`pkg/redis` + Lua 脚本原子 INCR + EXPIRE）
- 此限制在 user-svc 集成时（4.1 U6 实施步骤）需在文档中标注

---

### 3.6 pkg/grpcx — gRPC 拦截器  ✅ 已完成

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

**涉及文件：** `pkg/grpcx/timeout.go`（已有 stub，补全实现）、`pkg/grpcx/timeout_test.go`（填充 5 个已有空函数骨架）。

> **知识点 — 什么是 `UnaryClientInterceptor`？** 它是 gRPC 提供的拦截器类型，签名长这样：`func(ctx, method, req, reply, cc, invoker, opts...) error`。你可以把它理解成"每次 gRPC 调用前后自动执行的钩子函数"——在执行真正的 `invoker`（发起网络请求）之前，拦截器可以修改 ctx（比如注入超时）、记录日志、或决定是否跳过本次调用。`TimeoutInterceptor(3s)` 是一个**闭包工厂**——调用它返回一个拦截器函数，这个函数被 gRPC 框架在每次调用时自动执行。
>
> **知识点 — 为什么 `defer cancel()` 是必须的？** `context.WithTimeout` 内部启动了一个 timer goroutine。如果你创建了子 context 但不调用它的 `cancel()`，那个 timer goroutine 会一直存活到超时触发才被 GC 回收。在高并发场景下（每秒数千次 gRPC 调用），每个泄漏的 goroutine 占用约 2KB 栈空间，几分钟就能耗尽内存。`defer cancel()` 保证无论函数如何返回（正常/panic），timer 立即被释放。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 5 个测试函数**（骨架已存在于 `timeout_test.go`）：<br><br>① `TestTimeoutInterceptor_NoDeadline`：创建拦截器（3s），传入 `context.Background()`（无 deadline），让 invoker 把收到的 ctx 捕获下来。断言 `capturedCtx.Deadline()` 返回 `ok=true`，且剩余时间 ≈ 3s。**目的：** 验证 ctx 无 deadline 时，拦截器自动注入。这是最常见场景——调用方没有设置超时。<br><br>② `TestTimeoutInterceptor_ExistingShorterDeadline`：先用 `context.WithTimeout` 创建 1s deadline 的 ctx，传入拦截器。断言捕获的 ctx deadline 仍为 1s（而非被覆盖成 3s）。**目的：** 验证 `min()` 语义——上游已设更短超时（1s < 3s），不应被加长。加长上游 deadline 会违反 deadline 传播契约。<br><br>③ `TestTimeoutInterceptor_ExistingLongerDeadline`：创建 10s deadline 的 ctx，传入拦截器。断言被收紧到 3s。**目的：** 验证安全上限——上游设了 10s，但本服务认为"任何下游调用的上限是 3s"，应收紧。防止一个慢下游拖住资源 10s。<br><br>④ `TestTimeoutInterceptor_AlreadyExpired`：创建已过期 ctx（`-1 * time.Second`），传入拦截器。断言不 panic。**目的：** `time.Until(d)` 在 deadline 已过时返回负数，常见的 bug 是对负数做了错误处理导致 panic。`remaining <= 0` 应走透传分支。<br><br>⑤ `TestTimeoutInterceptor_CancelCalled`：正常传入无 deadline ctx，invoker 内验证子 ctx 有 deadline。**目的：** 文档化 `defer cancel()` 约束——实际 goroutine 泄漏检查靠 `go test -race` 辅助验证。 |
| 2 | 确认 FAIL | `cd pkg && go test -run 'TestTimeoutInterceptor' ./grpcx/` — 预期编译错误（函数未实现），确认 RED。 |
| 3 | **GREEN** | 实现 `TimeoutInterceptor(defaultTimeout time.Duration) grpc.UnaryClientInterceptor`：<br><br>**Step 1** — 取上游 deadline：`deadline, ok := ctx.Deadline()`。<br>**Step 2** — 无 deadline（`!ok`）：`var cancel context.CancelFunc; ctx, cancel = context.WithTimeout(ctx, defaultTimeout); defer cancel()`，然后 `return invoker(ctx, method, req, reply, cc, opts...)`。注意用 `=` 赋值给外层 ctx 变量（非 `:=` 创建局部变量），保证 `defer cancel()` 生效于子 context。<br>**Step 3** — 有 deadline 且剩余 > defaultTimeout：同上，用 `WithTimeout` 创建更短的子 deadline 包裹。<br>**Step 4** — 有 deadline 且剩余 <= defaultTimeout：直接 `return invoker(ctx, ...)`。不二次包装，省去创建子 context 的开销。<br><br>**为什么需要显式判断 `remaining > defaultTimeout`？** `WithTimeout` 内部其实已经做了 `min(parentDeadline, timeout)`。但显式判断让我们在不需要收紧时跳过子 context 的创建，减少堆分配。 |
| 4 | 确认 PASS | `go test -race -run 'TestTimeoutInterceptor' ./grpcx/` — 5/5 PASS。`-race` 验证无 data race。 |
| 5 | commit | `feat(pkg/grpcx): TimeoutInterceptor + deadline 传播（min 语义）` |

**G2：CircuitBreaker 状态机**（需求 G3+G4）

> 需求 G3：`NewCircuitBreaker(failThreshold, openDuration)` — 连续 5 次失败 → 熔断 30s。
> 需求 G4：Closed → (连续 5 次失败) → Open → (30s 冷却) → HalfOpen → (1 次探测成功) → Closed / (探测失败) → Open。HalfOpen 状态通过 `inProbe atomic.Bool` 保证同时仅 1 个请求作为探测，其余请求直接拒绝（同 Open）。提供 `Reset()` 方法手动强制恢复 Closed。

**涉及文件：** 新建 `pkg/grpcx/circuitbreaker.go` + `pkg/grpcx/circuitbreaker_test.go`。

> **知识点 — 熔断器状态机原理：**
> ```
>   Closed ──(连续 N 次失败)──→ Open ──(冷却 30s 后)──→ HalfOpen
>     ↑                                                    │
>     └──(探测成功，恢复正常)───────←────────────────────────┘
>                                                        │
>                                          (探测失败，重新冷却) → Open
> ```
> `inProbe atomic.Bool` 是 HalfOpen 的"单探测闸门"——`Allow()` 中用 `CompareAndSwap(false, true)` 做原子的"抢锁"，只有抢到的 goroutine 成为探测请求。其余并发请求同 Open 处理直接拒绝。这避免了"半开时大量请求涌入，把刚恢复的下游又打垮"。
>
> **知识点 — `ErrCircuitOpen` 的 sentinel error 设计：** 实现 `GRPCStatus()` 返回 `codes.Unavailable`（供外部消费者将其视为普通 gRPC 错误），但**内部拦截器间必须用 `errors.Is(err, ErrCircuitOpen)` 识别**——不能通过 `status.Code(err)` 判断，因为后者会将其转换为 `Unavailable`，和真正 downstream 的 `Unavailable` 无法区分。使用**私有 struct**（`sentinelError`）防止外部包伪造 `ErrCircuitOpen` 值。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 10 个测试函数**（新建 `circuitbreaker_test.go`）：<br><br>① `TestCircuitBreaker_ClosedToOpen`：`NewCircuitBreaker("test", 3, 100ms)`，连续调 3 次 `Allow()`→`RecordFailure()`，第 4 次 `Allow()` 返回 false。**目的：** 验证连续失败计数达到阈值后断路器打开。<br><br>② `TestCircuitBreaker_OpenToHalfOpen`：熔断后 `time.Sleep(120ms)` 等待冷却（openDuration=100ms，留 20ms 余量），再调 `Allow()` 返回 true；随即第二个 `Allow()` 返回 false（inProbe 单探测闸门）。**目的：** 验证冷却时间后自动进入 HalfOpen 探测状态，且仅允许 1 个探测请求。<br><br>③ `TestCircuitBreaker_HalfOpenToClosed`：HalfOpen 下 `RecordSuccess()` 后 `Allow()` 恢复返回 true。**目的：** 验证探测成功后断路器关闭，failCount 重置。<br><br>④ `TestCircuitBreaker_HalfOpenToOpen`：HalfOpen 下 `RecordFailure()` 后立即 `Allow()` 返回 false。**目的：** 验证探测失败不回 Closed，而是立即回到 Open 重新计时冷却。<br><br>⑤ `TestCircuitBreaker_HalfOpenOnlyOneProbe`：进入 HalfOpen 后，第 1 个 `Allow()` 返回 true，随即第 2 个并发 `Allow()` 返回 false。**目的：** 验证 `inProbe` CAS 保证同时仅 1 个探测。<br><br>⑥ `TestCircuitBreaker_Reset`：Open 下调 `Reset()` 后 `Allow()` 返回 true。**目的：** 验证手动恢复功能。<br><br>⑦ `TestErrCircuitOpen_IsSentinel`：`status.FromError(ErrCircuitOpen)` 返回 `codes.Unavailable`。**目的：** 验证 sentinel 的 GRPCStatus 实现正确。<br><br>⑧ `TestCircuitBreaker_HalfOpenProbeFailure`：HalfOpen 下调 `RecordFailure()` → Open，再等一次冷却后 `Allow()` 返回 true。**目的：** 验证 `RecordFailure` 在 HalfOpen 分支正确执行 `inProbe.Store(false)`——否则再次冷却后无法进入 HalfOpen（熔断器被永久卡死）。与 ④ 的区别：④ 验证"立即回 Open"，⑧ 验证"可以再次进入 HalfOpen"。<br><br>⑨ `TestCircuitBreaker_Concurrent`：10 goroutine × 20 次并发调 `Allow()` + `RecordFailure()`，使用 `sync.WaitGroup` 确保 goroutine 全部完成。无断言，靠 `go test -race` 检测 data race。**目的：** gRPC 多 goroutine 并发调用场景下 `sync.Mutex` 的正确性验证。<br><br>⑩ `TestCircuitBreaker_RecordNonTransientFailure`：场景 A — Closed 下调 `RecordNonTransientFailure()` 后 `Allow()` 仍返回 true，再 3 次 `RecordFailure()` 后熔断（证明 failCount 未被清零）。场景 B — HalfOpen 下调 `RecordNonTransientFailure()` 后 `Allow()` 返回 false（视为探测失败回 Open）。**目的：** 验证 `RecordNonTransientFailure` 在 Closed 下是 noop（防止攻击者持续 4xx 清零 failCount），在 HalfOpen 下等同于 RecordFailure（探测失败）。 |
| 2 | 确认 FAIL | `go test -race -run 'TestCircuitBreaker|TestErrCircuitOpen' ./grpcx/` — 预期编译错误（类型/函数未定义）。 |
| 3 | **GREEN** | **A. 数据结构：** `CircuitBreaker` struct 包含：`service string`（标识下游服务名）、`state State`（Closed/Open/HalfOpen 三态）、`failCount int`（连续失败计数）、`failThreshold int`（阈值，默认 5）、`openDuration time.Duration`（冷却时长，默认 30s）、`openedAt time.Time`（进入 Open 的时间戳）、`inProbe atomic.Bool`（HalfOpen 单探测闸门）、`mu sync.Mutex`（保护以上字段的并发访问）。`State` 定义为 `int` 枚举，实现 `String()` 方法返回 "closed"/"open"/"half_open"。<br><br>**B. `ErrCircuitOpen`：** 私有 struct `sentinelError{msg string}`，实现 `Error()` 和 `GRPCStatus()`（→ `codes.Unavailable`）。导出的 `var ErrCircuitOpen` 是该类型的全局实例。<br><br>**C. 方法实现：**<br>• `Allow() bool`：加锁 → switch state。Closed→true。Open→检查 `time.Since(openedAt) >= openDuration`：是则尝试 `inProbe.CompareAndSwap(false,true)`，CAS 成功 → 转 HalfOpen + WARN 日志 + true；CAS 失败（已有探测）→ false。冷却未到→false。HalfOpen→false（只有 CAS 成功的那个 goroutine 返回了 true，后续都走这里）。<br>• `RecordSuccess()`：加锁 → Closed 时 `failCount=0`；HalfOpen 时 → 转 Closed + `failCount=0` + `inProbe.Store(false)` + WARN 日志（"circuit breaker closed"）。<br>• `RecordFailure()`：加锁 → Closed 时 `failCount++`，达阈值 → 转 Open + `openedAt=now` + WARN 日志。HalfOpen 时 → 转 Open + `inProbe.Store(false)` + WARN 日志。<br>• `RecordNonTransientFailure()`：加锁 → HalfOpen 时同 RecordFailure 的 HalfOpen 分支（探测失败）；Closed/Open 时 **noop**——不增 failCount，不重置。**设计意图：** 防止攻击者持续发 4xx 错误清零 failCount。<br>• `Reset()`：加锁 → `state=Closed; failCount=0; inProbe.Store(false)` + INFO 日志。<br><br>所有方法 `mu.Lock()/defer mu.Unlock()`。`NewCircuitBreaker(service, threshold, duration)` 返回初始化好的实例。 |
| 4 | 确认 PASS | `go test -race -run 'TestCircuitBreaker|TestErrCircuitOpen' ./grpcx/` — 10/10 PASS。 |
| 5 | commit | `feat(pkg/grpcx): CircuitBreaker 状态机（HalfOpen 单探测 + Reset）` |

**G3：CircuitBreakerInterceptor + 瞬态错误分类**（需求 G6+G7+C-8 防传染）

> 需求 G6：仅瞬态错误计入熔断计数。
> 需求 G7：InvalidArgument/NotFound/PermissionDenied 不计入。
> C-8 修复：ErrCircuitOpen 不触发外层 CB RecordFailure（防熔断器传染）。

**涉及文件：** 编辑 `pkg/grpcx/circuitbreaker.go`（追加 `CircuitBreakerInterceptor` 函数）、`pkg/grpcx/circuitbreaker_test.go`（追加 4 个测试）。

> **知识点 — 熔断器传染问题（C-8 为什么重要）：**
> ```
> order-svc → contract-svc → ca-svc
>    CB(A)        CB(B)        CB(C)
> ```
> ca-svc 故障 → CB(C) 熔断 → 返回 ErrCircuitOpen。如果没有 C-8 修复，CB(B) 看到这个 error 的 GRPCStatus 是 `Unavailable`（瞬态），就会调 `RecordFailure()`，累计后 CB(B) 也熔断 → CB(A) 同样被拖垮。一个 ca-svc 故障传染了整条调用链！C-8 的做法是：CB 拦截器在错误分类的**第一步**就检查 `errors.Is(err, ErrCircuitOpen)`——如果是，直接透传，不调 `RecordFailure()`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **追加 4 个测试到 `circuitbreaker_test.go`：**<br><br>① `TestCBInterceptor_RecordsTransient`：表驱动，invoker 分别返回 `Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`。通过拦截器调用后，cb 的 failCount 累计 ≥3，`Allow()` 返回 false（熔断打开）。**目的：** 验证 4 种瞬态 gRPC 错误均被 `RecordFailure()` 计入。<br><br>② `TestCBInterceptor_IgnoresCallerError`：表驱动，invoker 分别返回 `InvalidArgument`/`NotFound`/`PermissionDenied`。通过拦截器调用 3 次后，cb 的 `Allow()` 仍返回 true。**目的：** 验证调用方错误不计入 failCount，且 failCount **不被重置**（攻击者不能通过持续 4xx 清零计数器）。<br><br>③ `TestCBInterceptor_OpenCircuit`：先 `cb.RecordFailure()` 打开断路器，然后拦截器调用时断言 invoker **不被调用**（短路），且返回的 error 是 `errors.Is(err, ErrCircuitOpen)` 而非被 `status.Error` 包装。**目的：** 验证 Open 状态短路 + sentinel 身份保留供外层 CB 识别。<br><br>④ `TestCBInterceptor_NoCBPropagation`：模拟嵌套场景——外层 CB(A) 的拦截器调用 invoker，invoker 返回 `ErrCircuitOpen`（模拟内层 CB(B) 已熔断）。断言外层 `outerCB.Allow()` 仍返回 true（failCount 未被累加）。**目的：** 验证 C-8 防传染逻辑。 |
| 2 | 确认 FAIL | `go test -race -run 'TestCBInterceptor' ./grpcx/` — 预期 `CircuitBreakerInterceptor` 未定义。 |
| 3 | **GREEN** | 实现 `CircuitBreakerInterceptor(cb *CircuitBreaker) grpc.UnaryClientInterceptor`：<br><br>**Step 1 — 断路器检查：** `if !cb.Allow()` → `return ErrCircuitOpen`（直接返回 sentinel，不调 `status.Error` 包装，保留 sentinel 身份供外层 CB 的 `errors.Is` 识别）。<br><br>**Step 2 — 调用下游：** `err := invoker(ctx, ...)`。如果 `err == nil` → `cb.RecordSuccess()` 然后返回 nil。<br><br>**Step 3 — 错误分类（顺序至关重要！）：** <br>a. 先检查 `errors.Is(err, ErrCircuitOpen)` → 是则直接 `return err`，不调 `RecordFailure`（C-8 防传染）。<br>b. 再检查 `apperr.IsTransient(err)` → 是则调 `cb.RecordFailure()`（计入 failCount）。<br>c. 否则调 `cb.RecordNonTransientFailure()`（Closed 状态下 noop，HalfOpen 下视为探测失败）。<br><br>**为什么顺序不能反：** `ErrCircuitOpen.GRPCStatus()` 返回 `Unavailable`，而 `Unavailable` 属于 transient。如果先判断 `IsTransient`，ErrCircuitOpen 会被错误地走 `RecordFailure()` 分支，导致外层 CB 被内层 CB 的熔断拖垮（熔断器传染）。 |
| 4 | 确认 PASS | `go test -race -run 'TestCBInterceptor|TestCircuitBreaker' ./grpcx/` — 全部 PASS。 |
| 5 | commit | `feat(pkg/grpcx): CircuitBreakerInterceptor + 瞬态错误分类（防 4xx 清零 + 防熔断传染）` |

**G4：每下游独立实例 + 状态日志**（需求 G5）

> 需求 G5：每个下游独立熔断器实例，互不影响。状态变更写 WARN 日志含 service 标识。

**涉及文件：** 编辑 `pkg/grpcx/circuitbreaker_test.go`（追加 2 个验证测试）。G2 的实现已包含 `service` 字段和日志调用——本步骤是**验证**它们正确工作。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **追加 2 个测试：**<br><br>① `TestCB_PerServiceIsolation`：创建两个 CB 实例 `NewCircuitBreaker("payment-svc", ...)` 和 `NewCircuitBreaker("coupon-svc", ...)`。将 payment-svc 的 CB 熔断。断言 coupon-svc 的 `Allow()` 仍返回 true。**目的：** 验证不同 service 的 CB 实例完全独立，不共享任何状态（各自的 `failCount`/`state`/`mu`）。<br><br>② `TestCB_StateChangeLogs`：创建 CB，触发 RecordFailure 使其 Closed→Open。断言不 panic。**目的：** 验证状态变更处调用了 `logger.L().Warn(...)` 且传入了 `zap.String("service", cb.service)`。实际日志内容通过人工或集成测试验证。 |
| 2 | 确认 FAIL | `go test -race -run 'TestCB_PerServiceIsolation|TestCB_StateChangeLogs' ./grpcx/` — 如果 G2 已正确实现 `NewCircuitBreaker(service, ...)` 和日志调用，此步可能直接 PASS（G4 是验证步骤）。 |
| 3 | **GREEN** | 如果测试失败，检查：① `NewCircuitBreaker` 是否接受 `service string` 参数并存入 struct；② `RecordFailure()` 的 Closed→Open 分支、`RecordSuccess()` 的 HalfOpen→Closed 分支、`Allow()` 的 Open→HalfOpen 分支中是否调用了 `logger.L().Warn(...)` 并传入 `zap.String("service", cb.service)`。状态日志格式：`"circuit breaker opened"` / `"circuit breaker closed (probe succeeded)"` / `"circuit breaker opened (probe failed)"` / `"circuit breaker half-open (probe)"`。 |
| 4 | 确认 PASS | `go test -race -run 'TestCB_' ./grpcx/` — 全部 PASS。 |
| 5 | commit | `feat(pkg/grpcx): 每下游独立熔断器 + 状态变更日志` |

**G5：WithRetryable + RetryInterceptor**（需求 G8+G9+G10+G12）

> 需求 G8：`RetryInterceptor(maxRetries)` — 最多 2 次重试，仅幂等操作。
> 需求 G9：支付/核销不重试；超时后通过幂等键查询结果（调用方控制，不标记 WithRetryable 即可）。
> 需求 G10：重试间隔 100ms ± 50ms 随机抖动（防 thundering herd），每次前检查 ctx。
> 需求 G12：`WithRetryable(ctx)` 标记可重试；未标记的调用不被重试。

**涉及文件：** 新建 `pkg/grpcx/retry.go` + `pkg/grpcx/retry_test.go`。

> **知识点 — context key 约定：** `WithRetryable` 使用 `context.WithValue` 存储标记。key 必须用**未导出的空 struct**（`type retryableKey struct{}`），不能是 `string`。因为 `struct{}` 类型的 key 在包外不可访问，杜绝了其他包用同名 string 产生 key 碰撞。如果两个包都用 `"retryable"` 作为 key，后者的 `WithValue` 会覆盖前者的值——用私有 struct 一劳永逸避免此问题。
>
> **知识点 — 重试前错误过滤：** 不是所有错误都值得重试。① `ErrCircuitOpen` → 断路器已打开，重试毫无意义；② 非瞬态错误（`InvalidArgument`/`NotFound`/`PermissionDenied`）→ 请求本身就错了，重试同样会失败；③ 仅瞬态错误（`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`）→ 可能是临时的，可以重试。调用方通过 `ctx = grpcx.WithRetryable(ctx)` 显式标记哪些调用可重试——支付/核销不标记即可保证永不重试。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `retry_test.go`，编写 7 个测试：**<br><br>① `TestWithRetryable`：`WithRetryable(ctx)` 后 `IsRetryable(ctx) == true`；不标记时 `IsRetryable == false`。<br><br>② `TestRetryInterceptor_RetriesOnTransient`：创建 `RetryInterceptor("test", 2)`，invoker 前 2 次返回 `Unavailable`、第 3 次成功。断言 invoker 被调 3 次。**目的：** 1 初始 + 2 重试 = 3 次总调用。<br><br>③ `TestRetryInterceptor_SkipsCircuitOpen`：invoker 返回 `ErrCircuitOpen`。断言仅调用 1 次（立即返回，不重试）。**目的：** 断路器已打开，重试无意义。<br><br>④ `TestRetryInterceptor_SkipsCallerError`：invoker 返回 `InvalidArgument`。断言仅调用 1 次。**目的：** 请求本身错误，重试不会改变结果。<br><br>⑤ `TestRetryInterceptor_NoRetryWithoutMarker`：ctx **未标记** retryable，invoker 返回 `Unavailable`。断言仅调用 1 次。**目的：** 非幂等写操作（支付/核销）的保护机制。<br><br>⑥ `TestRetryInterceptor_CtxCancelled`：标记 retryable，但在重试等待期间（50ms 后）cancel ctx。断言调用次数 ≤2。**目的：** ctx 取消后立即停止重试等待。<br><br>⑦ `TestRetryInterceptor_ExhaustionLogs`：invoker 持续返回 `Unavailable`，maxRetries=2。断言最终返回错误。**目的：** 重试耗尽后 WARN 日志含 `service`/`method` 字段。 |
| 2 | 确认 FAIL | `go test -race -run 'TestRetryInterceptor|TestWithRetryable' ./grpcx/` — 预期 `RetryInterceptor`/`WithRetryable`/`IsRetryable` 未定义。 |
| 3 | **GREEN** | **A. Context marker：** `type retryableKey struct{}`（私有空 struct，防 key 碰撞）。`WithRetryable(ctx) context.Context` → `context.WithValue(ctx, retryableKey{}, true)`。`IsRetryable(ctx) bool` → `ctx.Value(retryableKey{}).(bool)` 类型断言。<br><br>**B. RetryInterceptor 逻辑：** `RetryInterceptor(service string, maxRetries int) grpc.UnaryClientInterceptor`。<br><br>**Step 1 — 未标记直接放行：** `if !IsRetryable(ctx)` → `return invoker(ctx, ...)`。这是支付/核销等非幂等操作的保护——不调 `WithRetryable` 的调用永不重试。<br><br>**Step 2 — 重试循环：** `for attempt := 0; attempt <= maxRetries; attempt++`。每次循环前检查 `ctx.Done()`，已取消则返回 `lastErr`。调用 `invoker`，成功则返回 nil。<br><br>**Step 3 — 错误过滤：** 失败后先检查 `errors.Is(err, ErrCircuitOpen) || !apperr.IsTransient(err)` → 是则立即 `return err` 不重试（CB 打开重试无意义；非瞬态错误重试同样失败）。<br><br>**Step 4 — 抖动等待：** `jitter := 50ms + rand.Intn(101)ms`（50~150ms 随机）。`select { case <-ctx.Done(): return lastErr; case <-time.After(jitter): }` 等待期间仍响应 ctx 取消。<br><br>**Step 5 — 耗尽告警：** 循环结束仍未成功 → `logger.L().Warn("retry exhausted", ...)` 含 `service`/`method`/`max_retries`/`error` 字段，然后返回 `lastErr`。<br><br>**为什么 `errors.Is(err, ErrCircuitOpen)` 检查要在 `IsTransient` 之前：** `ErrCircuitOpen.GRPCStatus()` 返回 `Unavailable`（属于 transient）。顺序反了会导致 circuit open 时也重试——每次重试都被 CB 拦截器拒绝，白白浪费次数和延迟。 |
| 4 | 确认 PASS | `go test -race -run 'TestRetryInterceptor|TestWithRetryable' ./grpcx/` — 7/7 PASS。 |
| 5 | commit | `feat(pkg/grpcx): WithRetryable + RetryInterceptor（错误过滤 + 抖动 + 耗尽日志）` |

**G6：ChainUnaryClient 洋葱组合**（需求 G11）

> 需求 G11：`ChainUnaryClient(interceptors ...) grpc.UnaryClientInterceptor` — 按传入顺序外→内包裹。典型：`ChainUnaryClient(Timeout(3s), Retry(2), CB(cb))`。

**涉及文件：** 新建 `pkg/grpcx/chain.go` + `pkg/grpcx/chain_test.go`。

> **知识点 — 洋葱模型：**
> ```
> ChainUnaryClient(Timeout, Retry, CB)
> 
> 执行流（请求进入→到达 invoker→返回）：
>   Timeout:before → Retry:before → CB:before → invoker() → CB:after → Retry:after → Timeout:after
> ```
> 外层（Timeout）最先执行、最后返回。内层（CB）最靠近实际网络调用。Retry 在中间——每次重试都会重新经过内层 CB。构建时**从右向左 reduce**：先让最内层包裹 invoker，然后逐层向外包裹。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `chain_test.go`，编写 2 个测试：**<br><br>① `TestChainUnaryClient_Order`：创建 3 个 spy interceptors（各自记录 "name:before" / "name:after"），组合为 chain。调用 chain，断言记录的顺序为 `["timeout:before", "retry:before", "cb:before", "invoker", "cb:after", "retry:after", "timeout:after"]`。**目的：** 精确验证洋葱执行顺序。<br><br>② `TestChainUnaryClient_Integration`：组合真实 `TimeoutInterceptor(3s)` + `RetryInterceptor("test", 2)` + `CircuitBreakerInterceptor(cb)`。invoker 第 1 次返回 `Unavailable`、第 2 次成功。断言 callCount=2 且 cb 仍 Closed。**目的：** 验证三者正确协作——CB 记录第一次失败，Retry 触发重试，第二次成功 CB 重置计数。 |
| 2 | 确认 FAIL | `go test -race -run 'TestChainUnaryClient' ./grpcx/` — 预期 `ChainUnaryClient` 未定义。 |
| 3 | **GREEN** | 实现 `ChainUnaryClient(interceptors ...grpc.UnaryClientInterceptor) grpc.UnaryClientInterceptor`：<br><br>**核心算法 — 从右向左 reduce：** 对于 `[A, B, C]`，构建 `A(B(C(invoker)))`。执行时最外层 A 先进入、最后退出。<br><br>**Step 1 — 边界处理：** `len == 0` → 返回一个直通拦截器（直接调 invoker）；`len == 1` → 直接返回该拦截器。<br><br>**Step 2 — 多拦截器组合：** `wrapped := interceptors[最后一个]`。`for i := len-2; i >= 0; i--` 中，每次取 `outer = interceptors[i]`，`inner = wrapped`，构造新闭包 `wrapped = func(...) { return outer(ctx, ..., func(subCtx, ...) { return inner(subCtx, ..., invoker, ...) }, opts...) }`。outer 调用时，其 invoker 参数就是 inner 的调用。<br><br>**举例：** `Chain(Timeout, Retry, CB)` → 先让 CB 成为 wrapped → 循环中 Retry 包裹 (CB + invoker) → Timeout 包裹 (Retry + CB + invoker)。最终调用 Timeout 时：Timeout → Retry → CB → invoker。 |
| 4 | 确认 PASS | `go test -race -run 'TestChainUnaryClient' ./grpcx/` — 2/2 PASS。 |
| 5 | commit | `feat(pkg/grpcx): ChainUnaryClient 洋葱组合` |

**G7：Prometheus 指标（C-13 补全）**

> 需求：`grpc_circuit_breaker_state` gauge（按 service/state 标签） + `grpc_retry_attempts_total` counter（按 service/method 标签）。What-产出段已声明 `pkg/grpcx/metrics.go`，但 G1-G6 实施步骤遗漏——本步骤补齐。

**涉及文件：** 新建 `pkg/grpcx/metrics.go` + `pkg/grpcx/metrics_test.go`；编辑 `pkg/grpcx/circuitbreaker.go`（在状态转换处加 gauge 设置）、`pkg/grpcx/retry.go`（在重试循环内加 counter 递增）。

> **知识点 — Prometheus Gauge 的 1/0 状态模式：** 每个状态标签组合的值为 0 或 1——当前活跃状态设为 1，其余设为 0。好处：`grpc_circuit_breaker_state{state="open"} == 1` 这条 PromQL 就能查出所有熔断中的服务。告警规则：`grpc_circuit_breaker_state{state="open"} == 1` 持续 1m → PagerDuty。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `metrics_test.go`，编写 2 个测试：**<br><br>① `TestMetrics_CBStateGaugeOnTransition`：创建 CB（payment-svc, threshold=2），连续 2 次 `RecordFailure()` 触发 Closed→Open。用 `testutil.ToFloat64(CircuitBreakerState.WithLabelValues("payment-svc","open"))` 断言 = 1。等待冷却，`Allow()` + `RecordSuccess()` 恢复 → 断言 closed=1, open=0。**目的：** 验证状态转换时 gauge 正确切换——旧状态设为 0，新状态设为 1。<br><br>② `TestMetrics_RetryAttemptsCounter`：创建 `RetryInterceptor("payment-svc", 2)`，invoker 持续返回 `Unavailable`。用 `testutil.ToFloat64(RetryAttemptsTotal.WithLabelValues("payment-svc", "/payment.PaymentService/Pay"))` 断言 = 2。**目的：** 验证每次重试都递增 counter。 |
| 2 | 确认 FAIL | `go test -race -run 'TestMetrics_' ./grpcx/` — 预期 `CircuitBreakerState`/`RetryAttemptsTotal` 未定义。 |
| 3 | **GREEN** | **A. 新建 `metrics.go`：** 定义两个**导出**变量（大写开头，遵循项目约定 `pkg/jwtx/metrics.go` 的模式，方便外部测试包访问）：`CircuitBreakerState = prometheus.NewGaugeVec(..., []string{"service","state"})` + `RetryAttemptsTotal = prometheus.NewCounterVec(..., []string{"service","method"})`。在 `init()` 中用 `prometheus.MustRegister(...)` 注册到 DefaultRegisterer。<br><br>**B. 编辑 `circuitbreaker.go`：** 在以下 4 处状态转换追加 gauge 更新（设为 1/0 模式）：<br>• `RecordFailure()` Closed→Open: 设 `closed=0, open=1`<br>• `RecordFailure()` HalfOpen→Open: 设 `half_open=0, open=1`<br>• `RecordSuccess()` HalfOpen→Closed: 设 `half_open=0, closed=1`<br>• `Allow()` Open→HalfOpen: 设 `open=0, half_open=1`<br>• `Reset()`: 清除所有状态标签（`open=0, half_open=0`），设 `closed=1`<br><br>**C. 编辑 `retry.go`：** 在重试循环内、`time.After(jitter)` 之后、下一次循环之前加一行：`RetryAttemptsTotal.WithLabelValues(service, method).Inc()`。注意放在 `select` 的 `case <-time.After(jitter):` 分支内，确保只在实际 sleep 完成并即将重试时计数（而非 ctx 取消分支）。 |
| 4 | 确认 PASS | `go test -race -run 'TestMetrics_' ./grpcx/` — 2/2 PASS。 |
| 5 | commit | `feat(pkg/grpcx): Prometheus 指标（CB 状态 gauge + 重试 counter）` |

依赖：
- `pkg/errors`（`IsTransient(err)` — 瞬态错误判定，供 CB 和 Retry 拦截器使用）
- `pkg/logger`（状态变更 WARN/INFO 日志、重试耗尽 WARN 日志）
- `github.com/prometheus/client_golang`（Prometheus 指标注册与导出）
- `google.golang.org/grpc`（拦截器类型定义、`status`/`codes` 包）

与 health/db 可并行开发。G1 和 G2-G4 可并行；G5 建议在 G1 之后（重试需超时上下文）；G6 在所有拦截器完成后组合；G7 可与 G3/G5 并行。

**调用方连接管理约束已分散到各服务需求章节**（4.1 user-svc / 4.6 contract-svc / 4.9 order-svc / 4.10 notify-svc / 五 Gateway），各服务实施时按各自下游服务列表建立独立连接。3.6 章节仅提供 `pkg/grpcx` 拦截器库本身，不再集中描述。

---

### 3.7 pkg/db — 数据库轻量封装  ✅ 已完成

#### 讲解

**Why — 为什么需要数据库轻量封装**

`database/sql` 提供了正确的并发模型和连接池，但 API 过于原始：每次 Scan 都要手写 `rows.Scan(&a, &b, &c)`，列名和结构体字段的对应靠人工数位置，分页参数校验和 IN 子句拼接散落在各服务中容易出错。10 个 MySQL 服务（notify-svc 用 MongoDB）面临相同的重复代码：连接池配置、Scan 样板、分页/IN 子句/简单 INSERT 的反射拼接。

本项目明确拒绝 ORM（全局约束），但"不用 ORM"不等于"手写一切"。`pkg/db` 在 `database/sql` 之上提供约 500 行的轻量封装，覆盖最高频且最易出错的 CRUD 操作。

**What — 产出什么**

- `pkg/db/mysql.go` — `NewMySQL(dsn)` 连接池工厂
- `pkg/db/scan.go` — `ScanRows` / `ScanRow` 列名→结构体映射（`db:` tag）
- `pkg/db/paginate.go` — `Paginate(page, pageSize)` 分页参数标准化
- `pkg/db/clause.go` — `InClause(prefix, values)` IN 子句安全展开
- `pkg/db/insert.go` — `InsertRow(ctx, db, table, src)` 反射生成 INSERT
- `pkg/db/tx.go` — `WithTx(ctx, db, fn)` 事务辅助
- `pkg/db/version.go` — `UpdateWithVersion(ctx, db, query, version, args)` 乐观锁更新
- 对应 7 个 `*_test.go` 文件

**How — 设计原理**

1. **DSN 由调用方传入，pkg/db 不读配置。** `NewMySQL(dsn string)` 接受 DSN 字符串，各服务从 `viper.GetString("db.dsn")` 读取后传入。这保持 `pkg/db` 对 `pkg/config` 的零依赖（测试时直接传字面量 DSN），同时允许不同服务使用不同数据库名。

2. **连接失败必须记 ERROR 日志。** 数据库不可达是基础设施级故障，应在故障点就近记录。日志中 DSN 须脱敏处理（截断 `@` 之后含密码部分）。`pkg/db` 代码级依赖 `pkg/logger`，不依赖 `pkg/config`。

3. **反射列名映射以 `db:` tag 为索引。** 与 `encoding/json` 的 `json:` tag 同模式——结构体字段打 `db:"column_name"`，ScanRows 在第一次 `Columns()` 调用时构建 `colIndex map[string]int`（列名→列序号），后续每行按 tag 取值 Scan。无 `db:` tag 的字段跳过，无对应列的字段保持零值。

4. **ScanRow 顺序匹配（非列名）。** `*sql.Row` 没有 `Columns()` 方法，无法获取列名。`ScanRow` 只能按**字段声明顺序**逐字段 Scan，要求调用方 SELECT 列顺序与 struct 字段声明顺序一致。需要列名安全映射时用 `Query` + `ScanRows` 取首行。

5. **InsertRow 与 ScanRows 共享 colIndex 构建逻辑。** 反射构建的字段信息同时服务于 Scan（列名→字段指针）和 Insert（`db:` tag 名→列名列表 + 字段值列表），提取为内部 `structFields()` 函数消除重复。

6. **事务辅助不吞没 panic。** `WithTx` 在 `defer` 中 `recover()`，panic 时仍 Rollback 然后 `re-panic`，保证连接不泄漏。

依赖：`database/sql` + `go-sql-driver/mysql`（驱动 `_` 导入）+ `pkg/logger`（连接失败 ERROR 日志）。`pkg/config` **不是**代码级依赖——DSN 由调用方传入。

---

#### 实施步骤

**D1：NewMySQL 连接池工厂**

> 需求：`NewMySQL(dsn) (*sql.DB, error)` — 连接池 MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping 探活（3s 超时）。
>
> **职责边界：** DSN 由调用方从 viper 读取后传入，`pkg/db` 不读配置、不 import `pkg/config`。连接失败（`sql.Open` 或 ping）时记录 ERROR 日志，DSN 须脱敏（截断密码部分），然后返回 wrapped error。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `mysql_test.go`，编写 4 个测试：**<br><br>① `TestNewMySQL_PoolDefaults`：用 testcontainers-go 启动 MySQL 容器，`NewMySQL(dsn)` 返回 `*sql.DB`。验证 `Stats().MaxOpenConnections == 25` 且 pool 可正常查询（`SELECT 1`）。<br><br>② `TestNewMySQL_PingFailure`：传入无效 DSN（如 `"user:pass@tcp(127.0.0.1:13306)/nonexistent"`），断言返回 error 且 error 包含 `"pkg/db: ping"`。<br><br>③ `TestNewMySQL_PingFailureLogsError`：用 `zap/observer` 替换 logger 全局实例捕获日志，无效 DSN 调用后断言观测到 ERROR 级别日志，且日志消息不含完整 DSN（验证日志中 `dsn_prefix` 字段不含 `@` 之后部分）。<br><br>④ `TestNewMySQL_DSNNotInSource`：编译期检查——`pkg/db` 源文件不 import `pkg/config`。此测试在 `mysql_test.go` 中 import `pkg/config` 但仅测试文件使用，`go build ./db/` 确认源文件无 config 引用。<br><br>> ① 需要 Docker 环境；本地开发若无 Docker 可通过 `t.Skip()` 跳过。 |
| 2 | 确认 FAIL | `go test -race -run 'TestNewMySQL' ./db/` — 预期 `NewMySQL` 未定义或编译失败。 |
| 3 | **GREEN** | **A. 连接池配置：** `sql.Open("mysql", dsn)` → 设置 `SetMaxOpenConns(25)` / `SetMaxIdleConns(5)` / `SetConnMaxLifetime(5*time.Minute)` / `SetConnMaxIdleTime(1*time.Minute)`。<br><br>**B. Ping 探活：** `context.WithTimeout(context.Background(), 3*time.Second)` → `db.PingContext(ctx)`。失败时先记 ERROR 日志再 `db.Close()`。日志 key 为 `dsn_prefix`，值截取 DSN 中 `@` 之前部分（含 user 不含密码），不打印完整 DSN。`sql.Open` 失败同理记 ERROR 日志。<br><br>**C. 错误包装：** `sql.Open` 失败 → `fmt.Errorf("pkg/db: sql.Open: %w", err)`。ping 失败 → `fmt.Errorf("pkg/db: ping: %w", err)`。<br><br>**D. 不引入 config 依赖：** 源文件仅 import `database/sql` + `context` + `time` + `fmt` + `github.com/go-sql-driver/mysql`（driver `_`） + `github.com/cfac120/ganfanon/pkg/logger`。 |
| 4 | 确认 PASS | `go test -race -run 'TestNewMySQL' ./db/` — 4/4 PASS（testcontainers 测试如无 Docker 已 skip）。 |
| 5 | commit | `feat(pkg/db): NewMySQL 连接池工厂 + ping 探活 + 失败 ERROR 日志` |

**D2+D3+D4：ScanRows + ScanRow + 容错规则**

> D2：`ScanRows(rows, dest)` — 列名→结构体字段映射（`db:` tag），dest 为 `*[]*Struct`。
> D3：无匹配列 tag 跳过不报错；无对应列保持零值。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `scan_test.go`，编写 7 个测试：**<br><br>① `TestScanRows_MapsColumnsByTag`：定义 struct `type User struct { ID int \`db:"id"\`; Name string \`db:"name"\` }`。用 `go-sqlmock` 模拟 `SELECT id, name FROM users` 返回 2 行。`ScanRows(rows, &users)` 后验证 `len(users)==2`，`users[0].ID==1, users[0].Name=="Alice"`。<br><br>② `TestScanRows_ColumnOrderIndependent`：同上 struct，SELECT 列顺序为 `name, id`（与字段声明顺序不同）。验证映射结果仍正确（按 `db:` tag 匹配，非顺序）。<br><br>③ `TestScanRows_ExtraColumnIgnored`：SELECT 含多余列 `id, name, extra_col`，struct 无对应 tag。验证不报错，id/name 正确填充。<br><br>④ `TestScanRows_MissingColumnZeroValue`：SELECT 仅 `id`，struct 含 `id` + `name`。验证 `name` 保持零值 `""`，不报错。 |
| 2 | 确认 FAIL | `go test -race -run 'TestScanRows|TestScanRow' ./db/` — `ScanRows`/`ScanRow` 未定义。 |
| 3 | **GREEN** | **A. `buildColIndex(rows *sql.Rows) (map[string]int, error)`：** 调用 `rows.Columns()` 获取列名列表 → 构建 `map[column_name] → column_index`。在 `ScanRows` 内调用，首次建索引后每行复用。<br><br>**B. `ScanRows(rows *sql.Rows, dest interface{}) error`：**<br>。• dest 必须是 `*[]*Struct`，通过反射验证，不满足则返回错误。<br>• `buildColIndex(rows)` 获取列→位置映射。<br>• 反射遍历 struct 字段，对每个有 `db:` tag 的字段查 `colIndex[tag]`，命中则收集该字段的 scan 指针。<br>• 循环 `rows.Next()`，每行 `rows.Scan(ptrs...)`，`append` 新实例到结果切片。<br>• 无对应 tag 的列静默跳过（`colIndex` 中有但 struct 无 tag → 不 Scan 该列）。<br>• 无对应列的 tag 保持零值（字段指针不在 scan 列表 → `rows.Scan` 不填值）。|
| 4 | 确认 PASS | `go test -race -run 'TestScanRows|TestScanRow' ./db/` — 7/7 PASS。 |
| 5 | commit | `feat(pkg/db): ScanRows（列名映射）+ 容错规则` |

**D4：仅平铺 struct，不嵌套/不关联**

> D4 是**设计约束**，非可测试功能。无需独立 RED/GREEN。在 `scan.go` 文档注释中声明：
> ```
> // ScanRows/ScanRow 仅支持平铺结构体（字段类型为基础类型/sql.Null*），
> // 不支持嵌套 struct 或关联查询。需要复杂映射时调用方自行 Scan。
> ```
> 在 D2 的测试中隐式验证：所有测试 struct 均为平铺字段。本约束在 code review 时通过人工审查确保。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | — | 无独立代码，约束通过 D2 测试的 struct 定义 + `scan.go` 文档注释体现。包含在 D2 commit 中。 |

**D5：Paginate 分页参数标准化**

> 需求：`Paginate(page, pageSize int) (limit, offset int, error)` — 默认 pageSize=20，最大 100，超限返回 error（400）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `paginate_test.go`，编写 5 个测试：**<br><br>① `TestPaginate_Defaults`：`Paginate(0, 0)` → `limit=20, offset=0, err=nil`。<br>② `TestPaginate_Page2`：`Paginate(2, 10)` → `limit=10, offset=10`（offset=(page-1)*pageSize）。<br>③ `TestPaginate_MaxPageSize`：`Paginate(1, 100)` → `limit=100, offset=0, err=nil`。<br>④ `TestPaginate_ExceedsMax`：`Paginate(1, 101)` → err 不为 nil。<br>⑤ `TestPaginate_NegativePage`：`Paginate(-1, 20)` → err 不为 nil。 |
| 2 | 确认 FAIL | `go test -race -run 'TestPaginate' ./db/` — `Paginate` 未定义。 |
| 3 | **GREEN** | `Paginate(page, pageSize int) (limit, offset int, err error)`：<br>• `pageSize <= 0` → `pageSize = 20`<br>• `pageSize > 100` → `return 0, 0, fmt.Errorf("page_size exceeds max 100")`<br>• `page <= 0` → `page = 1`<br>• `offset = (page - 1) * pageSize`；`limit = pageSize` |
| 4 | 确认 PASS | `go test -race -run 'TestPaginate' ./db/` — 5/5 PASS。 |
| 5 | commit | `feat(pkg/db): Paginate 分页参数标准化` |

**D6：InClause IN 子句安全展开**

> 需求：`InClause(prefix string, values []any) (query string, args []any, err error)` — 自动生成 `?` 占位符并拼接 args。空 values 返回 error。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `clause_test.go`，编写 4 个测试：**<br><br>① `TestInClause_SingleValue`：`InClause("WHERE status IN", []any{"active"})` → `query="WHERE status IN (?)", args=["active"], err=nil`。<br>② `TestInClause_MultipleValues`：`InClause("AND id IN", []any{1, 2, 3})` → `query="AND id IN (?,?,?)", args=[1,2,3]`，占位符数量与值数量一致。<br>③ `TestInClause_EmptyValues`：`InClause("WHERE id IN", []any{})` → err 不为 nil。<br>④ `TestInClause_MixedTypes`：`[]any{1, "two", 3.0}` → query 含 3 个 `?`，args 长度 = 3。 |
| 2 | 确认 FAIL | `go test -race -run 'TestInClause' ./db/` — `InClause` 未定义。 |
| 3 | **GREEN** | `InClause(prefix string, values []any) (string, []any, error)`：<br>• `len(values) == 0` → `return "", nil, fmt.Errorf("pkg/db: InClause: values must not be empty")`<br>• `placeholders := strings.Repeat("?,", len(values))` → 去掉末尾逗号<br>• `query = fmt.Sprintf("%s (%s)", prefix, placeholders)`<br>• `args = values` |
| 4 | 确认 PASS | `go test -race -run 'TestInClause' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): InClause IN 子句安全展开` |

**D7：InsertRow 反射生成 INSERT**

> 需求：`InsertRow(ctx context.Context, db *sql.DB, table string, src any) (sql.Result, error)` — 基于 `db:` tag 反射生成 `INSERT INTO table (cols) VALUES (?,...)`，与 D2 共享字段解析逻辑。返回 `sql.Result` 供调用方取 `LastInsertId()`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `insert_test.go`，编写 4 个测试：**<br><br>① `TestInsertRow_GeneratesCorrectSQL`：用 `go-sqlmock` 捕获实际 SQL。传入 `table="users"`, `src=&User{ID:1, Name:"Alice"}`（`db:"id"`, `db:"name"`）。预期 SQL 正则匹配 `INSERT INTO users \(id, ?name\) VALUES \(\?, ?\?\)`（列顺序不强制），参数含 1 和 "Alice"。<br><br>② `TestInsertRow_ReturnsLastInsertID`：mock 返回 `LastInsertId=42`，验证 `result.LastInsertId() == 42`。<br><br>③ `TestInsertRow_SkipsUntaggedFields`：struct 含无 `db:` tag 的字段，验证 SQL 不含该列。<br><br>④ `TestInsertRow_NotPointerPanics`：传入非指针 struct → 返回 error（不 panic）。 |
| 2 | 确认 FAIL | `go test -race -run 'TestInsertRow' ./db/` — `InsertRow` 未定义。 |
| 3 | **GREEN** | `InsertRow(ctx context.Context, db *sql.DB, table string, src any) (sql.Result, error)`：<br>• 反射获取 struct 字段，收集有 `db:` tag 的字段名和值。<br>• `cols := []string{tag_names...}`；`placeholders := strings.Repeat("?,", len(cols))` → 去末尾逗号。<br>• `query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ","), placeholders)`。<br>• `db.ExecContext(ctx, query, values...)` → 返回 `sql.Result`。<br>• 提取内部 `structFields(dest any) []fieldInfo` 函数，ScanRows 和 InsertRow 共用（ScanRows 用 tag→index 映射 + scan 指针；InsertRow 用 tag→列名 + 值）。<br>• 传入非指针/非 struct 时返回 `fmt.Errorf("pkg/db: InsertRow: dest must be a pointer to struct")`。 |
| 4 | 确认 PASS | `go test -race -run 'TestInsertRow' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): InsertRow 反射生成 INSERT（共享 db: tag 解析）` |

**D8：WithTx 事务辅助**

> 需求：`WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error` — 自动 Begin/Commit/Rollback。fn 返回 nil 才 Commit，否则 Rollback 并传播 error。panic 时仍 Rollback 并 re-panic。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `tx_test.go`，编写 4 个测试：**<br><br>① `TestWithTx_CommitsOnSuccess`：用 `go-sqlmock` 验证 `fn` 返回 nil 后 `Commit()` 被调用、`Rollback()` 不被调用。<br><br>② `TestWithTx_RollbacksOnError`：`fn` 返回 error，验证 `Rollback()` 被调用且 `Commit()` 不被调用，fn 的 error 被原样传播（不二次包装）。<br><br>③ `TestWithTx_RollbacksOnPanic`：`fn` 中 panic，验证 `Rollback()` 被调用，panic 被 re-panic（测试用 `defer recover()` 捕获验证）。<br><br>④ `TestWithTx_BeginError`：mock `Begin()` 返回 error，验证 fn 不被调用，error 被包装传播。 |
| 2 | 确认 FAIL | `go test -race -run 'TestWithTx' ./db/` — `WithTx` 未定义。 |
| 3 | **GREEN** | `WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error`：<br>• `tx, err := db.BeginTx(ctx, nil)` → err 不为 nil 则 `return fmt.Errorf("pkg/db: begin tx: %w", err)`。<br>• `defer` 中 `recover()`：`p := recover()` → `p != nil` 时 `tx.Rollback()` → `panic(p)`（re-panic）。<br>• `err = fn(tx)` → `err != nil` 时 `tx.Rollback()` 并 `return err`（不包装，保留调用方错误链）。<br>• `err == nil` → `tx.Commit()`，失败返回 `fmt.Errorf("pkg/db: commit tx: %w", err)`。 |
| 4 | 确认 PASS | `go test -race -run 'TestWithTx' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): WithTx 事务辅助（panic-safe）` |

**D9：UpdateWithVersion 乐观锁更新**

> 需求：`UpdateWithVersion(ctx context.Context, db *sql.DB, query string, version int, args ...any) (bool, error)` — 追加 `AND version = ?` 和 `SET version = version + 1`。`RowsAffected==0` 返回 `(false, nil)`（版本冲突，非错误）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **新建 `version_test.go`，编写 4 个测试：**<br><br>① `TestUpdateWithVersion_Success`：用 `go-sqlmock`，`query="UPDATE products SET name=? WHERE id=?"`, `args=["new_name", 1]`, `version=3`。捕获实际 SQL，验证含 `SET version = version + 1` 和 `AND version = ?`。mock `RowsAffected=1` → 返回 `(true, nil)`。<br><br>② `TestUpdateWithVersion_Conflict`：mock `RowsAffected=0` → 返回 `(false, nil)`（版本冲突不是错误）。<br><br>③ `TestUpdateWithVersion_SQLInjection`：验证 `version` 以参数化形式传递（检查捕获的 args 中 version 作为独立占位符值，非字符串拼接）。<br><br>④ `TestUpdateWithVersion_ExecError`：mock `ExecContext` 返回 DB 错误，验证 `(false, err)`，且错误被包装。 |
| 2 | 确认 FAIL | `go test -race -run 'TestUpdateWithVersion' ./db/` — `UpdateWithVersion` 未定义。 |
| 3 | **GREEN** | `UpdateWithVersion(ctx context.Context, db *sql.DB, query string, version int, args ...any) (bool, error)`：<br>• `versionedQuery := strings.Replace(query, "SET ", "SET version = version + 1, ", 1)` — 在第一个 SET 后追加版本递增。<br>• `versionedQuery += " AND version = ?"`；`allArgs := append(args, version)`。<br>• `result, err := db.ExecContext(ctx, versionedQuery, allArgs...)`。<br>• `err != nil` → `return false, fmt.Errorf("pkg/db: update with version: %w", err)`。<br>• `result.RowsAffected() == 0` → `return false, nil`（版本冲突，非错误）。<br>• `return true, nil`。<br><br>> **限制：** 本实现假设 `SET ` 在 query 中出现一次（单表 UPDATE）。多表 JOIN、子查询等复杂场景由调用方自行拼接 version 条件。 |
| 4 | 确认 PASS | `go test -race -run 'TestUpdateWithVersion' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): UpdateWithVersion 乐观锁更新` |

**D4 约束检查（Review Checklist）**

> D4 无需独立 RED/GREEN。D2 完成后通过以下 checklist 验证：
> - [ ] `scan.go` 文档注释声明平铺 struct 限制
> - [ ] ScanRows/ScanRow 不包含递归 struct 遍历逻辑
> - [ ] 所有测试中的 struct 均为平铺字段（无嵌套）

---

### 3.8 pkg/middleware — HTTP 中间件 ✅ 已完成

> IP + 角色双层令牌桶限流 Gin handler。`sync.Map`（IP 维度，读多写少）+ `RWMutex+map`（角色维度，key 空间小+遍历清理）。Functional Options 配置、过期清理防内存泄漏、审计日志集成。依赖 `pkg/logger`（审计）+ `pkg/apperr`（错误码 + trace_id）。

| 需求 | 状态 | 要点 |
|------|------|------|
| M1-M3 | ✅ | 全部 3 项完成 |

**关键设计决策：**
- **IP 限流器**：`sync.Map` + `LoadOrStore` 原子操作，并发 miss 时仅第一个 limiter 保留
- **角色限流器**：`RWMutex+map` + double-check locking，per user_id 独立计数
- **过期清理**：后台 goroutine 通过 `sync.Once` 惰性启动，默认 5 分钟周期，IP 用 `sync.Map.Range+Delete`，角色用 RLock 收集→Lock 删除+二次验证
- **429 响应**：引用 `apperr.ErrRateLimitExceeded.Code`，含 `trace_id`（OTel span context）+ `Retry-After` 头
- **审计日志**：限流触发时调用 `logger.AuditFailure`，IP/角色分别记录

**文件：** `pkg/middleware/ratelimit.go` (285 行) + `ratelimit_test.go` (560 行) + `ratelimit_internal_test.go` (127 行)。

---
### 3.9 proto/ — Proto 定义 ✅ 已完成

> 集中管理所有 gRPC 服务的 Protobuf 契约，通过 buf 编译生成 Go 代码，确保服务间通信契约一致。

#### 讲解

**Why — 为什么 proto/ 在 pkg/ 阶段的这个位置**

Proto 定义是所有 gRPC 服务实现的"合同"。在进入 Phase 2（业务服务实现）之前完成 proto 定义，有以下好处：

1. **契约先行**：各服务开发者（即便是同一个人）在写 Go 代码之前就已明确接口签名。proto 是"接口文档 + 代码生成"的二合一方案，比单独维护 API 文档更可靠（文档会过时，生成代码不会）。
2. **并行开发基础**：服务 A 调用服务 B 时，A 不需要 B 的实现——只需要 B 的 proto 生成的 Go client stub。proto 先写好，user-svc 和 ca-svc 就可以并行开发（见 ganfanon.md §2.1：user-svc 注册时调 ca-svc）。
3. **buf lint 保证质量**：命名不规范、字段类型不当、breaking change 等问题在 proto 阶段被发现，比在 Go 代码中靠运行时错误发现成本低得多。
4. **CI 契约测试**：`buf breaking` 在 CI 中检测不兼容变更（如删除字段、修改类型），PR 阶段直接阻断，防止生产事故。

**在构建顺序中的位置**：proto/ 无 Go 代码依赖（仅依赖 proto 语法），理论上可与 pkg/ 所有模块并行。之所以放在 pkg/ 阶段末尾、业务服务之前，是因为它是 pkg→业务的分界线——写完 proto，下一阶段就直接进入 `user-svc/main.go` 了。

**What — 产出什么**

| 产出 | 说明 |
|------|------|
| `proto/buf.yaml` | Buf lint + breaking change 检测配置（已完成） |
| `proto/buf.gen.yaml` | Go 代码生成配置（已完成） |
| `proto/common/v1/common.proto` | 共享消息：Pagination / Money / Address |
| `proto/user/v1/user.proto` | user-svc gRPC 服务定义（4 个 RPC） |
| `proto/product/v1/product.proto` | product-svc gRPC 服务定义（4 个 RPC） |
| `proto/order/v1/order.proto` | order-svc gRPC 服务定义（1 个 RPC） |
| `proto/payment/v1/payment.proto` | payment-svc gRPC 服务定义（5 个 RPC） |
| `proto/ca/v1/ca.proto` | ca-svc gRPC 服务定义（3 个 RPC） |
| `proto/coupon/v1/coupon.proto` | coupon-svc gRPC 服务定义（4 个 RPC） |
| `proto/contract/v1/contract.proto` | contract-svc gRPC 服务定义（3 个 RPC） |
| `proto/sourcing/v1/sourcing.proto` | sourcing-svc gRPC 服务定义（1 个 RPC） |
| `proto/review/v1/review.proto` | review-svc（0 RPC，仅共享消息类型供 Kafka 使用） |
| `proto/notify/v1/notify.proto` | notify-svc（0 RPC，仅占位；notify-svc 是 gRPC client 端调 user-svc） |
| `Makefile` | `make proto` 目标 |
| `proto/gen/go/` | 生成的 Go 代码（.gitignore 排除），CI 中自动生成 |

**依赖关系**：common.proto 被部分服务 proto import，但 import 后各自独立生成。无循环依赖。

**How — 设计原理**

**1. 服务 gRPC 接口的识别方法**

每个服务的 gRPC 接口定义来源于三项文档：
- ganfanon.md §四 订单状态机：标注了状态转换的通信类型 `[同步 gRPC]`
- ganfanon.md §二 (2.2)：服务职责表中的"内部通信"列
- ganfanon.md §十一 (11.4)：gRPC 调用弹性策略汇总表

遍历以上来源，汇总出 10 个服务中 **8 个有 gRPC 服务端方法**（review-svc 和 notify-svc 无服务端 RPC），共 **23 个 RPC 方法**。review-svc 仅通过 Kafka 通信，但保留 proto 目录存放将来可能的 `GetReviewStats` 等接口。notify-svc 是 gRPC client（调 user-svc），不需要定义自己的 service。

**2. 共享消息设计（common.proto）**

跨服务复用三种通用消息类型：

- **`Pagination`**：分页请求/响应标准字段（GC23 要求分页默认 page_size=20，最大 100）。包含 `page`（1-based）、`page_size`、`total`（响应专用，请求消息中不出现）。REST 和 gRPC 使用同一分页规范——REST 通过 query params 传入，gRPC 在 request message 中嵌入 `Pagination`。

- **`Money`**：金额的精确表示。`amount` 字段使用 `string` 类型（而非 `double`/`float`）存储高精度十进制金额（如 `"199.99"`），配合 Go 侧 `shopspring/decimal` 库避免浮点误差。`currency` 字段使用 ISO 4217 三位码（`"USD"`/`"EUR"`/`"CNY"`）。**选择 string 而非 int64 "分"的理由：** 不同币种的小数位数不同（日元无小数、科威特第纳尔 3 位），string + decimal 在 proto 层统一处理，避免各服务各自除 100。

- **`Address`**：国际地址的通用表示。字段：`country`（ISO 3166-1 alpha-2）、`region`（州/省）、`city`、`street`、`postal_code`、`recipient_name`、`phone`。用于合同渲染和物流信息，所有字段 optional（不存"空字段 = 有效数据"的假设）。

**3. 枚举设计规范**

- 枚举值使用 `UPPER_SNAKE_CASE` 前缀：`ORDER_STATUS_DRAFT`、`PAYMENT_TYPE_DEPOSIT`。第一个值固定为 `*_UNSPECIFIED = 0`（proto3 要求零值，避免"未设置"与"第一个有效值"混淆）。
- **不在 proto 中定义完整订单状态机**（12 状态枚举）：order-svc 内部状态机逻辑远比 proto 中展示的复杂（含转换条件、权限检查、AND 门编排）。proto 中仅定义 gRPC `GetOrderStats` 返回的**聚合统计状态维度**（PENDING / CONFIRMED / IN_PRODUCTION / SHIPPED / COMPLETED / CANCELLED），不暴露内部细分状态。Restricted visibility 是微服务边界的体现——外部服务只需要知道订单处于哪个外部可见阶段。
- 支付/退款相关的枚举（`PaymentType`、`PaymentMethod`、`TransactionStatus`）定义在 `payment/v1/payment.proto`，原则：枚举值和字段注释完整，使 proto 文件自身也是文档。

**4. 服务间数据传递原则**

Proto 消息设计须遵守 ganfanon.md 的跨服务约束：

- **contract-svc 不反向查询**（ganfanon.md §五 5.2）：`RenderContractRequest` 携带渲染所需的**全部数据**（客户名、销售名、产品明细、金额、地址），contract-svc 仅做模板渲染，不回查任何服务。Request 消息体积约几十字段——远远小于单次 gRPC round-trip 的延迟代价。
- **notify-svc 不反向查询**（GC18）：Kafka 事件携带 `target_user_ids`，但 proto 定义的消息也需体现这一约束——通知事件的 message 中显式包含 `repeated string target_user_ids` 字段。
- **order-svc 作为编排中心调 4 个下游**（§11.4）：每个被调服务的 proto 独立定义，order-svc 在生产代码中 import 4 个不同的 gRPC client package，各自独立 `*grpc.ClientConn`。

**5. 版本化策略**

- 目录版本化：`user/v1/`、`user/v2/`（GC5 要求）。当一个 RPC 需要不兼容变更时（如修改响应字段类型），新建 `v2/` 目录，保留 `v1/` 至少 30 天并标注 `[deprecated = true]`。
- proto package 格式：`ceramic_trade.user.v1`。与 Go module path 一致：`proto/gen/go/user/v1` → import `"github.com/cfac120/ganfanon/proto/gen/go/user/v1;user"`。
- 兼容性由 `buf breaking` 自动检测（FILE 粒度），CI 中阻断不兼容变更合并。

**6. review-svc 与 notify-svc 的特殊处理**

- **review-svc**：纯 Kafka 通信（消费 `order.completed`，发布通知事件），无 gRPC 入站。proto 目录暂存占位，日后可加 `GetReviewStats` 等。不创建 `service ReviewService {}`，但消息类型（如 `Review`、`Question`）定义在 proto 中供 Kafka 序列化——Kafka 消息的 JSON payload 的 schema 可由 proto 生成，保持 schema 一致性。
- **notify-svc**：作为 gRPC client 调 user-svc（查询 sales_id），自身不暴露 gRPC 服务。proto 目录同上占位。notify-svc 的 gRPC client 初始化时 import `user/v1/user.proto` 生成的 client stub，而非自己定义 service。

**7. Kafka 事件消息与 proto 的关系**

本项目中 Kafka 事件 payload 为 **JSON**（非 protobuf binary），原因：
- Outbox 表 `payload` 字段为 JSON TEXT（人类可读，方便运维排查和死信分析）
- JSON 序列化/反序列化不依赖 proto 编译步骤，降低运维复杂度
- notify-svc 的 MongoDB 文档模型天然偏好 JSON

但 proto 定义的消息类型仍可作为 JSON schema 的参考——Kafka JSON 字段名遵循 proto 的 `snake_case` 命名（`user_id` 而非 `userId`）。Go 代码中 `json:"user_id"` tag 与 proto 生成的 `protobuf:"bytes,1,opt,name=user_id"` 保持一致。

---

#### 实施步骤

**P1：共享消息 `common/v1/common.proto`**

> 需求 P3：定义跨服务共享的通用消息类型，减少各服务重复定义。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | 新建 | **创建 `proto/common/v1/common.proto`**。syntax `proto3`，package `ceramic_trade.common.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/common/v1;common`。<br><br>**定义消息：**<br>• `Pagination`：`int32 page = 1`（1-based，默认 1）；`int32 page_size = 2`（默认 20，最大 100。**超出限制由服务端返回 gRPC InvalidArgument 错误（对应 HTTP 400），非静默截断**——proto 层无运行时校验能力，此约束在各服务 Go 代码中实现）。`int32 total = 3`（仅在 List 响应中填充，请求消息中为 0）。**注意：不设 `offset` 字段**——GC23 仅要求 LIMIT OFFSET 在 SQL 层使用，对外 API 统一 page/page_size 语义（更友好，避免客户端自己计算 offset）。<br><br>• `Money`：`string amount = 1`（十进制金额字符串，如 `"199.99"`）；`string currency = 2`（ISO 4217，如 `"USD"`）。**选择理由见 How §2。** 各服务中需要金额的 RPC（payment-svc PayRequest.amount / RefundRequest.amount / GetPaymentStatsResponse.total_amount、coupon-svc ValidateCouponRequest.order_amount / RedeemCouponRequest.amount、contract-svc RenderContractRequest.total_amount 等）**统一 import 并使用 `common.v1.Money`**——gRPC 嵌套消息无额外 wire 开销，但类型安全和文档一致性显著提升；各服务内部 Go 代码使用 `shopspring/decimal`，proto 序列化/反序列化时做 string ↔ decimal 转换。<br><br>• `Address`：`string country = 1`（ISO 3166-1 alpha-2，如 `"US"`）；`string region = 2`；`string city = 3`；`string street = 4`；`string postal_code = 5`；`string recipient_name = 6`；`string phone = 7`。全部 optional——不同场景（合同地址 vs 物流地址）使用不同子集。proto3 中所有标量字段默认值为空字符串，语义上等价于"未填写"。<br><br>• `TimeRange`：`google.protobuf.Timestamp start_time = 1; google.protobuf.Timestamp end_time = 2;`。**Dashboard 统计接口统一使用**——各服务 `Get*StatsRequest` 均包含可选的 `common.v1.TimeRange time_range` 字段。空 `start_time` 表示从最早记录开始，空 `end_time` 表示到当前时刻；两者均空 = 全量统计（向后兼容默认行为）。**选择理由：** 所有 Stats Request 当前均为空 `{}`，Dashboard 只能展示全量历史数据——实际运营需要按时间范围（本月/本季度/自定义区间）筛选。proto 阶段统一加上可选参数，成本最低；不传 = 全量，现有行为不变。<br><br>**不定义的内容：**<br>• 不定义 `Timestamp` 包装消息——直接使用 `google.protobuf.Timestamp`（Well-Known Type），buf 自动处理。<br>• 不定义 `Error` 消息——gRPC 错误通过 `grpc/status` 标准机制传递（`status.Errorf(codes.InvalidArgument, "...")`），不在 proto 层面定义自定义错误。<br>• 不定义 `SortOrder` / `SortField`——各服务的列表查询需要不同排序字段，在各自 request 中定义枚举更精确。<br><br>**proto 金额（decimal string）与 REST 金额（int64 分）的转换边界：** proto 层 Money.amount 使用十进制字符串（服务间 gRPC 内部格式，保持精度），REST API 对外使用 int64 分（符合 FW23，前端 ÷100 加货币符号显示）。转换由 **gateway 或各服务的 REST handler 层**负责——gateway 从 gRPC 响应中读取 decimal string，转为 int64 分后写入 REST JSON 响应体。各服务内部的 Go 业务逻辑统一使用 `shopspring/decimal` 操作，proto ↔ decimal 在 gRPC stub 序列化层转换。 |
| 2 | 生成验证 | `cd proto && buf lint common/v1/` 通过。`buf generate` 验证生成代码无编译错误（不实际 run，仅验证 buf 配置正确）。 |
| 3 | commit | `feat(proto): 共享消息 common.proto（Pagination / Money / Address / TimeRange）` |

**P2：ca-svc Proto（纯 gRPC，无 REST，最简服务先行）**

> 需求 CA2-CA4：ca-svc 是 10 个服务中最简单的——3 个 RPC，无外部依赖，不参与 Kafka。适合作为第一个服务 proto，建立编写模式。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | 新建 | **创建 `proto/ca/v1/ca.proto`**。syntax `proto3`，package `ceramic_trade.ca.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/ca/v1;ca`。<br><br>**枚举：**<br>• `CertificateStatus`：`CERTIFICATE_STATUS_UNSPECIFIED = 0; CERTIFICATE_STATUS_ACTIVE = 1; CERTIFICATE_STATUS_REVOKED = 2;`<br><br>**消息：**<br>• `IssueCertificateRequest`：`string user_id = 1; string email = 2; string public_key_pem = 3;`（PEM 格式的 RSA 公钥，来自浏览器端 `window.crypto.subtle.generateKey()`）<br>• `IssueCertificateResponse`：`string cert_id = 1; string certificate_pem = 2; CertificateStatus status = 3;`（签发的 X.509 证书 PEM；`status` 返回当前证书状态——调用方可直接获知证书是否已激活，无需再次查询）<br>• `VerifySignatureRequest`：`string cert_id = 1; bytes document_hash = 2; bytes signature = 3;`（hash 和 signature 均为二进制数据，proto `bytes` 类型无 Base64 开销）<br>• `VerifySignatureResponse`：`bool valid = 1; string reason = 2;`（`reason` 仅在 `valid=false` 时有意义，如 `"certificate revoked"` 或 `"certificate not found"`。使用 string 而非 enum 是为了避免新增失败原因时产生 breaking change——新原因作为新字符串值向下兼容）<br>• `RevokeCertificateRequest`：`string cert_id = 1;`<br>• `RevokeCertificateResponse`：`bool success = 1; CertificateStatus status = 2;`<br><br>**RPC：**<br>• `IssueCertificate(IssueCertificateRequest) returns (IssueCertificateResponse);` — 签发证书（非幂等，不重试）<br>• `VerifySignature(VerifySignatureRequest) returns (VerifySignatureResponse);` — 验签（只读，可重试 2 次）<br>• `RevokeCertificate(RevokeCertificateRequest) returns (RevokeCertificateResponse);` — 吊销证书（非幂等，不重试）<br><br>**不定义的内容：**<br>• 不定义 `GetCertificate` / `ListCertificates`——管理后台的证书查询走 user-svc REST 代理，ca-svc 自身不暴露查询接口（ganfanon.md §5.3）。<br>• 不定义 `CRLStatus` 端点——CRL 检查内嵌在 `VerifySignature` 中，调用方不需要单独查询 CRL。 |
| 2 | 验证 | `buf lint ca/v1/` → PASS（lint 规则仅对合法 proto 生效）。`buf generate` 生成 Go 代码到 `gen/go/ca/v1/`。**验证点：** 确认生成的 `.pb.go` 文件中 package 为 `ca`，import path 正确。 |
| 3 | commit | `feat(proto): ca-svc gRPC 接口（IssueCertificate / VerifySignature / RevokeCertificate）` |

**P3：payment-svc Proto（纯 gRPC，第二个纯 RPC 服务）**

> 需求 PAY2-PAY12：payment-svc 5 个 RPC——Pay、Refund、QueryPayment、QueryRefund、GetPaymentStats。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/payment/v1/payment.proto`**。syntax `proto3`，package `ceramic_trade.payment.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/payment/v1;payment`。import `common/v1/common.proto`。<br><br>**枚举：**<br>• `PaymentType`：`PAYMENT_TYPE_UNSPECIFIED = 0; PAYMENT_TYPE_DEPOSIT = 1; PAYMENT_TYPE_BALANCE = 2;`（定金 / 尾款）<br>• `PaymentMethod`：`PAYMENT_METHOD_UNSPECIFIED = 0; PAYMENT_METHOD_PAYPAL = 1; PAYMENT_METHOD_ALIPAY = 2; PAYMENT_METHOD_T_T = 3;`（电汇 T/T 为外贸常用支付方式）<br>• `TransactionStatus`：`TRANSACTION_STATUS_UNSPECIFIED = 0; TRANSACTION_STATUS_SUCCESS = 1; TRANSACTION_STATUS_FAILED = 2; TRANSACTION_STATUS_REFUNDED = 3;`<br><br>**消息：**<br>• `PayRequest`：`string idempotency_key = 1; string order_id = 2; common.v1.Money amount = 3; PaymentType payment_type = 4; PaymentMethod payment_method = 5;`<br>• `PayResponse`：`string transaction_id = 1; TransactionStatus status = 2; string message = 3;`（`message` 含模拟支付的结果描述，如 `"Payment simulated successfully" 或 "Simulated payment declined"`）<br>• `RefundRequest`：`string idempotency_key = 1; string original_transaction_id = 2; string order_id = 3; common.v1.Money amount = 4;`<br>• `RefundResponse`：`string refund_transaction_id = 1; TransactionStatus status = 2;`<br>• `QueryPaymentRequest`：`string idempotency_key = 1;`（幂等键查询——超时后 order-svc 调用此接口确认支付是否实际成功）<br>• `QueryPaymentResponse`：`string transaction_id = 1; TransactionStatus status = 2;`<br>• `QueryRefundRequest` / `QueryRefundResponse`：同 QueryPayment 模式<br>• `GetPaymentStatsRequest`：`common.v1.TimeRange time_range = 1;`（可选——空 = 全量统计。Dashboard Gateway 按需传入本月/本季度时间范围）<br>• `GetPaymentStatsResponse`：`int64 total_transactions = 1; common.v1.Money total_amount = 2; int64 success_count = 3; int64 failed_count = 4; int64 refunded_count = 5; common.v1.Money refunded_amount = 6;`（**语义说明：** `total_transactions` / `total_amount` / `success_count` / `failed_count` 仅统计 `Pay()` 调用，不含 Refund 交易；`total_amount` 为成功支付的 Gross 金额（非 Net）；`refunded_count` / `refunded_amount` 为独立的退款维度，从 `Refund()` 调用独立统计。**`TransactionStatus.REFUNDED` 不在 Stats 统计中**——退款是一笔独立交易，不是原支付记录的状态变更，success_count 已包含该笔支付的原始成功计数，不被退款扣减）<br><br>**RPC：**<br>• `Pay(PayRequest) returns (PayResponse);` — 支付（非幂等写，不重试，超时 5s）<br>• `Refund(RefundRequest) returns (RefundResponse);` — 退款（非幂等写，不重试）<br>• `QueryPayment(QueryPaymentRequest) returns (QueryPaymentResponse);` — 查询支付（只读，可重试 2 次）<br>• `QueryRefund(QueryRefundRequest) returns (QueryRefundResponse);` — 查询退款（只读，可重试 2 次）<br>• `GetPaymentStats(GetPaymentStatsRequest) returns (GetPaymentStatsResponse);` — Dashboard（只读，Gateway 聚合调用） |
| 2 | 验证 | `buf lint payment/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): payment-svc gRPC 接口（Pay / Refund / QueryPayment / QueryRefund / GetPaymentStats）` |

**P4：user-svc Proto**

> 需求 U10、U14：user-svc gRPC 供 notify-svc 查询用户（含 sales_id，建立客户-销售路由映射）、Gateway Dashboard 聚合统计。notify-svc 仅需 `GetUser(customer_user_id)` 获取 `sales_id`，无需独立的销售列表接口。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/user/v1/user.proto`**。syntax `proto3`，package `ceramic_trade.user.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/user/v1;user`。import `common/v1/common.proto`。<br><br>**消息：**<br>• `User`：`string user_id = 1; string email = 2; string name = 3; string role = 4; string country = 5; string region = 6; string status = 7; string cert_id = 8; string sales_id = 9;`（`cert_id` 仅对 customer 角色非空；`sales_id` 仅对 customer 角色非空——客户绑定的销售 user_id，notify-svc WebSocket 连接时通过 `GetUser` 查询后缓存到连接上下文用于消息路由。**设计选择——不在 proto 中定义完整 User 的所有字段：** gRPC `GetUser` 的 `User` 消息仅包含其他服务需要的字段。完整用户信息（含密码哈希、refresh token 等敏感字段）通过 REST 返回给客户端，不在 gRPC 层暴露——gRPC 是服务间内部通信，遵循最小权限原则）<br>• `GetUserRequest`：`string user_id = 1;`<br>• `GetUserResponse`：`User user = 1;`<br>• `GetUserStatsRequest`：`common.v1.TimeRange time_range = 1;`（可选——按用户注册时间筛选，空 = 全量）<br>• `GetUserStatsResponse`：`int64 total_users = 1; map<string, int64> role_distribution = 2; int64 active_customers = 3; int64 total_suppliers = 4; map<string, int64> region_distribution = 5;`（`region_distribution` key 为 product-svc PR13 固定 8 区域的展示名，如 `"North America"` / `"Europe"` / `"East Asia"` 等，value 为该区域的 customer 数量——外贸 Dashboard 需要按区域查看客户分布）<br><br>**RPC：**<br>• `GetUser(GetUserRequest) returns (GetUserResponse);` — 按 ID 查用户（含 sales_id，notify-svc WebSocket 连接时调用，缓存到连接上下文）<br>• `GetUserStats(GetUserStatsRequest) returns (GetUserStatsResponse);` — Dashboard<br><br>**不定义的内容：**<br>• 不定义 `ListUsers`——当前无跨服务消费者（管理后台用户列表走 user-svc 自身 REST API）。<br>• 不定义 `GetSalesList`——notify-svc 仅需根据 customer user_id 查 `GetUser` 获取 `sales_id`，不需要销售列表接口。销售自动分配引擎（U8）在 user-svc 内部实现，也不对外暴露 gRPC。 |
| 2 | 验证 | `buf lint user/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): user-svc gRPC 接口（GetUser / GetUserStats）` |

**P5：product-svc Proto**

> 需求 PR9：product-svc gRPC 供 order-svc 查产品/价格、Gateway Dashboard 聚合。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/product/v1/product.proto`**。syntax `proto3`，package `ceramic_trade.product.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/product/v1;product`。import `common/v1/common.proto`。<br><br>**消息：**<br>• `Product`：`string product_id = 1; string name = 2; string description = 3; string category_id = 4; string status = 5;`（`status` 为 `"draft"`/`"active"`/`"discontinued"`。**设计选择——string 而非 enum：** 产品状态由 product-svc 内部管理，对其他服务透明——下游只关心"能不能下单"，通过 `GetProductPrice` 返回空来间接表达。Go 代码中应定义 `const` 常量集中管理字符串值，避免魔法字符串散落各处）<br>• `GetProductRequest`：`string product_id = 1;`<br>• `GetProductResponse`：`Product product = 1;`<br>• `ListProductsRequest`：`string category_id = 1; string keyword = 2;` + `Pagination pagination = 3;`<br>• `ListProductsResponse`：`repeated Product products = 1; Pagination pagination = 2;`<br>• `GetProductPriceRequest`：`string product_id = 1; string region = 2;`（region 为 product-svc PR13 固定 9 区域之一，order-svc 在 AND 门编排前调此 RPC 验证实时价格）<br>• `GetProductPriceResponse`：`common.v1.Money price = 1;`（空 amount 表示产品在该区域不可售）<br>• `GetProductStatsRequest`：`common.v1.TimeRange time_range = 1;`（可选——按产品创建时间筛选，空 = 全量）<br>• `GetProductStatsResponse`：`int64 total_products = 1; int64 active_products = 2; int64 discontinued_products = 3; map<string, int64> category_distribution = 4;`<br><br>**RPC：**<br>• `GetProduct(GetProductRequest) returns (GetProductResponse);`<br>• `ListProducts(ListProductsRequest) returns (ListProductsResponse);`<br>• `GetProductPrice(GetProductPriceRequest) returns (GetProductPriceResponse);` — order-svc 下单前验证实时价格<br>• `GetProductStats(GetProductStatsRequest) returns (GetProductStatsResponse);` — Dashboard |
| 2 | 验证 | `buf lint product/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): product-svc gRPC 接口（GetProduct / ListProducts / GetProductPrice / GetProductStats）` |

**P6：coupon-svc Proto**

> 需求 CO4-CO9：coupon-svc gRPC 供 order-svc 在 AND 门中核验/核销优惠券。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/coupon/v1/coupon.proto`**。syntax `proto3`，package `ceramic_trade.coupon.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/coupon/v1;coupon`。import `common/v1/common.proto`。<br><br>**枚举：**<br>• `CouponStatus`：`COUPON_STATUS_UNSPECIFIED = 0; COUPON_STATUS_VALID = 1; COUPON_STATUS_EXPIRED = 2; COUPON_STATUS_USED = 3;`（实例级状态——发放时额度已从模板池扣过，实例不存在"额度耗尽"概念；模板额度耗尽由模板表 `remaining_quantity` 字段表达）<br>• `RedeemResult`：`REDEEM_RESULT_UNSPECIFIED = 0; REDEEM_RESULT_SUCCESS = 1; REDEEM_RESULT_ALREADY_USED = 2; REDEEM_RESULT_EXPIRED = 3; REDEEM_RESULT_MINIMUM_NOT_MET = 4; REDEEM_RESULT_REGION_MISMATCH = 5; REDEEM_RESULT_NOT_FOUND = 6;`（确保所有业务失败均通过 enum 表达，避免回退到 gRPC NotFound）（gRPC 状态码返回 OK 但 `result` 字段区分业务失败——核销失败不是系统错误，是业务规则拒绝。选择 enum 而非 gRPC error 的理由：caller 需要根据失败原因采取不同策略——expired 可以提示用户，minimum_not_met 可以建议加购）<br><br>**消息：**<br>• `ValidateCouponRequest`：`string coupon_code = 1; common.v1.Money order_amount = 2; string region = 3;`（order_amount 在 AND 门编排前已计算，coupon-svc 不需要回查订单）<br>• `ValidateCouponResponse`：`bool valid = 1; common.v1.Money discount_amount = 2; CouponStatus status = 3; string message = 4;`（`message` 为人可读的核验结果说明——valid=true 时提示折扣金额，valid=false 时说明不通过原因，如 `"优惠券已过期"` / `"未满最低消费 ¥500.00"` / `"该优惠券不适用于当前区域"` / `"优惠券不存在"`；字段值由 coupon-svc 服务端填充，caller 直接展示即可，无需根据 status 自行拼接文案）<br>• `RedeemCouponRequest`：`string coupon_code = 1; string order_id = 2; string user_id = 3; common.v1.Money order_amount = 4;`（与 ValidateCouponRequest.order_amount 语义一致——订单金额，供百分比券计算实际抵扣额）<br>• `RedeemCouponResponse`：`RedeemResult result = 1; string redeem_id = 2;`<br>• `RollbackCouponRequest`：`string coupon_code = 1; string order_id = 2;`（order-svc Saga 补偿中调用）<br>• `RollbackCouponResponse`：`bool success = 1;`<br>• `QueryCouponOperationRequest`：`string order_id = 1;`（超时后幂等查询——区分"超时但已核销"与"超时且未核销"）<br>• `QueryCouponOperationResponse`：`RedeemResult result = 1; string redeem_id = 2;`<br><br>**RPC：**<br>• `ValidateCoupon(ValidateCouponRequest) returns (ValidateCouponResponse);` — 核验（只读，可重试 2 次）<br>• `RedeemCoupon(RedeemCouponRequest) returns (RedeemCouponResponse);` — 核销（非幂等写，不重试，超时 3s）<br>• `RollbackCoupon(RollbackCouponRequest) returns (RollbackCouponResponse);` — 回滚（非幂等写，不重试）<br>• `QueryCouponOperation(QueryCouponOperationRequest) returns (QueryCouponOperationResponse);` — 查询（只读，可重试） |
| 2 | 验证 | `buf lint coupon/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): coupon-svc gRPC 接口（ValidateCoupon / RedeemCoupon / RollbackCoupon / QueryCouponOperation）` |

**P7：contract-svc Proto**

> 需求 CT2-CT6：contract-svc 3 个 RPC——RenderContract、CoordinateSignature、VoidContract。contract-svc 同时是 ca-svc 的 gRPC client（调 VerifySignature）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/contract/v1/contract.proto`**。syntax `proto3`，package `ceramic_trade.contract.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/contract/v1;contract`。import `common/v1/common.proto`。<br><br>**枚举：**<br>• `ContractStatus`：`CONTRACT_STATUS_UNSPECIFIED = 0; CONTRACT_STATUS_DRAFT = 1; CONTRACT_STATUS_GENERATED = 2; CONTRACT_STATUS_SIGNED = 3; CONTRACT_STATUS_VOIDED = 4;`<br><br>**消息：**<br>• `ContractParty`：`string name = 1; string address = 2;`（合同甲方/乙方信息）。内联定义而非 import Address——合同场景使用的字段子集与物流地址不同（合同只需 name + address 字符串）。<br>• `ContractProductLine`：`string product_name = 1; string specification = 2; common.v1.Money unit_price = 3; int32 quantity = 4; common.v1.Money subtotal = 5;`<br>• `RenderContractRequest`：`string order_id = 1;` + 合同全部数据字段（不反向查询——见 How §4）：<br>&nbsp;&nbsp;`ContractParty buyer = 2; ContractParty seller = 3;`<br>&nbsp;&nbsp;`repeated ContractProductLine items = 4;`<br>&nbsp;&nbsp;`common.v1.Money total_amount = 5;`<br>&nbsp;&nbsp;`string payment_terms = 6; string delivery_terms = 7;`<br>&nbsp;&nbsp;`string contract_date = 8;`（ISO 8601 日期字符串 `"2026-07-06"`，contract-svc 不做时区转换）<br>• `RenderContractResponse`：`string contract_id = 1; string html_content = 2;`（渲染后的完整 HTML，浏览器端直接展示并通过 jsPDF/window.print() 转 PDF）<br>• `CoordinateSignatureRequest`：`string order_id = 1; string cert_id = 2; bytes document_hash = 3; bytes signature = 4; string signer_ip = 5;`（cert_id 由浏览器端从 localStorage 读取，document_hash + signature 由 Web Crypto API 生成）<br>• `CoordinateSignatureResponse`：`bool verified = 1; string signature_id = 2; string timestamp = 3;`<br>• `VoidContractRequest`：`string order_id = 1;`<br>• `VoidContractResponse`：`bool success = 1;`<br><br>**RPC：**<br>• `RenderContract(RenderContractRequest) returns (RenderContractResponse);` — 无状态 HTML 渲染（只读）<br>• `CoordinateSignature(CoordinateSignatureRequest) returns (CoordinateSignatureResponse);` — 签章协调（调 ca-svc VerifySignature，**服务端幂等——按 order_id 去重，同一订单重复签章返回已有签名数据（CT8）。但调用方策略为永不重试（§一 弹性策略表），超时后通过查询确认结果**）<br>• `VoidContract(VoidContractRequest) returns (VoidContractResponse);` — 作废合同（非幂等写，不重试） |
| 2 | 验证 | `buf lint contract/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): contract-svc gRPC 接口（RenderContract / CoordinateSignature / VoidContract）` |

**P8：order-svc Proto**

> 需求 OR10：order-svc gRPC 仅暴露 1 个 RPC——GetOrderStats（Dashboard 聚合）。order-svc 的核心是编排角色，其 gRPC 入站需求少——大部分通信是**出站**（调 payment/contract/coupon/product）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/order/v1/order.proto`**。syntax `proto3`，package `ceramic_trade.order.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/order/v1;order`。<br><br>**枚举：**<br>• `OrderExternalStatus`：Dashboard 聚合用外部可见状态（非完整 12 状态）：`ORDER_EXTERNAL_STATUS_UNSPECIFIED = 0; ORDER_EXTERNAL_STATUS_PENDING = 1; ORDER_EXTERNAL_STATUS_CONFIRMED = 2; ORDER_EXTERNAL_STATUS_IN_PRODUCTION = 3; ORDER_EXTERNAL_STATUS_SHIPPED = 4; ORDER_EXTERNAL_STATUS_COMPLETED = 5; ORDER_EXTERNAL_STATUS_CANCELLED = 6;`。见 How §3 设计理由——不暴露内部细分状态（SOURCING/SOURCING_REVIEW 等）给其他服务。**内部 12 状态 → 外部 6 状态映射见 §4.9 OR10。**<br><br>**聚合维度消息：**<br>• `RegionStats`：`string region = 1; int64 order_count = 2; common.v1.Money total_amount = 3;`（按 orders.region 字段 GROUP BY，数据全在本地库）<br>• `SalesStats`：`string sales_id = 1; string sales_name = 2; int64 order_count = 3; common.v1.Money total_amount = 4;`（sales_name 为 Kafka U12 同步的本地冗余字段，无需跨服务查询）<br>• `SupplierStats`：`string supplier_id = 1; string supplier_name = 2; int64 order_count = 3; common.v1.Money total_amount = 4;`<br>• `CategoryStats`：`string category = 1; int64 quantity_sold = 2; common.v1.Money total_amount = 3;`（品类取自 order_items.category 快照——下单时落库，不调 product-svc。统计逻辑 JOIN order_items 按 category GROUP BY）<br><br>**消息：**<br>• `GetOrderStatsRequest`：`common.v1.TimeRange time_range = 1;`（可选——按订单创建时间筛选，空 = 全量）<br>• `GetOrderStatsResponse`：`int64 total_orders = 1; map<string, int64> status_distribution = 2;`（map key 小写：`"pending"` / `"confirmed"` / `"in_production"` / `"shipped"` / `"completed"` / `"cancelled"`。Gateway Dashboard 按此 key 解析渲染；之前冗余的 `pending_orders`/`active_production`/`shipped_count` 已去掉，从 map 直接取值即可）`common.v1.Money total_revenue = 3; repeated RegionStats by_region = 4; repeated SalesStats by_sales = 5; repeated SupplierStats by_supplier = 6; repeated CategoryStats by_category = 7;`<br><br>**RPC：**<br>• `GetOrderStats(GetOrderStatsRequest) returns (GetOrderStatsResponse);` — Dashboard<br><br>**不定义的内容：**<br>• 不定义 order-svc 的 gRPC client stub import——order-svc 的 proto 仅定义其**服务端**接口。它作为 client 调 payment/contract/coupon/product 的 stub 在编写 order-svc Go 代码时分别 import 对应 package。 |
| 2 | 验证 | `buf lint order/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): order-svc gRPC 接口（GetOrderStats）` |

**P9：sourcing-svc Proto**

> 需求 S20：sourcing-svc gRPC 1 个 RPC——GetSourcingStats（Dashboard）。sourcing-svc 的入站通信主要走 Kafka（消费 order.confirmed/order.cancelled/user.supplier_tag.changed），REST 供管理后台操作报价/审批。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **创建 `proto/sourcing/v1/sourcing.proto`**。syntax `proto3`，package `ceramic_trade.sourcing.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1;sourcing`。<br><br>**消息：**<br>• `GetSourcingStatsRequest`：`common.v1.TimeRange time_range = 1;`（可选——按竞价创建时间筛选，空 = 全量）<br>• `GetSourcingStatsResponse`：<br>&nbsp;&nbsp;状态概览——`int64 active_auctions = 1; int64 pending_review = 2; int64 completed_auctions = 3;`<br>&nbsp;&nbsp;参与度——`int64 active_bids = 4; double avg_bid_rate = 5;`（活跃竞价投标率均值 = 投标数/匹配供应商数）<br>&nbsp;&nbsp;完成质量——`int64 auctions_with_selection = 6; double selection_rate = 7;`（成功率 = auctions_with_selection/completed_auctions）<br>&nbsp;&nbsp;供应商分布——`repeated SupplierDistribution supplier_distribution = 8;`<br>• `SupplierDistribution`：`string dimension = 1; string value = 2; int64 count = 3;`（dimension: region/capability）<br><br>**RPC：**<br>• `GetSourcingStats(GetSourcingStatsRequest) returns (GetSourcingStatsResponse);` — Dashboard |
| 2 | 验证 | `buf lint sourcing/v1/ && buf generate`。 |
| 3 | commit | `feat(proto): sourcing-svc gRPC 接口（GetSourcingStats）` |

**P10：review-svc 与 notify-svc 占位**

> review-svc 纯 Kafka 通信无 gRPC 入站；notify-svc 为 gRPC client 无 gRPC 服务。创建 proto 占位目录供未来扩展。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **review-svc：** 在 `proto/review/v1/` 删除 `.gitkeep`，创建 `review.proto`。syntax `proto3`，package `ceramic_trade.review.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/review/v1;review`。**定义消息类型（不定义 service）**：`Review`（review_id / user_id / product_id / order_id / rating / content / img_url / status / created_at）、`Question`（question_id / product_id / user_id / content / created_at）、`Answer`（answer_id / question_id / user_id / content / created_at）。这些消息类型供 Kafka JSON payload 的 schema 参考——不生成 gRPC stub，但通过 `protoc-gen-doc` 进入 API 文档保持 schema 一致性（How §7）。<br><br>**notify-svc：** 同上，`proto/notify/v1/notify.proto`，syntax `proto3`，package `ceramic_trade.notify.v1`，go_package `github.com/cfac120/ganfanon/proto/gen/go/notify/v1;notify`。注释注明"notify-svc 不暴露 gRPC 服务端（纯消费方）。其 gRPC client 调用 user-svc 时 import user/v1/user.proto 生成的 client stub"。 |
| 2 | commit | `chore(proto): review-svc / notify-svc proto 占位` |

**P11：Makefile `make proto` 目标 + CI 集成**

> 需求 P6、CI2-CI3：`make proto` 一键生成 + CI 流水线 proto lint + buf breaking 检测。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **更新仓库根目录 `Makefile`**（新建或追加）。`make proto` 首步 `buf lint` 失败则阻止生成——保证不产生不符合规范的 Go 代码；`make proto-breaking` 由 CI 调用（PR 阶段），对比 main 分支检测 breaking change。具体 Makefile 与 CI 集成内容见下方代码块。 |
| 2 | 验证 | `make proto` 执行成功，生成代码无编译错误。`ls proto/gen/go/` 确认各服务目录下生成了 `.pb.go` 和 `_grpc.pb.go` 文件。`git status` 确认 `gen/go/` 未出现在 tracked files 中（`.gitignore` 已配置）。 |
| 3 | commit | `feat: make proto 目标 + CI proto lint/breaking 集成` |

**Makefile 追加内容：**

```makefile
.PHONY: proto
proto:
	@echo "Running buf lint..."
	cd proto && buf lint
	@echo "Running buf generate..."
	cd proto && buf generate
	@echo "Proto generation complete."

.PHONY: proto-breaking
proto-breaking:
	cd proto && buf breaking --against '.git#branch=main'
```

**设计选择：** `make proto` 首步 `buf lint` 失败则阻止生成——保证不产生不符合规范的 Go 代码。`make proto-breaking` 由 CI 调用（PR 阶段），对比 main 分支检测 breaking change。

**CI 集成（`.github/workflows/ci.yml` 追加）：**

```yaml
- name: Proto lint
  uses: bufbuild/buf-setup-action@v1
  with:
    github_token: ${{ secrets.GITHUB_TOKEN }}
- name: Run buf lint
  run: cd proto && buf lint
- name: Check breaking changes
  if: github.event_name == 'pull_request'
  run: cd proto && buf breaking --against '.git#branch=main'
```

**P12：文档生成 `protoc-gen-doc`**

> 需求 P7：从 proto 自动生成 gRPC API 文档（Markdown/HTML），解决"接口文档与实现不一致"的常见问题。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | GREEN | **安装 `protoc-gen-doc`**：`go install github.com/pseudomuto/protoc-gen-doc/cmd/protoc-gen-doc@latest`。`buf.gen.yaml` 追加 plugin、`make proto-docs` 目标见下方代码块。CI 中追加 `make proto-docs`，生成的 Markdown 作为 artifact 上传（供 code review 参考），不提交到 Git 仓库（生成文件不应被版本控制）。 |
| 2 | 验证 | `make proto-docs` → `docs/grpc/grpc-api-docs.md` 含全部 8 个服务的 RPC 清单和消息字段表。 |
| 3 | commit | `feat: protoc-gen-doc 生成 gRPC API 文档（Markdown）` |

**`buf.gen.yaml` 追加 plugin：**

```yaml
- remote: buf.build/pseudomuto/protoc-gen-doc
  out: docs/grpc
  opt: markdown,grpc-api-docs.md
```

**`make proto-docs` 目标：**

```makefile
.PHONY: proto-docs
proto-docs:
	mkdir -p docs/grpc
	cd proto && buf generate --template buf.gen.yaml
	@echo "gRPC docs generated to docs/grpc/"
```

**P13：REST API 文档（Swagger）注解（仅 gateway 层面）**

> 需求 P8：Swagger UI 挂载 gateway `/api/docs`，REST 接口通过 swaggo/swag 注解生成 OpenAPI 3.0 文档。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | 说明 | 此步骤在 gateway 服务实现阶段（Phase 4 §5.1）执行，不在 proto/ 阶段编写。proto/ 阶段仅覆盖 gRPC 契约。REST API 文档通过 Go 源码注解（`@Summary`、`@Param`、`@Success` 等）生成，注解写在 gateway handler 函数上方，`swag init` 生成 `docs/swagger.json` + `docs/swagger.yaml`。Gateway 启动时挂载 Swagger UI（`swaggo/gin-swagger`），路径 `/api/docs/index.html`。**当前阶段的关联：** `make proto` 目标未来追加步骤调用 `swag init -g services/gateway/main.go -o docs/swagger`（在 gateway main.go 存在后）。 |
| 2 | — | 无需 commit（gateway 阶段实现）。 |

**P14：废弃接口 Deprecation + Sunset（REST 层面，gateway 阶段实现）**

> 需求 P9 / GC5：废弃接口设 `Deprecation: true` + `Sunset: <date>` 响应头，旧版本保留 30 天。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | 说明 | 此步骤在 gateway 服务实现阶段（Phase 4 §5.1）执行。P9/GC5 是 REST 层面的废弃接口管理（GC5 标注"9 个 REST 服务"），通过 gateway 中间件或各服务 REST handler 设置 `Deprecation: true` + `Sunset: <date>` 响应头实现。proto 层面的版本化（v1→v2 目录 + `[deprecated = true]` 注解）已在 How §5 说明，此处不再重复。 |
| 2 | — | 无需 commit（gateway 阶段实现）。 |

---

**P1-P13 实施总览**

| 步 | 内容 | 依赖 |
|----|------|------|
| P1 | `proto/common/v1/common.proto`（Pagination / Money / Address） | 无 |
| P2 | `proto/ca/v1/ca.proto`（3 RPC） | 无 |
| P3 | `proto/payment/v1/payment.proto`（5 RPC） | P1（import common） |
| P4 | `proto/user/v1/user.proto`（2 RPC） | P1（import common） |
| P5 | `proto/product/v1/product.proto`（4 RPC） | P1 |
| P6 | `proto/coupon/v1/coupon.proto`（4 RPC） | P1（import common） |
| P7 | `proto/contract/v1/contract.proto`（3 RPC） | P1（import common） |
| P8 | `proto/order/v1/order.proto`（1 RPC） | P1（import common） |
| P9 | `proto/sourcing/v1/sourcing.proto`（1 RPC） | 无 |
| P10 | review/notify 占位 | 无 |
| P11 | Makefile `make proto` + CI 集成 | P1-P10 |
| P12 | protoc-gen-doc 文档生成 | P1-P10 |
| P13 | REST Swagger 注解（gateway 阶段，本文档仅说明） | gateway main.go 存在后 |
| P14 | 废弃接口 Deprecation + Sunset（gateway 阶段，本文档仅说明） | gateway 阶段 |

**建议顺序：** P1 → P2→P3（积累经验）→ P4→P5→P6→P7→P8→P9→P10（批量）→ P11→P12。

**验证检查点：** 每完成一个服务 proto，立即 `cd proto && buf lint <service>/v1/` 验证。P11 之后再统一 `buf generate` 生成全部 Go 代码。

**完成的标志：**
- `make proto` 一键生成所有 Go 代码（`proto/gen/go/` 下 10 个 package）
- `buf lint` 零警告
- CI 中 `buf breaking` 与 main 分支对比通过
- `docs/grpc/grpc-api-docs.md` 自动生成，含 23 个 RPC 的完整清单

---

### 3.10 pkg/outbox — Outbox Worker 框架 ✅ 已完成

> 为 4 个 Outbox 服务（order/product/user/sourcing）提供通用 Worker 框架，封装轮询→Kafka 投递→重试→死信完整链路。各服务仅实现事件序列化接口和表名配置。消费端幂等去重和重试工具同在本包提供。

#### 讲解

**Why — 为什么需要 Outbox Worker 框架**

Outbox 模式解决"业务写入"与"事件发布"的原子性问题——在本地数据库事务中同时写入业务数据和待发布事件，由独立 Worker 轮询 outbox 表投递 Kafka。这保证了"双写"的原子性：要么都成功（事务提交），要么都失败（事务回滚）。

4 个服务（order/product/user/sourcing）的 Kafka 事件驱动其他服务的业务逻辑（状态机推进、冗余字段同步、行为触发），必须保证业务写入与事件发布的原子性。其他服务（payment/contract/coupon/review）的 Kafka 事件仅用于用户通知，丢失不影响数据一致性，直接发布即可（OB8）。

放在 pkg/ 阶段末尾（logger → config → db → outbox → proto）的理由：
1. 依赖 logger/config/db 已全部就绪（3.1-3.7 已完成）
2. 业务服务启动时需要实例化 `outbox.Worker`，必须在进入业务服务阶段前就绪
3. 4 个服务的 Outbox 逻辑完全一致，在 pkg/ 中实现一次，各服务仅注入 EventSerializer（约 30 行）
4. 消费端工具（OB7）同样在本包提供，供 4 个 MySQL Kafka 消费服务（order-svc / sourcing-svc / coupon-svc / review-svc）共用。notify-svc 使用 MongoDB，需自行实现等效幂等去重（MongoDB 集合 `processed_events`，见 §11.5）。

**What — 产出什么**

| 文件 | 说明 |
|------|------|
| `pkg/outbox/types.go` | `OutboxRecord` 结构体 + `EventSerializer` 接口 + `DefaultSerializer` |
| `pkg/outbox/config.go` | `WorkerConfig` + `ConsumerRetryConfig` + 功能选项 |
| `pkg/outbox/ddl.go` | 3 张表 DDL 常量（outbox / outbox_dead_letter / processed_events） |
| `pkg/outbox/worker.go` | Worker 主循环：poll → serialize → publish → mark / retry |
| `pkg/outbox/retry.go` | 指数退避计算 + jitter |
| `pkg/outbox/deadletter.go` | 死信移入（事务内 INSERT + DELETE） |
| `pkg/outbox/tracing.go` | W3C trace context：DB 写入 → Kafka header 注入 → Consumer 恢复 |
| `pkg/outbox/consumer.go` | 消费端工具：`ProcessedEvents` 幂等 + `RetryWithBackoff` 重试 |
| `pkg/outbox/metrics.go` | Prometheus 指标（published / errors / dead_letter / pending / dlq） |
| `pkg/outbox/doc.go` | Package 文档 + order-svc 集成示例 |

**依赖关系**：`pkg/logger` + `pkg/config` + `pkg/db` → `pkg/outbox`。外部依赖：`github.com/IBM/sarama`（Kafka client）、`go.opentelemetry.io/otel/trace`。

**How — 设计原理**

**1. 轮询：普通 SELECT，at-least-once 语义**

Worker 定时轮询 `published_at IS NULL AND (next_retry_at IS NULL OR next_retry_at <= NOW())`，`ORDER BY created_at ASC`，`LIMIT BatchSize`。轮询间隔默认 1s。

**语义取舍：at-least-once**。通过三层兜底保证最终一致性：(1) Kafka producer 配置 `idempotent=true`，broker 端去重；(2) `markPublished` 乐观锁（`AND published_at IS NULL`）防止重复标记；(3) 消费端 `processed_events` 幂等去重（OB7）。

**2. 指数退避**

公式：`delay = min(BaseRetryDelay * 2^(attempts-1), MaxRetryDelay) * (1 + rand * 0.2)`。失败后更新 `delivery_attempts++` + `next_retry_at = NOW() + delay`。`attempts >= MaxAttempts`（默认 10）移入死信。

**3. 死信**

事务内 `INSERT INTO outbox_dead_letter ...; DELETE FROM outbox WHERE id = ?;`——防止 crash 后数据丢失。

**4. 双轨制命名**

| 层级 | 格式 | 示例 |
|------|------|------|
| DB `event_type` 列 | PascalCase | `ProductNameChanged` |
| Kafka header `event_type` | dot.case | `product.name.changed` |

`DefaultSerializer` 在构造时接受映射表（`map[string]string`），`Serialize()` 中自动转换。

**5. W3C Trace 传播**

`TraceContextFromCtx(ctx)` → 写入 outbox 行 `trace_context` 列。Worker 投递时 `InjectTraceHeaders()` 注入 Kafka header。Consumer `ContextFromTraceHeaders()` 恢复 span context。

**6. 消费端幂等 + 重试**

`ProcessedEvents` 封装 `processed_events` 表的查询和写入（`event_id` PK 去重）。`RetryWithBackoff` 对业务处理函数进行指数退避重试（1s/2s/4s…上限 30s，最多 5 次），耗尽返回 `RetryExhaustedError`。手动 commit offset。

**测试策略**：pkg/outbox 内仅做单元测试，Kafka producer 通过 `sarama.NewMockBroker()` 测试，MySQL 通过 `go-sqlmock` mock。Worker 全链路集成测试属于 CI 阶段（CI3）。

---

#### 实施步骤

**O1：OutboxRecord 结构体定义**

> 需求 OB2：定义 Outbox 表对应的 Go 结构体。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestOutboxRecord_FieldsMatch`：验证各字段可正常读写。`TestOutboxRecord_NextRetryAtNull`：默认零值 `NextRetryAt.Valid == false`。 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/types.go`。定义 `OutboxRecord` 结构体：`ID` / `AggregateID` / `EventType`（PascalCase）/ `Payload json.RawMessage` / `DeliveryAttempts int` / `TraceContext json.RawMessage` / `CreatedAt time.Time` / `NextRetryAt sql.NullTime`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): OutboxRecord 结构体定义` |

**O2：EventSerializer 接口 + DefaultSerializer**

> 需求 OB1、OB4：定义序列化接口和默认 JSON 实现，含 event_type 双轨制映射和 W3C trace header 注入。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestDefaultSerializer_Topic` / `TestDefaultSerializer_MessageKey` / `TestDefaultSerializer_Serialize` / `TestDefaultSerializer_SerializeNilTraceContext` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 在 `types.go` 中定义 `EventSerializer` 接口：`Topic()` / `MessageKey()` / `Serialize()`。定义 `DefaultSerializer` 结构体（含 `traceInjector` 字段，默认 noop）。`NewDefaultSerializer(topic string, eventTypeMap map[string]string)` 构造函数。`Serialize()` 内：① 查映射表转换 event_type；② 构造 Kafka headers；③ `json.Marshal(payload)`；④ 返回 `*sarama.ProducerMessage`。**注意**：`SetTraceInjector` 是 `DefaultSerializer` 的公开方法，直接构造 `NewDefaultSerializer` 而不通过 `NewWorker` 时 trace 注入不会生效（默认 noop）。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): EventSerializer 接口 + DefaultSerializer（含 event_type 双轨制映射）` |

**O3：WorkerConfig + ConsumerRetryConfig**

> 需求 OB3：定义 Worker 和消费端重试的配置结构体，含默认值和校验。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestNewWorkerConfig_Defaults` / `TestNewWorkerConfig_RejectsEmptyBrokers` / `TestNewConsumerRetryConfig_Defaults` 等 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/config.go`。定义 `WorkerConfig` 结构体和 `ConsumerRetryConfig`。构造函数模式：`NewWorkerConfig(opts ...WorkerOption) (*WorkerConfig, error)`，默认值 `PollInterval=1s / BatchSize=100 / MaxAttempts=10 / BaseRetryDelay=1s / MaxRetryDelay=30s`。`NewConsumerRetryConfig(opts ...ConsumerRetryOption) (*ConsumerRetryConfig, error)`，默认值 `MaxRetries=5 / BaseDelay=1s / MaxDelay=30s`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): WorkerConfig + ConsumerRetryConfig + 功能选项` |

**O4：DDL 常量**

> 需求 OB2、OB6、OB7：定义 3 张表的 DDL 字符串常量。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **GREEN** | 创建 `pkg/outbox/ddl.go`。定义 `OutboxTableDDL` / `DeadLetterTableDDL` / `ProcessedEventsTableDDL` 三个导出常量。DDL 常量作为文档和代码内参考——各服务的 migration SQL 文件参照此内容编写。 |
| 2 | commit | `feat(pkg/outbox): Outbox / DeadLetter / ProcessedEvents DDL 常量` |

**O5：Worker 轮询（poll）**

> 需求 OB3：Worker 定时轮询 outbox 表，读取待投递行。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestWorker_Poll_ReturnsUnpublished` / `TestWorker_Poll_SkipsPublished` / `TestWorker_Poll_SkipsPendingRetry` / `TestWorker_Poll_RespectsBatchSize` / `TestWorker_Start_Shutdown` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/worker.go`。定义 `Worker` 结构体。`NewWorker(db *sql.DB, serializer EventSerializer, cfg WorkerConfig) (*Worker, error)`。`Start(ctx context.Context) func(timeout time.Duration)` 返回 shutdown 闭包。goroutine 内 ticker 循环：`poll → publishToKafka → markPublished`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): Worker 轮询 + MockBroker 测试 + Start/Shutdown` |

**O6：Worker 投递（publish + mark + 失败处理）**

> 需求 OB3、OB4：投递 Kafka 成功后标记 `published_at`，失败进入重试/死信路径。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestWorker_PublishToKafka_Success` / `TestWorker_MarkPublished_Success` / `TestWorker_HandlePublishError_Metric` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 实现 `publishToKafka(record)` / `markPublished(ctx, id, eventType)` / `handlePublishError(ctx, record, err)`。主循环：`poll()` → for each → `publishToKafka` → success: `markPublished` / fail: `handlePublishError`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): Worker Kafka 投递 + 成功标记 + 失败重试路径` |

**O7：指数退避重试**

> 需求 OB5：投递失败后计算指数退避延迟，含 jitter 防惊群。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestComputeNextRetry_Attempt1` / `TestComputeNextRetry_Attempt5` / `TestComputeNextRetry_ClampedAtMax` / `TestShouldDeadLetter_True` / `TestShouldDeadLetter_False` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/retry.go`。`ComputeNextRetry(attempts int, base, max time.Duration) time.Time` + `ShouldDeadLetter(attempts, max int) bool`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): 指数退避重试 + jitter + 死信判定` |

**O8：死信处理**

> 需求 OB5、OB6：投递 10 次失败后，事务内移入 `outbox_dead_letter`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestMoveToDeadLetter_InsertsAndDeletes` / `TestMoveToDeadLetter_IncrementsMetric` / `TestMoveToDeadLetter_LogsWarning` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/deadletter.go`。`(*Worker).moveToDeadLetter(ctx, record, lastErr)`：使用 `db.WithTx` 事务内 `INSERT INTO outbox_dead_letter` + `DELETE FROM outbox`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): 死信移入（事务内 INSERT + DELETE）` |

**O9：W3C Trace Context 传播**

> 需求 OB4、GC15：业务代码写入 `trace_context`，Worker 注入 Kafka header，Consumer 恢复 span context。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestTraceContextFromCtx_Valid` / `TestInjectTraceHeaders_Valid` / `TestContextFromTraceHeaders_RoundTrip` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/tracing.go`。`TraceContextFromCtx(ctx)` / `InjectTraceHeaders(traceCtx, headers)` / `ContextFromTraceHeaders(headers)`。`DefaultSerializer` 添加 `SetTraceInjector` 方法。`NewWorker` 中调用 `serializer.SetTraceInjector(InjectTraceHeaders)`。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): W3C trace context 传播（DB → Kafka → Consumer）` |

**O10：消费端工具（ProcessedEvents + RetryWithBackoff）**

> 需求 OB7、GC16：`processed_events` 表幂等去重 + 应用层指数退避重试。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestProcessedEvents_IsProcessed_NewEvent` / `TestProcessedEvents_MarkDuplicate_Ignored` / `TestRetryWithBackoff_SuccessAfterRetry` / `TestRetryWithBackoff_Exhausted` / `TestRetryWithBackoff_ContextCancel` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/consumer.go`。`ProcessedEvents` 结构体 + `RetryWithBackoff` 函数 + `RetryExhaustedError` 类型。Consumer handler 集成约定以注释说明。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): 消费端幂等去重 + 应用层指数退避重试` |

**O11：Prometheus 指标**

> 需求 OB6：Prometheus 指标供 Grafana 告警。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `TestMetrics_PublishedTotal` / `TestMetrics_DeadLetterTotal` / `TestMetrics_PendingCount_Gauge` / `TestMetrics_KafkaDLQTotal` / `TestMetrics_AllRegistered` |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 创建 `pkg/outbox/metrics.go`。定义 `Metrics` 结构体。发布端 5 个指标 + 消费端 1 个指标。Grafana 告警规则以注释说明。 |
| 4 | 确认 PASS | |
| 5 | commit | `feat(pkg/outbox): Prometheus 指标（published / dead_letter / pending / dlq）` |

**O12：Package 文档 + 集成示例**

> 需求 OB1：验证框架在 order-svc 中的可集成性。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `go build ./pkg/outbox/...` 通过（验证示例代码可编译）。 |
| 2 | 确认 FAIL | |
| 3 | **GREEN** | 完善 `pkg/outbox/doc.go`：package 文档 + godoc 集成示例（Worker 创建/启动/业务写入/消费端处理/Shutdown）。 |
| 4 | 确认 PASS | |
| 5 | commit | `docs(pkg/outbox): package 文档 + order-svc 集成示例` |

**实施总览**

| 步 | 内容 | 依赖 | 需求覆盖 |
|----|------|------|---------|
| O1 | `OutboxRecord` 结构体 | 无 | OB2 |
| O2 | `EventSerializer` 接口 + `DefaultSerializer` | O1 + sarama | OB1 / OB4 |
| O3 | `WorkerConfig` + `ConsumerRetryConfig` | 无 | OB3 |
| O4 | DDL 常量（3 张表） | 无 | OB2 / OB6 / OB7 |
| O5 | Worker 轮询（poll + Start/Shutdown） | O1 + O3 + O11 + db | OB3 |
| O6 | Worker 投递（publish + mark + 失败路径集成） | O2 + O5 | OB3 / OB4 |
| O7 | 指数退避重试 + 死信判定 | 无（纯函数） | OB5 |
| O8 | 死信移入（事务 INSERT + DELETE） | O1 + O5 | OB5 / OB6 |
| O9 | W3C Trace Context 传播 | O2 + otel | OB4 / GC15 |
| O10 | 消费端工具（ProcessedEvents + RetryWithBackoff） | db | OB7 / GC16 |
| O11 | Prometheus 指标 | prometheus | OB6 |
| O12 | Package 文档 + 示例 | O1-O11 | OB1 |

**建议顺序：** O1 → O2+O3+O4+O11（并行）→ O5 → O6 → O7+O8（并行）→ O9 → O10 → O12。

**验证检查点：**

- 每个 O 步完成后：`cd pkg && go build ./outbox/... && go test -race -cover ./outbox/...`
- O5 完成后：Worker 轮询测试通过（sqlmock DB + MockBroker）
- O10 完成后：消费端幂等 + 重试测试全部覆盖
- O12 完成后：`go build` 确认示例可编译

**完成标准：**

- [x] `go test -race -cover ./pkg/outbox/...` 全部通过，覆盖率 ≥ 80%
- [x] `go build ./pkg/outbox/...` 零警告
- [x] `golangci-lint run ./pkg/outbox/...` 零错误
- [x] `pkg/outbox/doc.go` 包含完整 package 文档 + godoc 可渲染的集成示例
- [x] 4 个 Outbox 服务可参照 O12 示例无缝集成
- [ ] CI 集成测试（testcontainers Kafka + MySQL）覆盖 Worker 全链路——属于 CI 阶段（3.11），不在本 pkg 单测中

---

### 3.11 Makefile + CI 骨架 ✅ 已完成

> 提供项目级构建/测试/部署命令入口和 GitHub Actions CI 流水线。

| 需求 | 实施要点 |
|------|---------|
| CI1 make target | `migrate-up`/`migrate-down`/`docker-build`/`docker-push`/`dev-up`。迁移分 batch1 并行（6 服务）+ batch2 串行（5 服务，按依赖顺序） |
| CI2 CI 流水线 | `.github/workflows/ci.yml`（255 行）：unit-test（go test -race）→ lint（golangci-lint）→ proto-check（buf lint + breaking）→ integration-test（testcontainers）→ docker-build（11 服务镜像 + push GHCR）。E2E 骨架预留 |
| CI3 测试分层 | 单元（commit）→ 集成（testcontainers-go, PR）→ 契约（proto lint + breaking, PR）→ E2E（合并 main 前，骨架就绪） |
| CI4 镜像仓库 | `ghcr.io/ceramic-trade/<service>:latest`，11 个服务均有 Dockerfile，Makefile `docker-build` 遍历构建 |

**产出文件：**
- `Makefile` — proto / lint / test / build / dev-up / dev-down / migrate-up / migrate-down / docker-build / docker-push / helm-sync-migrations 共 11 个目标
- `.github/workflows/ci.yml` — 6 job：unit-test / lint / proto-check / integration-test / e2e（骨架）/ docker-build
- `services/*/Dockerfile` — 11 个服务多阶段构建（golang:1.26-alpine → alpine:3.22）

---

## 四、业务服务

### 4.1 ca-svc — 模拟 CA ✅ 已完成

> 纯 gRPC 服务（:8086，另 :9086 暴露 /metrics）。自签 CA 根证书、签发 X.509 用户证书、验签、吊销。MySQL 权威持久化（certificates + ca_root）+ Redis CRL Set（TOCTOU 并发安全，非性能加速）。根证书仅存进程内存，不设 Redis 缓存。不直接面对客户端，不参与 Kafka。

#### 讲解

**Why** — ca-svc 是整个 CeramicTrade 系统的 PKI 基础。user-svc 在客户注册时调 ca-svc `IssueCertificate` 签发 X.509 证书（私钥由浏览器端 Web Crypto API 生成，永不出浏览器），contract-svc 在客户签章时调 ca-svc `VerifySignature` 验证签名。证书吊销仅对未来生效——已吊销证书不阻止验证历史已签章合同。ca-svc 是零外部服务依赖的纯 gRPC 服务，必须在 user-svc 和 contract-svc 之前完成，作为第一个业务服务实现。

**What** — 产出以下文件：

```
services/ca-svc/
├── cmd/
│   └── main.go                       # 入口：启动 gRPC server、initCA、注册健康检查
├── internal/
│   └── certificate/
│       ├── ca.go                     # CA 根证书管理：initCA（自签）、加载/存储
│       ├── ca_test.go                # CA2 initCA 测试
│       ├── service.go                # gRPC CAServiceServer 实现（3 个 RPC handler）
│       ├── service_test.go           # CA3-CA5 gRPC 集成测试
│       ├── store.go                  # MySQL 持久层接口 + sql.DB 实现（certificates + ca_root）
│       ├── store_test.go             # CA1 迁移 + CRUD 集成测试
│       ├── cache.go                  # Redis 层：CRL Set（go-redis），无根证书缓存，无证书公钥缓存
│       └── cache_test.go             # CA1 缓存层测试
├── migrations/
│   ├── 000001_create_certificates.up.sql    # certificates 表 DDL（含 reason 列）
│   ├── 000001_create_certificates.down.sql  # 回滚
│   ├── 000002_create_ca_root.up.sql         # ca_root 单行表（根 CA 权威源：证书 PEM + 加密私钥）
│   └── 000002_create_ca_root.down.sql       # 回滚
├── Dockerfile                        # 已存在，Phase 2 补充多阶段构建
└── go.mod                            # 已存在骨架，逐步添加依赖
```

**How** — 核心设计原理：

- **CA 根证书管理（MySQL 权威源，重启/多副本安全）**：`main` 启动时调用 `initCA(ctx, store, masterKey)` —— 1) 查 MySQL `ca_root` 表（id=1 单行，**权威源**）；命中则取出证书 PEM + AES-256-GCM 加密的私钥，用 master key 解密出 `*rsa.PrivateKey` 加载到内存（根证书仅存进程内存，不写 Redis——initCA 每进程生命周期仅调用一次，无重复查询需要缓存加速）；2) 未命中则生成 RSA 2048 密钥对并自签 X.509 CA 根证书 → 加密私钥 → `INSERT IGNORE INTO ca_root (id=1, ...)` 落 MySQL → 若 affected=0（多副本并发竞态，另一副本先写胜出）→ 重新 `SELECT` 读回胜出者记录并解密，保证全集群同一根 CA。**重启安全**：进程重启后内存私钥丢失，但 MySQL 中有加密私钥，解密即恢复签发能力，不存在"有证无私钥"锁死。**真正幂等**：无论重启多少次，根 CA 与私钥均不变。master key 来自环境变量 `CA_MASTER_KEY`（32 字节 base64，经显式 `viper.BindEnv("ca.master_key", "CA_MASTER_KEY")` 绑定后读取——K8s 纯 env 部署时 AutomaticEnv 不自动绑定未注册嵌套 key，缺失/非法 fail-fast，K8s Secret 挂载）；私钥明文永不落盘/落日志（MySQL 中仅密文，CRITICAL-2）。MVP 用环境变量管理 master key，生产环境应迁移 Vault/KMS。

- **证书签发流程（IssueCertificate）**：接收 `user_id` + `email` + `public_key_pem` → 解析 PEM 公钥 → 用 CA 根证书签发 X.509 用户证书（含 Subject CN=user_id、SAN email、NotBefore/NotAfter）→ 生成 `cert_id`（格式 `CERT-{完整 UUID v4}`，全长 41 字符）→ 生成随机 serial_number（crypto/rand 128-bit）→ MySQL INSERT certificates 表（唯一权威写入，**不写任何 Redis 证书缓存**——验签热路径每次都查 MySQL，`ca:cert` 缓存无收益，见下文"缓存边界"）。

- **证书吊销（RevokeCertificate）**：查 MySQL 确认 cert_id 存在且 status=active → UPDATE status='revoked' + revoked_at=NOW() + `reason`（来自请求，可空）→ `cache.AddRevoked(ctx, serialNumber)` 写 Redis CRL Set（TOCTOU 并发安全）。吊销对已吊销证书是幂等的（返回 success，不报错）。**仅对未来生效**——不影响历史已签章合同的验证（VerifySignature 检查的是"当前时刻"证书状态，撤销不影响"已完成的验证"）。

- **验签（VerifySignature）**：**Step 1 - 查 MySQL 获取完整证书记录**：`store.FindByCertID` → 不存在返回 `{valid: false, reason: "certificate not found"}`；**MySQL 断连/超时返回 gRPC `Unavailable`（fail-closed，绝不伪装成 `valid=false` 业务否定）**。从此步获得的 `CertRecord` 含 `status` / `public_key_pem` / `serial_number`。**Step 2 - MySQL status 检查（第一道防线）**：`record.Status == "revoked"` → 直接拒绝（零额外成本）。**Step 3 - Redis CRL 二次确认（TOCTOU 窗口收窄）**：`SISMEMBER ca:crl {serial_number}` 命中 → 拒绝（并发竞态防御——T1 Step 1 取到 active 快照，T2 另一请求吊销，T3 Step 3 拦截）；返回 false（member 不存在，**这是成功响应不是错误**）→ **不能放行**，依赖 Step 2 的 MySQL status；Redis 出错 → WARN + 忽略。**Step 4 - 验签**：直接解析 Step 1 记录中的 `public_key_pem` 为 `*rsa.PublicKey` → `rsa.VerifyPKCS1v15`。**不使用 `ca:cert` 公钥缓存**——Step 1 已付出 MySQL 查询成本，再查 Redis 只增加一次无效往返。

- **缓存边界（精简后的 Redis 用途）**：Redis 仅承担 `ca:crl` 吊销 serial 集合——**目的是 TOCTOU 窗口收窄而非性能加速**。VerifySignature Step 1 从 MySQL 取到的 `CertRecord` 是快照，另一请求可能在 Step 1 之后、Step 4 验签之前完成吊销。Step 3 Redis `SISMEMBER ca:crl` 在验签计算前做最终确认，将并发竞态窗口从”整个验签过程”缩短到”Redis 查询到 RSA 验签之间”（毫秒级）。权威仍是 `certificates.status`（MySQL），Redis miss 不放行、不拒绝，降级到 MySQL status。**已删除原设计中的 `ca:cert:{cert_id}` 证书缓存和 `ca:root:pem` 根证书缓存**——根证书每进程生命周期仅 initCA 启动时查询一次，常驻内存，无重复读取需要缓存；证书公钥在 VerifySignature Step 1 查 MySQL 时已获取，缓存零收益。Redis 不可用时降级到纯 MySQL 路径（仅 TOCTOU 窗口恢复原宽度），不阻塞核心功能。**需求偏差说明：** requirements.md CA2”写 MySQL + Redis”、CA7”验签时 Redis miss → 查本地 MySQL”、GC17 列出 `ca:cert:{id}` 为合法 key——本计划删除 `ca:cert` 和 `ca:root:pem` 缓存并反转为 MySQL-first，技术决策已论证，实施完成后须回写 requirements.md 保持一致。

- **CRL fail-closed 安全模型（CA5）**：VerifySignature 的 CRL 检查链路：**1) `FindByCertID` 失败（MySQL 断连/超时）→ 直接 `Unavailable`**（checkCRL 封装覆盖不到 Step 1，必须在 handler 内显式映射）；**2) MySQL status 是第一道防线**（`record.Status == "revoked"` 直接拒绝，零额外查询）；**3) Redis CRL Set 是 TOCTOU 收窄层**（`SISMEMBER ca:crl` 命中拒绝，返回 false 不放行——Redis 可能被 flush，必须依赖 MySQL status）；**4) Redis 断连但 MySQL 正常 → 正常验签**（仅 WARN + `ca_crl_fallback_total` 递增）；**5) 两者均不可用 → 拒绝并返回 `Unavailable`**，不降级放行。安全优先——宁可拒绝合法签名（可用性降级），也不放行已吊销证书（安全性破坏）。

- **输入校验**：proto 层已通过 `buf/validate` 定义约束（`user_id.min_len=1`、`email.email=true`、`document_hash.len=32` 等）。gRPC 拦截器自动执行 protovalidate 校验，ca-svc handler 内不再重复校验 proto 字段。仅对 proto 无法表达的业务规则（如 PEM 解析有效性、RSA 密钥合法性）在 handler 内做额外校验。

- **gRPC 弹性**：ca-svc 自身是被调用方，不配置客户端拦截器。弹性策略由调用方（user-svc、contract-svc）通过 `pkg/grpcx` 的拦截器链在各自 `main` 中配置——user-svc 调 IssueCertificate/RevokeCertificate 不重试（非幂等），contract-svc 调 VerifySignature 可重试 2 次（只读幂等）。详见 4.2 user-svc U0 和 4.6 contract-svc CT0。

- **gRPC Health Checking Protocol（GC1）**：ca-svc 是纯 gRPC 服务，无 HTTP 业务端口。使用 `pkg/health.RegisterGRPCHealth` 注册标准 gRPC Health Checking Protocol，传入 MySQL + Redis checker 做后台轮询（每 5s）。K8s 通过 `exec` 探针调用 `grpc_health_probe` 二进制检查。

- **安全边界（threat model，显式决策）**：ca-svc gRPC 三个 RPC **无应用层鉴权、server 明文（无 TLS）**——MVP 信任边界为集群内网。配套补偿措施：1) K8s NetworkPolicy 限制 :8086 仅允许 user-svc / contract-svc Pod 访问（见 §七 DP1）；2) 不可信集群内网的生产环境应启用 mTLS（二期）。**已知限制**：`IssueCertificate` 的 user_id、`RevokeCertificate` 的 operator_id 由上游（user-svc）自报，ca-svc 不验证调用方身份——审计日志中 operator 字段仅供追溯，不作为鉴权依据。

- **可观测性**：gRPC server 选项 = `grpc.StatsHandler(otelgrpc.NewServerHandler())`（OTel trace 注入，审计日志 trace_id 来源，DP6 链路不在 ca-svc 断裂）+ `grpc.ChainUnaryInterceptor(recovery, protovalidate)`（`go-grpc-middleware` recovery 防 panic 击穿连接）。Prometheus 指标（`ca_crl_fallback_total` 等）通过独立 HTTP 监听器 `:9086` 的 `promhttp.Handler()` 暴露 `/metrics`（纯 gRPC 服务无业务 HTTP 端口，指标端口独立），K8s Service 标注 `prometheus.io/scrape`。

- **Redis Key 命名（GC17）**：

| Key | 类型 | TTL | 说明 |
|-----|------|-----|------|
| `ca:crl` | Set（serial_number） | **无 TTL** | CRL 吊销列表（TOCTOU 并发安全），吊销时 SADD，验签时 SISMEMBER 做最终确认。权威源为 `certificates.status`。不设 TTL 是对 GC17 豁免条款（"CA 证书除外"）的**显式扩展解释**：安全关键数据，TTL 过期即等于 CRL 静默失效，且无自动回填机制 |

- **数据库**：MySQL `ca_db`（独立 Database，GC20）。两张表：`certificates`（业务表，含 `reason` 列）+ `ca_root`（根 CA 单行表 id=1，存证书 PEM + AES-256-GCM 加密私钥）。ca-svc 不参与 Kafka，不使用 Outbox。

#### 实施步骤

**实施执行顺序：** CA1（DB 迁移 + Store + Cache，先行）→ CA2（CA 根证书 + 服务骨架）→ CA3（签发）→ CA4（吊销）→ CA5（验签 + fail-closed）→ CA6（审计日志 收尾）

---
**CA1：数据库迁移 & 持久层 + Cache**

> 需求：MySQL `ca_db` 数据库，`certificates` + `ca_root` 表。Store 持久层（MySQL）和 Cache 层（Redis CRL Set）一起完成——后续 CA4 吊销和 CA5 验签都依赖这两层。迁移无外部依赖（ganfanon.md §13.10：第 5 步，可与 user-svc / product-svc / coupon-svc / payment-svc 并行）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **GREEN** | 创建迁移 SQL 文件（DDL 是声明式规范，无需 TDD——`golang-migrate` 和 MySQL 的 DDL 执行能力不属于本服务测试范围）：`000001_create_certificates.up.sql` 含 12 列（`cert_id VARCHAR(41) PRIMARY KEY`（`CERT-` 前缀 5 + UUID 36）、`user_id`、`email`、`public_key_pem TEXT`、`certificate_pem TEXT`、`serial_number VARCHAR(64) UNIQUE`、`status ENUM('active','revoked') DEFAULT 'active'`、`reason VARCHAR(512) NULL`、`issued_at`、`revoked_at TIMESTAMP NULL`、`created_at`/`updated_at`）+ `ENGINE=InnoDB utf8mb4` + `down.sql: DROP TABLE`。`000002_create_ca_root.up.sql`：`id TINYINT PRIMARY KEY`、`cert_pem TEXT NOT NULL`、`private_key_enc TEXT NOT NULL`（AES-256-GCM 密文，含 nonce）、`created_at`/`updated_at` + `down.sql` |
| 2 | 确认 | `ls services/ca-svc/migrations/` 确认 4 个 SQL 文件存在 |
| 3 | **RED** | 编写 `cache_test.go`（**单元测试**，mock Redis，不启 testcontainers）：`TestCache_AddAndIsRevoked` —— `cache.AddRevoked(ctx, sn)` 后 `cache.IsRevoked(ctx, sn)` 返回 true；未添加返回 false。`TestCache_RedisDown_Degrades` —— 模拟 Redis 不可用，`IsRevoked` 返回 (false, err) 不 panic。`TestCache_AddRevoked_Error` —— 模拟 Redis 不可用时 `AddRevoked` 返回 error。<br>编写 `store_test.go`（**仅接口契约测试，不启真实 MySQL**）：定义 `CertRecord` / `RootCARecord` 结构体和 `Store` 接口 5 个方法签名（`Insert` / `FindByCertID` / `UpdateStatus` / `GetRootCA` / `InsertRootCAIgnore`），编译期验证接口签名正确。<br>**CI 阶段补充** Store SQL 实现集成测试（`testcontainers-go` 启 MySQL → `golang-migrate up` → 测试 INSERT/SELECT/UPDATE/UNIQUE 约束） |
| 4 | 确认 FAIL | Cache 测试因 `cache.go` 未实现而失败 |
| 5 | **GREEN** | **编写 `store.go`**：定义 `CertRecord` 结构体（`db:` struct tag 列名映射）、`RootCARecord` 结构体（含 `id` / `cert_pem` / `private_key_enc`）。定义 `Store` 接口 5 个方法：<br>　 `Insert(ctx context.Context, r *CertRecord) error` — 插入证书记录<br>　 `FindByCertID(ctx context.Context, certID string) (*CertRecord, error)` — 按 cert_id 查询<br>　 `UpdateStatus(ctx context.Context, certID string, status string, reason string) error` — 更新证书状态（`revoked_at` 由方法内部 `time.Now()` 写入，调用方无需传入）<br>　 `GetRootCA(ctx context.Context) (*RootCARecord, error)` — 获取根 CA 记录（id=1 单行）<br>　 `InsertRootCAIgnore(ctx context.Context, r *RootCARecord) (bool, error)` — INSERT IGNORE 写入根 CA，返回是否实际插入<br>实现 `mysqlStore`（`*sql.DB`），所有 SQL 参数化查询（GC7），`Insert` 用 `pkg/db.InsertRow`，单行查询用 `pkg/db.ScanValue`。**编写 `cache.go`**：<br>1) 定义 `Cache` 接口（仅 2 个方法，不含根证书/公钥缓存）：<br>　 `AddRevoked(ctx context.Context, serialNumber string) error` — 吊销时 SADD `ca:crl`<br>　 `IsRevoked(ctx context.Context, serialNumber string) (bool, error)` — 验签时 SISMEMBER `ca:crl`<br>2) 实现 `redisCache` struct：<br>　 组合 `*redis.Client`，构造函数 `func NewRedisCache(rdb *redis.Client) *redisCache`<br>　 `AddRevoked` → `rdb.SAdd(ctx, "ca:crl", serialNumber).Err()` → 失败返回 error（调用方 WARN 不阻塞）<br>　 `IsRevoked` → `rdb.SIsMember(ctx, "ca:crl", serialNumber).Result()` → 成功返回 (bool, nil)；不可用返回 (false, error)（零值 + 错误，不 panic）<br>3) 常量 `const CRLKey = "ca:crl"` 集中定义 |
| 6 | 确认 PASS | Cache 3 个单元测试全部通过；Store 接口编译通过 |
| 7 | commit | `feat(ca-svc): certificates + ca_root 表迁移 + Store 持久层 + Cache 缓存层 — CA1` |

---

**CA2：CA 根证书自签 + 服务骨架**

> 需求：启动时自动生成 RSA 2048 自签 CA 根证书，存入 Redis + MySQL。包含 `cmd/main.go` 服务骨架和 gRPC Health Checking Protocol。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 编写 `ca_test.go`：`TestInitCA_MySQLMiss_GeneratesAndPersists` —— MySQL `ca_root` 为空（触发首次生成路径）→ 验证返回的 CA 根证书是有效 X.509、公钥 RSA 2048、Subject.CommonName 含 "CeramicTrade CA"、Issuer 与 Subject 相同（自签）、NotAfter ≈ NotBefore+10 年（MVP 硬编码，后期可配置）→ 验证 MySQL 已落库（cert_pem + 加密私钥，**私钥明文不出现在任何存储**）。`TestInitCA_Restart_LoadsFromMySQL`（**重启场景，关键回归测试**）—— 第一次 initCA 生成并持久化 → 模拟进程重启（丢弃内存中的私钥与证书）→ 第二次 initCA → 验证加载的根证书与首次**完全相同**（公钥/序列号一致）、解密后的私钥可用于签发（用其签一张测试证书并验证链）。`TestInitCA_ConcurrentFirstWriterWins` —— 并发调用 initCA（模拟多副本同时启动）→ `INSERT IGNORE` 仅一方 inserted=true → 各方最终持有的根 CA 一致。`TestInitCA_MissingMasterKey_Fails` —— `CA_MASTER_KEY` 缺失/长度非法 → 返回错误（fail-fast） |
| 2 | 确认 FAIL | `go test ./internal/certificate/ -run TestInitCA -count=1` 失败（`ca.go` 尚不存在） |
| 3 | **GREEN** | 创建 `ca.go`：`initCA(ctx, store Store, masterKey []byte) (*x509.Certificate, *rsa.PrivateKey, error)` —— 1) `store.GetRootCA(ctx)` 命中 → AES-256-GCM 解密 `private_key_enc`（nonce 随密文存储）→ 解析私钥与证书 → 返回（根证书仅存进程内存，**不写 Redis**——initCA 每进程生命周期仅调用一次，无重复查询需要缓存加速）；2) 未命中 → `rsa.GenerateKey(2048)` → `x509.CreateCertificate` 自签（`IsCA=true`、`KeyUsage=CertSign+CRLSign`、`BasicConstraintsValid=true`、NotAfter=10 年）→ 加密私钥 → `store.InsertRootCAIgnore(ctx, ...)`；3) `inserted=false`（并发竞态判负）→ 重新 `store.GetRootCA` 读回胜出者记录并解密（保证全集群同一根 CA）→ 返回。私钥明文仅存内存（`*rsa.PrivateKey`），MySQL 中为密文，不日志、不落 Redis（CRITICAL-2）。**initCA 签名移除 `rdb *redis.Client` 参数**——不再需要 Redis 依赖 |
| 4 | 确认 PASS | CA 根证书生成 + 重启恢复 + 并发竞态测试全部通过 |
| 5 | **RED** | 编写 `service_test.go`：`TestGRPCHealthCheck` —— 启动 gRPC server（`bufconn` 内存连接），`RegisterGRPCHealth` 传入 fake checker（stub 实现 `NamedChecker` 接口，可控返回 nil/error），调用 gRPC Health Checking Protocol `Check`：checker 健康时验证返回 `SERVING`，checker 置为失败后验证切换为 `NOT_SERVING`——覆盖动态切换语义，不依赖真实 MySQL/Redis |
| 6 | 确认 FAIL | 健康检查测试失败（`main.go` / gRPC server 尚未创建） |
| 7 | **GREEN** | 创建 `cmd/main.go`：1) `config.Load(".env")` + `config.UnmarshalBaseConfig()` 加载配置（fatal on error），**显式 `viper.BindEnv("ca.master_key", "CA_MASTER_KEY")`** 后读取 `CA_MASTER_KEY`（base64 解码为 32 字节，缺失/非法则 fatal，fail-fast——K8s 纯环境变量部署时 viper AutomaticEnv 不会自动绑定未注册的嵌套 key，必须 BindEnv）；2) 初始化 OTel TracerProvider（OTLP exporter → Jaeger，`defer tracerProvider.Shutdown(ctx)`）+ MeterProvider（`defer meterProvider.Shutdown(ctx)`），确保 span 导出到 Jaeger（DP6）；3) `sql.Open("mysql", dsn)` + `db.Ping()`；4) `redis.NewClient(&redis.Options{Addr: cfg.Redis.Addr()})` + `PING`；5) 创建 `mysqlStore` 和 `redisCache`；6) `initCA(ctx, store, masterKey)` 获取 CA 根证书和私钥（不传 rdb，根证书仅存内存）；7) 创建 `*grpc.Server`：`grpc.StatsHandler(otelgrpc.NewServerHandler())`（OTel trace 注入）+ `grpc.ChainUnaryInterceptor(recovery.UnaryServerInterceptor(), protovalidate.UnaryServerInterceptor())`（recovery 防 panic 击穿连接；protovalidate 执行 proto 校验），注册 `CAServiceServer` + **`_, healthCleanup := pkg/health.RegisterGRPCHealth(server, health.NewMySQLChecker(db), health.NewRedisChecker(rdb))`（GC1）+ `defer healthCleanup()`**（停止后台轮询 goroutine 并等待退出）；8) 启动独立 HTTP 监听器 `:9086`，`promhttp.Handler()` 暴露 `/metrics`（Prometheus 出口）；9) 使用 `signal.NotifyContext` 监听 SIGINT/SIGTERM → `server.GracefulStop()` → 关闭 metrics 监听器 → 触发 `defer` 链（`healthCleanup()`、`tracerProvider.Shutdown`、`db.Close()`、`rdb.Close()`）；10) `net.Listen("tcp", ":8086")` + `server.Serve()`。使用 `pkg/logger` 初始化 zap |
| 8 | 确认 PASS | 健康检查测试通过，服务骨架就绪 |
| 9 | **IMPROVE** | 审查 `main.go` 错误处理：每个初始化步骤失败应 `log.Fatal`（fail-fast），`defer` 确保资源释放。验证 `services/ca-svc/go.mod` module path 为 `github.com/cfac120/ganfanon/services/ca-svc` 且 Go 版本与项目一致 |
| 10 | 确认 PASS | 全部测试通过，`go vet ./...` 无警告 |
| 11 | commit | `feat(ca-svc): CA 根证书自签 + MySQL 权威源持久化 + gRPC 服务骨架 + 健康检查 — CA2` |

---

**CA3：gRPC IssueCertificate — 签发 X.509 证书**

> 需求：gRPC `IssueCertificate` 接收 user_id + email + public_key_pem，用 CA 根证书签发 X.509 用户证书，返回 cert_id + certificate_pem。**非幂等操作，调用方不重试。**

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 编写 `service_test.go`：`TestIssueCertificate_Success` —— 生成 RSA 2048 密钥对作为用户公钥 → PEM encode → 发起 gRPC `IssueCertificate` 请求（`user_id="user-001"`, `email="test@example.com"`, `public_key_pem=...`）→ 验证响应 `cert_id` 非空且格式为 `CERT-{完整 UUID}` → 验证 `certificate_pem` 非空且可 PEM decode 为有效 X.509 证书 → 验证签发证书的 Issuer 为 CA 根证书 Subject → 验证 Subject.CommonName = user_id → 验证 SAN email（`EmailAddresses` 字段）→ 验证 NotAfter 在 NotBefore 之后约 1 年（MVP 硬编码，后期可配置）。`TestIssueCertificate_InvalidPublicKey` —— 传入非法 PEM（如 `"not-a-pem"`），验证返回 `InvalidArgument` 错误。`TestIssueCertificate_DuplicateUserID` —— 同一 user_id 连续签发两次 → 两个 cert_id 不同（UUID），均 ACTIVE（补发场景允许；旧证是否吊销由上游 user-svc U13 编排，ca-svc 不隐式吊销）。`TestIssueCertificate_ProtovalidateRejected` —— 非法 email（`"not-an-email"`）→ 验证 protovalidate 拦截器在 handler 之前返回 `InvalidArgument`；`public_key_pem` 超 4096 字符 → 同样 `InvalidArgument`（proto 层 max_len 生效，handler 未被执行） |
| 2 | 确认 FAIL | 测试失败（`service.go` CAServiceServer 未实现 `IssueCertificate`） |
| 3 | **GREEN** | 创建 `service.go`：定义 `certificateService` struct 实现 `ca.CAServiceServer` 接口。实现 `IssueCertificate(ctx, req) (*IssueCertificateResponse, error)`：1) 从 `initCA` 获取的 CA 私钥和证书中读取；2) `crypto/x509.ParsePKIXPublicKey` 解析 `req.PublicKeyPem`（主路径——浏览器 Web Crypto API `exportKey("spki")` 固定输出 PKIX/SPKI 格式；兼容 fallback `ParsePKCS1PublicKey` 并记录 WARN）；3) 生成 cert_id（`fmt.Sprintf("CERT-%s", uuid.New().String())`——完整 UUID 消除碰撞风险，全长 41 字符，与 DDL `VARCHAR(41)` 一致）；4) 生成随机 serial_number（`crypto/rand` 128-bit 大整数）；5) 构造 X.509 模板（`Subject.CommonName=req.UserId`、`EmailAddresses=[]string{req.Email}`（SAN email 必须用 EmailAddresses 而非 DNSNames）`NotBefore=time.Now()`、`NotAfter=NotBefore.AddDate(1,0,0)`（正确处理闰年）、`KeyUsage=DigitalSignature`、`ExtKeyUsage=[]x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}`（RFC 5280 签名证书用途声明））；6) `x509.CreateCertificate` 用 CA 签发；7) `store.Insert(ctx, record)` 写 MySQL（唯一持久化写入，失败返回 `Internal`，不向客户端暴露 SQL 细节）；8) **不写 Redis 证书缓存**（`ca:cert` 缓存已删除，见讲解"缓存边界"）；9) 返回 `{cert_id, certificate_pem, status=ACTIVE}` |
| 4 | 确认 PASS | `TestIssueCertificate_Success` / `InvalidPublicKey` / `DuplicateUserID` / `ProtovalidateRejected` 通过 |
| 5 | **RED** | 补充 `TestIssueCertificate_StoreFailure`：mock Store 使 `Insert` 返回错误 → 验证返回 `codes.Internal` 且响应/日志不泄露 SQL 细节 |
| 6 | 确认 FAIL | StoreFailure 测试失败（错误分支未处理） |
| 7 | **GREEN** | 实现错误分支：`Insert` 失败 → `status.Error(codes.Internal, "failed to issue certificate")` + ERROR 日志 |
| 8 | 确认 PASS | 全部 IssueCertificate 测试通过（含步骤 1 的边界/校验测试） |
| 9 | commit | `feat(ca-svc): gRPC IssueCertificate 签发 X.509 证书 — CA3` |

---

**CA4：gRPC RevokeCertificate — 吊销证书**

> 需求：gRPC `RevokeCertificate` 更新 MySQL status=revoked + Redis CRL Set（`ca:crl`），仅对未来生效。**非幂等操作，调用方不重试。** 已吊销证书重复调用幂等返回 success。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 编写 `service_test.go`：`TestRevokeCertificate_Success` —— 先 IssueCertificate 获得 cert_id → 调用 `RevokeCertificate(cert_id, reason="user requested", operator_id="admin-001")` → 验证响应 `success=true`、`status=REVOKED` → 通过 Store 查询 MySQL 验证 status='revoked'、revoked_at 非 NULL、**reason='user requested' 已落库** → 通过 Redis 验证 `SISMEMBER ca:crl {serial_number}` 返回 true。`TestRevokeCertificate_NotFound` —— 吊销不存在的 cert_id → 返回 `NotFound` 错误。`TestRevokeCertificate_AlreadyRevoked` —— 吊销已吊销的证书 → 返回 `success=true`（幂等） |
| 2 | 确认 FAIL | 测试失败（`RevokeCertificate` 未实现） |
| 3 | **GREEN** | 实现 `RevokeCertificate(ctx, req) (*RevokeCertificateResponse, error)`：1) `store.FindByCertID(ctx, req.CertId)` → 不存在返回 `codes.NotFound`；2) 已吊销（status=revoked）→ 直接返回 `{success: true, status: REVOKED}`（幂等）；3) `store.UpdateStatus(ctx, certID, "revoked", req.Reason)` 写 MySQL（权威数据源，先写，`revoked_at` 由 UpdateStatus 内部 `time.Now()` 写入）；4) `cache.AddRevoked(ctx, record.SerialNumber)` 更新 Redis CRL Set（统一走 Cache 接口，不直接调 `*redis.Client`——便于测试 mock）；5) 返回 `{success: true, status: REVOKED}`。Redis 操作失败 WARN 日志不阻塞——VerifySignature 的 Step 2 依赖 MySQL status（第一道防线），Redis CRL Set 是 TOCTOU 收窄层，缺失仅恢复原窗口宽度不影响安全性。`req.OperatorId` 透传到审计日志（见 CA6），不参与业务逻辑 |
| 4 | 确认 PASS | `TestRevokeCertificate_Success` / `TestRevokeCertificate_NotFound` / `TestRevokeCertificate_AlreadyRevoked` 全部通过 |
| 5 | commit | `feat(ca-svc): gRPC RevokeCertificate 吊销证书 — CA4` |

---

**CA5：gRPC VerifySignature — 验签（含 fail-closed）**

> 需求：gRPC `VerifySignature` 接收 cert_id + document_hash + signature → 检查 CRL（MySQL status 第一道防线 + Redis TOCTOU 收窄）→ 获取公钥 → RSA PKCS1v15 验签 → 返回 valid + reason。**包含 fail-closed 安全模型**：CRL（Redis + MySQL）均不可用时拒绝并返回 `Unavailable`，不降级放行。**只读操作，调用方可重试 2 次（§2.1 弹性表）。**

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 编写 `service_test.go`：`TestVerifySignature_Success` —— IssueCertificate 获得 cert_id → 用签发时生成的用户私钥对 `SHA256(“test document”)` 签名 → 发起 gRPC `VerifySignature` → 验证 `valid=true`、`reason=””`。`TestVerifySignature_RevokedCertificate` —— 签发 → 吊销 → 验签 → `valid=false, reason=”certificate revoked”`。`TestVerifySignature_WrongSignature` —— 用**不同**私钥签名 → `valid=false, reason=”signature verification failed”`。`TestVerifySignature_CertNotFound` —— 不存在的 cert_id → `valid=false, reason=”certificate not found”`。<br>**fail-closed 测试：** `TestVerifySignature_MySQLUnavailable` —— 模拟 MySQL 不可用（`FindByCertID` 返回连接错误）→ 验证返回 `Unavailable`（**Step 1 handler 层处理，不进入后续 CRL 检查**）。`TestVerifySignature_CRLRedisDown_MySQLOK` —— Redis 不可用但 MySQL 正常 → 验签成功（Step 2 MySQL status 是第一道防线）。`TestVerifySignature_CRLRedisMiss_MySQLRevoked` —— **关键场景**：预先签发并吊销 → 手动 `SREM ca:crl` 模拟 Redis flush → 验签 → `valid=false, reason=”certificate revoked”`（MySQL status 第一道防线正确拦截，不依赖 Redis） |
| 2 | 确认 FAIL | 测试失败（`VerifySignature` 未实现） |
| 3 | **GREEN** | 创建 `service.go`（`certificateService` struct 组合 `Store` + `Cache` + `*x509.Certificate` + `*rsa.PrivateKey`），实现 `VerifySignature(ctx, req) (*VerifySignatureResponse, error)`：<br>**Step 1 - 获取证书记录**：`store.FindByCertID(ctx, req.CertId)` → 不存在返回 `{valid: false, reason: “certificate not found”}`；**其他错误（MySQL 断连/超时）返回 `status.Error(codes.Unavailable, ...)`——fail-closed，绝不伪装成 `valid=false`**。从此步获得的 `CertRecord` 含 `status` / `publicKeyPem` / `serialNumber`。<br>**Step 2 - MySQL status 检查（第一道防线）**：`record.Status == “revoked”` → 直接返回 `{valid: false, reason: “certificate revoked”}`。MySQL 是权威数据源，此检查零额外查询。<br>**Step 3 - Redis CRL 二次确认（TOCTOU 窗口收窄）**：`cache.IsRevoked(ctx, record.SerialNumber)` → true 直接拒绝（并发竞态防御——T1 Step 1 取到 active 快照，T2 另一请求吊销，T3 Step 3 拦截）。若返回 (false, nil)（member 不存在）→ **不能据此放行**，依赖 Step 2 的 MySQL status。若返回 (false, err)（Redis 不可用）→ WARN `”crl check degraded to mysql”` + `ca_crl_fallback_total` 递增 + 降级到 MySQL status（Step 2 已确认非 revoked）。<br>**Step 4 - 验签**：直接解析 `record.PublicKeyPem` 为 `*rsa.PublicKey`（无 Redis 公钥缓存——Step 1 已查 MySQL，缓存零收益）→ `rsa.VerifyPKCS1v15(pubKey, crypto.SHA256, req.DocumentHash, req.Signature)` → 成功返回 `{valid: true}`，失败返回 `{valid: false, reason: “signature verification failed”}` |
| 4 | 确认 PASS | 所有测试通过（含验签 4 个 + fail-closed 3 个 = 7 个测试） |
| 5 | **IMPROVE** | 审查：确认 fail-closed 错误信息不含敏感数据（不暴露内网地址、数据库名）；确认 `ca_crl_fallback_total` 指标已注册且 Redis 降级时递增 |
| 6 | 确认 PASS | 全部测试通过，`go vet ./...` 无警告 |
| 7 | commit | `feat(ca-svc): gRPC VerifySignature 验签（含 fail-closed） — CA5` |

---

**CA6：审计日志**

> 需求：ca-svc 所有关键操作记录审计日志，格式 `[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | 编写 `service_test.go`：`TestAuditLog_IssueCertificate` —— 用 `zaptest.NewLogger` 创建测试 logger → 注入 service → 调用 IssueCertificate → 验证 logger 输出包含 `action=issue_cert`、`resource=cert:{cert_id}`、`result=success`。`TestAuditLog_RevokeCertificate` —— 验证 `action=revoke_cert`、`result=revoked`（对齐 ganfanon §5.3 示例）、`user_id` 为证书属主、`operator_id` 字段来自请求（可空）。`TestAuditLog_VerifySignature` —— 验证 `action=verify_sign`、`result=revoked`（吊销场景）或 `result=valid`（通过场景）或 `result=invalid`（签名不匹配场景） |
| 2 | 确认 FAIL | 测试失败（handler 内未记录审计日志） |
| 3 | **GREEN** | 在 `service.go` 三个 RPC handler 中添加审计日志调用：`IssueCertificate` → `action=issue_cert`、`resource=cert:{certID}`、`user_id` 来自 `req.UserId`；`RevokeCertificate` → `action=revoke_cert`、`resource=cert:{certID}`、`user_id` 为证书属主（`CertRecord.UserID`）、`operator_id` 作为附加 field 记录操作发起者（来自 `req.OperatorId`，上游自报身份，仅供追溯，见"安全边界"）；`VerifySignature` → `action=verify_sign`、`resource=cert:{certID}`、`user_id` 同样来自 `CertRecord.UserID`。使用 `pkg/logger` 的 `Audit` / `AuditWithFields` 辅助方法确保格式一致 |
| 4 | 确认 PASS | 审计日志测试全部通过 |
| 5 | **IMPROVE** | 审查：检查所有错误路径也记录审计日志（IssueCertificate 签发失败 → `result=failed`、RevokeCertificate 未找到 → `result=not_found`、VerifySignature fail-closed → `result=unavailable`）。确保日志中不含敏感数据（不记录完整证书 PEM、私钥） |
| 6 | 确认 PASS | 全部测试通过，覆盖率 >= 80% |
| 7 | commit | `feat(ca-svc): 审计日志 — CA6` |

---

#### 实施总览

| 编号 | 需求 | 文件产出 | 提交格式 |
|------|------|---------|----------|
| CA1 | DB 迁移 + Store + Cache | `migrations/000001_*.sql`, `migrations/000002_*.sql`, `store.go`, `store_test.go`, `cache.go`, `cache_test.go` | `feat(ca-svc): certificates + ca_root 表迁移 + Store 持久层 + Cache — CA1` |
| CA2 | CA 根证书 + 服务骨架 | `ca.go`, `ca_test.go`, `cmd/main.go`, `service.go`(骨架) | `feat(ca-svc): CA 根证书自签 + MySQL 权威源持久化 + gRPC 服务骨架 + 健康检查 — CA2` |
| CA3 | IssueCertificate gRPC | `service.go`(IssueCertificate), `service_test.go` | `feat(ca-svc): gRPC IssueCertificate 签发 X.509 证书 — CA3` |
| CA4 | RevokeCertificate gRPC | `service.go`(RevokeCertificate), `service_test.go` | `feat(ca-svc): gRPC RevokeCertificate 吊销证书（含 reason/operator_id） — CA4` |
| CA5 | VerifySignature gRPC（含 fail-closed） | `service.go`(VerifySignature), `service_test.go` | `feat(ca-svc): gRPC VerifySignature 验签（含 fail-closed） — CA5` |
| CA6 | 审计日志 | `service.go`(3 handler 加审计) | `feat(ca-svc): 审计日志 — CA6` |

#### 验证检查点

- [ ] `go test -race ./internal/...` 全部通过，无 data race
- [ ] `go test -cover ./internal/...` 覆盖率 >= 80%
- [ ] `go vet ./...` 无警告
- [ ] gRPC Health Checking Protocol 正常（`grpc_health_probe -addr=:8086` 返回 `SERVING`）
- [ ] 优雅关闭：`SIGTERM` 后 `GracefulStop()` 正常执行，defer 链释放 DB/Redis 连接 + healthCleanup 停止轮询 goroutine + tracerProvider.Shutdown 导出残余 span
- [ ] 关键安全测试：Redis flush 后（CRL Set 为空），已吊销证书验签仍被拒绝（MySQL status 是第一道防线）
- [ ] **重启回归**：杀掉进程（保留 MySQL/Redis 数据）→ 重启 ca-svc → 可正常 IssueCertificate（initCA 从 MySQL 解密恢复私钥）且根证书不变；并发启动 2 个实例根 CA 一致（INSERT IGNORE 判负方读回胜出者）
- [ ] 手动集成验证：启动 ca-svc + MySQL + Redis → 签发证书 → 吊销（reason 落库）→ 验签（吊销后拒绝）→ Redis 断连后 MySQL status fallback 正常 → MySQL 也断连后 fail-closed 拒绝（`Unavailable`）
- [ ] protovalidate 拦截器生效：非法 email / 超 4KB public_key_pem / 非 32 字节 document_hash → `InvalidArgument`（handler 未执行）
- [ ] Redis key 仅 `ca:crl`（Set），带 `ca:` 前缀，无 TTL；不存在 `ca:root:pem` / `ca:cert` 等其他 key
- [ ] 所有 SQL 参数化查询，无字符串拼接
- [ ] 审计日志格式符合 `[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]`（trace_id 来自 otelgrpc 注入的 span；revoke 含 operator_id 附加字段）
- [ ] CA 私钥明文不落盘（Redis、日志中不出现；MySQL 中仅为 AES-256-GCM 密文）
- [ ] `GET :9086/metrics` 可抓取且含 `ca_crl_fallback_total`；Jaeger 中可见 ca-svc span
- [ ] `go.mod` module path 正确，`go build ./cmd/...` 可编译
- [ ] 缓存层 `IsRevoked` 在 Redis 不可用时返回零值 + 错误，不 panic（降级到 MySQL status）

#### 完成标准

1. 3 个 gRPC 接口（IssueCertificate / VerifySignature / RevokeCertificate）全部实现并通过测试
2. CA 根证书启动时自动初始化：**MySQL `ca_root` 表为权威源**（证书 PEM + AES-256-GCM 加密私钥）；私钥明文仅存内存，不写 Redis；重启 / 多副本并发后根 CA 与签发能力均不丢失
3. 缓存边界正确——Redis 仅 `ca:crl`（CRL Set，TOCTOU 窗口收窄）；验签热路径无 `ca:cert` / `ca:root:pem` 缓存，`FindByCertID` 失败映射 `Unavailable`（fail-closed）
4. CRL 检查链路：`FindByCertID` 错误 → `Unavailable`；MySQL status（第一道防线）→ Redis SISMEMBER（TOCTOU 窗口收窄）→ fail-closed（两者均不可用时拒绝）
5. gRPC Health Checking Protocol 正常（MySQL + Redis 探活，K8s 兼容）
6. 审计日志覆盖所有 RPC handler（成功 + 错误路径），user_id 为证书属主，revoke 额外记录 operator_id
7. 代码覆盖率 >= 80%
8. 无 lint / vet 告警
9. 优雅关闭：SIGTERM → GracefulStop → defer 链释放资源（含 :9086 metrics 监听器）
10. gRPC server 具备 recovery + otelgrpc + protovalidate 拦截器；`:9086/metrics` 暴露 `ca_crl_fallback_total`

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
