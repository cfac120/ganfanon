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
    - [3.2 pkg/config — 统一配置](#32-pkgconfig--统一配置)
      - [讲解](#讲解)
      - [实施步骤](#实施步骤)
    - [3.3 pkg/apperr — 统一错误码](#33-pkgapperr--统一错误码)
      - [讲解](#讲解-1)
      - [实施步骤](#实施步骤-1)
    - [3.4 pkg/health — 健康检查](#34-pkghealth--健康检查)
    - [3.5 pkg/jwtx — JWT 工具](#35-pkgjwtx--jwt-工具)
    - [3.6 pkg/grpcx — gRPC 拦截器](#36-pkggrpcx--grpc-拦截器)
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

### 3.2 pkg/config — 统一配置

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

### 3.3 pkg/apperr — 统一错误码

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

### 3.4 pkg/health — 健康检查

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

### 3.5 pkg/jwtx — JWT 工具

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

### 3.6 pkg/grpcx — gRPC 拦截器

> 为 order-svc 等 gRPC 调用方提供洋葱模型弹性拦截器链（Timeout → Retry → CircuitBreaker），确保各服务按 ganfanon.md §11.4 规范统一处理超时/重试/熔断。

| 需求 | 实施要点 |
|------|---------|
| G1 TimeoutInterceptor | 默认 3s，关键操作 5s。无 deadline 时设置，有则取 `min(existing, configured)` |
| G2 deadline 传播 | 嵌套调用取 `time.Until(deadline)` |
| G3-G5 熔断器 | 连续 5 次瞬态失败 → 熔断 30s。Closed→Open→HalfOpen→Closed/Open。每下游独立实例 |
| G6-G7 熔断计入 | 仅瞬态错误（Unavailable/DeadlineExceeded/ResourceExhausted/Aborted）；不计入 InvalidArgument/NotFound/PermissionDenied |
| G8-G10 重试 | 最多 2 次，仅幂等操作，间隔 100ms，每次前检查 ctx |
| G11 ChainUnaryClient | 洋葱模型组合：Timeout(外)→Retry(中)→CircuitBreaker(内) |
| G12 WithRetryable | ctx 标记可重试 |

依赖：logger + errors（IsTransient 和 gRPC 错误映射）。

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

**实施顺序建议：** U1 → U5/U6（认证基础）→ U2/U4（注册+CA 集成）→ U3/U8（销售分配）→ U7（RBAC）→ U9/U15（供应商标签）→ U10/U14（gRPC）→ U12（Kafka Outbox）→ REST API(U16-U20) → U11（审计日志收尾）。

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
| CT3 | gRPC `CoordinateSignature` — 接收 cert_id/document_hash/signature → 调 ca-svc `VerifySignature` 验签 | GC8, §2.1 gRPC 弹性 |
| CT4 | 签名数据存储：时间戳 + IP | — |
| CT5 | 合同状态机：draft → generated → signed → voided | — |
| CT6 | gRPC `VoidContract`(不重试)：订单取消时标记作废 | §2.1 gRPC 弹性 |
| CT7 | 审计日志：合同生成/签章验证/签章叠加 | L14-L17 |
| CT8 | 签章重试幂等：以 `order_id` 去重，同一订单重复签章返回已有数据 | — |
| CT9 | Kafka(直接)：合同已生成(#5,含合同链接)/合同已签章(#6) → notify-svc | GC18, GC19 |

**实施顺序建议：** CT1 → CT5(状态机) → CT2(RenderContract) → CT3(CoordinateSignature，含 ca-svc 集成) → CT8(幂等) → CT4(签名存储) → CT6(VoidContract) → CT9(Kafka) → CT7(审计)。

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

**实施顺序建议：** O1(迁移+乐观锁) → OR1(状态机) → 询盘 INQ1-INQ12 → 下单 OR2-OR6 → AND 门 OR4/OR13 → 取消 OR7-OR8 → Kafka 事件 OR6/EV6-EV7(Outbox) → 履约 FF1-FF11 → 事件消费 EV1-EV5 → 扫描 EV8 → REST API OR11/INQ11/FF10 → gRPC OR10 → 审计 OR12/EV9。

---

### 4.10 notify-svc — 通知与实时通信

> WebSocket 实时推送 + SMTP 邮件 + 站内消息。MongoDB(聊天记录/消息) + Redis Pub/Sub(多副本路由)。消费全部 30 个 Kafka 通知事件，按 `target_user_ids` 路由推送。不反向查询其他服务。

**WebSocket（N1-N6）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| N1-N2 | WebSocket 端点 `GET /ws/chat?token=<JWT>`，握手 JWT 验证(pkg/jwtx 对称密钥) | J11 |
| N3 | 客户-销售一对一聊天：基于 sales_id 路由 | — |
| N4 | Redis Pub/Sub 多副本路由底板：全局频道+本地连接表检查 | GC17 |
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

**实施顺序建议：** N16-N17(MongoDB 初始化) → N1-N6(WebSocket 核心+认证+路由) → N7-N11(生命周期管理) → N12(事件消费框架) → N13-N15(路由规则) → N19-N20(邮件)。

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
