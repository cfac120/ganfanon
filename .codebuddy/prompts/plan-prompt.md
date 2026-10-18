# 实施计划编制提示词（逐 service 平铺版 · 复制即用）

> **用法**：按段复制**整块**投喂给编制者——段内**无任何占位符**，服务名 / 需求文件 / 编号段 / 输出路径 / 端口 / proto 路径 / 落点目录 / 已知前置状态已全部填好。
> **编制流程（每段同此五步，顺序不可颠倒）**：① **前置门**——先审基准需求的**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源），出「建议改法」交人工确认并**回写需求后**才继续，回写未完成不得编写后续章节；② **讲解**（本服务功能 / 主要流程 / 主要技术栈 / 关键取舍，只 Why·What、**一次性写在计划开头，不在组件内重复**）；③ **按组件实施**（**组装顺序** `迁移/DDL → store+model → client/grpc → service → handler → integration → cmd`，按服务形态取舍——纯 gRPC 无 handler、无出站可省 client；**集成测试独立成一个组件**，置于 handler 之后、cmd 之前）；④ **DoD**；⑤ **非阻塞待修正项 +【待定默认值】**。
> **工程基线（参照 superpowers `writing-plans`）**：任务切到「一步一动作、动作即带可判定结果」；接口写清 consumes / produces 供相邻组件取用；DRY / YAGNI / TDD；**避免「计划比代码还长」的整段转录**（伪代码只到骨架、不写可粘贴实现）；交付前自检（编号覆盖 / 前后类型签名一致 / 篇幅与需求相称）。
> **段序 = `requirements.md` §2.4 构建顺序**（Phase 2 → Phase 4；Phase 5 前端由 `.codebuddy/prompts/frontend/` 提示词单独承载，不属本文件）。**user-svc 已建成，本文件不含 user-svc 段**。
> **ca-svc 段只编「合同与签章模块」**（需求 §4.5 / CT1–CT12）：证书模块（§4.3 / CA1–CA10）已建成、代码在 `services/ca-svc/internal/certificate/`，不在计划范围；合同模块逻辑落 `services/ca-svc/internal/contract/`，DDL 落 `services/ca-svc/migrations/`。
> **通用纪律在各段内完整重复**——单段即可独立投喂，复制时不必带其他段。

---

## 段 1 · product-svc（需求 §4.2 · PR1–PR23）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`product-svc`（产品 + 区域定价 + 媒体 + 优惠券模块，ST4）
- 基准需求：`docs/superpowers/requirements/4.2-product-svc.md`，编号段 **PR1–PR23（23 条）**
- 输出文件：`docs/superpowers/plans/4.2-product-svc.md`
- 代码落点：`services/product-svc/internal/`（含券子模块 `internal/coupon/`，**目录已建、内容为空**）+ `migrations/` + `cmd/`；当前 `internal/` 仅空骨架，**从零实现**
- 服务形态：REST + gRPC **同端口** `:8082`（h2c 双协议，方案 §2.2）；`/metrics` 走业务端口 8082（GC52 抓取目标之一）
- 端点：§9.2 全小节（产品浏览 / 分类 / 管理 CRUD / 状态 / 媒体预签名与回流 / 券模板 CRUD / 两处发券 / 券统计 / 消费侧死信 2 行）——**逐格以 §九 为准**（成功码按通用约定 ⑦、写端点幂等按 ⑧）
- proto：`proto/product/v1/`（同包双 service，`ST4`）——`ProductService`：`GetProduct` / `GetSku` / `ListProducts` / `GetProductPrice` / `GetProductStats`；`CouponService`：`ValidateCoupon` / `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`（**以上为实测方法集，无其他方法；新增须先改 proto**）
- 迁移：`services/product-svc/migrations/` **当前为空** → 序号从 **000001** 起（`scripts/migrate.sh` batch1 / `values.yaml` `migration.expectedVersions.product-svc` 现为 0，落地后上调）
- DB：`product_db`（独立库，GC20 禁跨库 JOIN）；账号 `product_svc`（`scripts/init-databases.sql`）
- Kafka：发布 `coupon.expiring`（#25）/ `coupon.issued`（#26）——**直接发布，不建 outbox 表**（OB8）；消费 `order-events` 的 `order.completed` 做行为发券（PR14 ②）→ 需 `processed_events` + `consumer_dead_letter`（OB7 / GC16），消费组 `product-svc-order`（GC19 附表，**不得复用他服务组名或共用位点**）
- Redis：附表 B 前缀 `coupon:*` + `upload:presign*` + `lock:cron-leader-product` + `user:revoked_at:*`（只读）；`coupon:lock:{order_id}`（5s）与 `coupon:idem:*`（24h）**两个 key 不得合并**（PR17）
- 定时任务：券到期提醒每日 00:30 `Asia/Shanghai`（PR10 / GC28 ③）；券定时发放由模板 `schedule_at` 驱动（`yearly` 于 MM-DD 当日 00:00 `Asia/Shanghai`、`once` 为 ISO 时刻，PR14 ①），leader 每 60s 扫描（`lock:cron-leader-product`，GC28 ①②③④⑤）
- 存储：RustFS `product-media` / `promotion-media` 公开读（GC29 / GC29a 预签名限流 / GC39 上传安全增量 / GC47 SDK 口径：双端点、`S3_ENDPOINT` 调 SDK、`S3_PUBLIC_ENDPOINT` 预签名、缩略图同步生成）
- 下游 gRPC：被调方白名单 `[order-svc, gateway]`（§2.5）；出站调用 user-svc（`GetUser` / `ListUserIDsByRole`，PR15 ① / PR14 ③）——`grpcx.NewClientUnaryInterceptors` 装配（3s / 重试 2 次，仅只读标 `WithRetryable`）
- env：GC43-B = 5 个 `mysql.*` + `redis.addr` + `jwt.secret` + `kafka.brokers` + `s3.endpoint` / `s3.access_key` / `s3.secret_key`；服务独有键（`CORS_*` 不属本服务）；`services/product-svc/.env.example` 只作本地模板
- 探针：REST `/health` / `/ready`；**readiness checker 组合在 §3.4 H 表中本服务行为「待实现 / 待需求定」（S3 / Redis 是否纳入待定；注意 S3 是媒体直传回流的硬依赖）**——实现前须先补齐口径（记第一章前置门，必要时回补需求登记）
- 范式样板：`services/user-svc`（`cmd/config.go` + `internal/{model,store,service,handler,grpc,client}` 分层 + migrations）
- SV 审查：**未做**——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV，未获裁决不代审

你是 CeramicTrade 的实施计划编制者。请为 **product-svc** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.2-product-svc.md`。

### 0. 纪律（违反即返工）

- **开工前置（① ② 不满足 → 先报并停，不硬编）**：① `python3 scripts/review/doclint.py` 退出码 0；② `requirements-index.md` §二 能反查到 `product-svc` 拆分件与 `PR1–PR23`。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 PR1–PR23 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源 / readiness checker「待需求定」），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算违背）。
- **两类性质分开**：① 口径依据 = 需求文档（`requirements.md` + `requirements/4.2-product-svc.md`）；② 接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`——点名的函数 / 签名 / 包路径 / env / Redis key / topic / 指标 / 端口 / NetworkPolicy / 迁移序号必须**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 `requirements-index.md` 定位**，再读 `requirements/4.2-product-svc.md`，按需回溯主文件（§一 / §二 / §三 / §九 9.2 / §七 / §八）；**禁止全量通读**。
- **编号纪律**：缺号封存不复用；引用方案事件编号带「方案」前缀；每个需求项写清编号并挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章（编号 / 现状原文 / 问题 / 建议改法 / 理由）。
- **不得编造**：未定义口径标「【待定默认值】+ 为什么需要」。
- **态度**：只陈述事实与判据；不恭维、不堆砌无据内容；**不过度设计**（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作，不单列成章）

逐条清点 **PR1–PR23** 并标注承载组件（覆盖率 100%；由其他服务承载的写明原因）；只以「组件 → 承载编号」映射体现在组件标题下，不输出追溯表章节。

### 2. 公共部分核对（内部动作；结论融入对应组件步骤）

1. **全局约束**：GC1（探针）/ GC6·GC7 / GC8（券模板维护与发券的角色 + 归属）/ GC14 TDD / GC20 / GC21（三端共用同一 REST API，服务层零适配）/ **GC23 分页（权威源 `pkg/db` D5 + `pkg/middleware` M6）** / GC25 / **GC26（`DECIMAL(12,2)`、`currency_code CHAR(3)`、单价公式 `original_price = ROUND(base_price × 区域系数 × 质量系数, 2)`、零浮点、券系数质量档 PR23）** / GC27 / GC28 ①②③④⑤（leader 抢锁与告警）/ GC29·GC29a·GC39·GC47 存储与预签名 / GC37（`JWTAuthWithRevocation`，**不是 `JWTAuth`**）/ GC38 / GC50 / GC53 / GC54（`admin ⊇ senior_admin`）/ GC56。
2. **Redis**：GC17 附表 A 逐 key（模式 / 类型 / TTL / 用途）、附表 B ACL 前缀（不得越权）；「次日零点」TTL 按 `Asia/Shanghai`。
3. **Kafka**：发布 2 事件**直接发布**（OB8，无 outbox 表）；消费 `order-events` 一事件、`processed_events` 幂等 + 手动 commit + 死信表（OB7）；消费组按 GC19 附表；GC18 双轨（`target_user_ids` 由发布方解析）；GC44；topic 名经 `KAFKA_TOPIC_*` 注入、**不得硬编码**。
4. **审计与指标**：L18 / L19 / L20 + GC46（`MaskEmail`、禁入字段）+ GC52（`upload_rejected_total{reason}` / `upload_presign_rejected_total{reason}` 已在表；本服务无新增则不新增）。
5. **gRPC 弹性**：§一 弹性表（下游 user-svc 3s / 只读可重试 2 次）+ §二 2.5 白名单 `[order-svc, gateway]`；被调方法名以弹性表表下注为权威。
6. **必测场景**：§一 必测场景清单中与本服务相关者——**券并发发放不超发**、**券核销并发抢用**（失败方补偿链含退定金 + `VoidContract` + 取消订单）、**质量等级价格**（`ROUND(base_price × 区域系数 × 质量系数, 2)`，六档质量系数 0→0.95 / 1→1.00 / 2→1.05 / 3→1.10 / 4→1.15 / 5→1.20）、**直传回流校验**（超限 / MIME 不符 → `DeleteObject` + 拒绝入库 + `upload_rejected_total`）。
7. **环境变量**：GC43 主表 + GC43-A / GC43-B 为唯一源；`services/product-svc/.env.example` 只作本地模板；新变量 → 第五章 + 落 `.env.example`；禁别名（`REDIS_HOST` / `MONGO_HOST` / `CA_ADDRESS`）。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4；**§9.2 全部端点行逐格**（方法 / 路径 / 角色枚举 / 幂等键 / 前置状态 / 错误码 / 分页 / 响应字段 / 成功码 ⑦ / 幂等 ⑧）；§八 ST1 / ST2 / **ST4（券模块子目录、同进程同库双 service）** / ST8 / ST9 / ST10 / ST11 ③（gRPC server 经装配点一次挂接）；GC45。
9. **迁移与模型**：GC24 + DP3 / DP3a / DP3b（expand-contract）；序号自 **000001** 起；MySQL 8.4 + `utf8mb4` / `utf8mb4_0900_ai_ci`、**时间列 `DATETIME(3)`（GC56）**；`db:` tag 与迁移逐字段一致（`dbtest.VerifyColumns` 可校）；迁移后 `make helm-sync-migrations` + 上调 `migration.expectedVersions.product-svc`。
10. **基础设施与本地栈**：§3.12 INF1–INF10 + §七 DP8；本服务 healthcheck 走 `/health`、依赖 `service_healthy`（禁 sleep 兜底）；DP1a ②（8082 REST 仅 gateway）③（8082 同端口 gRPC 额外放行 order-svc）⑪ RustFS ⑬ 探针；GC40 镜像基线。
11. **前端契约对照**：§六 FE1–FE14 中本服务承担项 + `requirements-frontend.md` 的 CL（商品列表 / 详情 / SKU 选择 / 询价车 / 促销位）与 AD（产品管理 / 媒体 / 券模板 / 发券 / 统计）行，与 §9.2 出参对账；金额十进制字符串（FW23，前端禁乘除 100）。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（不得逆序），REST + gRPC 同端口故保留 handler 段：① 迁移 / DDL（PR1 全部表，自 000001 起、遵守 expand-contract）→ ② store + model → ③ 出站 gRPC client（user-svc）+ 被调 gRPC server 装配与 `proto/product/v1` 契约核对（`ProductService` / `CouponService` 方法集，契约已存在则只核对；缺失先记第一章前置门）→ ④ service（产品 CRUD / 分类 / 区域定价 / 媒体回流 / 券模板 / 券发放与核销 / 统计）→ ⑤ Kafka 直发（券事件 OB8）+ Kafka 消费端（行为发券，`processed_events` + 死信）+ 定时任务（到期提醒 00:30 + 模板 `schedule_at` 扫描发放，同一 leader）→ ⑥ handler + 路由 + 中间件（§9.2 全端点）→ ⑦ 审计与指标接入 → ⑧ **integration（独立组件）**（testcontainers MySQL + 官方 Kafka 镜像 `-tags=integration`、bufconn grpc server；券并发发放不超发 / 核销并发抢用 / 质量等级价格 / 直传回流校验必测）→ ⑨ cmd（`main.go` 装配 + `cmd/config.go`）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：① 承载需求（`PR1–PR23` 编号 + 要点）② 职责与签名（文件路径 / 导出签名 / 关键结构体字段 / 窄接口写清 consumes·produces + 公共约束落点：Redis key、topic、端点行、弹性策略、env、指标、审计 action）③ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；上界禁可粘贴实现、下界禁一句话空壳）④ 单元测试（先写：service mock store / handler mock svc / 契约 `buf lint`；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试并说明期望失败形态——**跨进程集成用例（testcontainers【禁 bitnami、用官方镜像】/ bufconn）归组件 ⑧，不在此段**）⑤ 验证检查点（命令 + 断言，含 GC32 场景）。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit` 一次；**不测**第三方库自身 / DDL / 纯 CRUD 包装；**必测**业务规则与状态迁移、编排与补偿、幂等与并发竞态、失败与超时路径、权限归属、审计与指标落点、GC32 相关场景。**命令口径**：`make proto` / `proto-breaking` / `proto-docs` / `lint` / `test` / `build` / `migrate-up` / `migrate-down` / `helm-sync-migrations` / `dev-up`（`dead-letter-replay` 仍缺，不得写成既有命令）。

### 4. 规范与输出格式

遵循 Go 通用规范与**仓库既有工程样板**（错误映射 `pkg/apperr`、无全局状态、deadline 传播、`main.go` 只显式组装）；**写新组件前先读 `services/user-svc` 对应层**与 `pkg/` 同类组件，风格对齐，不另立范式。

```
# product-svc 实施计划
> 基准需求：docs/superpowers/requirements/4.2-product-svc.md（PR1–PR23）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·proto·helm 冲突 / 无权威源 / readiness checker「待需求定」）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈 / 上下游 / 关键取舍；附 env 与指标落点小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：迁移 → store+model → client+grpc → service → Kafka+定时 → handler → 审计指标 → integration（独立组件）→ cmd；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/4.2-product-svc.md` **一个文件**。

### 5. 自检（交付前）

- [ ] `PR1–PR23` 每条都挂在组件下，无遗漏、无凭空新增
- [ ] **第一章前置门**已清空：阻塞性需求问题（含 readiness checker「待需求定」）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤；env 以 GC43 为唯一源（新变量已记第五章并落 `.env.example`）；前端对照结论已落对应端点组件
- [ ] §9.2 每个端点行逐格对齐（角色枚举集合、成功码、幂等、响应字段指针可解析）
- [ ] 组件按**组装顺序**排列（迁移 → store+model → client+grpc → service → Kafka+定时 → handler → 审计指标 → integration → cmd），无逆序；**集成测试独立成组件**；迁移自 000001 起、遵守 expand-contract，已列 `make helm-sync-migrations` 与 `expectedVersions` 上调
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现
- [ ] `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` 的具名物逐个实测对齐，无照记忆写的签名
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言），无「测试通过」类表述
- [ ] 单元测试（组件内）不含第三方库自身 / DDL / 纯 CRUD 包装；集成测试组件必含券并发不超发 / 核销抢用 / 直传回流校验场景
- [ ] 无过度设计：未越 ST10 边界，未堆需求外组件
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章，未擅自改需求文档

---

## 段 2 · ca-svc —— 合同与签章模块（需求 §4.5 · CT1–CT12）

**已填好的固定事实（编制时直接采用，不需再确认；括号内为权威出处）**

- 目标：`ca-svc` 的**合同与签章模块**（证书模块 §4.3 / CA1–CA10 已建成，不在本计划范围）
- 基准需求：`docs/superpowers/requirements/4.3-4.5-ca-svc.md` §4.5，编号段 **CT1–CT12（12 条）**
- 输出文件：`docs/superpowers/plans/4.5-ca-svc-contract.md`
- 代码落点：逻辑 `services/ca-svc/internal/contract/`（ST4 子目录，**当前为空目录**）；DDL `services/ca-svc/migrations/`（现有 `000001_create_certificates` / `000002_create_ca_root`）
- 服务形态：**纯 gRPC**（无 REST、无 §九 端点行、不启业务 HTTP server），`:8086`，`/metrics` 走独立 `METRICS_PORT` 9086；与证书模块**同进程同库 `ca_db`、共用同一 `*grpc.Server` 与拦截器链**（§4.5 抬头）
- proto：**已就位、不要改**——`proto/ca/v1/ca.proto` 的 `ContractService`（`ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`，方法名以 §一 弹性表表下注为权威；字段与注解逐条对应 CT2 / CT3 / CT6 / CT10），生成产物 `proto/gen/go/ca/v1` **已含 `RegisterContractServiceServer` 与客户端接口**；本模块只差在 `services/ca-svc/cmd/main.go` 补注册（**当前 main.go 仅注册 `RegisterCertificateServiceServer`**）
- 本轮迁移三对文件（CT1 迁移登记块）：`000003_alter_certificates_as_of`（`certificates` 增 `not_before` / `not_after`、`user_id` 由 `VARCHAR(255)` 收窄至 `VARCHAR(36)`、时间列按 GC56 ①③ 改 `DATETIME(3)` 并改应用侧显式更新、`ca_root` 同口径整改、**存量行须先回填再 `NOT NULL`**）+ `000004`（`contracts`）+ `000005`（`signatures`）；落 `services/ca-svc/migrations/`（单一事实源）→ `make helm-sync-migrations` 同步 chart 副本（CI2 有漂移门禁）→ `helm/ceramic-trade/values.yaml` 的 `migration.expectedVersions.ca-svc` **2 → 5**（DP3a 就绪门）
- 调用方：**仅 order-svc**（四方法）；被调方白名单 `[order-svc, user-svc]` 已在 `cmd/main.go:120` 装配（CA8 / §2.5）——本模块**不再装配拦截器**，直接挂在同一 server 上
- 订单侧弹性（order-svc 件 §4.7 连接管理注）：`Timeout: 5s, MaxRetries: 2` + 独立熔断实例 `grpcx.NewCircuitBreaker("ca-svc", 5, 30*time.Second)`（G3 签名三参），四方法均标 `WithRetryable(ctx)`
- Kafka：**无**——不发布也不消费（CT9）；`KAFKA_*` 键已按 2026-10-16 裁决从共享 configmap 裁剪、ca-svc Pod 不再注入（GC43 / CT9），计划中**不得再建议注入或接入 Kafka 客户端**
- Redis：合同模块代码**不直接操作 Redis**（`ca:crl` 属证书模块）；本地调用验签会经证书模块读 CRL，其降级语义按 CA5（Redis 不可用降级纯 MySQL 检查）；本模块不新增 Redis key
- env：**无新增**——`CA_MASTER_KEY` / `DB_NAME` / `REDIS_USERNAME` / `HTTP_PORT` / `METRICS_PORT` / `SHUTDOWN_GRACE` 已由装配层承载（GC43 / GC43-B；`cmd/config.go` 已有 `loadSvcConfig` 自校验 `CA_MASTER_KEY`）
- 指标：**无新增**——`ca_certificates_issued_total` / `ca_certificates_revoked_total` / `ca_signature_verifications_total` / `ca_crl_fallback_total` 四项属证书模块（GC52 归属澄清，落 `internal/certificate/metrics.go`），本模块不得自造同名或新指标
- 审计（L18 ca-svc 组 / L19）：`contract_render` / `sign_contract` / `void_contract`；result 取值 `signed` / `hash_mismatch` / `cert_owner_mismatch` / `signature_invalid` / `success` / `rejected` / `failed`（CT7 + L19）；`user_id` 取请求内 `customer_id`（渲染 / 签章），作废记 `-`（L26 第三情形）
- 范式样板：**照 `services/ca-svc/internal/certificate/`**（同进程已建成模块：`ca.go` 自举 / `crypto.go` / `store.go` / `cache.go` / `service.go` / `metrics.go`），并照 `services/ca-svc/cmd/main.go` 的 bootstrap 顺序（ST8）；不另立范式、不引入 DI 框架
- SV 审查：**已执行**（2026-10-16，`SV100`–`SV104` 五条已修清——SV100 改 `helm/` Kafka 注入裁剪 + GC43 登记；SV101 反向改 U4 / U21③ 与 `services/user-svc/internal/client/caClient.go` 取响应 `status` 落库；SV102–SV104 改 CA10 引用与 `4.7-order-svc.md` 弹性注 / 熔断签名；`doclint` 退出码 0）。第一章前置门照此写「无遗留待修正项」的 SV 现状复核，并**复核这几处现状未被改回**
- 前置项状态（同文件末尾「ca-svc 开发前置项」）：1–4 已完成并核验销账；5（CA9 as-of 判定 + 000003 迁移）**Phase 3 待实现**——000003 迁移随合同组件同轮执行，CA9 的判定代码属证书模块；合同模块若先落地 000003，实时判定不受影响（CA9 明定）

你是 CeramicTrade 的实施计划编制者。请为 **ca-svc 的合同与签章模块**编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.5-ca-svc-contract.md`。

### 0. 纪律（违反即返工）

- **开工前置（① ② 不满足 → 先报并停，不硬编）**：① `python3 scripts/review/doclint.py` 退出码 0；② `docs/superpowers/requirements-index.md` §二 能反查到 `ca-svc` 拆分件与 `CT1–CT12`。SV 审查前置**已完成**（见上），不得自审或重做。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 CT1–CT12 与命中的全局约束有无**阻塞性问题**（口径缺失 / 相互矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源可依），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，并将根因在公共代码者列为**前置公共件**（改 `pkg/`/`proto/`/`helm/`/CI，先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】安全推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求文档是它的细化与落地拆分，**不得违背方案总体约定**；粒度不同不算违背（governance §二）。
- **两类性质分开**：① **口径依据 = 需求文档**（`requirements.md` + `requirements/4.3-4.5-ca-svc.md`）——判定"实现怎么做"只看它，`plans/` 其他计划与旧审查报告不作依据；② **接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`**——计划点名的函数 / 签名 / 包路径 / env / Redis key / topic / 指标 / 端口 / NetworkPolicy / 迁移序号必须**逐个实测存在且同名同义**（`proto/ca/v1/ca.proto` 已含 ContractService 全量契约，须逐字段核对 CT2 / CT3 / CT6 / CT10），**不得照记忆写签名**；对不上：**阻塞性**（缺原语 / 相互矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写需求 / 补公共件后**才可继续编码**；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，且先于本服务开发）。**边界**：代码只证"具名物存在且同名同义"，不证口径——只存在于代码 / 部署配置里的结论按**文档缺口**记第一章或第五章，不得拿"代码里就是这么写的"当依据。
- **先读 `docs/superpowers/requirements-index.md` 定位**，再读 `docs/superpowers/requirements/4.3-4.5-ca-svc.md` 的 §4.5 与末尾「CT1 迁移登记块」「ca-svc 开发前置项」「弹性（方案 §11.4）」，按需回溯主文件章节；**禁止全量通读**。
- **编号纪律**：缺号封存不复用、不重编号（封存号见 `requirements-id-registry.md`）；引用方案事件编号带「方案」前缀；每个需求项写清编号并挂到承载组件下。
- **不直接改需求文档**：发现错误 / 缺口 → **阻塞性写入第一章前置门**（交人工确认并回写后才继续编码）、**非阻塞写入第五章**（编号 / 现状原文 / 问题 / 建议改法 / 理由），均待确认后另行修订，不在计划内直接改需求。
- **不得编造**：实现必需但文档未定的口径，标「【待定默认值】+ 为什么需要」；待修正项须附需求原文证据，未发现真问题不写。
- **纯 gRPC 专项**：不得新建 REST handler / 路由层 / 业务 HTTP server（§4.3 抬头 / ST4）；不得新增第二个 `*grpc.Server`；不得重复装配拦截器链（`grpcx.NewServerUnaryInterceptors` 已在 main 装配）。
- **态度**：只陈述事实与判据，不写恭维 / 夸大表述；不为显得完整而堆砌无据的组件或风险；**不过度设计**（§八 ST10 是硬边界）；推断链不超过一步且须有原文或实测佐证，证据不足写「需人工确认」。

### 1. 需求清点（内部动作，不单列成章）

逐条清点 **CT1–CT12** 全部需求项并标注**承载组件**（覆盖率 100%；CT8 由 CT3 承载、CT11 由 order-svc / 前端承载、CT12 由装配层承载的写明原因）；结论只以「组件 → 承载编号」映射体现在组件标题下，**不输出追溯表章节**（`plan-review-prompt.md` 审查时自产覆盖差异表）。

### 2. 公共部分核对（内部动作；结论融入对应组件步骤，不单列成章）

逐条核对下列清单，把结论写进对应组件步骤：

1. **全局约束** §一 GC1–GC56 中本模块命中项：GC1 ③（纯 gRPC 服务探针为 gRPC Health，不存在 `/ready`）/ GC6（`buf.validate` 入参校验，`ContractRender` 的 `unit_price` / `subtotal` 必填、`client_ip` 的 `ip: true` 承载「缺失或非法 → InvalidArgument」）/ GC7 / GC14 TDD / GC20（`ca_db` 禁跨库 JOIN、合同模块不回查其他服务）/ GC25 分层 / **GC26（金额 `common.v1.Money` 十进制字符串，契约总额取 `orders.total_amount`、行小计 `subtotal`、渲染一行优惠减免）** / GC27 / GC46（PEM 与签名禁入日志、`MaskEmail` 脱敏、审计 IP 存带密钥 HMAC 摘要）/ GC50 / GC53（`GracefulStop` + `SHUTDOWN_GRACE` 排空）+ 服务模板关停顺序（metrics 最后停）/ GC54（不命中：无 REST 端点）/ GC56（时间列 `DATETIME(3)`）。**GC8 与 GC38 的适用范围均已含本模块**（2026-10-17 登记：GC8 含 ca-svc 合同模块 `SubmitSignature` 的证书归属与订单资源归属校验（CT3）；GC38 含 `ContractRenderResponse.html_content` 的 `html/template` 转义），实施按 CT2 / CT3 与 proto 注释口径执行，**无覆盖缺口**。
2. **Redis** —— GC17 附表 A/B：本模块**不新增 key**；唯一相关键 `ca:crl` 属证书模块（成员为 `serial_number`、无 TTL、ACL 前缀 `ca:*`），合同模块只经本地调用间接受其降级语义（CA5）。
3. **Kafka** —— **本模块不适用**：不发布不消费（CT9），无 Outbox 表（GC15 / GC16 / OB1 / OB7 均不命中）。计划须复核 `helm` 的注入裁剪现状即可，**不得新增任何 Kafka 客户端依赖或 `KAFKA_*` env**。
4. **审计与指标** —— §一 审计汇总（L18 / L19 / L20）+ GC46（禁入日志字段与 `MaskEmail`）+ GC52（**本模块无新增指标**；不得自造 `ca_*` 同名指标；复用 `/metrics` 与 `go_*`）。
5. **gRPC 契约与弹性** —— 方法名以 §一 弹性表**表下方法名注**为权威（`ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`；`RenderContract` / `CoordinateSignature` 不得使用）；§二 2.1 本服务四条通路 + 2.5 白名单 `[order-svc, user-svc]`；被调方只读 / 幂等语义（CT2 以 `order_id` 幂等、CT8 签章幂等、CT6 作废幂等 + `NotFound` 空操作、CT10 只读可重试）。
6. **必测场景** —— §一 必测场景清单中「**签章哈希比对**」（`document_hash` 不一致 → `InvalidArgument` + `hash_mismatch` 审计、不落库，CT3）为**本模块强制项**；「CRL 四段判定」属证书模块。
7. **环境变量** —— 唯一源 = GC43 主表 + 附表 GC43-A / GC43-B：**本模块无新增变量**；不得重复定义口径，`services/ca-svc/.env.example` 只是本地模板（服务独有键只有 `CA_MASTER_KEY`）。
8. **共享包、端点与服务骨架** —— §二 2.3（`pkg/` 取用，禁复制）、2.4（Phase 3，与 payment-svc / sourcing-svc 可并行，order-svc 最后）；**§九 REST 端点总表中本服务零端点行**（纯 gRPC），但**下游 order-svc 的两个端点行直接消费本模块出参**——`GET /api/v1/orders/{id}/contract`（取 `status` / `signed_at` / `document_hash`，无合同记录 → 404）与 `POST /api/v1/orders/{id}/contract/signatures`（`verified=false` + `reason_code`、幂等重放），须与之对账字段级一致；§八 ST1 / ST2 / **ST4（子目录承载、同进程同包双 service）** / ST8 / ST9 / ST10 / ST11 ③（拦截器经装配点一次挂接，**不得手写列表**）；GC45 文档（proto P7 / P8）。
9. **迁移与模型** —— GC24 + §七 DP3 / DP3a / DP3b（**expand-contract：同一发布只加表 / 加列 / 加索引**；`000003` 属 alter，须确认 DP3b 兼容性无破坏）；序号接 `services/ca-svc/migrations/` 现有最大号 **000002** → 本轮 000003 / 000004 / 000005（CT1）；列清单以 **CT1 为权威源**、`certificates` 列清单以 **CA7** 为权威源（CA7 已含 `not_before` / `not_after`，由 000003 落地）；结构体 `db:` tag 与迁移逐字段一致（`pkg/db/dbtest.VerifyColumns` 可校）；迁移后 `make helm-sync-migrations` + 上调 `migration.expectedVersions.ca-svc`。
10. **基础设施与本地栈** —— §3.12 INF1–INF10（INF1 组件与版本基线 / INF2 启动顺序与健康门〔纯 gRPC 服务 healthcheck 走 `METRICS_PORT` 的 `/metrics`，`depends_on: service_healthy`，**禁 sleep 兜底**〕/ INF3 宿主端口映射 / INF4 初始化脚本单一事实源〔迁移副本经 `make helm-sync-migrations` 同步〕/ INF5 认证基线 / INF6 / INF7 / INF8 / INF9 / INF10 全栈联调 `docker-compose.yml` 8 服务）+ §七 DP8（本地 `.env` → viper，容器内地址由 compose environment 覆盖）；DP1a ④（`:8086` 仅放行 `[user-svc, order-svc]`）、DP1a ⑬（kubelet 探针放行）、DP3 批次（`ca_db` 在 batch 1）、GC40 镜像基线（`golang:1.26-alpine` + `alpine:3.21`、非 root `UID/GID 10001`、运行镜像含 `ca-certificates` 与 `tzdata`）。
11. **前端契约对照（唯一涉及前端的核对）** —— 主文件 §六 FE1–FE14 中本模块承担项 + `requirements-frontend.md` 的 **CL37（签名输入为服务端下发的 32 字节 `document_hash`，须用户手势触发）** / **CL38（`verified=false` 与 `reason_code` 的展示路径、`contract.signed` 由 order-svc 发 #6）** / **CL40（`generated` → `signed` → `voided` 状态展示 + 签名时间戳）** / **CL2（签章算法固定 RSASSA-PKCS#1 v1.5 + SHA-256）** / **AD69（调试验签的四段判定与 503 / `valid=false` 区分）** 与本模块出参对账；`signing_payload` 即 32 字节 `document_hash`、以 hex 下发的编码口径（CT3 ③）须与前端一致。前端页面与交互不在本计划范围。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（**不得逆序**），纯 gRPC 无 handler、无出站 client：① 迁移 / DDL（`contracts` / `signatures` 建表 + `000003` alter，列清单以 CT1 为权威源、遵守 expand-contract）→ ② store + model（`contracts` / `signatures` 数据访问 + 领域模型，含 `*Tx` 变体与 1062 幂等哨兵）→ ③ gRPC 契约核对与被调实现（`ca.proto` 字段级核对【**不改 proto**】+ `Service` 直接实现 `ContractServiceServer` 四方法入站薄壳 + 进程内验签窄接口 `SignatureVerifier` / `CertFinder` + `time.Until(deadline)` 预算传播，§4.5 超时传播注）→ ④ service（`ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus` 四条主流程 + 幂等 / 事务 / CAS / hash 比对 / 证书归属 + 审计接入【`logger.Audit` / `AuditFailure`、`user_id` 取 `customer_id` / `-`、零新增指标】）→ ⑤ **integration（独立组件）**（bufconn：双 service 同 server 注册 + 调用方白名单 + protovalidate；testcontainers 真实 MySQL `-tags=integration`【**禁 bitnami、用官方镜像**】：跨层用例含「签章哈希比对」必测与并发签章恰 1 行）→ ⑥ cmd（`main.go` 注册 `RegisterContractServiceServer` + 配置零改动核对【本模块无新 env、无需改 `cmd/config.go`】+ `GracefulStop` 排空 / gRPC Health 探针回归）。

**每个组件五小段**（Why / What 讲解只写在第二章一次，**组件内不再重复 Why·What·How**）：

1. **承载需求** —— 本组件承载的 `CT1–CT12` 编号 + 一句话要点（CT8 由 CT3 承载、CT11 由前端 / order-svc 承载、CT12 由 cmd 装配承载的写明原因）。
2. **职责与签名** —— 文件路径与职责；导出类型与函数**签名**（`func (s *X) Method(ctx context.Context, ...) (T, error)` 级）、关键结构体字段、窄接口（由消费方定义，写清 **consumes / produces** 供相邻组件取用）；**公共约束落点写在这里**（proto 字段、错误码、审计 action、幂等键）。
3. **伪代码骨架** —— 流程分支、关键判据、事务边界、错误分支与调用顺序；按「先写失败测试 → 跑到确实失败 → 最小实现 → 跑到通过」的 TDD 动作序铺陈，**一步一动作、每步带可判定结果**。**上界：禁止可直接粘贴编译的实现代码**（无完整 SQL 拼装 / 模板全文 / 业务算法）；**下界：禁止只有一句话、无法据以编码的描述**。
4. **单元测试（先写）** —— 本组件**单元 / mock 层**用例（service mock store、契约 `buf lint` / `buf build`）；用例名 + 断言什么；表驱动 + `go test -race -cover`（命令口径 CI2 / 分层口径 CI3）；`testing/synctest` bubble 内一律用 `testutil.BubbleSafeLogger(t)`。**先写测试并说明期望失败形态，再写实现**。**跨进程集成用例（bufconn + testcontainers）不在此段，统一归组件 ⑤。**
5. **验证检查点** —— 跑哪些命令、断言什么。

组件集合须覆盖完整横切面：事务边界（`contracts` / `signatures` 同事务）、幂等与并发（`signatures.order_id` UNIQUE 兜底、`contracts.order_id` UNIQUE 命中即返回既有）、错误码映射（`pkg/apperr` / E7）、审计、优雅停机；分层严格按 GC25。**提交与测试纪律**：整个模块全部组件实现完且测试通过后再 `git commit` 一次；**不测**第三方库自身、DDL 与迁移脚本、纯 CRUD 包装；**必测**业务规则与状态迁移、幂等与并发竞态、失败与超时路径、证书归属校验、审计落点。

### 4. 规范与输出格式

遵循 Go 通用规范与**仓库既有工程样板**（错误映射 `pkg/apperr`、无全局状态、嵌套 deadline 传播、`main.go` 只显式组装不上 DI 框架）；**写新组件前先读 `services/ca-svc/internal/certificate/` 的对应层**与 `services/ca-svc/cmd/main.go`，风格与其对齐。

```
# ca-svc 合同与签章模块 实施计划
> 基准需求：docs/superpowers/requirements/4.3-4.5-ca-svc.md §4.5（CT1–CT12）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 相互矛盾 / 与已落地 pkg·proto·helm 冲突 / 无权威源）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（改 pkg/proto/helm/CI，先于编码）与 SV100–SV104 现状复核。**本门清空并回写前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈 / 上下游 / 关键取舍与理由；只陈述事实与理由；附审计与幂等落点小表——**一次性，组件内不重复**）
## 三、按组件划分的实施步骤（组装顺序：迁移 → store+model → gRPC 契约核对与被调实现 → service → **integration（独立组件）** → cmd；纯 gRPC 无 handler；每组件五小段：承载需求 / 职责与签名 / 伪代码骨架 / 单元测试（先写）/ 验证检查点）
## 四、完成标准（DoD）——逐条可判定：每条写明「跑什么命令 + 断言什么」；禁「测试通过」「功能正常」类不可验证表述
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由；可带默认值推进者）
```

交付物就是 `docs/superpowers/plans/4.5-ca-svc-contract.md` **一个文件**，不额外产出说明或报告文件。

### 5. 自检（交付前）

- [ ] `CT1–CT12` 每条都挂在组件下，无遗漏、无凭空新增（CT8 / CT11 / CT12 的承载归属已写明原因）
- [ ] **第一章前置门**已清空：新发现的阻塞性需求问题已列「建议改法」交人工确认并回写，前置公共件先于编码（2026-10-17 已登记的 GC8 / GC38 适用面、CT2 `coupon_amount` 派生口径、CT4 密钥来源三项修订为已决、不复列）；**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤；env 确认无新增且以 GC43 为唯一源；§六 FE1–FE14 与 CL37 / CL38 / CL40 / AD69 的对照结论已落对应组件
- [ ] 组件按**组装顺序**排列（迁移 → store+model → gRPC 契约/被调实现 → service → integration → cmd），无逆序；**集成测试独立成组件**；迁移序号 000003 / 000004 / 000005 接现有最大号 000002、遵守 expand-contract，已列 `make helm-sync-migrations` 与 `migration.expectedVersions.ca-svc` 2 → 5
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现（篇幅与需求相称）
- [ ] `proto/ca/v1/ca.proto` 与生成产物的每个字段已逐个实测对齐（未改 proto），`cmd/main.go` 注册点已写明
- [ ] 第四章 DoD 每条可判定（**仓库实有命令**：`make proto` / `make lint` / `make test` / `make migrate-up` / `make helm-sync-migrations` / `buf lint`）+ 断言，无「测试通过」类不可验证表述
- [ ] 单元测试（组件内）不含第三方库自身 / DDL / 纯 CRUD 包装；集成测试组件必含「签章哈希比对」与并发签章恰 1 行场景
- [ ] 无过度设计：未越 ST10 边界，未新增 REST 层 / 第二个 gRPC server / Kafka 客户端 / 新 env / 新指标
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】、「需人工确认」项已列入第五章，未擅自改需求文档；SV100–SV104 现状复核已入第一章（无遗留），未自审 SV

---

## 段 3 · payment-svc（需求 §4.4 · PAY1–PAY19）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`payment-svc`（模拟第三方支付网关；收银台由 gateway SSR 渲染，不落在本服务）
- 基准需求：`docs/superpowers/requirements/4.4-payment-svc.md`，编号段 **PAY1–PAY19（19 条）**
- 输出文件：`docs/superpowers/plans/4.4-payment-svc.md`
- 代码落点：`services/payment-svc/internal/`（支付单状态机 / 退款 / 交易记录 / 幂等去重 / 惰性关单）+ `migrations/` + `cmd/`；当前 `internal/` 仅空骨架，**从零实现**
- 服务形态：**纯 gRPC**（无 REST、无 §九 端点行、不启业务 HTTP server），`:8085`，`/metrics` 走独立 `METRICS_PORT` 9085
- proto：`proto/payment/v1/`，实测方法集**恰为 6 个**：`CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` / `GetPaymentStats`（gateway Dashboard，GW6）。**两处易错点（实测确认）**：① **无「重开」独立 RPC**——PAY17 重开 = order-svc 递增台账 `seq`、换新 `biz_no` 后再次调 `CreatePayment`，准入校验（`INIT` / `SUCCESS` 返原单、累计 5 张上限）全在 `CreatePayment` 内；② **无 `QueryRefund`**（PAY19：`Refund` 同步返回结果、不模拟异步退款与退款查单）
- 迁移：`services/payment-svc/migrations/` **当前为空** → 从 **000001** 起（batch1 / `expectedVersions.payment-svc` 现为 0）
- DB：`payment_db`（独立库）；Redis：附表 B 前缀 **`pay:idem:*`**，含 `pay:idem:{biz_no}:CONFIRM` 在飞占位（TTL 60s，PAY5 / PAY12）
- Kafka：**直接发布** `payment.succeeded` / `payment.closed` / `payment.refunded`（OB8，**不建 outbox 表**）；payload 必携 `event_id` / `order_id` / `biz_no` / `payment_no` / `payment_type` / `amount` / `currency_code`（退款另携 `refund_no` / `refund_amount`）；**本服务不消费 Kafka**
- 熔断：**payment-svc 链路不设熔断**（方案 §11.4 + 弹性表——`QueryPayment` 承担超时判定 / 前端轮询 / 惰性关单 / 兜底推进四个职责，熔断会切断兜底）；调用方 order-svc 配独立实例、**仅 `QueryPayment` 标 `WithRetryable`**，写方法永不盲重试（超时改走幂等键查询）
- 状态机：PAY16（5 态 `INIT` → `SUCCESS` / `FAILED`（非终态可重试）/ `CLOSED` / `REFUNDED`；重开规则与幂等分工 PAY5 / PAY17）；GC2 非法迁移 409
- 密钥：`PAYMENT_HMAC_KEY`（≥32B，`pay_token` 派生；PAY2 契约）；env：GC43-B = 5 个 `mysql.*` + `redis.addr` + `jwt.secret` + `kafka.brokers` + 服务专属必填 `PAYMENT_HMAC_KEY`（`loadSvcConfig` 自校验，**空串即缺失**）
- 探针：gRPC Health（**不存在 `/ready`**）；**readiness checker 组合在 §3.4 H 表中本服务行为「待实现 / 待需求定」**（注：本服务不经 outbox，Kafka「可排除」理由不适用）——实现前补口径或记第一章前置门
- 业务常数：模拟支付成功率 90% / 失败率 10%（PAY6，失败为非终态可重试）
- 范式样板：**纯 gRPC 看 `services/ca-svc`**（`cmd/main.go` + `cmd/config.go` + `internal/{certificate}` 分层 + migrations，无 HTTP handler 与路由层）
- SV 审查：**未做**——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV

你是 CeramicTrade 的实施计划编制者。请为 **payment-svc** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.4-payment-svc.md`。

### 0. 纪律（违反即返工）

- **开工前置**：① `python3 scripts/review/doclint.py` 退出码 0；② index §二 能反查 `payment-svc` 拆分件与 `PAY1–PAY19`。不满足 → 先报并停。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 PAY1–PAY19 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源 / readiness checker「待需求定」），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算）。
- **两类性质分开**：口径依据 = 需求文档；接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`，点名的函数 / 签名 / env / Redis key / topic / 指标 / 端口 / 迁移序号**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 index 定位**，再读 `requirements/4.4-payment-svc.md`，按需回溯主文件；**禁止全量通读**。
- **编号纪律**：缺号封存不复用；方案事件编号带「方案」前缀；每条需求项挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章；不得编造未定义口径（标「【待定默认值】+ 为什么需要」）。
- **纯 gRPC 专项**：不得新建 REST handler / 路由层 / 业务 HTTP server；gRPC server 经 `grpcx.NewServerUnaryInterceptors` 一次挂接（ST11 ③），**不得手写拦截器列表**。
- **态度**：只陈述事实与判据；不恭维、不堆砌；不过度设计（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作）

逐条清点 **PAY1–PAY19** 并标注承载组件（覆盖率 100%；由 order-svc / gateway 承载的写明原因）；只以「组件 → 承载编号」映射体现在组件标题下。

### 2. 公共部分核对（内部动作；结论融入组件步骤）

1. **全局约束**：GC1 ③ / GC6·GC7 / GC14 TDD / GC20 / **GC26（金额 `DECIMAL(12,2)`、`currency_code CHAR(3)`、退款以正数记录、禁浮点与禁「分」int64）** / GC25 / GC27 / **GC28 不命中（无定时任务与 leader 锁：惰性关单由 `QueryPayment` 读路径触发——PAY11 明定「不设专用定时扫描器」；`pay:idem:*` 是幂等占位、非 leader 锁）** / GC37（不适用：无 REST 入站）/ GC46 / GC50 / GC53 / GC56。**GC8 的适用范围不含本服务**（= order / user / sourcing / product / gateway）——支付入口的角色与资源归属校验落在 order-svc REST 层（本服务只按 `biz_no` 幂等与状态机判定）；若判定该覆盖有缺口，记第五章。
2. **Redis**：GC17 附表 A / B——`pay:idem:*`（占位键、TTL、用途、在飞判定语义 PAY11 ⑤ / PAY12）；不得越权访问他服务前缀。
3. **Kafka**：直接发布 3 事件（OB8，**无 outbox 表**）；payload 字段清单与 `event_id` 产生口径（发布方 `uuid.NewString()`）照 §2.2；topic 名经 `KAFKA_TOPIC_PAYMENT` 注入、不得硬编码；GC19 / GC44；**不消费任何事件**。
4. **审计与指标**：L18（payment-svc 组 action）/ L19 / L20 + GC46 + GC52（`payment_reopen_exhausted_total{payment_type}`、`payment_succeeded_after_cancel_total` 已在表；本服务无新增则不新增）。
5. **gRPC 弹性**：§一 弹性表 payment-svc 行（order-svc → payment：3s；仅 `QueryPayment` 可重试 2 次；写方法永不重试）+ §二 2.5 白名单 `[order-svc, gateway]`；方法名以弹性表表下注为权威。
6. **必测场景**：§一 必测场景清单中本服务相关项——**幂等键不得派生新单**、**关单与付款竞态**、**退款双路径去重**、支付失败后重开（PAY5 ② / PAY7 / PAY12 / PAY17）。
7. **环境变量**：GC43 主表 + GC43-B 为唯一源；`PAYMENT_HMAC_KEY` 必填、`loadSvcConfig` 自校验（空串即缺失，不得经 base64 解码静默放行）；`services/payment-svc/.env.example` 只作本地模板。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4（Phase 3，与 ca-svc 合同模块 / sourcing-svc 可并行）；**§九 本服务零端点行**，但 order-svc 的支付端点与 `GET /api/v1/orders/{id}/payments/latest` / `GET /api/v1/payments/{payment_no}` / 收银台确认与取消端点直接消费本服务出参，须字段级对账；§八 ST1 / ST2 / ST8 / ST9 / ST10 / ST11 ③；GC45。
9. **迁移与模型**：GC24 + DP3 / DP3a / DP3b；序号自 **000001** 起；MySQL 8.4 + `utf8mb4` / `utf8mb4_0900_ai_ci`、**时间列 `DATETIME(3)`（GC56）**；`db:` tag 与迁移逐字段一致（`dbtest.VerifyColumns`）；迁移后 `make helm-sync-migrations` + 上调 `expectedVersions.payment-svc`。
10. **基础设施与本地栈**：§3.12 INF1–INF10（INF2：纯 gRPC 服务 healthcheck 走 `METRICS_PORT` 的 `/metrics`；依赖 `service_healthy`，禁 sleep 兜底）+ §七 DP8；DP1a ④（`:8085` 放行 `[order-svc, gateway]`）、⑬ 探针放行；GC40 镜像基线。
11. **前端契约对照**：§六 FE1–FE14 中本服务承担项 + `requirements-frontend.md` 的 CL32 / CL32b / CL48（收银台取数、轮询、`pay_token` 原样回传不得构造）与 PAY15 / E5 的错误响应口径对账（gateway SSR 携带终端用户 JWT，GC50 / GC55）。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（不得逆序），纯 gRPC 无 handler、无出站 client：① 迁移 / DDL（**`transactions` / `refunds` 两表**，PAY1 为权威列清单；`refunds` **无 `status` 列**——行存在即退款已落库，判据为 `refund_no` / `biz_no` 查得行；自 000001 起）→ ② store + model → ③ gRPC 契约核对与被调实现（`proto/payment/v1` 恰 6 方法 `CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` / `GetPaymentStats`，契约已存在则只核对；`Service` 直接实现 `PaymentServiceServer`）→ ④ service（状态机 PAY16 / 幂等 PAY5 / HMAC `pay_token` PAY2 / `CreatePayment` 内重开准入 PAY17 / 退款 PAY7 / `QueryPayment` 五用途含惰性关单 PAY11 ③ + 3 事件直发 + 审计与指标接入）→ ⑤ **integration（独立组件）**（bufconn + testcontainers 真实 MySQL `-tags=integration`【禁 bitnami、用官方镜像】：幂等键不派生新单 / 关单与付款竞态 / 退款双路径去重 / 失败后重开必测）→ ⑥ cmd（`main.go` 装配 + `cmd/config.go` 的 `PAYMENT_HMAC_KEY` 自校验）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：① 承载需求 ② 职责与签名（含公共约束落点，窄接口写清 consumes·produces）③ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；上界禁可粘贴实现、下界禁一句话）④ 单元测试（先写：service mock store；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试说明期望失败形态——**bufconn + testcontainers 集成用例归组件 ⑤**）⑤ 验证检查点（命令 + 断言）。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit`；**不测**第三方库自身 / DDL / 纯 CRUD 包装；**必测**状态迁移、幂等与并发竞态、失败与超时路径、金额口径、审计与指标落点。**命令口径**：`make proto` / `proto-breaking` / `lint` / `test` / `build` / `migrate-up` / `helm-sync-migrations`（`dead-letter-replay` 仍缺，不得写成既有命令）。

### 4. 规范与输出格式

遵循 Go 通用规范与仓库样板（错误映射 `pkg/apperr`、无全局状态、deadline 传播、不引入 DI 框架）；**写新组件前先读 `services/ca-svc` 的对应层**（纯 gRPC 范式），风格对齐。

```
# payment-svc 实施计划
> 基准需求：docs/superpowers/requirements/4.4-payment-svc.md（PAY1–PAY19）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·proto·helm 冲突 / 无权威源 / readiness checker「待需求定」）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈 / 上下游 / 关键取舍；附状态机与幂等落点小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：迁移 → store+model → gRPC 契约/被调实现 → service → integration（独立组件）→ cmd；纯 gRPC 无 handler；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/4.4-payment-svc.md` **一个文件**。

### 5. 自检（交付前）

- [ ] `PAY1–PAY19` 每条都挂在组件下，无遗漏、无凭空新增
- [ ] **第一章前置门**已清空：阻塞性需求问题（含 readiness checker「待需求定」）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤；`PAYMENT_HMAC_KEY` 自校验路径已写明
- [ ] 组件按**组装顺序**排列（迁移 → store+model → gRPC 契约/被调实现 → service → integration → cmd），无逆序；**集成测试独立成组件**；迁移序号自 000001 起、遵守 expand-contract，已列同步与 expectedVersions 上调
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现
- [ ] `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` 具名物逐个实测对齐
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言）
- [ ] 单元测试（组件内）不含第三方库自身 / DDL / 纯 CRUD 包装；集成测试组件必含幂等不派生新单 / 关单付款竞态 / 退款双路径去重
- [ ] 无过度设计：未越 ST10 边界，未新增 REST 层 / Kafka 消费端 / 熔断器
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章；readiness checker「待需求定」已按前置门处理

---

## 段 4 · sourcing-svc（需求 §4.6 · S1–S23）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`sourcing-svc`（寻源单生成 / 供应商匹配 / 报价排序 / 供应商选定 / 供应商副本同步）
- 基准需求：`docs/superpowers/requirements/4.6-sourcing-svc.md`，编号段 **S1–S23（23 条）**
- 输出文件：`docs/superpowers/plans/4.6-sourcing-svc.md`
- 代码落点：`services/sourcing-svc/internal/` + `migrations/` + `cmd/`；当前 `internal/` 仅空骨架，**从零实现**
- 服务形态：REST + gRPC **同端口** `:8084`（h2c）；`/metrics` 走业务端口 8084；端点 **§9.4**
- 迁移：`migrations/` **为空** → 自 **000001** 起；**注意批次**：`sourcing_db` 在 DP3 **batch 2**（引用 batch 1 的 `user_db`），`expectedVersions.sourcing-svc` 现为 0
- DB：`sourcing_db`；Redis：附表 B 前缀 `lock:cron-leader-sourcing` + `user:revoked_at:*`（只读）
- Kafka：发布 `sourcing-events` **5 事件**（Outbox：`sourcing.review.started` / `sourcing.supplier.selected` / `sourcing.published` / `sourcing.quote.deadline` / `sourcing.cancelled`）；消费 `user-events` 的 `user.supplier.changed` / `user.supplier_tag.changed` 做主数据副本全量覆盖 → 需 `processed_events` + `consumer_dead_letter`（OB7 / GC16）；消费组按 GC19 附表登记值（`{service}-{purpose}`），**不得复用 notify-svc 的组名或共用位点**
- 定时任务：报价截止判定 + 报价排序（**同一 leader 循环**，每 60s；`sourcing_ranking_failed_total` 告警）；leader 选举 `lock:cron-leader-sourcing`（GC28 ①②③④⑤：抢锁 10s / TTL 30s / 周期 60s / `Asia/Shanghai` / 失败跳过并告警）
- gRPC：**无同步 gRPC 下游**（§2.1 / S18）；proto `proto/sourcing/v1/` 的**唯一 RPC = `GetSourcingStats`**（实测）——**不存在面向 order-svc / notify-svc 的业务 gRPC 方法**（订单侧推进 `SOURCING_REVIEW`、寻源单中止全靠 Kafka 事件），被调方白名单**仅 gateway**（Dashboard）
- 状态机：S14（4 态 `OPEN` / `UNDER_REVIEW` / `SUPPLIER_SELECTED`（条件终态）/ `CANCELLED`（绝对终态）；非法迁移 `FailedPrecondition` 409，幂等重放为唯一例外）
- env：GC43-B = 5 个 `mysql.*` + `redis.addr` + `jwt.secret` + `kafka.brokers`；`services/sourcing-svc/.env.example` 只作本地模板
- 探针：REST `/health` / `/ready`；readiness checker 组合在 §3.4 H 表本服务行为「待实现 / 待需求定」（Kafka 排除已登记：outbox 先落 MySQL，GC1 ①）——实现前补口径或记第一章前置门
- 范式样板：`services/user-svc`
- SV 审查：**未做**——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV

你是 CeramicTrade 的实施计划编制者。请为 **sourcing-svc** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.6-sourcing-svc.md`。

### 0. 纪律（违反即返工）

- **开工前置**：① `python3 scripts/review/doclint.py` 退出码 0；② index §二 能反查 `sourcing-svc` 拆分件与 `S1–S23`。不满足 → 先报并停。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 S1–S23 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源 / readiness checker「待需求定」），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算）。
- **两类性质分开**：口径依据 = 需求文档；接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`——点名具名物**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 index 定位**，再读 `requirements/4.6-sourcing-svc.md`，按需回溯主文件；**禁止全量通读**。
- **编号纪律**：缺号封存不复用；方案事件编号带「方案」前缀；每条需求项挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章；不得编造未定义口径。
- **态度**：只陈述事实与判据；不恭维、不堆砌；不过度设计（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作）

逐条清点 **S1–S23** 并标注承载组件（覆盖率 100%）；只以「组件 → 承载编号」映射体现在组件标题下。

### 2. 公共部分核对（内部动作；结论融入组件步骤）

1. **全局约束**：GC1 / GC6·GC7 / GC8（供应商选定与报价提交的角色 + 归属）/ GC14 TDD / GC20 / GC21 / GC23 分页 / GC25 / GC26（比率类字段可用 `double`，金额仍 `Money`）/ GC27 / **GC28 ①②③④⑤（抢锁 / 续约 / Lua 校验释放 / `Asia/Shanghai` / 降级与告警）** / GC37（`JWTAuthWithRevocation`）/ GC38 / GC50 / GC53 / GC54 / GC56。
2. **Redis**：GC17 附表 A / B——`lock:cron-leader-sourcing`（TTL 30s、Lua 校验释放）、`user:revoked_at:*` 只读；不得越权。
3. **Kafka**：发布 5 事件（Outbox，OB1 / OB2 列清单 + PascalCase 映射）；消费 2 事件（OB7 幂等 + 死信 + 手动 commit）；GC18 双轨、GC19 分区键与消费组、GC44；topic 名经 `KAFKA_TOPIC_*` 注入、不得硬编码。
4. **审计与指标**：L18（sourcing-svc 组 action）/ L19 / L20 + GC46 + GC52（`sourcing_ranking_failed_total` 已在表；`failed` 排序保留 OPEN 待下轮，不自动取消）。
5. **gRPC 弹性**：本服务**无同步 gRPC 下游**（§2.1 / S18）；被调方白名单仅 gateway（S18：order-svc 与 sourcing-svc 纯 Kafka 通信，白名单不开放）；`GetSourcingStats` 供 Dashboard 聚合（errgroup 并行由 gateway 侧编排）。
6. **必测场景**：§一 必测场景清单中本服务相关项——**寻源邀约快照不随标签变动**、质量等级匹配、竞价排序与选定（含有效报价 < 3 转 `UNDER_REVIEW`）、寻源截止判定单次执行。
7. **环境变量**：GC43 主表 + GC43-B 唯一源；无服务独有键则不新增；`.env.example` 只作本地模板。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4（Phase 3，可与 payment-svc 并行）；**§9.4 全部端点行逐格**（角色枚举 / 成功码 ⑦ / 幂等 ⑧ / 分页）；§八 ST1 / ST2 / ST8 / ST9 / ST10 / ST11 ③；GC45。
9. **迁移与模型**：GC24 + DP3 **batch 2**（依赖 `user_db`）/ DP3a / DP3b；序号自 **000001** 起；MySQL 8.4 + `utf8mb4` / `utf8mb4_0900_ai_ci`、**时间列 `DATETIME(3)`（GC56）**；`db:` tag 与迁移逐字段一致（`dbtest.VerifyColumns`）；迁移后 `make helm-sync-migrations` + 上调 `expectedVersions.sourcing-svc`。
10. **基础设施与本地栈**：§3.12 INF1–INF10（INF2 healthcheck 走 `/health`、禁 sleep 兜底）+ §七 DP8；DP1a ③（8084 仅 gateway）、⑬ 探针放行；GC40 镜像基线。
11. **前端契约对照**：§六 FE1–FE14 中本服务承担项 + `requirements-frontend.md` 的 SP 行（供应商门户的报价提交 / 截止展示 / 选定结果）与 AD 行（管理端寻源单与报价管理、供应商审核相关展示）对账 §9.4 出参。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（不得逆序），REST + gRPC 同端口故保留 handler 段（本服务无同步 gRPC 下游，client 段仅被调 server）：① 迁移 / DDL（自 000001 起、DP3 batch 2 依赖 `user_db`）→ ② store + model → ③ 被调 gRPC server 装配与 `proto/sourcing/v1` 契约核对（**唯一被调方法 `GetSourcingStats`**，契约已存在则只核对；无同步出站 client）→ ④ service（寻源单生成 S1–S4 / 邀请与匹配 / 报价提交与排序 S8–S9 / 选定 S11–S12 / 取消 S17 / 副本同步 S22）→ ⑤ Outbox 发布端（5 事件）+ Kafka 消费端（user-events 副本）+ 定时任务（截止 + 排序，同一 leader 循环）→ ⑥ handler + 路由 + 中间件（§9.4 全端点）→ ⑦ 审计与指标接入 → ⑧ **integration（独立组件）**（testcontainers 真实 MySQL + 官方 Kafka `apache/kafka:4.2.0` `-tags=integration`、bufconn grpc server；寻源邀约快照不随标签变动 / 截止判定单次执行必测）→ ⑨ cmd（`main.go` 装配 + `cmd/config.go`）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：承载需求 / 职责与签名（含公共约束落点，窄接口写清 consumes·produces）/ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；上界禁可粘贴实现、下界禁一句话）/ 单元测试（先写：service mock store / handler mock svc / 契约 `buf lint`；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试说明期望失败形态——**testcontainers 集成用例（禁 bitnami、用官方镜像 `apache/kafka:4.2.0`）/ bufconn 归组件 ⑧**）/ 验证检查点。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit`；**不测**第三方库自身 / DDL / 纯 CRUD 包装；**必测**业务规则与状态迁移、幂等与并发竞态、失败与超时路径、leader 抢锁失败跳过、审计与指标落点。**命令口径**：`make proto` / `proto-breaking` / `lint` / `test` / `build` / `migrate-up` / `helm-sync-migrations`。

### 4. 规范与输出格式

遵循 Go 通用规范与仓库样板（错误映射 `pkg/apperr`、无全局状态、deadline 传播、不引入 DI 框架）；**写新组件前先读 `services/user-svc` 对应层**，风格对齐。

```
# sourcing-svc 实施计划
> 基准需求：docs/superpowers/requirements/4.6-sourcing-svc.md（S1–S23）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·proto·helm 冲突 / 无权威源 / readiness checker「待需求定」）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈 / 上下游 / 关键取舍；附状态机与 Redis / Kafka 落点小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：迁移 → store+model → gRPC 被调装配 → service → Outbox+Kafka+定时 → handler → 审计指标 → integration（独立组件）→ cmd；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/4.6-sourcing-svc.md` **一个文件**。

### 5. 自检（交付前）

- [ ] `S1–S23` 每条都挂在组件下，无遗漏、无凭空新增
- [ ] **第一章前置门**已清空：阻塞性需求问题（含 readiness checker「待需求定」）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤
- [ ] §9.4 每个端点行逐格对齐
- [ ] 组件按**组装顺序**排列（迁移 → store+model → gRPC 被调装配 → service → Outbox+Kafka+定时 → handler → 审计指标 → integration → cmd），无逆序；**集成测试独立成组件**；迁移自 000001 起、batch 2 依赖已写明、已列同步与 expectedVersions 上调
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现
- [ ] `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` 具名物逐个实测对齐
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言）
- [ ] 单元测试（组件内）不含第三方库自身 / DDL / 纯 CRUD 包装；集成测试组件必含快照不随标签变动 / 截止判定单次执行
- [ ] 无过度设计：未越 ST10 边界，未新增同步 gRPC 下游（白名单仍仅 gateway）
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章；readiness checker「待需求定」已按前置门处理

---

## 段 5 · order-svc（需求 §4.7 · CR1–CR8 / EV1–EV10（EV4 封存）/ FF1–FF11 / O1 / OR1–OR20）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`order-svc`（下单编排 + 10 态订单状态机 + 履约 + Saga 补偿 + 卡单扫描）
- 基准需求：`docs/superpowers/requirements/4.7-order-svc.md`，编号段 **CR1–CR8（8）/ EV1–EV10（9 条，EV4 封存）/ FF1–FF11（11）/ O1（1）/ OR1–OR20（20）**
- 输出文件：`docs/superpowers/plans/4.7-order-svc.md`
- 代码落点：`services/order-svc/internal/` 按 `{order,fulfillment,event}` 划分子目录（§八；**无 inquiry**：询盘在 notify-svc）+ `migrations/` + `cmd/`；当前 `internal/` 仅空骨架（子目录待建），**从零实现**
- 服务形态：REST + gRPC **同端口** `:8083`（h2c）；`/metrics` 走业务端口 8083；端点 **§9.3**（含 6 个状态推进类写端点，成功时返回订单变更后快照、字段集 = OR11）
- proto：`proto/order/v1/`，实测**唯一 RPC = `GetOrderStats`**（Dashboard，被调白名单仅 gateway）——**无面向其他服务的业务 gRPC 方法**（所有编排出站为客户端调用）
- 迁移：`migrations/` **为空** → 自 **000001** 起；**DP3 batch 2**（引用 `user_db` / `product_db` / `payment_db` / `ca_db`）；`expectedVersions.order-svc` 现为 0
- DB：`order_db`；Redis：附表 B 前缀 `lock:cron-leader-order` + `order:seq:*` + `upload:presign*` + `user:revoked_at:*`（只读）；`upload:presign_pend:{user_id}`（GC29a 并发计数）
- Kafka：发布 `order-events` **11 事件**（Outbox，OB2 列清单 + §3.10 末段 PascalCase 映射）；消费 `sourcing-events`（`sourcing.review.started` / `sourcing.supplier.selected`，组 `order-svc-sourcing`）与 `payment-events`（组按 GC19 附表）；同事件不同组为强制，**不得共用位点**；消费端 `processed_events` + `consumer_dead_letter`（OB7）
- 下游 gRPC **四个**（§二 2.1 / 2.5）：payment-svc（`CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund`）、product-svc（`GetSku` / `GetProductPrice` / 券四方法）、ca-svc 合同路径（`ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）、user-svc（`GetUser`）；各自独立长连接、客户端链经 `grpcx.NewClientUnaryInterceptors`（G14）
- 客户端弹性（4 份连接管理注，逐条照抄核对）：payment `3s, MaxRetries 2`，**仅 `QueryPayment` 标 `WithRetryable`**；客户操作路径（`CreatePayment` / `ConfirmPay`）以 §一 弹性表为权威——链以 `TimeoutInterceptor(5s)` 构造（G1；不得经 ctx 运行期覆盖——G2 min 语义会把更长 deadline 缩回 3s）；**4.7 件连接管理注仍写「`context.WithTimeout` 覆盖」与本表矛盾，属第一章前置门待人工裁决项**；product `3s, 2`，只读标可重试、券核销类不标；ca-svc `5s, 2` + 独立熔断 `grpcx.NewCircuitBreaker("ca-svc", 5, 30*time.Second)`，**四方法均标 `WithRetryable`**；user-svc `3s, 2`，`GetUser` 标可重试
- 状态机：OR1（**10 态单一事实源**、非法迁移 409）+ OR14（乐观锁 `version`）；GC2 / GC23 分页 / OR16（`Idempotency-Key`）/ OR18（`order_no` 序号 Redis 降级 + DB 序号表）/ OR20（人工重放与待处理）
- 定时任务：EV8 卡单扫描（**4 阈值**，周期 60s、leader、与 Saga 补偿重试同一 leader 循环）+ OR13 自动退款 + 补偿 worker（指数退避 1s→30s、10 次、耗尽进「待人工处理」）
- 存储：`order-media` 私有桶（GC29 / GC29a 预签名限流 / GC39 回流复核）；`order_media` 登记行为唯一落库点（O1）
- env：GC43-B = 5 个 `mysql.*` + `redis.addr` + `jwt.secret` + `kafka.brokers` + `s3.endpoint` / `s3.access_key` / `s3.secret_key`；另有 `OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE`（OB3，本服务为 Outbox 服务）与 `SOURCING_QUOTE_WINDOW_HOURS`（与 sourcing **同键注入**，EV8 ② 阈值 96h 的来源）；**`DEFAULT_REGION_ID` 归属 product-svc，本服务不得取用**；`services/order-svc/.env.example` 只作本地模板
- 探针：REST `/health` / `/ready`；readiness checker 组合在 §3.4 H 表本服务行为「待实现 / 待需求定」（Kafka 排除已登记：outbox 先落 MySQL；Redis 待定）——实现前补口径或记第一章前置门
- 范式样板：`services/user-svc`
- SV 审查：**未做**（注：2026-10-16 ca-svc SV 审查已顺手修正 `4.7-order-svc.md` 的 `GetContractStatus` 可重试标记与 `NewCircuitBreaker` 三参签名两处）——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV

你是 CeramicTrade 的实施计划编制者。请为 **order-svc** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.7-order-svc.md`。

### 0. 纪律（违反即返工）

- **开工前置**：① `python3 scripts/review/doclint.py` 退出码 0；② index §二 能反查 `order-svc` 拆分件与五个编号段。不满足 → 先报并停。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 CR1–CR8 / EV1–EV10 / FF1–FF11 / O1 / OR1–OR20 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`proto`·`helm` 冲突 / 无权威源 / readiness checker「待需求定」），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算）。
- **两类性质分开**：口径依据 = 需求文档；接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`——点名具名物**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 index 定位**，再读 `requirements/4.7-order-svc.md`（含末尾的上下游与连接管理注），按需回溯主文件与 §9.3；**禁止全量通读**。
- **编号纪律**：`EV4` 封存不复用、不重编号；方案事件编号带「方案」前缀；每条需求项挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章；不得编造未定义口径。
- **态度**：只陈述事实与判据；不恭维、不堆砌；不过度设计（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作）

逐条清点 **CR1–CR8 / EV1–EV10（EV4 封存）/ FF1–FF11 / O1 / OR1–OR20** 并标注承载组件（覆盖率 100%；如 O1 迁移由 model+迁移组件承载）；只以「组件 → 承载编号」映射体现在组件标题下。

### 2. 公共部分核对（内部动作；结论融入组件步骤）

1. **全局约束**：GC1（探针 / Kafka 排除理由）/ GC6·GC7 / **GC8（敏感操作：取消订单 / 选定供应商 / 进度与质检录入 / 出运登记与提单落库 / 单据预签名——均须角色 + 资源归属，操作者须为 `sales_id` / `inspector_id` 本人，`admin` / `senior_admin` 豁免）** / GC14 TDD / GC20 / GC21 / GC23 分页 / GC25 / **GC26（金额链：`total_amount = Σ(original_price × qty) − coupon_amount`，`original_price` 为锚点落库后不变；JSON 十进制字符串）** / GC27 / **GC28 ①②③④⑤（卡单扫描与补偿 worker 的 leader 协议；CronJob `spec.timeZone`）** / GC29·GC29a·GC39·GC47 / GC37 / GC38 / GC50（透传与豁免两类） / GC53 / GC54 / GC56。
2. **Redis**：GC17 附表 A / B（`order:seq:*`、`lock:cron-leader-order`、`upload:presign*`、`user:revoked_at:*`）；**下单幂等不用 Redis（OR16，判据在 `orders.idempotency_key` UNIQUE）**。
3. **Kafka**：发布 11 事件（Outbox：OB1 / OB2 / §3.10 映射；**禁先发事件后落库**（ST11 ⑦）；payload 逐条照 §2.2 与各需求行，含 `target_user_ids` 双轨 GC18）；消费 `sourcing-events` + `payment-events`（OB7 幂等 + 死信 + 手动 commit；组名按 GC19 附表，**不得复用 notify 组**）；GC44；topic 名经 `KAFKA_TOPIC_*` 注入。
4. **审计与指标**：L18（order-svc 组 action，含 `saga_compensate` / `auto_cancel_stuck` / `ops_replay` 等）/ L19 / L20 + GC46 + GC52（`order_saga_compensation_failure_total{action}`、`payment_reopen_exhausted_total`、`payment_succeeded_after_cancel_total`、`order_stuck_count{status}` Gauge **不带 `_total`**、`upload_*`、`redis_write_failed_total` 已在表）。
5. **gRPC 弹性与连接管理**：§一 弹性表四个下游行 + §二 2.1 / 2.5（被调白名单仅 gateway；`Get*Stats` 供 Dashboard）；**deadline 逐层传播（G2：`min(existing, configured)`）**，下单链多跳 gRPC 须并行或 errgroup + 整体 deadline（方案 §11.4「禁止串行逐行」）；方法名以弹性表表下注为权威。
6. **必测场景**：§一 必测场景清单中本服务命中项——**质量等级切换不落单**、**取消与付款竞态**、退款双路径去重、**合同本地判据自愈**、Outbox worker 多副本、Saga 补偿重试、直传回流校验、日序号并发不重号、券核销并发抢用（补偿链含 `VoidContract`）。
7. **环境变量**：GC43 主表 + GC43-B 唯一源；`OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE` 必须**读取注入值传入 worker**（OB3，禁用 `pkg/outbox` 默认值代替）；`.env.example` 只作本地模板。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4（Phase 3，**最后**开发）；**§9.3 全部端点行逐格**（方法 / 路径 / 角色枚举 / 归属备注 / 请求与响应字段 / 幂等键 / 前置状态 / 错误码 / 分页；成功码按 ⑦、状态推进类返回快照、幂等按 ⑧）；§八 ST1 / ST2 / ST8 / ST9 / ST10 / ST11 ③；GC45。
9. **迁移与模型**：GC24 + DP3 **batch 2** / DP3a / DP3b；序号自 **000001** 起；**O1 为本服务列清单权威源**（`orders` / `order_items` / `fulfillment_progress` / `qc_reports` / `shipping` / `saga_compensations` / `order_seq` / `order_payments` / `order_media` / outbox / outbox_dead_letter / processed_events / consumer_dead_letter）；MySQL 8.4 + `utf8mb4` / `utf8mb4_0900_ai_ci`、**时间列 `DATETIME(3)`（GC56）**；`db:` tag 与迁移逐字段一致（`dbtest.VerifyColumns`）；迁移后 `make helm-sync-migrations` + 上调 `expectedVersions.order-svc`。
10. **基础设施与本地栈**：§3.12 INF1–INF10（INF2 healthcheck 走 `/health`；禁 sleep 兜底）+ §七 DP8；DP1a ③（8083 仅 gateway）、⑪ RustFS、⑬ 探针；GC40 镜像基线。
11. **前端契约对照**：§六 FE1–FE14 中本服务承担项 + `requirements-frontend.md` 的 CL（订单列表 / 详情 / 收银台 / 签章页 CL37–CL40 / 进度与质检 CL45 / CL46）与 AD 行对账 §9.3 出参；`pay_token` 原样回传、金额十进制字符串（FW23）。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（**不得逆序**——order-svc 排最后、编排复杂度最高；REST + gRPC 同端口保留 handler 段）：① 迁移 / DDL（O1 全部表，自 000001 起、DP3 batch 2）→ ② store + model → ③ 出站 gRPC client ×4（payment / product / ca-svc 合同 / user，含各自弹性与 deadline 传播）+ 被调 gRPC server 装配与 `proto/order/v1` 契约核对（实测唯一被调 RPC `GetOrderStats`）→ ④ service（下单 CR1–CR6 → 状态机 OR1–OR20 → 履约 FF1–FF11 → 卡单与补偿 EV1–EV10 + Saga 编排）→ ⑤ Outbox 发布端（11 事件，与业务写同事务）+ Kafka 消费端（sourcing + payment）+ 定时任务与 worker（EV8 卡单扫描 + Saga 补偿重试 + OR18 序号分配，与 leader 选举）→ ⑥ handler + 路由 + 中间件（§9.3 全端点）→ ⑦ 审计与指标接入 → ⑧ **integration（独立组件）**（testcontainers 真实 MySQL + 官方 Kafka 镜像 `-tags=integration`、bufconn；取消与付款竞态 / 合同本地判据自愈 / Saga 补偿重试 / 日序号并发不重号 / 券核销并发抢用必测）→ ⑨ cmd（`main.go` 装配 + 4 条独立长连接 + `cmd/config.go`）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：承载需求 / 职责与签名（含公共约束落点：Redis key、topic、端点行、弹性、env、指标、审计 action；窄接口写清 consumes·produces）/ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；上界禁可粘贴实现、下界禁一句话）/ 单元测试（先写：service mock store + mock 下游 client、handler mock svc、契约 `buf lint`；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试说明期望失败形态——**testcontainers 集成用例（禁 bitnami）/ bufconn 归组件 ⑧**）/ 验证检查点（命令 + 断言）。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit`；**不测**第三方库自身 / DDL / 纯 CRUD 包装；**必测**业务规则与状态迁移、Saga 编排与补偿、幂等与并发竞态（乐观锁 / UNIQUE / leader 锁）、失败与超时路径（尤其「超时改走幂等查询」分支）、权限归属、审计与指标落点、GC32 场景。**命令口径**：`make proto` / `proto-breaking` / `lint` / `test` / `build` / `migrate-up` / `helm-sync-migrations`。

### 4. 规范与输出格式

遵循 Go 通用规范与仓库样板（错误映射 `pkg/apperr`、无全局状态、deadline 传播、不引入 DI 框架）；**写新组件前先读 `services/user-svc` 对应层**与 `pkg/outbox`（OB2 / OB3 / OB5 / OB7），风格对齐。

```
# order-svc 实施计划
> 基准需求：docs/superpowers/requirements/4.7-order-svc.md（CR1–CR8 / EV1–EV10（EV4 封存）/ FF1–FF11 / O1 / OR1–OR20）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·proto·helm 冲突 / 无权威源 / readiness checker「待需求定」）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈 / 上下游 / 关键取舍；附状态机、下游弹性与 env / 指标落点小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：迁移 → store+model → client+grpc → service → Outbox+Kafka+定时worker → handler → 审计指标 → integration（独立组件）→ cmd；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/4.7-order-svc.md` **一个文件**。

### 5. 自检（交付前）

- [ ] 五个编号段每条都挂在组件下，无遗漏、无凭空新增（`EV4` 未被复用或重编号）
- [ ] **第一章前置门**已清空：阻塞性需求问题（含 readiness checker「待需求定」）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤；outbox 参数注入路径已写明
- [ ] §9.3 每个端点行逐格对齐（角色枚举 + 归属、成功码 ⑦、幂等 ⑧、响应字段指针可解析、6 个状态推进端点返回快照）
- [ ] 四条下游连接的弹性配置（超时 / 重试标记 / 熔断）与 §一 弹性表逐条一致
- [ ] 组件按**组装顺序**排列（迁移 → store+model → client+grpc → service → Outbox+Kafka+定时worker → handler → 审计指标 → integration → cmd），无逆序；**集成测试独立成组件**；迁移自 000001 起、batch 2 依赖已写明、已列同步与 expectedVersions 上调
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现
- [ ] `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` 具名物逐个实测对齐
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言）
- [ ] 单元测试（组件内）不含第三方库自身 / DDL / 纯 CRUD 包装；集成测试组件必含取消与付款竞态 / 合同本地判据自愈 / 券核销并发抢用
- [ ] 无过度设计：未越 ST10 边界（无 inquiry、无价格调整表、无独立 sort 枚举等）
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章；readiness checker「待需求定」已按前置门处理

---

## 段 6 · notify-svc（需求 §4.8 · N1–N44）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`notify-svc`（在线询盘 WS + inbox 站内消息 + 业务邮件 + 角色解析）
- 基准需求：`docs/superpowers/requirements/4.8-notify-svc.md`，编号段 **N1–N44（44 条）**
- 输出文件：`docs/superpowers/plans/4.8-notify-svc.md`
- 代码落点：`services/notify-svc/internal/` + `migrations/`（**存 MongoDB 索引初始化脚本而非 SQL**，ST1；与 `scripts/init-mongo.js` 协同）+ `cmd/`；当前 `internal/` 仅空骨架，**从零实现**
- 服务形态：REST + WebSocket `:8089`（**`/ws/chat` 经 Ingress 直连本服务、不经 gateway**，DP1b；TLS 在 Ingress 终止）；`/metrics` 走业务端口 8089；端点 **§9.5**
- gRPC：**无 gRPC server、无 proto 包**（§3.9 P4 / §2.5）——被调方标识白名单一行标「—」；唯一出站 gRPC 为 → user-svc（`GetUser` / `ListUserIDsByRole` / `ListUsersByIDs`），被调方白名单含 notify-svc
- 存储：**MongoDB `notify_db`**（无 MySQL；GC20 6 库不含 notify）；集合 `messages` / `conversations` / `notifications`（N26 / N32 / N42，**时间字段同为毫秒精度**，GC56 ②）
- Redis：附表 B 前缀 **Pub/Sub** 频道 + `notify:role_members:{role}:{region_id}`（String / JSON / TTL 5min，`target_roles` 解析结果缓存 N21）+ `user:revoked_at:*`（只读）
- Kafka：**纯消费方**，消费全部 **18 条通知事件**（§2.2 尾段；矩阵 19 条中 #1 在线询盘为 WS 直传不经 Kafka；#31 / #32 来自 `user-events`）；**自身不发布任何事件**；消费组：`notify-svc-order` / `notify-svc-sourcing-review` / `notify-svc-sourcing-bid` 三组**已固定拆分为强制**（同事件不同组强制，**不得复用他组名或共用位点**）；user-events 与 product-events（#25 / #26）消费组按 GC19 附表（`notify-svc-user` / `notify-svc-coupon`）
- OB7 的 **MongoDB 差异实现（N37，本服务是全项目唯一差异实现）**：集合替代表；`processed_events` 以 TTL 索引实现 7 天保留；`consumer_dead_letter` 不清理
- WS：鉴权复用 `pkg/middleware` M4 **同一校验口径**（N2，`JWTAuthWithRevocation` + GC37 吊销检查 + `auth_revocation_check_unavailable_total`）；`WS_MAX_CONNECTIONS` 单实例上限（N10）；会话建连的绑定销售校验仅对 `role=customer` 执行（N5）
- env：GC43-B = 5 个 `mysql.*` + `redis.addr` + `jwt.secret` + `kafka.brokers` + `mongodb.uri`；服务侧 `SMTP_HOST` / `SMTP_PORT` / `SMTP_FROM` + `SMTP_USERNAME` / `SMTP_PASSWORD`（业务邮件，GC43）+ `WS_MAX_CONNECTIONS`（N10 单实例连接上限）；**`ES_WRITER_API_KEY` 属 Filebeat（只写）、`ES_API_KEY` 属 gateway（只读），本服务不注入**；`services/notify-svc/.env.example` 只作本地模板。**已知待确认**：GC43-B 该行仍列 5 个 `mysql.*` 键，而本服务持 MongoDB 不持 MySQL（GC20 六库不含 notify）——实现时若与 GC20 冲突，**记第一章前置门**（不得自行删改该行）
- 游标分页：inbox 与会话历史用游标（`created_at`+`_id` / `seq`，**禁用 skip**，N34 / FE3；`limit` 默认 20、上限 100、超限 400）
- 探针：REST `/health` / `/ready`；readiness checker 组合在 §3.4 H 表本服务行为「待实现 / 待需求定」（**MongoDB 是否纳入待定；Redis / Kafka 排除待需求定**）——实现前补口径或记第一章前置门
- 范式样板：REST 分层看 `services/user-svc`；WS 升级与自建 HTTP 装配无先例，照 §八 目录的 `internal/{…}` 划分 + `pkg/middleware` M4 / M6
- SV 审查：**未做**——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV

你是 CeramicTrade 的实施计划编制者。请为 **notify-svc** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/4.8-notify-svc.md`。

### 0. 纪律（违反即返工）

- **开工前置**：① `python3 scripts/review/doclint.py` 退出码 0；② index §二 能反查 `notify-svc` 拆分件与 `N1–N44`。不满足 → 先报并停。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 N1–N44 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`helm`·`scripts/init-mongo.js` 冲突 / 无权威源 / readiness checker「待需求定」），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算）。
- **两类性质分开**：口径依据 = 需求文档；接口事实 = 已落地的 `pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml` / `scripts/init-mongo.js`——点名具名物**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 index 定位**，再读 `requirements/4.8-notify-svc.md`（含通知编号与通道矩阵 N12 / N13 / N14 / N15 / N23 / N43），按需回溯主文件 §2.2 与 §9.5；**禁止全量通读**。
- **编号纪律**：缺号封存不复用；方案事件编号带「方案」前缀；每条需求项挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章；不得编造未定义口径。
- **MongoDB 专项**：`migrations/` 存索引初始化脚本而非 SQL（ST1）；OB7 的集合差异实现**只在 `internal/` 内实现、不得复制 MySQL 版**；`event_id` 幂等键为 `{event_id, target_user_id}`（N32）。
- **态度**：只陈述事实与判据；不恭维、不堆砌；不过度设计（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作）

逐条清点 **N1–N44** 并标注承载组件（覆盖率 100%；由其他服务发布事件、本服务只消费的写明原因）；只以「组件 → 承载编号」映射体现在组件标题下。

### 2. 公共部分核对（内部动作；结论融入组件步骤）

1. **全局约束**：GC1 / GC6·GC7（**MongoDB 侧参数化查询，不得拼接**）/ GC14 TDD / GC18 / GC20（不持 MySQL）/ GC23（**游标分页例外**，禁 `skip`）/ GC25 / GC27 / GC32 / GC37（WS 握手同一 M4 校验 + 降级放行 + 指标）/ **GC38（WS 推送帧与历史消息输出视同出库，复用同一过滤器）** / GC41（ES 只写 Filebeat 账号与本服务无关，审计索引由 Filebeat 路由）/ GC46（SSR 页面访问不是审计事件——**本服务无 SSR，该分支不适用**；禁入日志字段与 `MaskEmail` 照落）/ GC50（Kafka consumer 为**豁免**链路，不做 `RequireRole`）/ GC53（WS 优雅停机：向全部连接发关闭帧 `1001`）/ GC54 / GC56 ②（BSON Date 毫秒精度）。
2. **Redis**：GC17 附表 A / B——Pub/Sub 频道 + `notify:role_members:*`（`target_roles` 解析结果缓存）+ `user:revoked_at:*` 只读；两套 180 天 TTL 族不得合并（N17）。
3. **Kafka**：纯消费 18 事件、三组固定拆分（GC19 附表 + §2.2 L136 强制分组）；GC18（`target_user_ids` 由发布方解析、`target_roles` 仅 #22 由本服务经 user-svc 解析 N21）；OB7 Mongo 差异实现（幂等 + 死信 + 手动 commit）；GC44；topic 名经 `KAFKA_TOPIC_*` 注入。
4. **审计与指标**：L18 / L19 / L20 + GC46 + GC52（`notify_email_attachment_failed_total{reason}`、`notify_target_roles_resolve_failed_total`、`auth_revocation_check_unavailable_total` 已在表；`kafka_dlq_total{consumer_group,topic}` 的语义为「写 consumer_dead_letter 成功」计数）。
5. **gRPC 弹性**：唯一下游 user-svc（3s / 只读可重试 2 次 + 独立熔断实例，弹性表 user-svc → notify 行）；出站链经 `grpcx.NewClientUnaryInterceptors`；**本服务无 gRPC server，不装配服务端拦截器**。
6. **必测场景**：§一 必测场景清单中本服务相关项——**N5 角色限定回归**（销售与供应商建连不被拒）、会话已读位点单调、会话并发创建冲突转读、**活连接 seq 跳号自愈**。
7. **环境变量**：GC43 主表 + GC43-B 唯一源；`MONGO_URI` 为必填启动键；SMTP 凭证按 GC43 取用；`.env.example` 只作本地模板；**GC43-B 的 `mysql.*` 行与 GC20 的已知张力按纪律记第一章前置门**。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4（Phase 4）；**§9.5 全部端点行（11 行）逐格**（游标分页口径、成功码 ⑦、幂等 ⑧——其中**死信两行为游标口径、不适用 GC23**：MongoDB 深分页 `skip` 为 O(n) 扫描，按 N34 同款 `limit` 默认 20 / 上限 100 / 超限 400 + `cursor` 不透明串 + 响应 `next_cursor`）；§八 ST1（`migrations/` 存索引脚本）/ ST2 / ST8 / ST9 / ST10 / ST11；GC45。
9. **迁移与模型**：本服务无 MySQL 迁移——**`migrations/` 内为 MongoDB 索引初始化脚本**（与 `scripts/init-mongo.js` 同源口径：应用用户与库初始化分文件）；集合字段与索引逐项对齐 N26 / N32 / N42；GC56 ② 时间字段毫秒精度。
10. **基础设施与本地栈**：§3.12 INF1–INF10（INF4 提及 `init-mongo.js` 单一事实源 / INF5 MongoDB 应用账号 / INF2 healthcheck 走 `/health`）+ §七 DP8；DP1a ②（8089 放行 gateway + Ingress Controller）、⑦ Redis、⑧ Kafka、⑨ MongoDB、⑬ 探针；DP1b（`/ws/chat` Ingress 路由、访问日志脱敏 N2）；GC40 镜像基线。
11. **前端契约对照**：§六 FE1–FE14 中本服务承担项 + `requirements-frontend.md` 的 CL（inbox、会话、未读数）与 SP（供应商门户会话）行对账 §9.5 出参；WS 帧格式与前端推送帧约定一致（GC38 视同出库）。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（不得逆序）——本服务**无 proto / 无 gRPC server**，入站为 REST + WS（无常规 handler 意义上的 gRPC 入站）：① model（Mongo 集合 + `migrations/` 索引初始化脚本，**非 SQL**，ST1）→ ② store（集合访问 + OB7 Mongo 差异实现）→ ③ 出站 gRPC client（user-svc 三方法；无 grpc server、不装配服务端拦截器）→ ④ service（通道投递 N13 / N14 / N15 / N23、目标解析 N18 / N21、幂等 N32、附件下载 N19 / N20 + 离线补投与跳号自愈 N24〔重连带 `last_seq` / 活连接跳号主动补拉，共用同一「按 `conversation_id` + `seq >` 取增量」实现、单次上限 200 条、不设定时扫描器与 leader 锁〕）→ ⑤ Kafka 消费端（五组注册 + handler，GC19 附表）→ ⑥ handler（REST：inbox 列表 / 未读数 / 置已读、会话列表 / 历史 / 未读数 / 位点上报、**`SA` 死信两行** + WS 握手与升级 `/ws/chat?token=`、M4 同一校验、连接上限 N10、角色限定 N5）→ ⑦ 审计与指标接入 → ⑧ **integration（独立组件）**（WS 连接 httptest / bufconn + Mongo testcontainers【官方镜像】+ Kafka；N5 角色限定回归 / 活连接 seq 跳号自愈 / 会话并发创建冲突转读必测）→ ⑨ cmd（`main.go` 装配 Mongo + Kafka consumer + Redis + WS 监听，**无 proto**）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：承载需求 / 职责与签名（含公共约束落点，窄接口写清 consumes·produces）/ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；上界禁可粘贴实现、下界禁一句话）/ 单元测试（先写：service mock store、handler mock svc、契约 `buf lint` 不适用说明【无 proto】；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试说明期望失败形态——**WS 连接集成（httptest / bufconn）与 Mongo / Kafka 集成（testcontainers）归组件 ⑧**）/ 验证检查点（命令 + 断言）。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit`；**不测**第三方库自身 / 索引脚本 / 纯 CRUD 包装；**必测**通道路由与幂等、死信与重试、目标解析失败降级、WS 连接与角色校验、游标分页、审计与指标落点。**命令口径**：`make lint` / `test` / `build` / `migrate-up`（Mongo 索引初始化经 `migrations/` 脚本入口，**不得写成 `migrate-up` 会自动跑 Mongo**——以仓库实测为准，不确定则记第五章）。

### 4. 规范与输出格式

遵循 Go 通用规范与仓库样板（错误映射 `pkg/apperr`、无全局状态、不引入 DI 框架）；**写新组件前先读 `services/user-svc` 对应层**与 `pkg/outbox` 的 OB7 实现思路，风格对齐。

```
# notify-svc 实施计划
> 基准需求：docs/superpowers/requirements/4.8-notify-svc.md（N1–N44）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·helm·scripts 冲突 / 无权威源 / readiness checker「待需求定」/ GC43-B `mysql.*` 与 GC20 已知张力）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈〔MongoDB + WS + Kafka 纯消费、无 gRPC server〕/ 上下游 / 通道矩阵与关键取舍；附事件—通道矩阵与 env 小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：model+Mongo索引 → store → 出站 client → service → Kafka消费 → handler〔REST+WS〕 → 审计指标 → integration（独立组件）→ cmd；无 proto/grpc server；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/4.8-notify-svc.md` **一个文件**。

### 5. 自检（交付前）

- [ ] `N1–N44` 每条都挂在组件下，无遗漏、无凭空新增（纯消费事件条目标注承载原因）
- [ ] **第一章前置门**已清空：阻塞性需求问题（含 readiness checker「待需求定」、GC43-B `mysql.*` 与 GC20 的已知张力）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对，结论落到组件步骤；消费组拆分（GC19 附表：三组强制 + `notify-svc-user` / `notify-svc-coupon`）与 OB7 Mongo 差异实现路径已写明
- [ ] §9.5 每个端点行逐格对齐（游标分页口径与成功码 / 幂等）
- [ ] `migrations/` 明确为 MongoDB 索引脚本（未写成 SQL 迁移）
- [ ] 组件按**组装顺序**排列（model+Mongo索引 → store → 出站 client → service → Kafka消费 → handler〔REST+WS〕 → 审计指标 → integration → cmd），无逆序；**集成测试独立成组件**；无 proto / gRPC server
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无整段可粘贴实现
- [ ] `pkg/` / `helm/` / `configs/` / `scripts/` 具名物逐个实测对齐
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言），Mongo 索引初始化命令以实测为准
- [ ] 单元测试（组件内）不含第三方库自身 / 索引脚本 / 纯 CRUD 包装；集成测试组件必含 N5 角色限定回归 / 活连接 seq 跳号自愈
- [ ] 无过度设计：未越 ST10 边界，未引入 gRPC server / MySQL
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章；readiness checker「待需求定」已按前置门处理

---

## 段 7 · gateway（需求 §五 · GW1–GW17）

**已填好的固定事实（编制时直接采用，不需再确认）**

- 目标：`gateway`（REST 反向代理 + SSR 渲染 + 限流 + Dashboard 聚合 + 审计查询代理）
- 基准需求：`requirements.md` **§五（无拆分件）**，编号段 **GW1–GW17（17 条）**
- 输出文件：`docs/superpowers/plans/5-gateway.md`
- 代码落点：`services/gateway/cmd/` + `internal/` 按 `{auth,proxy,ratelimit,dashboard,auditlog,webrender}` 划分子目录（§八）；`web/vendor` 四件套（htmx / alpine / Tailwind 3.4.16 CSS / jspdf）**当前为空（仅占位）、实现时落地**，由 gateway `embed` 自托管（FE6 / FW1）；**无 `migrations/`**（无数据库，ST1）；当前 `internal/` 仅空骨架（子目录待建），**从零实现**
- 服务形态：`:8080` 对外；**探针与 admin 走独立 `ADMIN_PORT` 9080**（`/health` / `/ready` 仅注册于此、不随 ClusterIP Service 暴露，GW17 / GC43 `ADMIN_PORT`）；`/metrics` 走业务端口 8080（GC52 抓取目标之一）；端点 **§9.6**
- 存储：**无数据库**（GC20 6 库不含 gateway）；Redis：附表 B 前缀 `ratelimit:*`（**预留键，MVP 不写**——GW3 / R560-2 实现形态为进程内令牌桶 `golang.org/x/time/rate`，多副本下实际限额 = 配置值 × 副本数，属已登记取舍）+ `user:revoked_at:*`（只读，GC55 吊销检查）；ES：**只读**账号 `ES_URL` + `ES_API_KEY`（GW5 审计查询代理；不得引入 Kibana、不挂 Grafana ES 数据源 GC52）
- gRPC：**无 gRPC server、无 proto 包**（§3.9 P4 / §2.5）；唯一用途为 Dashboard 聚合调用 5 个下游统计接口（GW6：order `GetOrderStats` / user `GetUserStats` / product `GetProductStats` / payment `GetPaymentStats` / sourcing `GetSourcingStats`，**errgroup 并行**），**5 个调用一律经 metadata 透传终端用户 JWT（`authorization: Bearer <access token>`，GC50 透传口径——不是 gateway 自身身份）**，单服务失败按 GW8 独立降级为卡片「—」；被调方标识由各下游白名单登记（gateway 出现在 payment / user / product / order / sourcing 的白名单中）
- REST 反代：5 个业务服务（`user / product / order / sourcing / notify`）+ `/api/v1/admin/ops/{service}/dead-letters` 按 `{service}` 段消歧转发（§九 通用约定 ⑥）；**上游失败口径**：连不通 → **502 + 标准 envelope**（`ErrUpstreamUnavailable=50200`）、超时 → **504**（`ErrStatusGatewayTimeout`），两者不得混用（GW2 / E3 / E4 / E5）
- 客户端真实 IP：**覆盖**（非追加）`X-Forwarded-For`，丢弃客户端自带值（GW2）；限流键取该头首段，回退 `RemoteAddr`（M1 例外 R580-5）
- SSR 凭据通道（GC55）：`SSR_COOKIE_KEY`（≥32B base64，Secret 注入、多副本共享）签名加密 cookie（含 access token + `exp`）；`HttpOnly` + `Secure` + `SameSite=Lax`；SSR 取数时以 `Authorization` 透传终端用户 JWT（GC50 透传口径），**不得用 gateway 自身身份**；登出 / 改密响应附带清除 cookie
- 安全基线：**剥离并覆盖**客户端自带 `X-User-*` 头（GW1，注入头仅供日志与链路标注、不参与鉴权）；CORS / CSP 完整指令集以 GW15 为权威（对全部 HTML 响应下发）
- 限流：GW3 **实现形态 = 进程内令牌桶**（`golang.org/x/time/rate`，`RATELIMIT_IP_RPS` 默认 10 req/s 由 gateway `cmd/config.go` 读取后经 `WithIPLimit(rps, burst)` 注入、`RATELIMIT_ROLE_RPS_<ROLE>` 经 `WithRoleLimitRPS`；两个 env 不直接进 `pkg/middleware`）；GW3b 推荐默认速率 6 角色：customer 5 / supplier 10 / sales 15 / inspector 10 / admin 20 / senior_admin 20（**无 `order_tracker` 档位、不注入该 env**）；限流触发一律 **429 + E5 envelope + `Retry-After: 1`** + E10 ⑥ 唯一通用文案（两维度共用，不得分文案），审计按 GW16 ②；装配与关停四项细则（清理 goroutine 首个请求惰性启动、ctx 须为服务根 context、探针豁免按 GW17 独立 Gin Group）见 GW3
- 审计查询（GW5）：`GET /api/v1/admin/audit-logs` 经 ES **只读**账号代理（参数白名单，响应字段见 AD67），`resource` 查询参数为精确匹配（L20 ③）；SSR 页面访问**不是审计事件**（GC46，不得带 `action` 进 365 天索引）
- §9.6 端点共 6 行：探针三合一 `/health` `/ready` `/metrics`（豁免限流、仅内网可达，GW4 / GW17）/ `/static/vendor/*`（embed，不挂鉴权与限流，FE6）/ `/api/v1/dashboard`（SSR + 聚合，限内部员工角色）/ `/api/v1/admin/audit-logs`（SA）/ **`GET /api/v1/cashier/{payment_no}`（收银台页，gateway SSR，**渲染前经 order-svc `GET /api/v1/payments/{payment_no}` 取数 OR19——不直连 payment-svc**）** / `/api/v1/**` 反向代理
- env：GC43-B = `redis.addr` + `jwt.secret` + 服务专属必填 `SSR_COOKIE_KEY`；另有 `CORS_ORIGINS`（非 dev 必须显式，R540-1 硬门）/ `RATELIMIT_*` / `USER_SVC_ADDR` 等 5 个 REST 目标地址 / `ADMIN_PORT`；`services/gateway/.env.example` 只作本地模板
- 探针：`ADMIN_PORT` 上的 `/health` / `/ready`（liveness 不得指向 `/ready`）；DP1a ⑬ kubelet 探针放行至 adminPort；readiness 口径：自有依赖（Redis 限流计数器、ES 只读查询）均为**可降级项**，按「可降级依赖不进 readiness」定（§3.4 H 表 gateway 行标注「待实现」，装配时依该口径）
- 基础设施：DP1b Ingress 仅 3 条（`/` → gateway:8080、`/ws/chat` → notify-svc:8089、`s3.<domain>/` → rustfs:9000）；gateway 不配 TLS；Prometheus / Grafana / Jaeger / ES / RustFS 控制台不进 Ingress
- 范式样板：REST 分层看 `services/user-svc`；gateway 无同型先例，**`internal/webrender/` 必须与 `proxy` / `auth` 隔离**（ST3，为将来拆 `web-svc` 留触发条件）
- SV 审查：**未做**——第一章前置门记「前置缺失：SV 审查未做」交人工裁决是否先行 SV

你是 CeramicTrade 的实施计划编制者。请为 **gateway** 编写一份**可照着写代码**的详细实施计划，输出到 `docs/superpowers/plans/5-gateway.md`。

### 0. 纪律（违反即返工）

- **开工前置**：① `python3 scripts/review/doclint.py` 退出码 0；② index §二 / §一 能反查 gateway 的编号段 `GW1–GW17` 在 `requirements.md` §五（**gateway 无拆分件**，不适用「拆分件 + 编号段」双条件）。不满足 → 先报并停。
- **需求阻塞项前置门（先审 → 人工确认并回写 → 再编组件；即计划第一章）**：动手编写第二、三章前，先逐条审 GW1–GW17 与命中的全局约束有无**阻塞性问题**（口径缺失 / 矛盾 / 与已落地 `pkg`·`helm`·`configs` 冲突 / 无权威源 / 暴露边界与探针口径不清），逐项给「编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态」，根因在公共代码者列为**前置公共件**（先于本服务编码）。**本门未经人工确认并回写需求，不得进入第二章讲解与第三章组件**；可带【待定默认值】推进的非阻塞项归第五章。
- **层级**：`ganfanon.md` 定总体约定，需求文档是细化拆分，不得违背（粒度不同不算）。
- **两类性质分开**：口径依据 = 需求文档（`requirements.md` §五 + §六 FE1–FE14）；接口事实 = 已落地的 `pkg/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`——点名具名物**逐个实测存在且同名同义**，不得照记忆写签名；对不上：**阻塞性**（缺原语 / 矛盾 / 无权威源，不先定就无法正确编码）→ 写进**第一章前置门**交人工确认并回写后才可继续编码；**非阻塞**（可带【待定默认值】推进）→ 写进第五章（根因在公共代码 → 交人裁决补 `pkg/` / `helm/`，先于本服务开发）。代码只证"具名物存在"，不证口径。
- **先读 index 定位**，再读 `requirements.md` §五 与 §9.6，按需回溯 §一 / §二 / §三；**禁止全量通读**。
- **编号纪律**：GW 段缺号封存不复用；方案事件编号带「方案」前缀；每条需求项挂到承载组件下。
- **不直接改需求文档**：错误 / 缺口 → 阻塞性写第一章前置门（人工确认并回写后才继续）、非阻塞写第五章；不得编造未定义口径。
- **gateway 专项**：不得建 `migrations/`、不得建 gRPC server、不得引入数据库；`internal/webrender/` 与 `proxy` / `auth` 不得交叉引用（ST3）；限流 / 429 文案两维度不得各写一份（E10 ⑥）。
- **态度**：只陈述事实与判据；不恭维、不堆砌；不过度设计（ST10 硬边界）；证据不足写「需人工确认」。

### 1. 需求清点（内部动作）

逐条清点 **GW1–GW17** 并标注承载组件（覆盖率 100%；由各业务服务承载的写明原因）；只以「组件 → 承载编号」映射体现在组件标题下。

### 2. 公共部分核对（内部动作；结论融入组件步骤）

1. **全局约束**：GC1（adminPort 探针、liveness ≠ `/ready`）/ GC6·GC7 / GC8 / GC14 TDD / **GC21（三端共用同一 `/api/v1/`，服务层零适配；Web 返 HTML、Flutter 返 JSON，按 `Accept` / `HX-Request` 分流 GW12）** / GC25 / GC32 / GC37（SSR cookie 内 token 走与 M4 相同的验签 + `user:revoked_at` 吊销检查）/ **GC38（SSR 一律 `html/template` 自动转义）** / GC45 / P8（swaggo → OpenAPI 3.0 + Swagger UI 挂 `/api/docs`；**不注册条件按 helm `environment` 非 prod 判定——GC45 原文写的 `ENV` 已作废，R540-3：代码 0 处读取，环境标识由 helm `environment` 模板硬门与 `GIN_MODE` 承载，不得实现 `ENV` 读取**）/ GC46（SSR 页面访问不是审计事件）/ GC49（CORS + CSP 以 GW15 为权威）/ GC50（头剥离与身份透传） / GC52（Grafana 只接 Prometheus；日志与审计检索走本服务 ES 代理）/ GC53 / GC54 / GC55。
2. **Redis**：`ratelimit:{type}:{id}`（**预留键，MVP 不写**——R560-2：进程内令牌桶实现；GC17 附表 A 已登记）+ `user:revoked_at:*` 只读；不得越权。
3. **Kafka**：**不适用**——本服务不接 Kafka（GC19 / DP1a ⑧），无 topic / 消费组 / Outbox。
4. **审计与指标**：L18（gateway 组 action）/ L19 / L20 + GC46（分流判据与索引 TTL 由 Filebeat 侧承载，本服务只产出审计行）+ GC52（`http_request_duration_seconds` 等通用指标复用 `pkg/`）。
5. **gRPC 弹性**：**无 gRPC server**；出站调用仅 5 个下游 `Get*Stats`（errgroup 并行、错误不阻断整体降级为部分结果），配置经 `grpcx.NewClientUnaryInterceptors`；收银台取数走 order-svc REST（OR19 / §9.6），**不经 gRPC**；各下游白名单含 gateway（§2.5）。
6. **必测场景**：§一 必测场景清单**无 gateway 行**，按 GW2 / GW3 / GW6 / GW8 / GC55 自定本服务必测项——① **限流双维度各自独立**：IP 与角色分别触顶、各自 429（E10 ⑥ **唯一通用文案**「too many requests, please try again later」，两维度共用**不得分文案**；「冷却 vs 每日上限」两种文案属 CL59 的 OTP 端点、与本服务无关），响应须带 `Retry-After: 1` 且不携 IP / 角色等内部标识，探针与静态资源豁免（GW17）；② **审计查询分页与角色限定**（`SA` 独占，GC54）；③ **Dashboard 单服务失败降级**（GW8 卡片显示「—」，整页不垮）；④ **SSR cookie 吊销联动**（用户 `RevokeAll` 后以 cookie 取数须被拒）。
7. **环境变量**：GC43 主表 + GC43-B 唯一源；`SSR_COOKIE_KEY` 必填自校验；`CORS_ORIGINS` 非 dev 必须显式（helm 有 fail-fast 硬门）；`ADMIN_PORT` 独立监听端口；`.env.example` 只作本地模板。
8. **共享包、端点与服务骨架**：§二 2.3 / 2.4（Phase 4，通信层最后）；**§9.6 全部端点行逐格**（角色枚举、成功码 ⑦、幂等 ⑧、`{service}` 段消歧）；§八 ST1 / **ST3（webrender 隔离）** / ST8 / ST9 / ST10 / ST11；**GC41 / GC42 / DP1b 暴露边界**（Ingress 仅 3 条、不配 TLS、控制台与观测栈不进 Ingress）。
9. **迁移与模型**：**不适用**——无数据库、无 `migrations/`（ST1）；`web/vendor` 预编译 CSS 与 jspdf 以 `embed` 引入，属静态产物（FE6 / §八），不引入构建链。
10. **基础设施与本地栈**：§3.12 INF1–INF10（INF2 healthcheck 走 `/health`、禁 sleep 兜底）+ §七 DP8；DP1a ①（8080 放行 Ingress Controller + Prometheus）、⑤（`/metrics` 放行 Prometheus）、⑩（ES 9200 仅 Filebeat 与 gateway）、⑬ 探针放行至 adminPort；GC40 镜像基线（TLS 证书、时区）。
11. **前端契约对照（唯一涉及前端的核对）**：本服务是 SSR 的**承载方**——§六 FE1–FE14 中由 gateway 承担项（FW1–FW14 的 SSR / HTMX / CSP / cookie 口径）与 `web/{client,admin,supplier}` 三端的取数、局部刷新、错误 envelope 消费路径，对账 §9.6 出参与 GW12 分流规则；前端页面与交互本身不在本计划范围，但 **SSR 模板的数据契约必须逐端点对齐**。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

组件按**组装顺序**排列（不得逆序）——gateway **无 db / 无 store+model / 无 gRPC server**，按服务形态取舍后以「出站 client → 各 `internal/` 子包 → integration → cmd」推进：① 出站 gRPC client（仅 5 下游 `Get*Stats`，errgroup、透传终端用户 JWT；收银台取数走 order-svc REST，OR19）→ ② 认证与身份透传 `internal/auth`（JWT 验签 + `user:revoked_at` 吊销检查 + `X-User-*` 剥离覆盖）→ ③ 限流 `internal/ratelimit`（IP + 角色双维度、统一 429 文案与 `Retry-After`）→ ④ 反代路由 `internal/proxy`（上游失败 502 / 超时 504、XFF 覆盖、`{service}` 段消歧）→ ⑤ Dashboard 聚合 `internal/dashboard`（5 下游 errgroup 并行 + 部分失败降级）→ ⑥ 审计查询代理 `internal/auditlog`（ES 只读 + `resource` 精确匹配）→ ⑦ SSR 渲染 `internal/webrender`（`html/template` 自动转义 + SSR cookie 签发与校验 + HTMX，**与 proxy / auth 隔离 ST3**）→ ⑧ 静态与 embed（`web/vendor` CSS / jspdf）→ ⑨ 探针与优雅停机（adminPort `/health` `/ready`、liveness ≠ `/ready`、排空预算）+ 审计与指标接入 → ⑩ **integration（独立组件）**（httptest + 假 ES / 假 Redis；限流双维度、Dashboard 单服务降级、SSR cookie 吊销联动、审计查询角色限定必测）→ ⑪ cmd（`main.go` 装配 + `cmd/config.go`：env 绑定 + `ADMIN_PORT` 监听 + 非 dev `CORS_ORIGINS` fail-fast）。

**每个组件五小段**（Why·What 只写第二章一次，组件内不重复）：承载需求 / 职责与签名（文件路径 / 导出签名 / 关键结构体字段 / 模板数据契约；公共约束落点：Redis key、端点行、env、指标、审计 action、响应头；窄接口写清 consumes·produces）/ 伪代码骨架（按「先写失败测试→跑失败→最小实现→跑通过」TDD 动作序、一步一动作带可判定结果；**禁止粘贴可直接编译的模板全文与实现代码**、禁止一句话空壳）/ 单元测试（先写：handler mock 上游、httptest + 假 ES / 假 Redis、SSR 渲染快照断言、契约层 `buf lint` 不适用说明；表驱动 + `go test -race -cover`；bubble 内用 `testutil.BubbleSafeLogger(t)`；先写测试说明期望失败形态——**跨进程集成用例归组件 ⑩**）/ 验证检查点（命令 + 断言）。

**提交与测试纪律**：全部组件实现完且测试通过后再 `git commit`；**不测**第三方库自身 / 模板文案 / 纯转发包装；**必测**上游失败与超时分支、限流两维度与文案、SSR cookie 生命周期与吊销联动、归属与角色门禁、审计落点、探针口径。**命令口径**：`make lint` / `test` / `build` / `dev-up`（无迁移、无 proto 生成）。

### 4. 规范与输出格式

遵循 Go 通用规范与仓库样板（错误响应**必须经 `apperr.NewErrorResponse` 构造**（E12）、无全局状态、不引入 DI 框架）；**写新组件前先读 `services/user-svc` 对应层**与 `pkg/middleware`（M1 / M4 / M5 / M6），风格对齐；SSR 组件不得与 `proxy` / `auth` 交叉引用（ST3）。

```
# gateway 实施计划
> 基准需求：docs/superpowers/requirements.md §五（GW1–GW17）／工作模式：TDD + 师父带徒弟

## 一、需求阻塞项审查（前置门）——逐条列基准需求的阻塞性问题（口径缺失 / 矛盾 / 与已落地 pkg·helm·configs 冲突 / 无权威源 / 暴露边界与探针口径不清）：编号 / 现状原文 / 问题 / 建议改法 / 交人工确认状态 / 回写落点；含前置公共件（先于编码）与 SV 审查状态（本服务 SV **未做** → 记此门交人工裁决）。**本门清空前不得编写第二、三章**
## 二、讲解（本服务的 Why·What：功能定位 / 主要流程 / 主要技术栈〔REST 反代 + SSR + 进程内令牌桶限流，无 gRPC server / 无数据库〕/ 上下游 / 暴露边界与关键取舍；附路由表与 env / 响应头落点小表——一次性，组件内不重复）
## 三、按组件划分的实施步骤（组装顺序：出站 client → auth → ratelimit → proxy → dashboard → auditlog → webrender → embed → 探针停机+审计指标 → integration（独立组件）→ cmd；无 db / 无 store+model / 无 gRPC server；每组件五小段）
## 四、完成标准（DoD）——逐条可判定：跑什么命令 + 断言什么
## 五、非阻塞待修正项 +【待定默认值】（编号 / 现状 / 问题 / 建议改法 / 理由）
```

交付物就是 `docs/superpowers/plans/5-gateway.md` **一个文件**。

### 5. 自检（交付前）

- [ ] `GW1–GW17` 每条都挂在组件下，无遗漏、无凭空新增
- [ ] **第一章前置门**已清空：阻塞性需求问题（含暴露边界 / 探针「可降级依赖不进 readiness」口径）已列「建议改法」交人工确认并回写、前置公共件先于编码；SV 未做已记此门交裁决——**未清空不得进入第二、三章**
- [ ] 公共部分 11 项已逐条核对（第 3 项 Kafka 已按「不适用」写明理由）；env 以 GC43 为唯一源
- [ ] §9.6 每个端点行逐格对齐（含 `{service}` 段消歧与角色枚举）
- [ ] 无 `migrations/`、无 gRPC server、无数据库；`internal/webrender/` 与 `proxy` / `auth` 无交叉引用
- [ ] 组件按**组装顺序**排列（出站 client → auth → ratelimit → proxy → dashboard → auditlog → webrender → embed → 探针停机+审计指标 → integration → cmd），无逆序；**集成测试独立成组件**
- [ ] 讲解（Why·What）只在第二章写一次，组件内未重复 Why/What/How；伪代码只到骨架、无模板全文 / 可粘贴实现
- [ ] 探针在 `ADMIN_PORT` 上、liveness ≠ `/ready`；`CORS_ORIGINS` 非 dev fail-fast 路径已写明
- [ ] `pkg/` / `helm/` / `configs/` / `scripts/` 具名物逐个实测对齐
- [ ] 第四章 DoD 每条可判定（仓库实有命令 + 断言）
- [ ] 无过度设计：未越 ST10 / ST3 边界，未引入 TLS 终结或观测栈暴露
- [ ] 非阻塞需求错误 / 缺口与【待定默认值】已列入第五章；readiness「可降级依赖不进 readiness」口径已落实
