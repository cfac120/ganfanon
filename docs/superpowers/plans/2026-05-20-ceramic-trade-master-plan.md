# CeramicTrade 实施计划

> **计划版本：** v1.1
> **日期：** 2026-05-20
> **关联方案：** `ganfanon.md` v2.6、`docs/adr/001-architecture-decisions.md`、`docs/adr/002-technical-decisions.md`
> **工作模式：** 师父带徒弟（讲解目标与原理 → 详细步骤 → 实现 → 审查 → 修改 → 确认通过）
> **任务展开：** Why → What → How → Steps
> **开发纪律：** TDD（先测试再实现）、小步提交、审查 Checklist
>
> **动态更新机制：** 本计划非一成不变。当前 Phase 的前 2-3 天工作详细展开；后续内容粗略。每完成一个 TDD 小功能后，按相同模式细化下一步计划。

---

## 目录

- [CeramicTrade 实施计划](#ceramictrade-实施计划)
  - [目录](#目录)
  - [总体 Phase 划分](#总体-phase-划分)
  - [Phase 1：基础设施搭建](#phase-1基础设施搭建)
    - [各模块依赖关系](#各模块依赖关系)
    - [1.1pkg/logger — 统一日志模块](#11pkglogger--统一日志模块)
      - [Why](#why)
      - [What](#what)
      - [How](#how)
      - [功能需求拆分](#功能需求拆分)
    - [1.2 pkg/config — 统一配置模块](#12-pkgconfig--统一配置模块)
      - [Why](#why-1)
      - [What](#what-1)
      - [How](#how-1)
      - [功能需求拆分](#功能需求拆分-1)
    - [1.3 pkg/errors — 统一错误码模块](#13-pkgerrors--统一错误码模块)
      - [Why](#why-2)
      - [What](#what-2)
      - [How](#how-2)
      - [功能需求拆分](#功能需求拆分-2)
    - [1.4 pkg/health — 健康检查端点](#14-pkghealth--健康检查端点)
      - [Why](#why-3)
      - [What](#what-3)
      - [How](#how-3)
      - [功能需求拆分](#功能需求拆分-3)
    - [1.5 pkg/jwtx — JWT 工具模块](#15-pkgjwtx--jwt-工具模块)
      - [Why](#why-4)
      - [What](#what-4)
      - [How](#how-4)
      - [功能需求拆分](#功能需求拆分-4)
    - [1.6 pkg/grpcx — gRPC 拦截器模块](#16-pkggrpcx--grpc-拦截器模块)
      - [Why](#why-5)
      - [What](#what-5)
      - [How](#how-5)
      - [功能需求拆分](#功能需求拆分-5)
    - [1.7 pkg/db — 数据库轻量封装](#17-pkgdb--数据库轻量封装)
      - [Why](#why-6)
      - [What](#what-6)
      - [How](#how-6)
      - [功能需求拆分](#功能需求拆分-6)
    - [1.8 pkg/middleware — HTTP 中间件](#18-pkgmiddleware--http-中间件)
      - [Why](#why-7)
      - [What](#what-7)
      - [功能需求拆分](#功能需求拆分-7)
    - [1.9 Proto 定义 + buf 配置](#19-proto-定义--buf-配置)
      - [Why](#why-8)
      - [What](#what-8)
      - [功能需求拆分](#功能需求拆分-8)
    - [1.10 Docker Compose 基础设施 ✅ 已完成](#110-docker-compose-基础设施--已完成)
      - [已完成内容](#已完成内容)
    - [1.11 Makefile 完善 + CI 骨架](#111-makefile-完善--ci-骨架)
      - [已完成](#已完成)
      - [待完成](#待完成)
  - [Phase 2：核心服务（无依赖服务）](#phase-2核心服务无依赖服务)
    - [2.1 user-svc — 用户与权限服务](#21-user-svc--用户与权限服务)
    - [2.2 product-svc — 产品服务](#22-product-svc--产品服务)
    - [2.3 ca-svc — 模拟 CA 证书服务](#23-ca-svc--模拟-ca-证书服务)
  - [Phase 3：业务服务（有依赖服务）](#phase-3业务服务有依赖服务)
    - [3.1 payment-svc — 模拟支付服务](#31-payment-svc--模拟支付服务)
    - [3.2 coupon-svc — 优惠券服务](#32-coupon-svc--优惠券服务)
    - [3.3 contract-svc — 合同与签章服务](#33-contract-svc--合同与签章服务)
    - [3.4 sourcing-svc — 采购寻源竞价服务](#34-sourcing-svc--采购寻源竞价服务)
    - [3.5 review-svc — 评价服务](#35-review-svc--评价服务)
    - [3.6 order-svc — 订单服务（编排核心）](#36-order-svc--订单服务编排核心)
  - [Phase 4：通信与网关](#phase-4通信与网关)
    - [4.1 notify-svc — 通知与实时通信服务](#41-notify-svc--通知与实时通信服务)
    - [4.2 gateway — API 网关](#42-gateway--api-网关)
  - [Phase 5：前端](#phase-5前端)
    - [5.1 客户 Web — 完整产品形态](#51-客户-web--完整产品形态)
    - [5.2 管理后台 Web — 功能优先](#52-管理后台-web--功能优先)
    - [5.3 供应商 Web — 功能优先](#53-供应商-web--功能优先)
  - [Phase 6：部署与运维](#phase-6部署与运维)

---

## 总体 Phase 划分

| Phase | 名称 | 内容概述 | 预估工作量 |
|-------|------|----------|-----------|
| 1 | 基础设施搭建 | pkg/ 公共模块（8 个）、Proto 定义、Docker Compose、CI 骨架 | 4-6 天 |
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
    ├──────────┬──────────┬──────────┐
    ▼          ▼          ▼          ▼
pkg/health  pkg/jwtx   pkg/grpcx  pkg/db
            │          (依赖       (依赖
            │           logger     config
            │           + errors)  + logger)
            │              │
            ▼              │
     pkg/middleware         │
     (依赖 jwtx             │
      + logger)             │
```

各模块并行度说明：
- 1.4 health / 1.5 jwtx / 1.6 grpcx / 1.7 db 都只需 logger + errors（或 config）就绪，可并行开发
- 1.8 middleware 依赖 jwtx，在 1.5 之后
- 1.9 proto 独立，无代码依赖，可与其他模块并行
- 1.11 CI 依赖 pkg/ 模块就绪才能跑测试

---

###  1.1pkg/logger — 统一日志模块

#### Why

日志是所有服务的基础需求。如果每个服务各自初始化 zap logger，会出现日志格式不一致、字段缺失、日志级别不统一的问题。`pkg/logger` 提供一个全项目统一的 zap logger 封装，11 个服务只需一行 `logger.New()` 即可获得标准化日志能力。

这是整个项目的第一块砖，因为它没有任何依赖，却是所有后续模块的基础。

#### What

封装 `go.uber.org/zap`，提供：
- 开发模式（console 格式，彩色输出）和生产模式（JSON 格式）切换
- 全局 Logger 实例（`*zap.Logger`），通过 `L()` 获取
- Sugar logger（`*zap.SugaredLogger`），通过 `S()` 获取（格式化字符串场景）
- 日志级别通过环境变量控制

产出：`pkg/logger/logger.go`、`pkg/logger/logger_test.go`

#### How

**知识点：**
- `zap.NewDevelopment()` vs `zap.NewProduction()` 的区别：dev 模式用 console encoder（人类可读），prod 模式用 JSON encoder（机器可解析，对接 Filebeat → ES）
- `zap.Logger` vs `zap.SugaredLogger`：Sugar 支持格式化字符串（`Infof`），但每次调用多做一次反射分配；普通 Logger 用结构化字段（`Info("msg", zap.String("key", "val"))`），性能更好。两者都有用，同时暴露
- 全局单例模式：包级别变量存储 logger 实例，`New()` 初始化，`L()` / `S()` 获取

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
- 描述：提供 `NewFromEnv()` 函数，从环境变量 `LOG_MODE` 读取模式，默认 `development`
- TDD 步骤：
  1. 编写测试：设置和清除环境变量，验证默认值和读取值
  2. 运行测试，确认 FAIL
  3. 实现 `NewFromEnv()`，用 `os.Getenv("LOG_MODE")` + 默认值
  4. 运行测试，确认 PASS
  5. 提交

**R1.1.6：logger 功能完善（Options 模式 + 文件输出 + 服务名 + 级别控制 + 双输出 + Sync）**

> **注意：** 原计划将以下功能拆为 R1.1.6～R1.1.10 五个独立需求，但实际它们共享同一个 `buildCore()` 函数，无法逐个独立实现并通过测试。现合并为一个需求块，一次 TDD 循环完成。

- 描述：将现有 `New(mode string)` / `NewFromEnv()` 重构为 functional options 模式，支持文件输出（含 lumberjack 轮转）、服务名注入、独立日志级别控制、开发模式双输出（console + 文件）、安全 Sync 关闭。`New()` 不再 panic，返回 cleanup 和 error

**Why（为什么这一步放在这里）**

R1.1.1～R1.1.5 实现了基本的日志初始化和全局访问，但存在 5 个缺口：(1) 日志只写 stderr，Filebeat 配置期望 `./logs/*.json` 文件；(2) 无日志轮转，生产环境磁盘会满；(3) 无法区分 11 个服务的日志来源；(4) 日志级别与 mode 硬绑定；(5) 无安全关闭机制，进程退出时缓冲日志丢失。这一步一次性补齐所有缺口。

**What（产出）**

重写 `pkg/logger/logger.go`，更新 `pkg/logger/logger_test.go`。引入 `gopkg.in/natefinch/lumberjack.v2` 依赖。

**How（设计原理）**

**1. Options 模式的工作原理**

每个 `WithXxx` 不直接操作 zap 的 Config，而是修改一个内部的 `options` 结构体，`New()` 根据其最终状态手动构建 zap core。为什么不直接用 `zap.NewDevelopment()` / `zap.NewProduction()`？因为这两个便捷函数输出目标写死 stderr、级别固定、无法注入额外字段。当需求超出它们的预设时，必须降到 `zapcore` 层手动拼装。

```
用户调用                      New() 内部
─────────                    ─────────────────────
WithMode("production")   →   改 o.mode
WithLogDir("./logs")     →   改 o.logDir
WithServiceName("svc")   →   改 o.serviceName
WithLevel("debug")       →   改 o.level
WithRotation(100,10,30)  →   改 o.maxSize/maxBackups/maxAge
                               │
                               ▼
                       options 完整状态（所有字段都有默认值，未被覆盖的字段保持默认）
                               │
                               ▼
                       buildCore(o) → 手动拼 zapcore.Core
                               │
                               ▼
                       zap.New(core, zap.Fields(...), zap.AddCaller(), ...) → *zap.Logger
                               │
                               ▼
                       存入包级别变量 ← L() / S() 返回
                       返回 (cleanup, error)
```

**2. buildCore() 内部逻辑**

```
buildCore 内部:
  1. 解析 level: 用户显式传入 → 用传入值; 未传入 → dev 默认 debug, prod 默认 info
  2. 创建 JSON encoder（dev 和 prod 的 encoder config 略有不同：dev 的 time format 更可读）
  3. 创建 lumberjack writer → 包装为 zapcore.WriteSyncer → 构建 fileCore
  4. 如果 mode=="development": 额外创建 console encoder + stderr writer → consoleCore
  5. dev: return zapcore.NewTee(fileCore, consoleCore)  // 双写
     prod: return fileCore                                // 仅文件
```

**3. 全局单例的保留**

`New()` 返回 `(func(), error)` 的同时，仍然将 logger 存入包级别变量。`L()` / `S()` 行为不变。各服务的使用模式：

```go
// main.go
func main() {
    cleanup, err := logger.New(
        logger.WithMode("production"),
        logger.WithServiceName("order-svc"),
    )
    if err != nil {
        fmt.Fprintf(os.Stderr, "logger init failed: %v\n", err)
        os.Exit(1)
    }
    defer cleanup()  // 退出时刷盘

    // 其他代码通过 logger.L() / logger.S() 访问，不需要传递
}
```

对于不想处理 error 的场景（如测试），提供便捷函数：
```go
cleanup := logger.MustNew(logger.WithMode("development"))
defer cleanup()
// MustNew 内部: cleanup, err := New(opts...); if err != nil { panic(err) }
```

**4. 双输出策略**

| mode | stderr | 文件 (`./logs/<service>.json`) |
|------|--------|-------------------------------|
| development | console encoder（彩色、人类可读） | JSON encoder（ndjson，供 Filebeat 采集） |
| production | 无（不写 stderr，避免容器日志膨胀） | JSON encoder |

**5. cleanup 安全性**

cleanup 内部用 `sync.Once` 包装 `logger.Sync()`，多次调用不 panic。Sync 失败时打印到 stderr（此时 logger 可能已关闭，无法用 logger 自身记录）。

**提供的 Option 函数**

| 函数 | 参数 | 默认值 | 说明 |
|------|------|--------|------|
| `WithMode` | `"development"` / `"production"` | `"development"` | 控制输出格式和目标 |
| `WithServiceName` | string | `"unknown"` | 注入 `"service"` 字段到每条日志 |
| `WithLogDir` | string | `"./logs"` | 日志文件目录 |
| `WithLevel` | `"debug"` / `"info"` / `"warn"` / `"error"` | mode 对应默认值 | 独立于 mode 的最低输出级别 |
| `WithRotation` | `(maxSizeMB, maxBackups, maxAgeDays int)` | `(100, 10, 30)` | lumberjack 轮转参数 |

**环境变量（NewFromEnv 读取）**

| 变量 | 用途 |
|------|------|
| `LOG_MODE` | "development" / "production" |
| `LOG_LEVEL` | "debug" / "info" / "warn" / "error" |
| `LOG_DIR` | 日志目录路径 |
| `SERVICE_NAME` | 服务名称 |

**设计决策**

- 不用 `zap.NewDevelopment()` / `zap.NewProduction()`，因为它们输出目标写死 stderr。降到 `zapcore.NewCore()` 手动构建
- lumberjack 轮转正确性不写测试（它有独立测试套件），只验证文件被创建且内容格式正确
- `options` 结构体不导出，`Option` 类型不导出（`func(*options)`），只导出 `WithXxx` 构造函数
- 无效 mode / level 返回 error，不静默回退（与 R1.1.3 的"无效回退到 dev"不同，那时没有 error 返回；现在有 error 通道，让调用方决定）

**TDD 步骤**

（所有测试先写好，一次性 FAIL；然后一次性实现，全部 PASS）

1. **编写全部测试（RED）：**
   - `TestNew_OptionsPattern`：验证 `New(WithMode("development"))` 返回非 nil cleanup + 无 error，`L()` / `S()` 可用
   - `TestNew_InvalidMode`：验证 `New(WithMode("invalid"))` 返回 error
   - `TestNew_DefaultOptions`：验证 `New()` 零参数使用默认值，功能正常
   - `TestNew_PanicsBeforeInit`：验证未调 `New()` 直接调 `L()` 时 panic
   - `TestNew_FileOutput`：用临时目录 + `WithLogDir` 初始化，写日志，验证文件存在且每行是合法 JSON（ndjson）
   - `TestNew_ServiceName`：验证 JSON 每行包含 `"service":"test-svc"`
   - `TestNew_LevelControl`：`WithLevel("error")` 验证 Debug
   - `TestNew_DualOutput`：dev 模式验证 stderr 有 console 格式输出 + 文件有 JSON；prod 模式验证 stderr 无输出 + 文件有 JSON
   - `TestNew_Cleanup`：验证 cleanup 多次调用不 panic
   - `TestNewFromEnv`：验证各环境变量正确映射到对应 Option（更新已有测试）
2. 运行测试，确认**全部 FAIL**
3. **一次性实现：** `options` 结构体 + `Option` 类型 + 5 个 `WithXxx` 函数 + `buildCore()` + `New()` + `MustNew()` + 重构 `NewFromEnv()`
4. 运行测试，确认**全部 PASS**
5. 运行 `go test -race -cover ./...`，验证覆盖率 ≥ 80%
6. 提交

---

**R1.1.7：FromContext(ctx) — context 感知 Logger（对应审查 C-1 + C-3）**

- 描述：提供 `FromContext(ctx context.Context) *zap.Logger`，自动从 context 提取 W3C trace_id/span_id 并注入到 logger。如果 ctx 中无 span，返回不带 trace 字段的普通 logger（优雅降级）

**Why（为什么这一步必须现在做）**

方案 §2.3 要求 zap → Filebeat → ES 的全链路追踪，§11.2 要求 Outbox worker 投递 Kafka 时注入 W3C trace header。当前 `L()` 返回的全局 logger 完全不知道 context 的存在。11 个服务 × 上百个调用点，每处手动 `zap.String("trace_id", ...)` 必然遗漏，导致分布式追踪断裂。

这一步是 C-1 和 C-3 的统一解法：让 logger 能感知 `context.Context`。

**What（产出）**

在 `logger.go` 中新增 `FromContext(ctx)` 函数，更新 `logger_test.go`。

**How（设计原理）**

```
FromContext(ctx) 内部流程:
  1. trace.SpanContextFromContext(ctx) 提取 OTel span context
  2. if !spanCtx.IsValid() → 返回 L()（无额外字段，优雅降级）
  3. if spanCtx.IsValid() → 返回 L().With(
       zap.String("trace_id", spanCtx.TraceID().String()),
       zap.String("span_id", spanCtx.SpanID().String()),
     )
```

要点：
- `zap.Logger.With()` 不复制 core，只追加字段，开销近乎为零
- `go.opentelemetry.io/otel/trace` 是 OTel Go SDK 的标准入口，span context 由 gRPC/HTTP 拦截器自动注入 ctx
- 不依赖 OTel SDK 的具体实现——只要 ctx 中有标准的 `trace.SpanContext` 即可
- 各服务使用姿势：`logger.FromContext(ctx).Info("order created")` — 一行调用，trace_id 自动到位

**TDD 步骤**

1. 编写测试：
   - `TestFromContext_WithValidSpan`：创建一个带 span 的 ctx，验证 `FromContext(ctx)` 返回的 logger 写出的 JSON 包含 `trace_id` 和 `span_id` 字段
   - `TestFromContext_NoSpan`：传入 `context.Background()`，验证返回的 logger 正常可用（不 panic，能正常写日志）
   - `TestFromContext_NilContext`：传入 nil（最坏情况），验证优雅降级不 panic
2. 运行测试，确认 **FAIL**
3. 实现 `FromContext()` 函数
4. 运行测试，确认 **PASS**
5. 提交

---

**R1.1.8：审计日志辅助方法（对应审查 C-2）**

- 描述：提供 `Audit(ctx, userID, action, resource, result string)` 函数，强制统一 9 个服务的审计日志格式

**Why（为什么这一步必须现在做）**

方案 §13.12 强制 9 个服务记录审计日志，格式 `[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]`。没有统一方法，9 个服务各自手写字段名，必然出现 `"action"` vs `"operation"`、`"user_id"` vs `"operator_id"` 的不一致，Elasticsearch 查询时字段名不统一直接导致无法跨服务检索。

**What（产出）**

新增 `pkg/logger/audit.go`、`pkg/logger/audit_test.go`。提供两个函数：

| 函数 | 级别 | 用途 |
|------|------|------|
| `Audit(ctx, userID, action, resource, result string)` | Info | 成功审计 |
| `AuditFailure(ctx, userID, action, resource, result string)` | Warn | 失败审计 |
| `AuditWithFields(ctx, userID, action, resource, result string, fields ...zap.Field)` | Info | 带额外结构化字段的审计（如被修改的具体值） |

**How（设计原理）**

```
Audit(ctx, "user-42", "sign_contract", "order:ORD-001", "signed") 内部:
  1. logger.FromContext(ctx) → 获得带 trace_id 的 logger
  2. logger.Info("audit",
       zap.String("user_id", userID),
       zap.String("action", action),
       zap.String("resource", resource),
       zap.String("result", result),
     )
  3. service 字段已在 logger 初始化时注入，自动附带
  
输出 JSON:
  {"level":"info","ts":...,"msg":"audit","service":"order-svc",
   "trace_id":"abc123","user_id":"user-42","action":"sign_contract",
   "resource":"order:ORD-001","result":"signed"}
```

审计日志字段名通过函数签名强制统一：调用方必须提供 5 个参数，不能随意命名。额外字段通过 `AuditWithFields` 变体提供，保持核心字段不变。

**TDD 步骤**

1. 编写测试：
   - `TestAudit_WritesAllFields`：调用 `Audit(ctx, "user-42", "login", "session", "success")`，验证 JSON 输出包含全部 5 个字段 + 自动注入的 `service` + `trace_id`，级别为 Info
   - `TestAuditFailure_UsesWarnLevel`：调用 `W(...)`，验证日志级别为 Warn
   - `TestAuditWithFields_ExtraFields`：调用带额外字段的版本，验证额外字段出现在 JSON 中
   - `TestAuditFields_NamingConsistency`：表驱动测试，验证所有审计日志使用的字段名始终是 `user_id`/`action`/`resource`/`result`（不是 `userId`/`operation` 等变体）
2. 运行测试，确认 **FAIL**
3. 实现 `audit.go`
4. 运行测试，确认 **PASS**
5. 提交

---

**R1.1.9：NewFromEnv 委托给 New()**

- 描述：重构 `NewFromEnv()`，消除与 `New()` 的代码重复。读取环境变量后转为 `WithXxx` 调用，委托给 `New()`

**Why（为什么这一步放在最后）**

`NewFromEnv` 和 `New` 各自独立构建 `LogOptions` + 调用 `buildCore` + `zap.New`。这是同一个逻辑写了两遍——后续任何对 logger 初始化的修改都必须改两处。R1.1.7/R1.1.8 的功能完成后，`NewFromEnv` 应退化为把环境变量翻译成 option 函数，然后交给 `New()`。

**What（产出）**

重构 `NewFromEnv()` 内部实现，不改变外部行为。现有测试 100% 通过即为成功。

**How（设计原理）**

```go
func NewFromEnv() (func(), error) {
    // ... 校验 SERVICE_NAME / LOG_MODE（同现在）
    
    opts := []WithOption{
        WithMode(mode),
        WithServiceName(service),
        WithLogDir(logDir),
    }
    if levelStr != "" {
        // 注意：WithLevel 内部会标记 levelSet=true
        // New() 检测到 levelSet 后不再用 defaultLevelForMode 覆盖
        opts = append(opts, WithLevel(levelStr))
    }
    // 轮转参数从 env 读取
    opts = append(opts,
        WithRotation(
            utils.GetEnvInt("LOG_MAX_SIZE_MB", 100),
            utils.GetEnvInt("LOG_MAX_BACKUPS", 10),
            utils.GetEnvInt("LOG_MAX_AGE_DAYS", 30),
        ),
    )
    
    return New(opts...)
}
```

这样当 `buildCore` / 初始化逻辑变化时，`New()` 和 `NewFromEnv()` 不再需要同步修改。

**TDD 步骤**

1. 先运行现有测试，确认全部通过（建立基线）
2. 重构 `NewFromEnv()` 实现
3. 再次运行测试，确认全部通过（行为不变）
4. 提交

---

#### Why

每个服务都需要加载配置（数据库连接、Redis 地址、Kafka broker、JWT 密钥等）。如果每个服务各自写 viper 初始化，会出现重复代码、配置项命名不一致、.env 文件解析不统一。`pkg/config` 提供统一的 viper 初始化封装。

这个模块依赖 logger（加载配置时需要记录日志），所以在 logger 之后实现。

#### What

封装 `github.com/spf13/viper`，提供：
- 自动读取 `.env` 文件（项目根目录）
- 自动绑定环境变量（`AUTOMATIC_ENV` 模式）
- 配置结构体定义（`type BaseConfig struct`），各服务嵌入或引用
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
  3. 调整加载顺序（先文件后 AutomaticEnv，利用 viper 的优先级机制）
  4. 运行测试，确认 PASS
  5. 提交

**R1.2.4：必需配置校验**
- 描述：提供 `Validate([]string{"DB_HOST", "REDIS_HOST", "KAFKA_BROKERS"})` 函数，缺失任一项则返回 error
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

REST API 错误格式在 `ganfanon.md` §13.2 中明确定义：`{"code": 40001, "message": "...", "trace_id": "..."}`。如果每个服务各自定义错误码，会出现码值冲突、格式不一致、缺失 trace_id 等问题。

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
- gRPC status code 映射：`AppError` 的 HTTP 状态 → gRPC Code 的对应关系（已在 `ganfanon.md` §13.2 中定义）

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
- 描述：提供 `HTTPStatus(code int) int` 函数，根据错误码范围返回 HTTP 状态码（40xxx → 400，50xxx → 500）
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

每个服务必须暴露 `GET /health` 和 `GET /ready`（`ganfanon.md` §13.1）。11 个服务各自实现同样的端点会造成重复代码。`pkg/health` 提供 Gin handler，服务只需一行注册。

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

### 1.6 pkg/grpcx — gRPC 拦截器模块

#### Why

order-svc 作为编排服务同步调用 4 个下游服务（payment-svc / contract-svc / coupon-svc / product-svc），需要统一的超时、重试、熔断机制。`ganfanon.md` §11.4 详细定义了弹性策略：超时 3s、重试最多 2 次（仅幂等操作）、每个下游独立熔断器（连续 5 次失败 → 熔断 30s）。如果各服务自行实现会导致行为不一致、熔断器状态分散。

`pkg/grpcx` 通过 gRPC 拦截器（洋葱模型）统一提供这三种弹性能力，各服务只需在创建 gRPC connection 时注册拦截器即可。

#### What

提供三个 gRPC UnaryClientInterceptor，按洋葱模型组合：

```
┌─────────────────────────────────┐
│      Timeout (最外层)            │  ← context.WithTimeout / deadline propagation
│  ┌───────────────────────────┐  │
│  │    Retry (中间层)          │  │  ← 仅幂等操作重试，最多 2 次
│  │  ┌─────────────────────┐  │  │
│  │  │ CircuitBreaker (内) │  │  │  ← 连续 5 次瞬态错误 → 熔断 30s
│  │  │  handler            │  │  │
│  │  └─────────────────────┘  │  │
│  └───────────────────────────┘  │
└─────────────────────────────────┘
```

- **Timeout**：最外层执行，设置 context 超时。嵌套调用通过 `context.Deadline()` 传播剩余时间预算（如 order→contract→ca 链：order 设 3s，contract 调 ca 前取 `time.Until(deadline)` 作为子超时）
- **Retry**：中间层，仅对幂等操作重试。支付/核销不重试（超时后通过幂等键查询结果）
- **CircuitBreaker**：最内层，连续计数模式（非滑动窗口）。每个下游服务独立熔断器实例，互不影响。计入熔断的错误：`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`。不计入：`InvalidArgument`/`NotFound`/`PermissionDenied`

产出：`pkg/grpcx/grpcx.go`、`pkg/grpcx/grpcx_test.go`

#### How

**知识点：**
- gRPC 拦截器签名：`func(ctx context.Context, method string, req, reply interface{}, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error`
- 洋葱模型：外层拦截器决定是否/何时调用内层，通过闭包嵌套组合。链式调用 `ChainUnaryClient(interceptors ...) grpc.UnaryClientInterceptor`
- 熔断器三段式状态机：Closed（正常计数）→ Open（拒绝请求）→ HalfOpen（放行一个探测请求，成功→Closed，失败→Open）
- 重试白名单：通过 gRPC method path 判断是否幂等（如 `/ceramic_trade.payment.v1.PaymentService/Pay` 不重试，`/ceramic_trade.product.v1.ProductService/GetProduct` 可重试）。由于调用方（order-svc）知道哪些调用是幂等的，拦截器通过 `ctx.Value` 或 grpc.CallOption 接收"是否可重试"标记
- 错误分类：对瞬态错误（`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`）和调用方错误（`InvalidArgument`/`NotFound`/`PermissionDenied`）区分处理

**设计要点：**
- 熔断器使用 `sync.Mutex` 保护状态，非原子操作但简单可靠（gRPC 拦截器是并发调用的）
- 超时拦截器检查 ctx 已有 deadline，若调用方已设超时则取 `min(existing, configured)`（deadline propagation）
- 重试拦截器在每次重试前检查 ctx 是否已取消，避免无意义重试

#### 功能需求拆分

**R1.6.1：超时拦截器**
- 描述：`TimeoutInterceptor(defaultTimeout time.Duration) grpc.UnaryClientInterceptor`，为没有 deadline 的 ctx 设置超时。若已有 deadline，取较短者
- TDD 步骤：
  1. 编写测试：mock invoker 记录 ctx deadline，验证超时被设置。两个场景：ctx 无 deadline（应设默认），ctx 已有更短 deadline（保留原值）
  2. 运行测试，确认 FAIL
  3. 实现 `TimeoutInterceptor()`，用 `context.WithTimeout` 和 `time.Until(deadline)` 判断
  4. 运行测试，确认 PASS
  5. 提交

**R1.6.2：错误分类辅助函数**
- 描述：`IsTransient(err error) bool` 判断 gRPC 错误是否瞬态（计入熔断计数）。返回 true 的 code：`Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted`
- TDD 步骤：
  1. 编写测试：对每种 gRPC status code 验证 `IsTransient()` 返回值是否正确
  2. 运行测试，确认 FAIL
  3. 实现 `IsTransient()`，用 `status.Code(err)` 判断
  4. 运行测试，确认 PASS
  5. 提交

**R1.6.3：熔断器拦截器（独立实例）**
- 描述：`NewCircuitBreaker(failThreshold int, openDuration time.Duration) grpc.UnaryClientInterceptor`。默认参数：连续 5 次失败 → 熔断 30s。每个下游应创建独立实例
- TDD 步骤：
  1. 编写测试：(a) mock invoker 连续 5 次返回 `Unavailable`，验证第 6 次直接返回 `ErrCircuitOpen`（不调用 invoker）；(b) 熔断 30s 后进入 HalfOpen，invoker 成功 → 恢复 Closed；(c) HalfOpen 时 invoker 失败 → 回到 Open
  2. 运行测试，确认 FAIL
  3. 实现状态机（Closed/Open/HalfOpen）+ 连续计数
  4. 运行测试，确认 PASS
  5. 提交

**R1.6.4：重试拦截器**
- 描述：`RetryInterceptor(maxRetries int) grpc.UnaryClientInterceptor`。仅当 ctx 标记了"可重试"时执行重试。重试间隔固定（如 100ms），每次重试前检查 ctx 是否取消
- TDD 步骤：
  1. 编写测试：(a) 标记可重试，invoker 前 2 次返回 Unavailable 第 3 次成功 → 验证最终成功且 invoker 被调用 3 次；(b) 未标记可重试，invoker 返回 Unavailable → 验证不重试；(c) ctx 已取消 → 不重试直接返回 ctx.Err()
  2. 运行测试，确认 FAIL
  3. 实现重试逻辑 + 从 ctx 读取可重试标记
  4. 运行测试，确认 PASS
  5. 提交

**R1.6.5：洋葱模型链式组合**
- 描述：`ChainUnaryClient(interceptors ...grpc.UnaryClientInterceptor) grpc.UnaryClientInterceptor`，按参数顺序从外到内组合
- TDD 步骤：
  1. 编写测试：组合超时+重试+熔断三个拦截器，验证执行顺序（外层先于内层被调用）。mock invoker 记录调用链，验证 Timeout 在最外层包裹 Retry，Retry 包裹 CircuitBreaker
  2. 运行测试，确认 FAIL
  3. 实现 `ChainUnaryClient()`，逆序遍历 interceptors 构建洋葱链
  4. 运行测试，确认 PASS
  5. 提交

**R1.6.6：可重试标记**
- 描述：`WithRetryable(ctx context.Context) context.Context` 在 ctx 上设置"允许重试"标记。未被标记的调用不会被 RetryInterceptor 重试
- TDD 步骤：
  1. 编写测试：使用 `WithRetryable(ctx)` 后验证 ctx 带有标记，未使用的 ctx 不带有
  2. 运行测试，确认 FAIL
  3. 实现基于 `context.WithValue` 的标记函数和 `isRetryable(ctx)` 检查函数
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.7 pkg/db — 数据库轻量封装

#### Why

项目采用 Go 标准库 `database/sql` 直接操作 MySQL（不引入 ORM，见 `ganfanon.md` §13.13 和 ADR-002 决策 7）。11 个服务每个都需要：创建 DB 连接（解析 DSN → 设置连接池 → ping 验证）、将 `*sql.Rows` 按列名映射到 struct（避免手动数 `rows.Scan(&a, &b, &c)` 的列顺序错误）。如果每个服务各自实现，会出现连接池参数不一致、Scan 样板代码重复。

`pkg/db` 提供两个核心能力：统一的 MySQL 连接工厂 + 基于 `db:` struct tag 的列名→字段映射 Scan。

#### What

- `NewMySQL(dsn string) (*sql.DB, error)` — 解析 DSN（从 `pkg/config` 的 `BaseConfig` 获取），创建连接并设置合理的池参数，ping 验证连通性
- `ScanRows(rows *sql.Rows, dest interface{}) error` — 读取 `*sql.Rows` 的列名，按 `db:` tag 映射到目标 struct slice
- `ScanRow(row *sql.Row, dest interface{}) error` — 单行版本

产出：`pkg/db/db.go`、`pkg/db/db_test.go`

#### How

**知识点：**
- 连接池参数：`SetMaxOpenConns(25)`（默认）、`SetMaxIdleConns(5)`、`SetConnMaxLifetime(5 * time.Minute)`、`SetConnMaxIdleTime(1 * time.Minute)`
- `*sql.Rows.Columns()` 返回列名列表，可通过反射将列名映射到 struct 的 `db:` tag
- `reflect` 基础用法：`reflect.TypeOf(dest).Elem().Elem()` 获取 slice 元素类型，`FieldByName` / `FieldByIndex` 查找字段，`Addr().Interface()` 获取 Scan 目标指针
- 不要过度抽象：`ScanRows` 解决的是列顺序样板代码问题（手动 Scan 需要按 SELECT 列顺序传入指针，列顺序改变时容易出错），不引入查询构建器

**设计要点：**
- `NewMySQL` 不做 DSN 拼接（DSN 由调用方从 config 获取后传入），保持职责单一
- `ScanRows` 不支持嵌套结构体和关联查询（YAGNI），只做平铺列→平铺 struct
- 如果某列在 struct 中找不到对应 `db:` tag，跳过该列（不报错，方便 SELECT * 场景）

#### 功能需求拆分

**R1.7.1：NewMySQL 创建连接**
- 描述：`NewMySQL(dsn string) (*sql.DB, error)` 创建 DB 连接，设置默认连接池参数，ping 验证。DSN 格式示例：`ceramic:ceramic-dev@tcp(localhost:3306)/user_db?parseTime=true&charset=utf8mb4`
- TDD 步骤：
  1. 编写（集成）测试：使用 `testcontainers-go` 启动 MySQL 容器，调用 `NewMySQL()` 验证返回非 nil 的 `*sql.DB` 且能 ping 通。单元测试验证无效 DSN 返回 error
  2. 运行测试，确认 FAIL
  3. 实现 `NewMySQL()`：`sql.Open("mysql", dsn)` → 设置连接池参数 → `db.Ping()`
  4. 运行测试，确认 PASS
  5. 提交

**R1.7.2：ScanRows 列名映射**
- 描述：`ScanRows(rows *sql.Rows, dest interface{}) error`，dest 为 `*[]*Struct` 类型。读取列名列表，按 struct 的 `db:` tag 映射，为每行创建新实例
- TDD 步骤：
  1. 编写测试：mock `*sql.Rows`（使用 `sqlmock` 库），定义测试 struct 带 `db:` tag，验证 ScanRows 正确填充字段。覆盖场景：列名完全匹配、列名多于 tag（跳过）、tag 无对应列（零值）、空结果集
  2. 运行测试，确认 FAIL
  3. 实现 `ScanRows()`：reflect 获取目标类型 → 读取 Columns() → 构建列索引到字段索引的映射表 → 遍历 rows 逐行 Scan
  4. 运行测试，确认 PASS
  5. 提交

**R1.7.3：ScanRow 单行映射**
- 描述：`ScanRow(row *sql.Row, dest interface{}) error`，dest 为 `*Struct`。单行版本，内部复用 ScanRows 逻辑
- TDD 步骤：
  1. 编写测试：同 R1.7.2 但针对单行场景，验证正确填充和 `sql.ErrNoRows` 传递
  2. 运行测试，确认 FAIL
  3. 实现 `ScanRow()`，内部将 `*sql.Row` 的 Scan 结果按列名映射
  4. 运行测试，确认 PASS
  5. 提交

---

### 1.8 pkg/middleware — HTTP 中间件

> **粗糙规划，将在 1.5-1.7 完成后细化。**

#### Why

gateway 需要对所有入站请求做速率限制（按 IP + 按用户角色），确保单个客户端不能压垮后端服务。限流逻辑不同于各服务业务逻辑，适合作为独立中间件在 `pkg/middleware/` 统一提供。

#### What

- 令牌桶限流器（基于 `golang.org/x/time/rate`），按 IP 和按用户角色两套限流策略
- Gin middleware：从请求中提取 IP/角色，检查限流状态，超限返回 429

产出：`pkg/middleware/ratelimit.go`、`pkg/middleware/ratelimit_test.go`

#### 功能需求拆分

| 编号 | 功能 | 描述 |
|------|------|------|
| R1.8.1 | IP 令牌桶限流 | 每 IP 每秒 N 个请求，超限返回 429 |
| R1.8.2 | 角色令牌桶限流 | 按用户角色（从 JWT claims 获取）做不同速率限制 |
| R1.8.3 | Gin 中间件集成 | `RateLimitMiddleware()` Gin handler，注册到路由即可 |

---

### 1.9 Proto 定义 + buf 配置

> **粗糙规划，将在 1.8 完成后细化。**

#### Why

gRPC 服务间通信需要共享 Protobuf 契约。项目采用集中式 proto 管理（`proto/` 根目录 + buf 编译），所有服务的 gRPC 代码从同一份 proto 生成。

#### What

- 配置 buf（`proto/buf.yaml`、`proto/buf.gen.yaml`）
- 定义共享 proto 消息（common/v1/common.proto）
- 定义首批核心服务的 gRPC 接口（user-svc、product-svc、ca-svc）

#### 功能需求拆分

| 编号 | 功能 | 描述 |
|------|------|------|
| R1.9.1 | buf 初始化 | 配置 `buf.yaml`（lint + breaking change 规则）、`buf.gen.yaml`（Go 代码生成参数） |
| R1.9.2 | common proto | 定义共享消息：`Pagination`（分页）、`Money`（金额+币种）、`Address`（地址） |
| R1.9.3 | user proto | 定义 user-svc gRPC 接口：`GetUser`、`ListUsers`、`GetSalesList` |
| R1.9.4 | product proto | 定义 product-svc gRPC 接口：`GetProduct`、`ListProducts`、`GetProductPrice` |
| R1.9.5 | ca proto | 定义 ca-svc gRPC 接口：`IssueCertificate`、`VerifySignature`、`RevokeCertificate` |
| R1.9.6 | Makefile proto target | `make proto` 一键生成所有代码 |

---

### 1.10 Docker Compose 基础设施 ✅ 已完成

> **完成于 2026-05-20（commit 88162c0）。**

#### 已完成内容

| 文件 | 状态 | 说明 |
|------|------|------|
| `docker-compose.infra.yml` | ✅ | 10 个容器：MySQL 8.4 / Redis 8.4 / Kafka 4.2 (KRaft) / MongoDB 8.0 / MinIO / Elasticsearch 9.3 / Filebeat 9.3 / Jaeger 2.17 / Prometheus 3.9 / Grafana 13.0。全部凭据从 `.env` 取值，双 Kafka listener（容器 `kafka:9092` / 主机 `localhost:9094`），所有常驻容器 `restart: unless-stopped` |
| `.env.example` | ✅ | 38 行，基础设施变量权威来源：MySQL / Redis / Kafka / MongoDB / MinIO / JWT |
| `scripts/init-databases.sql` | ✅ | MySQL 启动创建 9 个服务 Database（去 ca_db，补 contract_db） |
| `scripts/init-mongo.js` | ✅ | MongoDB 应用用户初始化（notify_db） |
| `scripts/init-minio.sh` | ✅ | MinIO Bucket 初始化（product-media / review-media / promotion-media） |
| `configs/prometheus.yml` | ✅ | 10 个服务抓取目标（含 contract-svc:8090） |
| `configs/filebeat.yml` | ✅ | zap ndjson → ES 日志采集管线 |
| `logs/.gitkeep` | ✅ | 服务日志共享目录（挂载到 Filebeat） |

---

### 1.11 Makefile 完善 + CI 骨架

> **部分完成。** Makefile 已有基础 target，CI 仅有 `.gitkeep` 占位。

#### 已完成

| 项目 | 文件 | 说明 |
|------|------|------|
| Go workspace | `go.work` | 已配置 11 服务 + pkg/ |
| 服务模块 | `services/*/go.mod` | 11 个服务独立 go.mod |
| pkg 模块 | `pkg/go.mod` | `module github.com/cfac120/ganfanon/pkg` |
| Makefile | `Makefile` | help / proto / lint / test / build / clean 六个 target |

#### 待完成

| 编号 | 功能 | 描述 |
|------|------|------|
| R1.11.1 | Makefile 补充 target | `migrate-up`（按序执行 11 服务迁移）、`migrate-down`、`docker-build`（构建所有服务镜像）、`docker-push`、`dev-up`（docker compose up infra + 所有服务） |
| R1.11.2 | CI 流水线 | `.github/workflows/ci.yml`：checkout → lint（golangci-lint + proto lint）→ test（`go test -race -cover ./...`，含 pkg/ + services/）→ docker build → push GHCR |
| R1.11.3 | CD 流水线 | `.github/workflows/cd.yml`：触发 ArgoCD 同步（初期可为占位，Phase 6 完善） |

---

## Phase 2：核心服务（无依赖服务）

> **粗糙规划。** 本 Phase 实现三个不依赖其他服务的独立服务。先行实现它们为 Phase 3 的 order-svc 等编排服务提供 gRPC 调用基础。每个服务的详细拆分将在 Phase 1 完成后按 TDD 模式展开。

### 2.1 user-svc — 用户与权限服务

**职责：** 用户注册登录、RBAC 角色权限、区域管理、销售自动分配引擎、供应商能力标签。数据库：MySQL（user_db）。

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

**职责：** 产品 CRUD、分类管理、区域定价、图片视频媒体、搜索。数据库：MySQL（product_db）。

**核心功能：**

| 编号 | 功能 | 描述 |
|------|------|------|
| R2.2.1 | 迁移脚本 | products 表、categories 表、region_prices 表、media 表 |
| R2.2.2 | 产品 CRUD | 创建/编辑/删除产品，产品状态（草稿/在售/下架） |
| R2.2.3 | 分类管理 | 多级分类树，分类与产品关联 |
| R2.2.4 | 区域定价 | 同一产品按区域设置不同价格，客户端按区域自动展示 |
| R2.2.5 | 媒体管理 | 产品图片/视频上传、MinIO 预签名 URL、缩略图生成 |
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

**职责：** 模拟支付（定金+尾款）、交易记录、退款、幂等键去重。数据库：MySQL（payment_db）+ Redis（幂等键缓存）。

**核心功能（概要）：** 支付接口（成功率 90%/10% 模拟）、幂等键 Redis 去重（TTL 24h）、交易记录存储、退款逻辑、定金/尾款状态追踪、gRPC 接口供 order-svc 调用。

### 3.2 coupon-svc — 优惠券服务

**职责：** 优惠券 CRUD、定时发放（Cron Job）、行为触发发放（消费 Kafka 用户行为事件）、下单核销验证。数据库：MySQL（coupon_db）+ Redis（核销去重）。

**核心功能（概要）：** 优惠券模板管理、定时发放任务（节日/黑五）、Kafka 消费用户注册/第 N 次下单事件、行为触发发放、下单核销（检查有效期/最低消费/区域）、核销回滚补偿、gRPC 接口供 order-svc 调用。

### 3.3 contract-svc — 合同与签章服务

**职责：** 合同模板渲染（HTML）、签章协调（调 ca-svc 验签）、签名数据存储、合同状态管理。数据库：MySQL（contract_db）。

**核心功能（概要）：** Go 模板渲染合同 HTML、合同生成 API、签章验证（调 ca-svc gRPC）、签名数据存储（含时间戳+IP）、合同状态机（草稿→已生成→已签章→已作废）、gRPC 接口供 order-svc 调用。PDF 渲染与签名可视化由浏览器端完成。

### 3.4 sourcing-svc — 采购寻源竞价服务

**职责：** 寻源发布、供应商匹配、报价收集与排序、竞价审批、供应商选定。数据库：MySQL（sourcing_db）。

**核心功能（概要）：** 消费 Kafka `order.confirmed` 事件自动生成采购需求单、按品类/质量标准匹配供应商、供应商报价收集中间表、超时自动截止、加权评分排序（价格 60%+交期 30%+历史质量 10%，MVP 历史质量默认满分）、竞价审批流程、供应商选定、补偿释放供应商、Kafka 事件发布（采购需求发布/报价截止/供应商选定）。

### 3.5 review-svc — 评价服务

**职责：** 评价 CRUD（图文+评分）、后台审核、问答。数据库：MySQL（review_db）。

**核心功能（概要）：** 图文评价+评分提交、消费 Kafka `order.completed` 记录购买资格、提交评价时本地查表验证、后台审核（通过/驳回）、问答功能。

### 3.6 order-svc — 订单服务（编排核心）

**职责：** 询盘/报价（含调价+审批）、下单、12 状态订单状态机、进度追踪、提单录入。作为编排服务，同步调用 payment / contract / coupon / product 四个下游 gRPC（通过 `pkg/grpcx` 弹性拦截器），发布 Kafka 事件，消费外部事件同步冗余字段。数据库：MySQL（order_db）。

**核心功能（概要）：**
- **询盘模块：** 客户提交询盘 → WebSocket 通知销售 → 销售生成报价（含调价累计控制：≤10% 直接生效，>10% 提交审批）
- **订单模块：** 下单（选优惠券+验证）、订单创建、产品名/客户名冗余字段存储
- **状态机：** 12 状态 `map[Status][]Status` 转换规则、涉及外部服务的转换先调外部成功再推进
- **编排调用：** 调 payment（支付）、coupon（核销）、contract（生成合同+签章验证）、product（查询价格），每个调用独立熔断器+超时（通过 `pkg/grpcx`）
- **提单模块：** 跟单员录入提单信息、提单关联订单
- **Kafka 事件：** 发布状态变更事件 → notify-svc 消费推送，消费 product/user 变更事件同步冗余字段
- **Outbox：** 本地事务（业务写入 + outbox INSERT），worker 投递 Kafka（含 W3C trace context 传播）

---

## Phase 4：通信与网关

> **最粗粒度。** 本 Phase 实现 API 网关和实时通信服务，连接所有后端服务与前端。

### 4.1 notify-svc — 通知与实时通信服务

**职责：** WebSocket 双向实时推送、邮件发送（含提单附件）、站内消息。存储：MongoDB（聊天记录+消息）+ Redis Pub/Sub（多副本路由）。

**核心功能（概要）：** WebSocket 连接管理（JWT 握手认证，通过 `pkg/jwtx`）、Redis Pub/Sub 多副本路由底板、客户-销售一对一聊天通道、Kafka 消费全部事件 → 推送至目标用户、站内消息 CRUD、邮件发送（SMTP + 提单 PDF 附件）、MongoDB 索引初始化。

### 4.2 gateway — API 网关

**职责：** JWT 鉴权、路由转发、限流（令牌桶，通过 `pkg/middleware`）、Dashboard 聚合（errgroup 并行 gRPC 调用）。REST 唯一 HTTP 入口。

**核心功能（概要）：** 路由表配置（URL → 后端服务 HTTP）、JWT 验证中间件（调 `pkg/jwtx`）、限流中间件（调 `pkg/middleware`）、请求转发（HTTP → 后端服务 HTTP）、Dashboard 聚合（并行 gRPC 调各服务统计接口，部分降级）、健康检查 + Prometheus metrics 暴露。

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
| K8s 基础清单 | Namespace、Service、Deployment、StatefulSet（MySQL/Redis/Kafka/MongoDB/MinIO） |
| Helm Chart | 参数化部署，环境区分（dev/staging/prod） |
| CI/CD | GitHub Actions CI（lint/test/build/push image）+ ArgoCD GitOps 同步 |
| 监控 | Prometheus 采集指标 + Grafana Dashboard（服务健康/延迟/错误率/业务指标） |
| 链路追踪 | OpenTelemetry SDK 集成各服务，Jaeger 展示调用链 |
| 日志收集 | Filebeat → Elasticsearch，Kibana 查询 |
| 备份 | Velero PVC 快照 + MySQL CronJob mysqldump |

---

*计划结束。下一步：从 Phase 1.1（pkg/logger）开始，按 TDD 模式逐功能实现。每完成一个小功能提交一次。*
