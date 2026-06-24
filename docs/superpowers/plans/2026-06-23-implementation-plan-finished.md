# CeramicTrade 项目实施计划 — 已完成模块

> **原始计划版本：** v2.0 (2026-06-12)
> **本文件：** 已完成的 pkg/ 共享包模块详细实施记录
> **主计划：** `2026-06-12-ceramic-trade-implementation-plan.md`（精简后的提纲）

---

## 目录

- [三、共享包 pkg/](#三共享包-pkg)
  - [3.1 pkg/logger — 统一日志 ✅ 已完成](#31-pkglogger--统一日志--已完成)
  - [3.2 pkg/config — 统一配置 ✅ 已完成](#32-pkgconfig--统一配置--已完成)
  - [3.3 pkg/apperr — 统一错误码 ✅ 已完成](#33-pkgapperr--统一错误码--已完成)
  - [3.4 pkg/health — 健康检查 ✅ 已完成](#34-pkghealth--健康检查--已完成)
  - [3.5 pkg/jwtx — JWT 工具 ✅ 已完成](#35-pkgjwtx--jwt-工具--已完成)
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
