# CeramicTrade 项目实施计划 — 已完成模块

> **原始计划版本：** v2.0 (2026-06-12)
> **本文件：** 已完成的 pkg/ 共享包模块详细实施记录
> **主计划：** `2026-06-12-ceramic-trade-implementation-plan.md`（精简后的提纲）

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
     - [3.6 pkg/grpcx — gRPC 拦截器  ✅ 已完成](#36-pkggrpcx--gRPC-拦截器---已完成)
      - [讲解](#讲解-3)
      - [实施步骤](#实施步骤-3)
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
