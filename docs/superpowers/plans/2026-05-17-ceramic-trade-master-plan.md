# CeramicTrade 实施计划

> **计划版本：** v1.0
> **日期：** 2026-05-17
> **关联方案：** `ganfanon.md` v2.4、`docs/adr/001-architecture-decisions.md`、`docs/adr/002-technical-decisions.md`
> **工作模式：** 师父带徒弟（讲解目标与原理 → 详细步骤 → 实现 → 审查 → 修改 → 确认通过）
> **任务展开：** Why → What → How → Steps
> **开发纪律：** TDD（先测试再实现）、小步提交、审查 Checklist
>
> **动态更新机制：** 本计划非一成不变。当前 Phase 的前 2-3 天工作详细展开；后续内容粗略。每完成一个 TDD 小功能后，按相同模式细化下一步计划。

---

## 目录

- [总体 Phase 划分](#总体-phase-划分)
- [Phase 1：基础设施搭建](#phase-1基础设施搭建)
  - [1.1 pkg/logger — 统一日志模块](#11-pkglogger--统一日志模块)
  - [1.2 pkg/config — 统一配置模块](#12-pkgconfig--统一配置模块)
  - [1.3 pkg/errors — 统一错误码模块](#13-pkgerrors--统一错误码模块)
  - [1.4 pkg/health — 健康检查端点](#14-pkghealth--健康检查端点)
  - [1.5 pkg/jwtx — JWT 工具模块](#15-pkgjwtx--jwt-工具模块)
  - [1.6 Proto 定义 + buf 配置](#16-proto-定义--buf-配置)
  - [1.7 Docker Compose 基础设施](#17-docker-compose-基础设施)
  - [1.8 Makefile 完善 + CI 骨架](#18-makefile-完善--ci-骨架)
- [Phase 2：核心服务（无依赖服务）](#phase-2核心服务无依赖服务)
- [Phase 3：业务服务（有依赖服务）](#phase-3业务服务有依赖服务)
- [Phase 4：通信与网关](#phase-4通信与网关)
- [Phase 5：前端](#phase-5前端)
- [Phase 6：部署与运维](#phase-6部署与运维)

---

## 总体 Phase 划分

| Phase | 名称 | 内容概述 | 预估工作量 |
|-------|------|----------|-----------|
| 1 | 基础设施搭建 | pkg/ 公共模块、Proto 定义、Docker Compose、CI 骨架 | 3-5 天 |
| 2 | 核心服务 | user-svc、product-svc、ca-svc（无外部服务依赖） | 8-12 天 |
| 3 | 业务服务 | payment-svc、coupon-svc、contract-svc、sourcing-svc、review-svc、order-svc | 15-20 天 |
| 4 | 通信与网关 | notify-svc（WebSocket）、gateway（路由+鉴权+聚合） | 5-7 天 |
| 5 | 前端 | 客户 Web、管理后台 Web、供应商 Web | 10-15 天 |
| 6 | 部署与运维 | K8s 清单、Helm Chart、监控、ArgoCD | 5-7 天 |

**依赖关系：** Phase 2 依赖 Phase 1（服务需要 pkg/ 模块才能启动）。Phase 3 依赖 Phase 2（order-svc 需调用 user/payment/coupon 等的 gRPC）。Phase 4 依赖 Phase 2-3（gateway 需路由到各服务，notify-svc 需消费 Kafka 事件）。Phase 5 依赖 Phase 1-4。Phase 6 贯穿全流程（每完成一个服务即可补充部署配置）。

---

## Phase 1：基础设施搭建

> **目标：** 建立所有 11 个微服务共用的基础设施层。没有这一步，后续任何服务都无法启动。
> **架构位置：** `pkg/` 目录为项目公共模块仓库，`proto/` 为 gRPC 契约集中管理。Docker Compose 提供本地开发环境。

### 各模块依赖关系

```
pkg/logger (无依赖，最先实现)
    │
    ▼
pkg/config (依赖 logger 打印配置加载日志)
    │
    ▼
pkg/errors (依赖 logger 记录错误)
    │
    ├──────────┬──────────┐
    ▼          ▼          ▼
pkg/health  pkg/jwtx   pkg/middleware (后续)
```

---

### 1.1 pkg/logger — 统一日志模块

#### Why

日志是所有服务的基础需求。如果每个服务各自初始化 zap logger，会出现日志格式不一致、字段缺失、日志级别不统一的问题。`pkg/logger` 提供一个全项目统一的 zap logger 封装，11 个服务只需一行 `logger.New()` 即可获得标准化日志能力。

这是整个项目的第一块砖，因为它没有任何依赖，却是所有后续模块的基础。

#### What

封装 `go.uber.org/zap`，提供：
- 开发模式（console 格式，彩色输出）和生产模式（JSON 格式）切换
- 全局 Logger 实例（`*zap.Logger`），通过 `L()` 获取
- Sugar logger（`*zap.SugaredLogger`），通过 `S()` 获取（格式化字符串场景）
- 日志级别通过环境变量控制

产出：`pkg/logger/logger.go` 的完整实现

#### How

**知识点：**
- `zap.NewDevelopment()` vs `zap.NewProduction()` 的区别：dev 模式用 console encoder（人类可读），prod 模式用 JSON encoder（机器可解析）
- `zap.Logger` vs `zap.SugaredLogger`：Sugar 支持格式化字符串（`Infof`），但每次调用多做一次反射分配；普通 Logger 用结构化字段（`Info("msg", zap.String("key", "val"))`），性能更好但调用稍繁琐。两者都有用，同时暴露
- 全局单例模式：包级别变量存储 logger 实例，`New()` 初始化，`L()` / `S()` 获取

**状态：** `pkg/logger/logger_test.go` 已存在。当前实现可能是初版或占位，需审查并完善。

#### 功能需求拆分

**R1.1.1：开发模式 Logger 初始化**
- 描述：调用 `New("development")` 返回 console 格式的 `*zap.Logger`，日志级别为 Debug，输出人类可读格式
- TDD 步骤：
  1. 编写测试：调用 `New("development")`，验证返回的 logger 非 nil，写入一条日志到 buffer 并检查格式
  2. 运行测试，确认 FAIL
  3. 实现 `New()` 函数，根据参数选择 `zap.NewDevelopment()` 或 `zap.NewProduction()`
  4. 运行测试，确认 PASS
  5. 提交

**R1.1.2：生产模式 Logger 初始化**
- 描述：调用 `New("production")` 返回 JSON 格式的 `*zap.Logger`
- TDD 步骤：
  1. 编写测试：调用 `New("production")`，验证输出为 JSON 格式
  2. 运行测试，确认 FAIL
  3. 在 `New()` 中添加 production 分支
  4. 运行测试，确认 PASS
  5. 提交

**R1.1.3：无效模式回退**
- 描述：传入无效模式字符串时，自动回退到 development 模式，并打印警告
- TDD 步骤：
  1. 编写测试：传入 `"invalid"`，验证回退到 dev 模式
  2. 运行测试，确认 FAIL
  3. 添加 default 分支处理
  4. 运行测试，确认 PASS
  5. 提交

**R1.1.4：全局单例 L() 和 S()**
- 描述：`New()` 将 logger 存入包级别变量，`L()` 返回 `*zap.Logger`，`S()` 返回 `*zap.SugaredLogger`
- TDD 步骤：
  1. 编写测试：调用 `New("development")`，然后验证 `L()` 和 `S()` 均非 nil
  2. 运行测试，确认 FAIL
  3. 添加包变量和访问函数
  4. 运行测试，确认 PASS
  5. 提交

**R1.1.5：从环境变量读取日志模式**
- 描述：提供一个便捷函数（如 `NewFromEnv()`），从环境变量 `LOG_MODE` 读取模式，默认 `development`
- TDD 步骤：
  1. 编写测试：设置和清除环境变量，验证默认值和读取值
  2. 运行测试，确认 FAIL
  3. 实现 `NewFromEnv()`，用 `os.Getenv("LOG_MODE")` + 默认值
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.2 pkg/config — 统一配置模块

#### Why

每个服务都需要加载配置（数据库连接、Redis 地址、Kafka broker、JWT 密钥等）。如果每个服务各自写 viper 初始化，会出现重复代码、配置项命名不一致、.env 文件解析不统一。`pkg/config` 提供统一的 viper 初始化封装。

这个模块依赖 logger（加载配置时需要记录日志），所以在 logger 之后实现。

#### What

封装 `github.com/spf13/viper`，提供：
- 自动读取 `.env` 文件（项目根目录）
- 自动绑定环境变量（`AUTOMATIC_ENV` 模式）
- 配置结构体定义（`type Config struct`），各服务嵌入或引用
- 必需的配置项校验（缺失关键配置时启动失败）

产出：`pkg/config/config.go`、`pkg/config/config_test.go`

#### How

**知识点：**
- viper 支持多种配置源：文件（`.env`、`.yaml`）、环境变量、远程配置中心。本项目使用 `.env` + 环境变量覆盖（本地开发用 `.env`，K8s 用环境变量注入）
- `viper.AutomaticEnv()` 自动将环境变量映射到配置项（`DB_HOST` → `viper.GetString("DB_HOST")`）
- 配置校验原则：服务启动时尽早失败（fail-fast），不要在运行到一半时才发现配置缺失

#### 功能需求拆分

**R1.2.1：加载 .env 文件**
- 描述：调用 `Load(".env")` 从指定路径加载 `.env` 文件
- TDD 步骤：
  1. 编写测试：创建临时 `.env` 文件写入测试数据，调用 `Load()` 后验证 `viper.GetString()` 能读到值
  2. 运行测试，确认 FAIL
  3. 实现 `Load()` 函数（viper.SetConfigFile + ReadInConfig）
  4. 运行测试，确认 PASS
  5. 提交

**R1.2.2：自动绑定环境变量**
- 描述：`Load()` 调用后，所有环境变量自动可用（如 `export DB_HOST=xxx` → `viper.GetString("DB_HOST")` 可获取）
- TDD 步骤：
  1. 编写测试：设置环境变量，调用 `Load()`，验证能读取
  2. 运行测试，确认 FAIL
  3. 在 `Load()` 中添加 `viper.AutomaticEnv()`
  4. 运行测试，确认 PASS
  5. 提交

**R1.2.3：环境变量覆盖 .env 文件**
- 描述：当 `.env` 和环境变量同时存在同名配置时，环境变量优先（K8s 注入覆盖本地默认值）
- TDD 步骤：
  1. 编写测试：`.env` 文件设 `DB_HOST=file_host`，环境变量设 `DB_HOST=env_host`，验证读取结果为 `env_host`
  2. 运行测试，确认 FAIL（如果优先级未处理）
  3. 调整加载顺序（先文件后 AutomaticEnv，或使用 viper 的优先级机制）
  4. 运行测试，确认 PASS
  5. 提交

**R1.2.4：必需配置校验**
- 描述：提供一个 `Validate([]string{"DB_HOST", "REDIS_HOST", "KAFKA_BROKERS"})` 函数，缺失任一项则返回 error
- TDD 步骤：
  1. 编写测试：传入包含缺失 key 的列表，验证返回 error
  2. 运行测试，确认 FAIL
  3. 实现 `Validate()` 函数，遍历 keys 检查 `viper.IsSet()`
  4. 运行测试，确认 PASS
  5. 提交

**R1.2.5：配置结构体定义（共享基础配置）**
- 描述：定义 `type BaseConfig struct` 包含所有服务的通用配置（DB、Redis、Kafka、JWT 等），提供 `UnmarshalBaseConfig()` 将 viper 内容解析为结构体
- TDD 步骤：
  1. 编写测试：设置环境变量，调用 `UnmarshalBaseConfig()`，验证结构体字段正确填充
  2. 运行测试，确认 FAIL
  3. 定义结构体和 unmarshal 函数
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.3 pkg/errors — 统一错误码模块

#### Why

REST API 错误格式在 `ganfanon.md` §14.2 中明确定义：`{"code": 40001, "message": "...", "trace_id": "..."}`。如果每个服务各自定义错误码，会出现码值冲突、格式不一致、缺失 trace_id 等问题。

这个模块依赖 logger（记录错误时需要），所以在 config 之后实现。

#### What

定义统一错误码枚举和标准错误响应结构体：
- 错误码分段（如 4xxxx 为客户端错误，5xxxx 为服务端错误）
- `type AppError struct` 包含 Code、Message、HTTP 状态码
- Gin middleware 函数：将 `AppError` 渲染为统一 JSON 格式，自动注入 trace_id
- gRPC interceptor 函数：将 `AppError` 映射为 gRPC status code

产出：`pkg/errors/errors.go`、`pkg/errors/errors_test.go`

#### How

**知识点：**
- Go 错误处理模式：`error` 接口 vs 自定义错误类型。本项目用自定义 `AppError` 承载业务错误码，普通 `error` 用于技术错误
- Gin middleware 模式：`func(c *gin.Context) { c.Next(); /* 后处理 */ }` — 在 handler 执行后检查是否有 error，有则渲染统一响应
- gRPC status code 映射：`AppError` 的 HTTP 状态 → gRPC Code 的对应关系（已在 `ganfanon.md` §14.2 中定义）

#### 功能需求拆分

**R1.3.1：AppError 类型定义**
- 描述：定义 `type AppError struct` 包含 Code（int）、Message（string）、HTTPStatus（int）
- TDD 步骤：
  1. 编写测试：创建 `AppError{Code: 40001, Message: "test"}`，验证 `.Error()` 方法返回格式化字符串
  2. 运行测试，确认 FAIL
  3. 定义结构体和 `Error()` 方法
  4. 运行测试，确认 PASS
  5. 提交

**R1.3.2：预定义错误码常量**
- 描述：定义常用错误码常量，按段分类（客户端 40000-40999，服务端 50000-50999）
- TDD 步骤：
  1. 编写测试：验证 `ErrInvalidParam.Code == 40001`、`ErrInternal.Code == 50000` 等
  2. 运行测试，确认 FAIL
  3. 定义错误码常量和对应的 `AppError` 变量
  4. 运行测试，确认 PASS
  5. 提交

**R1.3.3：错误码到 HTTP 状态码映射**
- 描述：提供一个 `HTTPStatus(code int) int` 函数，根据错误码范围返回 HTTP 状态码（40xxx → 400，50xxx → 500）
- TDD 步骤：
  1. 编写测试：验证各错误码映射到正确的 HTTP 状态
  2. 运行测试，确认 FAIL
  3. 实现映射函数
  4. 运行测试，确认 PASS
  5. 提交

**R1.3.4：统一 JSON 响应结构**
- 描述：定义 `type ErrorResponse struct { Code int; Message string; TraceID string }`，提供 `ToJSON() string` 方法
- TDD 步骤：
  1. 编写测试：创建 ErrorResponse 并调用 `ToJSON()`，验证 JSON 格式正确
  2. 运行测试，确认 FAIL
  3. 定义结构体和方法
  4. 运行测试，确认 PASS
  5. 提交

**R1.3.5：从 context 提取 trace_id**
- 描述：提供 `TraceIDFromCtx(ctx context.Context) string` 函数，从 OpenTelemetry span context 提取 trace_id
- TDD 步骤：
  1. 编写测试：创建带有 span context 的 ctx，验证能提取到 trace_id
  2. 运行测试，确认 FAIL
  3. 实现提取函数（使用 `go.opentelemetry.io/otel` 的 `trace.SpanContextFromContext`）
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.4 pkg/health — 健康检查端点

#### Why

每个服务必须暴露 `GET /health` 和 `GET /ready`（`ganfanon.md` §14.1）。11 个服务各自实现同样的端点会造成重复代码。`pkg/health` 提供 Gin handler，服务只需一行注册。

这个模块依赖 logger，可以在 logger 之后独立实现。

#### What

提供两个 Gin handler 函数：
- `HealthHandler()` — 始终返回 200（K8s livenessProbe）
- `ReadyHandler(deps ...Checker)` — 检查所有依赖连通性后返回 200 或 503（K8s readinessProbe）
- `type Checker interface { Check(ctx context.Context) error }` — 依赖检查接口，各服务实现它（MySQLChecker、RedisChecker、KafkaChecker）

产出：`pkg/health/health.go`、`pkg/health/health_test.go`

#### How

**知识点：**
- K8s liveness vs readiness 的区别：liveness 检查进程是否存活（简单返回 200），readiness 检查服务是否准备好接收流量（需检查 DB/Redis/Kafka 连接）
- 依赖检查超时：每个 Checker 应带超时 context，防止一个卡住的 DB 连接导致 readiness 永远不返回
- 接口隔离：`Checker` 接口让各服务按需注册不同的依赖检查

#### 功能需求拆分

**R1.4.1：HealthHandler 返回 200**
- 描述：`GET /health` 返回 `{"status": "ok"}` 和 200 状态码
- TDD 步骤：
  1. 编写测试：创建 Gin 测试 context，调用 `HealthHandler()`，验证状态码 200 和 JSON body
  2. 运行测试，确认 FAIL
  3. 实现 `HealthHandler()`
  4. 运行测试，确认 PASS
  5. 提交

**R1.4.2：ReadyHandler 全部通过返回 200**
- 描述：所有 Checker 返回 nil 时，`GET /ready` 返回 `{"status": "ready"}` 和 200
- TDD 步骤：
  1. 编写测试：传入一个 mock Checker（返回 nil），验证状态码 200
  2. 运行测试，确认 FAIL
  3. 实现 `ReadyHandler()` 和 `Checker` 接口
  4. 运行测试，确认 PASS
  5. 提交

**R1.4.3：ReadyHandler 任一失败返回 503**
- 描述：任一 Checker 返回 error 时，`GET /ready` 返回 `{"status": "not ready", "errors": [...]}` 和 503
- TDD 步骤：
  1. 编写测试：传入多个 Checker，其中一个返回 error，验证状态码 503 且 body 包含错误信息
  2. 运行测试，确认 FAIL
  3. 在 ReadyHandler 中添加失败判断和错误信息汇总逻辑
  4. 运行测试，确认 PASS
  5. 提交

**R1.4.4：Checker 超时控制**
- 描述：ReadyHandler 为每个 Checker 设置超时 context（如 2s），超时不阻塞整体返回
- TDD 步骤：
  1. 编写测试：传入一个长时间运行的 mock Checker，验证不会无限等待
  2. 运行测试，确认 FAIL
  3. 在 handler 中为每个 Checker 包装带超时的 context
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.5 pkg/jwtx — JWT 工具模块

#### Why

Gateway 需要在路由转发前验证 JWT，notify-svc 需要在 WebSocket 握手阶段验证 JWT（`ganfanon.md` §6.1）。两个服务各自实现 JWT 验证逻辑会导致密钥管理分散、token 解析不一致。

这个模块独立于前面的模块（只依赖 Go 标准库 + `github.com/golang-jwt/jwt`），可以在 health 之后实现。

#### What

提供：
- JWT access token 生成和验证（使用共享密钥 HS256，15 分钟有效期）
- JWT refresh token 生成和验证（7 天有效期）
- 从 token 中提取 `user_id` 和 `role` 的辅助函数
- Gin middleware：从 Authorization header 提取并验证 token

产出：`pkg/jwtx/jwtx.go`、`pkg/jwtx/jwtx_test.go`

#### How

**知识点：**
- JWT 三段式结构：Header.Payload.Signature — Payload 是 base64 编码的 JSON（未加密，只是编码！），敏感信息放在 token 中有泄露风险
- HS256（HMAC-SHA256）vs RS256：HS256 用同一个 secret 签发和验证（本项目用 HS256），RS256 用私钥签发公钥验证（本项目模拟 CA 另做）
- Claims 标准字段：`sub`（subject，存 user_id）、`exp`（过期时间）、`iat`（签发时间）、`jti`（唯一 ID 防重放）
- Token 生成时需要设置合理的过期时间，验证时需要检查 `exp`、`nbf` 等字段

#### 功能需求拆分

**R1.5.1：Access Token 生成**
- 描述：调用 `GenerateAccessToken(userID, role, secret)` 返回签名的 JWT 字符串，有效期 15 分钟
- TDD 步骤：
  1. 编写测试：生成 token，验证非空字符串，解析后验证 `user_id` 和 `role` 在 claims 中正确
  2. 运行测试，确认 FAIL
  3. 实现 `GenerateAccessToken()`，用 `jwt.NewWithClaims` + HS256
  4. 运行测试，确认 PASS
  5. 提交

**R1.5.2：Access Token 验证**
- 描述：调用 `ValidateAccessToken(tokenString, secret)` 返回 `*Claims` 或 error（过期/签名无效/格式错误给出不同 error 类型）
- TDD 步骤：
  1. 编写测试：验证有效 token、过期 token、错误签名的 token、空 token 各场景
  2. 运行测试，确认 FAIL
  3. 实现 `ValidateAccessToken()`，用 `jwt.ParseWithClaims`
  4. 运行测试，确认 PASS
  5. 提交

**R1.5.3：Refresh Token 生成与验证**
- 描述：`GenerateRefreshToken(userID, role, secret)`，有效期 7 天。`ValidateRefreshToken()` 同 access token 验证逻辑
- TDD 步骤：
  1. 编写测试：验证 refresh token 生成和验证，确认有效期差异（7 天 vs 15 分钟）
  2. 运行测试，确认 FAIL
  3. 实现生成和验证函数
  4. 运行测试，确认 PASS
  5. 提交

**R1.5.4：从 token 中提取字段的辅助函数**
- 描述：提供 `UserIDFromToken(tokenString, secret)` 和 `RoleFromToken(tokenString, secret)` 便捷函数
- TDD 步骤：
  1. 编写测试：生成含已知 user_id 的 token，验证辅助函数能正确提取
  2. 运行测试，确认 FAIL
  3. 实现辅助函数（内部调用 Validate 后返回对应字段）
  4. 运行测试，确认 PASS
  5. 提交

**R1.5.5：Gin JWT 中间件**
- 描述：`JWTAuthMiddleware(secret string) gin.HandlerFunc`，从 `Authorization: Bearer <token>` 提取 token，验证通过后设置 `user_id` 和 `role` 到 Gin context，验证失败返回 401
- TDD 步骤：
  1. 编写测试：用 Gin 测试框架创建带有效/无效/缺失 Authorization header 的请求，验证中间件行为
  2. 运行测试，确认 FAIL
  3. 实现中间件函数
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.6 Proto 定义 + buf 配置

> **以下部分为 Phase 1 后期内容，粒度较粗。将在 1.1-1.5 完成后细化。**

#### Why

gRPC 服务间通信需要共享 Protobuf 契约。项目采用集中式 proto 管理（`proto/` 根目录 + buf 编译），所有服务的 gRPC 代码从同一份 proto 生成。

#### What

- 配置 buf（`proto/buf.yaml`、`proto/buf.gen.yaml`）
- 定义共享 proto 消息（common/v1/common.proto）
- 定义首批核心服务的 gRPC 接口（user-svc、product-svc、ca-svc）

#### 功能需求拆分

| 编号 | 功能 | 描述 |
|------|------|------|
| R1.6.1 | buf 初始化 | 配置 `buf.yaml`（lint + breaking change 规则）、`buf.gen.yaml`（Go 代码生成参数） |
| R1.6.2 | common proto | 定义共享消息：`Pagination`（分页）、`Money`（金额+币种）、`Address`（地址） |
| R1.6.3 | user proto | 定义 user-svc gRPC 接口：`GetUser`、`ListUsers`、`GetSalesList` |
| R1.6.4 | product proto | 定义 product-svc gRPC 接口：`GetProduct`、`ListProducts`、`GetProductPrice` |
| R1.6.5 | ca proto | 定义 ca-svc gRPC 接口：`IssueCertificate`、`VerifySignature`、`RevokeCertificate` |
| R1.6.6 | Makefile proto target | `make proto` 一键生成所有代码 |

---

### 1.7 Docker Compose 基础设施

> **粗糙规划，将在 1.6 完成后细化。**

#### Why

本地开发需要运行 MySQL、Redis、Kafka、MongoDB 等基础设施。Docker Compose 提供一键启动/停止的能力。

#### What

- `docker-compose.infra.yml`：MySQL (3306)、Redis (6379)、Kafka KRaft 单节点 (9092)、MongoDB (27017)
- `docker-compose.yml`：编排所有 11 个微服务 + 基础设施
- `.env` 文件：共享环境变量（数据库密码、JWT secret、Kafka broker 地址等）

#### 功能需求拆分

| 编号 | 功能 | 描述 |
|------|------|------|
| R1.7.1 | docker-compose.infra.yml | 定义 4 个基础设施容器，配置端口映射、volume、健康检查 |
| R1.7.2 | .env 变量完善 | 补充完整的共享环境变量清单（基于 ganfanon.md 各节的要求） |
| R1.7.3 | docker-compose.yml | 11 个服务容器定义，依赖 infra，env_file 注入配置 |

---

### 1.8 Makefile 完善 + CI 骨架

> **粗糙规划，将在 1.7 完成后细化。**

#### Why

Makefile 是开发者日常操作的统一入口。CI 流水线确保每次提交的质量。

#### What

- Makefile：补充 test、lint、migrate-up、migrate-down、docker-build 等 target
- `.github/workflows/ci.yml`：lint → test → build 流水线
- 初期只对 `pkg/` 运行 test 和 lint（服务代码尚未实现）

---

## Phase 2：核心服务（无依赖服务）

> **粗糙规划。** 本 Phase 实现三个不依赖其他服务的独立服务。先行实现它们为 Phase 3 的 order-svc 等编排服务提供 gRPC 调用基础。每个服务的详细拆分将在 Phase 1 完成后按 TDD 模式展开。

### 2.1 user-svc — 用户与权限服务

**职责：** 用户注册登录、RBAC 角色权限、区域管理、销售自动分配引擎、供应商能力标签。数据库：MySQL（服务的独立 Database）。

**核心功能：**

| 编号 | 功能 | 描述 |
|------|------|------|
| R2.1.1 | 迁移脚本 | users 表、roles 表、user_roles 表、supplier_tags 表、regions 表 |
| R2.1.2 | 注册 | 邮箱+手机注册，密码 bcrypt 哈希，默认角色分配，销售绑定（手动/自动） |
| R2.1.3 | 登录 | 邮箱+密码验证，返回 access token + refresh token |
| R2.1.4 | Token 刷新与吊销 | refresh token 轮换机制，旧 token 复用检测与告警 |
| R2.1.5 | RBAC 权限中间件 | 角色定义（客户/销售/跟单/驻场监造/高级管理/供应商），权限校验 |
| R2.1.6 | 销售自动分配 | 负载因子+语言因子+业绩因子算法，注册时触发 |
| R2.1.7 | 供应商能力标签 | 标签 CRUD，按品类+质量标准维护 |
| R2.1.8 | gRPC 接口 | 供其他服务查询用户信息、验证权限、获取销售列表 |
| R2.1.9 | 审计日志 | 登录、注册、角色变更、权限变更、销售分配 |

### 2.2 product-svc — 产品服务

**职责：** 产品 CRUD、分类管理、区域定价、图片视频媒体、搜索。数据库：MySQL。

**核心功能：**

| 编号 | 功能 | 描述 |
|------|------|------|
| R2.2.1 | 迁移脚本 | products 表、categories 表、region_prices 表、media 表 |
| R2.2.2 | 产品 CRUD | 创建/编辑/删除产品，产品状态（草稿/在售/下架） |
| R2.2.3 | 分类管理 | 多级分类树，分类与产品关联 |
| R2.2.4 | 区域定价 | 同一产品按区域设置不同价格，客户端按区域自动展示 |
| R2.2.5 | 媒体管理 | 产品图片/视频上传、存储路径管理 |
| R2.2.6 | 搜索 | 产品名称+描述搜索，分类筛选，分页 |
| R2.2.7 | gRPC 接口 | 供 order-svc 查询产品信息、验证价格、同步产品名变更 |
| R2.2.8 | Kafka 事件 | 产品名变更事件 → order-svc 消费同步冗余字段 |

### 2.3 ca-svc — 模拟 CA 证书服务

**职责：** 模拟 CA 根证书、签发用户证书、签名验证、证书吊销。无数据库（证书对象存 Redis + 文件备份）。

**核心功能：**

| 编号 | 功能 | 描述 |
|------|------|------|
| R2.3.1 | CA 根证书初始化 | 启动时自签 CA 根证书（RSA 2048），存 Redis |
| R2.3.2 | 证书签发 | 接收用户公钥（PEM 格式），签发 X.509 证书，返回 cert_id + 证书 |
| R2.3.3 | 签名验证 | 接收 cert_id + document_hash + signature，用证书公钥验签 |
| R2.3.4 | 证书吊销 | 吊销证书存入 CRL（Redis Set），吊销后新签名请求返回 revoked |
| R2.3.5 | gRPC 接口 | 签发/验证/吊销，供 user-svc（注册时签发）和 contract-svc（签章时验证）调用 |
| R2.3.6 | Kafka 事件 | 证书吊销事件 → contract-svc 消费 |

---

## Phase 3：业务服务（有依赖服务）

> **最粗粒度。** 本 Phase 实现 6 个有服务间依赖的业务服务，以 order-svc 为核心编排层。所有服务依赖 Phase 2 的核心服务 gRPC 接口。每个服务的详细设计将在 Phase 2 完成后展开。

### 3.1 payment-svc — 模拟支付服务

**职责：** 模拟支付（定金+尾款）、交易记录、退款、幂等键去重。数据库：MySQL + Redis（幂等键缓存）。

**核心功能（概要）：** 支付接口（成功率 90%/10% 模拟）、幂等键 Redis 去重（TTL 24h）、交易记录存储、退款逻辑、定金/尾款状态追踪、gRPC 接口供 order-svc 调用。

### 3.2 coupon-svc — 优惠券服务

**职责：** 优惠券 CRUD、定时发放（Cron Job）、行为触发发放（消费 Kafka 用户行为事件）、下单核销验证。数据库：MySQL + Redis（核销去重）。

**核心功能（概要）：** 优惠券模板管理、定时发放任务（节日/黑五）、Kafka 消费用户注册/第 N 次下单事件、行为触发发放、下单核销（检查有效期/最低消费/区域）、核销回滚补偿、gRPC 接口供 order-svc 调用。

### 3.3 contract-svc — 合同与签章服务

**职责：** 合同模板渲染、PDF 生成、签章协调（调 ca-svc 验签）、签名图片叠加、合同状态管理。数据库：MySQL。

**核心功能（概要）：** HTML 模板 → PDF 渲染、合同生成 API、签章验证（调 ca-svc gRPC）、签名图片叠加到 PDF（含时间戳+IP）、合同状态机（草稿→已生成→已签章→已作废）、gRPC 接口供 order-svc 调用。

### 3.4 sourcing-svc — 采购寻源竞价服务

**职责：** 寻源发布、供应商匹配、报价收集与排序、竞价审批、供应商选定。数据库：MySQL。

**核心功能（概要）：** 自动生成采购需求单、按品类/质量标准匹配供应商、供应商报价收集中间表、超时自动截止、加权评分排序（价格 60%+交期 30%+历史质量 10%，MVP 历史质量默认满分）、竞价审批流程、供应商选定、补偿释放供应商、Kafka 事件发布（采购需求发布/报价截止/供应商选定）。

### 3.5 review-svc — 评价服务

**职责：** 评价 CRUD（图文+评分）、后台审核、问答。数据库：MySQL。

**核心功能（概要）：** 图文评价+评分提交、购买资格验证（调 order-svc 确认已购）、后台审核（通过/驳回）、问答功能、gRPC 接口供 order-svc 验证购买资格。

### 3.6 order-svc — 订单服务（编排核心）

**职责：** 询盘/报价（含调价+审批）、下单、12 状态订单状态机、进度追踪、提单录入。作为编排服务，同步调用 5 个下游 gRPC（payment/contract/coupon/sourcing/review），发布 Kafka 事件，消费外部事件同步冗余字段。数据库：MySQL。

**核心功能（概要）：**
- **询盘模块：** 客户提交询盘 → WebSocket 通知销售 → 销售生成报价（含调价累计控制：≤10% 直接生效，>10% 提交审批）
- **订单模块：** 下单（选优惠券+验证）、订单创建、产品名/客户名冗余字段存储
- **状态机：** 12 状态 `map[Status][]Status` 转换规则、涉及外部服务的转换先调外部成功再推进
- **编排调用：** 调 payment（支付）、coupon（核销）、contract（生成合同+签章验证）、sourcing（寻源）、review（购买验证），每个调用带独立熔断器+超时
- **提单模块：** 跟单员录入提单信息、提单关联订单
- **Kafka 事件：** 发布状态变更事件 → notify-svc 消费推送，消费 product/user 变更事件同步冗余字段
- **Outbox：** 本地事务（业务写入 + outbox INSERT），worker 投递 Kafka

---

## Phase 4：通信与网关

> **最粗粒度。** 本 Phase 实现 API 网关和实时通信服务，连接所有后端服务与前端。

### 4.1 notify-svc — 通知与实时通信服务

**职责：** WebSocket 双向实时推送、邮件发送（含提单附件）、站内消息。存储：MongoDB（聊天记录+消息）+ Redis Pub/Sub（多副本路由）。

**核心功能（概要）：** WebSocket 连接管理（JWT 握手认证）、Redis Pub/Sub 多副本路由底板、客户-销售一对一聊天通道、Kafka 消费全部事件 → 推送至目标用户、站内消息 CRUD、邮件发送（SMTP + 提单 PDF 附件）、MongoDB 索引初始化。

### 4.2 gateway — API 网关

**职责：** JWT 鉴权、路由转发、限流（令牌桶）、Dashboard 聚合（errgroup 并行 gRPC 调用）。REST 唯一 HTTP 入口。

**核心功能（概要）：** 路由表配置（URL → 后端服务）、JWT 验证中间件（调 `pkg/jwtx`）、请求转发（HTTP → 后端服务 HTTP）、令牌桶限流器（按 IP + 按用户角色，`pkg/middleware/`）、Dashboard 聚合（并行 gRPC 调各服务统计接口，部分降级）、健康检查 + Prometheus metrics 暴露。

---

## Phase 5：前端

> **最粗粒度。** 在所有后端服务就绪后进行。三个前端共享同一套 REST/WebSocket 后端接口。

### 5.1 客户 Web — 完整产品形态

**目标：** 功能齐全、视觉美观。涵盖：首页、产品列表/详情、在线客服（WebSocket）、询价车、下单/支付、合同签章（Web Crypto API）、我的订单/状态时间线、评价、消息中心。

### 5.2 管理后台 Web — 功能优先

**目标：** 清晰简洁、满足功能。涵盖：Dashboard、询盘管理、订单管理、采购寻源、审批中心、产品管理、客户管理、供应商管理、优惠券管理、评价审核、用户管理、审计日志。

### 5.3 供应商 Web — 功能优先

**目标：** 极简功能。涵盖：Dashboard、竞价单（待报价+填写报价/交期）、竞价记录、采购单、消息。

---

## Phase 6：部署与运维

> **最粗粒度。** 贯穿全流程，每完成一个服务即可补充其部署配置。

**内容概要：**

| 子项 | 描述 |
|------|------|
| K8s 基础清单 | Namespace、Service、Deployment、StatefulSet（MySQL/Redis/Kafka/MongoDB） |
| Helm Chart | 参数化部署，环境区分（dev/staging/prod） |
| CI/CD | GitHub Actions CI（lint/test/build/push image）+ ArgoCD GitOps 同步 |
| 监控 | Prometheus 采集指标 + Grafana Dashboard（服务健康/延迟/错误率/业务指标） |
| 链路追踪 | OpenTelemetry SDK 集成各服务，Jaeger 展示调用链 |
| 日志收集 | Filebeat → Elasticsearch，Kibana 查询 |
| 备份 | Velero PVC 快照 + MySQL CronJob mysqldump |

---

*计划结束。下一步：从 Phase 1.1（pkg/logger）开始，按 TDD 模式逐功能实现。每完成一个小功能提交一次。当前 pkg/logger 已有初步文件和测试，需要先审查现有代码质量，决定是继续完善还是重写。*
