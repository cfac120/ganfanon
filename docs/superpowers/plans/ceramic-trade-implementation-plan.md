# CeramicTrade 项目实施计划

> **计划版本：** v2.1
> **日期：** 2026-06-12（v2.1 修订 2026-08-11：§4.2 审查修复——注册 role 白名单防提权、OTP 失败回滚限频配额且不设公开 verify 端点、AssignRoleTx 替换语义、补 GetRoleByUserID、ReadyHandler checker 实例化、MarkUsedIfAbsent 占位 value、销售换绑 GC8 归属校验、供应商标签端点统一 /admin 前缀；修订 2026-08-12：§4.2 审查修复——PR13 "8 区域"→"9 区域"、DDL created_at/updated_at 显式 DEFAULT、补 seed-admin 非法 country/region 测试、员工创建加密码强度校验、声明 must_change_password 仅前端强制的已知限制；修订 2026-08-14：§4.2 审查修复——供应商能力标签口径补全（quality_standard 改 6 值可比较枚举 TINYINT UNSIGNED、管理员后台维护注册不采集、Upsert 唯一写入入口 created 分流审计、标签端点改 3 端点按 category 定位、sourcing 匹配 quality_standard ≥ 要求）、BindSales 换绑权限收窄为仅 admin/senior_admin（销售无权换绑含本人名下客户）、姓名链路补全（注册姓名必填 name NOT NULL、改名端点仅本人+规格补全、U18 编辑 name 变更同事务发 UserNameChanged；修订 2026-08-21：单角色模型简化——删 roles/user_roles 两表，users.role 列直存角色名（store 删 GetRoleByUserID/AssignRoleTx、新增 UpdateRoleTx，登录免一次角色查询，见 requirements.md U1）；修订 2026-08-23：§4.2 审查修复——供应商步（标签/审核 service 方法增 operatorID 参数、标签操作供应商存在性/角色预检 404、审核事务内按 pending_review 条件更新防并发重复审核（store 补 UpdateStatusTx 带 fromStatus 参数，未命中 409）、store 补 GetSupplierTagsTx/UpdateStatusTx 事务变体，见 requirements.md U9/U20）；修订 2026-08-23：快照口径——订单冗余名称列（product_name/customer_name/sales_name）改下单时一次性快照，order-svc 不再消费 user.name.changed/product.name.changed（EV3/EV4 消费删除），改名事件保留为审计账（见 ganfanon.md S4/S5）；修订 2026-08-25：§4.2 handler 层依赖注入定为 Handler 结构体模式——每 handler 文件一结构体持有消费方窄接口 service 依赖，NewRouter 改 Deps 结构体传参（gin.Engine 无 DI，“注入”即构造函数参数），h2c 分流独立为 NewServer，端点矩阵 handler 列改 Struct.Method，TestRoutes_RequireRoleMatrix 移至 auth 步随路由逐步扩展；h2c 由 http.Server.Protocols.UnencryptedHTTP2 原生开启——golang.org/x/net/http2/h2c 已废弃））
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
    - [3.6 pkg/grpcx — gRPC 拦截器 ✅ 已完成](#36-pkggrpcx--grpc-拦截器--已完成)
    - [3.7 pkg/db — 数据库封装 ✅ 已完成](#37-pkgdb--数据库封装--已完成)
    - [3.8 pkg/middleware — HTTP 中间件 ✅ 已完成](#38-pkgmiddleware--http-中间件--已完成)
    - [3.9 proto/ — Proto 定义 ✅ 已完成](#39-proto--proto-定义--已完成)
    - [3.10 pkg/outbox — Outbox Worker 框架 ✅ 已完成](#310-pkgoutbox--outbox-worker-框架--已完成)
    - [3.11 Makefile + CI 骨架 ✅ 已完成](#311-makefile--ci-骨架--已完成)
    - [3.12 docker-compose.infra.yml ✅ 已完成](#312-docker-composeinfrayml--已完成)
    - [4.1 ca-svc — 模拟 CA ✅ 已完成](#41-ca-svc--模拟-ca--已完成)
    - [4.2 user-svc — 用户与权限](#42-user-svc--用户与权限)
      - [讲解](#讲解)
      - [实施步骤](#实施步骤)
      - [实施总览](#实施总览)
      - [验证检查点](#验证检查点)
      - [完成标准](#完成标准)
    - [4.3 product-svc — 产品](#43-product-svc--产品)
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
    - [6.2 客户 Web（CL1-CL58）](#62-客户-webcl1-cl58)
    - [6.3 管理后台 Web（AD1-AD72）](#63-管理后台-webad1-ad72)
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

Phase 2: 无外部依赖的核心服务
  ca-svc（零服务依赖，最先完成）
  user-svc（→ ca-svc gRPC，注册时 Saga 编排，U2/U4 集成测试需 ca-svc 先行）/ product-svc（可并行）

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
| L1-L17 | ✅ | 全部 17 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/logger/` (4 文件)。覆盖率 74.4%。

---

### 3.2 pkg/config — 统一配置 ✅ 已完成

> 统一的 viper 封装：.env 加载、环境变量覆盖、fail-fast 校验、BaseConfig 结构体（DB/Redis/Kafka/JWT/MinIO）。

| 需求 | 状态 | 要点 |
|------|------|------|
| C1-C7 | ✅ | 全部 7 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/config/`。

### 3.3 pkg/apperr — 统一错误码 ✅ 已完成

> AppError 结构体、预定义错误码（40000-50999）、HTTP 状态映射、ErrorResponse JSON、gRPC 错误码映射 + IsTransient 瞬态判断。

| 需求 | 状态 | 要点 |
|------|------|------|
| E1-E8 | ✅ | 全部 8 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/apperr/`。

### 3.4 pkg/health — 健康检查 ✅ 已完成

> HealthHandler + ReadyHandler、Checker/NamedChecker 接口、内置 MySQL/Redis/Kafka Checker、gRPC Health Checking Protocol（动态 SERVING/NOT_SERVING 切换）。

| 需求 | 状态 | 要点 |
|------|------|------|
| H1-H6 | ✅ | 全部 6 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/health/`。

### 3.5 pkg/jwtx — JWT 工具 ✅ 已完成

> JWT 签发/验证（HS256，access 15min / refresh 7d）、JWTAuthMiddleware、Refresh Token Rotation + 复用检测（WARN + Prometheus 计数器）+ 异常阈值吊销（5min 内 >3 次 → RevokeAll）。J0 密钥注入约定（统一从 `viper.GetString("jwt.secret")` 读取）。

| 需求 | 状态 | 要点 |
|------|------|------|
| J0-J10 | ✅ | 全部 11 项完成（详见 `Finished-Plan-07-03.md`） |

**已知限制：** `AnomalyDetector` 进程内计数，K8s 多副本下统计可能不准确。MVP 接受，后期考虑 Redis 共享计数。

**文件：** `pkg/jwtx/` (jwt.go + middleware.go + rotation.go + anomaly.go + metrics.go + 测试)。

### 3.6 pkg/grpcx — gRPC 拦截器 ✅ 已完成

> gRPC 客户端弹性拦截器（洋葱模型）：TimeoutInterceptor（min deadline 传播）、CircuitBreaker（Closed→Open→HalfOpen 状态机 + 单探测闸门 + 防传染）、RetryInterceptor（WithRetryable 标记 + 抖动退避 + 错误过滤）、ChainUnaryClient 组合入口、Prometheus 指标。

| 需求 | 状态 | 要点 |
|------|------|------|
| G1-G12 | ✅ | 全部 12 项完成（详见 `Finished-Plan-07-03.md`） |

**关键设计决策：**
- **防熔断器传染（C-8）**：`ErrCircuitOpen` 保持 sentinel error 原样在拦截器间传递，外层 CB 通过 `errors.Is` 识别后不调 `RecordFailure`（GRPCStatus 仍返回 `Unavailable` 供外部消费者识别）
- **防 4xx 清零 failCount（C-3）**：`RecordNonTransientFailure()` 在 Closed 状态下 noop（不增不减），避免攻击者持续 4xx 重置计数器
- **重试抖动（G10）**：100ms ± 50ms 随机抖动防 thundering herd

**文件：** `pkg/grpcx/` (timeout.go + circuitbreaker.go + retry.go + chain.go + metrics.go + 测试)。覆盖率 93.2%。

**调用方连接管理约束已分散到各服务需求章节**（4.1 user-svc / 4.6 contract-svc / 4.9 order-svc / 4.10 notify-svc / 五 Gateway），各服务按各自下游服务列表建立独立连接。


---

### 3.7 pkg/db — 数据库封装 ✅ 已完成

> `database/sql` 轻量封装：MySQL 连接池工厂（DSN 脱敏 + ping 探活）、泛型 Scan 系列（`db:` tag 列名映射）、分页参数标准化、IN 子句安全展开、反射生成 INSERT、事务辅助（panic-safe）、乐观锁更新。不引入 ORM。

| 需求 | 状态 | 要点 |
|------|------|------|
| D1-D9 | ✅ | 全部 12 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/db/` (helper.go + insert.go + mysql.go + scan.go + 测试) + `pkg/db/dbtest/` (verify.go + 测试)。覆盖率 90.8%。

---

### 3.8 pkg/middleware — HTTP 中间件 ✅ 已完成

> IP + 角色双层令牌桶限流 Gin handler。`sync.Map`（IP 维度）+ `RWMutex+map`（角色维度）。Functional Options 配置、过期清理、审计日志集成。

| 需求 | 状态 | 要点 |
|------|------|------|
| M1-M3 | ✅ | 全部 3 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/middleware/ratelimit.go` (285 行) + 测试 2 文件 (687 行)。

---

### 3.9 proto/ — Proto 定义 ✅ 已完成

> 集中管理所有 gRPC 服务的 Protobuf 契约，通过 buf 编译生成 Go 代码，确保服务间通信契约一致。

| 需求 | 状态 | 要点 |
|------|------|------|
| P1-P13 | ✅ | 全部 13 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：**

| 产出 | 说明 |
|------|------|
| `proto/buf.yaml` | Buf lint + breaking change 检测配置（已完成） |
| `proto/buf.gen.yaml` | Go 代码生成配置（已完成） |
| `proto/common/v1/common.proto` | 共享消息：Pagination / Money / Address |
| `proto/user/v1/user.proto` | user-svc gRPC 服务定义（2 个 RPC） |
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

> **请求消息校验口径（全局）**：所有含 RPC 的 proto（user/ca/product/order/payment/coupon/contract/sourcing）的请求消息均已补齐 buf.validate 注解（ID/幂等键 min_len、金额 Money required、枚举 defined_only、top_n gte=0、合同渲染必备字段 required、signer_ip 格式等；review/notify 无 RPC 不适用）。各服务 gRPC server 装配 protovalidate 拦截器即生效，后续各服务章节写拦截器链时不需再补注解。**例外：common.proto Pagination 不加注解**——proto3 标量无 presence，protovalidate 对零值也执行规则，gte 约束会把“未设置（0）走默认值钳制”的合法语义误拒；page/page_size 边界校验由各服务 Go 代码完成（上限返 400/InvalidArgument，GC23）。

---

### 3.10 pkg/outbox — Outbox Worker 框架 ✅ 已完成

> 为 4 个 Outbox 服务（order/product/user/sourcing）提供通用 Worker 框架，封装轮询→Kafka 投递→重试→死信完整链路。各服务仅实现事件序列化接口和表名配置。消费端幂等去重和重试工具同在本包提供。

| 需求 | 状态 | 要点 |
|------|------|------|
| OB1-OB8 | ✅ | 全部 12 步完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `pkg/outbox/` (types.go + config.go + ddl.go + worker.go + retry.go + deadletter.go + tracing.go + consumer.go + metrics.go + doc.go)。

**关键设计决策：**
- **at-least-once 语义**：poll 不加行锁，通过 Kafka idempotent producer + markPublished 乐观锁 + 消费端幂等三层兜底
- **双轨制命名**：DB `event_type` 列 PascalCase，Kafka header dot.case，DefaultSerializer 内映射
- **W3C Trace 传播**：`TraceContextFromCtx` → outbox 表 → `InjectTraceHeaders` → Kafka → `ContextFromTraceHeaders` 恢复
- **消费端幂等**：`ProcessedEvents` 表 `event_id` PK 去重 + `RetryWithBackoff` 指数退避重试（上限 30s/5 次）
- **死信**：事务内 `INSERT INTO outbox_dead_letter` + `DELETE FROM outbox`，防止 crash 数据丢失

---
### 3.11 Makefile + CI 骨架 ✅ 已完成

> 项目级构建/测试/部署命令入口和 GitHub Actions CI 流水线。

| 需求 | 状态 | 要点 |
|------|------|------|
| CI1-CI4 | ✅ | 全部完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `Makefile` (11 目标) + `.github/workflows/ci.yml` (255 行, 6 job) + `services/*/Dockerfile` (11 个)。

---

### 3.12 docker-compose.infra.yml ✅ 已完成

> 已完成（commit 88162c0）。提供本地开发基础设施：MySQL/Redis/Kafka/MongoDB/MinIO/ES/Filebeat/Jaeger/Prometheus/Grafana 共 10 个容器。作为后续所有服务本地开发的依赖基础。

---


### 4.1 ca-svc — 模拟 CA ✅ 已完成

> 纯 gRPC 服务。自签 CA 根证书、签发 X.509 用户证书、验签、吊销。MySQL 权威持久化 + Redis CRL Set（TOCTOU 并发安全）。

| 需求 | 状态 | 要点 |
|------|------|------|
| CA1-CA6 | ✅ | 全部 6 项完成（详见 `Finished-Plan-07-03.md`） |

**文件：** `services/ca-svc/`。

---

### 4.2 user-svc — 用户与权限

> 用户注册登录、RBAC 7 角色权限、销售自动分配引擎、供应商能力标签。依赖 ca-svc gRPC（注册时签发证书），数据库 MySQL(user_db)，使用 Outbox 发布 Kafka 事件。

**前置依赖：** U0/U2/U4 依赖 ca-svc（§4.1）的 CA1/CA2 签发链路就绪（单元与集成测试 mock `ca.Client` 接口，不硬依赖运行中的 ca-svc；跨服务联调放 E2E，CI3）；单线执行时**先完成 §4.1 再开始本节**。另依赖 pkg/grpcx 现行版本：`ServiceAuthInterceptor` 已豁免 gRPC Health 方法（`/grpc.health.v1.Health/` 前缀——K8s 原生探针/grpc_health_probe 不带 x-caller-service，不豁免则恒 PermissionDenied、Pod 误判 NotReady；修复含 pkg/grpcx/auth_test.go 回归测试，ca-svc/payment-svc 探针链路同步受益）。

**实施顺序建议（按包依赖方向自下而上）**：
- **model + store 层**：U1（migrations + model + store 持久层）
- **client 层**：U0（ca-svc gRPC client，独立可 TDD）
- **service 层（按子域依赖序，审计日志随各 service 内联实现）**：U7 RBAC → U2 OTP → U3/U8 销售分配 → U5/U6 登录与刷新 → U4 注册 Saga（首建 events.go） → U13/U21 证书管理 → U9/U15/U19/U20 供应商管理 → U16/U17 客户管理 → U18 员工管理
- **handler 层（按包下文件分章节，每个 handler 文件含简要构建过程）**：router.go（健康检查 + 路由 + 中间件） → auth_handler.go → cert_handler.go → user_handler.go → customer_handler.go → staff_handler.go → supplier_handler.go
- **grpc 层**：U10/U14（gRPC server）
- **装配层（最后一步，一次完成）**：cmd/main.go + cmd/seedadmin.go + Outbox Worker 启动 + metrics + 优雅关闭 + 端到端集成测试

#### 讲解

**Why** — user-svc 是系统的身份与权限中枢：三端登录（U5/U6）、7 角色 RBAC（U7）、客户-销售绑定（U3/U8/U17）、供应商能力标签权威源（U9）、证书生命周期编排（U4/U13/U21，内部调 ca-svc）。它是 Phase 2 第二个服务，也是第一个"REST + gRPC + Kafka 三形态齐全"的服务——后续业务服务（product/order/sourcing）的结构都以它为模板，骨架必须立得住。

**What** — 采用**按层分包**架构（ca-svc 是"单包扁平 + 单业务实体"模板，user-svc 是"按层分包 + 多业务子域"模板，两套并存后续服务按复杂度选用）。产出以下文件：

```
services/user-svc/
├── cmd/
│   ├── main.go              # 装配（logger → config → OTel → MySQL → Redis → store → service → handler/grpc → server → graceful shutdown）
│   └── seedadmin.go         # U18 引导管理员 CLI 子命令（main 按 os.Args 分流）
├── internal/
│   ├── model/               # 纯领域模型（无依赖，多 service 共用）
│   │   ├── user.go          #   User struct（db tag）+ 7 角色常量 + RegionName(id) 固定映射
│   │   ├── supplier.go      #   SupplierTag struct
│   │   └── errors.go        #   ErrUserNotFound 等哨兵错误
│   ├── store/               # MySQL 持久层（ca-svc store.go 同款模式：Store interface + mysqlStore 实现）
│   │   ├── user_store.go    #   users 表 CRUD（role 列直存角色，单角色模型）
│   │   ├── role_store.go    #   GetUserIDsByRoles 等角色查询
│   │   ├── tag_store.go     #   supplier_tags 表 CRUD
│   │   └── *_test.go        #   sqlmock 单测 + testcontainers 集成测试
│   ├── handler/             # REST 入站适配（Gin router + 6 个 Handler 结构体 26 个方法，按业务子域分文件）
│   │   ├── router.go        #   路由注册 + 中间件挂载（AuthFromHeaders/RequireRole——无限流，见 router.go 步）
│   │   ├── auth_handler.go  #   登录/刷新/改密/登出/OTP 发送/注册（OTP 核验仅注册内部消费）
│   │   ├── user_handler.go  #   姓名变更（U16 部分）/证书补发（U21 用户自助）
│   │   ├── supplier_handler.go # 供应商标签 CRUD / 供应商列表详情审核
│   │   ├── cert_handler.go  #   证书列表/吊销/调试验签（U13 管理员）
│   │   ├── staff_handler.go #   员工列表/详情/创建/编辑/禁用启用
│   │   └── *_test.go        #   httptest 单测
│   ├── grpc/                # gRPC 入站适配（UserServiceServer 实现，与 handler 平级独立包）
│   │   ├── server.go        #   GetUser/GetUserStats
│   │   └── server_test.go   #   bufconn 单测
│   ├── client/              # 出站适配（ca-svc gRPC client，内部无嵌套）
│   │   ├── caclient.go      #   Client 接口（窄接口，可 mock）+ grpcClient 实现 + NewCAConn
│   │   └── caclient_test.go #   bufconn + fake CAService 单测
│   ├── service/             # 应用服务层（业务用例编排，按业务子域分文件）
│   │   ├── auth.go          #   登录/JWT 签发/refresh rotation/改密/登出 + RedisTokenStore
│   │   ├── register.go      #   注册 Saga 五步（OTP 核验 + 销售绑定 + CA 先行签发 + 失败吊销补偿）
│   │   ├── assign.go        #   销售分配算法（语言两级匹配过滤 + 负载+业绩打分）
│   │   ├── otp.go           #   OTP 双键限频 + 非消耗读 + SMTP sender 接口
│   │   ├── rbac.go          #   AuthFromHeaders + RequireRole + CtxUserID/CtxUserRole
│   │   ├── certadmin.go     #   证书列表/吊销/补发/调试验签编排（调 ca-svc）
│   │   ├── supplier.go      #   供应商标签 CRUD + 供应商审核编排（写 #31/#32 事件）
│   │   ├── staff.go         #   员工管理 + seed-admin 引导逻辑
│   │   ├── customer.go      #   客户列表/详情/换绑销售
│   │   ├── events.go        #   事件常量 + Append* 纯写入函数（target_user_ids 由调用方传入）
│   │   └── *_test.go        #   mock store/client/OTPService/Assigner 单测
│   ├── metrics.go           # Prometheus 指标定义（user_ca_compensation_failure_total 等，集中登记）
│   └── integration_test.go  # testcontainers 集成测试（跨包端到端，CI 阶段）
├── migrations/
│   ├── 000001_create_users.up/down.sql          # users（role 列直存角色，单角色模型，不设 roles/user_roles 表）
│   ├── 000002_create_supplier_tags.up/down.sql
│   ├── 000003_create_outbox.up/down.sql         # outbox + outbox_dead_letter（复制 pkg/outbox DDL）
│   └── 000004_create_regions.up/down.sql        # regions 表（9 行种子，user-svc 为区域定义权威源，U1）
├── Dockerfile               # 已存在骨架，参照 ca-svc 多阶段构建补全
└── go.mod                   # 已存在骨架，逐步添加依赖
```

**包依赖方向（单向无环）**：
```
cmd/main.go
    │
    ▼
handler ──┐
grpc ─────┤
          ▼
        service ──┬─► store ──► model（零依赖）
                  ├─► client（调下游 ca-svc）
                  └─► pkg/outbox（复用框架，main 装配 Worker）+ pkg/jwtx/grpcx/db/middleware/apperr/logger
handler ──► pkg/health（健康检查 handler）
```

**How** — 核心设计原理（与 requirements.md §4.1 / requirements-frontend.md 已回写的最新口径一致，只列结论）：

- **架构分层约定**：`model` 零依赖纯领域模型；`store` 仅持久化（SQL + Scan + 事务包装，不含业务规则）；`service` 业务用例编排（调 store/client/events，跨子域编排如注册 Saga 在此层）；`handler`/`grpc` 入站适配薄壳（参数 binding + 调 service + 错误码映射，不含业务逻辑）；`client` 出站适配（gRPC client + 拦截器配置）；`events.go` 事件常量 + 纯写入 Append 函数（不持有事务、不做业务判断，target_user_ids 由 service 层传入）。**"谁持有事务谁 Append"**——简单单表 CRUD（标签/姓名/供应商审核）事务开在 service 子域文件，复杂编排（注册 Saga）事务开在 `register.go`。

- **服务形态与端口**：user-svc 是 REST + gRPC 混合服务。REST 与 gRPC **共用 :8081**（requirements.md §4.10/§五 的 headless Service `dns://user-svc-headless...:8081` 是 notify-svc/gateway 的 gRPC 拨号地址——services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，见验证检查点；values.yaml 已登记 8081 业务端口 + 9081 metrics 端口）：Gin 作为唯一 listener，用 `golang.org/x/net/http2/h2c` + `r.ProtoMajor==2 && Content-Type==application/grpc` 判定分流到 `grpcServer.ServeHTTP`，其余走 Gin 路由——Go 社区标准的单端口混合协议做法，避免 cmux 额外依赖。metrics 独立 `:9081`（对齐 ca-svc :9086 惯例；values.yaml 已登记 `metricsPort: 9081` 与 `headless: true`，确认存在即可）。

- **REST 认证模型（与 GW1 对齐）**：gateway 已完成 JWT 验签并注入 `X-User-ID`/`X-User-Role`（GW1/FW9）。user-svc REST **信任 gateway 注入的 header**，不二次验 JWT——`AuthFromHeaders` 中间件读 header 写入 gin.Context，`RequireRole(...roles)` 做角色门禁；登录/注册/OTP/刷新为公开路由。身份防伪由 gateway 剥离前端同名 header + K8s NetworkPolicy（:8081 仅放行 gateway/notify-svc，:9081 metrics 仅放行 Prometheus；策略登记见 §七 DP1，requirements.md DP1）保证。**已知限制 1**：本地绕过 gateway 直连 :8081 可伪造 header（开发模式 WARN 日志提示），生产边界靠 NetworkPolicy。**已知限制 2**：`must_change_password` 强制改密由登录响应标记 → 前端 AD1 跳转改密页实施，API 层不做拦截——持有有效 JWT 的 `must_change_password=1` 用户可直接调用其他 API。需求 U6 将此定位为前端强制策略（"登录响应返回该标记供前端强制跳转"），MVP 接受此边界；后期可加 middleware 检查该标记阻断非改密请求。

- **注册 Saga（U4）**：**CA 先行五步编排**（binding → 邮箱唯一预检查+OTP → 销售解析 → IssueCertificate 事务外调用 → 单事务写 users（含 role + cert 三字段 + sales_id），supplier 同事务 #31 outbox；用户写入失败 → Revoke 补偿吊销）。与 requirements.md U4 / ganfanon.md §5.1"先签发、后写 user 记录（含 cert 字段）"口径一致；杜绝"先写 user 后签发"顺序下崩溃窗口产生的"无证书用户"卡死态（email 占用 + 补发 400）。全文见 **U4 章节 GREEN 步**（实施者照步执行即可）。

- **Refresh rotation（U6，复用 pkg/jwtx）**：`jwtx.RotateRefreshToken(store, detector, oldToken, secret)`（此处 store 形参类型为 `jwtx.TokenStore`，实参传 redisTokenStore 而非 MySQL Store）已实现 rotation + 复用检测 + 异常吊销全套语义（J8-J10），user-svc 只需实现 `jwtx.TokenStore` 三方法：`MarkUsedIfAbsent` → Redis `SET user:refresh:{tokenID} 1 NX EX 604800`（原子 check-and-set，TOCTOU 安全；接口仅收 tokenID 拿不到 userID，value 为占位串，rotation 语义只用 bool 返回值）；`RevokeAll` → `SET user:revoked_at:{userID} {now} EX 604800`（仅记吊销时间戳，**不 SCAN 不删已用标记**）；`RevokedAt` → GET 该 key（无则零值）。rotation 验证通过后先比对 `RevokedAt` 与 token `IssuedAt`：签发不晚于吊销时刻即 `ErrTokenRevoked` 拒绝——**吊销必须按时间戳比对而非删 key**：活 token（用户当前持有者）从未写入 Redis，删 key 方案吊销不到活 token，且异常处置删掉被盗 token 的已用标记会使其在下一次重试时被"解封"（`MarkUsedIfAbsent` 返回 true 直接签发新 token 对）。`AnomalyDetector` 用 `jwtx.NewAnomalyDetector(5*time.Minute, 3)`。**已知限制（需求 J10 已标注）**：进程内计数，K8s 多副本下阈值统计不精确，MVP 接受。密钥统一 `viper.GetString("jwt.secret")`（J0，禁止字面量）。**改密吊销（requirements.md U6）**：`ChangePassword` 成功后调 `tokenStore.RevokeAll`（即 `redisTokenStore`，实现 `jwtx.TokenStore`，下同——注意与 MySQL `Store` 接口区分），全部会话强制重新登录。

- **OTP（U2 配套，见 requirements.md U2）**：6 位数字 OTP 存 `user:otp:{email}` TTL 5min；**验证为非消耗读、仅成功时 DEL**，失败不删码而是 INCR `user:otp:tries:{email}`（TTL 5min），达 3 次即作废该 OTP（DEL）——发送限频（60s/10 次每日）只限发送，挡不住对已发出验证码的在线爆破（10^6 空间），每码失败上限把攻击者有效猜测预算压到 3 次/码 × 10 码/日；发送限频双键分职：`user:otp:send:{email}`（SET NX EX 60，60s 闸门）+ `user:otp:send:daily:{email}`（INCR 上限 10，首次 EXPIRE 86400，滚动 24h 窗口）；前端发送按钮配 60s 倒计时禁用（前端 CL59）避免连点撞 429；**SMTP/Redis 失败须回滚限频配额（DEL 闸门键 + DECR 日计数）、不写 OTP**——CL59 "发送请求失败立即恢复按钮" 以 "服务端未写入闸门键或已回滚日计数" 为前提，详见 U2 章 GREEN。**OTP 核验不暴露公开 REST 端点**：`VerifyOTP` 成功即 DEL 消耗，唯一消费点为注册 Saga 步骤②（前端 CL1 只调 send + register），公开 verify 端点会与注册内核验构成双消费冲突。user-svc 内置轻量 SMTP sender（`net/smtp`，注：该包为 Go 官方维护冻结状态（不再新增功能），MVP 可接受，二期评估替换 wneessen/go-mail 等维护库；失败不阻塞注册之外的主流程，仅 OTP 发送失败返回 5xx 可重试）。

- **销售自动分配（U8）**：候选 = `role=sales AND status=active` 员工，**语言为必要条件（两级匹配）非打分因子**（语言不通无法服务，过滤优先于均衡）：先取 `language` 与客户一致的销售；无匹配回退英语销售（`language='en'`，国际通用语言）；再无 → 不分配（NULL + WARN，后台人工后补）。得分 = 负载因子（权重最高：当前绑定 active 客户数，越少分越高）+ 业绩因子（微调：近 90 天新绑定客户数，见 requirements.md U8）。显式绑定（sales_no）不做语言校验，**工号无效（不存在/非销售/已禁用）不返 400——WARN（含 sales_no 与原因）+ 回退自动分配，不阻塞注册**（基础设施故障仍透传错误，不静默降级）；注册响应携带 `sales_id` + `sales_bind_fallback` 回退标志供前端提示用户（前端 CL62）。单 SQL 聚合 + 应用层打分选最优；注册路径 sales_id 随用户 INSERT 直写（见 U4 注册 Saga，新行同事务写入、无并发竞争）；换绑路径 `UpdateSalesID` 简单覆盖（U17 语义）。分配结果写审计（U11）。

- **RBAC（U7）**：7 角色常量 `customer/sales/order_tracker/inspector/admin/senior_admin/supplier`（与 GW3b 限流角色名、AD2 权限矩阵一致）。权限矩阵按端点显式声明在路由注册处（`RequireRole("admin","senior_admin")` 等，路由注册统一在 handler/router.go，见下方“REST 端点矩阵”），不做动态权限表——MVP 静态 RBAC，GC8 敏感操作（证书吊销、账号管理、销售变更）额外校验操作者角色（补发为用户自助，不属管理员敏感操作，见 requirements.md U21）。

- **首个管理员引导（U18，见 requirements.md U18/DP3）**：员工创建要求操作者 senior_admin，而 senior_admin 也只能由该端点创建——引导死锁，故首个 senior_admin 走带外 CLI 子命令 `user-svc seed-admin`：读 `BOOTSTRAP_ADMIN_EMAIL/BOOTSTRAP_ADMIN_PASSWORD/BOOTSTRAP_ADMIN_NAME/BOOTSTRAP_ADMIN_EMPLOYEE_NO/BOOTSTRAP_ADMIN_REGION_ID/BOOTSTRAP_ADMIN_COUNTRY/BOOTSTRAP_ADMIN_LANGUAGE` 环境变量（共 7 个，K8s Secret 注入，任一缺失 fail-fast，同 J0 精神不落仓库）→ 查 users 是否已有 senior_admin 角色：有则记 INFO 退出 0（**幂等，不覆盖不报错**）；无则事务 INSERT users（bcrypt、region_id/country/language 取 env 并经注册同款常量校验、role=senior_admin、status=active、`must_change_password=1`——初始密码带外交付首登必换，cert 三字段 NULL——员工无 CA 证书、employee_no 取 env）+ 审计。部署侧：迁移完成后一次性 Job 或手工执行（§七 DP3）。不用迁移 SQL 种账号（静态 SQL 无法从 Secret 注入 hash，硬编码密码进仓库）；不用启动时自动创建（引导凭证会常驻每个副本 env）。

- **Kafka Outbox（U12/U15，GC15/GC19）**：topic `user-events`，事件 `UserNameChanged`→`user.name.changed`（payload 含 `user_id`+`new_name`，GC18 携带最新字段值；**事件保留为审计账，order-svc 不消费**——订单冗余名称列为下单时一次性快照，不随改名事件回写，ganfanon.md S5 快照口径）、`SupplierTagChanged`→`user.supplier_tag.changed`（payload 含 supplier_id + 变更后全量标签列表——tag 含 category + quality_standard 枚举 int，sourcing-svc 直接覆盖本地副本）、`SupplierRegistrationSubmitted`→`user.supplier_registration.submitted`（#31，payload 含 supplier_id/email/name + target_user_ids=全部 admin/senior_admin 的 user_id（N13/AD72 口径），发布方本地解析，N18）、`SupplierReviewCompleted`→`user.supplier_review.completed`（#32，payload 含 supplier_id/result(approved\|rejected) + target_user_ids=［供应商本人］，后两个事件消费方为 notify-svc，requirements.md U20）。写入与业务变更**同事务** `outbox.InsertRecord(tx, ...)`，`pkg/outbox.NewWorker` + `NewDefaultSerializer("user-events", map)` + `SetTraceInjector(outbox.InjectTraceHeader)`。user-svc 只发布不消费（§2.2），故**无 processed_events 表**。**发布位置约定（统一口径）**：`events.go` 只含事件常量、payload 组装与 `Append*(ctx, tx, ...)` 纯写入函数（内部 `outbox.InsertRecord`），不持有事务、不做业务判断；规则是**“谁持有事务谁在同事务内 Append”**——简单单表 CRUD（标签/姓名/供应商审核）事务开在 service 子域文件，复杂编排（注册 Saga）事务开在 service 层（register.go）；handler 层不持有事务（入站薄壳）。

- **gRPC server（U10/U14，§2.5）**：拦截器链 `recovery → grpcx.ServiceAuthInterceptor(["notify-svc","gateway"]) → protovalidate`（顺序与 ca-svc 一致：认证先于校验——ServiceAuthInterceptor 已豁免 `/grpc.health.v1.Health/` 前缀方法（探针无调用方身份，pkg/grpcx 已实现含回归测试）；protovalidate 依赖 user.proto 的 buf.validate 注解，无注解则为 no-op，见 U10/U14 步引言）+ `otelgrpc.NewServerHandler()` + `health.RegisterGRPCHealth`（仅 MySQL checker——Redis 故障时登录不可用但 GetUser 只读 MySQL 仍可服务，与 ca-svc 降级思路一致）。`GetUser` NotFound→`codes.NotFound`；`GetUserStats` 支持 `TimeRange`（按 created_at 过滤），5 维统计全部本地 GROUP BY。

- **健康检查（GC1）**：user-svc 是 REST 服务 → Gin `/health`（`health.HealthHandler()`）+ `/ready`（`health.ReadyHandler(health.NewMySQLChecker(database), health.NewRedisChecker(rdb))`，checker 必须实例化传入——`ReadyHandler` 签名为 `...NamedChecker`，传构造函数无法编译）。**Kafka 不纳入 ready**：发布走 outbox（先落 MySQL），Kafka 短时故障不应摘除 Pod。

- **错误处理**：REST 层用 pkg/apperr（`ErrInvalidParam`/`ErrUnauthorized`/`ErrForbidden`/`ErrNotFound`/`ErrConflict` + `NewErrorResponse(appErr, apperr.TraceIDFromCtx(ctx))`，FW10 的 `{code,message,trace_id}` 结构）；gRPC 层直接用 `google.golang.org/grpc/status`。ca-svc gRPC 错误映射：`InvalidArgument`→400、`Unavailable/DeadlineExceeded`→503（`apperr.IsTransient` 判定）。

- **数据库（GC20）**：MySQL `user_db`，表 users / supplier_tags / outbox / outbox_dead_letter（**不设 roles/user_roles 表**：单角色模型，users.role 列直存角色名，固定 7 角色由 model.Role* 常量 + ValidRole 白名单承载，见 requirements.md U1）。users 表含 U1 证书冗余三字段（`cert_id`/`cert_status`/`cert_issued_at`，证书列表权威查询源）+ `sales_id` + `must_change_password`（仅员工账号适用，见 requirements.md U6/U18）+ `language`（见 requirements.md U8）+ `country CHAR(2)`（ISO 3166-1 alpha-2，proto User.country 与 CL1 注册表单依赖）+ `employee_no`（员工工号，仅员工角色持有，U3 显式绑定与 U18 创建依赖）+ status 枚举 `pending_review/active/disabled`（pending_review=供应商待审核，见 requirements.md U20）。全部参数化查询（GC7），通用写用 `db.InsertRow`（零值跳过；接受 `db.Execer` 接口，`*sql.DB` 与 `*sql.Tx` 均可传入，事务内 INSERT 直接用 tx，无需变体函数），事务用 `db.WithTx`，分页用 `db.Paginate`（GC23）。扫描分四形：多行多列 `db.ScanRows`；**单行多列（GetByID/GetByEmail 类）同样用 `QueryContext` + `ScanRows` 取首元素（ca-svc FindByCertID 先例，pkg/db 无单行多列助手）**；多行单列 `db.ScanValues`（GetUserIDsByRoles）；单行单列 `db.ScanValue`（COUNT/单字段，仅扫第一列）。

- **Redis Key（GC17，全部带 TTL）**：

| Key | 类型 | TTL | 说明 |
|-----|------|-----|------|
| `user:refresh:{token_id}` | String | 7d（与 refresh token 有效期对齐） | jwtx rotation 已用标记（SET NX，value=占位串——`jwtx.TokenStore.MarkUsedIfAbsent` 仅收 tokenID，rotation 语义只用 bool 返回值，value 不参与判断） |
| `user:revoked_at:{user_id}` | String（RFC3339Nano 时间戳） | 7d（不晚于吊销前签发的 token 最大剩余寿命） | "吊销全部"时刻（RevokeAll 单 key 写入，无 SCAN）；rotation 比对 token IssuedAt，签发不晚于此时刻即拒绝（ErrTokenRevoked）；改密后同样写入 |
| `user:otp:{email}` | String（6 位数字） | 5min | 注册邮箱验证码（非消耗读，仅验证成功 DEL；3 次验证失败作废） |
| `user:otp:tries:{email}` | String 计数 | 5min（与 OTP TTL 对齐） | OTP 验证失败计数，达 3 作废 `user:otp:{email}`（防在线爆破，10^6 空间） |
| `user:otp:send:{email}` | String（SET NX） | 60s | OTP 发送 60s 闸门（同一邮箱 60s 仅可发送一次） |
| `user:otp:send:daily:{email}` | String 计数 | 24h（首次 INCR 时 EXPIRE，滚动窗口） | OTP 每日发送计数，上限 10 次，超限 429 |

- **REST 端点矩阵（路由注册统一在 handler/router.go；handler 按业务子域分散在 auth/cert/user/customer/staff/supplier 各文件——每文件一个 Handler 结构体，构造时注入消费方窄接口 service 依赖，handler 列即 Struct.Method）**：

| Endpoint | Handler | 门禁 | 所属步骤 |
|----------|---------|------|---------|
| `POST /api/v1/auth/otp/send` | `AuthHandler.OTPSend` | 公开 | U2 |
| `POST /api/v1/auth/register` | `AuthHandler.Register`（role 白名单 customer/supplier，binding 层拦截） | 公开 | U4 |
| `POST /api/v1/auth/login` | `AuthHandler.Login` | 公开 | U5 |
| `POST /api/v1/auth/refresh` | `AuthHandler.Refresh` | 公开 | U6 |
| `POST /api/v1/auth/change-password` | `AuthHandler.ChangePassword` | 登录态 | U6 |
| `POST /api/v1/auth/logout` | `AuthHandler.Logout` | 登录态（全角色） | U6 |
| `POST /api/v1/users/me/certificate/reissue` | `UserHandler.CertReissue` | 登录态仅本人 | U21 |
| `PUT /api/v1/users/me/name`（body `{"name"}`） | `UserHandler.UpdateMyName` | 登录态（全角色——**仅本人由路径构造保证**，无 `:id`；管理员改员工名走 U18） | U16 |
| `GET /api/v1/admin/suppliers/:id/tags`、`PUT /api/v1/admin/suppliers/:id/tags`、`DELETE .../tags/:category` | `SupplierHandler.TagList/Upsert/Delete` | admin/senior_admin | U9 |
| `GET /api/v1/admin/customers(/:id)`、`PUT .../:id/sales` | `CustomerHandler.List/Detail/BindSales` | 列表/详情 sales/admin/senior_admin（sales 仅见本人名下客户）；**换绑仅 admin/senior_admin** | U16/U17 |
| `GET/POST /api/v1/admin/staff`、`GET/PUT .../:id`、`POST .../:id/disable\|enable` | `StaffHandler.List/Create/Get/Update/SetStatus` | senior_admin（AD63/AD65；角色分配经编辑端点 `StaffUpdateReq.role` 完成，无独立 role 端点） | U18 |
| `GET /api/v1/admin/suppliers(/:id)`、`POST .../:id/approve\|reject` | `SupplierHandler.List/Detail/Review` | admin/senior_admin | U20 |
| `GET /api/v1/admin/certificates`、`POST .../:certID/revoke`、`POST .../verify` | `CertHandler.List/Revoke/Verify` | admin/senior_admin | U13 |

登出无服务端登出端点以外的会话状态清理：`AuthHandler.Logout` 调 `authSvc.Logout(userID)`（service 内部 `tokenStore.RevokeAll`——revoked-at 时间戳，与改密同款机制），全角色可用；前端清除本地 token（CL5）。

- **指标（metrics.go）**：user-svc 自定义指标在 metrics.go 定义——`user_ca_compensation_failure_total`（Counter，CA 补偿失败，注册/补发共用）；**`refresh_token_reuse_total` 已由 pkg/jwtx `init()` 注册，禁止重复定义**；注册方式沿用 jwtx 写法：`prometheus.Register` + 容忍 `AlreadyRegisteredError`（非该错误则 panic）。后续新增指标（如 OTP 发送/验证失败）同文件集中登记，骨架步装配后不再散落。

#### 实施步骤

**实施执行顺序（按包依赖方向自下而上）**：

1. **model + store 层**：U1（migrations + model + store 持久层）
2. **client 层**：U0（ca-svc gRPC client，独立可 TDD）
3. **service 层（按子域依赖序）**：U7 RBAC → U2 OTP → U3/U8 销售分配 → U5/U6 登录与刷新 → U4 注册 Saga（首建 events.go） → U13/U21 证书管理 → U9/U15/U19/U20 供应商管理 → U16/U17 客户管理 → U18 员工管理
4. **handler 层（按包下文件分章节，每个 handler 文件含简要构建过程）**：router.go → auth_handler.go → cert_handler.go → user_handler.go → customer_handler.go → staff_handler.go → supplier_handler.go
5. **grpc 层**：U10/U14（gRPC server）
6. **装配层（最后一步，一次完成）**：cmd/main.go + cmd/seedadmin.go + Outbox Worker 启动 + metrics + 优雅关闭 + 端到端集成测试

**审计日志约定（原 U11 拆分内联到各 service）**：登录/注册/角色变更/权限变更/销售分配/账号管理 6 类操作审计（L14-L17 格式）随各 service 子域文件内联实现，不单独成章——

| service 文件 | 审计 action |
|--------------|-------------|
| `service/auth.go` | login（成功/失败）、refresh、password_changed、logout |
| `service/register.go` | register（成功/失败） |
| `service/certadmin.go` | cert_revoked、cert_reissued、cert_verify |
| `service/supplier.go` | tag_create/tag_update/tag_delete、supplier_approved、supplier_rejected |
| `service/customer.go` | sales_assigned（换绑） |
| `service/staff.go` | staff_created、staff_updated、staff_disabled、staff_enabled、role_changed（角色变更；静态 RBAC 无独立权限表，权限变更即角色变更，满足 U11“角色变更/权限变更”审计口径） |
| `service/assign.go` | sales_assigned（注册时分配） |

各 service TDD 测试用例须包含 zaptest observer 审计断言：成功路径 `logger.Audit`、失败路径 `logger.AuditFailure`，断言 `user_id/action/resource/result` 四字段存在（L17），失败路径走 WARN 级，无敏感字段（密码/hash/token 不入审计）。审计调用按 pkg/logger 实际签名落实现：`Audit(l, userID, action, resource, result)` / `AuditFailure(l, …)` / `AuditWithFields(l, …, fields …)`，l 取 `logger.LFromContext(ctx)`（携带 trace 字段；实际函数名为 **LFromContext**，requirements.md L12 原文写 FromContext 系笔误已回写修正，勿照抄）；上文 `action=…` 写法为示意（非 Go 语法）。

---
**U1：数据库迁移 & Store 持久层**

> 需求：user_db 建 users（role 列直存角色，单角色模型）/ supplier_tags / outbox / outbox_dead_letter 表（**不建 regions 表**，见 requirements.md U1）。users 表含 U1 证书冗余三字段。迁移无外部依赖，位于 Makefile batch 1（并行，需先在根 .env 设置 `MIGRATE_DSN_USER_SVC`）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **GREEN** | 创建迁移 SQL（DDL 是声明式规范，无需 TDD，同 ca-svc CA1 惯例）。`000001_create_users.up.sql`：users 表 18 列（`id VARCHAR(36) PRIMARY KEY`（UUID 应用层生成）、`role VARCHAR(32) NOT NULL`（**单角色模型直存角色名**——model.Role* 常量 + ValidRole 白名单校验，不设 roles/user_roles 表）、`email VARCHAR(320) NOT NULL UNIQUE`、`name VARCHAR(128) NOT NULL`（**必填无默认值**——注册/员工创建必填，订单合同抬头必需，requirements.md U2/U18；改名见 U16 本人端点）、`password_hash VARCHAR(72) NOT NULL`（bcrypt 60 字符预留）、`region_id TINYINT NOT NULL`（1-9，固定区域映射常量校验）、`country CHAR(2) NOT NULL`（ISO 3166-1 alpha-2，proto User.country 与 CL1 注册表单依赖，服务端白名单常量校验）、`language VARCHAR(8) NOT NULL`（**必填无默认值**——U8 语言匹配必要条件，注册/员工创建/seed-admin 均必填，requirements.md U8）、`status ENUM('pending_review','active','disabled') NOT NULL DEFAULT 'active'`（pending_review=供应商待审核，requirements.md U20；disabled 保留 U18 禁用语义）、`sales_id VARCHAR(36) NULL`（+`INDEX idx_sales_id`）、`employee_no VARCHAR(32) NULL`（员工工号，仅员工角色持有，客户/供应商恒 NULL；+`UNIQUE KEY uk_employee_no`，MySQL 唯一索引对 NULL 不生效故多行 NULL 不冲突）、`cert_id VARCHAR(41) NULL` / `cert_status ENUM('active','revoked') NULL` / `cert_issued_at TIMESTAMP NULL`（U1 三字段，NULL=未签发）、`must_change_password TINYINT(1) NOT NULL DEFAULT 0`（requirements.md U6/U18）、`disabled_at TIMESTAMP NULL`、`created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP` / `updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP`，`ENGINE=InnoDB utf8mb4_unicode_ci`（`InsertRow` 跳过零值 `time.Time`，必须显式 DEFAULT 否则严格模式 INSERT 失败）+ （**不设 roles/user_roles 表**：固定 7 角色 customer/sales/order_tracker/inspector/admin/senior_admin/supplier 与 GW3b 一致，由 model.Role* 常量承载，无需种子表）+ 对应 down.sql（DROP users）。`000002_create_supplier_tags.up.sql`：`id VARCHAR(36) PRIMARY KEY`（UUID 应用层生成，与全系统 PK 策略一致）、`supplier_id VARCHAR(36) NOT NULL`、`category VARCHAR(64) NOT NULL`、`quality_standard TINYINT UNSIGNED NOT NULL DEFAULT 0`（**可比较大小的 6 值质量等级枚举**，0 NONE 常规品质 < 1 SGS 第三方检验 < 2 ISO9001 < 3 CE 欧盟合规 < 4 FDA 美国食品接触 < 5 LFGB 德国食品接触；服务端常量校验，requirements.md U9；**DEFAULT 0 与 `db.InsertRow` 零值跳过交互**——NONE=0 被跳过时由默认值填充，语义一致，非 bug）、`created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP` / `updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP`、`UNIQUE KEY uk_supplier_category (supplier_id, category)` + `INDEX idx_supplier_id`。`000003_create_outbox.up.sql`：复制 `pkg/outbox.OutboxTableDDL` + `DeadLetterTableDDL`（含 `next_retry_at` 列与 idx_poll_pending/idx_poll_retry 索引，与 Worker poll 逻辑严格对齐，勿自行增删列） |
| 2 | 确认 | 根 .env 设置 `MIGRATE_DSN_USER_SVC="mysql://ceramic:ceramic-dev@tcp(localhost:3306)/user_db"` 后 `make migrate-up` 成功，`mysql user_db -e 'SHOW TABLES'` 见 5 表 |
| 3 | **RED** | 编写 `store/*_test.go`（单元测试用 sqlmock 验证 SQL 形态，集成验证放 CI testcontainers）：`TestStore_CreateUser`（InsertRow 生成列含非零字段、零值时间字段不写入）、`TestStore_GetUserByEmail`（QueryContext+ScanRows 取首元素映射 db tag，ca-svc FindByCertID 先例）、`TestStore_ListCustomers_Paginate`（LIMIT OFFSET + COUNT 两条 SQL）、`TestStore_ListSupplierTags`、`TestStore_UpsertSupplierTag_Created`（sqlmock 断言存在性 SELECT 后分流：不存在→INSERT 返 created=true / 存在→UPDATE 返 created=false，quality_standard 枚举 int 随行写入）。同步定义 `model/user.go`/`model/supplier.go`/`model/errors.go`：User/SupplierTag 结构体（`db:` tag）+ 7 角色常量 + ValidRole 白名单 + `RegionName(id)` 固定映射（9 区域，与 PR13 对齐，非法 id 返回 error）。字段明细：`User` db tag 与 users 表 18 列一一对应（含 role/country/language/employee_no/sales_id/must_change_password/cert 三字段；单角色模型无独立 UserRole 结构体）；`SupplierTag{ID, SupplierID, Category, QualityStandard int, CreatedAt, UpdatedAt}`；另含 country ISO 3166-1 alpha-2 白名单常量（注册/U18 创建共用）、`LanguageEnglish = "en"` 常量（U8 英语回退）与 OTP 上限、限频等包内常量。**quality_standard 6 值枚举常量（可比较大小，requirements.md U9）**：`QualityStandardNone=0`/`QualityStandardSGS=1`/`QualityStandardISO9001=2`/`QualityStandardCE=3`/`QualityStandardFDA=4`/`QualityStandardLFGB=5` + `ValidQualityStandard(v int) bool`（白名单校验，UpsertTag 与 sourcing-svc 同款枚举共用口径）+ `QualityStandardName(v int) string`（审计/日志展示用；sourcing-svc 亦定义同款 6 值常量用于入参校验与 ≥ 匹配，两服务枚举变更须同步，漂移后果仅匹配口径偏差，注释声明）；`model/errors.go` 定义 `ErrUserNotFound`/`ErrUserDisabled`/`ErrEmailDuplicate` 等哨兵错误 |
| 4 | 确认 FAIL | 测试因 store.go 未实现而失败 |
| 5 | **GREEN** | 编写 `store/user_store.go`/`store/role_store.go`/`store/tag_store.go`：`Store` 接口 + `mysqlStore` 实现（接口集中定义在 `user_store.go` 顶部，便于其他包 mock）。核心方法：`CreateUserTx(ctx, tx, *User)` / `GetUserByID` / `GetUserByEmail`（未命中返回哨兵 `model.ErrUserNotFound`，不吞 sql.ErrNoRows）/ `UpdateCertFields(ctx, tx, userID, certID, certStatus, issuedAt)` / `UpdateSalesID(ctx, tx, userID, salesID)`（简单覆盖，U17 换绑语义；注册随用户 INSERT 直写 sales_id——U4 CA 先行单事务，新行无并发竞争不需要条件更新）/ `UpdateUserNameTx(ctx, tx, userID, newName)`（U16 姓名变更，同事务配 AppendUserNameChanged）/ `UpdateUser` + `UpdateUserTx`（员工编辑：name/language 基本信息更新；Tx 变体为与 name 事件/UpdateRoleTx 同事务，U18 实现时新增）/ `UpdatePasswordTx(ctx, tx, userID, newHash)`（U6 改密：password_hash 覆盖 + must_change_password 置 0 同事务）/ `UpdateStatus` / `ListCustomers(ctx, q CustomerQuery)`（search=邮箱/姓名 LIKE 参数化、role 固定 customer、q.SalesID 非空时追加 sales_id 过滤（sales 角色数据范围，见 U16）、`db.Paginate` 取 limit/offset，返回 items+total）/ `ListStaff` / `ListSuppliers`（status/tag 筛选，U20 待审核列表依赖；**列表项含能力标签**——按页内 supplier_id 集合一次查询 supplier_tags 聚合组装，避免逐行 N+1，U19/AD54 列表展示标签）/ `GetSupplierByID`（含标签，U19 详情用）/ `GetSupplierTags` / `UpsertSupplierTagTx(ctx, tx, tag) (created bool, error)`（**唯一写入入口，无独立 Create**：事务内先 SELECT `(supplier_id, category)` 判定存在性——未命中 INSERT（`db.InsertRow`，quality_standard=0 由 DEFAULT 0 兜底），命中 UPDATE quality_standard，返回 created 供 service 审计分流 tag_create/tag_update）/ `DeleteSupplierTagTx(ctx, tx, supplierID, category)`（**按自然键删除**，`WHERE supplier_id=? AND category=?`，不用 tagID）/ `UpdateRoleTx(ctx, tx, userID, role)`（**单角色模型就是一条 UPDATE users.role**——U18 角色变更用，角色随行直存无独立角色行；角色变更须配合 tokenStore.RevokeAll 强制重新登录才生效，见 U18）/ `CountCustomersBySales`（分配算法用，GROUP BY sales_id）/ `CountNewCustomersBySalesSince`（近 90 天代理业绩）/ `GetUserIDsByRoles(ctx, roles []string) ([]string, error)`（按角色查 user_id 列表，供应商注册 #31 事件 target_user_ids 解析与供应商审核 #32 事件 target 查询用，N18 发布方本地解析）/ `StatsQueries`（GetUserStats 用 5 个 GROUP BY；active_customers=role='customer' AND status='active'，region_distribution 按 customer 角色 GROUP BY region——与 proto 注释口径一致）。全部参数化（GC7），扫描分四形（见讲解"数据库"条）：多行多列 `db.ScanRows`、单行多列 `QueryContext`+`ScanRows` 取首元素、多行单列 `db.ScanValues`、单行单列 `db.ScanValue`，事务内写入接收 `*sql.Tx`（配合 `db.WithTx`），**INSERT 一律 `db.InsertRow`（零值跳过，ca-svc B2 教训：不手写零值时间戳；InsertRow 接受 `db.Execer`，事务内直接传 tx）** |
| 6 | 确认 PASS | store 单元测试全部通过 |
| 7 | commit | `feat(user-svc): users（含 role 列）/supplier_tags/outbox 表迁移 + model + Store 持久层 — U1` |

---
**U0：ca-svc gRPC client 初始化（client 层，独立可 TDD）**

> 需求：U0 独立长连接 + `CallerServiceClientInterceptor("user-svc")` + Timeout(3s)，无 Retry 无 CB（requirements.md §4.1 调用方连接管理）。封装为 `client.Client` 接口便于 mock（前置依赖说明：不硬依赖运行中的 ca-svc）。**client 层独立于 service/store，按依赖方向在 store 之后、service 之前实现**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `client/caClient_test.go`（bufconn 起 fake CAService）：`TestIssue_MetadataContainsCaller`——fake server 断言 incoming metadata `x-caller-service=user-svc`（不注入则 ca-svc CA8 返 PermissionDenied，回归防护）；`TestIssue_DeadlineApplied`——断言调用 ctx deadline ≈ 3s；`TestRevoke_Mapping`——`status.NotFound` 透传不被包装 |
| 2 | 确认 FAIL | caclient.go 未实现 |
| 3 | **GREEN** | `client/caclient.go`：定义接口 `type Client interface { Issue(ctx, userID, email, publicKeyPEM string) (certID string, err error); Revoke(ctx, certID, reason, operatorID string) error; Verify(ctx, certID string, docHash, signature []byte) (bool, string, error) }`（Verify 供 U21 调试验签）。`grpcClient` 实现包装 `cav1.NewCAServiceClient(conn)` 完成领域类型↔proto 转换；`NewCAConn(target string) (*grpc.ClientConn, error)`：`grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("user-svc"), grpcx.TimeoutInterceptor(3*time.Second))))`（地址统一经环境变量 `CA_ADDRESS` 注入：本地在 services/user-svc/.env 配 `CA_ADDRESS=localhost:8086`；K8s 由 helm ConfigMap 下发 `CA_ADDRESS=dns://ca-svc-headless.{{ .Release.Namespace }}.svc.cluster.local:<port>`——headless Service（clusterIP: None）返回 Pod IP 列表供客户端负载均衡；namespace 经模板渲染不写死 `ceramic-trade`，port 取 values.yaml `services.ca-svc.port`）。错误映射**不在 client 层**——`Revoke`/`Verify` 错误透传（`TestRevoke_Mapping` 守护 NotFound 状态码不被破坏），翻译统一在 handler 层调共享函数 `pkg/apperr.FromGRPCError`（供所有 REST 服务复用；与 `GRPCCodeToHTTP` 口径一致性由 `TestFromGRPCError_MatchesGRPCCodeToHTTP` 守护）：`InvalidArgument`→ErrInvalidParam(400)、`NotFound`→ErrNotFound(404)、`Unavailable`→ErrServiceUnavailable(503)、`DeadlineExceeded`→ErrStatusGatewayTimeout(**504，与 GRPCCodeToHTTP 一致，原 503 口径已修订**)、其余→ErrInternal |
| 4 | 确认 PASS | 3 测试通过 |
| 5 | commit | `feat(user-svc): ca-svc gRPC client（调用方认证 + 3s 超时，无重试无熔断） — U0` |

---
**U7：service/rbac.go — RBAC 中间件（无业务依赖，service 层最简子域）**

> 需求：U7 7 角色权限门禁。认证模型：信任 gateway 注入的 X-User-ID/X-User-Role（GW1），详见讲解"REST 认证模型"。**service/rbac.go 不依赖 store/client，可用 httptest 独立完成 TDD；其 `CtxUserID`/`CtxUserRole` 助手为后续 service 与 handler 共用**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/rbac_test.go`（httptest）：`TestAuthFromHeaders`——header 存在时 ctx 可取 user_id/role，缺失 → 401；`TestRequireRole_Allowed/Denied`——admin 访问管理端点 200 / customer 访问 403（`apperr.ErrForbidden`）；`TestRequireRole_HeaderSpoofGuard`——开发模式下直接设置 header 可过（记录 WARN 日志，已知限制声明），测试断言 WARN 产生 |
| 2 | 确认 FAIL | rbac.go 未实现 |
| 3 | **GREEN** | `service/rbac.go`：`AuthFromHeaders()` gin middleware（读 `X-User-ID`/`X-User-Role` 写 ctx key，dev 模式 WARN）；`RequireRole(roles ...string)` 门禁（未知角色 403）；`CtxUserID(c)`/`CtxUserRole(c)` 取值助手。**路由注册时按端点声明角色**：权限矩阵写死在 `handler/router.go` 路由注册处（与 AD2/AD63 对齐：员工管理仅 senior_admin；客户管理 sales/admin/senior_admin；供应商管理/证书管理 admin/senior_admin）。本步先实现中间件与助手，router.go 的端点角色声明随各业务步骤逐步追加 |
| 4 | 确认 PASS | RBAC 测试通过 |
| 5 | commit | `feat(user-svc): RBAC 7 角色中间件（X-User-ID/X-User-Role 信任模型 + CtxUserID 助手） — U7` |

---
**U2：service/otp.go — OTP 验证（依赖 Redis + SMTP）**

> 需求：U2 OTP 发送/核验，见 requirements.md U2。**OTPSender 接口便于 mock，OTPService 依赖 Redis 与 sender**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/otp_test.go`（miniredis + mock SMTP sender 接口；Redis 侧不抽接口——双键限频/INCR+EXPIRE/DECR 回滚等命令时序用 miniredis 真实回放并断言 TTL 与键状态，比手写 mock 可靠）：`TestOTPSend_StoresAndSends`（key `user:otp:{email}` TTL≈5min）；`TestOTPSend_RateLimited`（60s 内第二次 → 429）；`TestOTPSend_DailyLimit`——预置 `user:otp:send:daily:{email}`=10 → 发送 → 429 且 mock sender 未被调（不发邮件）；首次成功发送断言 daily 键被 EXPIRE（TTL≈24h）；`TestOTPSend_SMTPFails`——mock sender 返错 → 503 且 `user:otp:{email}` 未写入、**闸门键已 DEL 回滚 + 日计数已 DECR 还原**（不消耗限频配额，60s 内可立即重试——前端 CL59 "5xx 立即恢复按钮" 前提）；`TestOTPSend_OTPStoreFails`——邮件发出后 `SET user:otp:{email}` 失败（Redis 宕）→ 503 且同样回滚限频键（该封邮件验证码无效，用户可立即重发，边界已声明）；`TestOTPVerify_ConsumesOnSuccess`（验证成功后 DEL，二次验证失败）；`TestOTPVerify_WrongCode` → 400 且 **OTP 未被消耗**（随后输正确码仍可过）；`TestOTPVerify_ThreeFailuresInvalidates`——连续 3 次错误后 `user:otp:{email}` 被 DEL，第 4 次验证返"验证码已作废"错误，失败计数已清 |
| 2 | 确认 FAIL | otp.go 未实现 |
| 3 | **GREEN** | `service/otp.go`：`OTPSender` 接口（`Send(ctx, to, code string) error`）+ SMTP 实现（`net/smtp` + PlainAuth，配置来自 SMTP_*）+ `OTPService`（rdb + sender）：`SendOTP`——限频检查（双键分职，单键无法同时承担：60s 闸门要求 TTL 60s 且 SET NX 要求键不存在，日计数要求键存活 24h）：① `SET user:otp:send:{email} 1 NX EX 60` 失败→429（闸门先行，防高频重试烧穿日配额）；② `INCR user:otp:send:daily:{email}`，返回 1 时 `EXPIRE 86400`（滚动 24h 窗口，非自然日），结果 >10 → 先 DECR 还原（避免拒绝请求虚增计数）再→429；③ crypto/rand 生成 6 位数字；④ **先发邮件**——SMTP 失败 → **回滚限频配额（DEL 闸门键 + DECR 日计数）** 返 503，不写 OTP（60s 内重试可立即通过闸门，对齐前端 CL59；闸门先写保证并发同邮箱仅一个请求进入发送段，回滚仅发生在失败路径、不构成刷量通道）；⑤ 邮件成功后 `SET user:otp:{email} EX 300`——写 OTP 失败（Redis 宕）同样回滚限频键返 503（该封邮件验证码无效，用户可立即重发，边界声明）；`VerifyOTP`——GET `user:otp:{email}`（**非消耗读**，不得用 GETDEL 无条件消费：输错一次即毁码会被攻击者用来废掉受害者验证码）+ `crypto/subtle.ConstantTimeCompare` 比对 → 一致：DEL + 成功；不一致：`INCR user:otp:tries:{email}`（首次 EXPIRE 300），计数 ≥3 → DEL `user:otp:{email}` + DEL tries + 返 400"验证码已作废，请重新发送"（WARN 日志）；key 不存在 → 400 过期/未发送。每码失败上限与发送限频共同构成防爆破闭环（发送限频只限发送不限验证，单独不构成防线）。**`VerifyOTP` 仅供注册 Saga 内部调用，不暴露公开 REST 端点**——成功即 DEL 消耗，若存在公开 `otp/verify`（成功 204 即消耗），前端先 verify 再 register 必在注册步骤② 报"验证码过期"（双消费冲突）；前端 CL1 只调 send + register，端点矩阵不含该端点 |
| 4 | 确认 PASS | OTP 全部测试通过（8 项，含 SMTP 失败路径） |
| 5 | commit | `feat(user-svc): OTP 发送/验证（双键限频 + 失败回滚配额 + 非消耗读 + 3 次失败作废 + 核验仅注册内部消费） — U2` |

---
**U3/U8：service/assign.go — 销售分配算法（含审计 sales_assigned）**

> 需求：U3 显式销售绑定（**不做语言校验；工号无效不返 400——WARN + 回退自动分配不阻塞注册，fallback 标志随注册响应透传供前端提示，前端 CL62**）+ U8 自动分配（**语言两级匹配为必要条件：精确匹配 → 英语回退 → 无则 NULL+WARN；打分仅负载+业绩双因子**）。**分配成功写审计 action=sales_assigned（注册时分配，对实际分配到的销售），审计内联到本 service**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/assign_test.go`（mock store + zaptest observer 审计断言）：`TestAssign_ExplicitSalesNo`——按 employee_no 查得员工且 role=sales/active → 返回其 user_id、fallback=false（**显式绑定不校验语言**）；`TestAssign_ExplicitInvalid_FallsBackToAuto`——工号不存在/非销售/已禁用 → 不返错，WARN（含 sales_no 与原因）+ 回退自动分配（fallback=true，审计对实际分配到的销售写）；`TestAssign_ExplicitInvalid_NoCandidate`——无效工号且自动分配也无候选 → 返空不报错 + fallback=true（前端据 sales_id 空与否选文案）；基础设施故障（DB）→ 透传错误不回退（不静默降级）；`TestAssign_AutoLeastLoadedWins`——3 候选（语言均匹配）负载 5/2/8 → 选负载 2 者；`TestAssign_LanguageMismatch_Excluded`——语言不匹配候选即使负载为 0 也不入选（过滤优先于均衡）；`TestAssign_LanguageFallbackToEnglish`——无语言匹配销售、存在英语销售 → 英语销售按负载/业绩打分入选；`TestAssign_NoExactNoEnglish_Null`——无语言匹配且无英语销售 → 返空不报错（注册不阻塞，后台后补，WARN 日志）；`TestAssign_PerformanceMinorWeight`——负载相同，近 90 天新绑客户多者微胜（验证业绩权重低于负载）；**审计断言**：分配成功路径 `logger.Audit` 被调，action=sales_assigned，resource=user:{userID}，result=success（含 sales_id 字段） |
| 2 | 确认 FAIL | assign.go 未实现 |
| 3 | **GREEN** | `service/assign.go`：`Assigner` struct（store）。两级候选 SQL（参数化，GC7）：① 精确语言匹配 `SELECT u.id, COUNT(c.id) AS load, COALESCE(recent.cnt,0) AS recent_cnt FROM users u LEFT JOIN users c ON c.sales_id=u.id AND c.status='active' ... WHERE u.role = 'sales' AND u.status='active' AND u.language = ? GROUP BY u.id`；结果为空 → ② 英语回退（同 SQL，`u.language = ?` 传 `model.LanguageEnglish`（`"en"`））；再空 → 返空 + WARN。应用层打分（**仅负载+业绩，语言不参与**）：`score = -load*10 + min(recent,10)*0.5`（权重写为包内常量并注释"负载最高、业绩微调"，便于调参）；选最高分（平分取先创建者，确定性）。入口语义（U4 注册接线）：`Assign(ctx, email, language, salesNo string) (salesID string, fallback bool, err error)`——salesNo 非空 → 按 employee_no 查 `role=sales AND status=active` 员工取其 user_id（**显式绑定不校验语言**，fallback=false）；工号无效（不存在/非销售/已禁用）**不返 400——WARN（含 sales_no 与原因）+ 回退自动分配**（fallback=true，注册响应携带 `sales_bind_fallback` 供前端提示，前端 CL62）；基础设施故障（DB）透传错误不静默降级；salesNo 空 → 两级语言匹配 + 负载/业绩打分选最优（无候选 → 返空 + WARN）。**分配结果由注册单事务（U4 步骤⑤）的 INSERT users 直写 sales_id——新行无并发竞争，不需要条件更新**（U17 换绑路径用 `UpdateSalesID` 简单覆盖）。**审计内联**：分配成功调 `logger.Audit(ctx, action="sales_assigned", resource="user:"+userID, result="success", field=sales_id)`（回退场景对实际分配到的销售写）；分配失败（无候选）记 WARN 不审计 |
| 4 | 确认 PASS | 分配全部测试通过（含审计断言与回退 WARN 断言） |
| 5 | commit | `feat(user-svc): 销售显式绑定 + 语言两级匹配过滤 + 负载/业绩双因子分配引擎（含 sales_assigned 审计） — U3,U8` |

---
**U5/U6：service/auth.go — 登录 + Token 刷新 + 改密 + 登出（含审计 login/refresh/password_changed/logout）**

> 需求：U5 登录 + U6 Token 刷新 rotation + 改密 + 登出，J0 密钥约定。**审计内联**：Login 成功/失败、Refresh、ChangePassword、Logout 全部走 `logger.Audit`/`AuditFailure`。**自然日输错锁定（U5/U6）**：登录与改密每自然日输错密码 5 次锁定至次日零点（Redis INCR + EXPIREAT，fail-open 降级），锁定返 429，成功清零计数。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/auth_test.go`（store 用接口 mock + miniredis + zaptest observer 审计断言）：`TestLogin_Success`——返回双 token，access 可被 `jwtx.ValidateAccessToken` 解析且 claims user_id/role 正确，响应含 `must_change_password` 标记；**审计断言**：action=login，result=success；`TestLogin_WrongPassword` → 401（`apperr.ErrUnauthorized`，错误信息不区分"邮箱不存在/密码错误"，防枚举）；**审计断言**：action=login，result=failure（`AuditFailure`，WARN 级）；`TestLogin_DisabledUser` → 403；`TestLogin_PendingSupplier`——status=pending_review → 403 提示"审核中"（requirements.md U20）；`TestTokenStore_MarkUsedIfAbsent`——首次 true，重复 false，Redis 宕机返 error（fail-closed）；`TestTokenStore_RevokeAll`——SET `user:revoked_at:{userID}`（RFC3339Nano + 7d TTL），**不 SCAN 不动 `user:refresh:*`**；`TestTokenStore_RevokedAt`——RevokeAll 后返回该时间戳，从未吊销返零值，Redis 宕机返 error；`TestRefresh_Rotation`——旧 token 换新双 token，旧 token 再刷返回 401（复用）且 `refresh_token_reuse_total` +1；**审计断言**：action=refresh，result=success；`TestRefresh_StoreDown`——Redis 不可用 → 503（不签发新 token，RevokedAt 与 MarkUsed 两路径均覆盖）；`TestRefresh_ExpiredToken` → 401；`TestRefresh_AnomalyRevokesAll`——同一用户 5min 内 >3 次已用 token 尝试 → `jwtx.ErrAnomalyDetected` → 401，**且吊销后两个关键断言：受害者持有的活 token 刷新返 401（ErrTokenRevoked，活 token 无 key 也生效）；攻击者重放被盗 token 仍返 401（已用标记被删也不得"解封"签发新 token）**；`TestRefresh_RevokedToken`——吊销时刻后重新登录获得的 token 可正常 rotation；`TestChangePassword`——旧密码正确→**先写 `user:revoked_at` 再**新 hash 落库 + `must_change_password` 置 0 + 审计（先吊销后落库为 fail-closed 时序）；**审计断言**：action=password_changed，result=success；旧密码错→401；**审计断言**：action=password_changed，result=failure；`TestChangePassword_RevokeFails`——RevokeAll 失败（Redis 宕机）→ 503 且**新 hash 未落库**（旧密码仍可登录，重试可恢复；若先落库后吊销失败则旧会话持有效 refresh token 存活，不可接受）；`TestChangePassword_RevokeOkButUpdateFails`——RevokeAll 成功但 DB UPDATE 失败 → 503，此时 Redis 已写 revoked_at 但 DB 未更新（混合不一致状态：用户旧密码仍可登录但全部会话已失效，重试改密可恢复，注释声明此边界）；`TestLogout`——登录态（任一角色，X-User-ID 取自 gateway 注入 header）调 `tokenStore.RevokeAll(userID)` 被调 → 204，吊销后原 access/refresh 语义失效同改密路径；**审计断言**：action=logout，result=success；`TestLogin_DailyFailLockout`——错满 5 次后正确密码也拒（429，锁定闸门先于凭证校验），计数键 TTL 指向次日零点（0<TTL≤24h）；登录成功清零计数（清零后再错从 1 重计）；邮箱不存在同样计数（防枚举一致）；状态拒绝（disabled）不计数；`TestLogin_FailOpenOnRedisDown`——限频组件 Redis 故障时正确密码照常登录、错误密码仍 401（fail-open，可用性优先）；`TestChangePassword_DailyFailLockout`——错满 5 次后旧密码正确也拒（429 且不吊销不落库）；成功改密清零计数 |
| 2 | 确认 FAIL | auth.go 未实现 |
| 3 | **GREEN** | `service/auth.go`：`AuthService` struct（store + tokenStore + secret string，构造时 secret 从 viper 取一次注入，不持有 viper 引用；tokenStore 即 `redisTokenStore`，实现 `jwtx.TokenStore`，注意与 MySQL `Store` 接口区分）。`redisTokenStore` 经包级构造函数 `NewRedisTokenStore(rdb) jwtx.TokenStore` 创建（authSvc 与 staffSvc 共用同一实例，见完整装配步）。`Login(ctx, email, password)`：**先查日输错锁定**（`failLocked(user:login_fail:{email})`，达 5 次返 429——fail-open：Redis 故障按未锁定处理仅记日志，与 token rotation 的 fail-closed 不同，限频组件故障不锁死全员登录）→ GetUserByEmail → 未命中或 `bcrypt.CompareHashAndPassword` 失败均计一次 `recordFail` 并返回同一 401（时序差异可接受，MVP 不做恒定延时；状态拒绝不计数）→ status=disabled 返回 403，status=pending_review 亦返回 403（仅针对供应商账户,message 提示"供应商账户审核中"，requirements.md U20）→ `role` 取自 `u.Role`（单角色模型：users.role 列随用户行直接带出，免二次查询，见 U1/U18；多角色 MVP 不支持）→ `jwtx.GenerateAccessToken(u.ID, role, secret)` + `GenerateRefreshToken` → 返回 `{access_token, refresh_token, must_change_password}`（成功时 `clearFail` 清零当日计数）。**审计内联**：Login 成功 `logger.Audit(action="login", resource="user:"+userID, result="success")`；失败 `logger.AuditFailure(action="login", resource="user:"+email, result="failure")`（WARN 级，不泄露是邮箱不存在还是密码错误）。`redisTokenStore{rdb}`：`MarkUsedIfAbsent(id)` → `SetNX("user:refresh:"+id, "1", 7*24h)`（接口仅收 tokenID 拿不到 userID，value 为占位串——rotation 语义只用 bool 返回值）；`RevokeAll(userID)` → `SET user:revoked_at:{userID} time.Now().Format(RFC3339Nano) EX 604800`（单 key 写入，无 SCAN）；`RevokedAt(userID)` → GET + 解析，key 不存在返零值。`Refresh(ctx, oldToken)` → `jwtx.RotateRefreshToken(tokenStore, detector, oldToken, secret)`（第一参数是 `jwtx.TokenStore` 即 redisTokenStore——**不得传 MySQL Store，类型不匹配无法编译**），错误映射：`jwtx.ErrTokenReused`/`ErrAnomalyDetected`/`ErrTokenRevoked`/过期→401（`ErrAnomalyDetected` 附 WARN 日志），store 错误→503，成功返回新双 token。**审计内联**：Refresh 成功 `logger.Audit(action="refresh", resource="user:"+userID, result="success")`。`detector = jwtx.NewAnomalyDetector(5*time.Minute, 3)`（进程内计数，多副本限制在响应/文档中标注，J10 已知限制）。`ChangePassword(ctx, userID, old, new)`：**先查日输错锁定**（`failLocked(user:pwd_fail:{userID})`，达 5 次返 429 且不吊销不落库）→ 验旧（错→`recordFail`+401） → **先 `tokenStore.RevokeAll(userID)`（fail-closed：吊销失败直接返 503，不落新 hash——旧密码仍有效用户可重试；反向时序若落库后吊销失败，旧会话 refresh token 将存活至 7d，改密安全意义落空）** → bcrypt 新 hash（cost 默认 10）→ `db.WithTx` 内 `store.UpdatePasswordTx(ctx, tx, userID, newHash)`（password_hash 覆盖 + must_change_password 置 0）→ `logger.Audit`。**审计内联**：成功 `logger.Audit(action="password_changed", resource="user:"+userID, result="success")`；旧密码错 `logger.AuditFailure(action="password_changed", resource="user:"+userID, result="failure")`（WARN 级）。`Logout(ctx, userID)` → `tokenStore.RevokeAll(userID)` → 204（全角色可用，无需传 token；Redis 失败→503）。**审计内联**：`logger.Audit(action="logout", resource="user:"+userID, result="success")`。**密钥约定**：secret 仅从 `viper.GetString("jwt.secret")` 读取一次注入（J0，禁止字面量） |
| 4 | 确认 PASS | U5/U6 全部测试通过（含复用/异常/store 降级路径 + 改密混合不一致边界 + 全部审计断言） |
| 5 | **IMPROVE** | 审查：grep 确认 secret 无字面量；refresh 接口对 access token 误用返回 401（`jwtx.ErrTokenTypeMismatch`）；审计日志无密码/hash/token 敏感字段 |
| 6 | commit | `feat(user-svc): 登录 + Token 刷新 rotation + 改密/登出（含 login/refresh/password_changed/logout 审计） — U5,U6` |

---
**U4：service/register.go + service/events.go 首建 — 注册 Saga（含审计 register）**

> 需求：U4 注册编排 CA Saga，首建 events.go。OTP 核验与销售分配已在上一章节实现，本步将其接入 Saga。**审计内联**：注册成功/失败均写 `logger.Audit`，action=register。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/register_test.go`（mock store + mock client.Client + mock OTPService + mock Assigner + zaptest observer 审计断言）：`TestRegister_FullFlow`——预置 OTP → 注册（邮箱/密码/**name**/country/region_id/language/public_key_pem）→ users 落库（bcrypt hash 可验证、**name 随行写入**、country 为合法 ISO 3166-1 alpha-2、region 合法、customer 角色、status=active）**且 cert 三字段随 users INSERT 同事务写入**（mock Issue 返 cert_id）→ 响应含 user_id+cert_id+sales_id+sales_bind_fallback；**审计断言**：action=register，result=success；`TestRegister_SalesAutoAssigned`——无 sales_no 且 mock Assigner 返候选 → 断言新用户 sales_id=候选 ID 且随 users INSERT 同事务写入；`TestRegister_OTPMissing` → 400；`TestRegister_InvalidRole`——role=admin/senior_admin/order_tracker 等内部角色 → 400（公开端点禁止自注册内部角色，提权防线；binding 白名单 `oneof=customer supplier`，缺省 customer）；`TestRegister_EmailDuplicate`——预检查命中 → 409 **且 mock Issue 未被调、OTP 未被消耗**（二次验证仍可过）；`TestRegister_InvalidRegion` → 400；`TestRegister_InvalidCountry` → 400；`TestRegister_CAIssueFails_NoUserWritten`——mock Issue 返错 → users 无该用户、outbox 无行（CA 先行：写入前失败无残留无需补偿）→ 502/503；**审计断言**：action=register，result=failure（`AuditFailure`，WARN 级）；`TestRegister_UserWriteFails_CertRevoked`——Issue 成功后步骤 ⑤ 事务失败（mock store 注入错误）→ 断言 Revoke 被调（mock 计数）**且 users 表无记录**（事务未提交，email 释放可重新注册；1062 邮箱冲突走同路径）；`TestRegister_CompensationFails_MetricInc`——Revoke 也失败 → `user_ca_compensation_failure_total` +1 + ERROR 审计，接口仍返 5xx，孤儿证书二期定时清理（注释声明，requirements.md §4.1 崩溃边界）；`TestRegister_Supplier_PendingReview`——role=supplier 注册（同 Saga 含 CA 签发）→ status=pending_review + cert 三字段随 users INSERT 同事务写入 + **步骤⑤事务内** outbox `SupplierRegistrationSubmitted`（target_user_ids 含全部 admin/senior_admin，断言 outbox 行与 users INSERT 同事务）+ sales_id 不参与分配（恒 NULL，mock Assigner 未被调）；`TestRegister_Supplier_CAIssueFails_NoOutbox`——mock Issue 返错 → users 表无该用户 + **断言 outbox 表无 `SupplierRegistrationSubmitted` 行**（CA 先行：写入前失败无残留事件） |
| 2 | 确认 FAIL | register.go 未实现 |
| 3 | **GREEN** | `service/register.go`：`RegisterService`（store + client.Client + OTPService + assigner）。**注册 Saga 五步（CA 先行，与 requirements.md U4 / ganfanon.md §5.1"先签发、后写 user 记录（含 cert 字段）"口径一致）**：① Gin binding 校验（GC6；密码强度 min 8 含字母+数字；**name 必填**（trim 后非空，≤128，users.name NOT NULL——订单合同抬头必需）；**language 必填**（`binding:"required"`——U8 语言匹配必要条件，列 NOT NULL 无默认值）；**role 白名单 `oneof=customer supplier`，缺省 customer**——公开端点禁止自注册内部角色，binding 层拦截不进 service）→ ② **邮箱唯一预检查**：`store.GetUserByEmail` 命中 → 409（快速失败：不消耗 OTP、不调 ca-svc，前端提示邮箱已注册；并发竞态由步骤⑤ 1062 兜底）→ 核验 OTP（前置章 `OTPService.VerifyOTP`，非消耗读）→ ③ **解析销售绑定**：supplier → 跳过（sales_id 恒 NULL）；customer → 调 `assigner.Assign(ctx, email, language, salesNo)`（返回 salesID + fallback：显式绑定不校验语言，**工号无效不返 400——WARN + 回退自动分配，fallback=true 随响应透传**；无候选 → NULL + WARN）→ ④ 调 ca-svc `IssueCertificate`（3s 超时不重试，**两角色均即时签发**，**事务外调用避免长事务持锁**——签发先于任何用户行写入，无"先写 user 后签发"的持锁问题）→ ⑤ **单事务**（`db.WithTx`）：INSERT users（bcrypt hash、region_id/country 常量校验、status 按角色分流：customer→active / supplier→pending_review，requirements.md U20；**cert 三字段、sales_id 与 role 列随行直写**——签发在前故证书字段可随 INSERT 一次落库；单角色模型 role 随行写入，无独立角色行）+ 供应商注册时同事务写 `SupplierRegistrationSubmitted` outbox 事件（#31，requirements.md U20）。**不写 supplier_tags**——注册不采集能力标签，标签由管理员在审核后经 U9 端点维护（requirements.md U2/U9/U20），本 Saga 零标签逻辑。**失败语义（用户写入前无残留，不存在"用户在证不在"半成品）**：步骤 ④ 失败 → 直接返回失败（**未写任何行，无需补偿**；OTP 已消耗需重新发送，防重放合理）；步骤 ⑤ 失败（含 1062 邮箱冲突）→ 调 `RevokeCertificate` 补偿吊销（经 `compensateRevoke` 统一补偿出口，与 U13/U21 证书管理共用；ctx 以 WithoutCancel 剥离请求取消）→ 注册失败（email 未占用可重试）；补偿吊销失败 → ERROR + `user_ca_compensation_failure_total` + 审计。公钥来自前端 Web Crypto API `exportKey("spki")` 的 PEM（CL2），user-svc 仅透传，PEM 合法性由 ca-svc 校验（InvalidArgument 映射为 400）。**本步创建 `service/events.go`**：首建 `EventSupplierRegistrationSubmitted` 常量 + `AppendSupplierRegistrationSubmitted(ctx, tx, supplierID, email, name, targetUserIDs)`（**target_user_ids 由 register.go 在调用 Append 前通过 `store.GetUserIDsByRoles(["admin","senior_admin"])` 查询得到，作为参数传入**——events.go 不做业务判断不查 DB，符合"纯写入"约定；后续 U9/U15、U16-U20 向 events.go 追加其他事件，均遵循此约定）。邮箱唯一索引冲突（MySQL 1062，预检查无法消除的并发竞态）→ Revoke 补偿后映射 409；成功响应 `{user_id, email, cert_id, sales_id, sales_bind_fallback}`（sales_bind_fallback=true 表示所填销售工号未生效、系统已回退自动分配，前端据此提示用户 CL62；sales_id 为空时前端提示人工后补；supplier 恒为空/false；不自动登录，前端另行调 U5，简化响应语义）。**审计内联**：注册成功 `logger.Audit(action="register", resource="user:"+userID, result="success", field=email)`；注册失败 `logger.AuditFailure(action="register", resource="user:"+email, result="failure")`（WARN 级，含失败原因字段，不泄露密码）；补偿失败 ERROR 级审计 |
| 4 | 确认 PASS | 注册全部测试通过（含补偿路径：Issue 失败无残留 / 写入失败吊销 / 吊销失败指标 + 销售绑定接线 + 审计断言） |
| 5 | **IMPROVE** | 审查：确认注册事务不含跨服务调用（ca-svc gRPC 在事务外，避免长事务持锁）；确认密码明文不落日志与审计；确认 CA 先行顺序（Issue 在前、单事务写 user 含 cert 字段）与 requirements.md U4 / ganfanon.md §5.1 一致 |
| 6 | commit | `feat(user-svc): 注册编排 Saga（CA 先行签发 + 单事务写 user（含 cert 字段 + sales_id）+ 失败吊销补偿 + register 审计 + events.go 首建） — U2,U4` |

---
**U13/U21：service/certadmin.go — 证书管理编排（含审计 cert_revoked/cert_reissued/cert_verify）**

> 需求：U13 证书列表（不调 ca-svc，分页查 users 冗余字段，GC23 `db.Paginate`）+ 吊销/调试验签编排 ca-svc（GC8 校验操作者角色 admin/senior_admin） + U21 用户自助补发（公钥只能来自用户自己的浏览器，CL2 私钥托管模型）。吊销/补发成功后同步 users 三字段（U4 同步规则）。前端字段口径见 requirements-frontend.md AD68。**审计内联**：revoke/reissue/verify 全部记录。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/certadmin_test.go`（mock store + mock client.Client + zaptest observer 审计断言）：`TestCertList_OnlyIssued`——users 混合有/无 cert 记录 → 仅返 `cert_id IS NOT NULL` 行，响应含 `total/page/page_size`（GC23），字段 = cert_id/cert_status/cert_issued_at + user 邮箱/姓名；`TestCertList_FilterByStatus`——cert_status=revoked 筛选生效；`TestCertList_Search`——`q` 模糊匹配用户邮箱/姓名（断言 SQL LIKE 参数化，LIKE 通配符转义），可与 status 筛选叠加（AD68"按用户查询"，同 U16 客户列表模式；列表服务端分页，前端无全量数据故不可本地过滤，gateway 仅透传亦不处理）；`TestCertList_PageSizeOverflow`——page_size=101 → 400；`TestRevoke_Success`——mock client.Revoke 成功 → users.cert_status='revoked' 落库；**审计断言**：action=cert_revoked，result=success，resource=cert:{certID}，含 operator_id 字段；`TestRevoke_CANotFound` → 404；`TestReissue_Flow`——用户本人（customer/supplier 均可）提交新公钥 → 先签发新证（mock Issue）→ 三字段覆盖为新证 → 再吊销旧证（mock Revoke 计数，顺序保证无"无有效证书"窗口）；**审计断言**：action=cert_reissued，result=success，resource=user:{userID}；`TestReissue_OldAlreadyRevoked`——旧证已被管理员吊销 → 补发照常完成（ca-svc 吊销幂等）；`TestReissue_RevokeOldFails`——旧证吊销失败 → 响应仍 200（新证已生效）+ `user_ca_compensation_failure_total` +1 + ERROR 审计；`TestReissue_NoCert` → 400（无证可补，防御性：注册 Saga 保证正常用户必有证）；`TestReissue_IssueFails` → 503（旧证不动，无副作用）；`TestReissue_UpdateFails`——Issue 成功但 `UpdateCertFields` 落库失败 → 尝试 Revoke 新证补偿（补偿失败 → `user_ca_compensation_failure_total` +1 + ERROR 审计）→ 503，旧证三字段未动仍有效（与注册 Saga 同款补偿模式）；`TestDebugVerify`——mock Verify 返 valid/reason 透传；**审计断言**：action=cert_verify，result=success/failure |
| 2 | 确认 FAIL | certadmin.go 未实现 |
| 3 | **GREEN** | `service/certadmin.go`：`CertAdminService`（store + client.Client）。`ListCertificates(ctx, q)`——`SELECT cert_id, cert_status, cert_issued_at, email, name FROM users WHERE cert_id IS NOT NULL [AND cert_status=?] [AND (email LIKE ? OR name LIKE ?)] ORDER BY cert_issued_at DESC LIMIT ? OFFSET ?` + COUNT（全参数化，q 非空时拼 LIKE 并转义 %/_，requirements.md U21；实现分层：service 入口 `normalizeListPaging` 前置校验分页（page_size>100 → 400，后续列表类 service 共用），SQL 与 LIKE 转义落在 store.ListCertificates）；`Revoke(ctx, certID, reason, operatorID)`——client.Revoke → 成功后经 `store.GetUserByCertID` 定位 users 行 `UpdateCertFields(status='revoked')`（无事务单条 UPDATE，保留原 cert_issued_at；无对应 users 行的孤儿证书仅 WARN 不阻断）（ca-svc 已吊销返 success 幂等，同步亦幂等）；`Reissue(ctx, userID, publicKeyPEM)`（**用户自助**，公钥只能来自用户自己的浏览器，CL2 私钥托管模型）——查 user（含邮箱）→ 无旧证 → 400 → Issue 新证 → 覆盖三字段（**落库失败 → 经 `compensateRevoke` Revoke 新证补偿**，补偿失败 ERROR + `user_ca_compensation_failure_total` + 审计，返 503，旧证未动仍有效——与注册 Saga 补偿同模式，杜绝“新孤儿证+账面旧证”不一致）→ Revoke 旧证（同样经 `compensateRevoke`；ca-svc 幂等，旧证已吊销不报错；失败 ERROR + `user_ca_compensation_failure_total` + 审计，**不影响成功响应**——用户已持有新证，旧证残留交审计/告警跟进）；`DebugVerify(ctx, certID, docHash, sig)`——client.Verify 透传。**审计内联**：revoke 成功 `logger.Audit(action="cert_revoked", resource="cert:"+certID, result="success", field=operator_id)`；reissue 成功 `logger.Audit(action="cert_reissued", resource="user:"+userID, result="success")`，旧证吊销失败 ERROR 级审计；verify `logger.Audit(action="cert_verify", resource="cert:"+certID, result=valid/invalid)` |
| 4 | 确认 PASS | 证书管理 13 测试通过（含审计断言） |
| 5 | commit | `feat(user-svc): 证书管理编排（本地分页列表 + 吊销/用户自助补发/调试验签 + cert_revoked/cert_reissued/cert_verify 审计） — U13,U21` |

---
**U9/U15/U19/U20：service/supplier.go — 供应商标签 CRUD + 供应商列表详情 + 供应商审核（含审计 tag_*/supplier_approved/supplier_rejected）**

> 需求：U9 供应商标签 CRUD（user-svc 为权威源）+ U15 SupplierTagChanged 事件（GC18 全量标签 payload）+ U19 供应商列表/详情（搜索/筛选含能力标签）+ U20 供应商审核（approve→active / reject→disabled，附 #32 SupplierReviewCompleted 事件）。**审计内联**：tag_create/tag_update/tag_delete、supplier_approved/supplier_rejected。**events.go 追加**：AppendSupplierTagChanged + AppendSupplierReviewCompleted。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/supplier_test.go`（mock store + sqlmock + zaptest observer 审计断言）：`TestUpsertTag_CreateAndUpdate`——首次 upsert 同 supplier 新 category → store 返 created=true + 审计 action=tag_create；同 category 重复 upsert → created=false（UPDATE 不新增行，uk_supplier_category）+ 审计 action=tag_update；两路径均同事务写 outbox 行（event_type=`SupplierTagChanged`、aggregate_id=supplier_id、payload JSON 含 supplier_id + 全量 tags 数组（tag 含 category + quality_standard int）+ changed_at）；`TestUpsertTag_InvalidQualityStandard`——quality_standard=6 或 -1 → 400（枚举白名单校验，`model.ValidQualityStandard`）；`TestDeleteTag_AlsoEmits`——按 category 删除同事务写 outbox + 审计 action=tag_delete；`TestSupplierApprove`——审核 pending_review 供应商通过 → status='active' + 同事务 outbox `SupplierReviewCompleted(approved)`（target_user_ids=［供应商］，由 service 层调用 `store.GetUserByID(supplierID)` 取得后传入 Append，符合 events.go 纯写入约定）；**审计断言**：action=supplier_approved，result=success，resource=supplier:{supplierID}；`TestSupplierReject`——拒绝 → status='disabled' + `SupplierReviewCompleted(rejected)` + 审计附原因；**审计断言**：action=supplier_rejected，result=success，field=reason；`TestSupplierReview_NotPending`——非 pending_review 状态重复审核 → 409；`TestSupplierList_WithTagFilter`——按品类标签筛选；`TestSupplierList_FilterByStatus`——status=pending_review 筛选生效（AD56 待审核列表数据源）；`TestSupplierList_IncludesTags`——列表响应 items 各项含 tags 数组（按页内 supplier_id 批量聚合，非逐行 N+1） |
| 2 | 确认 FAIL | supplier.go 未实现 |
| 3 | **GREEN** | `service/supplier.go`：`SupplierService`（store）。`UpsertTag(ctx, supplierID, category, qualityStandard, operatorID)`——**品类非空/≤64 按字符计数 + 枚举白名单校验**（`model.ValidQualityStandard`，非法 → 400）→ `requireSupplier` 存在性/角色预检（不存在/非 supplier → 404，防孤儿标签经事件传播 sourcing-svc）→ 事务内 `store.UpsertSupplierTagTx`（created 分流审计：true→tag_create / false→tag_update）+ 调 `store.GetSupplierTagsTx`（**事务内读**——REPEATABLE READ 下事务外读看不到未提交变更）拿全量后 `AppendSupplierTagChanged(ctx, tx, supplierID, tags)` → **返回全量 tags**（handler 直接作为响应体，HTMX 重渲染列表省一次请求）；`DeleteTag(ctx, supplierID, category, operatorID)`——同上校验与预检 → 事务内 `store.DeleteSupplierTagTx`（按自然键，不存在自然键幂等）+ 同上 Append → 返回剩余全量 tags；`ListTags(ctx, supplierID)`——`store.GetSupplierTags`；`ListSuppliers(ctx, q)`——`store.ListSuppliers`（含 status 筛选——U20 审核工作流 AD56"待审核列表"依赖 `status=pending_review`；含标签筛选，GC23 分页；**列表响应含能力标签**（store 按页内 supplier_id 集合批量查 supplier_tags 后组装，U19/AD54 列表展示））；`GetSupplier(ctx, id)`——`store.GetSupplierByID`（含标签）；`Review(ctx, supplierID, action, reason, operatorID)`——action 白名单（approve/reject，非法 400）+ **reject 时 reason 非空校验（400，AD56 审计附原因）**→ `requireSupplier` 预检（404）+ status 非 pending_review → 409（快速失败）→ 事务内 `store.UpdateStatusTx(tx, supplierID, pending_review, active/disabled)` **条件更新**（未命中 → 409，防两个并发审核各自写入并发布冲突事件）+ service 层调 `store.GetUserByID(supplierID)` 取得 target_user_ids 后 `AppendSupplierReviewCompleted(ctx, tx, supplierID, result, targetUserIDs)`。**events.go 追加**：`EventSupplierTagChanged="SupplierTagChanged"` + `AppendSupplierTagChanged(ctx, tx, supplierID, tags)`；`EventSupplierReviewCompleted="SupplierReviewCompleted"` + `AppendSupplierReviewCompleted(ctx, tx, supplierID, result, targetUserIDs)`（**tags/target_user_ids 均由调用方查询后传入**，events.go 不查 DB，符合"纯写入"约定）。**审计内联**：tag 操作 `logger.Audit(action="tag_create"/"tag_update"/"tag_delete", resource="supplier:"+supplierID, result="success", field=category)`（对外不暴露 tagID，自然键定位）；审核 `logger.Audit(action="supplier_approved"/"supplier_rejected", resource="supplier:"+supplierID, result="success", field=reason/operator_id)` |
| 4 | 确认 PASS | 标签 CRUD + 事件同事务 + 供应商审核测试通过（含审计断言） |
| 5 | commit | `feat(user-svc): 供应商标签 CRUD + 供应商列表详情 + 审核编排（含 SupplierTagChanged/SupplierReviewCompleted 事件 + tag_*/supplier_approved/rejected 审计） — U9,U15,U19,U20` |

---
**U16/U17：service/customer.go — 客户管理（含审计 sales_assigned 换绑）**

> 需求：U16 客户列表（搜索/筛选/分页）+ 详情（仅基础信息，**不含订单统计**，requirements.md U16）+ U17 销售绑定/变更（旧值覆盖，**换绑仅 admin/senior_admin**——销售无权换绑客户销售，含本人名下客户，requirements.md U17）。**审计内联**：sales_assigned（换绑）。**events.go 追加**：AppendUserNameChanged（姓名变更同事务写 #U12 事件）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/customer_test.go`（mock store + zaptest observer 审计断言）：`TestCustomerList_SearchFilterPaginate`（邮箱/姓名模糊搜、分页默认 page_size=20/上限 100 超限 400，GC23）；`TestCustomerList_SalesScoped`——sales 角色仅返回本人名下客户（q.SalesID=operatorID 过滤断言）；`TestCustomerDetail_BasicOnly`（返回基础信息+sales_id+country+region，**断言响应不含订单统计字段**，requirements.md U16）；`TestCustomerDetail_SalesNotOwner`——sales 查非本人名下客户 → 403（U16 数据范围口径：销售仅见本人名下客户）；`TestBindSales`——管理员为客户换绑 sales_id（旧值覆盖）；`TestBindSales_SalesForbidden`——sales 角色调换绑（含本人名下客户）→ 403（**换绑仅 admin/senior_admin**，销售无权更换客户销售，requirements.md U17）；`TestBindSales_InvalidTarget`——salesID 指向不存在/非销售/已禁用用户 → 400（与 U3 注册显式绑定同口径）；`TestBindSales_InvalidCustomer`——customerID 不存在或非客户角色 → 404（与 GetCustomer 同口径，审查 H1：UpdateSalesID 无条件覆盖，缺此校验会把 sales_id 写到非客户行或静默假成功）；**审计断言**：action=sales_assigned，result=success，resource=user:{customerID}，field=sales_id；`TestUpdateMyName_EmitsEvent`——编辑姓名同事务写 `UserNameChanged` outbox（U12 事件配套，sqlmock 断言 aggregate_id=user_id + payload user_id/new_name + 审计 user_name_changed）；**另设 `TestUpdateMyName_Validation`**——trim 后空/超 128 字符 → 400 不落库，用户不存在返哨兵 `model.ErrUserNotFound`；**另设详情边界**：`TestCustomerDetail_SalesNotOwner` 内含非客户角色经详情端点访问 → 404 |
| 2 | 确认 FAIL | customer.go 未实现 |
| 3 | **GREEN** | `service/customer.go`：`CustomerService`（store）。`ListCustomers(ctx, q, operatorID, operatorRole)`——`store.ListCustomers`（search=邮箱/姓名 LIKE 参数化、role 固定 customer、**operatorRole=sales 时 q.SalesID=operatorID 过滤——销售仅见本人名下客户，与 AD24 订单侧口径一致；admin/senior_admin 不受限，U16 修订口径**、`db.Paginate`，GC23；分页前置校验复用 `normalizeListPaging`（page_size>100/page<0 → 400 且不查库，与 U13/U19 共用））；`GetCustomer(ctx, id, operatorID, operatorRole)`——`store.GetUserByID`（仅基础信息，**不含订单统计**——user-svc 无 order-svc 调用路径，订单统计由 gateway SSR 聚合或前端二次请求 order-svc，requirements.md U16）+ **不存在或非客户角色 → 404（路径对象恒为客户，同 supplier.requireSupplier 口径）** + **operatorRole=sales 且非本人名下客户 → 403（U16 数据范围口径：销售仅见本人名下客户）**；`BindSales(ctx, customerID, salesID, operatorID, operatorRole)`——**换绑仅 admin/senior_admin**：operatorRole=sales → 直接 403（**销售无权换绑客户销售，含本人名下客户**——销售是被分配者，不是分配决策者，requirements.md U17；不做资源归属判断，一律拒绝）→ **客户校验（审查 H1）**：`store.GetUserByID(customerID)` 不存在或非 customer 角色 → 404（与 GetCustomer 同口径，防止 sales_id 写到非客户行或手误 ID 静默假成功）→ **目标合法性校验**：`store.GetUserByID(salesID)` 校验 `u.Role=sales AND status=active`（角色直存 users 行，无需额外角色查询）（否则 400——与 U3 注册显式绑定同口径，防止客户绑到禁用员工/非销售账号，破坏 N3/N5 聊天路由与 U8 负载统计）→ **事务内** `store.UpdateSalesID`（store 签名持 tx，经 withTx 注入，TxFunc 分层纪律；简单覆盖，U17 换绑语义；审计复用 assign.go `auditActionSalesAssigned` 常量）；`UpdateUserName(ctx, userID, newName)`——`store.GetUserByID` 存在性校验（未命中返哨兵 `model.ErrUserNotFound` → handler 404）→ trim 后非空/≤128 校验（`maxNameLen` 按字符计数，同 supplier `validCategory` 口径，GC6 服务端兜底）→ 事务内 `store.UpdateUserNameTx` + `appendUserNameChanged`（GC18 payload：user_id+new_name）→ **审计内联** `logger.Audit(action="user_name_changed", resource="user:"+userID, result="success")`（U11 账号管理口径）。**权限在 handler 层**（仅本人——路径无 id，user_id 即操作者，见 handler 表）；返回新 name。**events.go 追加**：`eventUserNameChanged="UserNameChanged"` 常量与 EventTypeMap 映射已在 U4 首建时预定义，本步补 `userNameChangedPayload` + `appendUserNameChanged(ctx, tx, userID, newName)`（纯写入，不查 DB）。**审计内联**：换绑 `logger.AuditWithFields(action="sales_assigned", resource="user:"+customerID, result="success", field=sales_id/operator_id)` |
| 4 | 确认 PASS | 客户管理测试通过（含审计断言，`go test -race` 全量通过） |
| 5 | commit | `feat(user-svc): 客户管理编排（列表/详情/换绑 + UserNameChanged 事件 + sales_assigned 审计） — U16,U17` |

---
**U18：service/staff.go — 员工管理 + seed-admin 引导（含审计 staff_created/updated/disabled/enabled/role_changed）**

> 需求：U18 员工列表/详情/创建/编辑/禁用启用 + 首个管理员引导（`user-svc seed-admin` CLI 子命令，BOOTSTRAP_ADMIN_* env 注入，幂等）。U19（供应商列表/详情 REST）已在 service/supplier.go + supplier_handler.go 实现，不在本步。**审计内联**：staff_created/staff_updated/staff_disabled/staff_enabled/role_changed（角色变更经编辑端点承载，AD65）。**seed-admin 引导逻辑**放在 service/staff.go（cmd/seedadmin.go 只做 os.Args 分流与 env 读取，调 staffSvc.SeedAdmin）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `service/staff_test.go`（mock store + zaptest observer 审计断言）：`TestStaffCRUD`——创建（邮箱+密码+姓名+工号 employee_no+region_id/country+language+角色限定 5 内部角色，禁止创建 customer/supplier；**断言落库 must_change_password=1**，初始密码由创建者指定故首登必换，requirements.md U18；region_id/country/language 缺省 → 400，三列 NOT NULL 无默认值；**另设 `TestStaffCreate_Validation`**——11 子用例：弱密码三种（少于 8 位/纯数字/纯字母）、姓名为空、工号为空、region_id 缺省+非法、country 非法、language 非法、禁止创建 customer/supplier → 均 400 不落库）/编辑（**含角色变更，AD65**：`StaffUpdateReq` 可带 role 字段，变更经事务内 `UpdateRoleTx` 落 users.role 并审计 action=role_changed，resource=user:{userID}——角色分配无独立端点；**编辑含 name 变更时同事务写 UserNameChanged outbox**——事件为审计账（订单冗余名称列为下单时一次性快照，不随事件回写，ganfanon.md S4/S5 快照口径），与 U16 本人改名同口径；**事件路径用 `TestStaffUpdate_NameChanged_EmitsEvent`（sqlmock 真实事务断言 UPDATE + outbox INSERT 同事务），`TestStaffUpdate_Basic` 用未变更姓名避开事件路径（fakeWithTx 传 nil tx）；另设 `TestStaffUpdate_InvalidRole`**——改为 customer → 400 不吊销，目标不存在 → 404）/禁用（status=disabled 且登录拒绝回归 + **断言 tokenStore.RevokeAll 被调——refresh 不校验 status，不吊销则被禁用者既有 refresh 可持续续期 7d**）/启用（不吊销）——落为 `TestStaffSetStatus` 4 子用例（禁用成功断言先吊销、启用不吊销、吊销失败状态不变 → 503、目标不存在 → 404）；**审计断言**：action=staff_created/staff_updated/staff_disabled/staff_enabled，result=success；**另设 `TestStaffUpdate_RoleChange`**——带 role 更新 → RevokeAll 先被调（fail-closed 先吊销后落库）+ UpdateRoleTx 被调 + 审计 action=role_changed；**另设 `TestStaffUpdate_RoleChange_RevokeFails`**——RevokeAll 失败 → 503 且 UpdateRoleTx 未被调（角色未变更，重试可恢复）；`TestStaffCreate_WeakPassword`——密码少于 8 位或纯数字/纯字母 → 400（与注册同款强度校验：min 8 含字母+数字）；`TestStaffCreate_DuplicateEmail` → 409；`TestStaffCreate_DuplicateEmployeeNo` → 409；`TestSeedAdmin_CreatesWhenAbsent`——无 senior_admin → 事务创建（role=senior_admin、must_change_password=1、cert 三字段 NULL、region_id/country/language 取 env 经注册同款常量校验）；**审计断言**：action=staff_created，result=success，field=bootstrap；`TestSeedAdmin_MissingEnv`——任一 BOOTSTRAP_ADMIN_* 缺失 → fail-fast（env 读取在 cmd 层，service 层以配置字段缺省等价校验，7 子用例）；`TestSeedAdmin_Idempotent`——已存在 senior_admin → 跳过不创建不报错；`TestSeedAdmin_InvalidRegion`——BOOTSTRAP_ADMIN_REGION_ID 非法值（0/10/负数）→ fail-fast（与注册同款常量校验）；`TestSeedAdmin_InvalidCountry`——BOOTSTRAP_ADMIN_COUNTRY 非法值（"XX"/超长/空）→ fail-fast（ISO 3166-1 alpha-2 白名单校验） |
| 2 | 确认 FAIL | staff.go 未实现 |
| 3 | **GREEN** | `service/staff.go`：`StaffService`（store + tokenStore `jwtx.TokenStore`——角色变更/禁用吊销会话用，与 authSvc 共用 `NewRedisTokenStore(rdb)` 实例；seed-admin 最小装配传 nil，`SeedAdmin` 不触碰 tokenStore，构造注释声明）。`ListStaff(ctx, q)`——`store.ListStaff`（GC23 分页）；`GetStaff(ctx, id)`——`store.GetUserByID` + `getStaffUser` 员工角色预检（不存在/非员工 → 404，同 customer/supplier 详情口径）；`Create(ctx, req)`——密码强度校验（与注册同款：min 8 含字母+数字，弱密码 400）+ 校验 region_id/country/language（同注册常量校验——country 须经 ISO 3166-1 alpha-2 白名单校验，region_id 须经固定区域映射常量校验，**三列均 NOT NULL 无默认值不可缺省**）+ bcrypt（超 72 字节 → 400，同注册）+ 置 `must_change_password=1`（requirements.md U18/U6；自注册的客户/供应商密码自设，恒为 DEFAULT 0 无需处理）+ 工号 trim 非空且 ≤32（VARCHAR(32)）+ 角色限定 5 内部角色（禁止 customer/supplier）+ `store.CreateUserTx`（role 随行写入，单角色模型无独立角色行）；`Update(ctx, id, req)`——req.role 非空时 **先 `tokenStore.RevokeAll(userID)`（fail-closed 先吊销后落库，对齐改密时序；吊销失败 → 503 且角色不变更）** → 事务内 `store.UpdateUserTx`（name/language 事务变体，本步新增，与 name 事件/UpdateRoleTx 同事务；**name 变更时同事务 `appendUserNameChanged`**（审计账：订单冗余名称列为下单时一次性快照不随事件回写，ganfanon.md S4/S5 快照口径，requirements.md U18）+ `store.UpdateRoleTx`（**单角色模型就是一条 UPDATE users.role**——**角色必须在下次登录时生效**：pkg/jwtx `RotateRefreshToken` 沿用旧 token 的 role claim（新 token 取 `oldclaims.Role`），角色仅 Login 时从 users.role 重读，不吊销则变更/降级后旧 role 存活至 refresh token 过期 7d；RevokeAll 强制重新登录，满足 AD65"变更后立即生效"）→ 审计 role_changed（AD65 角色分配经编辑端点完成；RevokeAll 成功后 UpdateRoleTx 失败 → 503 混合状态：会话已吊销但角色未变，重试可恢复，注释声明）；`SetStatus(ctx, id, action, operatorID)`——action 字符串 disable/enable（其他 → 400）；disable → **先 `tokenStore.RevokeAll(userID)`**（禁用即吊销全部会话，fail-closed：吊销失败 → 503 且状态不变）→ status=disabled + disabled_at；action=enable → status=active + 清 disabled_at；`SeedAdmin(ctx, cfg SeedAdminConfig)`（env 读取在 cmd 层后传入不落仓库；失败返裸错误，CLI 边界无 HTTP 语义）——查 users 是否已有 senior_admin（`GetUserIDsByRoles` 非空）：有则记 INFO 退出 0（**幂等，不覆盖不报错**）；无则事务 INSERT users（bcrypt、region_id/country/language 取 env 并经注册同款常量校验、status=active、`must_change_password=1`、cert 三字段 NULL、employee_no 取 env、**role=senior_admin 随行写入**）。**审计内联**：创建 `logger.Audit(action="staff_created", resource="user:"+userID, result="success", field=role/operator_id)`；编辑/角色变更 `logger.Audit(action="staff_updated"/"role_changed", ...)`（role 变更时 action=role_changed，满足 U11 角色变更/权限变更口径）；禁用/启用 `logger.Audit(action="staff_disabled"/"staff_enabled", ...)`；seed-admin `logger.Audit(action="staff_created", resource="user:"+userID, result="success", field=bootstrap)` |
| 4 | 确认 PASS | 员工管理 + seed-admin 测试通过（含审计断言）；`go vet` + user-svc 全量 `go test -race` 通过（含 store ListStaff escapeLike 修复、UpdateUserTx 新增、ListStaff store 测试通配符断言更新） |
| 5 | commit | `feat(user-svc): 员工管理 + seed-admin 引导编排（含 staff_created/updated/disabled/enabled/role_changed 审计） — U18` |

---
**handler/router.go — 健康检查 + 路由注册 + 中间件挂载 + h2c 分流骨架**

> 需求：GC1 健康检查、路由统一注册、中间件挂载（AuthFromHeaders/RequireRole）、h2c 分流骨架。**不挂限流**——限流是 gateway 职责（GW3；§2.3 规定 pkg/middleware 被依赖方仅 gateway），入站边界靠 NetworkPolicy（:8081 仅放行 gateway/notify-svc）。**handler 层第一文件，依赖 service 层全部完成**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/router_test.go`（httptest）：`TestHealthAndReady`——`/health` 经 router 返回 200 `{"status":"ok"}`；`/ready` 经 router 注入失败 checker 后 503 `{"status":"not ready","errors":[...]}`（mysql checker 以 sqlmock 注入 ping 失败 + miniredis 正常；全过 200 用 fake checker 直测 `ReadyHandler`）。`TestGRPCDispatch`——`NewServer(engine, nil)` 直接 ServeHTTP：HTTP/2 请求（`r.ProtoMajor=2` + `Content-Type: application/grpc`）→ 503（gRPC 分流占位，nil grpcServer，非 Gin 404）；HTTP/1.1 请求 → 进入 Gin（/health 200）。`TestRoutes_RequireRoleMatrix` 移至 auth_handler 步（首个业务路由时首版断言，各 handler 步逐次扩展：员工 senior_admin、客户 sales/admin/senior_admin、供应商/证书 admin/senior_admin、登录/注册/OTP/刷新公开） |
| 2 | 确认 FAIL | router.go 未实现 |
| 3 | **GREEN** | `handler/router.go`：`NewRouter(deps Deps) *gin.Engine`（**Deps 结构体构造注入**——gin.Engine 无 DI 机制，“注入”即构造函数参数：database/rdb/tracerProvider 与各 service 集中一个 `Deps` 结构体，service 字段随各 handler 步逐次添加）。**handler 采用 Handler 结构体模式**：每 handler 文件定义消费方窄接口（本文件所调 service 方法子集，service 为具体结构体，handler 测试靠窄接口 mock——同 service 层 otpVerifier/salesAssigner 惯例）+ 结构体 + 构造函数（如 `NewAuthHandler(deps.AuthSvc, deps.RegisterSvc, deps.OTPSvc)`），router.go 构建各 Handler 后注册方法值（`public.POST("/login", authH.Login)`）。中间件链：recovery → trace（OTel：otelgin 入站 HTTP span）——**AuthFromHeaders 不挂全局**（/health /ready 探针无认证头），随 self/admin 组创建时挂组级。**不挂限流**——user-svc 只接收 gateway（REST）与 notify-svc（gRPC）流量，per-IP 令牌桶会把全部终端用户折叠进少量 gateway Pod IP 共享桶导致集体误限 429，且与 gateway GW3 限流双层叠加互相不知情；限流统一收敛在 gateway，user-svc 边界由 NetworkPolicy 保证。（**不挂 CORS**——§13.16 CORS 属 gateway/MinIO 职责，user-svc 仅被 gateway/notify-svc 调用；**无审计中间件**——审计走 service 层 `logger.Audit` 内联，pkg/middleware 仅提供 ratelimit。）路由分组：`/health`（`health.HealthHandler()`）+ `/ready`（`health.ReadyHandler(health.NewMySQLChecker(deps.DB), health.NewRedisChecker(deps.RDB))`——checker 必须实例化传入，传构造函数无法编译；**Kafka 不纳入**——outbox 先落 MySQL）；public/self/admin 组随各 handler 步创建并挂组级门禁（本步无业务路由不建空组——Gin 空组无作用且未使用变量无法编译）：public 组 `/api/v1/auth/*`（登录/注册/OTP/刷新，无门禁）；self 组 `/api/v1` 前缀 + AuthFromHeaders（登录态——`PUT /api/v1/users/me/name` 与 `/api/v1/users/me/certificate/reissue` 均仅本人、无角色门禁：路径无 id，user_id 取自认证上下文，无资源归属校验）；admin 组 `/api/v1/admin/*` + AuthFromHeaders + 逐端点 RequireRole。**h2c 分流骨架**：`NewServer(engine *gin.Engine, grpcServer http.Handler) http.Handler`——仅分流谓词：`r.ProtoMajor==2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc")` → `grpcServer.ServeHTTP(w,r)`（grpcServer 为 nil 时返 503，装配步传真实 server——grpc.Server 实现 http.Handler 接口直接传入）否则 engine.ServeHTTP；**h2c 由装配步 `http.Server.Protocols.UnencryptedHTTP2=true` 开启（Go 1.24+ 原生，golang.org/x/net/http2/h2c 已废弃）**。**各 handler 文件逐步追加路由注册**（如 auth_handler.go 步构建 authH 并追加 `/api/v1/auth/login` 等） |
| 4 | 确认 PASS | 健康检查 + 分流骨架测试通过（门禁矩阵随 auth 步起） |
| 5 | commit | `feat(user-svc): handler/router.go（健康检查 + 路由注册 + 中间件挂载 + h2c 分流骨架） — GC1` |

---
**handler/auth_handler.go — 登录/刷新/改密/登出/OTP 发送/注册 handler**

> 需求：U2 OTP 发送 + U4 注册 + U5 登录 + U6 刷新/改密/登出 的 REST handler（**OTP 核验仅注册 Saga 内部消费，无公开 verify 端点**，见 U2 章 GREEN）。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `AuthHandler.OTPSend` | binding `OTPSendReq{email}`（GC6）→ 调 `otpSvc.SendOTP(ctx, email)` → 成功 204；429（限频）/503（SMTP/Redis 失败，已回滚限频配额，前端可立即重试，CL59）走 `apperr.NewErrorResponse` |
| `AuthHandler.Register` | binding `RegisterReq{email, password, name, country, region_id, language, public_key_pem, role, sales_no?}`（密码强度校验；**name/language 必填**——name 为订单合同抬头必需且 users.name NOT NULL（trim 后非空 ≤128），language 为 U8 语言匹配必要条件列 NOT NULL；**role 白名单 `oneof=customer supplier`，缺省 customer**——公开端点提权防线，内部角色 → 400）→ 调 `registerSvc.Register(ctx, req)` → 成功 201 `{user_id, email, cert_id, sales_id, sales_bind_fallback}`（工号无效不返 400，回退标志供前端 CL62 提示）；400（参数/OTP/非法 role）/409（邮箱重复）/503（CA 失败） |
| `AuthHandler.Login` | binding `LoginReq{email, password}` → 调 `authSvc.Login(ctx, email, password)` → 成功 200 `{access_token, refresh_token, must_change_password}`；401（凭证错）/403（disabled/pending_review） |
| `AuthHandler.Refresh` | binding `RefreshReq{refresh_token}` → 调 `authSvc.Refresh(ctx, refreshToken)` → 成功 200 `{access_token, refresh_token}`；401（复用/过期/异常吊销）/503（store down） |
| `AuthHandler.ChangePassword` | 从 ctx 取 userID（`CtxUserID(c)`）+ binding `ChangePasswordReq{old_password, new_password}` → 调 `authSvc.ChangePassword(ctx, userID, old, new)` → 成功 204；401（旧密码错）/503（吊销或更新失败） |
| `AuthHandler.Logout` | 从 ctx 取 userID → 调 `authSvc.Logout(ctx, userID)` → 成功 204；503（Redis 失败） |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/auth_handler_test.go`（httptest + 窄接口 mock：`NewAuthHandler(mockAuthSvc, mockRegisterSvc, mockOTPSvc)` 后直接调方法）：每个 handler 方法测成功 + 主要错误路径（如 `TestHandleLogin_Success`、`TestHandleLogin_WrongPassword`、`TestHandleLogin_BindingInvalid`（非邮箱格式 → 400，GC6 binding 层用例，自 service 层移入）、`TestHandleRegister_OTPMissing`、`TestHandleRegister_InvalidRole`（role=admin → 400）等）；断言响应 JSON 结构符合 FW10 `{code, message, trace_id}`；`TestRoutes_RequireRoleMatrix` 首版（router_test.go 扩展）——auth 端点门禁：4 公开（otp/send、register、login、refresh）无认证可达、2 self（change-password、logout）缺 X-User-ID → 401（员工/客户/供应商/证书门禁断言随各自 handler 步追加） |
| 2 | 确认 FAIL | auth_handler.go 未实现 |
| 3 | **GREEN** | `handler/auth_handler.go`：定义消费方窄接口（authSvc/registerSvc/otpSvc——本文件所调 service 方法子集，handler 测试 mock 依赖）+ `AuthHandler` 结构体 + `NewAuthHandler(authSvc, registerSvc, otpSvc) *AuthHandler`；按上表 6 个方法实现。每个方法遵循"binding → 调 service → 错误映射 → 响应"四步；错误响应收敛为 handler 包共享辅助 `respondError(c, appErr)`（handler/response.go：`apperr.HTTPStatus` + `NewErrorResponse` + `TraceIDFromCtx` 三连，FW10）。在 `handler/router.go` 构建 `authH := NewAuthHandler(deps.AuthSvc, deps.RegisterSvc, deps.OTPSvc)`；创建 public 组 `/api/v1/auth`（无门禁）注册 `/api/v1/auth/otp/send`、`/api/v1/auth/register`、`/api/v1/auth/login`、`/api/v1/auth/refresh`；创建 self 组 `/api/v1`（+ AuthFromHeaders）注册 `/auth/change-password`、`/auth/logout`（登录态，全角色） |
| 4 | 确认 PASS | auth handler 全部测试通过 |
| 5 | commit | `feat(user-svc): handler/auth_handler.go（登录/刷新/改密/登出/OTP 发送/注册 6 个 handler） — U2,U4,U5,U6` |

---
**handler/cert_handler.go — 证书列表/吊销/调试验签 handler（U13 管理员 REST）**

> 需求：U13 证书管理管理员 REST。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `CertHandler.List` | binding `ListQuery{page, page_size, status?, q?}`（GC23，page_size 上限 100）→ 调 `certAdminSvc.ListCertificates(ctx, q)` → 成功 200 `{items, total, page, page_size}` |
| `CertHandler.Revoke` | path `certID` + binding `RevokeReq{reason}` + 从 ctx 取 operatorID → 调 `certAdminSvc.Revoke(ctx, certID, reason, operatorID)` → 成功 204；404（cert 不存在） |
| `CertHandler.Verify` | binding `VerifyReq{cert_id, document_hash, signature}` → 调 `certAdminSvc.DebugVerify(ctx, certID, docHash, sig)` → 成功 200 `{valid, reason}` |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/cert_handler_test.go`：每个 handler 方法测成功 + 错误路径 + 403（非 admin/senior_admin）；`TestHandleCertList_PageSizeOverflow`——page_size=101 → 400 |
| 2 | 确认 FAIL | cert_handler.go 未实现 |
| 3 | **GREEN** | `handler/cert_handler.go`：定义 certAdminSvc 窄接口 + `CertHandler` 结构体 + `NewCertHandler(certAdminSvc) *CertHandler`；按上表 3 个方法实现。在 `handler/router.go` 构建 `certH := NewCertHandler(deps.CertAdminSvc)`，创建 admin 组 `/api/v1/admin`（+ AuthFromHeaders + 逐端点 RequireRole）注册 `GET /api/v1/admin/certificates`、`POST /api/v1/admin/certificates/:certID/revoke`、`POST /api/v1/admin/certificates/verify`（均 `RequireRole(admin, senior_admin)`，GC8 敏感操作校验操作者角色） |
| 4 | 确认 PASS | cert handler 全部测试通过 |
| 5 | commit | `feat(user-svc): handler/cert_handler.go（证书列表/吊销/调试验签 3 个 handler） — U13` |

---
**handler/user_handler.go — 姓名变更（U16）+ 证书自助补发（U21）handler**

> 需求：U16 姓名变更（**仅本人**——任何角色改自己名；管理员改员工名走 U18）+ U21 证书自助补发（登录态、仅本人、无角色门禁）。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `UserHandler.UpdateMyName` | 无 path 参数——从 ctx 取 userID（认证上下文，**仅本人由路径构造保证**，无 403 分支）+ binding `UpdateMyNameReq{name string required}`（服务端 trim 后非空、≤128，否则 400）→ 调 `customerSvc.UpdateUserName(ctx, userID, name)` → 成功 200 返回 `{name}`（HTMX 就地更新展示）；404（用户不存在） |
| `UserHandler.CertReissue` | 从 ctx 取 userID（仅本人）+ binding `ReissueReq{public_key_pem}` → 调 `certAdminSvc.Reissue(ctx, userID, publicKeyPEM)` → 成功 200 `{cert_id, certificate}`；400（无证可补）/503（Issue 失败） |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/user_handler_test.go`：`TestHandleUpdateMyName_Success`——本人改自己姓名 200 且响应含新 name（user_id 取自认证上下文，路径无 id）；`TestHandleUpdateMyName_MissingName`——name 空/纯空格/超 128 → 400；`TestHandleUpdateMyName_NotFound`——token 对应用户不存在 → 404；`TestHandleCertReissue_Success`；`TestHandleCertReissue_NoCert` → 400 |
| 2 | 确认 FAIL | user_handler.go 未实现 |
| 3 | **GREEN** | `handler/user_handler.go`：`UserHandler` 结构体（依赖 customerSvc/certAdminSvc 窄接口）+ `NewUserHandler(customerSvc, certAdminSvc) *UserHandler`；按上表 2 个方法实现。在 `handler/router.go` 构建 `userH := NewUserHandler(deps.CustomerSvc, deps.CertAdminSvc)`，self 组（`/api/v1` + AuthFromHeaders）注册 `PUT /api/v1/users/me/name`（姓名变更，登录态、仅本人、无角色门禁——路径无 id，user_id 取自认证上下文）、`POST /api/v1/users/me/certificate/reissue`（登录态、仅本人、无角色门禁） |
| 4 | 确认 PASS | user handler 全部测试通过 |
| 5 | commit | `feat(user-svc): handler/user_handler.go（姓名变更 + 证书自助补发 2 个 handler） — U16,U21` |

---
**handler/customer_handler.go — 客户管理 handler**

> 需求：U16 客户列表/详情 + U17 销售绑定/变更。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `CustomerHandler.List` | binding `ListQuery{page, page_size, q?}`（GC23）+ 从 ctx 取 operatorID/role → 调 `customerSvc.ListCustomers(ctx, q, operatorID, role)`（sales 仅见本人名下客户）→ 成功 200 `{items, total, page, page_size}` |
| `CustomerHandler.Detail` | path `id` + 从 ctx 取 operatorID/role → 调 `customerSvc.GetCustomer(ctx, id, operatorID, role)`（sales 非本人名下 → 403）→ 成功 200（基础信息+sales_id+country+region，**不含订单统计**） |
| `CustomerHandler.BindSales` | path `id` + binding `BindSalesReq{sales_id}` + 从 ctx 取 operatorID/role → 调 `customerSvc.BindSales(ctx, id, salesID, operatorID, role)`（GC8 归属校验在 service 内：sales 仅本人名下客户）→ 成功 204；403（销售操作非本人名下客户） |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/customer_handler_test.go`：`TestHandleCustomerList_SearchFilterPaginate`；`TestHandleCustomerList_SalesScoped`（mock service 断言收到 operatorID/role）；`TestHandleCustomerDetail_BasicOnly`（**断言响应不含订单统计字段**）；`TestHandleBindSales_Success`；`TestHandleBindSales_Forbidden`（customer 角色 403）；`TestHandleBindSales_SalesForbidden`（sales 角色调换绑含本人名下客户 → 403，**换绑仅 admin/senior_admin**，门禁接线断言）；`TestHandleBindSales_InvalidTarget`（目标非 active 销售 → 400） |
| 2 | 确认 FAIL | customer_handler.go 未实现 |
| 3 | **GREEN** | `handler/customer_handler.go`：`CustomerHandler` 结构体 + `NewCustomerHandler(customerSvc) *CustomerHandler`；按上表 3 个方法实现。在 `handler/router.go` 构建 `customerH := NewCustomerHandler(deps.CustomerSvc)`，admin 组注册 `GET /api/v1/admin/customers`、`GET /api/v1/admin/customers/:id`、`PUT /api/v1/admin/customers/:id/sales`（均 `RequireRole(sales, admin, senior_admin)`） |
| 4 | 确认 PASS | customer handler 全部测试通过 |
| 5 | commit | `feat(user-svc): handler/customer_handler.go（客户列表/详情/换绑 3 个 handler） — U16,U17` |

---
**handler/staff_handler.go — 员工管理 handler + seed-admin CLI**

> 需求：U18 员工列表/详情/创建/编辑（含角色变更，AD65）/禁用启用。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `StaffHandler.List` | binding `ListQuery{page, page_size, q?}` → 调 `staffSvc.ListStaff(ctx, q)` → 成功 200 `{items, total, page, page_size}`（响应剔除 password_hash 等敏感字段） |
| `StaffHandler.Create` | binding `StaffCreateReq{email, password, employee_no, name, role, region_id, country, language}`（密码强度同注册：min 8 含字母+数字；**name 必填 trim 非空 ≤128**——users.name NOT NULL；角色限定 5 内部角色，禁止 customer/supplier；region_id/country/language 必填——三列 NOT NULL 无默认值）+ 从 ctx 取 operatorID → 调 `staffSvc.Create(ctx, req, operatorID)` → 成功 201；400（弱密码/非法角色/非法 region 或 country 缺省）；409（邮箱/工号重复） |
| `StaffHandler.Get` | path `id` → 调 `staffSvc.GetStaff(ctx, id)` → 成功 200（响应剔除 password_hash） |
| `StaffHandler.Update` | path `id` + binding `StaffUpdateReq{name?, language?, role?}`（role 非空时校验 5 内部角色）+ 从 ctx 取 operatorID → 调 `staffSvc.Update(ctx, id, req, operatorID)`（role 变更经 UpdateRoleTx + role_changed 审计，AD65）→ 成功 204 |
| `StaffHandler.SetStatus` | path `id` + path `action`（disable\|enable）+ 从 ctx 取 operatorID → 调 `staffSvc.SetStatus(ctx, id, action, operatorID)` → 成功 204 |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/staff_handler_test.go`：每个 handler 方法测成功 + 错误路径 + 403（非 senior_admin）；`TestHandleStaffCreate_WeakPassword`（密码纯数字/少于 8 位 → 400）；`TestHandleStaffCreate_DuplicateEmail` → 409；`TestHandleStaffCreate_DuplicateEmployeeNo` → 409；`TestHandleStaffCreate_InvalidRole`（创建 customer/supplier）→ 400；`TestHandleStaffUpdate_RoleChange`——带 role 字段更新 → 204 且 mock service 收到 role（无独立 role 端点的回归防护）；`TestHandleStaffUpdate_InvalidRole`（改 customer/supplier）→ 400 |
| 2 | 确认 FAIL | staff_handler.go 未实现 |
| 3 | **GREEN** | `handler/staff_handler.go`：`StaffHandler` 结构体 + `NewStaffHandler(staffSvc) *StaffHandler`；按上表 5 个方法实现。在 `handler/router.go` 构建 `staffH := NewStaffHandler(deps.StaffSvc)`，admin 组注册 `GET/POST /api/v1/admin/staff`、`GET/PUT /api/v1/admin/staff/:id`、`POST /api/v1/admin/staff/:id/disable|enable`（均 `RequireRole(senior_admin)`，AD63）。**cmd/seedadmin.go**：`runSeedAdmin()` 实现——读 `BOOTSTRAP_ADMIN_EMAIL/BOOTSTRAP_ADMIN_PASSWORD/BOOTSTRAP_ADMIN_NAME/BOOTSTRAP_ADMIN_EMPLOYEE_NO/BOOTSTRAP_ADMIN_REGION_ID/BOOTSTRAP_ADMIN_COUNTRY/BOOTSTRAP_ADMIN_LANGUAGE` 共 7 个 env（任一缺失 fail-fast，同 J0 精神不落仓库）→ 调 `staffSvc.SeedAdmin(ctx, env)` → 退出 0 |
| 4 | 确认 PASS | staff handler + seed-admin CLI 测试通过 |
| 5 | commit | `feat(user-svc): handler/staff_handler.go（员工列表/详情/创建/编辑含角色变更/禁用启用 5 个 handler + seed-admin CLI） — U18` |

---
**handler/supplier_handler.go — 供应商标签 CRUD + 供应商列表详情审核 handler**

> 需求：U9 供应商标签 CRUD + U19 供应商列表/详情 + U20 供应商审核。**每个 handler 方法简要构建过程如下**：

| Handler 方法 | 构建过程 |
|--------------|---------|
| `SupplierHandler.TagList` | path `id` → 调 `supplierSvc.ListTags(ctx, id)` → 成功 200 `[{id, category, quality_standard}]`（id 仅展示定位，操作按自然键 category） |
| `SupplierHandler.Upsert` | path `id` + binding `TagUpsertReq{category string required, quality_standard int required}` → 调 `supplierSvc.UpsertTag(ctx, id, category, quality_standard, operatorID)`（operatorID 取自 CtxUserID）→ 成功 200 返回更新后全量 tags（创建/更新同端点，upsert 语义） |
| `SupplierHandler.Delete` | path `id, category` → 调 `supplierSvc.DeleteTag(ctx, id, category, operatorID)` → 成功 200 返回剩余全量 tags |
| `SupplierHandler.List` | binding `ListQuery{page, page_size, q?, tag?, status?}` → 调 `supplierSvc.ListSuppliers(ctx, q)` → 成功 200 `{items, total, page, page_size}`（status=pending_review 支撑 AD56 待审核列表） |
| `SupplierHandler.Detail` | path `id` → 调 `supplierSvc.GetSupplier(ctx, id)` → 成功 200（含标签） |
| `SupplierHandler.Review` | path `id` + path `action`（approve\|reject）+ binding `ReviewReq{reason}`（**reject 时必填**——审计附原因，AD56；approve 时可为空）+ 从 ctx 取 operatorID → 调 `supplierSvc.Review(ctx, id, action, reason, operatorID)` → 成功 204；400（reject 缺 reason）；409（非 pending_review） |

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `handler/supplier_handler_test.go`：每个 handler 方法测成功 + 错误路径 + 403（非 admin/senior_admin）；`TestHandleSupplierReview_NotPending` → 409 |
| 2 | 确认 FAIL | supplier_handler.go 未实现 |
| 3 | **GREEN** | `handler/supplier_handler.go`：`SupplierHandler` 结构体 + `NewSupplierHandler(supplierSvc) *SupplierHandler`；按上表 7 个方法实现。在 `handler/router.go` 构建 `supplierH := NewSupplierHandler(deps.SupplierSvc)`，admin 组注册：`GET /api/v1/admin/suppliers/:id/tags`、`PUT /api/v1/admin/suppliers/:id/tags`、`DELETE /api/v1/admin/suppliers/:id/tags/:category`；`GET /api/v1/admin/suppliers`、`GET /api/v1/admin/suppliers/:id`、`POST /api/v1/admin/suppliers/:id/approve|reject`（均 `RequireRole(admin, senior_admin)`，AD54-56；标签端点统一收 `/api/v1/admin/` 前缀，与审核/列表同族同组，消除同族资源双前缀） |
| 4 | 确认 PASS | supplier handler 全部测试通过 |
| 5 | commit | `feat(user-svc): handler/supplier_handler.go（供应商标签 CRUD + 供应商列表/详情/审核 7 个 handler） — U9,U19,U20` |

---
**U10/U14：grpc/server.go — gRPC GetUser / GetUserStats**

> 需求：proto 已定义（proto/user/v1，2 RPC）。被调方白名单【notify-svc, gateway】（§2.5 CA8 同款模式），protovalidate 拦截器（前提：user.proto 须含 buf.validate 注解，否则拦截器为 no-op——已补：`GetUserRequest.user_id` min_len=1/max_len=255，同 ca.proto 风格；`GetUserStatsRequest` 仅含可选 TimeRange 无需注解；改后 `make proto` 重新生成），gRPC Health（仅 MySQL checker）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `grpc/server_test.go`（bufconn）：`TestGetUser_ReturnsSalesID`——预置客户+sales_id → 响应含 sales_id/cert_id/status；`TestGetUser_NotFound` → `codes.NotFound`；`TestGetUser_UnknownCaller`——metadata 缺 x-caller-service → `PermissionDenied`（ServiceAuthInterceptor 生效）；`TestGetUser_EmptyUserID`——user_id 空串 → `codes.InvalidArgument`（protovalidate 注解生效，拦截器非 no-op 的回归断言）；`TestGetUserStats_Dimensions`——预置多角色/多区域用户 → total_users/role_distribution/active_customers/total_suppliers/region_distribution 均正确；`TestGetUserStats_TimeRange`——start_time 过滤生效；`TestGRPCHealth_NotBlockedByAuth`——不带 x-caller-service 的 health Check 调用返回 SERVING（ServiceAuthInterceptor 豁免 `/grpc.health.v1.Health/` 前缀——pkg/grpcx 单测的服务端级补充，K8s 探针无调用方身份） |
| 2 | 确认 FAIL | grpc/server.go 未实现 |
| 3 | **GREEN** | `grpc/server.go`：`userServiceServer` 实现 `userv1.UserServiceServer`（GetUser 映射 store 记录→proto User，最小字段集不含密码 hash；country 直接取列，region 由 region_id 经固定映射常量转区域名；GetUserStats 调 store.StatsQueries，5 维 GROUP BY，TimeRange 可选 WHERE created_at）。`NewServer(store, validator) *grpc.Server`：`grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()), grpc.ChainUnaryInterceptor(recovery.UnaryServerInterceptor(), grpcx.ServiceAuthInterceptor([]string{"notify-svc","gateway"}), validateInterceptor.UnaryServerInterceptor(validator)))` + `userv1.RegisterUserServiceServer` + `_, hc := health.RegisterGRPCHealth(server, health.NewMySQLChecker(database))` + `defer hc()`。**包名冲突提示**：internal 包名 `grpc` 与 `google.golang.org/grpc` 同名，cmd/main.go 须以别名导入（如 `usvcgrpc "github.com/cfac120/ganfanon/services/user-svc/internal/grpc"`，官方包保持默认名） |
| 4 | 确认 PASS | gRPC 6 测试通过；handler/router.go 的 h2c 分流测试升级为 bufconn-over-h2c 真实调用断言 |
| 5 | commit | `feat(user-svc): grpc/server.go（gRPC GetUser/GetUserStats + 服务间认证白名单 + gRPC Health） — U10,U14` |

---
**完整装配：cmd/main.go + cmd/seedadmin.go + Outbox Worker + metrics + 端到端集成测试**

> 需求：所有组件（model/store/client/service/handler/grpc）齐备后，一次性装配 main.go，对齐 ca-svc 的 12 步装配惯例。包含 Outbox Worker 启动（U12）、metrics 注册、健康检查、h2c 分流、优雅关闭、seed-admin 分流入口（main 第一行分流，runSeedAdmin 独立最小装配，见步 3）、端到端集成测试。**此步不引入新业务功能，仅完成装配集成**。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | `internal/integration_test.go`（testcontainers 起真实 MySQL+Redis+Kafka）：`TestStartup_AllComponentsInitialized`——main.go 启动后 `/health` 200、`/ready` 200、`/metrics` 暴露 `user_ca_compensation_failure_total`、gRPC Health SERVING、Outbox Worker goroutine 运行（goroutine 数量断言）；`TestShutdown_GracefulSequence`——SIGTERM 后 http.Server.Shutdown(10s) + gRPC GracefulStop(10s) + worker stop(10s) + defer 链（DB/Redis/OTel/logger）按序完成，无 goroutine 泄漏（`runtime.NumGoroutine()` 启动前后差值≤2，允许 trace flush 残留）；`TestSeedAdmin_DispatchEntry`——`os.Args=["user-svc","seed-admin"]` 时 main 分流到 `runSeedAdmin()`；`TestOutboxWorker_PublishesEvents`——注册改姓名后集成测试内置 sarama consumer（专用 consumer group）消费 `user-events`，断言收到 `user.name.changed` 消息（header event_type 为 dot.case）且含 traceparent header（**不用 kafka-console-consumer——testcontainers 容器内无该 CLI，Go 测试内以 sarama 客户端消费断言**） |
| 2 | 确认 FAIL | main.go 未实现，端到端测试失败 |
| 3 | **GREEN** | 创建 `cmd/main.go`（12 步装配）：1) `logger.MustNewFromEnv()` + defer cleanup + **seed-admin 分流第一行**：`if len(os.Args) > 1 && os.Args[1] == "seed-admin" { runSeedAdmin(); os.Exit(0) }`（位于 main 入口最前，后续 2-11 步全部跳过——runSeedAdmin 内部独立最小装配，见 cmd/seedadmin.go 说明）；2) `config.Load(".env")` + `UnmarshalBaseConfig`（fail-fast）；3) 显式 BindEnv user-svc 专属 key：`ca.address`(CA_ADDRESS)、`smtp.host/port/username/password/from`(SMTP_*)、`http.port`(HTTP_PORT, 默认 8081)、`metrics.port`(METRICS_PORT, 默认 9081)；`jwt.secret` 已在 pkg/config 绑定（J0）；4) OTel TracerProvider(OTLP HTTP)+MeterProvider(otelprom)，defer Shutdown；5) `db.NewMySQL(db.MySQLDSN(..., viper.GetString("DB_NAME")))`；6) Redis client + Ping；7) **业务装配段**：`store := store.NewMySQLStore(database)` → `caConn, err := client.NewCAConn(viper.GetString("ca.address"))`（错误 Fatal fail-fast，对齐 ca-svc 惯例；CA_ADDRESS 已在步 3 显式 BindEnv——**pkg/config BaseConfig 无 CA 字段，不得写 `cfg.CA.Address`**；本地取 services/user-svc/.env，K8s 取 ConfigMap，见验证检查点"gRPC 下游地址注入"） → `caClient := client.New(caConn)` → `otpSvc := service.NewOTPService(rdb, smtpSender)` → `assigner := service.NewAssigner(store)` → `tokens := service.NewRedisTokenStore(rdb)`（`jwtx.TokenStore`，authSvc/staffSvc 共用同一实例） → `authSvc := service.NewAuthService(store, tokens, secret)` → `registerSvc := service.NewRegisterService(store, caClient, otpSvc, assigner, txFunc)`（`txFunc := func(ctx, fn) { return db.WithTx(ctx, database, fn) }`，与 U4 实现 5 参签名一致） → `certAdminSvc := service.NewCertAdminService(store, caClient)` → `supplierSvc := service.NewSupplierService(store)` → `customerSvc := service.NewCustomerService(store)` → `staffSvc := service.NewStaffService(store, tokens)` → `handlerRouter := handler.NewRouter(handler.Deps{AuthSvc: authSvc, RegisterSvc: registerSvc, CertAdminSvc: certAdminSvc, SupplierSvc: supplierSvc, CustomerSvc: customerSvc, StaffSvc: staffSvc, OTPSvc: otpSvc, DB: database, RDB: rdb, TracerProvider: tp})`（tp 为步 4 创建的 TracerProvider，database/rdb 取自步 5/6） → `grpcServer := usvcgrpc.NewServer(store, validator)`（internal/grpc 经别名导入，见 U10/U14 包名冲突提示）；8) Gin engine（已由 handler.NewRouter 构造，含 `/health` + `/ready`）；9) h2c 分流：`httpHandler := handler.NewServer(handlerRouter, grpcServer)`（仅分流谓词；grpc.Server 实现 http.Handler 接口直接传入；装配完成前 gRPC 请求 503）；`http.Server{Handler: httpHandler, Protocols: &http.Protocols{UnencryptedHTTP2: true}}`（Go 1.24+ 原生 h2c，替代已废弃 h2c 包）；10) :9081 独立 metrics server（promhttp.Handler）；**Outbox Worker 装配（U12）**：`outbox.NewWorkerConfig(outbox.WithKafkaBrokers(strings.Split(cfg.Kafka.Brokers, ",")...), outbox.WithTableName("outbox"))` → `serializer := outbox.NewDefaultSerializer("user-events", eventTypeMap)` + `serializer.SetTraceInjector(outbox.InjectTraceHeader)` → `outbox.NewWorker(database, serializer, *cfg)` → `stop := worker.Start(ctx)`；**internal/metrics.go**：注册 `user_ca_compensation_failure_total`（`refresh_token_reuse_total` 已在 pkg/jwtx init 注册不重复定义）；11) `signal.NotifyContext` + http.Server.Shutdown(10s) + gRPC GracefulStop(10s 超时兑底强 Stop) + worker stop(10s，早于 DB Close) + defer 链（DB/Redis/OTel/logger）。**cmd/seedadmin.go**：`runSeedAdmin()` 独立最小装配——`config.Load(".env")` + `db.NewMySQL` + `store.NewMySQLStore` + `service.NewStaffService(store, nil)`（最小装配无 Redis，`SeedAdmin` 不触碰 tokenStore，构造注释声明）+ 读 7 个 BOOTSTRAP_ADMIN_* env（任一缺失 fail-fast）→ 调 `staffSvc.SeedAdmin` → 退出 0；**不初始化** Redis/Kafka worker/CA client/OTel/HTTP/gRPC server（引导只需 MySQL，避免依赖无关基础设施与 env） |
| 4 | 确认 PASS | 端到端启动测试通过；`go build ./cmd/...` 成功；`docker-compose up user-svc` 健康检查通过；Outbox Worker 端到端验证（集成测试 sarama consumer 收到 user.name.changed + traceparent） |
| 5 | commit | `feat(user-svc): 完整装配（cmd/main.go 12 步 + Outbox Worker + metrics + 健康检查 + h2c 分流 + 优雅关闭 + seed-admin + 端到端集成测试） — U12,GC1` |

#### 实施总览

| 阶段 | 层 | 需求 | 文件产出 | 提交格式 |
|------|----|------|---------|----------|
| 1 | model+store | U1 | `migrations/000001-000004_*.sql`, `model/*.go`, `store/*.go`, `store/*_test.go` | `feat(user-svc): model + 迁移 + Store 持久层 — U1` |
| 2 | client | U0 | `client/caclient.go`, `client/caclient_test.go` | `feat(user-svc): ca-svc gRPC client... — U0` |
| 3 | service | U7 | `service/rbac.go`, `service/rbac_test.go` | `feat(user-svc): RBAC... — U7` |
| 4 | service | U2 | `service/otp.go`, `service/otp_test.go` | `feat(user-svc): OTP... — U2` |
| 5 | service | U3/U8 | `service/assign.go`, `service/assign_test.go` | `feat(user-svc): 销售分配（含 sales_assigned 审计）... — U3,U8` |
| 6 | service | U5/U6 | `service/auth.go`, `service/auth_test.go` | `feat(user-svc): 登录+刷新+改密+登出（含 login/refresh/password_changed/logout 审计）... — U5,U6` |
| 7 | service | U4 | `service/register.go`, `service/events.go`（首建）, `service/register_test.go` | `feat(user-svc): 注册 Saga（含 register 审计 + events.go 首建）... — U2,U4` |
| 8 | service | U13/U21 | `service/certadmin.go`, `service/certadmin_test.go` | `feat(user-svc): 证书管理编排（含 cert_revoked/cert_reissued/cert_verify 审计）... — U13,U21` |
| 9 | service | U9/U15/U19/U20 | `service/supplier.go`, `service/supplier_test.go`, `service/events.go`(追加) | `feat(user-svc): 供应商标签+列表详情+审核编排（含 tag_*/supplier_approved/rejected 审计）... — U9,U15,U19,U20` |
| 10 | service | U16/U17 | `service/customer.go`, `service/customer_test.go`, `service/events.go`(追加) | `feat(user-svc): 客户管理编排（含 sales_assigned 审计）... — U16,U17` |
| 11 | service | U18 | `service/staff.go`, `service/staff_test.go` | `feat(user-svc): 员工管理+seed-admin 编排（含 staff_*/role_changed/bootstrap 审计）... — U18` |
| 12 | handler | GC1 | `handler/router.go`, `handler/router_test.go` | `feat(user-svc): handler/router.go（健康检查+路由+中间件+h2c 分流骨架）... — GC1` |
| 13 | handler | U2/U4/U5/U6 | `handler/auth_handler.go`, `handler/auth_handler_test.go` | `feat(user-svc): handler/auth_handler.go（6 个 handler）... — U2,U4,U5,U6` |
| 14 | handler | U13 | `handler/cert_handler.go`, `handler/cert_handler_test.go` | `feat(user-svc): handler/cert_handler.go（3 个 handler）... — U13` |
| 15 | handler | U16/U21 | `handler/user_handler.go`, `handler/user_handler_test.go` | `feat(user-svc): handler/user_handler.go（2 个 handler）... — U16,U21` |
| 16 | handler | U16/U17 | `handler/customer_handler.go`, `handler/customer_handler_test.go` | `feat(user-svc): handler/customer_handler.go（3 个 handler）... — U16,U17` |
| 17 | handler | U18 | `handler/staff_handler.go`, `handler/staff_handler_test.go` | `feat(user-svc): handler/staff_handler.go（5 个 handler，编辑含角色变更）... — U18` |
| 18 | handler | U9/U19/U20 | `handler/supplier_handler.go`, `handler/supplier_handler_test.go` | `feat(user-svc): handler/supplier_handler.go（7 个 handler）... — U9,U19,U20` |
| 19 | grpc | U10/U14 | `grpc/server.go`, `grpc/server_test.go` | `feat(user-svc): grpc/server.go（GetUser/GetUserStats）... — U10,U14` |
| 20 | 装配 | U12/GC1 | `cmd/main.go`, `cmd/seedadmin.go`, `internal/integration_test.go` | `feat(user-svc): 完整装配（12 步 + Outbox Worker + metrics + 健康检查 + h2c + 优雅关闭 + seed-admin + 端到端测试）... — U12,GC1` |

**审计日志覆盖（原 U11 拆分内联，不单独成章）**：阶段 5-11 各 service 实现时已内联审计断言（zaptest observer），覆盖率 ≥ 80%。

#### 验证检查点

- [ ] `go test -race ./internal/...` 全部通过，无 data race；`go test -cover` 覆盖率 ≥ 80%；`go vet ./...` 无警告
- [ ] `make migrate-up` batch 1 成功；user_db 5 表（users/regions/supplier_tags/outbox/outbox_dead_letter）；单角色模型 users.role 列直存角色名（不设 roles/user_roles 表）；regions 种子 9 行（与 model.regionNames 同源同步，user-svc 为区域定义权威源）
- [ ] `/health` 200、`/ready` MySQL+Redis 探活（Kafka 不纳入）；gRPC Health SERVING（仅 MySQL checker；health 方法豁免服务间认证——K8s 原生探针/grpc_health_probe 不带 x-caller-service，pkg/grpcx 已实现豁免并有回归测试）
- [ ] **h2c 分流**：HTTP/2 `Content-Type: application/grpc` 请求进入 gRPC 分流（handler/router.go 步 404 断言 → 完整装配步升级为 bufconn-over-h2c 真实调用），其余走 Gin 路由
- [ ] **seed-admin 分流**：`user-svc seed-admin` 进入 `runSeedAdmin()` → 调 `staffSvc.SeedAdmin`；缺 `os.Args[1]` 时进入正常服务启动
- [ ] 注册全链路（**CA 先行，与 requirements.md U4 / ganfanon.md §5.1 一致**）：role 白名单仅 customer/supplier（内部角色 → 400）；OTP 发送/验证（验证非消耗读、仅注册 Saga 内部消费、无公开 verify 端点；3 次失败作废本码；SMTP/Redis 失败回滚限频键且不写 OTP，对齐 CL59 立即重试前提）→ **邮箱唯一预检查**（命中 → 409 快速失败，不消耗 OTP 不调 CA）→ ca-svc Issue（事务外调用，避免长事务持锁）→ **单事务**写 users（bcrypt + role + sales_id + cert 三字段随行）；失败路径：Issue 失败无残留（用户未写入）、用户写入失败 → Revoke 吊销、吊销失败 → 指标+告警，均有测试覆盖；崩溃窗口仅留惰性孤儿证书（二期清理），**不存在"无证书用户"卡死态**（email 占用 + 补发 400 的死账号）；supplier 角色注册同流程（含 CA 签发）且 status=pending_review + 同事务 #31 事件
- [ ] 供应商审核（requirements.md U20）：approve pending_review→active / reject→disabled + 审计 + #32 事件；非待审核状态重复审核 409；pending_review 账号登录 403 提示"审核中"
- [ ] Redis key 仅 4 类前缀（`user:refresh:*` / `user:revoked_at:*` / `user:otp:*` / `user:otp:send:*`）且全部带 TTL；无裸 key（GC17）
- [ ] refresh rotation：旧 token 即失效、复用 401 + `refresh_token_reuse_total`、异常 >3 次吊销全部（记 `user:revoked_at` 时间戳，签发不晚于该时刻的 token 均拒——含用户持有的活 token，且被盗 token 不因已用标记被删而解封）；改密成功后全部会话失效（先吊销后落库，RevokeAll 失败→503 不落新 hash，fail-closed；RevokeAll 成功但 UPDATE 失败→503 混合不一致边界已声明）；secret 仅来自 `viper.GetString("jwt.secret")`（J0）
- [ ] 登出：`POST /api/v1/auth/logout` 全角色可用 → `RevokeAll` 生效（登出后原 refresh 刷新返 401 ErrTokenRevoked，同改密机制）；Redis 失败→503；审计 action=logout
- [ ] **角色变更/禁用吊销会话（U18）**：角色变更与禁用先 `RevokeAll` 后落库（fail-closed，吊销失败 → 503 且角色/状态不变更）；变更后旧 refresh 不可续期——绕过 pkg/jwtx rotation 沿用旧 role claim 的行为，下次登录取新角色（AD65"变更后立即生效"）；staff 测试含 RevokeAll 被调断言
- [ ] RBAC：7 角色常量与 GW3b/AD2 一致；管理端点越权访问 403；员工管理仅 senior_admin
- [ ] 首个管理员引导：`user-svc seed-admin` 无 senior_admin 时创建（must_change_password=1 + cert NULL + 审计）、已存在时幂等跳过；凭证仅来自 BOOTSTRAP_ADMIN_* 环境变量，仓库无硬编码密码/hash
- [ ] GC8 敏感操作（证书吊销、账号创建、销售换绑）均校验操作者角色；**换绑仅 admin/senior_admin**（sales 角色调换绑一律 403，含本人名下客户——销售是被分配者不是分配决策者，requirements.md U17）且**换绑目标须为 active 销售**（与 U3 注册显式绑定同口径，防止绑到禁用员工/非销售账号）；客户列表/详情对 sales 角色按 sales_id 过滤（仅本人名下，与 AD24 口径一致）；补发为用户自助端点（仅本人，无管理员公钥提交路径）
- [ ] 列表接口全部 GC23：默认 page_size=20、上限 100 超限 400、响应含 total/page/page_size、SQL LIMIT OFFSET
- [ ] **events.go 纯写入约定**：`Append*` 函数内部仅 `outbox.InsertRecord`，不查 DB 不做业务判断；`target_user_ids` 由 service 调用方查询后作为参数传入（grep 确认 `Append*` 函数体内无 `store.*` 调用）
- [ ] Outbox：`user-events` topic 收到 `user.name.changed` / `user.supplier_tag.changed` / `user.supplier_registration.submitted` / `user.supplier_review.completed`（header event_type dot.case + traceparent）；payload 含最新字段值与 target_user_ids（GC18，N18 发布方解析）；死信 delivery_attempts=10 → outbox_dead_letter
- [ ] gRPC：白名单外调用方 PermissionDenied；GetUser 含 sales_id（notify-svc N5 依赖）；GetUserStats 5 维统计 + TimeRange
- [ ] ca-svc 错误映射：InvalidArgument→400、Unavailable/DeadlineExceeded→503；注册接口不泄露内部错误细节
- [ ] **审计日志内联覆盖**：login/refresh/password_changed/logout/register/cert_revoked/cert_reissued/cert_verify/tag_create/tag_update/tag_delete/supplier_approved/supplier_rejected/sales_assigned/user_name_changed/staff_created/staff_updated/staff_disabled/staff_enabled/role_changed 全部 action 在各 service 测试中有 zaptest observer 断言；无敏感字段（密码/hash/token 不入审计）；不再单独 U11 章节
- [ ] **指标集中登记**：`internal/metrics.go` 含全部 user-svc 自定义指标（grep 确认无散落到其他包的 `prometheus.NewCounter` 调用）；`refresh_token_reuse_total` 未重复定义
- [ ] **优雅关闭顺序**：SIGTERM → http.Server.Shutdown(10s) → gRPC GracefulStop(10s 超时兑底强 Stop) → outbox worker stop(10s，早于 DB Close) → defer 链（DB/Redis/OTel/logger）按序完成；`runtime.NumGoroutine()` 启动前后差值≤2
- [ ] 需求文档一致性：requirements.md / requirements-frontend.md / ganfanon.md 通知矩阵与本计划口径一致（更正项已于计划阶段回写完成）；helm values.yaml user-svc 确认已登记 `metricsPort: 9081`/`headless: true`（已存在勿重复添加），Dockerfile EXPOSE 8081 9081
- [ ] **gRPC 下游地址注入约定（P1 修订）**：代码统一 `viper.GetString("ca.address")` 读取（显式 `BindEnv` `CA_ADDRESS`——viper AutomaticEnv 不下钻嵌套键，必须显式绑定）；helm configmap.yaml 追加 `CA_ADDRESS: dns://ca-svc-headless.{{ .Release.Namespace }}.svc.cluster.local:<port>`（port 取 values.yaml `services.ca-svc.port` 单一事实源，经现有 envFrom 注入全部 Pod；**headless Service 由 services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`（clusterIP: None，仅业务端口不含 metrics）——8 个 gRPC 被调服务（user/product/order/sourcing/payment/ca/coupon/contract-svc）values.yaml 已置 `headless: true`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取，互不影响**）；services/user-svc/.env.example 补 `CA_ADDRESS=localhost:8086` 本地示例；禁止代码硬编码地址（含 `cfg.CA.Address`——BaseConfig 无此字段，与硬编码集群域名同理）。后续 order-svc/notify-svc/gateway 章节的下游连接沿用同一命名约定（`PAYMENT_ADDRESS` / `USER_SVC_ADDRESS` 等，K8s 地址统一 `dns://{svc}-headless...`）

#### 完成标准

1. U0-U21 全部需求实现并通过测试，commit 历史与需求编号一一对应（GC14）；实施顺序严格遵循包依赖方向（model → store → client → service → handler → grpc → 装配）
2. 注册 Saga（**CA 先行**）补偿路径均有测试：Issue 失败无残留（用户未写入）、用户写入失败 → Revoke 吊销、吊销失败 → 指标+告警；崩溃边界（Issue 成功后、用户写入前 → 仅惰性孤儿证书，二期清理）已在代码注释与计划中声明；ca-svc gRPC 调用在事务外（避免长事务持锁）已在 IMPROVE 审查项确认
3. jwtx rotation 全套语义（J8-J10）经 Redis TokenStore 落地，fail-closed（store 不可用不签发）；吊销按 `user:revoked_at` 时间戳比对生效（活 token 同样失效），改密后全部会话失效；改密混合不一致边界（RevokeAll 成功但 UPDATE 失败）已声明；**角色变更/员工禁用同步 `RevokeAll` 吊销全部会话**（fail-closed 先吊销后落库，AD65"变更后立即生效"——绕过 jwtx rotation 沿用旧 role claim 的行为）
4. RBAC 7 角色静态矩阵生效，GC8 敏感操作双重校验（角色 + 资源归属：本人数据/管理对象）
5. Outbox 事件与业务变更同事务，user-events topic 端到端可验证；events.go `Append*` 函数纯写入（不查 DB），target_user_ids 由 service 层传入
6. gRPC GetUser/GetUserStats 供 notify-svc/gateway 调用，服务间认证白名单生效；h2c 分流机制端到端验证
7. **审计日志内联到各 service 子域文件**（原 U11 拆分），6 类操作（登录/注册/角色变更/权限变更/销售分配/账号管理）全覆盖，各 service 测试含 zaptest observer 审计断言，无敏感字段
8. 需求文档（requirements.md/requirements-frontend.md/通知矩阵）与实现口径一致（更正项已于计划阶段回写）
9. 覆盖率 ≥ 80%，无 lint/vet 告警，优雅关闭与可观测性（:9081/metrics + Jaeger span）完整；指标集中登记在 `internal/metrics.go`

---

### 4.3 product-svc — 产品

> 产品 CRUD、多级分类、区域定价、MinIO 媒体管理、搜索。区域价格系数权威源（region_prices 映射表，region_id 与 user-svc regions.id 对齐，区域定义权威源在 §4.2 U1）。数据库 MySQL(product_db)，使用 Outbox。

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
| PR13 | region_prices 价格系数种子：固定 9 区域（东亚/东南亚/中东/西欧/中东欧/北美/南美/非洲/大洋洲），含 `coefficient`，region_id 与 user-svc regions.id（§4.2 U1）对齐，随 migration 初始化；**不建 regions 表** | — |

**实施顺序建议：** PR1 → PR2/PR3（产品 CRUD 基础）→ PR13（region_prices 价格系数种子）→ PR4（区域定价）→ PR5-PR7（媒体管理）→ PR8（搜索）→ PR9/PR10（gRPC + Kafka）→ PR11（审计）。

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
| S1 | 数据库迁移：sourcing_requests（含 `category` + `quality_standard` 要求字段，见 requirements.md S1）/ bids / supplier_tags（副本表 `(supplier_id, category, quality_standard)` PK，全量覆盖同步）/ outbox / processed_events 表 | GC24 |
| S2 | 消费 Kafka `order.confirmed` → 自动生成采购需求单 | GC16, GC19 |
| S3 | 发布 Kafka 通知 #7 → notify-svc → 目标供应商 WebSocket | GC18 |
| S4 | 供应商匹配：**category 精确匹配 + quality_standard ≥ 需求要求**（质量等级覆盖，非精确匹配），基于本地标签副本(进行中竞价使用快照)；无标签供应商不被匹配 | GC20 |
| S5 | 消费 Kafka `user.supplier_tag.changed`（ganfanon.md 服务间事件表编号 S6）→ 全量覆盖同步本地标签副本 | GC16, GC18 |
| S6 | 供应商报价 REST：价格+交货期，校验报价截止时间 | GC6, GC8 |
| S7 | 报价截止：超时自动截止→触发评分排序(S8)。截止前发布 Kafka #8 | GC19 |
| S8-S10 | 加权评分排序：价格 60%+交期 30%+历史质量 10%(MVP NULL→仅价格+交期) | — |
| S11 | 跟单员审阅 Top 3→管理层审批→选定。审阅后发布 #22，审批后 #23 | GC8, GC19 |
| S12-S13 | 异常路径：管理层可不从 Top 3 指定 + 无有效报价时手动选取 | GC8 |
| S14 | 竞价生命周期状态机：5 状态 OPEN→CLOSED→UNDER_REVIEW→SUPPLIER_SELECTED；CANCELLED 为取消终态 | — |
| S15-S16 | 发布 Kafka(Outbox)：`sourcing.review.started`→order-svc 推进 SOURCING_REVIEW；`sourcing.supplier.selected`→order-svc 推进 SUPPLIER_SELECTED | GC15, GC18, GC19 |
| S17 | 订单取消处理：消费 `order.cancelled`——OPEN/CLOSED/UNDER_REVIEW→CANCELLED+通知已报价供应商；SUPPLIER_SELECTED 且未进入 IN_PRODUCTION→释放供应商并通知中标方；IN_PRODUCTION 起不释放；SHIPPED 后不可取消；CANCELLED→幂等忽略 | GC16, GC18 |
| S18 | 与 order-svc 纯 Kafka 异步通信。Dashboard 用 gRPC `GetSourcingStats` | GC20 |
| S19 | 审计日志：寻源发布/报价排序/竞价选定/竞价审批 | L14-L17 |
| S20 | gRPC `GetSourcingStats` — Dashboard 聚合：状态概览+参与度(avg_bid_rate)+完成质量(selection_rate)+供应商分布(SupplierDistribution) | — |
| S21 | REST `GET /api/v1/sourcing/suppliers/stats` — 供应商个体竞标成功率（supplier_id/total_bids/wins/win_rate），bids 表+selected 事件本地聚合 | — |

**实施顺序建议：** S1 → S14(状态机) → S2/S3(Kafka 消费+发布) → S4/S5(供应商匹配+标签同步) → S6/S7(报价收集+截止) → S8-S10(评分排序) → S11(审阅+审批) → S12-S13(异常路径) → S15-S16(Outbox) → S17(取消处理) → S20(gRPC) → S21(供应商成功率REST) → S19(审计)。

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
| O1 | orders(order_items/price_adjustments/fulfillment_progress/qc_reports/shipping)/outbox/processed_events。orders 含 `version INT NOT NULL DEFAULT 0` 乐观锁列。`WHERE version = ?` 控制并发，冲突返回 409 (OR14)。**order_items 含 `category` 快照列**——下单时从 product-svc 获取并落库，后续统计不跨服务（OR10 CategoryStats 用）。 |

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
| OR10 | gRPC `GetOrderStats` — Dashboard 聚合。<br><br>**内部 12 状态 → 外部 6 状态映射：**<br>• `DRAFT` → 不纳入统计（询盘中尚未确认）<br>• `PENDING` → `PENDING`<br>• `CONFIRMED` / `SOURCING` / `SOURCING_REVIEW` / `SUPPLIER_SELECTED` → `CONFIRMED`<br>• `IN_PRODUCTION` / `QC_CHECK` / `QC_PASSED` → `IN_PRODUCTION`<br>• `SHIPPED` → `SHIPPED`<br>• `COMPLETED` → `COMPLETED`<br>• `CANCELLED` → `CANCELLED`<br><br>**5 维 GROUP BY，errgroup 并行（全在本地库，零跨服务）：**<br>• `status_distribution` — orders.status GROUP BY + 映射为外部状态<br>• `repeated RegionStats` — orders.region GROUP BY<br>• `repeated SalesStats` — orders.sales_id GROUP BY，sales_name 为下单时一次性快照（改名事件不回写，需当前名时按 sales_id 读时解析）<br>• `repeated SupplierStats` — orders.supplier_id GROUP BY<br>• `repeated CategoryStats` — JOIN order_items ON order_id，按 category 快照 GROUP BY（category 下单时落库，不调 product-svc）<br><br>共享 `TimeRange` WHERE 条件（按 orders.created_at 筛选）。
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
| EV3-EV4 | ~~消费 `product.name.changed`/`user.name.changed` 回写冗余名称列~~（2026-08-23 快照口径取消）：订单冗余名称列（product_name/customer_name/sales_name）为下单时一次性快照，不随改名事件回写（快照语义与 OR10 category 下单时落库对齐；改名事件保留为审计账，order-svc 不订阅，ganfanon.md S4/S5） | — |
| EV5 | `processed_events` 幂等去重，处理成功手动 commit。重试耗尽 WARN+`kafka_dlq_total` | GC16 |
| EV6-EV7 | Outbox Worker：PascalCase→dot.case 映射，注入 W3C trace header。死信 delivery_attempts=10→outbox_dead_letter | GC15 |
| EV8 | 定时扫描 SOURCING 超 24h 未推进→`order_stuck_total`+告警 | — |
| EV9 | 审计日志：事件消费成功/失败、死信、卡单检测 | L14-L17 |

**实施顺序建议：** O1(迁移+乐观锁) → OR1(状态机) → 询盘 INQ1-INQ12 → O0(gRPC client 初始化) → 下单 OR2-OR6 → AND 门 OR4/OR13 → 取消 OR7-OR8 → Kafka 事件 OR6/EV6-EV7(Outbox) → 履约 FF1-FF11 → 事件消费 EV1-EV5 → 扫描 EV8 → REST API OR11/INQ11/FF10 → gRPC OR10 → 审计 OR12/EV9。

---

### 4.10 notify-svc — 通知与实时通信

> WebSocket 实时推送 + SMTP 邮件 + 站内消息。MongoDB(聊天记录/消息) + Redis Pub/Sub(多副本路由)。消费全部 32 个 Kafka 通知事件（#1-#32，其中 #31/#32 为 user-svc 供应商注册/审核事件，见 requirements.md U20），按 `target_user_ids` 路由推送。不反向查询其他服务。

**WebSocket（N1-N6）**

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| N1-N2 | WebSocket 端点 `GET /ws/chat?token=<JWT>`，握手 JWT 验证(pkg/jwtx 对称密钥) | J11 |
| N3 | 客户-销售一对一聊天：基于 sales_id 路由 | — |
| N4 | Redis Pub/Sub 多副本路由底板：全局频道+本地连接表检查 | GC17 |
| N0 | gRPC 调用方初始化（pkg/grpcx）：`main` 中为 user-svc 创建独立长连接 `*grpc.ClientConn`（`defer Close()`），拦截器链 `ChainUnaryClient(Timeout(3s), CB(user-svc), Retry(GetUser))` | §3.6 |
| N5 | 用户-销售映射：连接时 gRPC 调 user-svc 查询 sales_id，缓存到连接上下文(仅连接时查询一次) | §2.1 gRPC 弹性 |
| N6 | 供应商 WebSocket：同 JWT 认证，按 `role=supplier` 区分路由 | J11 |

**生命周期（N7-N11）**

| N7-N8 | 心跳：服务端每 30s ping，客户端 pong。60s 无 pong→断开 | — |
| N9 | 断线重连：客户端指数退避 1s/2s/4s/8s…上限 30s | — |
| N10 | 连接上限：单实例最大连接数可配置，超限 503 | — |
| N11 | 多设备登录：同一用户允许多连接，所有活跃连接均收推送 | — |

**事件消费与通知路由（N12-N20）**

| N12 | 消费 32 个通知事件(#1-#32)，按 `target_user_ids` 路由推送 | GC16, GC18 |
| N13-N15 | 三种路由：WebSocket+站内消息(24 个，含 #31 供应商注册待审核)/WebSocket+站内+邮件(4 个，含 #32 供应商审核结果)/仅邮件(3 个) | — |
| N16 | MongoDB：聊天记录/消息历史/站内消息(含 CRUD)；Redis 仅 Pub/Sub | — |
| N17 | MongoDB 索引初始化 | GC24 |
| N18 | 不反向查询其他服务——`target_user_ids` 由发布方解析完成 | GC18 |
| N19-N20 | SMTP 邮件发送：支持附件，失败重试+死信+审计日志(不阻塞主流程) | — |

**实施顺序建议：** N16-N17(MongoDB 初始化) → N0(gRPC client 初始化) → N1-N6(WebSocket 核心+认证+路由) → N7-N11(生命周期管理) → N12(事件消费框架) → N13-N15(路由规则) → N19-N20(邮件)。

**关键约束：** 纯消费方，不发布 Kafka 事件。MongoDB 含 `processed_events` 集合（event_id 唯一索引，GC16）——在 notify-svc `internal/` 中自行实现，不使用 pkg/outbox 的 MySQL 版 `ProcessedEvents`（pkg/outbox 仅支持 `database/sql`，引入 MongoDB 驱动会污染其他 4 个 MySQL 消费服务）。Redis 仅 Pub/Sub 路由不存业务数据。

---

## 五、Gateway 网关

> REST API 唯一 HTTP 入口(:8080)。JWT 鉴权、路由转发(`httputil.ReverseProxy`)、限流、Dashboard 聚合(errgroup 并行 gRPC)、SSR 模板渲染(三端)。无数据库，TLS 在 K8s Ingress 终止。

### 5.1 路由与安全（GW1-GW5）

| 编号 | 要点 | 关联约束 |
|------|------|---------|
| GW1 | JWT 鉴权(pkg/jwtx)，验证后先剥离前端传入的同名 header 再注入 `X-User-ID`/`X-User-Role` 转发后端（不剥离则前端可伪造身份，requirements.md GW1） | GC6 |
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

### 6.2 客户 Web（CL1-CL58）

| 页面 | 核心要点 |
|------|---------|
| 注册/登录 | Web Crypto API 生成 RSA 密钥对，私钥存 IndexedDB，公钥随注册提交。cert_id 存 localStorage。OTP 验证邮箱 |
| 账号安全（补发证书） | 自助重生成密钥对 + `POST /api/v1/users/me/certificate/reissue`，供应商 Portal 复用（CL58/SP2） |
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

### 6.3 管理后台 Web（AD1-AD72）

7 角色 RBAC 控制可见性。17 个页面覆盖完整业务操作：Dashboard(errgroup 并行 5 卡片)、询盘管理、订单管理、进度更新、质检录入、采购寻源、审批中心、产品管理、客户管理、供应商管理、优惠券管理、评价审核、用户管理、审计日志(ES 代理)、证书管理、通知中心(Header 角标+WebSocket 实时)。

### 6.4 供应商 Web Portal（SP1-SP22）

极简功能 6 页面：注册（自注册待审核）/登录/改密、Dashboard(待报价/中标/进行中订单)、竞价单(报价表单+截止倒计时)、竞价记录(历史+中标)、采购单(生产进度只读+订舱信息)、消息(WebSocket 接收 5 类通知+#32 审核结果)。

**实施顺序建议：** 全局基础设施(CDN 引入/Tailwind/HTMX/Alpine.js 全局配置) → 客户 Web 认证(注册/登录) → 客户 Web 产品浏览 → 管理后台认证 → 管理后台核心页面 → 供应商 Portal → 客户 Web 完整流程 → 全局打磨。

---

## 七、部署与基础设施

> 贯穿全流程。每完成一个服务即可补充其部署配置。本地开发基于 docker-compose.infra.yml(已完成)。

| 编号 | 要点 |
|------|------|
| DP1 | K8s：11 服务 Deployment + 6 基础设施 StatefulSet + 3 可观测性 Deployment + 1 DaemonSet(Filebeat)；NetworkPolicy（对齐 requirements.md DP1）：user-svc :8081 仅放行 gateway / notify-svc（REST 代理 + gRPC 拨号，身份防伪边界，见 4.2 REST 认证模型），ca-svc :8086 仅放行 user-svc / contract-svc，payment-svc :8085 仅放行 order-svc；ca-svc 额外暴露 :9086、user-svc :9081（metrics，仅 Prometheus 抓取） |
| DP2 | Helm Chart：单 chart，环境区分 values(dev/staging/prod)，每服务子模板 |
| DP3 | 迁移编排：Helm hook post-install/pre-upgrade Job，分批执行（batch1 → batch2 按 hook-weight 串行）。Init container 轮询 MySQL 端口就绪（pre-install 阶段 infra 尚未创建，不可用；详见审查报告 P1#6）；user-svc 首个 senior_admin 引导：迁移完成后一次性执行 `user-svc seed-admin`（requirements.md U18，幂等） |
| DP4 | CD：`.github/workflows/cd.yml`→ArgoCD 同步 |
| DP5 | CI 流水线（见 3.11 节 CI2） |
| DP6 | 可观测性：Prometheus /metrics + Grafana / OpenTelemetry→Jaeger / Filebeat→ES |
| DP7 | 备份：Velero PVC 快照 + MySQL CronJob mysqldump |
| DP8 | 本地开发：已在 3.12 完成 |

---

*计划结束。下一步：从 3.1 pkg/logger 开始，按照 TDD 模式逐需求实现。每完成一个需求编号 commit 一次。*
