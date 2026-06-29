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

### 3.6 pkg/grpcx — gRPC 拦截器 ✅ 已完成

> gRPC 客户端弹性拦截器（洋葱模型）：TimeoutInterceptor（min deadline 传播）、CircuitBreaker（Closed→Open→HalfOpen 状态机 + 单探测闸门 + 防传染）、RetryInterceptor（WithRetryable 标记 + 抖动退避 + 错误过滤）、ChainUnaryClient 组合入口、Prometheus 指标。

| 需求 | 状态 | 要点 |
|------|------|------|
| G1-G12 | ✅ | 全部 12 项完成（详见 `2026-06-23-implementation-plan-finished.md`） |

**关键设计决策：**
- **防熔断器传染（C-8）**：`ErrCircuitOpen` 保持 sentinel error 原样在拦截器间传递，外层 CB 通过 `errors.Is` 识别后不调 `RecordFailure`（GRPCStatus 仍返回 `Unavailable` 供外部消费者识别）
- **防 4xx 清零 failCount（C-3）**：`RecordNonTransientFailure()` 在 Closed 状态下 noop（不增不减），避免攻击者持续 4xx 重置计数器
- **重试抖动（G10）**：100ms ± 50ms 随机抖动防 thundering herd

**文件：** `pkg/grpcx/` (timeout.go + circuitbreaker.go + retry.go + chain.go + metrics.go + 测试)。覆盖率 93.2%。

**调用方连接管理约束已分散到各服务需求章节**（4.1 user-svc / 4.6 contract-svc / 4.9 order-svc / 4.10 notify-svc / 五 Gateway），各服务按各自下游服务列表建立独立连接。


---

### 3.7 pkg/db — 数据库封装

> 提供 MySQL 连接工厂和基于 `db:` struct tag 的列名→字段映射 Scan，消除手动 `rows.Scan(&a, &b, &c)` 的列顺序错误风险。不引入 ORM。

#### 讲解

**Why — 为什么需要统一的 DB 封装**

10 个 MySQL 服务各自创建数据库连接。如果没有统一封装，连接池参数分散在各服务 `main.go` 中，默认值不一致会导致资源使用不均——某服务 OpenConns 过高耗尽 MySQL 连接上限，另一个 MaxIdle=0 每次重建 TCP 连接。

更关键的是，`database/sql` 的 `rows.Scan(&a, &b, &c, ...)` 要求按 **SELECT 列顺序**传参。一旦有人调整 SQL 列顺序（比如加字段），Scan 参数顺序也必须同步——不匹配会导致数据写入错误字段且**不报错**，是极其隐蔽的 bug。基于 `db:` struct tag 的列名映射彻底消除此风险。

**What — 产出什么**

- `pkg/db/mysql.go` — `NewMySQL(dsn string) (*sql.DB, error)` 连接工厂
- `pkg/db/scan.go` — `ScanRows` + `ScanRow` + `InsertRow`（均基于 `db:` tag 反射引擎）
- `pkg/db/helpers.go` — `Paginate` + `InClause`（SQL 片段构建辅助，无需反射）
- `pkg/db/tx.go` — `WithTx`（事务辅助）
- `pkg/db/version.go` — `UpdateWithVersion`（乐观锁更新）
- `pkg/db/mysql_test.go` / `pkg/db/scan_test.go` / `pkg/db/helpers_test.go` / `pkg/db/tx_test.go` / `pkg/db/version_test.go`

**How — 设计原理**

1. **连接池默认值**：`MaxOpenConns(25)` × 10 服务 = 250 上限，MySQL `max_connections` 需 ≥ 300。`MaxIdleConns(5)` 保活空闲连接避免高频 TCP 重建。`ConnMaxLifetime(5min)` 远小于 MySQL `wait_timeout`（默认 8h），杜绝使用已被 MySQL 端关闭的连接。`ConnMaxIdleTime(1min)` 超时回收减少 MySQL 端 Sleep 连接堆积。`NewMySQL` 构造后调 `db.Ping()` 验证连接有效性，失败返回 error。

2. **Scan 列名映射**（D2/D3）：`rows.Columns()` 获取列名 → 反射遍历 dest struct 字段的 `db:` tag → 建立列名→字段索引 map → 构建 `[]any` scan 目标（未匹配列保持 nil，利用 `database/sql` 的 nil-skip 行为）→ `rows.Scan(targets...)`。每行通过 `reflect.New(elemType)` 动态分配新实例。调用方写 `var users []*User; ScanRows(rows, &users)` 即可，无需手动 `new(T)`。

3. **类型映射**：支持 `int` / `int64` / `float64` / `string` / `bool` / `time.Time` 及 `sql.Null*` 类型。MySQL 驱动将 TEXT/VARCHAR 返回为 `[]byte`，Scan 自动 `string([]byte)` 转换。`DECIMAL` 列映射到 `string`（避免浮点精度丢失——金额字段安全）。

4. **容错约定**（D4/D5）：DB 结果集多出列 → 跳过不报错 + DEBUG 日志（适应 `SELECT *` 场景下列增减）。struct 字段在结果集中无对应列 → 保持零值（同一 struct 可复用于不同列子集的查询）。不支持嵌套 struct / 嵌入展开 / 外键关联映射——仅平铺列→平铺 struct。JOIN 结果用平铺 struct（含重复列前缀如 `product_name` / `category_name`）接收，关联组装由 service 层完成。

5. **不引入 ORM**（D5）：SQL 由调用方手写（参数化查询满足 GC7）。迁移统一 `golang-migrate/migrate`（满足 GC24）。本模块仅消除 Scan 痛点，不做查询构建、关联加载、变更追踪。

6. **CRUD 辅助（D6-D10 🆕）**：在 `database/sql` 之上提供零反射/低反射成本的便捷封装——`Paginate` 消除分页样板代码（GC23 合规）、`InClause` 消除占位符数量不匹配 bug、`InsertRow` 复用 `db:` tag 引擎消除写侧列顺序风险、`WithTx` 防止事务 Rollback 遗漏、`UpdateWithVersion` 标准化乐观锁模式（order-svc OR14）。这些封装不隐藏 SQL——调用方仍需手写 WHERE 条件和 JOIN，仅消除最易出错的机械性重复。

**依赖**：config（DSN 从 `viper` 读取）、logger（连接失败 ERROR、成功 INFO、Scan 跳列 DEBUG）。

---

#### 实施步骤

**D1：NewMySQL 连接工厂**

> 需求 D1：`NewMySQL(dsn string) (*sql.DB, error)` — 连接池 MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping 验证。

**涉及文件：** 新建 `pkg/db/mysql.go` + `pkg/db/mysql_test.go`。

> **知识点 — MySQL 连接池参数的作用：** `SetMaxOpenConns` 是硬上限——同时最多 N 条连接，超出的请求排队。`SetMaxIdleConns` 是空闲保活数——空闲连接太多浪费 MySQL 资源，太少则每次请求都要 TCP 握手（~1ms 延迟）。`SetConnMaxLifetime` 是连接的最大存活时间——MySQL 默认 8h 后主动断开空闲连接，必须在此前由客户端主动回收，否则下次使用会 `driver: bad connection`。`SetConnMaxIdleTime` 是空闲超时回收——减少 MySQL `SHOW PROCESSLIST` 中的 Sleep 连接。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 3 个测试函数**：<br><br>① `TestNewMySQL_PoolDefaults`：用 `testcontainers-go` 拉起 MySQL 容器（`mysql:8.0`），`NewMySQL(dsn)` 创建连接。用 `db.Stats()` 断言 `MaxOpenConnections == 25`。`db.QueryRowContext(ctx, "SELECT 1")` 执行成功返回，验证连接可用。<br><br>② `TestNewMySQL_PingFailure`：传无效 DSN（`"root:badpass@tcp(127.0.0.1:3306)/test"`），断言 `NewMySQL` 返回 error 且 `err.Error()` 含 "ping" 字样（Ping 失败而非 Open 失败——区分两类错误）。<br><br>③ `TestNewMySQL_ConnectionReuse`：创建连接后，for 循环 3 次 `db.QueryRowContext(ctx, "SELECT 1")`，均成功。`db.Stats()` 验证 `Idle > 0`（第二次请求复用而非新建 TCP 连接）。 |
| 2 | 确认 FAIL | `go test -run 'TestNewMySQL' ./db/` — 预期 `NewMySQL` 未定义。 |
| 3 | **GREEN** | **实现 `NewMySQL(dsn string) (*sql.DB, error)`**：<br><br>**Step 1 — 打开连接：** `db, err := sql.Open("mysql", dsn)`，`err != nil` 则返回 `fmt.Errorf("pkg/db: sql.Open: %w", err)`。<br>**Step 2 — 配置连接池：** `db.SetMaxOpenConns(25)` / `db.SetMaxIdleConns(5)` / `db.SetConnMaxLifetime(5 * time.Minute)` / `db.SetConnMaxIdleTime(1 * time.Minute)`。<br>**Step 3 — Ping 验证：** `ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second); defer cancel()` → `db.PingContext(ctx)` 失败则 `db.Close()` 并返回 `fmt.Errorf("pkg/db: ping: %w", err)`。<br><br>**为什么 Ping 失败要 Close？** `sql.Open` 成功后即便 Ping 失败，连接池对象仍存在（只是没有可用连接）。不 Close 会泄漏连接池（内部有 goroutine 定期清理 idle 连接）。 |
| 4 | 确认 PASS | `go test -race -run 'TestNewMySQL' ./db/` — 3/3 PASS。 |
| 5 | commit | `feat(pkg/db): NewMySQL 连接工厂（连接池 + Ping 验证）` |

**D2：ScanRows 列名→结构体映射**

> 需求 D2：`ScanRows(rows *sql.Rows, dest any) error` — 列名→结构体字段映射，dest 为 `*[]*Struct`，基于 `db:` tag。遍历所有行，动态分配 struct 实例。

**涉及文件：** 新建 `pkg/db/scan.go` + `pkg/db/scan_test.go`（用 `sqlmock` 模拟 `*sql.Rows`，无需真实 MySQL）。

> **知识点 — 反射 Scan 核心流程：** ① `rows.Columns()` 获得 `["id", "name", "email"]`。② `reflect.TypeOf(User{})` 遍历字段，读 `db:"name"` tag，建立 `map[string]int{"id":0, "name":1, "email":2}`。③ 对每行 `reflect.New(elemType)` 创建 `*User` → 为每个列取其字段地址 → 构建 `[]any{&user.ID, &user.Name, &user.Email}` → `rows.Scan(targets...)` → append 到 dest slice。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 4 个测试函数**：<br><br>① `TestScanRows_MapsColumns`：定义 struct `User`，字段带 `db:` tag（`ID int64 \`db:"id"\`` / `Name string \`db:"name"\`` / `Email string \`db:"email"\``）。sqlmock 返回列 `["id", "name", "email"]`，数据 `[1, "Alice", "alice@test.com"]`。断言 `len(users)==1`，`users[0].ID==1`，`users[0].Name=="Alice"`。<br><br>② `TestScanRows_MultipleRows`：sqlmock 返回 3 行。断言 `len(users)==3`，各行独立不互相覆盖。<br><br>③ `TestScanRows_EmptyResult`：sqlmock 返回空结果（`rows.Next()` 立即 false）。断言 `len(users)==0`，无 error。<br><br>④ `TestScanRows_RowsErr`：sqlmock 构造 `rows.Err()` 返回连接错误。断言 `ScanRows` 返回该错误（`rows.Err()` 在循环后检查并传播——丢失 `rows.Err()` 是常见的静默吞错模式）。 |
| 2 | 确认 FAIL | `go test -run 'TestScanRows' ./db/` — 预期 `ScanRows` 未定义。 |
| 3 | **GREEN** | **实现 `ScanRows(rows *sql.Rows, dest any) error`**：<br><br>**Step 1 — 类型断言：** `destVal := reflect.ValueOf(dest)`，断言 `Kind() == Ptr` 且 `Elem().Kind() == Slice`，否则返回 `fmt.Errorf("pkg/db: ScanRows dest must be *[]*Struct, got %T", dest)`。<br>**Step 2 — 获取元素类型：** `elemType := destVal.Elem().Type().Elem().Elem()`（`[]*User` → `*User` → `User`）。<br>**Step 3 — 构建列名→字段索引 map：** `columns, _ := rows.Columns()` → for i, field := range elemType 的字段 → `tag := strings.Split(field.Tag.Get("db"), ",")[0]` → if tag == "" or tag == "-" → skip → `colIndex[tag] = i`。<br>**Step 4 — 逐行 Scan：** `for rows.Next()` → `row := reflect.New(elemType)` → `targets := make([]any, len(columns))` → for i, col := range columns → if idx, ok := colIndex[col]; ok → `targets[i] = row.Elem().Field(idx).Addr().Interface()`（nil 的元素 `database/sql` 自动跳过）→ `rows.Scan(targets...)` → `reflect.Append(destSlice, row)`。<br>**Step 5 — 跳列 DEBUG 日志：** 遍历 columns 时，若某列在 colIndex 中不存在（被跳过），调 `logger.L().Debug("pkg/db: column skipped", zap.String("column", col))`（满足 How 设计原理第 4 点的 DEBUG 日志约定）。<br>**Step 6 — 返回：** `destVal.Elem().Set(resultSlice)`，`return rows.Err()`。 |
| 4 | 确认 PASS | `go test -run 'TestScanRows' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): ScanRows 列名→struct 映射（反射 + db: tag）` |

**D3：ScanRow 单行版本**

> 需求 D3：`ScanRow(row *sql.Row, dest any) error` — 单行版，传播 `sql.ErrNoRows`（不吞没），调用方以此区分「查询无结果」与「系统错误」。

**涉及文件：** 编辑 `pkg/db/scan.go`（追加 `ScanRow`）+ `pkg/db/scan_test.go`（追加测试）。

> **知识点 — `*sql.Row` 的限制：** `*sql.Row` 没有 `Columns()` 方法——它只暴露一个 `Scan`。这意味着 ScanRow **无法按列名映射**，只能按**字段声明顺序**匹配列顺序。如果调用方需要列名安全映射，应使用 `db.Query()` + `ScanRows` + 取第一行。`ScanRow` 是便捷方法，牺牲列名安全性换取简洁性。文档中须注明此限制。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 2 个测试函数**：<br><br>① `TestScanRow_Success`：sqlmock 返回单行 `[42, "Bob"]`，struct 有 `ID int64` / `Name string`（按此顺序声明）。断言 `user.ID==42`，`user.Name=="Bob"`。<br><br>② `TestScanRow_ErrNoRows`：sqlmock 的 `row.Scan` 返回 `sql.ErrNoRows`。断言 `errors.Is(err, sql.ErrNoRows)==true`——调用方据此将"无结果"视为业务正常（`if errors.Is(err, sql.ErrNoRows) { return nil, nil }`）。 |
| 2 | 确认 FAIL | `go test -run 'TestScanRow' ./db/` — 预期 `ScanRow` 未定义。 |
| 3 | **GREEN** | **实现 `ScanRow(row *sql.Row, dest any) error`**：<br><br>**Step 1 — 类型断言：** `destVal := reflect.ValueOf(dest)`，断言 `Kind() == Ptr && Elem().Kind() == Struct`，否则返回 `fmt.Errorf("pkg/db: ScanRow dest must be *Struct, got %T", dest)`。<br>**Step 2 — 按字段顺序构建 targets：** `elemType := destVal.Elem().Type()` → `targets := make([]any, elemType.NumField())` → for i → `targets[i] = destVal.Elem().Field(i).Addr().Interface()`。<br>**Step 3 — Scan：** `err := row.Scan(targets...)` → 直接返回 err（`sql.ErrNoRows` 原样传播）。 |
| 4 | 确认 PASS | `go test -run 'TestScanRow' ./db/` — 2/2 PASS。 |
| 5 | commit | `feat(pkg/db): ScanRow 单行扫描（按字段顺序，传播 sql.ErrNoRows）` |

**D4：容错约定 — 无匹配列跳过 / 缺失列零值**

> 需求 D4：无匹配列的 tag 跳过不报错；无对应列保持零值。

**涉及文件：** 编辑 `pkg/db/scan_test.go`（追加测试——D2 GREEN 实现已利用 `database/sql` 的 nil-skip 行为实现了容错，本步骤补全边界测试验证）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 3 个测试函数**：<br><br>① `TestScanRows_SkipsUnmatchedColumn`：DB 返回列 `["id", "name", "extra_field"]`，struct 仅定义 `ID`/`Name`（无 `extra_field` 字段）。断言不报错，`user.ID`/`user.Name` 正确填充。<br><br>② `TestScanRows_KeepZeroForMissingColumn`：DB 返回列 `["id"]`，struct 定义 `ID`/`Name`/`Email`。断言 `user.ID` 正确，`user.Name`/`user.Email` 为零值 `""`。<br><br>③ `TestScanRows_UntaggedField`：struct 含无 `db:` tag 的字段 `InternalCache string`。断言该字段保持零值，不影响其他字段填充。 |
| 2 | 确认 FAIL | 预期 D2 实现已满足——`targets` 预分配为 `make([]any, len(columns))`，全部初始为 nil，未匹配列保持 nil → `database/sql` 静默跳过 nil target。如果测试 FAIL，检查 `targets` 是否误用 `make([]any, 0)` + append 导致长度不匹配。 |
| 3 | **GREEN** | **验证 D2 实现已满足 D4 要求**：<br><br>• `targets` 初始化为 `make([]any, len(columns))`，所有元素为 nil。<br>• 匹配到的字段填入 `targets[i] = field.Addr().Interface()`。<br>• 未匹配列保持 nil → `rows.Scan` 对 nil target 静默跳过（`database/sql` 规范行为）。<br>• struct 有字段但结果集无对应列 → 该字段不在 targets 中，保持零值。<br>• 无 `db:` tag 的字段 → colIndex 中不存在，不会被填入 targets。<br><br>**如果 D2 实现使用了 `append` 而非预分配，此处需修正**。 |
| 4 | 确认 PASS | `go test -run 'TestScanRows' ./db/` — 全部 PASS（含新增 3 个容错测试）。 |
| 5 | commit | `test(pkg/db): Scan 容错测试 — 未匹配列跳过 / 缺失列零值 / 无 tag 字段忽略` |

**D5：平铺列→平铺 struct（拒绝嵌套）**

> 需求 D5：仅平铺列→平铺 struct，不支持嵌套/关联。不引入 ORM。

**涉及文件：** 编辑 `pkg/db/scan.go`（D2 ScanRows 追加校验）+ `pkg/db/scan_test.go`（追加测试）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 2 个测试函数**：<br><br>① `TestScanRows_RejectsNestedStruct`：定义 struct 含嵌入 struct（`type OrderWithUser struct { Order; User }` 匿名嵌入或显式嵌套 `Address struct{City string}`）。断言 `ScanRows` 返回 error 且含 "nested" 或 "not supported"——明确拒绝而非静默跳过。<br><br>② `TestScanRows_RejectsNonPointerSlice`：dest 为 `var users []User`（非 `[]*User`）。断言返回 error 且错误信息含 "[]*Struct" 提示用法。 |
| 2 | 确认 FAIL | `go test -run 'TestScanRows_Rejects' ./db/` — 预期 FAIL（D2 尚未检查嵌套/非指针 slice）。 |
| 3 | **GREEN** | **在 `ScanRows` 的类型断言步骤追加校验**：<br><br>① **非指针 slice 检测**：`elemPtr := destVal.Elem().Type().Elem()`（slice 元素类型），断言 `elemPtr.Kind() == reflect.Ptr`，否则返回带 `[]*Struct` 用法提示的错误。<br>② **嵌套 struct 检测**：遍历 `elemPtr.Elem()`（即 `*User` → `User`）的字段，若 `field.Type.Kind() == reflect.Struct` 且该字段**有 `db:` tag 指向非 "-" 的列**，则返回 `fmt.Errorf("pkg/db: nested struct field %q not supported — use flat struct", field.Name)`。**显式跳过**的情况：`db:"-"` tag（显式忽略）、无 `db:` tag（D4 容错忽略）。<br>③ **tag 选项规范化**：`db:` tag 可能含额外选项（`db:"id,omitempty"`）——在 colIndex 构建时已用 `strings.Split(tag, ",")[0]` 处理，此处无需额外改动。 |
| 4 | 确认 PASS | `go test -run 'TestScanRows' ./db/` — 全部 PASS（D5 约束测试 + 原有 D2/D4 测试均通过）。覆盖率 ≥ 80%。 |
| 5 | commit | `feat(pkg/db): 拒绝嵌套 struct 和非指针 slice — 平铺列约束 + 用法错误提示` |

**D6 🆕：分页辅助 — Paginate**

> 需求 D6：`Paginate(page, pageSize int) (limit, offset int, error)` — 标准化分页参数，默认 pageSize=20，最大 100，超限返回 error。

**涉及文件：** 编辑 `pkg/db/helpers.go`（Paginate + InClause 合并为 SQL 片段构建辅助）+ `pkg/db/helpers_test.go`。

> **知识点 — 为什么分页封装有价值：** GC23 要求所有列表 API 使用 `LIMIT OFFSET`。原始写法每个 endpoint 重复 pageSize 默认值/上限校验/offset 计算共 6 行，10 个服务 × 每个服务 3-5 个列表 API = 180-300 行重复代码。封装后一行 `limit, offset, err := db.Paginate(page, pageSize)`。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 4 个测试函数**：<br><br>① `TestPaginate_Defaults`：传入 `page=0, pageSize=0`，断言返回 `limit=20, offset=0, err=nil`（零值用默认值）。<br>② `TestPaginate_CustomPage`：传入 `page=3, pageSize=10`，断言 `limit=10, offset=20`。<br>③ `TestPaginate_MaxExceeded`：传入 `pageSize=200`，断言返回 error 且含 "max" 字样。<br>④ `TestPaginate_Negative`：传入 `page=-1` 或 `pageSize=-5`，断言返回 error（负值是非法输入，不静默用默认值）。 |
| 2 | 确认 FAIL | `go test -run 'TestPaginate' ./db/` — 预期 `Paginate` 未定义。 |
| 3 | **GREEN** | **实现 `Paginate(page, pageSize int) (int, int, error)`**：<br>**Step 1 — 负值校验：** if page < 0 → return `0, 0, fmt.Errorf("pkg/db: page must be >= 0, got %d", page)`。if pageSize < 0 → return `0, 0, fmt.Errorf("pkg/db: page_size must be >= 0, got %d", pageSize)`。<br>**Step 2 — 默认值（零值）：** if page == 0 → page = 1。if pageSize == 0 → pageSize = 20。<br>**Step 3 — 上限校验：** if pageSize > 100 → return `0, 0, fmt.Errorf("pkg/db: page_size must be <= 100, got %d", pageSize)`。<br>**Step 4 — 计算：** `limit = pageSize; offset = (page - 1) * pageSize; return`。 |
| 4 | 确认 PASS | `go test -run 'TestPaginate' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): Paginate 分页辅助（默认 20 / 最大 100）` |

**D7 🆕：IN 子句展开 — InClause**

> 需求 D7：`InClause(prefix string, values []any) (string, []any, error)` — 自动生成 `?` 占位符并拼接 args，空 values 返回 error。

**涉及文件：** 编辑 `pkg/db/helpers.go`（与 Paginate 同文件）+ `pkg/db/helpers_test.go`。

> **知识点 — IN 子句的手写陷阱：** `strings.Repeat("?,", len(ids))[:len-1]` 这行有三个隐藏 bug：① len(ids)==0 时 Repeat 返回 ""，切片 `""[:1]` panic；② `?` 数量与 args 数量不一致时 SQL 报错但难以定位；③ 拼接进 SQL 字符串有注入风险（虽然用了 `?` 占位符参数化，但占位符本身的构建逻辑分散在各服务容易出错）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 3 个测试函数**：<br><br>① `TestInClause_Valid`：`InClause("WHERE id IN", []any{1, 2, 3})` → 返回 `("WHERE id IN (?,?,?)", []any{1,2,3})`。<br>② `TestInClause_Empty`：传入 `[]any{}`，断言返回 error 且含 "empty" 字样。<br>③ `TestInClause_Single`：传入 `[]any{42}`，返回 `"WHERE id IN (?)"`——单个值也生成占位符（调用方无需判断 len==1 走 `=` 分支）。 |
| 2 | 确认 FAIL | `go test -run 'TestInClause' ./db/` — 预期 `InClause` 未定义。 |
| 3 | **GREEN** | **实现 `InClause(prefix string, values []any) (string, []any, error)`**：<br>**Step 1 — 空校验：** if len(values) == 0 → return `"", nil, fmt.Errorf("pkg/db: InClause values must not be empty")`。<br>**Step 2 — 构建占位符：** `placeholders := make([]string, len(values))` → for i := range values → `placeholders[i] = "?"`。<br>**Step 3 — 拼接：** `query := fmt.Sprintf("%s (%s)", prefix, strings.Join(placeholders, ","))`，`args := values`，return。 |
| 4 | 确认 PASS | `go test -run 'TestInClause' ./db/` — 3/3 PASS。 |
| 5 | commit | `feat(pkg/db): InClause IN 子句展开（防空 slice panic + 占位符数量不匹配）` |

**D8 🆕：结构体 INSERT — InsertRow**

> 需求 D8：`InsertRow(ctx context.Context, db *sql.DB, table string, src any) (sql.Result, error)` — 基于 `db:` tag 反射生成 `INSERT INTO table (cols) VALUES (?,...)`。返回 `sql.Result` 供调用方按需取 `LastInsertId()`（auto-increment 主键场景）或 `RowsAffected()`。

**涉及文件：** 编辑 `pkg/db/scan.go`（追加 `InsertRow`，复用 D2 的 colIndex 构建逻辑）+ `pkg/db/scan_test.go`（追加测试）。

> **知识点 — INSERT 的列顺序问题与 SELECT 对称：** `INSERT INTO users (name, email, role) VALUES (?, ?, ?)` 中的列名列表和 VALUES 列表必须一一对应。加字段后如果只加在 struct 不更新 SQL，列名顺序不匹配导致数据写入错误列。复用 D2 的 `db:` tag 反射引擎——从 struct 自动提取 `db:` tag → 生成列名列表和占位符列表，彻底消除此风险。
>
> **安全约定 — table 参数：** `table` 直接拼入 SQL 字符串（SQL 标识符不能用 `?` 占位符参数化）。**必须为编译期常量**（如 `"users"`、`"orders"`），**禁止**从用户输入或外部配置读取。`columns` 来自 struct 的 `db:` tag，编译期固定，无注入风险。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 4 个测试函数**（用 `sqlmock`）：<br><br>① `TestInsertRow_Basic`：struct `User{Name:"Alice", Email:"alice@test.com"}` 带 `db:` tag。断言 sqlmock 收到的 SQL 为 `INSERT INTO users (name, email) VALUES (?, ?)`，args 为 `["Alice", "alice@test.com"]`。断言返回的 `sql.Result` 非 nil。<br>② `TestInsertRow_SkipsUntagged`：struct 含无 `db:` tag 的字段。断言该字段不在 INSERT 列中。<br>③ `TestInsertRow_ReturnsExecError`：sqlmock 返回连接错误，断言 `InsertRow` 传播该错误。<br>④ `TestInsertRow_LastInsertId`：sqlmock 返回 `LastInsertId=42`。断言 `result.LastInsertId() == 42`（auto-increment 主键场景）。 |
| 2 | 确认 FAIL | `go test -run 'TestInsertRow' ./db/` — 预期 `InsertRow` 未定义。 |
| 3 | **GREEN** | **实现 `InsertRow(ctx context.Context, db *sql.DB, table string, src any) (sql.Result, error)`**：<br>**Step 1 — 反射提取：** `v := reflect.ValueOf(src)`，断言 `Kind() == Ptr && Elem().Kind() == Struct`。<br>**Step 2 — 构建列名列表和 args：** 遍历 `v.Elem().Type()` 的字段 → `tag := strings.Split(field.Tag.Get("db"), ",")[0]` → if tag == "" or tag == "-" → skip → `columns = append(columns, tag); args = append(args, v.Elem().Field(i).Interface())`。<br>**Step 3 — 执行：** `query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(columns, ", "), strings.Repeat("?,", len(columns))[:len(columns)*2-1])` → `return db.ExecContext(ctx, query, args...)`。调用方可按需 `result.LastInsertId()` 或忽略。 |
| 4 | 确认 PASS | `go test -run 'TestInsertRow' ./db/` — 4/4 PASS。 |
| 5 | commit | `feat(pkg/db): InsertRow 结构体 INSERT（复用 db: tag 反射引擎）` |

**D9 🆕：事务辅助 — WithTx**

> 需求 D9：`WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error` — 自动 Begin/Commit/Rollback，fn 返回 nil 才 Commit，panic 时仍 Rollback。

**涉及文件：** 新建 `pkg/db/tx.go` + `pkg/db/tx_test.go`。

> **知识点 — 事务的常见泄漏模式：** ① `defer tx.Rollback()` 后 `tx.Commit()` 成功返回——Rollback 在已提交的 tx 上调用是 no-op（无害但误导）；② 错误路径忘记 `tx.Rollback()`——连接不归还池，事务持有的行锁不释放；③ panic 时 `defer tx.Rollback()` 需要配合 `recover()`——直接 defer 不 recover 的话 Rollback 会执行，但 goroutine 仍 crash。`WithTx` 用 `defer` + `recover` 处理这三种情况。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 3 个测试函数**（用真实 MySQL 或 sqlmock 的 `ExpectBegin`/`ExpectCommit`/`ExpectRollback`）：<br><br>① `TestWithTx_Commit`：fn 返回 nil → 断言事务调了 Commit 而非 Rollback。<br>② `TestWithTx_Rollback`：fn 返回 error → 断言事务调了 Rollback，`WithTx` 返回该 error。<br>③ `TestWithTx_Panic`：fn 中 panic → 断言事务调了 Rollback（defer+recover），panic 重新抛出（`recover()` 后再 `panic(err)`）。 |
| 2 | 确认 FAIL | `go test -run 'TestWithTx' ./db/` — 预期 `WithTx` 未定义。 |
| 3 | **GREEN** | **实现 `WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error`**：<br>**Step 1 — Begin：** `tx, err := db.BeginTx(ctx, nil)` → `err != nil` 则返回 `fmt.Errorf("pkg/db: begin tx: %w", err)`。<br>**Step 2 — defer Rollback：** `defer tx.Rollback()`（Commit 后 Rollback 是 no-op，安全）。<br>**Step 3 — recover panic：** `defer func() { if r := recover(); r != nil { tx.Rollback(); panic(r) } }()`。**不赋值 err**——panic 后函数不正常返回，named return 的赋值是死代码。先显式 Rollback 再重新 panic，确保 Rollback 在 panic 传播前执行。注意：此 defer 在 Step 2 的 defer **之后**注册，LIFO 顺序下**先执行**——Rollback 在这里执行后，Step 2 的 defer Rollback 变为 no-op（已回滚）。<br>**Step 4 — 执行 fn + Commit：** `if err := fn(tx); err != nil { return err }` → `return tx.Commit()`。 |
| 4 | 确认 PASS | `go test -run 'TestWithTx' ./db/` — 3/3 PASS。 |
| 5 | commit | `feat(pkg/db): WithTx 事务辅助（自动 Rollback + panic 安全）` |

**D10 🆕：乐观锁更新 — UpdateWithVersion**

> 需求 D10：`UpdateWithVersion(ctx context.Context, db *sql.DB, query string, version int, args ...any) (bool, error)` — 追加 `AND version = $1` + `SET version = version + 1`。`RowsAffected==0` 返回 `(false, nil)`（版本冲突，非错误）。

**涉及文件：** 新建 `pkg/db/version.go` + `pkg/db/version_test.go`（或并入 `helpers.go`）。

> **知识点 — 乐观锁的版本号约定：** SQL 为 `UPDATE orders SET status=?, version=version+1 WHERE id=? AND version=?`。`version` 占位符在 SQL 中出现两次——等号右侧 `version+1` 是自增，`WHERE version=?` 是校验。
>
> **调用约定 — query 参数格式：** `query` 必须为完整的 `UPDATE table SET col1=?, ... WHERE <conditions>` 语句（**必须含 WHERE 子句**）。**实现通过 `strings.LastIndex(query, " WHERE ")` 定位 WHERE 位置**（取最后一个 ` WHERE ` 匹配，避免误匹配列名/值中的 WHERE 子串），在其**之前**的 SET 部分末尾插入 `, version = version + 1`，在 WHERE 部分末尾追加 ` AND version = ?`，args 末尾追加 `version` 值。示例：`UpdateWithVersion(ctx, db, "UPDATE orders SET status=? WHERE id=?", 3, "confirmed", 123)` → 最终 SQL `UPDATE orders SET status=?, version=version+1 WHERE id=? AND version=?`，args `["confirmed", 123, 3]`。**若 query 无 WHERE 子句，返回 error。**<br><br>**OR 安全约定：** 若 WHERE 含 `OR`，调用方**必须用括号包裹**原有条件：`WHERE (status=? OR alt_status=?)`。否则追加 `AND version=?` 后因 AND 优先级高于 OR 会改变语义（`A OR B AND C` ≡ `A OR (B AND C)`，版本检查仅对 B 生效）。

| 步 | 动作 | 内容 |
|----|------|------|
| 1 | **RED** | **编写 3 个测试函数**（用 sqlmock）：<br><br>① `TestUpdateWithVersion_Success`：sqlmock 期望 SQL 含 `SET status=?, version=version+1 WHERE id=? AND version=?`，args 含 `["confirmed", 123, 3]`（query 传入 `"UPDATE orders SET status=?"`，args 传入 `["confirmed", 123]`，version=3）。返回 `RowsAffected=1` → 断言 `(true, nil)`。<br>② `TestUpdateWithVersion_Conflict`：sqlmock 返回 `RowsAffected=0` → 断言 `(false, nil)`（版本冲突非 error）。<br>③ `TestUpdateWithVersion_OrWithParens`：query 传入 `"UPDATE orders SET status=? WHERE (alt_id=? OR id=?)"`，version=5。断言最终 SQL 含 `WHERE (alt_id=? OR id=?) AND version=?`，args 末尾为 `5`（括号包裹的 OR 条件 + AND version 正确组合）。 |
| 2 | 确认 FAIL | `go test -run 'TestUpdateWithVersion' ./db/` — 预期 `UpdateWithVersion` 未定义。 |
| 3 | **GREEN** | **实现 `UpdateWithVersion(ctx context.Context, db *sql.DB, query string, version int, args ...any) (bool, error)`**：<br>**Step 1 — 定位 WHERE：** `whereIdx := strings.LastIndex(query, " WHERE ")`，若 `whereIdx == -1` → `return false, fmt.Errorf("pkg/db: query must contain WHERE clause")`。<br>**Step 2 — 拼接 SQL：** `setPart := query[:whereIdx]`（SET 部分），`wherePart := query[whereIdx:]`（WHERE 部分，含 ` WHERE ` 前缀）。`fullQuery := setPart + ", version = version + 1" + wherePart + " AND version = ?"`。`fullArgs := append(args, version)`。<br>**Step 3 — 执行：** `result, err := db.ExecContext(ctx, fullQuery, fullArgs...)` → `err != nil` 则返回 `(false, fmt.Errorf("pkg/db: update with version: %w", err))`。<br>**Step 4 — 检查影响行数：** `rows, _ := result.RowsAffected()` → if rows == 0 → `return false, nil`。else → `return true, nil`。 |
| 4 | 确认 PASS | `go test -run 'TestUpdateWithVersion' ./db/` — 3/3 PASS。 |
| 5 | commit | `feat(pkg/db): UpdateWithVersion 乐观锁更新（版本冲突返回 false 不报错）` |

---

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
