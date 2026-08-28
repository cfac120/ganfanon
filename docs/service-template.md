# 服务模板约定（Service Template）

user-svc 是本仓库第一个要素齐全的参考实现。后续服务（order-svc、product-svc、
sourcing-svc 等）以它为模板时，遵守本文约定。核心原则一句话：

> **服务无关的横切件一律从 pkg 取，不得复制；领域相关的代码留在服务 internal 内。**

## 1. 目录结构（照抄形态）

```
services/<name>-svc/
├── cmd/
│   ├── main.go            # 仅依赖组装与生命周期，步骤编号注释
│   ├── config.go          # 服务专项配置：集中声明的 svcConfig struct + loadSvcConfig
│   └── <job>/main.go      # 一次性 Job 用独立 binary（禁主 main 的 os.Args 分支）
├── internal/
│   ├── client/            # 出站调用（gRPC 客户端、SMTP 等）
│   ├── grpc/              # 内部 gRPC 服务端（protovalidate + ServiceAuth 白名单）
│   ├── handler/           # REST 薄壳：参数绑定 + 错误码映射，零业务逻辑
│   ├── model/             # 领域模型：不依赖本项目 service/store/handler 等上层包
│   ├── service/           # 业务规则与事务编排唯一所在层
│   └── store/             # 纯持久化（MySQL/Redis），零业务规则
├── migrations/            # DDL 迁移，与 model 结构体逐字段对齐
└── go.mod
```

## 2. 从 pkg 取（禁止自行复制）

| 能力 | 位置 | 用法 |
|---|---|---|
| REST 身份/角色门禁 | `pkg/middleware` | `AuthFromHeaders()` + `RequireRole(jwtx.RoleXxx...)`；身份读取用 `CtxUserID/CtxUserRole` |
| 角色词汇 | `pkg/jwtx/roles.go` | 单一事实源；禁散落硬编码 `"sales"` 等字符串 |
| 地域词汇 | `pkg/locale` | 国家码（ISO 3166-1 全集 249）/9 区域/语言（ISO 639-1 子集 13）；`ValidCountry`/`ValidRegionID(Int)`/`RegionName`/`ValidLanguage`，region_id 必须先按 int 值域校验（int8 截断防护） |
| 分页参数 | `pkg/middleware` | 列表查询 struct 内嵌 `PagingQuery`（GC23）；service 层 `db.Paginate` 归一化 |
| OTel 三件套 | `pkg/otelx` | `InitTracer` / `InitMeter` / `StartMetricsServer` |
| 探针 | `pkg/health` | REST `HealthHandler/ReadyHandler`，gRPC `RegisterGRPCHealth`；Kafka 不纳入 ready（GC1） |
| 错误映射 | `pkg/apperr` | `AppError` + `HTTPStatus` + `NewErrorResponse`；gRPC 侧 `ToGRPCError` |
| 事件投递 | `pkg/outbox` | 同事务 outbox 表 + worker + `NewDefaultSerializer(topic, EventTypeMap)` |
| 限流 | `pkg/middleware` | `RateLimitMiddleware` |
| 测试 helper | `pkg/testutil` | `JSONContext/QueryContext/ObserverLogger`；与服务存储耦合的 helper（sqlmock/redis hook）留服务内 |

## 3. main.go 形态

- **显式依赖组装，不上 DI 框架**（wire/fx）；构造参数 ≤4 用位置参数，更多用 Deps/Options struct。
- bootstrap 步骤编号注释（logger → config → otel → DB → Redis → clients → services → router/gRPC → metrics → outbox worker → listen/graceful）。
- 服务专项配置集中在 `cmd/config.go` 的 `svcConfig`，禁止 `viper.GetString` 散落 main。
- 关停顺序：主服务 graceful → outbox worker → **metrics 最后停**（关停窗口保留可观测性）。
- 一次性 Job（seed/迁移辅助）独立 `cmd/<job>/main.go` binary，与 Dockerfile/Makefile 同步构建。

## 4. 明确不做（防过度设计）

- **不拆 store 大接口**：单库单服务下 `store.Store` 聚合接口 + 测试内嵌覆写 mock 已验证可行；不为"接口越小越好"拆窄接口（成本大于收益）。
- **不拆 service 子包**：~15 文件以内单包最简；超规模再按域拆。
- **事件契约不 proto 化**：GC18 已定 JSON + outbox 标准信封；事件类型常量/payload 是产生方领域知识，留服务 `internal/service/event.go`。
- **model 不引服务内包**：可引用 pkg 基础包（如 jwtx 角色别名）；不依赖 service/store/handler。
- **handler 不手写分页/RBAC/错误映射**：一律走 pkg（见 §2）。

## 5. 新服务 checklist

1. `mkdir services/<name>-svc`，按 §1 建骨架，`go mod init`，加入 `go.work` 与 `go.work.sum`。
2. `cmd/main.go` 以 user-svc 为底稿替换依赖组装段；otelx/health/outbox 直接引用。
3. proto 契约先行（buf），gRPC server 挂 protovalidate + `grpcx.ServiceAuthInterceptor` 白名单。
4. 路由按端点声明 `middleware.RequireRole(jwtx.RoleXxx...)`（AD2 权限矩阵）。
5. migrations 与 model 结构体/InsertRow 零值跳过语义逐字段对齐。
6. 列表端点内嵌 `middleware.PagingQuery`；搜索参数 `escapeLike` 口径与 user-svc 一致。
7. 有 Kafka 事件：service 定义 `EventTypeMap` + payload 构造，事务内写 outbox（禁先发事件后落库）。
8. 单测：service 编排逻辑（mock store）+ handler 绑定/错误映射（mock svc）；横切件已由 pkg 测试覆盖，不重复测。
