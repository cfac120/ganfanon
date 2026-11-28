# CeramicTrade 需求分解

> **定位：** 方案文档（ganfanon.md）的任务分解。按业务模块组织，编制实施计划时的唯一参考源。
> **更新规则：** 方案变更 → 先更新本文件 → 再修订计划。
> **方案版本：** ganfanon.md v4.6（2026-09-10）
> **服务数：** 8 个（gateway / user-svc / product-svc〔含优惠券模块〕/ order-svc / sourcing-svc / payment-svc / ca-svc〔含合同模块〕/ notify-svc）。
> **口径基线：** **8 服务**、**6 角色**、**10 订单状态**（无草稿态）、**19 条通知**（WS 仅 5 条）、**5 个 Kafka topic**、**6 个 MySQL 库 + 1 MongoDB**、**议价唯一路径为优惠券**（无改价 / 无审批链路）、**无评价域**、**供应商公开自助注册 + 管理审核**（注册流程与客户一致，落 `pending_review`，管理员审核通过后生效）。
> **代码现状：** 已实现代码（`pkg/`、user-svc、ca-svc）为方案数版前的产物，凡与本文冲突一律以本文（即方案 v4.6）为准。
> **编号约定：** 各系列存在缺号（已删除模块的编号**封存不复用**，不重排——与 [requirements-frontend.md](requirements-frontend.md) 交叉引用密集）；新增内容在各系列末尾追加新号。**通知编号（#N）同样非连续**（见 N12）。

---

## 目录

- [一、全局约束](#一全局约束)
- [二、模块依赖关系](#二模块依赖关系)
- [三、共享包 pkg/](#三共享包-pkg)
- [四、业务服务](#四业务服务)（细节已拆分至 `requirements/`，索引见 [requirements-index.md](requirements-index.md)）
- [五、Gateway 网关](#五gateway-网关)
- [六、前端](#六前端)
- [七、部署与基础设施](#七部署与基础设施)
- [八、项目结构（Monorepo 目录布局）](#八项目结构monorepo-目录布局)
- [九、REST 端点总表（全项目唯一权威源）](#九rest-端点总表全项目唯一权威源)

---

## 一、全局约束

| # | 约束 | 适用范围 |
| --- | ------ | --------- |
| GC1 | 健康检查与就绪判定的实现口径（`/health` / `/ready` / checker / gRPC Health Checking Protocol）**以 pkg/health H1–H6 为权威源**。本表只保留三条跨服务附加口径：① **例外——发布走 Outbox 的服务（order / user / sourcing-svc）Kafka 不纳入 `/ready`**；**user-svc 的 REST `/ready` 只含 MySQL checker（`NewMySQLChecker`），Redis 不纳入**——Redis 故障按 GC37 降级放行（fail-open），不得因 Redis 抖动把全部 Pod 摘出流量；② 纯 gRPC 服务不启业务 HTTP server，但必须另起 `METRICS_PORT` 暴露 `/metrics`（env 见 GC43；**user-svc 因 `:8081` 为 REST+gRPC h2c 混合端口，其 `/metrics` 同样走独立 `METRICS_PORT` `:9081`**）；③ K8s 探针：REST 服务 httpGet、纯 gRPC 服务用 **K8s 原生 gRPC 探针**（1.27 GA；探针不带调用方身份，服务端须豁免 gRPC Health 方法，见 `pkg/grpcx` 的 `healthMethodPrefix`）——**原 `exec` + `grpc_health_probe` 口径作废**（镜像无需内置该二进制）。**探针参数（R500-3）：** `initialDelaySeconds 5` + `periodSeconds` liveness **10** / readiness **5** + readiness `timeoutSeconds 2`（**显式设置，与 H4 的每 Checker 2s 预算对齐**——探针预算小于 handler 预算时判决权落在探针上，慢而健康的依赖会被误摘）+ liveness 与 grpc 探针保持 K8s 默认 `timeoutSeconds 1` / `failureThreshold 3`（就绪摘流量最坏 ≈ **20s** = 3 × 5s 周期 + 单次 2s 预算）；参数以 chart 的 `ceramic.restProbe` / `ceramic.grpcProbe` 为准，调参须同步本节。**路径口径（必须实现）：** liveness → `GET /health`（H1，不做依赖检查）；readiness → `GET /ready`（H2，全部 checker 通过）——纯 gRPC 服务两者均为 gRPC Health（DP3a，不存在 `/ready`），**按 service 名区分：liveness = 空服务名（H6 `LivenessServiceName`，恒 SERVING、不受依赖影响）、readiness = `service: ready`（H6 `ReadinessServiceName`，依赖驱动）**；**禁止把 liveness 指向 `/ready`**（依赖抖动会重启 Pod 而非仅摘流量，与 ① 的容错意图相悖） | 全部 8 服务 |
| GC2 | **统一错误响应格式的实现以 pkg/apperr E1–E9 为权威源**（响应结构 / 码段 / gRPC→HTTP 映射 / `trace_id` 提取 / 未列 code 兜底）。本表只保留一条跨服务口径：**订单与竞价状态机的非法迁移统一返回 `FailedPrecondition`（409）** | 全部 8 服务 |
| GC5 | 废弃接口 `Deprecation: true` + `Sunset: <date>` 头、旧版本保留 30 天——**实现口径见 proto P9** | 6 个 REST 服务 |
| GC6 | 所有 REST 输入通过 Gin binding 校验；gRPC 输入通过 `buf.validate` 规则校验 | 6 个 REST 服务 + 2 个纯 gRPC 服务 |
| GC7 | 禁止拼接 SQL，统一参数化查询 | 7 个有 DB 的服务（6 MySQL + notify-svc MongoDB） |
| GC8 | 敏感操作（支付 / 签章 / 取消订单 / 选定供应商 / 审计查询 / 媒体上传与订单单据预签名 / 进度与质检录入 / 出运登记与提单落库 / **证书吊销与补发（U21）** / **员工与供应商账号管理：创建 / 改角色 / 禁用启用 / 重置口令（U18 / U18b / U19）** / **供应商审核（U20）** / **券模板维护（PR12）**）必须校验**角色 + 资源归属**。**本节清单为最小集**：§九 端点表的角色列与各服务节的敏感操作声明同为权威——凡端点声明 `RequireRole` 且涉跨用户资源者，一律另做归属校验（M4 / M5） | order-svc、user-svc、sourcing-svc、product-svc、gateway、**ca-svc（合同模块：`SubmitSignature` 的证书归属校验与签章的订单资源归属，CT3）** |
| GC14 | TDD：先写测试再写实现,测试只测试项目逻辑和功能,**不测**：第三库本身组件、ddl、**单纯的 CRUD 函数 / 纯粹的值映射函数 / 薄封装**（无业务判据的转发与包装） | 全部 |
| GC15 | Outbox 表列（`trace_context` / `delivery_attempts` 等）**以 pkg/outbox OB2 为权威源** | 3 个 Outbox 服务（order-svc / user-svc / sourcing-svc） |
| GC16 | Kafka 消费端通用模式（`processed_events` 幂等去重 + 应用层重试 + `consumer_dead_letter` 库表死信 + 手动 commit；**次数与退避参数见 OB7**）**以 pkg/outbox OB7 为权威源**（含 notify-svc 的 MongoDB 等效实现口径，N37） | 3 个 MySQL Kafka 消费服务（order / sourcing / product-svc）+ notify-svc |
| GC17 | **Redis 使用规范（唯一权威源）：** ① **key 全清单见下方「Redis key 全清单（GC17 附表 A）」**；② 通用规则——除 `ca:crl` 与 Pub/Sub 频道外**所有 key 必须带 TTL**、禁止裸 key（必须带归属服务前缀）、**下单幂等不用 Redis**（OR16）、`maxmemory-policy=noeviction`；③ **实例配置与 ACL 分账号见「Redis 实例配置与 ACL（GC17 附表 B）」**。分布式锁的抢锁 / 续约 / 释放协议见 GC28 | 8 个 Redis 使用服务 |
| GC18 | **Kafka 通知事件 Payload 目标字段双轨制：** 事件必须携带 `target_user_ids` 或 `target_roles` 二者之一，由发布方在发布前填好。① `target_user_ids`（用户 ID 列表）由**发布方**解析；② `target_roles`（角色名列表，**仅 #22** 使用）由 **notify-svc** 经 user-svc `ListUserIDsByRole` 解析（N21）。**订单不写 `coordinator_id`**；`supplier_id` / `inspector_id` 为「当前负责人」引用（可更新）；**`sales_id` 为下单销售路由快照，创建后不随 U17 换绑回写**（历史订单归属与通知路由保持创建时值），与 `customer_name` / `sales_name` 的一次性快照同口径 | **4 个通知事件发布服务（order / sourcing / user / product-svc）**——本条只约束发往 notify-svc 的通知事件；**payment-svc 虽为第 5 个 Kafka 发布方，但其三事件仅 order-svc 消费、不属通知事件，故不适用本条（PAY13 / §2.2）**；**ca-svc 不接 Kafka** |
| GC19 | **Kafka Topic 按服务聚合：** 5 个 topic（`order-events` / `sourcing-events` / `user-events` / `payment-events` / `coupon-events`），分区按业务实体 ID hash，保留 7 天。Consumer Group 命名 `{service}-{purpose}`。**topic 名经 `KAFKA_TOPIC_*` 注入**（GC43 / R540-1），服务读取注入值、**不得硬编码 topic 名**；**ca-svc 不接 Kafka**（见 CT9）；优惠券事件走 `coupon-events` 由 **product-svc** 发布 | 5 个发布服务 + 4 个消费服务 |
| GC20 | 每服务独立 Database（共 6 库：`user_db` / `product_db` / `order_db` / `sourcing_db` / `payment_db` / `ca_db`；notify-svc 用 MongoDB `notify_db`），禁止跨库 JOIN。跨服务数据通过冗余字段 + Kafka 同步，实时数据 gRPC 单次调用 | 6 个 MySQL 服务 |
| GC21 | **三端共用同一套 REST API（`/api/v1/`）：** gateway 对 Web 返回 HTML、对 Flutter 返回 JSON（按 `Accept` / `HX-Request` 分流，GW12），**服务层零适配**。后期 Flutter 客户端（管理后台 + 供应商端）零后端改动 | gateway + 全部业务服务 |
| GC23 | REST 分页（默认 `page_size=20` / 上限 100 / 超限 400 / 响应含 `total`/`page`/`page_size` / SQL `LIMIT OFFSET`）的**实现权威源为 pkg/db D5（`Paginate` 归一化）与 pkg/middleware M6（`PagingQuery`）**。**例外：notify-svc 的 inbox 与会话历史用游标分页**（`created_at`+`_id` / `seq`，禁用 `skip`，N34 / FE3），不适用本条的 `LIMIT OFFSET`；**`GET /api/v1/coupons/available` 全量返回、不分页**（B2B 客户持券量级小、按 `valid_to` 升序供选券，§9.2 该行为权威）；**`GET /api/v1/sourcing/suppliers/stats` 全量返回、不分页**（供应商数十量级、AD54 一次性全量渲染，§9.4 该行为权威）。**gRPC 侧：** `common.Pagination` 由被调服务在入口钳制（`page` 0 / 未设置 → 1、`<0` → InvalidArgument、上界 1,000,000；`page_size` ≤0 → 20、`>100` → InvalidArgument），proto 侧以 `buf.validate` 拦越界值（注解一律只下「零值可过」的界：`page` gte:0 / lte:1000000、`page_size` 只下 lte:100 不加 gte——负 `page_size` 与本条「≤0 → 20」同口径、由 D5 归一，不误拒「未设置走默认值」），SQL 一律 `LIMIT ? OFFSET ?`（D5） | 6 个含列表接口的服务 + notify-svc |
| GC24 | 迁移工具（`golang-migrate`）、文件命名、批次与就绪门、**expand-contract 兼容性约束以 DP3 / DP3a / DP3b 为权威源** | 6 个 MySQL + 1 MongoDB 服务 |
| GC25 | **分层架构（user-svc 范式）：** model 零依赖纯领域模型、store 仅持久化不含业务规则、handler/grpc 入站薄壳（参数绑定 + 错误码映射）、client 出站适配，业务逻辑与事务编排只允许在 service 层；**「model 零依赖」= 不依赖 I/O 与框架（DB / Redis / HTTP / 中间件），允许依赖零依赖纯数据词汇包（`pkg/locale` 国家 / 区域 / 语言词汇、`pkg/jwtx` 角色常量，见 LO4 / J1）** | 7 个业务服务（gateway 除外） |
| GC26 | **金额与币种（单一口径）：** 一律 `DECIMAL(12,2)`、四舍五入到分、**金额一律非负**（退款为正数记录，负值 → InvalidArgument），**不用浮点、不转换为「分」的 int64**；MVP 单币种 `USD`（列名统一 **`currency_code CHAR(3)`**，订单 / 支付 / 券 / 区域定价一致，禁止另起 `currency` 别名）；定金固定 30%，尾款 = 订单总额 − 定金（减法，不重算百分比）；`original_price` 为整条金额链锚点，落库后不变。**单价唯一公式：** `original_price = ROUND(base_price × 区域系数 × 质量系数, 2)`——区域系数见 PR13、**质量系数见 PR23**（0→0.95 / 1→**1.00** / 2→1.05 / 3→1.10 / 4→1.15 / 5→1.20，默认质量 SGS）；**两张系数表均由 product-svc 持有，前端不持有系数表、不自行计算**（只做服务端下发价的展示格式化）。**前端同口径**：JSON 传输**十进制字符串或 number**——**全项目必须择一统一**（避免跨端点解析与格式化分叉）；**择定结果由本条单点登记（2026-09-14 已择定：一律十进制字符串，如 `"12.34"`，禁止 number）**，FE1 / FW23 同口径引用、不得各端点自行选择。前端仅做展示格式化，**禁止乘除 100**（FW23）。**REST 金额入参与 gRPC Money 同规范（2026-11-02 裁决）：整数位 ≤10、无多余前导零、小数位 ≤2，越界（含超精度）→ `ErrInvalidParam`（40001 / 400）；金额比较一律按数值语义，不按字符串相等**。**gRPC 侧 `common.v1.Money` 同口径**：`amount` 须为十进制规范形（整数位 ≤10、无多余前导零、小数位 ≤2，对应 `DECIMAL(12,2)`）、比较按数值语义（decimal 归一后）不按字符串相等，越界（含超精度）→ InvalidArgument；**`amount` 的 `pattern` 必须全串锚定（`^…$`）**——protovalidate 的 `string.pattern` 以 CEL `matches` 实现、为**包含匹配**语义，漏锚会放行 `"abc0.05xyz"` 这类前后带杂字符的值；**币种白名单的唯一拦截点 = `common.v1.Money.currency_code` 的 `in: ["USD"]` 注解**（本条「MVP 单币种 USD」的机械执行面：非白名单币种 → InvalidArgument，不落库、不进 Σ 金额；本项目只涉及 USD，故不在各服务层重复校验）——**上多币种时改该白名单即为全服务级变更**（`common/v1` 被 6 个服务包 import），须同步本条 / PAY18 与 DB 列口径。**比率类字段（非金额，如 sourcing 的寻源单中标率 / 投标率）不受本条约束，可用 `double`**——比率无金额精度与币种语义，其精度需求由展示层决定；金额仍一律 `common.v1.Money` 十进制字符串 | order / payment / product（券）/ ca（合同金额）/ sourcing（报价金额及比率）/ 前端三端 |
| GC27 | **业务实体 ID：** 对外暴露的主键一律应用层生成 UUID v4（`google/uuid`），**禁止用 MySQL 自增主键对外**；自增列仅作库内物理排序。UUID 由 service 层生成后随 gRPC 请求预传（见 CA2 与 U4：user-svc 侧预生成后随 `IssueCertificate` 的 `user_id` 入参传入；CA1 只讲根证书自举、不含该 RPC），避免依赖 DB 返回值跨服务传递。**例外（登记在案，2026-11-03）：payment-svc 的 `transactions` / `refunds` 以 `id BIGINT UNSIGNED` AUTO_INCREMENT 作库内代理 PK、不建 UUID 列，对外一律以应用层生成的业务单号 `payment_no` / `biz_no` / `refund_no` 标识（列清单与生成格式以 PAY1 为权威）——本条「禁止用 MySQL 自增主键对外」的硬约束由「自增列不出现在任何 REST / gRPC 契约」满足，不要求这些单号改为 UUID v4（`orders.order_no`（OR18）同属此形）**；**例外（登记，2026-11-24）：notify-svc 的 inbox 集合 `notifications` 以 `_id`（ObjectId，DB 生成）为行标识，REST `{id}` 与游标取其 hex 串（N32 / N34）——ObjectId 非 MySQL 自增列，不适用本条「应用层 UUID」要求，登记为例外；例外仅限该集合：`conversations` 以应用层生成的 UUID v4 `conversation_id`（即文档 `_id`）为行标识（N42），`processed_events` 以 `event_id` 为键、`consumer_dead_letter` 以应用层生成的 UUID v4 `id` 为主键（OB7，N37）** | 全部有 DB 的服务 |
| GC28 | **Redis 分布式锁统一口径：** `SET key <holder_id> NX PX 30000` 抢锁 → 持有期每 10s 续约 → 释放**必须**用 Lua 校验 `holder_id` 后再 `DEL`（`if redis.call("get",KEYS[1])==ARGV[1] then return redis.call("del",KEYS[1]) else return 0 end`），**禁止裸 `DEL`**。用于 leader 选举（四个 `lock:cron-leader-*`：product 优惠券定时发放 / sourcing 报价截止与排序 / order 卡单扫描 / user 每日供应商全量快照）。**定时任务统一口径（R480）：** ① **选举/争锁节奏 = 每 10s**——持有者续约、非持有者以同节奏尝试 `SETNX` 抢锁，故障切换上限 = TTL 30s + 一次争锁 ≤10s（**≤40s**）；② **任务执行周期 = 每 60s**（PR14 定时发放 / S7 报价截止判定 / EV8 卡单扫描，越线动作最迟延迟 **60s**；**例外（登记，2026-11-19）：order-svc 补偿到期扫描每 1s，权威口径在 OR13，与 EV8 共用 `lock:cron-leader-order` leader**）；③ **每日任务时刻（按 ④ 的时区）**：U22 供应商全量快照 **00:00**、PR10 到期提醒与 `expired` 翻转 **00:30**；④ **内部调度时区 = `Asia/Shanghai`（UTC+8）**——一切定时器与 CronJob 的触发时刻一律按此计算（与「次日零点」TTL 族一致，见 GC17 附表 A 的 Redis 通用约定；**helm 的 CronJob 必须显式设 `spec.timeZone`**）；⑤ **降级与告警**：**抢锁 / 续约失败一律本轮跳过，禁止无锁执行**；Redis 持续不可用（争锁 / 续约连续失败 > 5min）由既有 `redis_write_failed_total{op}` 告警承载。**`op` 取值域（登记）：锁操作一律 `lock_acquire`（仅 Redis 命令报错 / 超时导致无法完成抢锁）/ `lock_renew`（续约命令报错 / 超时），四个 leader 服务（product / sourcing / order / user）共用；健康多副本下 `SETNX` 正常未获锁（NX 未命中）不计错误、不递增指标；业务键操作按各服务登记取值（如 payment-svc 的 CREATE / CONFIRM / REFUND，PAY5）**。**Dashboard `Get*Stats` 按「自然日」聚合时同按本时区换算（SQL 侧 `CONVERT_TZ`）；`TimeRange` 传入的是绝对时间（UTC Timestamp，P3），proto 层不表达时区** | product-svc / sourcing-svc / order-svc / user-svc |
| GC29 | **RustFS bucket 权限分级：** `product-media` / `promotion-media` 公开读；**`order-media` 私有**。上传一律服务端生成 object key + 预签名 PUT（5min，限定 `Content-Type`）；**客户端回传的 `object_key` 落库前必须 `HeadObject` 复核存在性与大小**；私有 bucket 读取一律后端签发预签名 GET（**客户端下载 1h**）+ 资源归属校验，**禁止依赖「URL 不泄露」**。**唯一例外（登记在案，不得再增第二个例外）：#16 供 notify-svc 下载提单 PDF 作邮件附件的 GET 为 24h**——经 Kafka 内部传递、不入前端与日志（FF8 / N19 / N20）；除该例外外一律 1h，包括邮件与 inbox 正文可能透出的任何链接（后者事实上不下发链接，只附回订单详情页重签的引导）。**大小与 MIME（本条为唯一权威源）：**图片 ≤10MB（jpeg/png/webp）、PDF ≤20MB；**已知限制：** SigV4 预签名 PUT 不支持 POST 式 policy 条件，大小 / 类型只能靠上传后 `HeadObject` 复核（GC39）拦截，故须配套「单账号并发预签名数 / 单日预签名数限流」（**GC29a**）与「超限对象即时 `DeleteObject`」 | product / order / 前端三端 |
| GC29a | **预签名限流（GC29「单账号并发预签名数 / 单日预签名数限流」的落地）：** product-svc / order-svc 签发预签名 PUT 前计数——`upload:presign:{user_id}:{day}`（`INCR` + 首次 `EXPIREAT 次日零点` 于同一 Lua，**日上限 50**）与 `upload:presign_pend:{user_id}`（`INCR`，**回流 `HeadObject` 复核的「通过」与「失败（`DeleteObject` 后记录失败判定、不得进入展示）」两条路径一律在首次判定后 `DECR`**；**`DECR` 的键归属 = 预签名时 `INCR` 的那个 `user_id`（登记，2026-11-02）——product 侧取 `media.presigned_by`（PR1 该列即为此而设），**不得取回流提交人**：预签名与回流可由不同 admin 完成，打在提交人键上会令预签名人的并发额度只能等 30min TTL 兜底**；**`DECR` 以 `object_key` 为粒度幂等——product `media` 在预签名时先写 `judged_at IS NULL` 的登记行，仅在首次判定后 `DECR` 并写 `judged_at`，已有该时间戳的重复回流不再 `DECR`；order `order_media` 仅在 `judged_at IS NULL` 的首次判定后 `DECR` 并写 `judged_at`，已有该时间戳的重复回流不再 `DECR`**；**并发上限 5**；30min TTL 兜底防泄漏，覆盖客户端签发后既不直传也不回流的情形。**延迟回流（首次判定晚于 30min）的 DECR：** 必须以 Lua 先判 `EXISTS` / 当前值 >0 再扣减，**键已过期即跳过、不得重建负值键**；不得用裸 `DECR`（对不存在键执行会生成 `-1` 且无 TTL 的键，违反 GC17）；**并发闸门拒绝时回滚本次日计数增量（登记，2026-11-02）：** 日上限计的是**已签发出的预签名数**而非被拒请求数——`pend > 5` 分支须在同一 Lua 内 `DECR` 日计数与在飞计数后再返 429，否则客户端一次并发批量（>5）会烧掉当日 50 次配额；**order-svc 的同款闸门（共用 `upload:presign*` 键族）须实现同一回滚，两侧不得各写一套**；**签发失败同款回滚（登记，2026-11-21）：闸门放行但登记行写入或预签名签发失败时，须以同一 Lua 回滚日计数与在飞计数（两键存在且 >0 才 `DECR`、键已过期跳过），避免未实际签发出的请求烧掉当日配额或占住并发额度至 30min TTL；product / order 两侧同口径，保留代码不改**；任一超限 → 429（`ErrRateLimitExceeded`）+ 审计 `action=presign result=quota_exceeded`。**Redis 故障分支（登记）：计数 / 闸门 Lua 执行报错（连接失败、`noeviction` 写满被拒、超时；「键不存在」不属故障）一律 fail-closed 返回 `ErrServiceUnavailable`（50300 / 503，E3）+ WARN、不签发预签名——跳过闸门即放行无限量并发 / 当日预签名（GC29 的大小 / MIME 只能靠回流复核拦截）；product / order 两侧同口径，不得 fail-open**。key 登记见 GC17 附表 A，指标 `upload_presign_rejected_total{reason}` 见 §一 指标表 | product-svc / order-svc |
| GC32 | **测试分层与必测场景：** 分层见 CI3；**必测场景清单见 §一 末尾附表**（并发竞态与自愈类场景为强制项） | 全部 |
| GC33 | **口令策略（argon2id 参数 / 强度 / 只存哈希 / 管理员一次性口令）以 user-svc U25 为权威源**——**五处**共用同一策略：注册（U2）、改密（U6 `change-password`）、**自助重置（U6 `password-reset`）**、员工创建（U18）、重置口令（U18b），端点见 §9.1 | user-svc |
| GC34 | **JWT 的算法白名单、claims 逐项、access 寿命与双密钥轮换以 pkg/jwtx J12 为权威源**（密钥注入见 J0） | 全部 |
| GC35 | **refresh token 的生成 / 哈希 / 密文封装以 pkg/jwtx J3 / J4 / J13 为权威源**；其 Redis 存储与生命周期以 user-svc U24 为权威源 | user-svc |
| GC36 | **refresh 的存储结构、rotation 状态机、复用判定与 RevokeAll 落地以 user-svc U24 为权威源**（键与 TTL 见 GC17 附表 A；语义契约见 pkg/jwtx J8 / J9 / J10）。**rotation 状态集合（唯一枚举处）：`active` / `used` 两态，`active → used` 单向不可逆；`RevokeAll` 不引入第三态**——直接删除该用户全部 Hash 键并写 `user:revoked_at:{user_id}`（U24 / J10） | user-svc |
| GC37 | **吊销生效边界：** 写入方 = user-svc U24（`user:revoked_at:{user_id}`，TTL 900s）；校验方 = 6 个 REST 服务的 **M4 `JWTAuthWithRevocation`**（本条校验口径的权威源；**注意不是 `JWTAuth`**——后者是 M4 明确登记的「不含吊销检查的精简入口」，照字面选它会静默失去吊销能力且无任何告警）+ notify-svc WS 握手（N2，用同一校验；**长连接的有效期 = 握手 token 的剩余寿命，到期由服务端主动关闭、客户端续期后重连，N2——吊销对 WS 的生效上限因此与 REST 相同**）——`token.iat <= revoked_at`（含同一秒，fail-closed 从严，与 M4 权威源及 GC17 附表 A 同口径） → 401；Redis 不可用降级为仅校验 `exp`（放行）+ WARN + `auth_revocation_check_unavailable_total` 递增 | user-svc（写入方）/ 全部 6 个 REST 服务 + notify-svc（校验方） |
| GC38 | **XSS 与输出过滤：** SSR 一律 `html/template` 自动转义；用户富文本**入库保留原文、出库（渲染）时过滤**；**notify-svc 登记例外（2026-11-24 裁决）：其输出（WS 推送帧、历史消息 / inbox 接口）是 JSON 而非 HTML，无可复用的「SSR 过滤器」，不做服务端出库过滤——入库保留原文、出库原样下发，防线为渲染端转义（SSR 页面经 `html/template` 自动转义，手写 JS 一律 `textContent`，FW20）与 notify-svc N30 的入站校验；原「WS 推送帧与历史消息接口输出视同出库、与 SSR 复用同一过滤器」作废**；**ca-svc 合同模块渲染的合同 HTML（`ContractRenderResponse.html_content`，即落 `contracts.content` 的 `canonical_text`）同样视同出库**——合同文本含客户名 / 地址 / 产品名等用户可控输入，一律 `html/template` 自动转义、不得手拼字符串（2026-10-17 登记：原适用面只列 6 REST + notify，而合同 HTML 的转义义务在 `ca.proto` 注释与本条同口径存在却无全局条目可引）；客户端手写 JS 渲染一律 `textContent`，禁止 `innerHTML` | 6 个 REST 服务（notify-svc 登记例外，见本条）+ **ca-svc（合同模块）** |
| GC39 | **上传安全（本条只记 GC29 的增量，重复部分一律以 GC29 为准）：** ① object key 由服务端生成 `{bucket}/{entity}/{uuid}.{ext}`（`ext` 按声明 MIME 映射，**客户端不可指定**——放大到 GC29 的"服务端生成"要求，明确禁止客户端参与拼名）；② 回流 `HeadObject` 除存在性与大小外**追加 MIME 复核**，不合规 → `DeleteObject` + 拒绝置可用 + 审计 + `upload_rejected_total` 递增；**product `media` 写 `usable=0` 的失败判定行且不得进入展示，order `order_media` 写 `judged_at`，两者均用于 GC29a 的重复回流幂等**。预签名时长、大小上限、GET 下载与归属校验见 GC29 | product-svc / order-svc |
| GC40 | **基础设施版本与部署：** MySQL 固定 **8.4 LTS**，字符集/排序规则统一 `utf8mb4` + `utf8mb4_0900_ai_ci`（禁止混用）；Kafka KRaft（集群内部署仅 dev——单节点；staging / prod 一律外部托管 Kafka，GC44 的 `replication.factor=3` / `min.insync.replicas=2` 由托管侧保证）；**K8s / k3s 基线 ≥ 1.27**（`CronJob.spec.timeZone` 等字段依赖，GC28 ④）；**业务镜像基线（R520-3）：** 构建 `golang:1.26-alpine` + 运行 `alpine:3.21`、非 root **`UID/GID 10001`**（`USER app`）、运行镜像**必须**含 `ca-certificates` 与 `tzdata`（前者供外部 ES / SMTP 的 TLS，后者供 `Asia/Shanghai` 调度，GC28 ④）；**本地 compose 例外：** 允许 `HOST_UID` / `HOST_GID` 覆盖运行 UID/GID 以匹配 bind mount 日志目录属主（默认 1000），仍禁止 root；K8s 固定 10001；微服务一律 Deployment、基础设施 StatefulSet（RustFS / ES 单节点——集群内部署形态；**生产外部托管组件 = MySQL / Redis / Kafka / MongoDB / RustFS / ES 六件**，各 values-prod 对应 `infra.*.enabled=false` + 地址显式覆盖，MySQL 见 DP7、ES 见 INF5；**外部 Redis 须由托管侧配齐 GC17 附表 B 的同名 ACL 账号**——`REDIS_USERNAME` / `REDIS_PASSWORD` 注入方有效，此责任边界随托管合同移交）；TLS 在 Ingress 终止，gateway 不配 TLS；**Ingress 仅 3 条**：`/`→gateway:8080、`/ws/chat`→notify-svc:8089、`s3.<domain>/`→rustfs:9000 | 部署 |
| GC41 | **基础设施认证基线：** Redis `requirepass` + ACL 分账号（`FLUSHDB` 仅 dev）；MySQL 每服务独立账号、仅授权自身库（root 仅用于初始化与迁移）；MongoDB 用 `init-mongo.js` 应用账号、禁 root 远程；ES 开安全认证（Filebeat 账号仅写、gateway 账号仅读 `logs-audit-*`）；RustFS 凭据 Secret 注入且禁用默认 `rustfsadmin/rustfsadmin`；Prometheus / Grafana / Jaeger / ES 不经 Ingress（Grafana 开登录） | 部署 |
| GC42 | **备份：** K8s PVC 经 Velero 定期快照 + MySQL 按服务 `mysqldump` CronJob（实现见 `helm/ceramic-trade/templates/backup-cronjobs.yaml`：每持库服务一个 CronJob，用本服务专属账号写 `<release>-mysql-backup` PVC 并按天保留）；**Velero 为集群级组件、不随应用 chart 发布**，其快照范围须覆盖该备份 PVC；**Redis 不单独备份**（丢失后果见 GC17 附表 B）。**快照最低集（R440）：** `mongodb` / `rustfs` / `elasticsearch` / `<release>-mysql-backup`——前两者为业务数据（聊天记录与 inbox；产品图 / 质检报告 / **提单 PDF**），`elasticsearch` 承载 `logs-audit-*` **365 天审计记录（合规凭证，丢失即审计链断裂）**；**明确排除 `redis`**（本条已声明不单独备份）与 **`kafka`**（数据可由事件源与 Outbox 重建）。**备份参数：** `infra.mysql.backup.{enabled,schedule,storage,retentionDays}`（默认**每日 02:00、保留 7 天、PVC 20Gi**）。**调度时区：** 该 02:00 即北京时间——CronJob 显式 `spec.timeZone: Asia/Shanghai`（K8s ≥1.27，基线见 GC40；口径同 GC28 ④），三环境不覆盖 `schedule`。**恢复口径：** **RPO ≤ 24h**（日备份）、**RTO ≤ 2h**；恢复路径二选一——「取最近一份 `mysqldump` → 导入临时库 → 以 `migration` 对齐 schema 版本 → 校验关键表行数与最新时间戳 → 切换」或「Velero 卷快照整体还原」；**每季度至少一次恢复演练**（在临时库执行并留存记录） | 部署 |
| GC43 | **环境变量：** 全量表见 §一 末尾附表；本地 `.env`（`.gitignore`）+ `.env.example`（提交，不含真实值），K8s 每服务一个 Secret **不使用跨服务共享 `envFrom`**；**纯 gRPC 服务的 gRPC 监听端口复用 `HTTP_PORT`**（payment 8085 / ca 8086，不另设 `GRPC_PORT`），`/metrics` 走 `METRICS_PORT`（= `HTTP_PORT` + 1000）。**注入来源（R540-1）：** 非敏感可调参数由 helm `global.config` 统一进 configmap——`CORS_ORIGINS` / `RATELIMIT_IP_RPS` / `RATELIMIT_ROLE_RPS_<ROLE>` / `WS_MAX_CONNECTIONS` / `DEFAULT_REGION_ID` / `SOURCING_QUOTE_WINDOW_HOURS`（sourcing 与 order **同键注入**，天然两侧同步）/ `OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE`。**`KAFKA_BROKERS` 与 `KAFKA_TOPIC_*`×5 不进共享 configmap**——configmap 经 `envFrom` 注入全部 8 服务，含 Kafka 键即等于向 ca-svc / gateway 下发（两服务不接 Kafka，CT9 / GC43 主表归属列），违 C11「注入而不消费即视为缺陷」；二者改由 `deployments.yaml` 以逐服务 `env` 注入：`KAFKA_BROKERS` 按 `services.<name>.kafka` 标志给 6 个 Kafka 客户端服务，**`KAFKA_TOPIC_*` 再按 `services.<name>.kafkaTopics` 列表裁剪到本服务实际发布 / 消费的那几个（2026-11-03 登记：与本表归属列及各 `services/<svc>/.env.example` 同集合，漏登记该列表则 `helm template` 直接 fail）**（2026-10-16 裁决：按方案①改 helm 裁剪，而非放宽 CT9「不注入 `KAFKA_*`」口径）。**本地 / CI / 基础设施专用（不注入业务 Pod）：** `MIGRATE_DSN_<SVC>`×6（本地与 CI 迁移）、`MIGRATE_REQUIRE_DSN`（迁移空跑护栏开关，CI2 使用，仅本地与 CI）、`RUSTFS_ACCESS_KEY` / `RUSTFS_SECRET_KEY`（compose 注入 RustFS 容器）、`MONGO_DATABASE`（容器初始化建库）、`MONGO_USER` / `MONGO_PASSWORD`（MongoDB 应用账号：compose 注入 mongodb 容器供 `init-mongo.js` 建号、并用于拼接 compose 侧 `MONGO_URI`；helm 侧为基础设施 Secret 键，2026-11-24 补登记）、`HOST_UID` / `HOST_GID`（compose 运行用户）、`MYSQL_ROOT_PASSWORD` / `MONGO_ROOT_USER` / `MONGO_ROOT_PASSWORD`（基础设施 Secret，仅 StatefulSet / initdb / 初始化与迁移 Job / Filebeat） | 全部 |
| GC44 | **Kafka 可靠性参数：** 生产端 `acks=all` + `enable.idempotence=true`；消费端手动提交 offset + `auto.offset.reset=earliest`；topic `replication.factor=3` / `min.insync.replicas=2`（本地 compose 为 `1` / `1`） | 6 个 Kafka 服务 |
| GC45 | API 文档（REST swaggo → OpenAPI 3.0 + `/api/docs`，`ENV=prod` 不注册；gRPC `protoc-gen-doc` → `docs/grpc/`）**以 proto P7 / P8 为权威源** | gateway / proto |
| GC46 | **审计落地：** ES 索引 `logs-app-*` 7 天 / `logs-audit-*` 365 天；**SSR 页面访问不是审计事件**（不得带 `action` 进入 365 天索引）；**禁止入日志字段**：口令、OTP code、access / refresh token、`pay_token`、私钥与证书 PEM、**客户数字签名值（`signature`，含其 base64 / hex 形态；可被重放于同一 `document_hash`，CT1 / CT4）**、S3 与 SMTP 凭据、WS URL 的 `token` 参数、请求头载体（`authorization` / `cookie` / `set-cookie` 等）；**PII 脱敏（唯一实现 = `pkg/logger` 的 `MaskEmail`，见 L21）**：邮箱一律掩为 `a***@b.com`（保留 local 首字符与完整域名）；**`Audit` / `AuditFailure` / `AuditWithFields` 的全部字符串取值（`user_id` / `action` / `resource` / `result` 及附加字段）由 `pkg/logger` 自动脱敏**（含 Reflect / Object / Inline / Array / Binary 等复合字段：能摊平为 JSON 则按摊平结果脱敏，摊平失败或仍残留 `@` 则整字段 `[REDACTED]`，复合字段内的原始邮箱不得绕过），应用日志需脱敏时由调用方显式调用 `MaskEmail`；**「禁止入日志字段」另有 `pkg/logger` 层兜底 deny-list**（key 命中即 `[REDACTED]`，覆盖业务日志与 `l.With` 预置字段，唯一事实源 = L29，应用层自律仍是第一道防线）；手机号 / 地址等其它 PII 如确需入日志，按同一 API 扩展、不得另建实现；**索引模板与保留策略由 ES 侧预置**（`scripts/init-es.sh`：ILM `logs-app-policy` 7 天 / `logs-audit-policy` 365 天 + 两个索引模板），采集端只写、不需要 `manage_ilm` / `manage_index_templates`；**分流判据** = `pkg/logger` 的 `Audit` / `AuditFailure`（`msg=audit` / `audit_failure`）→ `logs-audit-*`，其余（含 SSR 页面访问）→ `logs-app-*`，在 Filebeat 侧按 `msg` 路由（`configs/filebeat.yml` 为权威源，helm 内嵌副本同步，INF8）；**采集来源（L7）：** K8s 采容器日志（`/var/log/pods`，Filebeat DaemonSet + `add_kubernetes_metadata`），本地开发采 `LOG_DIR` 下 JSON 文件 | 全部 |
| GC47 | **媒体存储实现：** SDK 用 `aws-sdk-go-v2/service/s3`，只用 S3 子集（`PutObject` / `GetObject` / `HeadObject` / `DeleteObject` / 预签名 PUT\|GET / 匿名读策略 / CORS）；**双端点**：SDK 调用用 `S3_ENDPOINT`，预签名及 product-svc 公开媒体 URL 拼接一律用 `S3_PUBLIC_ENDPOINT`（公开 URL 由 product-svc 随响应下发，gateway / 前端不直接消费该 env）；bucket 实际名 = `{S3_BUCKET_PREFIX}{logical_name}`；上传为浏览器直传（服务端不在传输链上）；gallery card 图与唯一 detail 长图均**同步**生成（无独立 worker / 无 leader 选举，规格见 PR7）；**`S3_PUBLIC_ENDPOINT` 空串时服务侧按 `http://` + `S3_ENDPOINT` 派生（与 helm configmap 派生同口径，2026-10-31 登记）** | product-svc / order-svc |
| GC48 | **已并入 GC17 附表 B**（实例容量与淘汰策略、职责收敛、不持久化不备份的取舍、ACL 分账号）。本条保留编号以避免引用悬空，不再独立表述 | 8 个 Redis 使用服务 |
| GC49 | **CORS 与 CSP 的完整指令集与下发位置以 gateway GW15 为权威源**（gateway 对全部 HTML 响应下发） | gateway |
| GC50 | **安全基线：** 集群内明文通信（MVP 不启 mTLS），隔离靠 NetworkPolicy + 调用方白名单；gateway **剥离并覆盖**客户端自带 `X-User-*` 头，注入头仅供日志与链路标注、不参与鉴权；`grpcx.ServiceAuthInterceptor` 只是 `x-caller-service` metadata **声明**（非密码学认证，不得写成"认证"）；**透传**（终端用户触发的内部调用：下单 / Dashboard 聚合）透传原 JWT 并照常验签 + `RequireRole`；**豁免**（Kafka consumer / 定时器等后台链路）不做 `RequireRole`，访问控制 = NetworkPolicy + 白名单 + 参数级归属校验；前端签名私钥 `extractable=false` 存 IndexedDB；CI 跑 `golangci-lint` + `buf lint` / `buf breaking`，镜像多阶段构建、基础镜像固定 tag；**升级触发条件：** 出现跨命名空间调用或合规要求时，切换为 mTLS 或对 `x-caller-service` metadata 加 HMAC 签名 | 全部 |
| GC52 | **指标与告警：** 指标清单、抓取目标与告警阈值见 §一 末尾附表；**K8s 必须用 `kubernetes_sd_configs`（`role: pod` + `prometheus.io/scrape` 注解 + 按端口 relabel），禁止静态抓取 ClusterIP Service**；告警由 Grafana Alerting 经 SMTP 发送；**Grafana 数据源只有 Prometheus**——日志与审计检索走 gateway 的 ES 代理（GW5）与 ES 只读账号（GC41），**不引入 Kibana、不挂 ES 数据源**。**阈值落地责任（R380-1 A）：** §一 指标表的阈值**由运维侧在 Grafana Alerting 中配置成规则**（本期不引入 Alertmanager / 值班系统）；**仓库不提交告警规则产物**（规则存于 Grafana，随环境配置）；**通知收件人由运维侧在 Grafana 通知渠道（SMTP）中配置**（不进 8 服务环境变量表）；处置动作以各阈值行的指向为准（OR20「待人工处理」端点 / 自动降级（GC37）/ 自动重试（S9）），**上生产前置条件：全部阈值均已配成 Grafana Alerting 规则** | 全部 |
| GC53 | **优雅停机与 HTTP 硬化：** SIGTERM 按序执行 ① 停新连接（HTTP `Shutdown` / gRPC `GracefulStop`；`/ready` 立即非 200）② 排空进行中请求（`SHUTDOWN_GRACE` 默认 25s）③ Kafka 消费者处理完已拉取批次**并 commit offset 后**才退出 ④ Outbox worker 完成当前批次（关停预算超时只跳过**新发起**的投递、不中断在途发送，producer 待轮询循环退出后才关——避免在途 `ErrClosedClient` 被误判为投递失败而入死信；宁可关停略超预算由 `terminationGracePeriodSeconds` 兜底） ⑤ notify-svc 向全部 WS 连接发关闭帧 `1001 going away` ⑥ 主动释放 `lock:cron-leader-*`（Lua 校验 value）⑦ 超时强制退出非零码；K8s `terminationGracePeriodSeconds` > `SHUTDOWN_GRACE` + 排空上限并配 `preStop` sleep。HTTP 参数：`ReadHeaderTimeout` 5s / `ReadTimeout` 30s / `WriteTimeout` 30s / `IdleTimeout` 120s / 请求体上限 1MB（`http.MaxBytesReader`，超限 413）（**例外：`/ws/chat` 升级成功后 `ReadTimeout` / `WriteTimeout` 不适用——`Hijack` 即清除 deadline，由心跳 deadline 接管，notify-svc N8；WS 帧的读入上限见 notify-svc N30**）→ **413 口径（R280-2）：由 HTTP 层拦下**（不进 handler、**不产生业务 `code`**），响应体为空、状态码 413，属 FE7 统一 envelope 的**已登记例外**（前端按状态码提示「请求体过大」）；**与 GC29a 的 429（预签名并发超限）分属两类，文案与分支不得混用**；纯 gRPC 服务改设 `MaxRecvMsgSize` 1MB + Keepalive（`Time` 30s / `Timeout` 10s / `MinTime` 5s）——REST+gRPC 同端口服务（user-svc `:8081`）的 gRPC server 同口径适用（2026-10-25 登记：HTTP 侧 `http.MaxBytesReader` 只覆盖 HTTP/1.1，h2c 上的 gRPC 帧不经该限制，故 gRPC 侧必须自行设入站上限与 Keepalive） | 全部 |
| GC54 | **角色权限的唯一包含关系（方案 §2.1）：** `senior_admin ⊇ admin`——**凡端点声明含 `admin` 即隐含放行 `senior_admin`**，由 `middleware.RequireRole` 统一处理（入参含 `admin` 时自动追加 `senior_admin`，各路由不再逐处补写）；§9 端点总表中"角色 = A"等价于"A / SA"（**含 `admin` 的集合一律如此；§九 全表已逐行展开为 `A / SA`，不再留只写 A 的行**）。其余 5 个角色**两两互不包含**，一律按端点显式声明；`senior_admin` 独占端点（员工管理 U18、审计查询 GW5、待人工处理 OR20、供应商选定 S11）仍须显式只写 `SA` | 全部 6 个 REST 服务 |
| GC55 | **SSR 凭据通道：** 登录 / 刷新成功时由 **gateway 拦截响应补发** `HttpOnly` + `Secure` + `SameSite=Lax` 的 **SSR 会话 cookie**（短期签名会话，仅用于 gateway 服务端渲染取数，不参与业务鉴权；机制定义见本条下方注释）；gateway SSR 以该 cookie 认证，并将终端用户 JWT 以 `Authorization` 透传调用下游 REST（GC50 透传口径）；HTMX 局部请求仍走 `Authorization`（FW7） | gateway |
| GC56 | **时间列统一口径（毫秒精度，覆盖显式与未显式标注两类）：** ① **凡时间列一律 `DATETIME(3)`**——未显式标注类型的（`created_at` / `updated_at` 及同类业务时间列）默认 `DATETIME(3) NOT NULL`（与 OB2 / OB5 同口径）；**已显式标注为 `DATETIME`（无精度）或 `TIMESTAMP` 的列同样按 `DATETIME(3)` 落地**（`TIMESTAMP` 不用于业务时间列：受 2038 上限与会话时区转换影响，且与 ca_db 构成同一事实双类型）；② notify-svc 的 MongoDB 集合（`messages` / `conversations` / `notifications`，N26 / N32 / N42）时间字段同口径 `DATETIME(3)`（BSON Date、毫秒精度）；③ `created_at` 由应用写入或 `DEFAULT CURRENT_TIMESTAMP(3)`，`updated_at` 一律应用侧显式更新（不依赖 MySQL 隐式 `ON UPDATE`）。**同一语句内不得混用两套时钟（2026-10-22 登记）：** 一条 `UPDATE` 里既有应用侧参数时间又有 DB `NOW()` 时，两列的时钟源不同（`NOW()` 取服务端时钟与时区，参数取应用进程时钟），凡该列要跨侧比对（如 CA9 的 `revoked_at` ↔ 调用方传入的 `verify_at`）即产生系统性偏移——此类时间列（`revoked_at` / `signed_at` / `voided_at` / `closed_at` 等与 `updated_at` 同写者）一律由应用传入时刻，SQL 内不写 `NOW()`；④ 应用侧时间一律 UTC（D10 `loc=UTC`），展示层按用户时区本地化（FE11）；⑤ **凡以时间列字面值参与哈希 / HMAC / 拼接签名者（如 PAY2 `pay_token`），两侧一律取库内回读值并按固定格式串渲染**，禁用写入前的内存时间 | 6 个 MySQL 持库服务 + notify-svc（MongoDB 集合） |

> **GC55 机制定义（gateway 落地）：** ① **签发方与密钥：** gateway 拦截（代理）登录 / 刷新成功响应，以自有密钥 `SSR_COOKIE_KEY`（GC43，≥32B base64 Secret 注入、多副本共享）对内嵌的「access token + 其 `exp`」做 HMAC 签名签发加密 cookie，user-svc 不感知；② **有效期：** 等于内嵌 access token 的 `exp`（≤15min），过期即按 GW9 未登录渲染，客户端 refresh 成功后经代理响应重建；③ **撤销联动：** gateway 以该 cookie 认证时对内嵌 token 执行与 M4 相同的验签 + `user:revoked_at` 吊销检查（GC17 附表 B gateway 账号已有 `user:revoked_at:*` 只读权限）；登出 / 改密响应经代理时附带清除 cookie 的过期 `Set-Cookie`，`RevokeAll` 场景靠吊销检查即时失效（GC37）

### Redis key 全清单（GC17 附表 A · 权威源）

> 归属服务即 ACL 分账号的放行主体（见附表 B）；**除 `ca:crl` 与 Pub/Sub 频道外所有 key 必须带 TTL**。**凡「次日零点」TTL（`user:login_fail` / `user:pwd_fail` / `user:otp_send` / `upload:presign:{user_id}:{day}`；`user:login_fail_ip` 除外——其为 1h）一律按 `Asia/Shanghai` 计算**（同 OR18 / 方案 §3.1）。

| key 模式 | 类型 | TTL | 归属服务 | 用途 |
| --- | --- | --- | --- | --- |
| `ca:crl` | Set | **无**（全清单唯一例外） | ca-svc | CRL 吊销集合，成员为证书 `serial_number`；**放行永远以 MySQL `status` 为准**，本集合只是纵深防御（CA3 ②） |
| `user:refresh:{user_id}:{token_hash}` | Hash | 7d（各条目独立，不互相续期） | user-svc | 字段 `status` / `rotated_from` / `replaced_by` / `payload`（AES-256-GCM 密文，仅 `active` 持有，J13）/ `created_at` / `used_at`（U24） |
| `user:refresh_lookup:{token_hash}` | String | 7d（随条目同寿命，不随使用续期） | user-svc | token_hash → user_id 反查：**不透明 refresh token 的唯一定位入口**（J3——刷新请求只带 token 本身，而条目键含 `user_id`）；签发 / rotation 时随条目建立，`RevokeAll` 与条目一并删除 |
| `user:refresh_idx:{user_id}` | Set | 7d，每次 SADD 刷新至与最新条目同寿命 | user-svc | 该用户 refresh 条目索引，供 `RevokeAll` 枚举（缺失时 `SCAN` 兜底，U24） |
| `user:revoked_at:{user_id}` | String | 900s | user-svc（写）/ M4（校验） | 吊销时刻（**值 = `time.RFC3339Nano` 串**，2026-11-24 登记：user-svc `RevokeAll` 写、M4 与 notify-svc WS 握手读；读侧解析失败按 error 不得放行，`redis.Nil` = 从未吊销）；`token.iat <= revoked_at`（含同一秒，fail-closed 从严，与 M4 权威源同口径） → 401（GC37） |
| `user:challenge:{nonce_id}` | String | 5min | user-svc | 注册 / 补发 PoP nonce，**GETDEL 单次使用**（U2 / U21③） |
| `user:otp:{email}` | String | 5min | user-svc | 邮箱 OTP，**注册与密码重置共用**（payload 含 `purpose`，后发覆盖先发），单次使用、验证失败 3 次作废（U2 / U6） |
| `user:otp_cooldown:{email}` | String | **60s** | user-svc | OTP **冷却闸门**：`SET NX EX 60`——抢到即放行，键已存在即 429。**单命令原子，同时充当并发去重**（两个并发请求只会有一个发出邮件）；**键值 = 本次请求随机 token**，供发送失败回滚时 compare-and-del 只删本请求的闸门（与 `user:otp_send` 行回滚口径配套）；TTL 即窗口，不跨日（U2） |
| `user:otp_send:{email}` | String（计数） | **EXPIREAT 次日零点** | user-svc | OTP **每日配额闸门**：`INCR` 后 >10 即 429（每日上限 10 次、第 10 次放行，U2；2026-10-24 修订原「≥10」）；**首次 INCR 必须在同一 Lua 内 `EXPIREAT`**（分两步则 INCR 成功而 TTL 未设时计数器永不过期，该邮箱被永久锁死）。与冷却闸门**语义独立、各自 429、文案可区分**（U2）。**发送失败回滚（2026-10-23 登记）：** SMTP 投递或落码失败时回滚两道闸门——冷却键 compare-and-del（仅删本请求 token 的闸门）+ 日计数 DECR，用户 60s 内可立即重试（发送失败不烧穿当日配额） |
| `user:otp:tries:{email}` | String（计数） | 5min | user-svc | OTP **验证失败计数**：同一码累计 3 次失败即作废 `user:otp:{email}`（U2 / U6）；新码发送时清零（2026-10-23 登记） |
| `user:login_fail:{email}` | String | EXPIREAT 次日零点 | user-svc | 密码错误 5 次 / 自然日锁定至次日零点（U5） |
| `user:login_fail_ip:{ip}` | String | 1h | user-svc | **仅计数**：20 次 / 小时（U5） |
| `user:login_lock_ip:{ip}` | String | **900s** | user-svc | IP 锁：触顶写入，期间拒绝该 IP 全部登录；**锁定时长由本键承载，不得用计数键 TTL 1h 兼任**（U5） |
| `user:pwd_fail:{userID}` | String | EXPIREAT 次日零点 | user-svc | 改密旧密码错误 5 次 / 自然日（U6） |
| `pay:idem:{biz_no}:{op}` | String | 60s（处理中占位）/ 24h（终态） | payment-svc | `op ∈ CREATE\|CONFIRM\|REFUND`；**value = `PENDING:{holder_id}`（在飞占位，`holder_id` 为本次请求生成的唯一串，供释放时 Lua 比对，协议同 GC28 的锁释放）\| 终态名（`SUCCESS` / `CLOSED` / `REFUNDED`）**；读侧判定一律前缀匹配 `PENDING:`、不得整串等值比较（PAY5 ① / PAY11 ⑤ / PAY12）；**仅加速层**，权威判据为 `transactions.biz_no` / `refunds.refund_no` UNIQUE（PAY5）；**Redis 命令报错不降级——payment-svc fail-closed 返 `Unavailable`，不因写满 / 半死而跳过在飞判定（PAY5 末段）** |
| `coupon:idem:{order_id}` | String | 24h | product-svc | 核销结果缓存；**仅加速**，权威为 `coupon_usages.idempotency_key` UNIQUE（PR18） |
| `coupon:lock:{order_id}` | String | 5s | product-svc | 核销并发互斥锁（SETNX）；**与 `coupon:idem:*` 是两个独立 key，不得合并**（PR17） |
| `upload:presign:{user_id}:{day}` | String（计数） | EXPIREAT 次日零点 | product-svc / order-svc | 预签名 PUT 日配额计数（上限 50，GC29a） |
| `upload:presign_pend:{user_id}` | String（计数） | 30min（兜底） | product-svc / order-svc | 预签名 PUT 并发在飞数（上限 5，回流复核后 DECR，GC29a） |
| `ratelimit:{type}:{id}` | String（计数 / 令牌） | 按限流窗口 | gateway | IP / 角色令牌桶（GW3、GW3a–GW3e）——**预留键（R560-2）：MVP 为进程内令牌桶、不写本键**（多副本下限额 × 副本数，见 GW3） |
| `order:seq:{yyyymmdd}` | String（`INCR`） | 48h | order-svc | `order_no` 日序号原子自增（OR18） |
| `lock:cron-leader-product` | String | 30s + 每 10s 续约 | product-svc | 定时发券 leader 选举（GC28 / PR14） |
| `lock:cron-leader-sourcing` | String | 同上 | sourcing-svc | 报价截止与排序 leader 选举（GC28 / S7） |
| `lock:cron-leader-order` | String | 同上 | order-svc | 卡单扫描 leader 选举（GC28 / EV9） |
| `lock:cron-leader-user` | String | 同上 | user-svc | 每日供应商全量快照 leader 选举（GC28 / U22） |
| `notify:ws:broadcast` | pub/sub | 无（不适用） | notify-svc | WS 多副本消息底板（频道名以本行为唯一源，N4；**无持久化，故必须实现 N24 ② 活连接跳号自愈**） |
| `notify:role_members:{role}:{region_id}` | String（JSON） | 5min | notify-svc | `target_roles` 解析结果缓存（N21；`region_id` 段为 U10 `ListUserIDsByRole` 可选入参维度，0 = 不限区域——不带该维度会把区域定向结果串给不限区域调用） |

### Redis 实例配置与 ACL（GC17 附表 B）

| 项 | 口径 |
| --- | --- |
| 职责收敛 | **单实例**承载 10 类职责：CRL / refresh / 吊销时间戳 / 幂等键 / Pub-Sub / 限流 / leader 锁 / 登录与改密失败计数 / OTP 与 challenge nonce / 计数器与缓存（`order:seq`、`notify:role_members`） |
| 容量与淘汰 | `maxmemory 256mb` + **`maxmemory-policy=noeviction`**——幂等键 / CRL / leader 锁 / refresh 都不允许被驱逐；写满**宁可报错**也不能静默丢关键键（驱逐后果是双重扣款、双 leader、验签放行） |
| 持久化与备份 | **不持久化、不备份**（GC42）。丢失后果逐项登记：幂等键与限流计数自动重建、refresh 丢失 → 用户重新登录、`ca:crl` 丢失 → CA3 第 ③ 段 MySQL 兜底、leader 锁丢失 → 下轮重选（GC28）、**`order:seq` 丢失 → 由 DB 序号表 `order_seq` 接管（OR18），`orders.order_no` UNIQUE 为重号最后防线** |
| ACL 分账号 | ca=`ca:*`；user=`user:*` + `lock:cron-leader-user`；payment=`pay:idem:*`；product=`coupon:*` + `upload:presign*` + `lock:cron-leader-product` + `user:revoked_at:*`（只读）；sourcing=`lock:cron-leader-sourcing` + `user:revoked_at:*`（只读）；order=`lock:cron-leader-order` + `order:seq:*` + `upload:presign*` + `user:revoked_at:*`（只读）；gateway=`ratelimit:*` + `user:revoked_at:*`（只读）；notify=Pub/Sub + `notify:role_members:*` + `user:revoked_at:*`（只读） |
| 账号基线 | `requirepass` + 上表 ACL 分账号；`FLUSHDB` 仅 dev 放行（GC41） |
| 上生产前置条件 | **单实例为 MVP 取舍、非终态：** 上生产前至少将 refresh 与「限流 / 计数」拆实例，或为 refresh 实例开启 AOF；并明确 `noeviction` 写满时的降级行为与告警（**告警承载指标：`redis_write_failed_total`，见 §一 指标与告警表**） |

### Kafka topic 与分区键（GC19 附表）

**分区键 = 事件的聚合根 ID**（与 `outbox.aggregate_id` 同源；同一聚合的正常 Outbox 发布顺序由 OB3 的 `created_at ASC, id ASC` 前序认领护栏保证，Kafka 再凭分区键保持已发布消息顺序）：

| topic | 发布方 | 分区键 | 聚合根 | 消费组（`{service}-{purpose}` 的**具体取值清单**） |
| --- | --- | --- | --- | --- |
| `order-events` | order-svc | `order_id` | 订单 | `notify-svc-order`（#4 / #6 / #11 / #12 / #13 / #16 / #17 / #19 / #30）、`product-svc-order`（PR14 ② 行为发券，消费 `order.completed`）、`sourcing-svc-order`（`order.confirmed` 自动生成寻源单 S2 / `order.cancelled` 中止竞价 S17；**与另两组互不共用位点**——三方消费同一 topic、各自独立推进与重试，某组阻塞不影响他组，GC19「同事件不同组」强制要求） |
| `sourcing-events` | sourcing-svc | `sourcing_id` | 寻源单 | `order-svc-sourcing`（EV1 / EV2 推进订单状态）、`notify-svc-sourcing-review`（#22 / #10 评审与选定类）、`notify-svc-sourcing-bid`（#7 / #8 / #33 发布与竞价类） |
| `user-events` | user-svc | `supplier_id`（`user.supplier*` 系列）/ `user_id`（`user.name.changed`） | 供应商 / 用户 | `sourcing-svc-user`（S5 / S22 副本同步）、`notify-svc-user`（#31 / #32）；`user.name.changed` **无消费组**（审计账、无人消费，§2.2 该行消费方为「—」） |
| `payment-events` | payment-svc | `order_id` | 订单（支付结果按订单聚合，便于 order-svc 顺序推进） | `order-svc-payment`（OR4 兜底推进、OR13 ③ 自动退款对账、OR7 退款分支） |
| `coupon-events` | product-svc | `customer_id` | 客户（同一客户的券事件有序） | `notify-svc-coupon`（#25 / #26） |

消费组命名 `{service}-{purpose}`；保留 7 天；`ca-svc` 不接 Kafka（GC19）。**「同事件不同组」是强制要求**：`sourcing.review.started`（方案 SE2）与 `sourcing.supplier.selected`（方案 SE3）各被两个服务消费——order-svc 推进订单状态、notify-svc 推通知，必须分属 `order-svc-sourcing` 与 `notify-svc-sourcing-review` 两组；共用一组会使 N22「推送失败不影响可达性」失效（一方处理异常即阻塞另一方的位点推进），且两侧的重试次数上限不同（OB5 发布侧 10 次 / OB7 消费侧 5 次）会互相干扰。notify-svc 对 `sourcing-events` 因此固定拆为 `notify-svc-sourcing-review`（#22 / #10）与 `notify-svc-sourcing-bid`（#7 / #8 / #33）两组，两组的事件集合互不重叠。**`order-events` 的三方消费同理强制分组**：notify-svc（推 #4 / #6 / #11 / #12 / #13 / #16 / #17 / #19 / #30）、product-svc（PR14 ② 行为发券）、sourcing-svc（生成 / 中止寻源单）分属 `notify-svc-order` / `product-svc-order` / `sourcing-svc-order`，**任一服务不得复用他组名、不得共用位点**（sourcing-svc 若与 notify-svc 共组，#7 / #8 / #33 的解析失败会阻塞寻源单生成）。

### 审计日志汇总（实现约束）

**审计动作清单以本文件为唯一事实源**——各服务件的「审计日志」条目（U11 / PR11 / CA6 / CT7 / PAY14 / S19 / CR8 / OR12 / FF11 / EV10 / N38 / **GW16**）之和即完整清单，**方案 §13.12 仅供对照、不作为实现依据**。与本清单相关的实现侧约束：

- 级别与字段名由 `pkg/logger` 保证：`Audit`=Info、`AuditFailure`=Warn、`AuditWithFields`；字段 `user_id` / `action` / `resource` / `result`（L14–L17）。
- 落盘（L7）：K8s 侧 production 落点 = JSON 单流 stdout → kubelet 落 `/var/log/pods` → Filebeat 采容器日志；本地开发（compose）为 `LOG_DIR` 下 `<svc>_log.json` / `<svc>_audit.json` → Filebeat 采文件；两路均按 `msg` 分流进 ES `logs-audit-*`（365 天）。`trace_id` 由 L12 `LFromContext` 注入。
- 脱敏字段清单见 GC46，统一在 `pkg/logger` 实现。
- **管理端审计查询的响应条目字段清单（本条为 §9.6 `GET /api/v1/admin/audit-logs` 响应字段唯一权威源，gateway 代理只透传这些字段）：`timestamp`（ISO 8601 UTC，FE11）/ `service` / `user_id`（无 UUID 场景按 L26 传 `Pseudonymize` 伪匿名标识）/ `action`（L18）/ `resource`（L20 `{type}:{id}`，原样展示、不解析）/ `result`（L19）/ `trace_id`（L12）**——审计日志**只读，不提供修改 / 删除**；查询参数白名单见 GW5，分页遵守 GC23。
- 方案表未列、由本文件各节新增且实现须覆盖的审计动作（**非仅一项**）：order-svc `auto_refund_after_cancel`（OR13 ③）/ `auto_refund_after_completed`（FF9 / OR20 ③）/ `auto_cancel_stuck`（EV8）/ `manual_finish` / `ops_replay`（OR20）/ `order_staff_assigned`（OR15）；user-svc `sales_assign`（U8）/ `login_locked`（U5）/ `password_reset`（U6）/ `employee_password_reset`（U18b）/ `supplier_enabled`（U20）/ `reissue_cert`（U21）；product-svc `issue_coupon`（PR15）/ `presign`（GC29a）——**上列动作与各服务件的「审计日志」条目（见本节首段编号清单）一并实现即完整覆盖；不得再向方案文档追溯清单**。
- ca-svc **合同模块**只审计渲染 / 验签（含 `hash_mismatch`）/ 作废，**无「签名叠加」审计项**（PDF 在浏览器端生成）；**证书模块审计动作（`issue_cert` / `verify_cert` / `revoke_cert`，CA6）见 L18 表，不得因本条「只审计」表述漏落**。

### gRPC 弹性策略汇总（逐路径配置权威源）

各服务节（§4.1–§4.8、§5.2）的拦截器链装配须与本表一致；**可重试一律按方法标记 `grpcx.WithRetryable(ctx)`**，链上有 Retry 拦截器但调用未标记则不重试。

| 下游 | 调用方 | 熔断 | 重试 | 超时 |
| ------ | -------- | ------ | ------ | ------ |
| payment-svc | order-svc | **不设** | **仅 `QueryPayment` 可重试 2 次**；`CreatePayment` / `ConfirmPay` / `Refund` / `ClosePayment` **永不**标记 `grpcx.WithRetryable`（超时改走幂等键查询；**`ClosePayment` 命中 PAY12 的在飞 `Aborted` 后的「稍后重试」由 order-svc 业务层编排承担（OR7）、非拦截器自动重试**） | 默认 3s；同一物理连接、同一 G14 标准链经 `ClientChainOpt.MethodTimeouts` 将完整方法 `/ceramic_trade.payment.v1.PaymentService/CreatePayment` 与 `/ceramic_trade.payment.v1.PaymentService/ConfirmPay` 覆盖为 5s，其余方法仍 3s（G1 / G14；不得另建物理连接或经 ctx 运行期延长，G2 的 min 语义保留更短父 deadline） |
| ca-svc（合同路径） | order-svc | 独立实例 | `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus` 均可重试，最多 2 次（`ContractRender` **以 `order_id` 幂等、重入不覆盖既有 `content` 与 `document_hash`**，故首次渲染虽写 `contracts` 行仍可安全重试，CT2 / CT4） | 5s |
| product-svc（券路径） | order-svc | **不设** | `ValidateCoupon` / `QueryCouponOperation`（只读）可重试 2 次；`RedeemCoupon` + `RollbackCoupon` **永不**（超时改走幂等查询） | 3s |
| product-svc（价格路径） | order-svc | **不设** | `GetSku` / `GetProductPrice` 可重试 2 次（CR2 ② 下单快照与实时价两个调用——**下单快照调用为 `GetSku`**（§2.1 / PR9 / CR2 ② 三处一致，原表误写 `GetProduct` 已按此更正；`GetProduct` 为 SPU 详情、当前无登记调用方，不在本表） | 3s |
| user-svc | order-svc | **不设** | `GetUser` 可重试 2 次 | 3s |
| user-svc | product-svc | **不设** | `GetUser` / `ListUserIDsByRole` / `ListUsersByIDs` 均可重试 2 次（只读，PR3 / PR14 / PR15） | 3s |
| ca-svc（证书路径） | user-svc | 无（永不盲重试，不熔断） | `IssueCertificate` + `RevokeCertificate` **永不**（吊销超时改走 `GetCertificate`（CA10）查询；签发超时注册失败重试，孤儿证书为已接受风险）；`GetCertificate` / `VerifySignature`（只读）可重试 2 次（调用前标记 `grpcx.WithRetryable(ctx)`） | 3s |
| user-svc | notify-svc | 独立实例 | `GetUser` / `ListUserIDsByRole` / `ListUsersByIDs` 可重试 2 次（只读） | 3s |
| 5 个 `Get*Stats` 接口 | gateway | 各服务独立实例（GW8 部分降级依赖） | 可重试 2 次（只读） | 3s |

计入熔断的 gRPC 状态码：`Unavailable` / `DeadlineExceeded` / `ResourceExhausted` / `Aborted`；不计入：`InvalidArgument` / `NotFound` / `PermissionDenied` / `FailedPrecondition`（口径同方案 §11.4）。

> **ca-svc 合同模块的 gRPC 方法已写入 `proto/ca/v1/ca.proto`**（ST4：与证书模块同包双 service——`CertificateService` + `ContractService`）。按方案 §5.2 / §11.4，合同路径方法名为 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`（只读，OR4 签章校验用；**方法名以本条为准，`RenderContract` / `CoordinateSignature` 不得使用**）。

### 必测场景清单（GC32 的强制项）

| 场景 | 断言 |
| ------ | ------ |
| 支付事件丢失 | 轮询 `QueryPayment` 兜底推进到目标状态；乐观锁版本拒绝重复推进（PAY11 / OR14） |
| 事件重复 / 乱序投递 | `processed_events` 去重；重复 `payment.succeeded` 只推进一次（OB7 / GC16） |
| 支付失败后重开 | 本地 `FAILED` 也先 `QueryPayment`；权威 `IN_PROGRESS` 拒绝重开，权威 `FAILED` 才按台账取 `seq+1` 生成新 `biz_no` → 新建支付单；达 5 张上限返回 `FailedPrecondition`（PAY17 / OR20） |
| **幂等键不得派生新单** | 同一 `biz_no` 连续两次 `CreatePayment`（含上一张已 `CLOSED` / `FAILED` 的情形）→ `transactions` 仍只有一行，返回该行当前状态，**不产生第二张支付单**（PAY5 ② / PAY17） |
| **活连接 seq 跳号自愈** | 订阅闪断致跳号（WS 未断开、无重连）→ 客户端按 `last_seq` 主动补拉，缺口补齐后按序回放，无消息永久丢失（N24 ②）；**永久空洞（取号后未落库，N27）在 30s 等待上限后被跳过，实时消息不再被阻塞（N24 ②）** |
| **会话已读位点单调且有上界** | 并发上报较小 `last_read_seq` 不得回退位点；上报后 `GET /api/v1/conversations/unread-count` 归零（N42 / N36）；提交值大于当前 `last_seq`（含极大值）→ 400 且不写任何 participant 位点 |
| **寻源邀约快照不随标签变动** | 寻源单生成后修改 / 删除供应商标签或禁用账号 → 该寻源单的可见范围与 #8 收件人不变（`sourcing_invitations` 为准）；新寻源单才生效（S1 / S4） |
| **质量等级匹配** | 寻源单要求 SGS(1) → 相关材质行 `quality_standard` 为 0(NONE) 的供应商**不匹配**；含两个材质且其中之一仅 0 的供应商**整体不匹配**（取最低，S4 ③）；要求 NONE(0) 时全部有标签供应商匹配 |
| **质量等级价格** | `GetProductPrice` 按 `quality_standard` 返回 `ROUND(base_price × 区域系数 × 质量系数, 2)`；0→×0.95、1→×1.00、2→×1.05、3→×1.10、4→×1.15、5→×1.20；缺省（未传）按 SGS(1) 处理；**order-svc 不自行乘系数、前端不持有系数表**（PR23 / GC26） |
| **质量等级切换不落单** | 客户改质量等级后以旧 `snapshot_price` 提交 → 返回 `price_mismatch` + 最新价，`orders` 无新行、`Idempotency-Key` 未被消耗；以同一键重提（携新快照价）→ 成单且 `orders.quality_standard` = 所选值（CR2 / CR3 / OR16） |
| **取消与付款竞态** | 订单已 `CANCELLED` 时收到 `payment.succeeded` → 自动全额退款、不推进状态；**`QueryPayment` 返回 `IN_PROGRESS`（`pay:idem:{biz_no}:CONFIRM` 占位为 PENDING）时取消被拒**（方案 §四）（OR7 / OR13） |
| 关单与付款竞态 | 支付单已 `SUCCESS` 时 `ClosePayment` 的 CAS 返回 affected rows = 0 → 回读转 `Refund`，不得把 `SUCCESS` 覆盖为 `CLOSED`（PAY12） |
| 退款双路径去重 | 取消编排退款与 `auto_refund_after_cancel` 并发 → `refunds` 只落一行（`{biz_no}-REFUND-CANCEL`），不产生第二笔退款（PAY7 / OR13） |
| 人工完结竞态退款去重 | 完结后首次发现 BALANCE `SUCCESS` 与事件重放并发 → 只落一行 `{biz_no}-REFUND-COMPLETED`，审计 `auto_refund_after_completed`、指标只递增一次；失败补偿 action=`refund_after_completed` 且不重入取消编排（FF9 / OR13 / OR20 / PAY7） |
| 重开超限台账清理 | 第 6 张单被 payment-svc 以累计上限拒绝 → 删除本地预插空号行，`payment_count` 仍为 5；后续重开不再命中该幻影行（O1 / PAY17 / §9.3） |
| **重开后旧单不可再付款** | `FAILED` 单重开（seq+1）后，旧单 `ConfirmPay` 返回 `FailedPrecondition`（非最新 seq）；**另注入「旧 FAILED 单已过最新 seq 前置检查后并发重开」：ConfirmPay 与 CreatePayment 经同一最新行行锁线性化，最终最多一张单 SUCCESS**；旧单若已 `SUCCESS`，取消编排经全量台账遍历仍可退款（PAY6 / PAY16 / PAY17 / O1 / OR7） |
| 订单号 DB 降级首日 | Redis 不可用且当日 `order_seq` 无行 → 首插得 `seq=1`；并发与既有行递增均不重号，撞历史 `orders.order_no` 时同连接续增直至未占用（OR18 / O1） |
| 取消补偿成功续跑 | 首次退款 / 回滚 / 作废失败 → worker 重入幂等取消编排，全部下游完成后订单终态与取消 Outbox 同事务提交，补偿行置 `SUCCEEDED`；不得只退款而订单停留原状态（OR7 / OR8 / OR13） |
| 取消声明阻断并发推进 | 分别在 QC_PASSED 取消与提单落库、SUPPLIER_SELECTED 取消与生产开始并发时注入：先提交取消声明者使另一写路径 409；取消方即使下游已补偿也不得以旧 version 覆盖新推进，最终不得出现 SHIPPED 且合同已作废（OR7 / OR8 / OR14 / FF1 / FF8） |
| 券核销瞬态恢复 | `RedeemCoupon` 返回 `Aborted` / 超时 → 不立即退款取消，经 `QueryCouponOperation` 裁决并由 OB7 重试；业务 `RedeemResult` 失败才进入 OR13 取消补偿（OR4 / PR17 / PR18） |
| 查单与迟到支付事件 | 查单先推进 CONFIRMED / COMPLETED 后，首次事件迟到仍幂等成功，不重复核销、推进或发通知；人工完结遇 BALANCE `IN_PROGRESS` 必须拒绝，完结后 `ConfirmPay` 被订单状态门禁拒绝（OR4 / FF9 / OR20） |
| 空号支付台账调和 | 预插后受理结果未知的 `payment_no IS NULL` 行，查单 / 取消 / latest 均按原 `biz_no` 查询并回填，不能漏掉上游已受理或已付款单；确定性拒绝（含 5 张上限）必须删除空号行（O1 / OR4 / OR7 / §9.3） |
| 人工完结与新付款竞态 | CAS 前无在飞扣款、CAS 后出现首笔 BALANCE `SUCCESS` → 事件与提交后查单均全额退款，不发生线下 + 线上双重结算；查单推进已回写 `SUCCESS` 的迟到重复事件仍幂等忽略；**台账 SUCCESS 与订单 CAS 必须同事务，CAS 落败不得提交台账标记**（OR20 / FF9） |
| 高折扣多行金额溢出 | 多行各自金额及净额均未溢出、但 Σ 原价或 `coupon_amount` 超出 `DECIMAL(12,2)` / `Money` 上限 → 落库前 400，不产生订单（CR2） |
| 出运登记中间态重放 | 首次 `shipment` 成功但尚未 `/bl`：同内容重放返回既有行、无重复写；异内容 409；已 `SHIPPED` 重放仍 409 且不发事件（FF7 / §9.3） |
| 签章补推进前崩溃 | `contract_signed_at` 与 #6 已提交、补推进前崩溃后重试签章：不得重写或重发 #6，但须继续已付款补推进至 CONFIRMED / SOURCING（CR5 / OR4 / OR6） |
| 质检去重指纹与并发 | 同键不同 `result` / `rework_reason` → 409；并发提交完全相同的首次质检 → 仅一行 `qc_reports` 与一条 #13，锁等待后重读者幂等返回（FF5 / FF6） |
| 密钥轮换后会话存活 | `JWT_SECRET` 轮换（prev 保留 ≥15min）后，轮换前签发的 token 仍可正常刷新，已登录会话不被强制下线（J12） |
| 合同本地判据自愈 | ca-svc 已签但 order-svc 未落 `contract_signed_at` → 客户端以 `order_id` 幂等重试签章端点后判据补齐，订单可推进 `CONFIRMED`（OR4 / CT8 / EV8） |
| Outbox worker 多副本 | 原子认领（`claim`）下无重复投递、无漏投；**同一聚合前序未发布 / 退避 / 认领 TTL 期间后续不得投递，前序发布或移入死信删除后按 `created_at,id` 放行，同毫秒按 id 决胜，不同聚合可并行**（OB3 / EV6） |
| 消费端重试与死信 | 5 次耗尽写 `consumer_dead_letter`，不阻塞后续消息（OB7 / GC16） |
| CRL 四段判定 | Redis 集合为空 → 第 3 段 MySQL 拒绝；Redis 不可用 → 继续第 3 段；MySQL 不可用 → `Unavailable`；**不存在的 `cert_id` → `FailedPrecondition`（`certificate not found`），熔断计数不变、不触发重试**（CA3） |
| 签章哈希比对 | `document_hash` 不一致 → `InvalidArgument` + `hash_mismatch` 审计，不落库（CT3） |
| **竞价排序与选定** | 价格 65 / 交期 35；同分稳定排序；**有效报价 < 3（含 0）不排序、转 `UNDER_REVIEW` 且 `top3=[]`**（无 `/0.9` 归一化分支）（S8 / S9） |
| Saga 补偿重试 | 10 次耗尽置 `status=FAILED` 并进入"待人工处理"（OR13 / OR20） |
| 直传回流校验 | 超限或 MIME 不符 → `DeleteObject` + 拒绝入库 + `upload_rejected_total`（GC29 / GC29a） |
| 未回流媒体清理 | 24h 未回流登记行先 CAS 认领，再 `DeleteObject`、成功后删行；对象删除失败保留行待下轮；认领后回流被拒，崩溃认领 5min 后可重试；另覆盖「CAS 前无在飞、提交后复查为 IN_PROGRESS / 查询失败」：写 `refund_after_completed` 持久调和任务，后续转为 SUCCESS 且事件丢失时仍由 worker 退款（§9.3 / OR13 / OR20） |
| refresh token 复用 | `used_at` 60s 内复用 → **返回 `replaced_by` 指向的同一 token（新响应的 token 值与上次 rotation 完全一致，不产生第三条）**；超 60s → `RevokeAll` + `refresh_token_reuse_total`；`replaced_by` 缺失时降级新发 + WARN（J9 / U24） |
| **PoP 校验** | `pop_signature` 无效或公钥模长 < 2048 → 拒绝签发（PoP 消息 = `email ‖ public_key_pem ‖ nonce`，**不含 `user_id`**）；服务端验签 digest = `SHA256(SHA256(PoP 消息))`（双重哈希，同 CT3）；请求缺 `nonce_id` → 400（U2） |
| **N5 角色限定回归** | 销售与供应商 WS 建连不被「无绑定销售拒绝」逻辑误拒——该逻辑仅 `role=customer` 执行（N5）；客户无绑定销售仍被拒绝且不产生会话行（N42） |
| **#10 未中标集合口径** | 选定后 `sourcing_invitations` 邀约全集 − 中标者均收 #10（含被邀约未报价供应商）；集合不得缩小为「已报价 − 中标者」（S16） |
| **券并发发放不超发** | 并发发放同一券模板（`quota` 余量不足）→ 同一事务内**先 `SELECT id FROM coupon_templates … FOR UPDATE` 建立串行点**，再 `COUNT(*)` 配额校验（按 `coupon_instances.template_id` 计数；禁止对聚合结果 `FOR UPDATE`，见 PR14），超限者跳过发放 + WARN + 审计 `result=quota_exceeded`；该模板已发行量不超过 `quota`（PR14） |
| **券核销并发抢用** | 两订单并发核销同一券 → `coupon:lock:{order_id}`（TTL 5s，与 `coupon:idem:*` 24h 是两个 key）+ 行锁保证仅一单成功；失败方走补偿链（退定金 + `VoidContract` + 取消订单）；先断言仅一单 SUCCESS、另一单 ALREADY_USED 且券为 `used`，成功单随后回滚后券恢复 `unused` 并可供后续核销（PR17 / OR4 / OR13） |
| **日序号并发不重号** | 同日并发下单 → `order_no` 同日单调递增且无重号；Redis 不可用时降级 DB 序号表（唯一索引冲突重取）仍不重号；幂等重试命中既有订单直接返回原 `order_no`、不重新取号（OR18） |
| **审核并发双防线** | 对同一 `pending_review` 供应商并发两次审核 → 事务外读与事务内条件更新（`WHERE status='pending_review'`）各拦一次，仅一次生效、另一路 409，且只发一次审核事件（U20） |
| **寻源截止判定单次执行** | 多副本同时到截止点 → leader 锁（`lock:cron-leader-sourcing`，GC28）保证截止判定 + S8 排序 + 转 `UNDER_REVIEW` 只在一次 leader 执行内完成，无重复排序、无重复事件；排序失败保持 `OPEN` 待下次执行重试（S7） |
| **会话并发创建冲突转读** | 同一 `customer_id` 并发首条消息 → `customer_id` 唯一索引冲突转读，只产生一行会话（N42：会话在首条消息时创建） |

### 环境变量全表（GC43）

| 变量 | 归属 | 默认值 | Secret |
| ------ | ------ | -------- | -------- |
| `ENV` | **已作废（R540-3）**——代码 0 处读取；环境标识由 helm `environment`（模板硬门）与 `GIN_MODE` 承载 | — | 否 |
| `LOG_LEVEL` | 全部 | `info` | 否。**可逐服务覆盖：** K8s = `values` 的 `services.<name>.logLevel`（`deployments.yaml:102-105`，`values-dev.yaml:80` 已用于 payment-svc）；本地 = compose `environment` 或 `services/<name>/.env`（后者优先级高于全局 `.env`） |
| `LOG_MODE` | 全部 | `production`（K8s：JSON 单流 stdout；本地 compose 显式设 `development` 走文件落点） | 否 |
| `LOG_DIR` | **仅本地开发（compose）** | `./logs`；K8s 不注入——production 落点 = stdout，**若在 `LOG_MODE=production` 下注入该键，`pkg/logger` 初始化直接 fail-fast（error / `MustNewFromEnv` panic，见 L7），不是「被静默忽略」**，故集群模板一律不得下发 | 否 |
| `LOG_MAX_SIZE_MB` / `LOG_MAX_BACKUPS` / `LOG_MAX_AGE_DAYS`（及 `LOG_AUDIT_MAX_*`） | **仅本地开发（compose）**：`pkg/logger` lumberjack，仅 development 文件落点生效（取值范围见 L6） | `100` / `10` / `30`（审计侧 `100` / `100` / `365`） | 否 |
| `AUDIT_PSEUDO_PEPPER` | **审计 user_id 伪匿名 HMAC pepper（L26）**：需要邮箱伪匿名进审计的服务（user-svc）注入；未设置时 `Pseudonymize` 回退 `MaskEmail` + WARN 一次 | 空 | 否（生产应显式注入） |
| `HTTP_PORT` | 全部 8 服务 | gateway 8080 / user-svc 8081 / product-svc 8082 / order-svc 8083 / sourcing-svc 8084 / notify-svc 8089 / payment-svc 8085 / ca-svc 8086（**8 个端口唯一登记处**，同 §九 各小节标题与 GC52 抓取目标；**纯 gRPC 服务同用该键注入 gRPC 监听端口**：payment 8085 / ca 8086，不另设 `GRPC_PORT`） | 否 |
| `METRICS_PORT` | **独立指标端口**：user-svc `9081`（`:8081` 为 REST+gRPC h2c 混合端口，指标独立暴露）+ 纯 gRPC 服务 payment `9085` / ca `9086`——三者均 = `HTTP_PORT` + 1000 | — | 否 |
| `ADMIN_PORT` | gateway 探针 / admin 独立监听端口（GW17；`/health` / `/ready` 仅注册于此，不随 ClusterIP Service 暴露） | `9080`（Helm `services.gateway.adminPort`） | 否 |
| `JWT_SECRET` / `JWT_SECRET_PREV` | gateway、notify-svc 与全部业务服务（**除 ca-svc**：纯 gRPC 被调方不验签、无消费点，已从 GC43-B 与 helm 注入清单移除，CA8 / C11） | 无（≥32B base64）/ 空 | 是 |
| `SSR_COOKIE_KEY` | gateway | 无，必填（≥32B base64，HMAC 签名 SSR 会话 cookie，GC55） | 是 |
| `MYSQL_HOST` / `MYSQL_PORT` / `DB_NAME` | 6 个持库服务 | `localhost` / `3306` / 各自库名（`user_db` / `product_db` / `order_db` / `sourcing_db` / `payment_db` / `ca_db`；K8s 由 deployments.yaml 逐服务注入） | 否 |
| `MYSQL_USER` / `MYSQL_PASSWORD` | 同上（每服务独立账号） | 无 | 是 |
| `REDIS_ADDR` / `REDIS_PASSWORD` / `REDIS_USERNAME` | 使用 Redis 的 8 个服务 | `localhost:6379` / 无 / 本服务在 GC17 附表 B 的账号名（`user` / `ca` / `payment` / `product` / `sourcing` / `order` / `gateway` / `notify`） | 否 / 是 / 否 |
| `KAFKA_BROKERS` | 6 个 Kafka 客户端服务（ca-svc 与 gateway 不接） | `localhost:9094`（容器内 `kafka:9092`） | 否 |
| `KAFKA_TOPIC_ORDER` / `_SOURCING` / `_USER` / `_PAYMENT` / `_COUPON` | **对应发布与消费服务**（逐服务注入清单 = helm values `services.<name>.kafkaTopics`，与各 `services/<svc>/.env.example` 同集合：user=`user` / product=`coupon,order` / order=`order,sourcing,payment` / sourcing=`sourcing,order,user` / payment=`payment` / notify=`order,sourcing,user,coupon`；**`payment-events` 仅 payment-svc 发布、order-svc 消费，notify-svc 不消费**，PAY13 / GC19 附表） | 无（必须逐服务注入非空值；标准值仅由 `.env.example` / Helm 提供，代码不得设字面量默认） | 否 |
| `MONGO_URI` | notify-svc | `mongodb://localhost:27017/notify_db`（**库名取自 URI 本身、为唯一来源**——`MONGO_DATABASE` 仅容器初始化建库、不注入业务 Pod，应用不读；2026-11-27 登记：原默认值缺库名，按其启动即失败） | 是 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_FROM` | user-svc（OTP）、notify-svc（业务邮件） | `localhost` / `1025` / `noreply@ceramic.local` | 否 |
| `SMTP_USERNAME` / `SMTP_PASSWORD` | 同上 | 无 | 是 |
| `S3_ENDPOINT` / `S3_PUBLIC_ENDPOINT` / `S3_REGION` | product-svc、order-svc | `localhost:9000`（**host:port，SDK 侧补 scheme**）/ `http://localhost:9000`（**完整 URL，用于预签名与 product-svc 公开媒体 URL 拼接；gateway / 前端不直接消费**；生产 `https://s3.<domain>`）/ `us-east-1` | 否 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` / `S3_BUCKET_PREFIX` | 同上 | 无 / 无 / 空 | 是 / 是 / 否 |
| `CORS_ORIGINS` | gateway | 空（生产必须显式列表） | 否 |
| `SOURCING_QUOTE_WINDOW_HOURS` | sourcing-svc + **order-svc**（EV8 ② 卡单阈值「报价窗口 + 24h」的同值来源，改值须两侧同步注入）。**服务专属校验：缺省=72；显式配置必须为正整数，0 / 负数 / 非整数均启动失败；本键仍为可选项，不加入 GC43-B 必填清单** | `72` | 否 |
| `WS_MAX_CONNECTIONS` | notify-svc（单实例 WS 连接上限，N10） | `1000` | 否 |
| `SHUTDOWN_GRACE` | 全部 8 服务 | `25s` | 否 |
| `OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE` | 3 个 Outbox 服务（order-svc / user-svc / sourcing-svc）的 worker 轮询间隔与批量（OB3「配置注入」的落点） | `5s` / `100` | 否 |
| `TRUSTED_PROXY_CIDRS` | **order-svc / user-svc** 的受信 gateway 来源网段（分别用于签章 `client_ip` / 登录限流 IP，GW2 / CT4 / U5；逗号分隔 IPv4 / IPv6 CIDR；仅这些对端可使用单 IP XFF，空列表不信任代理）。Helm 经 `services.<name>.trustedProxyCIDRs` 逐服务 `env` 注入，不进共享 configmap；staging / prod 必须覆盖为 gateway 实际来源网段 | `127.0.0.1/32,::1/128` | 否 |
| `PAYMENT_HMAC_KEY` | payment-svc | 无，必填（**原始字符串字节 ≥32B，不作 base64 解码**；空串或长度不足均启动失败，PAY2） | 是 |
| `CA_MASTER_KEY` | ca-svc | 无，必填（≥32B base64，AES-256-GCM 加密 CA 根私钥） | 是 |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | 全部 | `localhost:4318` | 否 |
| `ES_URL` / `ES_API_KEY` / `ES_WRITER_API_KEY` | gateway **只读**（GW5 审计查询）/ Filebeat **只写**（E4） | `http://localhost:9200` / 无 / 无 | 否 / 是（生产必填） / 是（生产必填） |
| `RATELIMIT_IP_RPS` / `RATELIMIT_ROLE_RPS_<ROLE>` | gateway | 见 GW3a / GW3b | 否 |
| `USER_SVC_ADDR` / `PRODUCT_SVC_ADDR` / `ORDER_SVC_ADDR` / `SOURCING_SVC_ADDR` / `NOTIFY_SVC_ADDR` | gateway（REST 反向代理与 SSR 取数目标，方案 §2.2） | `user-svc:8081` / `product-svc:8082` / `order-svc:8083` / `sourcing-svc:8084` / `notify-svc:8089` | 否 |
| `<下游>_SVC_GRPC_ADDR`（如 `PAYMENT_SVC_GRPC_ADDR` / `CA_SVC_GRPC_ADDR` / `PRODUCT_SVC_GRPC_ADDR` / `USER_SVC_GRPC_ADDR`） | 各 gRPC 调用方（order-svc / user-svc / **product-svc（使用 `USER_SVC_GRPC_ADDR`，PR3 / PR14 / PR15）** / notify-svc / gateway），见 §2.5 与 §4.7 连接管理 | `payment-svc:8085` 等；K8s 用 `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` | 否 |
| `DEFAULT_REGION_ID` | product-svc（未登录 / 无区域时的展示价区域，PR4） | `1` | 否 |
| `MIGRATION_EXPECTED_VERSION` | 6 个持库服务 Pod 的 `wait-for-migrations` init container（DP3a 就绪门；由 helm values `migration.expectedVersions.<服务名>` 注入，值 = 该服务 `helm/migrations/<svc>/` 的最大序号，为 0 时该服务不渲染 init container） | 无，必填 | 否 |
| `BOOTSTRAP_ADMIN_EMAIL` / `_PASSWORD` / `_NAME` / `_EMPLOYEE_NO` / `_REGION_ID` / `_COUNTRY` / `_LANGUAGE` | user-svc `cmd/seedadmin` 独立二进制（U18） | 无，7 项必填 | 是 |

**附表 GC43-A：部署注入的身份与运行模式变量**（由 compose / helm 注入；变量名以本表为唯一源）

| 变量 | 归属 | 默认值 | 说明 |
|------|------|--------|------|
| `SERVICE_NAME` | 全部 8 服务 | 服务目录名（`gateway` / `user-svc` / `product-svc` / `order-svc` / `sourcing-svc` / `payment-svc` / `ca-svc` / `notify-svc`） | 日志 / 指标 / 追踪的 `service.name` 标签（GC46 / GC52 / pkg/otelx）；**与 §2.5 的 gRPC 调用方标识头不是一回事，禁止互相替代** |
| `GIN_MODE` | 6 个 REST 服务（gateway / user-svc / product-svc / order-svc / sourcing-svc / notify-svc；纯 gRPC 服务不适用） | `release`（本地 `debug`） | 仅影响 Gin 自身调试输出；**禁止作为业务分支判据** |
| `BOOTSTRAP_ADMIN_EMAIL` | user-svc 一次性 Job `user-svc-seedadmin`（U18a / DP3） | 空（**必须注入**） | 首个 senior_admin 的登录邮箱；空值即 fail-fast 非零退出 |
| `BOOTSTRAP_ADMIN_PASSWORD` | 同上 | 空（**必须注入**） | 初始口令（强度同 U25），仅落 argon2id hash；响应与日志一律不返回明文 |
| `BOOTSTRAP_ADMIN_NAME` | 同上 | 空（**必须注入**） | 员工姓名（≤128，同 `users.name`） |
| `BOOTSTRAP_ADMIN_EMPLOYEE_NO` | 同上 | 空（**必须注入**） | 工号（UNIQUE，同 U1 `users.employee_no`） |
| `BOOTSTRAP_ADMIN_REGION_ID` | 同上 | 空（**必须注入**） | 区域 ID（1–9，校验同注册常量表，U1 `regions`） |
| `BOOTSTRAP_ADMIN_COUNTRY` | 同上 | 空（**必须注入**） | 国家 ISO 3166-1 alpha-2（校验同注册） |
| `BOOTSTRAP_ADMIN_LANGUAGE` | 同上 | 空（**必须注入**） | 语言（13 种白名单，LO3；`users.language` NOT NULL 无默认值，U1） |

**地址类变量命名口径（防别名、防第二事实源）：** 一律使用本表规范名——Redis 用 `REDIS_ADDR`（**禁止 `REDIS_HOST`**）、Mongo 用 `MONGO_URI`（**禁止 `MONGO_HOST`**）、ca-svc 用 `CA_SVC_GRPC_ADDR`（**禁止 `CA_ADDRESS`**），其余下游一律 `<下游>_SVC_GRPC_ADDR`。部署清单（`docker-compose*.yml` / `helm/**`）出现上述别名即视为部署缺陷，对齐阶段一并修正。

**附表 GC43-B：各服务启动必需配置键**（`pkg/config.Validate` 的入参来源，`requirements.md` §3.2 C8 的落地清单；**唯一事实源，各服务 `cmd/config.go` 不得自行硬编码一份**）

| 服务 | `Validate` 必需键（嵌套路径） | 服务专属必填密钥（env 名，不进 `BaseConfig`） |
| --- | --- | --- |
| gateway | `redis.addr`、`jwt.secret` | `SSR_COOKIE_KEY`（`GC43` 必填） |
| user-svc | 5 个 `mysql.*` 键、`redis.addr`、`jwt.secret`、`kafka.brokers` | — |
| product-svc | 5 个 `mysql.*` 键、`redis.addr`、`jwt.secret`、`kafka.brokers`、`s3.endpoint` / `s3.access_key` / `s3.secret_key` | — |
| order-svc | 5 个 `mysql.*` 键、`redis.addr`、`jwt.secret`、`kafka.brokers`、`s3.endpoint` / `s3.access_key` / `s3.secret_key` | — |
| sourcing-svc | 5 个 `mysql.*` 键、`redis.addr`、`jwt.secret`、`kafka.brokers` | — |
| payment-svc | 5 个 `mysql.*` 键、`redis.addr`、`jwt.secret`、`kafka.brokers` | `PAYMENT_HMAC_KEY`（`GC43` 必填；原始字符串字节 ≥32B，不作 base64 解码） |
| ca-svc | 5 个 `mysql.*` 键、`redis.addr`（**不校 `jwt.secret`**：ca-svc 为纯 gRPC 被调方、身份仅 §2.5 `x-caller-service` 声明式白名单（CA8），包内 0 处验签消费点，强制注入即违 C11「注入而不消费即视为缺陷」（2026-10-15 从本行移除 `jwt.secret`，同步 helm `secrets.yaml` 与 `cmd/config.go`）。**不接 Kafka**：`GC43` 登记 ca-svc 与 gateway 不接 `KAFKA_BROKERS`） | `CA_MASTER_KEY`（`GC43` 必填，AES-256-GCM 32B base64） |
| notify-svc | `redis.addr`、`jwt.secret`、`kafka.brokers`、`mongodb.uri`（**无 `mysql.*` 键**：本服务无 MySQL，N16 / GC20；2026-11-24 校正，原行误列 5 个 mysql 键致启动 Validate 必失败） | — |

**「5 个 `mysql.*` 键」展开：** `mysql.host` / `mysql.port` / `mysql.user` / `mysql.password` / `mysql.name`（`DB_NAME` 经 `mysql.name` 承载，C5）。**清单外的键不得加入 `Validate`**（如 `s3.bucket_prefix` / `s3.public_endpoint` / `redis.password` 有合法空值——本地无 `requirepass` 可留空，GC41 生产才设）；**清单内的键缺失或为空串一律启动失败**（C8「空串即缺失」），由 §3.2 C4 的 `Validate` 在 config 装载后立即执行。服务专属必填密钥那一列同样纳入各自 `Validate` 的等价校验（`loadSvcConfig` 内自校验），**空值不得经 base64 解码等步骤静默放行**（C8）。

### 指标与告警（GC52）
**既有指标（归属澄清，2026-10-15 校正：** `ca_signature_verifications_total` / `ca_crl_fallback_total` / `ca_certificates_issued_total` / `ca_certificates_revoked_total` 四项**不由 `pkg/` 提供**，实现落点为 `services/ca-svc/internal/certificate/metrics.go`；递增点与 `ca_signature_verifications_total{result}` 的标签取值集合以 CA2 / CA3 / CA4 各行登记为准（`result` ∈ `success` / `rejected` / `signature_invalid` / `failed`），其他服务不得自定同名指标。**余下指标均由 `pkg/` 已实现、直接复用**）：** `ca_signature_verifications_total{result}`、`ca_crl_fallback_total`、`ca_certificates_issued_total` / `ca_certificates_revoked_total`、`grpc_circuit_breaker_state{service,state}`（`state ∈ {closed, open, half_open}`，**Value 为 0/1——当前状态为 1**；**`state="open"` 持续 5min → 告警**）、`grpc_retry_attempts_total{service,method}`、`outbox_published_total{topic,event_type}` / `outbox_publish_errors_total{topic,event_type}`、`outbox_pending_count{topic}`、`outbox_poll_duration_seconds{topic}`、`outbox_dead_letter_total{topic,event_type}` / `outbox_dead_letter_errors_total{topic,event_type}`、`kafka_dlq_total{consumer_group,topic}`（**本项目无 Kafka DLQ topic**——死信一律落库表 `outbox_dead_letter` / `consumer_dead_letter`（OB5 / OB7 / EV7），故本指标**不表示 Kafka DLQ topic 投递**：计「消费端重试耗尽、写入 `consumer_dead_letter`」的次数，**MySQL 侧**由 `pkg/outbox` 的 `Process` 在 `consumer_dead_letter` **落盘成功后**递增；**notify-svc 的 MongoDB 等效实现**（OB7 / N37，自实现于自身 `internal/`）复用 `pkg/outbox.NewConsumerMetrics`、在消费死信集合**落盘成功后**同款递增（已废弃的 `ProcessedEvents.Retry` 不含落库、**不递增**本指标——否则 DLQ 写失败时指标已增会把告警误导为「已死信」），**应设告警**）、`refresh_token_reuse_total`、`user_ca_compensation_failure_total`。

| 新增指标 | 类型 | 标签 | 告警阈值 |
| --- | --- | --- | --- |
| `order_saga_compensation_failure_total` | Counter | `action`（取值仅 `cancel_pending` / `cancel_before_production` / `cancel_in_production` / `refund_after_cancel` / `refund_after_completed`，O1 / OR13） | > 0 → 告警（进"待人工处理"） |
| `payment_reopen_exhausted_total` | Counter | `payment_type` | > 0 → 告警 |
| `payment_succeeded_after_cancel_total` | Counter | — | > 0 → 告警（取消后自动退款已触发） |
| `payment_succeeded_after_completed_total` | Counter | — | > 0 → 告警（人工完结竞态新付款的自动退款已触发） |
| `auth_revocation_check_unavailable_total` | Counter | — | > 0 持续 5min → 告警 |
| `sourcing_ranking_failed_total` | Counter | — | > 0 持续 10min → 告警 |
| `order_stuck_count` | Gauge | `status` | > 0 → 告警（`PENDING` 48h / `SOURCING` = 报价窗口 + 24h（默认 96h）/ `SOURCING_REVIEW` 24h / `SHIPPED` 30d；**Gauge 不用 `_total` 后缀**，避免被误套 `rate()`） |
| `upload_rejected_total` | Counter | `reason` | > 10 / 5min → 告警（**处置：排查前端预校验与 MIME / 大小声明（GC29 / GC39），确认回流校验是否被绕过**） |
| `upload_presign_rejected_total` | Counter | `reason` | > 10 / 5min → 告警（GC29a 预签名限流命中；**处置：核对客户端是否排队串行化上传（CL46 / AD30 / SP19）及限流配置（并发上限 5 / 日上限 50）**） |
| `notify_email_attachment_failed_total` | Counter | `reason` | > 0 → 告警（N20 邮件附件下载失败，含 `url_expired` / `download_failed`） |
| `redis_write_failed_total` | Counter | `op`（取值域见 GC28 ⑤：锁操作仅 Redis 命令报错 / 超时计入 `lock_acquire` / `lock_renew`，正常 NX 未获锁不计；业务操作按服务登记） | `increase(redis_write_failed_total[5m]) > 0` 且连续 5min → 告警（Redis `noeviction` 写满后写入被拒或持续命令故障；§一 附表「上生产前置条件」的告警承载） |
| `notify_target_roles_resolve_failed_total` | Counter | — | > 0 持续 10min → 告警（N21：user-svc 不可用导致 `target_roles` 解析失败，#22 丢失风险；耗尽后仍计入死信） |

**通用指标（全部服务）：** `http_request_duration_seconds`（Histogram，`method` / `path` / `status`）。实现落点 = `pkg/middleware` 的 `HTTPMetrics()`（唯一实现源，各 REST 服务不得自建副本）：`path` 取路由模板 `c.FullPath()`、未命中路由落固定占位 `-`（防标签基数无界），并须挂在中间件链最外层（置于 `gin.Recovery` 内层则 panic 请求不计样本，2026-10-25 登记）、`grpc_server_handled_total`（`method` / `code`，**panic 路径按 `code=Unknown` 计一次后原样重抛**，保证客户端所见状态码与指标口径一致）、`go_*` 运行时指标。

**抓取目标（8 个）：** 业务端口承载 `/metrics`（5 个）——gateway `:8080`、product-svc `:8082`、order-svc `:8083`、sourcing-svc `:8084`、notify-svc `:8089`；独立 `METRICS_PORT`（3 个）——user-svc `:9081`（`:8081` 为 REST+gRPC h2c 混合端口，不承载指标）、payment-svc `:9085`、ca-svc `:9086`。**本地 compose 用 `configs/prometheus.yml` 静态抓取（单副本可行），K8s 用 `kubernetes_sd_configs`**（不引入 prometheus-operator；静态抓 ClusterIP 在多副本下会使 `rate()` 全错）。

---

## 二、模块依赖关系

### 2.1 同步依赖（gRPC 调用）

调用方 → 被调用方。超时/熔断/重试策略详见 §一 gRPC 弹性策略汇总表。

| 调用方 | → | 被调用方 | 调用接口 |
| -------- | :-: | ---------- | ---------- |
| order-svc | → | payment-svc | `CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` |
| order-svc | → | product-svc（价格） | `GetSku`（下单快照，PR9）/ `GetProductPrice`（按 `sku_id` 计价，PR9） |
| order-svc | → | product-svc（优惠券模块） | `ValidateCoupon`（只读）/ `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`（超时后幂等查询，PR18） |
| order-svc | → | ca-svc（合同模块） | `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`（审计 / 对账，非推进热路径） |
| user-svc | → | ca-svc（CA 模块） | `IssueCertificate` / `RevokeCertificate` / `GetCertificate`（CA10 吊销超时幂等查询）/ `VerifySignature`（U21 ② 管理调试验验签） |
| notify-svc | → | user-svc | `GetUser`（WS 连接时查 `sales_id`）/ `ListUserIDsByRole`（N21 解析 `target_roles`）/ `ListUsersByIDs`（N32 / N19 批量取邮箱 / 姓名 / 语言偏好；N39 会话列表按页批量解析对方姓名） |
| order-svc | → | user-svc | `GetUser`（下单只读校验阶段查客户绑定 `sales_id`，CR2 ①；指派驻场监造前校验目标为 `inspector` 角色，OR15；订单列表 `customer_id` 参数校验目标客户为本人名下，OR11） |
| product-svc | → | user-svc | `GetUser`（PR15 发券前校验目标客户为本人绑定客户）+ `ListUserIDsByRole`（PR14 ①③ 全量发券 / ①③ `target_scope=region` 区域发券的 active 客户清单——可选 `region_id` 入参，U10；② 的 `region` / `customers` 仅处理事件客户，不调目录；**③ 的显式 `customer_ids[]` 清单亦调本方法取全量 active 客户、以求交集承担角色与 active 校验**——`ListUsersByIDs` 的 `UserContact` 无 `role`，U10 ② / §9.2 该行）+ `ListUsersByIDs`（PR3 登录态分类查询按 JWT `user_id` 取 `language`；**PR14 ③ / §9.2 显式 `customer_ids[]` 的存在性校验**；B2B 客户量级为数百，目录调用全量返回即可） |
| gateway | → | order/user/product/payment/sourcing-svc | `Get*Stats`（Dashboard 聚合，errgroup 并行） |

ca-svc 内部：合同模块 → CA 模块 `VerifySignature` 为**同进程本地调用**（不计 gRPC 跳数、不入弹性表）。

gRPC 调用链深度：gateway → order-svc → ca-svc（最深 2 跳，deadline 逐层传播）。

**sourcing-svc 与业务服务之间无同步 gRPC 通信**（供应商副本由 Kafka `user.supplier.changed` / `user.supplier_tag.changed` 同步，manual 指定只从本地副本选 `status=active` 供应商；Dashboard 的 gateway → `GetSourcingStats` 除外，见上表 / §4.6 被调方注）。

### 2.2 异步依赖（Kafka 事件）

发布方 → 消费方。Outbox = 使用 Outbox Worker 框架（pkg/outbox），直接 = 直接发布。

> **S# / SE# 编号口径（两套空间并存，务必区分）：** 方案 §七的事件编号为 **SE#**（SE1=`order.confirmed` … **SE13=`order.cancelled.notified`**；**SE4 为已删除事件的缺号，不存在**）；而 §4.6 sourcing-svc 的 `S1–S23` 是**本文件的需求编号**（S1=迁移、S2=生成寻源单、S3=发布 #7 …）。**本文件内一律使用需求编号；引用方案事件编号时强制带「方案」前缀**（如"方案 SE9"）；跨文档引用优先用事件名（如 `user.supplier.changed`）而非编号。

| 发布方 | 事件 | 消费方 | 发布方式 |
| -------- | ------ | -------- | ---------- |
| order-svc | `order.confirmed`（方案 SE1；payload 必携 `order_id` / `sales_id` / `categories`（L1 材质集合；**由 order-svc 自 `order_items.category` 去重聚合后写入，sourcing-svc 只消费本字段、不跨库读 `order_items`（GC20 / S2）**）/ `quality_standard` / `currency_code` / `total_amount` / **`items[]`（明细快照：`product_name` / `spec` / `qty`，S1 `sourcing_requests.items` 的唯一数据源；**快照在 CR3 落 `order_items`（含 `spec` 列，O1），事件在 OR6 发布时从该表读出**——`order.confirmed` 的发布时机是 CONFIRMED → SOURCING，不在 CR3 请求内）**） | sourcing-svc（自动生成寻源单） | Outbox |
| order-svc | `order.completed`（方案 SE7；payload 携 `order_id` / `product_ids` 列表 / **`target_user_ids`**（客户 + 绑定销售 + `supplier_id` 非空时的选定供应商，由 order-svc 解析，供 notify-svc 推 #19，GC18 / N18 / N32——与 `order.cancelled.notified` 同口径，不得只发 `product_ids`）/ **`customer_id` 与 `region_id`**（供 product-svc PR14 ② 行为发券按 `target_scope=region\|customers` 定向到完成订单的客户，避免退化为全量广播）/ **`items[]`（`{sku_id, product_id, category, pattern, qty}`，取自 `order_items` 下单快照，**不含 `original_price` 等任何金额字段**——行为发券按 PR16 同款维度校验适用品类、花色与最小订单数量必须取到 `category` / `pattern` / `qty`（PR14 ②），同时使本载荷不受 OR11 供应商视角金额裁剪影响）**） | product-svc（行为发券）、notify-svc（#19） | Outbox |
| order-svc | `order.cancelled`（方案 SE8；**payload 携 `event_id` / `order_id`**——topic 按 `order_id` 分区、sourcing-svc 据此映射回寻源单，S17） | sourcing-svc（中止竞价 → #33；**无对应寻源单 → 幂等忽略**，S17）。**notify-svc 不消费本事件** | Outbox |
| order-svc | `order.cancelled.notified`（方案 SE13） | notify-svc（#30） | Outbox |
| order-svc | `order.qc.recorded`（#13；携 `result=passed\|failed` 与 `rework_reason`） | notify-svc | Outbox |
| order-svc | `order.deposit.paid`（#4 定金支付成功）/ `contract.signed`（#6 合同已签章）/ `order.production.started`（#11 生产单已下发）/ `order.progress.updated`（#12 生产进度更新）/ `order.bl.generated`（#16 提单已生成）/ `order.shipped`（#17 订单已出运）——**#19 = `order.completed`、#30 = `order.cancelled.notified`，见上方具名行，本行不另发独立事件** | notify-svc | Outbox |
| sourcing-svc | `sourcing.review.started`（方案 SE2；**payload 必携 `order_id`**——topic 按 `sourcing_id` 分区、不含订单维度，order-svc 据此映射回订单，与方案 SE3 同口径；取自 `sourcing_requests.order_id`，S1 / S15 / EV1） | order-svc（推进 SOURCING_REVIEW）、notify-svc（独立 consumer group 推 #22） | Outbox |
| sourcing-svc | `sourcing.supplier.selected`（方案 SE3；payload 必显式携 `order_id` / `supplier_id` / **`selected_at`**（取自 `sourcing_requests.selected_at`，正常推进与订单取消后补写选定历史共用，EV2）——topic 按 `sourcing_id` 分区，不含订单维度——以及中标报价的 **`quote_lead_days`**，供 order-svc 落 `orders.supplier_lead_days`，OR11 / SP16 的"交期"唯一数据源；**不携报价金额**，避免与 OR11 的供应商视角金额裁剪冲突） | order-svc（正常推进 SUPPLIER_SELECTED；订单已 `CANCELLED` 时仅补写 `supplier_id` / `supplier_lead_days` / `supplier_selected_at` 历史事实、不改订单状态，EV2）、notify-svc（#10） | Outbox |
| sourcing-svc | `sourcing.published`（#7 采购需求已发布）/ `sourcing.quote.deadline`（#8 报价即将截止）/ `sourcing.cancelled`（#33 竞价中止）——**#22 = `sourcing.review.started`、#10 = `sourcing.supplier.selected`，见上方具名行，本行不另发独立事件** | notify-svc | Outbox |
| user-svc | `user.name.changed`（方案 SE5） | —（不消费，用户改名审计账；订单冗余 `customer_name` / `sales_name` 为下单快照，不回写） | Outbox |
| user-svc | `user.supplier_tag.changed`（方案 SE6） | sourcing-svc（能力标签副本**单行增量同步**：按 `{supplier_id, category, quality_standard}` 单行 upsert / 删除，U15 / S5；单供应商标签全量替换只由方案 SE9 `full_snapshot=true` 的 `user.supplier.changed` 触发，U22 / S22） | Outbox |
| user-svc | `user.supplier.changed`（方案 SE9；`{supplier_id, name, status, tags[], full_snapshot}`） | sourcing-svc（主数据一律按 `supplier_id` upsert；`full_snapshot=true` 时在同一事务内以 `tags[]` 替换该供应商全部标签，不影响其他供应商；否则不改标签副本，S22 / U22） | Outbox |
| user-svc | `user.supplier_registration.submitted`（#31；`{supplier_id, email, name, target_user_ids}`） | notify-svc（#31 供应商注册待审核 → 全部 admin / senior_admin，U20） | Outbox |
| user-svc | `user.supplier_review.completed`（#32；`{supplier_id, result, target_user_ids}`） | notify-svc（#32 审核结果 → 供应商本人，U20） | Outbox |
| payment-svc | `payment.succeeded`（方案 SE10）/ `payment.closed`（方案 SE11）/ `payment.refunded`（方案 SE12）——**三者 payload 必携 `event_id` / `order_id` / `biz_no` / `payment_no` / `payment_type`（`DEPOSIT` 或 `BALANCE`；OR4 依此分流定金推进与尾款推进，O1 台账回写的取值源）/ `amount` / `currency_code`；`payment.refunded` 另携 `refund_no` 与 `refund_amount`（OR13 ③ 自动退款对账的数据源）** | order-svc | 直接（**事件仅作加速器**：丢失/延迟由 order-svc 查单兜底推进补偿，见 OR4；payment-svc 为纯 gRPC 服务，不引入 Outbox） |
| product-svc（优惠券模块） | `coupon.expiring`（#25 到期提醒）/ `coupon.issued`（#26 新券发放）——**两者携专属展示字段 `coupon_name` / `discount_rate` / `valid_to`**（券实例对应的模板快照，随实例落库、PR12 / PR1），其余字段按下方通知事件公共 payload 契约 | notify-svc | 直接 |
| ca-svc | **不发布任何 Kafka 事件**（不接 Kafka；#6 签章完成由 order-svc 发布） | — | — |

**副本一致性兜底：** user-svc 每日 00:00（`Asia/Shanghai`，GC28 ③）发布一轮逐供应商 `full_snapshot=true` 的 `user.supplier.changed`，每个供应商一条；sourcing-svc 主数据按 `supplier_id` upsert，并在同一事务内以该事件 `tags[]` 替换对应供应商全部能力标签（含无标签供应商），不清空其他供应商，无全表空快照语义（口径见 U22 / S22）。

**事件命名契约：** 上表的 dot.case 事件名即跨服务契约（Outbox 表内 PascalCase 与之映射，OB2），发布方与消费方一律以具名事件为准，**不得为汇总行内的通知再起别名或另发独立事件**——#13 / #19 / #22 / #30 已分别由 `order.qc.recorded` / `order.completed` / `sourcing.review.started` / `order.cancelled.notified` 承载，重复发布会让 notify-svc 因 `event_id` 不同而突破 N32 的 `{event_id, target_user_id}` 幂等，产生重复 inbox。**`event_id` 的产生与传递（全项目唯一口径）：** Outbox 发布取 `outbox.id`（UUID v4）——**发布方预生成 UUID，同值写入 `OutboxRecord.ID` 与 payload 顶层 `event_id`**（`InsertRecord` 仅在 ID 为空时兜底生成、不代为注入 payload）；直接发布由发布方 `uuid.NewString()` 生成；**#25 到期提醒须在首次发布前把该值持久化到 `coupon_instances.expiry_event_id`，超时与次日补发一律复用，不得每次生成新值（PR1 / PR10）**；一律作为事件 **payload 顶层字段 `event_id`** 传递（**不经 Kafka 消息头**），消费端据此写 `processed_events`（OB7）与 notify-svc 的 `{event_id, target_user_id}` 幂等键（N32），死信重放复用该值（OR20 ④）。**`event_type` 的传递（2026-11-24 登记）：dot.case 事件名经 Kafka 消息头传递——key `event_type`（Outbox 路径由 `pkg/outbox` `DefaultSerializer` 写入、直接发布路径由发布方写入，三条发布路径同款）；消费端按该头分派 handler，头缺失 → WARN + 提交 offset 丢弃、不写死信（与缺 `event_id` 同款处置，OB7）。**

**notify-svc 是纯消费方**：经 Kafka 接收 **18 条**通知事件（矩阵 19 条中 #1 在线询盘为 WS 直传，不经 Kafka；新增 #31 / #32 来自 `user-events`），自身不发布任何 Kafka 事件。

**通知事件公共 payload 契约（notify-svc 消费的 18 条一律适用，上表逐行已声明字段之外）：** ① `event_id`（见上段）；② `target_user_ids[]` 或 `target_roles[]`（GC18 目标字段双轨制，由发布方在发布前解析填好，N18 / N21，notify-svc 不反向查询）；③ **关联实体 ID**（按事件取一：`order_id` / `sourcing_id` / `supplier_id` / `coupon_instance_id`）——inbox 行据此回链业务实体，供前端详情跳转与列表展示；**sourcing-svc 发布的 5 条通知（#7 / #8 / #10 / #22 / #33）一律取 `sourcing_id`，即 `ref_type=sourcing` / `ref_id={sourcing_id}`（N32）**：寻源单详情 `GET /api/v1/sourcing/{id}`、选定端点 `POST /api/v1/sourcing/{id}/select` 与供应商 Portal 列表均以 `sourcing_id` 为定位键，而 §9.4 列表无 `order_id` 筛选参数、§9.3 订单详情对供应商视角受 OR11「`supplier_id` = 自身且状态限 `SUPPLIER_SELECTED` 及之后」限制（竞价 `OPEN` / `UNDER_REVIEW` 段该列尚为 NULL），故 `order_id` 不能作 inbox 回链键；**`order_id` 仍按上表逐行口径仅作服务间状态推进映射**（EV1 / EV2 / S17），两键并存、互不替代（S3 / S7 / S15 / S16 / S17 各条已显式登记 `sourcing_id`）；④ 事件专属展示字段（如 #13 的 `result` / `rework_reason`、#16 的 `bl_object_key` / `bl_download_url` / `url_expires_at`，见各服务节定义）。

### 2.3 共享包依赖

| 共享包 | 依赖 | 被依赖方 |
| -------- | ------ | ---------- |
| pkg/logger | 无（最先实现） | 全部 8 服务 + 其他 pkg |
| pkg/config | logger | 全部 8 服务 |
| pkg/apperr | 无内部 pkg 依赖（OTel SDK + gRPC + 标准库） | 全部 8 服务 |
| pkg/health | logger | 全部 8 服务 |
| pkg/jwtx | locale | **全部 8 服务**——JWT 算法与验签原语（J1–J4 / J13 / J14）；gateway 与 notify-svc 验签入站 token，6 个业务服务端经 `pkg/middleware` 的 M4 中间件自行验签作为 `RequireRole` 的唯一依据 |
| pkg/grpcx | logger、apperr、**jwtx（G16 `StatsAuthenticator` 的验签面，2026-11-03 新增）** | order-svc、user-svc、ca-svc、notify-svc、gateway、**payment-svc**（全部 gRPC 调用方与被调方——其被调方装配依赖 `grpcx.NewServerUnaryInterceptors`）；**五个 `Get*Stats` 服务端另依赖 G16 `grpcx.StatsAuthenticator`（GW6 透传鉴权唯一实现点）** |
| pkg/db | logger | 6 个 MySQL 服务（notify-svc 用 MongoDB） |
| pkg/otelx | logger | tracer / meter 全部 8 服务；独立 `/metrics` 服务装配仅 3 服务（user-svc / payment-svc / ca-svc，GC52 独立 `METRICS_PORT`；其余 5 服务 `/metrics` 走业务端口，§3.15） |
| pkg/middleware | jwtx、logger、apperr | gateway（限流）+ 6 个 REST 服务（M4 `JWTAuth` / M5 `RequireRole` / M6 `PagingQuery` 与身份取用）；notify-svc WS 握手（N2）经 M4 的 token 级入口 `NewTokenAuthenticator` / `AuthenticateToken` 复用同一校验口径（token 在查询参数、无法携带 `Authorization` 头） |
| pkg/locale | 无（纯数据词汇包） | user-svc（model 层别名转发；国家/区域/语言校验单一事实源，后续服务如需同款校验直接依赖） |
| pkg/certreason | 无（纯字符串映射） | user-svc 调试验签 / order-svc 合同签章的 `reason` → `reason_code` / 文案唯一实现（U21 ② / CT3） |
| pkg/testutil | logger | 各服务测试代码（gin 测试上下文 + zap observer 审计断言） |
| pkg/outbox | logger、db | order-svc、user-svc、sourcing-svc（**发布端**，OB1）；**另加 product-svc（仅消费端，OB7 / GC16）**——product-svc 与 payment-svc 不使用 Outbox 发布端，直接发布（OB8）；**另加 payment-svc / product-svc（仅取 `TraceContextFromCtx` / `InjectTraceHeader` 两个 Kafka 载体 tracing 原语，为直接发布路径的链路头注入唯一来源，OT4 / §2.2）**；**另加 notify-svc（仅取 `NewConsumerMetrics` 消费端指标与消费端链路提取原语 `ContextFromTraceHeaders`（OT4：消费端自消息头恢复 parent span，不得自建 propagator 副本）——MongoDB 等效消费端自实现于自身 `internal/`，不用 `Process`，OB7 / GC52）** |
| proto/ | 无代码依赖 | 全部 gRPC 服务 |

> **依赖列口径：** 仅指对 pkg 内其他共享包的依赖，第三方库（gin / zap 等）不入表。

### 2.4 构建顺序

基于以上依赖，模块构建顺序为：

```
Phase 1: pkg/ 共享包
  logger → config + apperr + locale + certreason（并行，零内部依赖）
        → health/jwtx/grpcx/db/otelx（可并行）→ middleware + outbox（并行）→ testutil → proto/

Phase 2: 无外部依赖的核心服务
  ca-svc（零服务依赖，最先完成）
  user-svc（→ ca-svc gRPC，注册时 Saga 编排，集成测试需 ca-svc 先行）/ product-svc（可并行）

Phase 3: 有服务间依赖的业务服务
  payment-svc（零下游，先行）· ca-svc 合同模块（零下游，可与 payment-svc 并行）
  sourcing-svc（无同步 gRPC 下游、白名单仅 gateway，§2.5 / S18；仅经 Kafka 消费 user-svc 副本，可与本 Phase 并行）
  order-svc 最后（实际编排 payment / ca / product / user 四个下游，CR2 ① `GetUser`）

Phase 4: 通信层
  notify-svc（消费全部 Kafka 事件）
  gateway（路由到全部服务 + Dashboard 聚合）

Phase 5: 前端（依赖 gateway + notify-svc WebSocket）
```

### 2.5 服务间 gRPC 调用方标识（声明式，非认证）

服务间 gRPC 调用一律经 `pkg/grpcx` 的 `ServiceAuthInterceptor`（被调方校验调用方白名单）与 `CallerServiceClientInterceptor`（调用方注入身份）实现调用方标识与白名单校验（声明式，非密码学认证）。**无"先平面信任、后续补标识"的过渡阶段**——各服务在自身实现阶段即接入拦截器（§4.1–§4.7 各服务节的白名单为本条权威口径）。

**接线口固定（G13 / G14）：** 服务端经 `grpcx.NewServerUnaryInterceptors`（流式方法经其流式对等 `grpcx.NewServerStreamInterceptors`，两者内含 `ServiceAuthInterceptor` / `ServiceAuthStreamInterceptor`），客户端经 `grpcx.NewClientUnaryInterceptors`（内含 `CallerServiceClientInterceptor`）。装配点只固定层序并守卫「nil 校验器 / 空白名单」这类装配错误，**不校验白名单取值**——取值以本表为权威源、按服务代码内声明（拓扑契约，不进 env）。

**Metadata 约定：** 调用方注入 `x-caller-service`（常量 `grpcx.MDKeyCallerService`），被调方校验白名单。拦截器实现参见 `pkg/grpcx/auth.go`。

| 服务（被调方） | 白名单 | 服务（调用方） | metadata 注入 |
| --------------- | -------- | --------------- | -------------- |
| ca-svc | order-svc, user-svc | user-svc → ca-svc（证书） | `CallerServiceClientInterceptor("user-svc")` |
| | | order-svc → ca-svc（合同） | `CallerServiceClientInterceptor("order-svc")` |
| payment-svc | order-svc, gateway | order-svc → payment-svc | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → payment-svc | `CallerServiceClientInterceptor("gateway")` |
| user-svc | notify-svc, order-svc, gateway, product-svc | notify-svc → user-svc | `CallerServiceClientInterceptor("notify-svc")` |
| | | order-svc → user-svc（CR2 ① `GetUser`；OR15 inspector 角色校验；OR11 `customer_id` 归属校验） | `CallerServiceClientInterceptor("order-svc")` |
| | | product-svc → user-svc（PR3 分类语言；PR14 ①③ 发券目录；PR15 目标客户绑定关系校验） | `CallerServiceClientInterceptor("product-svc")` |
| | | gateway → user-svc | `CallerServiceClientInterceptor("gateway")` |
| product-svc | order-svc, gateway | order-svc → product-svc（价格 + 优惠券） | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → product-svc | `CallerServiceClientInterceptor("gateway")` |
| sourcing-svc | gateway | gateway → sourcing-svc | `CallerServiceClientInterceptor("gateway")`（S18：order-svc 与 sourcing-svc 纯 Kafka 通信，无同步 gRPC，白名单不开放） |
| order-svc | gateway | gateway → order-svc | `CallerServiceClientInterceptor("gateway")` |
| notify-svc | — (WebSocket + Kafka，无 gRPC server 被调) | — | — |

各服务具体职责描述见 §四对应小节。

---

## 三、共享包 pkg/

### 3.1 pkg/logger — 统一日志

| # | 需求 |
| --- | ------ |
| L1 | `New(opts ...WithOption) (func(), error)` functional options 模式初始化 |
| L2 | `WithMode("development"\|"production")` — dev=console(彩色)+JSON 文件（本地 compose 采集链路）；prod=JSON 单流 stdout（K8s 容器日志，L7） |
| L3 | `WithServiceName(string)` — 注入 `"service"` 字段到每条日志；**字符集白名单** `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`（该值同时是 development 落点的日志文件名前缀，故必须拦截 `../`、绝对路径与控制字符，不合规即初始化 error；GC43-A 登记的 8 个默认值全部合规） |
| L4 | `WithLogDir(string)` — 日志文件目录（**仅 development 落点**），默认 `./logs`；**空串直接 error**——与 L23 的「env 空串视为未设置」刻意不同：option 显式传空串属配置错误，env 空串属未设置（`NewFromEnv` 先判空、不会把空串传进本 option） |
| L5 | `WithLevel("debug"\|"info"\|"warn"\|"error")` — 独立于 mode；**未显式设置时默认级别一律 `info`，与 mode 无关**（GC43 默认值）；取值**大小写不敏感**（`WARN` / `Info` 等价），但**只接受登记的四档** `debug` / `info` / `warn` / `error`，`dpanic` / `panic` / `fatal` 一律 error |
| L6 | `WithRotation(maxSizeMB, maxBackups, maxAgeDays)` — lumberjack 轮转，默认(100,10,30)；**取值范围 maxSizeMB 1–1024 / maxBackups 0–100 / maxAgeDays 0–365**（越界初始化即 error；`LOG_MAX_*` 同源，见 GC43）；**maxBackups 与 maxAgeDays 不得同时为 0**（该组合下 lumberjack 永不清备份、磁盘无界增长，初始化即 error）。**仅 development 文件落点生效**（production 为 stdout，轮转交给 kubelet） |
| L7 | 落点：dev = stderr console + 文件 JSON（ndjson），文件名 `<svc>_log.json`（业务，审计侧见 L25）+ `<svc>_audit.json`（两个 lumberjack 独立轮转），与 `configs/filebeat.yml` 的 `*.json` glob 对齐；prod = JSON 单流 stdout（ndjson，容器日志经 kubelet → Filebeat），业务与审计仍分两个 core 互斥输出、由 Filebeat 按 `msg` 路由。**显式配置 `LOG_DIR` / `WithLogDir` 却用 production 属配置冲突，初始化即 error**（不静默忽略） |
| L8 | `L()` / `S()` 全局单例访问 |
| L9 | `MustNew(opts ...WithOption) func()` — panic-on-error 便捷包装 |
| L10 | `NewFromEnv()` 从环境变量读取配置，委托给 `New()` |
| L11 | cleanup 函数用 `sync.Once` 包装 `Sync()` 与写入器 `Close()`，多次调用不 panic；**重复 `New` 时后一实例接管全局并关闭前一实例的写入器**（不累积句柄），已过期实例的 cleanup 不得影响当前实例；**cleanup 后解绑全局**——`L()` / `S()` 按 L13 panic（否则会返回指向已关闭写入器的 logger，lumberjack 会在下次写入时重新开新句柄，停机排空期反而泄漏 fd） |
| L12 | `LFromContext(ctx) *zap.Logger` — 自动提取 W3C trace_id/span_id 注入 logger（实际函数名 LFromContext，与实现一致）；**`span_id` 缺失（span context 零值）时只注入 `trace_id`**，不落空 `span_id` 字段 |
| L13 | `LFromContext` 优雅降级：无 trace_id 的 span 上下文（OT5 判据 `HasTraceID()`；含 nil ctx）返回 base logger 不 panic；logger 未初始化时 panic（须先 `MustNew`） |
| L14 | `Audit(l, userID, action, resource, result)` — Info 级别（l 为 logger，常取 `LFromContext(ctx)`，与实现一致） |
| L15 | `AuditFailure(l, userID, action, resource, result)` — Warn 级别 |
| L16 | `AuditWithFields(l, userID, action, resource, result, fields ...zap.Field)` |
| L17 | 审计字段名强制一致：`user_id`/`action`/`resource`/`result` |
| L18 | **审计 `action` 取值登记（唯一源；字段名见 L17、字段清单见 AD67 / GC46）：** ① **命名规则**：新值一律 `对象_动作`（小写 snake_case）；**既有 18 个取值保留不改名**（改名视为破坏性变更，E10 精神）；② **登记表（按服务；括号内为承载条目）**：**user-svc（U11）**：`register` / `login` / `otp_send` / `login_locked`（既有） / `refresh`（U6 rotation 与 J9 复用判定，含降级/泄露路径） / `change_password` / `role_changed`（既有） / `perm_changed`（单角色模型 U7 下无独立权限入口，等价于 `role_changed`、不单独产出，2026-10-25 登记） / `sales_assign`（既有） / `staff_manage` / `supplier_master_changed` / `supplier_tag_changed` / `user_name_changed`（U16 本人 / 员工经编辑端点改名，2026-10-23 裁决登记）/ `supplier_registration_submitted` / `supplier_review_approved` / `supplier_review_rejected` / `supplier_enabled`（既有） / `employee_password_reset`（既有） / `password_reset`（既有） / `reissue_cert`（既有） / **`ops_replay`（§9.1 本服务死信两行——与 order-svc 组同名、按行内 `service` 区分（同 `dead_letter` 先例），2026-10-25 登记）** / **`revoke_cert` / `verify_cert`（user-svc 编排层行——管理员吊销与调试验签的发起人留痕由本服务审计承担，与 ca-svc 组同名、按行内 `service` 区分（同 `dead_letter` 先例），附 `operator_id` 字段；CA4 / §9.1 同口径）**；**product-svc（PR11）**：`product_create` / `product_update` / `product_delete` / `media_upload` / `coupon_template_create` / `coupon_template_update` / `issue_coupon`（既有） / `validate_coupon` / `redeem_coupon` / `rollback_coupon` / `presign`（既有，GC29a） / **`category_list`（PR3 分类语言取数的出站兜底审计承载，E11 / E9 要求 `fellBack=true` 必须落 WARN 审计而本路径无业务实体，故 `resource` 取固定占位 `-`（L20 ②）、`result=failed`；2026-11-02 登记）** / **`ops_replay`（§9.2 本服务消费死信两行，OR20 ④）**；**ca-svc（CA6 / CT7）**：`issue_cert` / `verify_cert` / `revoke_cert`（既有） / `contract_render` / `sign_contract`（既有） / `void_contract`；**payment-svc（PAY14）**：`create_payment` / `confirm_payment` / `close_payment` / `refund_payment` / `reopen_exhausted` / `idem_replay_hit`；**sourcing-svc（S19）**：`create_sourcing` / `submit_bid` / `update_bid` / `close_bidding` / `select_supplier` / `cancel_sourcing` / **`ops_replay`（§9.4 本服务死信两行——与 order-svc 组同名、按行内 `service` 区分（同 `dead_letter` 先例），OR20 ④）**；**order-svc（CR8 / OR12 / FF11 / EV10）**：`create_order`（既有） / `create_payment`（定金 / 尾款支付单创建，CR8 / FF11——与 payment-svc 组同名、按行内 `service` 区分，同 `dead_letter` 先例） / `readonly_reject` / `submit_signature` / `advance_order` / `cancel_order` / `saga_compensate` / `start_production` / `record_qc` / `record_shipping` / `order_staff_assigned`（既有） / `auto_cancel_stuck`（既有） / `auto_refund_after_cancel`（既有） / **`auto_refund_after_completed`（人工完结竞态新付款的自动退款与在飞终态调和，FF9 / OR20 ③）** / `manual_finish`（既有） / `ops_replay`（既有） / `event_consumed` / `dead_letter` / **`presign`（订单单据预签名与 GC29a 配额拒绝）/ `media_upload`（订单媒体回流通过 / 拒绝 / 失败，GC39）**；**notify-svc（N38）**：`notify_deliver` / `email_attachment_failed`（既有） / `target_roles_resolve_failed` / `dead_letter`（与 order-svc 同名，按行内 `service` 区分）/ `ops_replay`（本服务死信人工重放，OR20 ④；2026-11-24 补登记）/ `user_directory_fallback`（握手 `GetUser` 与会话列表 `ListUsersByIDs` 两处 gRPC 出站的兜底审计承载，E11——路径无专属业务动作，与 product-svc `category_list` 同款，`resource` 取占位 `-`（L20 ②）、`result=failed`；2026-11-24 登记）；**gateway（GW16）**：`auth_failed` / `ratelimit_exceeded` / `proxy_upstream_error` / `audit_query`；**`resource` 取值口径见 L20** |
| L19 | **审计 `result` 取值登记（唯一源，与 L18 配套）：** **成功 / 正常类**：`success`（未特别说明时的默认值） / `passed`（质检、媒体回流校验） / `approved`（供应商审核） / `signed`（签章） / `recovered_from_rejected`（回流校验重试后通过） / `unassigned`（销售分配未命中）；**失败 / 异常类**：`failed`（通用失败） / `rejected`（校验拒绝） / `revoked`（证书吊销落定） / `quota_exceeded`（配额或限流） / `price_mismatch` / `coupon_invalid` / `moq_not_met`（下单只读校验） / `hash_mismatch` / `cert_owner_mismatch`（签章比对） / `signature_invalid`（CT3：hash 比对、合同状态前置、证书归属三步均通过而 `VerifySignature` 返回 `valid=false`，响应 `verified=false`） / `cross_bound_rejected`（越权发券） / `pop_invalid`（PoP 验签失败） / `reset_by_admin`（管理员重置口令） / `sales_unbound`（无绑定销售） / `url_expired`（预签名过期） / `download_failed`（附件下载失败） / `reuse_detected`（J9 复用判定命中：窗口内降级新发与超窗口泄露吊销同款）；**命名规则**：小写 snake_case、以现象命名；新增取值须登记本行 |
| L20 | **审计 `resource` 取值口径（唯一源，与 L18 / L19 配套）：** ① **格式 `{type}:{id}`**——`type` 取 L18 的对象名（`order` / `payment` / `coupon` / `cert` / `contract` / `sourcing` / `user` / `supplier` / `staff` / `media` / `region` / `notify`（notify-svc `notify_deliver`，`resource=notify:{event_id}`，N38）等）；**`ops_replay`（L18 各服务组 / OR20 ④）另登记专用 `type=dead_letter`：`resource=dead_letter:{id}`，`id` 取死信行 `id`——user-svc / product-svc / order-svc / sourcing-svc / notify-svc 五个死信端点服务共用，按 `service` 区分（GW5 精确匹配，2026-11-16 登记）**；**`ops_replay` 的第二适用面（OR20 ① / OR13 的 Saga 补偿人工重放，2026-11-22 登记）：`resource=order:{order_no}`——补偿行必属某一订单，故 `type` 取 L18 对象名 `order`、`id` 按 ④ 的「正常业务审计取 `order_no`」同源；补偿行 `saga_compensations.id` 以**附加字段 `saga_id`** 承载，不另立 `type=saga`（避免为单一端点扩张 `type` 值域）；订单行缺失时回退 `order:{order_id}` UUID 形态（同 ④ 的 REST 错误边界口径，不另读库解析）。GW5 按 `resource` 精确匹配可取到该订单的全部重放记录，按 `saga_id` 字段定位具体补偿行**；`id` 为业务 ID，**带稳定前缀的单号按其自身口径**（如 `resource=cert:{cert_id}` 落为 `cert:CERT-<uuid>`，与 CA4 现有实例一致）；② **无单一实体关联的动作**（`auth_failed` / `ratelimit_exceeded` / `proxy_upstream_error` / `audit_query`，见 L18 的 gateway 组）**一律取固定占位 `resource=-`**（不得留空、不得写自由文本）；**sourcing-svc 另有两类已登记失败路径使用同一占位（2026-11-17 裁决）：`create_sourcing` 在尚无 `sourcing_id` 时、`cancel_sourcing` 在无法定位寻源单时，均取 `resource=-` 并附加 `order_id` 字段；不得再使用 `sourcing:pending` / `sourcing:unknown` 等虚构业务 ID**；**notify-svc 同款占位（2026-11-24 登记）：`user_directory_fallback`（握手 `GetUser` / 会话列表 `ListUsersByIDs` 的出站兜底）取 `resource=-`；`target_roles_resolve_failed` 在载荷不可解析、取不到 `sourcing_id` 时取 `resource=-` 并附 `event_id` 字段（N38）**；③ **GW5 的 `resource` 查询参数为精确匹配**，不做前缀 / 模糊匹配（类型级检索由 `action` / `service` 承担）；④ **示例**：`order:ORD-20260916-000123`（`create_order` / `advance_order`；正常业务审计取 `order_no`；REST 错误边界兜底审计仅持有路径 `id` 时取 `order:{id}` UUID 形态，不另读库解析 `order_no`）、`payment:{payment_no}`、`coupon:{coupon_instance_id}`、`cert:{cert_id}`（CA4）、`contract:{contract_id}`、`sourcing:{sourcing_id}`、`user:{user_id}`、`supplier:{supplier_id}`、`dead_letter:{id}`（`ops_replay`，OR20 ④，见 ① 登记）；⑤ **与方案的关系：方案 §13.12 对 `resource` 的格式表述与本条同义，但权威源为本条；该节末尾「下表为审计动作清单的权威源（需求文档不复制）」的表述自 2026-09-16 起作废**——审计动作清单以本需求文档 **L18** 为唯一事实源 |
| L21 | `MaskEmail(s string) string` — GC46 PII 脱敏的唯一实现（保留 local 首字符与完整域名，rune 安全；无邮箱子串则原样返回）；`Audit` / `AuditFailure` / `AuditWithFields` 已内置调用，应用日志需脱敏时显式调用 |
| L22 | **初始化 fail-fast：** `New` 构建 core 前探测日志目录与既有日志文件可写（临时文件探测、用后即删），不可写立即返回 error——避免运行期日志 / 审计静默丢失（**仅 development 文件落点**；production 落点为 stdout，无目录探测） |
| L23 | **空串 env 视为未设置：** `NewFromEnv` 对 `LOG_MODE` / `LOG_LEVEL` / `LOG_DIR` 的空串一律走默认值（`.env` 留空模板可直接用），仅非空且非法时报错；`LOG_MAX_*` 同理（空串取 GC43 默认） |
| L25 | `WithAuditRotation(maxSizeMB, maxBackups, maxAgeDays)` — 审计文件 `<svc>_audit.json` 的独立轮转（默认 `100` / `100` / `365` 天；`maxAgeDays` 下限 365 对齐 GC46）。**仅 development 文件落点生效**；`LOG_AUDIT_MAX_*` 同源（GC43）；**取值范围 maxSizeMB 1–1024 / maxBackups 0–1000 / maxAgeDays 365–3650**（`maxAgeDays` 下限 365 为 GC46 硬门不可破；上限为防误配撑爆单服务磁盘，越界初始化即 error） |
| L26 | `Pseudonymize(s string) string` — 审计 `user_id` 的**确定性伪匿名**（HMAC-SHA256(pepper, lower(trim(s))) 截 24 位小写 hex；pepper 取 `AUDIT_PSEUDO_PEPPER`，未设置回退 `MaskEmail` + WARN 一次）。**语义：审计 `user_id` 有内部 UUID 传 UUID（L20 的 `user:{user_id}` 同源）；拿不到 UUID 的场景（登录失败的未知邮箱、注册路径 UUID 预生成前的失败 / 销售分配）传 `Pseudonymize(标识符)`，原始邮箱不进审计**——确定性哈希保住按账号聚合 / 跨时间关联 / DB 候选邮箱反查的审计能力。不改变 GC46「脱敏唯一实现 = MaskEmail」口径：本函数是伪匿名化而非脱敏，仅供审计调用点显式使用；**第三情形——无任何可用标识的纯服务间动作（无终端用户身份通道：gRPC metadata 仅有 `x-caller-service`，§2.5）传固定占位 `-`**（同 L20 ② 的 `resource=-` 口径，禁留空、禁写自由文本；适用面：ca-svc `revoke_cert`（CA4）/ `void_contract`（CT7）等他服务编排触发、本服务拿不到发起人 UUID 的动作） |
| L24 | `SetTestLogger(l *zap.Logger)` / `Reset()` / `Current()` 为**测试专用钩子**（供 `pkg/testutil` 注入断言 core、复位及保存-恢复全局 logger）；生产代码禁止调用——`Reset` 后 `L()` / `S()` 按 L13 panic |
| L27 | `MustNewFromEnv() func()` — `NewFromEnv` 的 panic-on-error 便捷包装（从环境变量取配置，出错直接 panic），**服务 bootstrap 的唯一 logger 装配入口**（`cmd/main.go` 首步与一次性 Job 如 `user-svc-seedadmin` 均用它）；与 L9 `MustNew` 的分工 = 「读 env」与「显式传 options」，两者 panic 语义一致（启动期 fail-fast，L23 保证空串 env 不会误 panic） |
| L28 | `SFromContext(ctx) *zap.SugaredLogger` — `LFromContext` 的 sugar 版（printf 风格 + trace 注入），降级语义与 L13 同源；与 L8 的 `S()` 对称 |
| L29 | **GC46「禁止入日志字段」在 `pkg/logger` 层的兜底 deny-list（唯一实现；命中即整字段替换为 `[REDACTED]`，保留 key 名便于定位泄漏点）**：覆盖**全部落盘路径**（业务日志 / 审计 / `l.With` 预置字段，在 core 树内层拦截；审计路径上 deny-list 优先于邮箱脱敏，命中即遮蔽、不再叠加 `MaskEmail`，防从被遮蔽字段反推 PII）。匹配规则 = **大小写不敏感的精确匹配 + 后缀匹配**，刻意不用子串包含（避免误伤 `token_id` / `password_updated_at` / `otp_expires_at` 等标识符与时间戳字段）。① 精确键集：password / passwd / pwd / otp / otp_code / verification_code / verify_code / token / jwt / bearer / access_token / refresh_token / id_token / pay_token / authorization / cookie / set_cookie / secret / credential / credentials / client_secret / api_secret / private_key / privkey / privatekey / key_pem / cert_pem / api_key / apikey / access_key / secret_key / aws_access_key_id / aws_secret_access_key / s3_access_key / s3_secret_key / smtp_password / smtp_pass / smtp_auth / **signature**；② 后缀键集：`_password` / `_passwd` / `_pwd` / `_secret` / `_token` / `_jwt` / `_otp` / `_otp_code` / `_verification_code` / `_api_key` / `_apikey` / `_access_key` / `_secret_key` / `_private_key` / `_privkey` / `_pem` / `_credential` / `_credentials` / `_bearer` / **`_signature`**。**新增敏感字段须同步本行**（本表为 deny-list 唯一事实源，各服务不得另建实现；**2026-10-17 新增 `signature` / `_signature` 两键的落地义务：`pkg/logger` 的 deny-list 常量须同轮补写**——需求先于代码登记属常规时序，补写前该拦截不存在）；**兜底不代替契约约束**——应用层仍不得把上述字段传入日志 |

日志每行合法 JSON（ndjson 供 Filebeat）。不用 `zap.NewDevelopment()`/`NewProduction()`，手动构建 core。无效 mode/level 返回 error。options 结构体不导出。**审计不受 `LOG_LEVEL` 过滤**：`Audit` / `AuditWithFields`（Info）与 `AuditFailure`（Warn）按 `msg` 分流到固定 Info 门槛的审计 core，`LOG_LEVEL=error` 时仍照常落盘（GC46 的 365 天审计链不得断档）。**日志时间戳 `ts` 一律为整数 epoch 毫秒**（不用 zap 自带的浮点毫秒编码器），与 `scripts/init-es.sh` 索引模板 `"ts": { "type": "date" }` 的默认 format（`strict_date_optional_time||epoch_millis`）对齐；其他组件若自建 zap 落同索引须同口径，否则 ES 会把浮点当毫秒解释。

### 3.2 pkg/config — 统一配置

| # | 需求 |
| --- | ------ |
| C1 | `Load(".env")` 加载 .env 文件。**可重复调用**（服务测试与本地重入场景）：重复调用先清理上一轮回填进 default 层的嵌套键值，旧 `.env` 的残留不会污染新文件缺键的读取；**但 `SetConfigFile` / `ReadInConfig` 段不在并发保护范围内，不得与 `BindEnv` 并发调用**（需热重载时应扩大锁范围或改用 viper 实例级 API） |
| C2 | `AutomaticEnv()` 自动绑定环境变量。**嵌套路径必须配 `SetEnvKeyReplacer(strings.NewReplacer(".", "_"))`**，否则 `mysql.host` 只会去查 `MYSQL.HOST`（viper 默认大写原样）而取不到 `MYSQL_HOST`；replacer 须在 `AutomaticEnv` 之前设置 |
| C3 | 环境变量覆盖 .env 文件值（支持 K8s Secret/ConfigMap 注入）。**两层缺一不可**：① os env 层靠 C9 的 `BindEnv` 显式绑定（`AutomaticEnv` 不会自动递归下钻嵌套路径）；② `.env` 文件层只有**平键**（如 `MYSQL_HOST`），嵌套路径取不到，须由 C9 把平键值回填到 **default 层**——default 层低于 env 层，故「环境变量覆盖 .env 文件值」语义不被破坏 |
| C4 | `Validate(keys []string)` 缺失关键配置项时启动失败（fail-fast） |
| C5 | `BaseConfig` 结构体含 DB/Redis/Kafka/JWT 等共享基础配置（键来源 = GC43；**`DB_NAME` 经 `DB.Name` 承载**；`JWT_SECRET_PREV` 经 `JWT.SecretPrev` 承载） |
| C6 | `UnmarshalBaseConfig()` 将 viper 解析为结构体 |
| C7 | S3/RustFS 配置项：`S3_ENDPOINT`/`S3_PUBLIC_ENDPOINT`/`S3_REGION`/`S3_ACCESS_KEY`/`S3_SECRET_KEY`/`S3_BUCKET_PREFIX` |
| C8 | **启动校验（C4 的调用方落地）：** 服务装载后须调用 `Validate` 校验必需键，缺失即启动失败——`jwt.secret`（除 ca-svc 外的 7 服务——ca-svc 不验 JWT，见 GC43-B）；`mysql.host` / `mysql.port` / `mysql.user` / `mysql.password` / `mysql.name`（6 个持库服务）；`redis.addr`（使用 Redis 的 8 个服务）；`kafka.brokers`（6 个 Kafka 客户端）；`mongodb.uri`（notify-svc）；`s3.endpoint` / `s3.access_key` / `s3.secret_key`（product / order）。**服务专属必填密钥（`CA_MASTER_KEY` / `PAYMENT_HMAC_KEY` / `SSR_COOKIE_KEY`，GC43 标注必填）不经 `BaseConfig` 承载，由各服务在 `loadSvcConfig` 内自校验、缺失即 fail-fast**（空值不得经 base64 解码等步骤静默放行）。空串 env 视为未设置（`IsSet=false`），**空串即缺失**。**各服务应传的子集见 §一 附表 GC43-B「各服务启动必需配置键」**（唯一事实源，`Validate(keys []string)` 传平铺数组；实现须以该附表为准、不得各自硬编码一份） |
| C9 | `BindEnv(key, envName string) error` — **嵌套 key 的 env 绑定唯一入口**（ST8「一律用本函数」）：① os env 层走 `viper.BindEnv`（`AutomaticEnv` 不递归下钻）；② `.env` 文件层把平键值回填到 **default 层**（default 低于 env，故 C3 的覆盖语义不变）。**空串 `key` / `envName` 直接 error**（`viper.BindEnv` 两参调用即使空串也静默绑定，不校验就会被默默吞掉）。并发安全：函数体经包内 mutex 串行化（viper 的 env 绑定表与 default 层写 map 无锁，并发调用会 `fatal error: concurrent map writes`），故**可在多个 goroutine 中调用**；但不得与 C1 的 `Load` 并发。服务侧 `cmd/config.go` 的全部服务专项键（含 `shutdown.grace`）一律走本函数，**不得直接调 `viper.BindEnv`**（那只覆盖 os env，「仅 .env 文件」的本地裸跑场景取不到值） |
| C10 | `MustLoad(path string)` — C1 的 panic-on-error 便捷包装：加载失败直接 panic，不返回 error。启动期无降级手段（无配置即无法组装下游），panic 使堆栈直出根因；**`cmd/main.go` 的 config 步骤统一用它**，不写 `if err := Load(...); err != nil { Fatal(...) }` 三行样板 |
| C11 | **`SHUTDOWN_GRACE`（GC43 登记归属「全部 8 服务」、缺省 `25s`）的承载位置**：不进 `BaseConfig`（它不是连接类共享配置），由各服务 `cmd/config.go` 的 `loadSvcConfig` 经 C9 绑定嵌套键 `shutdown.grace`、缺省 25s，并**实际用于停机排空预算**（GC53 ② / ST9）——注入而不消费即视为缺陷 |

### 3.3 pkg/apperr — 统一错误码

| # | 需求 |
| --- | ------ |
| E1 | `AppError` 结构体：`Code int` / `Message string` / `HTTPStatus int`；**三个方法 `Error` / `Is` / `WithMessage` 一律值接收者**——`AppError` 值本身即满足 `error`，**禁止对包级哨兵取地址 `&apperr.ErrX` 当 error 使用**（那会让调用方拿到指向全局可变变量的指针，就地改写即污染全进程哨兵）；`Is` 按 `Code` 相等判同类（`FromGRPCError*` 返回哨兵副本，无此方法时 `errors.Is` 恒为 false，2026-09-20 修正）；**target 为 `AppError` 或 `*AppError` 均按 `Code` 相等判定**（含 `errors.Is(err, &AppError{Code: 同码})` 为 true——业务码全局唯一，同码即同类；`target` 为 nil `*AppError` 时返回 false） |
| E2 | 客户端错误码段 **40000-49999（4xxxx）**：`ErrInvalidParam=40001`（HTTP 400） / `ErrRateLimitExceeded=42900`（HTTP 429，登录/改密锁定与限流共用，U5/U6/CL64）/ **`ErrPriceMismatch=40002`**（HTTP 409，下单价格复核失败：客户端 `snapshot_price` 与服务端实时价不一致，响应须回带**差异行的**最新价（经 `details` 承载，CR2 ② / E5）；CR2 / FE14 / OR16「不落库、不消耗幂等键」的判据即本码）/ `ErrMoqNotMet=40003`（HTTP 400，逐行 `qty ≥ moq` 不满足，CR2 ②，回带**不满足行**的明细，E5）/ `ErrCouponInvalid=40004`（HTTP 400，券核验不通过，CR2）；**`ErrUnauthorized=40100`**（HTTP 401，未认证 / token 过期 / 吊销——M4 / FE8）/**`ErrForbidden=40300`**（HTTP 403，M5 角色门禁与 GC8 归属校验拒绝；E10 ③ 供应商待审核 403 同此码）/**`ErrNotFound=40400`**（HTTP 404——§9.3 `order_media` 登记行缺失、U9 标签目标不存在、U18b 目标员工不存在）/**`ErrFailedPrecondition=40900`**（HTTP 409，状态机非法迁移与状态前置不满足的 REST 落地码——GC2 / 签章前置（§9.3）/ `must_change_password`（U6）/ 模板重名（PR12）/ 出运重放（E10 ④）/ 版本冲突（OR14）/ 取消竞态（OR7）一律此码；`ErrPriceMismatch`=40002 为唯一 409 例外）等 |
| E3 | 服务端错误码段 50000-50999：`ErrInternal=50000` / **`ErrUpstreamUnavailable=50200`（HTTP 502）——仅 gateway 反代层产生（上游连接被拒 / DNS 失败 / 上游提前断开，见 GW2），不参与 gRPC 映射** / `ErrServiceUnavailable=50300`（上游依赖故障/fail-closed 拒绝，如改密吊销失败、员工创建落库失败）/ `ErrStatusGatewayTimeout=50400` |
| E4 | `HTTPStatus(code) int` 错误码 → HTTP 状态映射：**取 `AppError.HTTPStatus` 字段**（每个哨兵自带该字段，`pkg/apperr` 由哨兵清单在包初始化时派生映射表，故字段与映射表结构上不可能漂移）；E2 / E3 各码的状态以其行内标注为准（如 `ErrPriceMismatch`=40002→409 是 4xxxx 段唯一 409、`ErrUpstreamUnavailable`=50200→502 是唯一 502 来源，见 GW2）。**兜底规则：未登记码 4xxxx→400、其余→500**。**503 与 504 必须独立成码**，不可笼统兜成 500；**502 仅由 gateway 反代产生、不得用于业务语义** |
| E5 | `ErrorResponse`：`Code` / `Message` / `TraceID` / **`Details json.RawMessage`（可选）**（均含 `json` tag，`details` 带 `omitempty`），提供 `NewErrorResponse(appErr *AppError, traceID string) *ErrorResponse` 构造函数（`appErr` 为 nil 时按 `ErrInternal` 处理，响应构造处不得 panic）。**`Details` 不承载任意 Go 值**：携带明细只能经 `NewErrorResponseWithDetails(appErr *AppError, traceID string, details any) *ErrorResponse` 写入，出口内先 `json.Marshal(details)`、再以 JSON 原始字节落字段——响应体作为一个整体走 `json.Marshal`，`Details` 若直接承载任意值，一旦遇到不可序列化的值（`func` / `chan` 等）会整包失败、连 `trace_id` 一起丢失（2026-09-20 修正）；`details` 为 nil 或序列化失败时降级为无明细响应，**三字段必达**。`Details` 承载结构化明细的范围限定为**仅 CR2 ② 的价格复核与起订量复核失败回带的逐行差异行**（`sku_id` / `server_price` / `moq`，**只含差异行**），其余错误一律无明细；明细结构由调用方（order-svc）拥有，`pkg/apperr` 不引入领域类型（GC25 反向依赖）。**无明细时经 `omitempty` 省略**，对外保持 `code` / `message` / `trace_id` 三字段形态（FE7）；序列化使用 `json.Marshal` |
| E6 | `TraceIDFromCtx(ctx) string` 从 OTel span context 提取 trace_id，判据为 span context 是否携带 trace_id（与 `pkg/logger` L12 / L13、`pkg/otelx` OT5 同源）。**ctx 为 nil 或无 trace_id 时返回空字符串，不 panic**（与 L13 同一降级句式，便于三处口径统一引用） |
| E7 | **gRPC 状态码 → REST 码 / HTTP 的完整映射（本条为唯一清单；`pkg/apperr` 依此实现，不再外部授权给方案文档）**：`InvalidArgument`→`ErrInvalidParam`（40001 / 400）/ `FailedPrecondition`→`ErrFailedPrecondition`（40900 / 409）/ **`Aborted`→`ErrFailedPrecondition`（40900 / 409）——语义为「处理中 / 并发冲突」，E8 仍将其视为瞬态（可重试）** / `NotFound`→`ErrNotFound`（40400 / 404）/ `PermissionDenied`→`ErrForbidden`（40300 / 403）/ `ResourceExhausted`→`ErrRateLimitExceeded`（42900 / 429）/ `Unavailable`→`ErrServiceUnavailable`（50300 / 503）/ `DeadlineExceeded`→`ErrStatusGatewayTimeout`（50400 / 504）/ `Internal`→`ErrInternal`（50000 / 500）/ **`Unauthenticated`→`ErrUnauthorized`（40100 / 401）** / `Unimplemented`→501（无 4xxxx 码，网关层直返 501；**该 code 无对应 AppError**——`FromGRPCErrorWithFallback` 返回 `(ErrInternal, fellBack=false)`，已在 E7 登记故不计 E9 兜底，HTTP 状态一律经 `GRPCCodeToHTTP` 直返 501）；**未列出的 gRPC 状态码（`Unknown` / `DataLoss` / `Canceled` / `AlreadyExists` 等）一律按 E9 兜底为 `ErrInternal`（50000 / 500）**；**`codes.OK` 不纳入本映射**（这组映射只在错误路径调用，`status.Error(OK, …)` 返回 nil）。**notify-svc 专用例外（本条为唯一登记处）：** ① N5 握手 `GetUser`：`NotFound` → `ErrUnauthorized`（40100 / 401，身份无法建立，文案同验签失败）；`Unavailable` / `DeadlineExceeded`（含重试耗尽、熔断拒绝）→ `ErrServiceUnavailable`（50300 / 503），客户端按 N9 退避重连；② N39 会话列表 `ListUsersByIDs`：目录调用失败（含 `Unavailable` / `DeadlineExceeded`）→ `ErrServiceUnavailable`（50300 / 503），不返回缺姓名的半成品列表。上述例外仅替代对应 code 的通用映射，其余 code 仍按本条及 E11 处理 |
| E8 | `IsTransient(err) bool` — Unavailable/DeadlineExceeded/ResourceExhausted/Aborted |
| E9 | **未列 code 兜底（GC2 的落地）：** 未登记的 code 一律落 `ErrInternal`(50000) → HTTP 500，并输出 **WARN 审计**（带原始 error 与 `trace_id`）——避免新增错误码漏配时静默 500 无痕、或误配成 2xx。**兜底判定与审计落点：** `FromGRPCErrorWithFallback` 暴露 `(appErr, fellBack)`（`FromGRPCErrorNoFallback` 为忽略布尔的便捷包装；2026-09-20 由 `FromGRPCError` 改名，短名会诱导调用方丢弃兜底信号，见 E11）；`fellBack=true` 时调用方须在响应边界输出 **WARN 审计**（原始 error 与 `trace_id`；`action` / `resource` / `result` 取值随调用方所在服务按 L18 / L19 / L20 登记）。pkg/apperr 不依赖 pkg/logger（§2.3），自身不落日志 |
| E10 | **`message` 稳定契约：** 前端按 `message` 展示用户可读提示（FW10），且部分语义**只能**由 `message` 承载（如两种 429：冷却 vs 每日上限，CL59）——故 `message` 文案属对外契约，**变更视为破坏性变更**；新增语义优先分配新 code，而非改写既有 `message`。**契约 `message` 清单（本条为登记处，变更须回归 FW10）：** ① CL59 的两种 429 文案（冷却 "please try again later" / 每日上限 "daily send limit reached"）；② CL64 的登录与改密锁定文案 "too many incorrect password attempts today, please try again tomorrow"；③ SP1 的供应商待审核 403 文案 "supplier account is under review, please wait for admin approval before signing in"（`ErrForbidden`=40300）；④ FF7 的出运重放 409 文案 "order already shipped"（`ErrFailedPrecondition`=40900）；⑤ `ErrPriceMismatch` 响应中的价格对比提示；⑥ gateway 限流 429 文案 "too many requests, please try again later"（`ErrRateLimitExceeded`=42900 的**唯一通用文案**，IP 与角色两个维度共用；**不得携 IP / 角色等内部标识**；响应头 `Retry-After: 1`）；⑦ **M4 身份中间件 401 文案（`ErrUnauthorized`=40100 下按语义分四条、同码不拆新号）**：缺头或空 token "authorization token required" / 格式错 "invalid authorization header format" / 验签失败或过期 "invalid or expired token" / 命中吊销 "token has been revoked"（均英文，前端原样展示）；**⑧ 账号 `disabled`（禁用 / 审核拒绝终态）的登录 403 文案 "account is disabled, please contact your administrator"（`ErrForbidden`=40300；**不得与 ③ 的「审核中」文案互用**）**；⑨ `ErrFailedPrecondition`=40900 员工未改初始口令文案 "please change your initial password first"（U6 `must_change_password`）；⑩ `ErrFailedPrecondition`=40900 取消时支付在飞（`pay:idem:*:CONFIRM`=PENDING）文案 "payment is being processed, please try again later"（OR7 / PAY11 ⑤）；⑪ `ErrFailedPrecondition`=40900 券模板重名文案 "template name already exists"（含软删须提示 "template name already exists (including deleted)"，PR12）；⑫ `ErrFailedPrecondition`=40900 供应商 `pending_review` 误走 `/status` 端点文案 "account is under review; use the approve/reject endpoints"（U19）；⑬ `ErrRateLimitExceeded`=42900 登录 IP 锁定（U5 `user:login_lock_ip`，与 ② 邮箱/改密锁定分属不同触发维度、复用 ② 文案）；⑭ `ErrCouponInvalid`=40004 券核验失败文案 "coupon is not available for this order"（CR2 / PR16）；⑮ `ErrMoqNotMet`=40003 起订量不足文案 "minimum order quantity not met"（CR2）；⑯ `ErrFailedPrecondition`=40900 产品非在售文案 "product is not on sale"（PR9；**文案承载点登记（2026-11-22）：本条文案由 product-svc 在 gRPC `FailedPrecondition` 的 status message 上承载，REST 面不保证透传——`pkg/apperr.FromGRPCErrorWithFallback` 对已登记 code 一律返回哨兵副本，`message` 取哨兵默认值 "failed precondition"，故 order-svc `POST /api/v1/orders`（CR2 ②「本步无需额外分支」）命中非在售产品时对外文案为哨兵默认值。前端按 `code=40900` + 无 `details` 判「下单前置不满足」并引导回产品页，不得依赖本条文案；本条仍为 product-svc gRPC 侧的契约文案，不得改写**）；⑰ `ErrInvalidParam`=40001 订单明细超百行文案 "order items cannot exceed 100"（CR2 / CL25）；⑱ `ErrInvalidParam`=40001 口令强度文案 "password too weak: 10-128 characters containing letters and digits"（U25 长度上界 2026-11-03 落地时由 "at least 10 characters…" 改写；本条为口令强度类 400 的唯一契约文案，注册（U2）/ 改密（U6）/ 自助重置（U6）/ 员工创建（U18）四个入口共用；员工创建端点另有同义文案 "password must be 10-128 characters and contain letters and digits"，两处语义一致、均为 40001）；⑲ `ErrForbidden`=40300 notify-svc WS 握手拒绝文案 "no sales assigned yet, please wait for assignment"（客户无绑定销售，notify-svc N5；浏览器读不到握手响应体，该文案仅供日志与排障，前端展示文案由 CL18 自带）。**语言口径（2026-09-20 裁定）：** 上述契约文案与 `pkg/apperr` 哨兵的默认 `message` **一律英文**，调用方 `WithMessage` 覆写时同样用英文；前端按 `message` 原样展示（FW10），不得本地改写或另译 |
| E11 | **调用方兜底审计（E9 的落地要求，2026-09-20 新增）：** gRPC 出站调用的错误映射点**除 E7 已登记的 notify-svc N5 / N39 专用映射外，一律使用 `FromGRPCErrorWithFallback`**；专用例外只覆盖 E7 列明的 gRPC code，其他 code 仍须走该函数，并在 `fellBack=true` 时输出 **WARN 审计**（带原始 error 与 `trace_id`；`action` / `resource` / `result` 按所在服务按 L18 / L19 / L20 登记）。**`FromGRPCErrorNoFallback` 的合法用途仅限「非 gRPC 出站、无需兜底审计」的映射点**（如由 DB / 外部 HTTP 错误映射而来、或调用方已自行输出等价 WARN 的场景）；**禁止把 `FromGRPCErrorNoFallback` 作为 gRPC 出站的映射出口**——它会丢弃兜底信号，使未登记 code 静默 500 且无痕（违反 E9）。需在各自服务实现阶段按本条改造的既有调用点：`user-svc` → `ca-svc` 的 `IssueCertificate` / `RevokeCertificate` / 证书补发 / `VerifySignature`（`services/user-svc/internal/service/register.go` 与 `certadmin.go` 共 4 处）。`pkg/apperr` 自身不落日志（§2.3）（适用面：user-svc / **product-svc** / order-svc / gateway / **notify-svc**（全部 gRPC 出站；product-svc 含 `GetUser` / `ListUserIDsByRole` / `ListUsersByIDs`；notify-svc 的三个出站方法同名，兜底审计的 `action` 按调用点取 L18 notify-svc 组——N38，2026-11-24 补登记）） |
| E12 | **错误响应体构造唯一出口：`apperr.NewErrorResponse`（2026-09-20 新增）：** 任何 REST / SSR 错误响应**必须经 `NewErrorResponse` 构造**，禁止用 `gin.H` / map 字面量手工拼装 `code` / `message` / `trace_id`（含 `pkg/middleware` 的限流分支与 gateway 反代分支）——避免 E5 结构变更时出现漏改分支、口径分叉。`Retry-After` 等响应头由调用方在同类中间件内另行设置，不进构造函数。**携带明细时必须经 `NewErrorResponseWithDetails`（E5），禁止先构造再直接给 `Details` 字段赋值**——后者正是把不可序列化值塞进响应体的入口（适用面：gateway / 6 个 REST 服务 / `pkg/middleware`） |
| E13 | `GRPCCodeToHTTP(code codes.Code) int` — gRPC status code → HTTP 状态的公开映射出口：**以 E7 的映射表为唯一来源**（与 `FromGRPCErrorWithFallback` 共用，故两处 HTTP 口径同源、不会漂移）：已登记 code 取对应哨兵的 `HTTPStatus`；`Unimplemented` 直返 501；未匹配 code 返回 500。**REST 边界把 gRPC code 转 HTTP 时，除 E7 已登记的 notify-svc N5 / N39 专用映射外，必须经本函数，不得各处自建映射表**（含 E7 中「`Unimplemented` 无对应 AppError、其 HTTP 状态一律经本函数直返 501」的规定——调用方若直接取 `FromGRPCErrorWithFallback` 返回值的 `HTTPStatus`，会把该场景错报为 500，本函数是该分支的唯一正确取值途径）|

### 3.4 pkg/health — 健康检查端点

| # | 需求 |
| --- | ------ |
| H1 | `HealthHandler()` — `GET /health` 返回 `{"status":"ok"}` + 200，不做依赖检查 |
| H2 | `ReadyHandler(deps ...NamedChecker)` — **并行**执行全部 checker（每个独立 2s 超时，总耗时 = max 而非 sum），全部通过返回 `{"status":"ready"}` + 200 |
| H3 | 任一 Checker 失败返回 `{"status":"not ready","errors":[...]}` + 503 |
| H4 | `NamedChecker` 接口：`Name() string` + `Check(ctx context.Context) error`（Name 供失败日志定位依赖），每 Checker 超时 2s；**checker panic 一律视为该依赖检查失败**（pkg/health 内 recover 并记 WARN，逃逸会终止整个进程——checker 跑在 errgroup / 轮询协程里，`gin.Recovery` 覆盖不到）。**nil checker 同 panic 一律收敛**（`RegisterGRPCHealth(s, nil)` / `ReadyHandler(nil)` 时 `checker.Name()` 对 nil 接口触发 panic，由 `checkWithRecover` 同一路径收敛为「unknown: panic: …」错误条目、readiness 置 NOT_SERVING，上层无需预先判 nil）；recover 分支内 `logger.L()` 未初始化时的二次 panic 也需被内层 recover 兜住（ST8 已保证 bootstrap 顺序 logger → …，但 pkg/health 作为通用组件不依赖调用方 bootstrap 顺序）。**配套实现约定：** ① `NamedChecker` 嵌入无名的 `Checker`（仅 `Check(ctx) error`）作为接口基座，**`Checker` 不作为注册入口**——注册一律用 `NamedChecker`；② WARN 取源为**可替换的包级变量**（默认 `logger.LFromContext`），供测试注入 observer core 断言「panic 已留痕」、注入 panic 实现覆盖「logger 未初始化不逃逸」两条分支 |
| H5 | 内置 Checker（**构造函数返回 `health.NamedChecker`，具体类型不导出**）：`health.NewMySQLChecker(db *sql.DB)` / `health.NewRedisChecker(client *redis.Client)`；Kafka 检查器位于独立子包 **`pkg/health/kafkacheck`**，装配名为 **`kafkacheck.NewChecker(client Client)`**，其 `Client` 为**仅含 `Brokers() []*sarama.Broker` 的窄接口**（`sarama.Client` 天然满足，测试可注入替身）；独立子包避免不使用 Kafka 的服务引入 Sarama 依赖，**不得再写 `health.NewKafkaChecker` / `health.KafkaClient`**。Kafka 全部未连接时须保留 broker 底层原因（`Connected()` 的 `connErr`，如 dial 失败） |
| H6 | `RegisterGRPCHealth(server *grpc.Server, checkers ...NamedChecker) (*health.Server, func())` — 为 gRPC 服务注册 gRPC Health Checking Protocol，**登记两个 service 名（常量由 pkg/health 导出）**：`LivenessServiceName`（空服务名，规范默认）**恒 SERVING、不做依赖检查**；`ReadinessServiceName`（`"ready"`，K8s readiness 探针 `service: ready`）**由依赖状态驱动**——传入 checkers 时启动后台协程**每 5s 轮询**，任一失败置 `ReadinessServiceName` = NOT_SERVING、全部恢复切回 SERVING，**启动时立即首检**（异步、不阻塞主线程；**checkers 切片在注册时克隆**——调用方以 `slice...` 传入后改写原切片不影响轮询协程，也不与调用方产生数据竞争）——首检与 5s ticker 同处后台协程内，`RegisterGRPCHealth` 返回时首检可能尚未完成，此时 readiness 为初始预置 SERVING；多 checker 串行 fail-fast 下首检耗时上限 = checker 数 × 2s，拖长时可超过 5s tick 周期，ticker 频道缓冲为 1、多余 tick 丢弃，下一轮紧接上一轮完成后触发）；返回的 cleanup **依次**执行：（1）取消内部 ctx、（2）**最多等 `shutdownWait`（5s）**阻塞等待轮询协程退出——**超时记 WARN 并继续第（3）步**（忽略 ctx 的 checker 可能永久阻塞，无上界的等待把关停整体拖到 `terminationGracePeriodSeconds` 到点被 SIGKILL，并阻塞 ST9 后续 outbox → metrics 步骤）；（3）**调 `hs.Shutdown()`** 广播 NOT_SERVING 给已开 Watch 的流式客户端触发主动关闭（避免 `grpc.Server.GracefulStop()` 等 Watch stream 自然断开拖到 `terminationGracePeriodSeconds` 上限），**cleanup 幂等**——`cancel()` 标准库幂等 / `<-done` 对已关闭 channel 立即返回 / `hs.Shutdown()` grpc-go 内部对已 shutdown 服务为安全 no-op，可安全多次调用（**含上述等待超时分支**：超时后重复调用仍只走一遍 cancel → Wait（即时返回）→ Shutdown（no-op））（由装配层在进程退出前 defer，不得在装配函数内 defer）；**不传 checkers 时 cleanup 仅调 `hs.Shutdown()`**（无轮询协程可等，仍需广播优雅收尾）。**两个 service 名都必须登记**（含无 checker 的情形）：health.Server 对未登记 service 的 Check 返回 NotFound，探针会直接失败。**配套导出：** ① `SERVING` / `NOT_SERVING` 为 grpc-go 健康状态常量的别名导出，供调用方判定响应；② `RegisterGRPCHealthInterval(server, interval, checkers...)` 为同 `RegisterGRPCHealth` 但**轮询间隔可配置**的变体，**供测试与特殊环境注入短间隔**（避免测试真等 5s 周期），`interval <= 0` 即 panic（注册前校验） |


**各服务 readiness 的 checker 装配清单（本表为唯一事实源，`pkg/health` 只提供机制、不决定装什么；实现阶段按本表装配，不一致即视为部署缺陷；新增服务或调整组合须回写本表）：**

| 服务 | HTTP `/ready` checker | gRPC readiness checker | 排除规则与依据 |
| --- | --- | --- | --- |
| gateway | 不传 checker（`ReadyHandler()` 恒 200） | 不适用（非纯 gRPC 服务） | 自有依赖（Redis 限流计数器 / 吊销检查、ES 只读查询）均为可降级项，且无自有 DB；按「可降级依赖不进 readiness」不传 checker（GC1 / GW17） |
| user-svc | `NewMySQLChecker` | `NewMySQLChecker` | **Kafka 排除**：outbox 先落 MySQL，事件由后台 worker 补投（GC1 ①）；**Redis 排除**：GC37 故障降级放行（GC1 ①） |
| product-svc | `NewMySQLChecker` | 不适用 | **Redis 排除**：M4 吊销检查 fail-open，券幂等以 MySQL UNIQUE 为权威，leader 故障按 GC28 跳过，预签名限流故障只影响媒体写路径；**Kafka 排除**：#25 / #26 丢失不影响券可用性，`order.completed` 消费失败按 OB7 重试 / 死信；**S3 排除**：仅媒体预签名与回流受影响，产品 / 券核心读写及既有公开图片不由本服务代理，不得因媒体依赖故障摘下整个服务 |
| order-svc | `NewMySQLChecker` | 不适用 | **Kafka 排除**：outbox 先落 MySQL（GC1 ①）；**Redis 排除**：M4 吊销检查 fail-open（GC37）、leader 抢锁失败跳过并告警（GC28 ⑤），均为可降级项 |
| sourcing-svc | `NewMySQLChecker` | 不适用 | 同 order-svc（GC1 ① 已登记 Kafka 排除；Redis 为只读吊销检查 + leader 锁，按 GC37 / GC28 ⑤ 可降级排除） |
| payment-svc | 不适用（纯 gRPC） | `NewMySQLChecker` + `NewRedisChecker` + `kafkacheck.NewChecker` | **口径明确**：payment-svc 经 OB8 直接发布、不经 outbox，Kafka 故障即事件丢失且无 outbox 兜底，**须纳入 readiness**；MySQL / Redis 为支付核心依赖，一并纳入 |
| ca-svc | 不适用（无业务 HTTP server） | `NewMySQLChecker` | **Redis 排除**：CA5 允许 Redis 故障时降级为纯 MySQL status 检查 |
| notify-svc | MongoDB ping checker（本服务按 H4 `NamedChecker` 接口自建，`mongo.Client.Ping`） | 不适用 | **MongoDB 纳入**：唯一主库（N26 / N32 / N42），故障即无法读写消息与会话；H5 内置 checker 不含 Mongo，由本服务按 H4 接口自建、**不新增 `pkg/health` 公共件**。**Redis 排除**：M4 吊销检查 fail-open（GC37）、Pub/Sub 订阅降级；**Kafka 排除**：消费失败按 OB7 重试 / 死信，不让 broker 抖动摘下整个服务 |
**装配纪律：** 本表各行均为确定口径，计划编制与实现阶段按本表逐服务装配，**不得留白、不得另立组合，也不得默认把可降级依赖塞进 readiness**（那等于让任一依赖抖动直接摘流量）。调整任一服务的组合须先回写本表；实现机制（handler / `NamedChecker` 接口 / 超时 / gRPC Health 注册）以 H1–H6 为权威源，跨服务附加口径以 GC1 为准。


### 3.5 pkg/jwtx — JWT 工具

| # | 需求 |
| --- | ------ |
| J0 | **JWT_SECRET 注入约定**：所有服务从 `viper.GetString("jwt.secret")` 读取密钥；`pkg/jwtx` 所有函数接收 `secret string` 参数，不持有全局状态、不读环境变量；禁止调用方传入字面量。**例外（仅 M4 一次性告警，实现位于 `pkg/middleware`）：** `middleware.JWTAuth` / `middleware.JWTAuthWithRevocation` 为兑现「开发模式首请求 WARN 提示共享对称密钥模型」可读取 `LOG_MODE` 显示模式开关并持一个进程内一次性标志（`sync.Once`）——该标志与其所读的模式值不属密钥/凭据状态，不构成对本条「不持有全局状态/不读环境变量」的违反（密钥本身仍只能由参数注入） |
| J1 | `GenerateAccessToken(userID, role, regionID, secret)` — HS256，15 分钟；`regionID` 为 J12 要求的 `region_id` claim 来源。`secret` 为空返回 `ErrEmptySecret`、`userID` 为空返回 `ErrEmptySubject`、`role` 非 6 角色白名单返回 `ErrInvalidRole`、`regionID` 不在 1–9 返回 `ErrInvalidRegion`（均为服务端/装配错误，调用方不得归 4xx 用户输入；区域值域唯一判据为 `pkg/locale.ValidRegionID`） |
| J2 | `ValidateAccessToken(tokenString, secret, prevSecret...)` — 返回 Claims（用户标识取 `sub`）或区分过期/签名无效/格式错误；`prevSecret` 为 J12 轮换期前驱密钥（可省略），验签先当前后 prev；`secret` 为空时同返 `ErrEmptySecret`（防以空密钥验签放行伪造 token）；**错误兜底归类**：其余一切客户端可构造输入（`iss` / `aud` 不符、缺 `exp`、算法不符、`iat` 晚于当前时刻、claims 类型不符）**一律归 `ErrTokenMalformed`，不得返回裸 error**——裸 error 会被调用方误映射为 503 服务端故障 |
| J3 | `GenerateRefreshToken() (string, error)` — **不透明随机串**（32B `crypto/rand` → base64url），7 天；**不是 JWT、不经 `JWT_SECRET` 签发**（GC35）。服务端只存 `SHA-256(token)` 哈希：校验即对提交串求哈希 → 经 `user:refresh_lookup:{token_hash}` 反查 `user_id`（GC17 附表 A）→ 读 `user:refresh:{user_id}:{token_hash}` 条目，不存在即拒绝 |
| J4 | `HashRefreshToken(token string) string` — 返回 `SHA-256(token)` hex，**直接作为 Redis key 后缀**（`user:refresh:{user_id}:{token_hash}`）与反查键名（`user:refresh_lookup:{token_hash}`）（GC35 / GC36）；无 `ValidateRefreshToken`（不透明串无签可验） |
| J5 | ~~`UserIDFromToken()` / `RoleFromToken()` / `RegionIDFromToken()` 便捷提取~~ **（2026-09-24 收口：便捷提取随 M4 身份中间件迁出本包——`UserIDFromToken` / `RoleFromToken` 与 M6 的 `CtxUserID` / `CtxUserRole` 重复，一律用 M6 的 `middleware.CtxUserID` / `middleware.CtxUserRole`；`region_id` 取用面为 `middleware.CtxRegionID`（未认证返回 0，0 非合法区域，见 pkg/locale）。本号留号不删）** |
| J6 | ~~`JWTAuthMiddleware(secret) gin.HandlerFunc` — Bearer token 验证，失败返回 401~~ **（2026-09-24 并入 M4：实现为 `middleware.JWTAuth(secret, prevSecret...)`（完整口径 `middleware.JWTAuthWithRevocation`），见 §3.8 M4。本号留号不删）** |
| J7 | ~~验证通过后设 `user_id` 和 `role` 到 Gin context~~ **（2026-09-24 并入 M4：另设 `region_id`；取用见 M6 的 `CtxUserID` / `CtxUserRole` / `CtxRegionID`。本号留号不删）** |
| J8 | Refresh token rotation：每次刷新签发新 token，旧条目状态由 `active` 翻转为 `used` + `used_at`，**保留至原 TTL 到期、不得提前删除**（GC36）。服务端只存 `SHA-256(token)` 哈希，禁止明文 |
| J9 | **复用检测（修正：窗口内不得新发）：** 收到状态为 `used` 的 token 时——**60s 内**视为同一设备的重试/并发刷新，**返回该条目 `replaced_by` 所指向的已签发 token（同一条，不新发）**——**若 `replaced_by` 指向的条目已 `used`（链式 rotation：`token1 → token2 → token3` 后再复用 `token1`），则沿 `replaced_by` 链回溯至当前 `active` 条目并返回该条目的 token**（`used` 条目的 `payload` 密文已按 J13 摘除，无法重建其明文，故不可直接返回已 `used` 的那一条）；**链断裂或整链无 `active` 条目时（回溯上限 16 跳——超长链 / 成环同按链断裂降级，防无界 Redis 往返，2026-10-25 登记）**，按下方 `replaced_by` 缺失的同款口径降级为窗口内正常 rotation 新发 + WARN + 审计（**审计落 user-svc U24**：`action=refresh` / `result=reuse_detected`，L18 / L19），不计异常；**超过 60s** → 判定为凭据泄露，WARN + `refresh_token_reuse_total` 递增，处置见 J10。`replaced_by` 缺失（脏数据）时降级为窗口内正常 rotation 新发 + WARN + 审计（**审计落 user-svc U24**：`action=refresh` / `result=reuse_detected`，L18 / L19），不得直接判泄露。存储为 `user:refresh:{user_id}:{token_hash}` Hash（字段 `status` / `rotated_from` / `replaced_by` / `payload` / `created_at` / `used_at`，TTL 7d，GC17 / GC35）+ `user:refresh_idx:{user_id}` Set（TTL 随 SADD 刷新至与最新条目同寿命，GC17），**支持多设备同时在线**（N11） |
| J10 | **异常吊销：首次判定复用即吊销该用户全部 refresh token + 告警**（不设累计阈值）。吊销经 `user:refresh_idx:{user_id}` Set 枚举后批量删除 Hash 键；Set 异常缺失时以 `SCAN user:refresh:{user_id}:*` 兜底枚举 |
| J11 | WebSocket 认证共享：notify-svc 使用同一对称密钥验签（握手实现见 notify-svc N2，校验口径同 M4，不另建一套） |
| J12 | **access token 全量契约（GC34 的落地）：** 固定 **HS256**、**拒绝 `alg` 非 HS256**（含 `none`）；claims `sub`(user_id) / `role` / `region_id` / `token_type` / `iat` / `exp` / `iss=ceramic-trade` / `aud=ceramic-trade-web` **逐项校验**（`region_id` 为用户所属区域，服务端计价的区域来源分两处（**非单值来源**）——**浏览态**（PR4 / PR9 REST）取 JWT `region_id` claim、**下单复核**（CR2）由 order-svc 取 `GetUser` 权威 `region_id`；二者因区域变更触发 `RevokeAll`（U18 / U19）而收敛，短暂不一致时表现为 `price_mismatch` 阻断下单而非错价；区域变更须 `RevokeAll`，U18 / U19）；access 15min。**双密钥轮换：** `JWT_SECRET` + `JWT_SECRET_PREV` + `kid` 头（当前 `k1` / 前驱 `k0`），**签发只用当前、验签先当前后 prev**，`prev` 保留 ≥15min（覆盖 access 寿命，避免轮换即全量强制重新登录）；`JWT_SECRET` ≥32B base64 经 Secret 注入（J0）。**claims 全集即上列 8 项（`sub` / `role` / `region_id` / `token_type` / `iat` / `exp` / `iss` / `aud`）——不签发 `jti` / `nbf`**（SP3 同口径；无预签发 / 宽限场景，`nbf` 无签发来源）；**`iat` 为必需 claim**（缺失或晚于当前时刻一律拒绝，验签侧同归格式错），GC37 的吊销比较以此为唯一时间基；`region_id` 值域（1–9）随逐项校验一并判定（claim 字段类型为 `int8`：越界值如 `300` 在 JSON 反序列化阶段即失败，构成值域校验的前置 fail-closed 防线）。**`kid` 决定验签密钥：** 标 `k0` 的 token 只认前驱密钥（未配置 `prev` 即拒绝），缺省 / 未知 `kid` 才按「先当前后 prev」——不得用当前密钥放行标 `k0` 的 token |
| J13 | **refresh token 的密文封装（GC35 的落地；J9「窗口内返回同一 token」的前提）：** 当前**有效条目**（`status=active`）额外以 **AES-256-GCM** 持有该 token 的密文；密钥由 `JWT_SECRET` 经 **HKDF-SHA256** 派生，**必须使用独立 info / salt 域，不得与 JWT 签名、`PAYMENT_HMAC_KEY`、`CA_MASTER_KEY` 等其他密钥用途复用**；rotation 时密文迁移至新条目并**立即从被替换条目摘除**（`used` 条目不保留）；`RevokeAll` 时随 Hash 键一并删除。密文属凭据材料，**禁止入日志**（GC46 脱敏清单）。Redis 键结构见 GC17 附表 A |
| J14 🆕 | `NewTokenValidator(secret string, prevSecret ...string) (TokenValidator, error)` — 由 secret / prev **预构建**的 access token 校验函数（**J2 验签面的热路径入口**，M4 中间件构造期取一次、每请求复用，免去逐请求重建 keyfunc 与密钥字节切片）；`type TokenValidator func(tokenString string) (*CustomClaims, error)`。**不新增 JWT 语义**：验签口径与 `ValidateAccessToken` 完全同源（同一 `parseAccessToken`，含 `token_type=access` 判定）；`secret` 为空返回 [ErrEmptySecret]，调用方（M4）须按装配错误 fail-fast |

> **多副本一致性：** J8 / J9 / J10 的判定与处置**全部基于 Redis 共享状态**（`user:refresh*` / `user:refresh_idx:*` / `user:revoked_at:*`），不依赖进程内计数，K8s 多副本下天然一致；实现时不得退化为本地缓存或本地计数。Redis 的键结构、TTL、枚举与 `RevokeAll` 落地见 **user-svc U24** 与 **GC17 附表 A**。

> **API 归属（J8–J10 的落地分工）：** J8 / J9 / J10 为**语义契约、非 API 清单**：`pkg/jwtx` **不导出** rotation 编排 API（`TokenStore` / `RotateRefreshToken` / 异常检测器等一概不导出），只导出 **J3 / J4 / J13 的算法原语**（不透明串生成 / SHA-256 哈希 / AES-GCM 密文封装）与 **J12 的验签面**（`ValidateAccessToken` 与 **J14** 的 `NewTokenValidator`）；**M4 身份中间件落 `pkg/middleware`**（见 M4 / M6）；rotation 状态机、复用判定与 `RevokeAll` 编排均落在 **user-svc U24**。`refresh_token_reuse_total` 仍由 `pkg/jwtx` 导出（GC52 既有指标），由 user-svc 在复用判定处递增。校验方（M4 / N2）只依赖 J12 验签面，不感知 rotation。

### 3.6 pkg/grpcx — gRPC 拦截器

| # | 需求 |
| --- | ------ |
| G1 | `TimeoutInterceptor(defaultTimeout)` — 默认 3s，关键操作（支付/签章）5s |
| G2 | 嵌套 deadline 传播：已有 deadline 取 `min(existing, configured)` |
| G3 | `NewCircuitBreaker(service, failThreshold, openDuration)` — service 为熔断指标 `grpc_circuit_breaker_state{service,state}` 的标签取值（`state ∈ {closed, open, half_open}`，口径同 §一 GC52；= GC43-A `SERVICE_NAME`，G5 每下游独立实例即独立标签）；连续 5 次失败 → 熔断 30s |
| G4 | 熔断状态机：Closed → Open → HalfOpen → Closed/Open。**判定口径（本条补全，G3 的 `failThreshold` / `openDuration` 落地）：** Closed 下**连续**失败达 `failThreshold`（5）→ Open 并开始 `openDuration`（30s）计时；Open **持续满 `openDuration` 后**转 HalfOpen；**HalfOpen 只放行 1 个试探请求**——成功 → Closed 并清零连续失败计数，失败 → 立即回 Open 并重置 `openDuration` 计时（**口径：仅瞬态错误（G6）计为探测失败→回 Open；下游返回非瞬态业务错误（G7）说明其可达，计为探测成功→ Closed**）；**Open / HalfOpen 拒绝期间请求不入下游**，直接返回 gRPC `Unavailable`（属 E8 瞬态集合）→ HTTP 503 `ErrServiceUnavailable`（50300，E3），调用方按 E8 判定可重试；**不得把熔断拒绝静默降级为「成功返回空结果」**；**HalfOpen 探测请求 panic 时按探测失败处理**（回 Open 并重置 `openDuration` 计时，不永久占用探测位使熔断器卡在 HalfOpen），panic 原样上抛由 recovery 中间件处理 |
| G5 | 每个下游独立熔断器实例 |
| G6 | 熔断仅计入瞬态错误（Unavailable/DeadlineExceeded/ResourceExhausted/Aborted） |
| G7 | 不计入：InvalidArgument/NotFound/PermissionDenied/FailedPrecondition |
| G8 | `RetryInterceptor(service, maxRetries)` — service 为重试指标 `grpc_retry_attempts_total{service,method}` 标签取值（= GC43-A `SERVICE_NAME`）；最多 2 次重试，仅幂等操作 |
| G9 | 支付/核销不重试；超时后通过幂等键查询结果 |
| G10 | 重试间隔指数退避 `100ms×2^(attempt-1)` + 0~20% 随机抖动、单次上限 5s（与 pkg/outbox 退避策略一致，防 thundering herd），每次重试前检查 ctx；**ctx 已终止（Canceled / DeadlineExceeded）时返回保留 `GRPCStatus()` 的错误**——`status.Code` 须为 Canceled / DeadlineExceeded，**不得退化为 Unknown**（否则服务端按码分支的 E码映射失真，客户端取消会被误判为下游故障）|
| G11 | `ChainUnaryClient(...)` 洋葱模型：**Timeout(外) → Retry(中) → CircuitBreaker(内)**，连续计数 |
| G12 | `WithRetryable(ctx)` 标记可重试；未标记的调用不被重试 |
| G13 🆕 | **服务端标准链装配点** `NewServerUnaryInterceptors(allowedCallers, validator)` 与其流式对等 `NewServerStreamInterceptors(allowedCallers, validator)` —— 各 gRPC 服务端唯一接线口，层序固定 `recovery → metrics → ServiceAuthInterceptor → protovalidate`（一元经 middleware 的 `UnaryServerInterceptor`、流式经 `StreamServerInterceptor`，流式校验落在每次 `RecvMsg`）。**两条装配错误构造期 panic：** ① `validator` 为 nil（注解静默失效，§3.9 P3）；② `allowedCallers` 过滤空串后为空（`newAllowedSet` 为 fail-closed，空名单把全部业务调用拒成 `PermissionDenied`、只留健康检查 = 服务静默不可用）。服务不得自行展开/裁剪该链；**新增流式方法必须挂流式装配点**，不得因「当前 proto 全为一元」而漏挂（否则白名单与校验静默失效，§2.5 无一元例外） |
| G14 🆕 | **客户端标准链装配点** `NewClientUnaryInterceptors(ClientChainOpt{CallerService, Downstream, Timeout, MethodTimeouts, MaxRetries, Breaker})` —— **单个下游连接**的唯一接线口，层序 `CallerServiceClientInterceptor → Timeout → Retry → CircuitBreaker`（`MethodTimeouts` 可选，按完整 RPC 方法名覆盖 `Timeout`，nil = 全方法用默认值，代码 `pkg/grpcx/chain.go` 为准）（G11 的 Timeout(外)→Retry(中)→CB(内)；身份注入只写 metadata、不参与顺序语义，置最外）。`MaxRetries=0` 跳过重试层、`Breaker=nil` 跳过熔断层（均不放宽 G12 语义）；缺身份/缺下游/超时非正/重试为负属装配错误，构造期 panic。**服务不得再手写 `ChainUnaryClient(各层...)` 展开**（层序与标签口径的唯一来源） |
| G15 🆕 | **指标注册的唯一 fail-fast 校验点** `ValidateRegistration() error` —— 本包三个指标（`grpc_circuit_breaker_state` / `grpc_retry_attempts_total` / `grpc_server_handled_total`，GC52）在 `init()` 注册时若遇到同名指标被**其他收集器顶替**，只能静默跳过（链接顺序不确定、logger 未就绪），后果是本包计数器自增而采集端不可见（监控 fail-silent）。故各 gRPC 服务须在**logger 就绪后调用本函数一次**，返回 error 即启动失败。**幂等**（重复调用、测试 Unregister 后回补均返回 nil），可安全重复调用。本条是 G13 / G14 两个装配点之外的**第三个必接线点**——仅按 G13 / G14 装配的服务会漏掉它 |
| G16 🆕 | **`Get*Stats` 透传鉴权的唯一实现点** `NewStatsAuthenticator(serviceName, secret, prevSecret string, allowedRoles ...string) *StatsAuthenticator` + `(*StatsAuthenticator).Authenticate(ctx) (*jwtx.CustomClaims, error)`（配套 `MDKeyAuthorization` = `"authorization"`、`StatsViewerRoles()` = sales / inspector / admin / senior_admin）—— gateway Dashboard 按 GW6 以 metadata 透传终端用户 JWT，**五个 `Get*Stats` 服务端一律取本件做「验签 + 角色门禁」，不得在各自 `internal/grpc` 内手搓一份**（原 user-svc / product-svc 两份同值 `requireStatsViewer` 已收敛到本件）。**形态 = handler 入口显式调用、不是拦截器**：G13 的标准一元链层序固定、服务不得裁剪，故按方法选择性使用的身份前置不进链。**装配期 fail-fast（构造期 panic）**：`secret` 为空、或 `allowedRoles` 过滤空串后为空（与 G13 空白名单同款 fail-closed——静默放行等于门禁失效）。**运行期判定**：缺 incoming metadata / 缺 `authorization` 键 / 去 `Bearer ` 前缀后 token 为空 / 验签失败（过期、算法不符、签名无效、`kid` 不匹配）/ 角色不在集合 → 一律 `codes.PermissionDenied`（GW6：不降级返回全量、不返回部分聚合）；验签「先当前密钥、后 prev」依 J12；返回的 claims 供调用方按 `sub` 做数据范围过滤（order-svc OR10 的 `role=sales → 仅本人名下`）。**角色包含关系**：`allowedRoles` 含 `admin` 而不含 `senior_admin` 时自动追加，与 M5 同源（GC54 唯一包含关系，其余角色不做隐式扩展）。**适用面**：仅 5 个 `Get*Stats` 服务端按需构造（order / user / product / payment / sourcing-svc）——**ca-svc 不构造即无验签消费点，不改变 GC43-B ca-svc 行「不校 `jwt.secret`」的结论**；本件也不校 `user:revoked_at`（GW6「现状保留」句不变） |

> **健康检查豁免（`ServiceAuthInterceptor` / `ServiceAuthStreamInterceptor`）：** 两拦截器对方法路径前缀 `/grpc.health.v1.Health/` **放行白名单校验**（DP3a 纯 gRPC 服务就绪探针）。原因：K8s 原生 gRPC 探针与 grpc_health_probe 均不携带 `x-caller-service` metadata，不豁免则健康探测恒返 `PermissionDenied`、Pod 被误判 NotReady。豁免**仅覆盖健康探测方法**，不放宽任何业务方法；`newAllowedSet` 不纳入空串，保证无身份的业务调用 fail-closed。

### 3.7 pkg/db — 数据库轻量封装

| # | 需求 |
| --- | ------ |
| D1 | `NewMySQL(ctx context.Context, dsn string) (*sql.DB, error)` — 连接池：MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping。**ping 预算取 `min(ctx 剩余时间, 3s)`**（ctx 由调用方注入：服务启动传启动 ctx、测试传已取消 ctx；`ctx` 为 nil 直接 error，不 panic）；失败即关闭连接池并返回 error（不返回半可用的 `*sql.DB`），日志脱敏见 D10 |
| D2 | `ScanRows(rows, dest)` — 列名→结构体字段映射，dest 为 `*[]*Struct` |
| D3 | 无匹配列的 tag 跳过不报错；无对应列保持零值 |
| D4 | 仅平铺列→平铺 struct，不支持嵌套/关联。不引入 ORM。**实现须显式拒绝**：字段（含嵌入）为嵌套 struct 时返回带字段名的 error，不放任其静默保持零值；`time.Time` 与 `database/sql` 包类型（`sql.Null*` 族、含其指针）为放行的平铺类型 |
| D5 🆕 | `Paginate(page, pageSize int) (limit, offset int, error)` — 分页参数标准化：默认 pageSize=20（`pageSize<=0` 先归一化），最大 100，超限返回 error（**400 由调用方映射**——本包依赖仅 `logger`，不引入 `apperr`，库层一律返回裸 error）；`page==0` 归一化为 1，`page<0` 返回 error，**`page` 上界 1,000,000**（与 proto 注解 `buf.validate` 的 `lte:1000000` 同值，`pkg/db` 为该数值的权威源，不得单独收紧）（防 `(page-1)*pageSize` 溢出成负 `OFFSET` 而变 500）。**本条为 GC23 分页数值的实现权威源**。响应须含 `total`/`page`/`page_size`（调用方负责 COUNT 查询获取 total） |
| D6 🆕 | `InClause(prefix string, values []any) (query string, args []any, err error)` — IN 子句展开，自动生成 `?` 占位符并拼接 args。空 column 或空 values 返回 error；**列名须匹配 D13 的标识符正则**，否则返回 error（GC7） |
| D7 🆕 | `InsertRow[T any](ctx context.Context, exec Execer, table string, src *T) (sql.Result, error)` — 基于 `db:` tag 反射生成 `INSERT`；`Execer` 接口（`ExecContext`）由 `*sql.DB` 与 `*sql.Tx` 共同实现。**零值字段（0 / "" / false / nil 指针 / 零值 time.Time）跳过不写入**，交由数据库默认值填充；NOT NULL 且无默认值的列调用方必须显式赋非零值。**表名与列名均须匹配 D13 的标识符正则**，否则返回 error（GC7） |
| D8 🆕 | `WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error` — 事务辅助：自动 Begin/Commit/Rollback，fn 返回 nil 才 Commit，否则 Rollback 并传播 error。panic 时仍 Rollback 后**原样重抛**。**Rollback 自身失败时**：fn 的 error 仍可被 `errors.Is` 判定，回滚错误一并回传；panic 路径下只记录日志，不得覆盖原 panic。**实现不得因日志组件未就绪而 panic**（库的错误路径不得替换调用方的 error / panic） |
| D9 🆕 | `UpdateWithVersion(ctx context.Context, db *sql.DB, opt UpdateVersionOpt, args ...any) (bool, error)` — 乐观锁更新：`UpdateVersionOpt{Table, Set, Where, Version}` 显式组装 SQL，自动注入 `SET version = version + 1` 和 `AND version = ?`。**表名须匹配 D13 的标识符正则**（GC7）。`RowsAffected==0` 返回 `(false, nil)`（版本冲突，非错误）；**`RowsAffected` 自身报错不得按版本冲突处理**，须返回 error |
| D10 🆕 | `MySQLDSN(user, password, host string, port int, dbName string) string` — 6 个持库服务的 DSN 唯一拼装点（`helm/.../deployments.yaml` 按此口径描述启动流程），参数固定 `charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC`：`charset` 对应 GC40（`utf8mb4`）；`parseTime` + **`loc=UTC` 保证应用侧 `time.Now()` 与 DB 侧 `NOW()`/`NOW(3)` 同为 UTC**（outbox `next_retry_at`、`processed_events` 清理依赖此一致性，服务端时区由基础设施显式钉 `+00:00`）；`timeout=5s` 为连接建立超时。**DSN 含口令，禁止入日志**——需记日志时用脱敏形式（`user:****@host…`，口令可含 `@`，须以最后一个 `@` 为 userinfo 结束符，GC46） |
| D11 🆕 | `ScanValues[T any](rows *sql.Rows, dest *[]T) error` — 单列多行扫描（如 `SELECT id FROM …`），只取每行首列，多余列丢弃 |
| D12 🆕 | `ScanValue[T any](row *sql.Row, dest *T) error` — 单行首列扫描（如 `SELECT COUNT(*)`）；`sql.ErrNoRows` 原样返回不包装 |
| D13 🆕 | `ValidTableName(s string) bool` + `ValidTableNamePattern`（常量 `^[a-zA-Z_][a-zA-Z0-9_]*$`）—— SQL 标识符（表名 / 列名）校验的唯一口径，`pkg/outbox` 复用同一来源。以**函数**（非导出变量）暴露，正则不可被外部包改写致使注入校验静默失效 |
| D14 🆕 | 子包 `pkg/db/dbtest`：`VerifyColumns[T any](db *sql.DB, table string) (missing, extra []string, err error)` —— 集成测试用，比对结构体 `db:` tag 与 `information_schema` 实际列，检模型 / schema 漂移（`db:"-"` 字段排除） |

### 3.8 pkg/middleware — HTTP 中间件

| # | 需求 |
| --- | ------ |
| M1 | 令牌桶 IP 限流：每 IP 速率可配置（默认 10 req/s，`RATELIMIT_IP_RPS`；**消费方见 GW3 装配口径**：由 gateway `cmd/config.go` 读取后经 `WithIPLimit(rps, burst)` 注入），超限 429。**「IP」取 gateway 覆盖后的 `X-Forwarded-For` 首段（GW2 口径），不得取 `RemoteAddr`**——gateway 位于 Ingress 之后，`RemoteAddr` 为 Ingress Controller Pod IP，会把全站流量算进同一个桶；**例外（R580-5）：** 请求完全无 `X-Forwarded-For`（绕过 gateway 的直连 / 本地调试与单测）时回退 `RemoteAddr`，生产路径必经 gateway，不影响上述口径；**仅认 `X-Forwarded-For` 首段与回退 `RemoteAddr` 两级来源，`X-Real-IP` 不作为限流键来源（伪造该头不得换桶，实现不依赖 gin 可信代理配置）** |
| M2 | 令牌桶角色限流：按 JWT role 不同速率（`RATELIMIT_ROLE_RPS_<ROLE>`；**消费方见 GW3 装配口径**：由 gateway `cmd/config.go` 读取后经 `WithRoleLimitRPS(role, rps)` 注入）。**桶粒度为 per-user（key = `user_id`，同角色不同用户各自独立令牌桶）**——与审计分支 actor=`user_id`（GW16 ②）语义自洽 |
| M3 | `RateLimitMiddleware(ctx context.Context, opts ...Option) (gin.HandlerFunc, error)` Gin handler——**返回 error 供调用方 fail-fast**（非法配置：`rps < 0`、`burst <= 0`、`burst < rps`（GW3d）、`cleanupInterval <= 0`（`time.NewTicker` 不接受非正周期）一律装配期报错；调用方收到 error 应 `log.Fatal` / panic，不得带病运行）。`ipLimit=0` 表示禁用 IP 维度（合法），角色维度不配置即禁用（合法）。**`ctx` 为过期条目清理 goroutine 的生命周期**（桶表按 `cleanupInterval` 定期扫描、移除久未访问的条目以防内存泄漏）：调用方须传**服务根 context** 并在关停序列中 cancel它（cancel 早于首个请求则清理永不启动）；本包不持有全局状态、除该清理 goroutine 外不启动任何常驻 goroutine，且全维度禁用时（`ipLimit <= 0` 且未配置任何角色）直接返回纯转发 handler、不起 goroutine |
| M4 🆕 | **REST 身份中间件（各服务共用，落地方案 §13.17 身份来源口径）**：从 `Authorization: Bearer <access token>` 取 token，用 `pkg/jwtx` 的 J2 验签面（`ValidateAccessToken` / J14 的 `NewTokenValidator`）**自行验签**，提取 `user_id`/`role`/`region_id` 写入 gin.Context（失败 → 401，`ErrUnauthorized`=40100，E2；取用见 M6）；顺带校验 Redis `user:revoked_at:{user_id}`（**`token.iat` 不晚于 `revoked_at`（含同一秒，fail-closed 从严，与 J10 同款比较）** → 401；Redis 不可用时降级为仅校验 `exp` + WARN + `auth_revocation_check_unavailable_total` 递增）。**本条为 GC37 校验侧的权威源**——notify-svc 的 WS 握手（N2）与 6 个 REST 服务共用同一口径，不得各写一套。**token 级入口（2026-11-24 新增）：`middleware.NewTokenAuthenticator(secret, store, prevSecret...)` → `(*TokenAuthenticator).AuthenticateToken(ctx, token)`（返回 `*jwtx.CustomClaims`, error），与上述中间件共用同一实现（验签 → 吊销检查 → 降级口径），供 token 无法放在 `Authorization` 头的入站使用——当前唯一消费方 = notify-svc WS 握手（`/ws/chat?token=`，N1 / N2）；中间件内部改经同一实现，REST 侧行为不变。构造期 error（空 secret / nil store）由调用方 fail-fast；认证失败原因经 `middleware.UnauthorizedAppError(err)` 映射为 `ErrUnauthorized` + E10 ⑦ 的四条文案，调用方以 `apperr.NewErrorResponse` 写 401。****gateway 注入的 `X-User-ID`/`X-User-Role` 一律不参与鉴权**，仅供日志与链路标注（GW1）；**禁止任何 header 信任型身份中间件**（`X-User-*` 不得写入认证上下文供门禁消费）。**实现名：`middleware.JWTAuthWithRevocation(secret, store, prevSecret...)`（本条完整口径）/ `middleware.JWTAuth(secret, prevSecret...)`（不含吊销检查的精简入口），落点 `pkg/middleware`（`jwt.go`）；`auth_revocation_check_unavailable_total` 由本包定义。** 装配期 fail-fast：空 secret 与 nil store 一律 panic。开发模式（`LOG_MODE=development`）首请求 WARN 提示共享对称密钥模型（`LOG_MODE` 读取与进程内一次性标志属 J0 已登记例外）。secret 一律从 `viper.GetString("jwt.secret")` 读取（J0），禁止字面量；`prevSecret` 为 J12 轮换期前驱密钥。**store 调用预算 2s**（与 H4 同值）：Redis 半死（连接在、不响应）时预算到点即按 store 不可用走降级，不得把登录态请求拖到客户端超时 |
| M5 🆕 | `RequireRole(roles ...string)` 角色门禁：ctx 中角色不在允许列表 → 403（`ErrForbidden`=40300，E2）；允许列表由各服务 router 路由注册处按端点声明（AD2/AD63），入参用 `jwtx.Role*`/model 角色常量。**内置唯一包含关系（GC54）：入参含 `admin` 时自动把 `senior_admin` 追加进允许集**，路由处不必逐个补写；其余角色不做任何隐式扩展 |
| M6 🆕 | `CtxUserID`/`CtxUserRole`/`CtxRegionID` 从 gin.Context 取认证身份（由 M4 中间件写入；`CtxRegionID` 为 `region_id` claim 的取用面，未认证返回 0，0 非合法区域）；`PagingQuery` 结构（`page`/`page_size` form tag，binding 只拦负值与非法的下界 `binding:"omitempty,min=1"`）为统一分页入参（GC23 的实现权威源之一，另一权威源为 pkg/db D5），各服务列表查询结构内嵌之，避免分页校验规则多处复制；**上界（`page_size` ≤ 100、`page` ≤ 1e6——与 D5 / GC23 / `common.v1.Pagination` 注解 `lte:1000000` 同值，`pkg/db` 为该数值的权威源）与缺省归一化（`page_size` ≤0 → 20、`page` 0/未设置 → 1）一律由 `pkg/db.Paginate`（D5）判定并映射 400**——binding tag 是字符串字面量、无法插值常量，两处各写一份必然形成「同值靠注释同步」的漂移源；本包分层即「tag 拦下界、D5 拦上界」，缺任一侧均视为缺陷 |
| M7 🆕 | **可选身份中间件（product-svc 公开端点消费，2026-10-31 登记）：** 实现名 `middleware.OptionalJWTAuth(secret string, store RevocationChecker, prevSecret ...string) gin.HandlerFunc`——**无 `Authorization` 头 → 匿名放行**（不写身份 ctx，`CtxRegionID` 返回 0、`CtxUserID` 返回空串，M6）；**有 token → 与 M4 完整口径同路径**（验签失败 / 吊销命中 → 401；成功 → 写入 `user_id` / `role` / `region_id`）。装配期 fail-fast（空 secret / nil store panic）与 store 降级口径同 M4。适用面：公开端点需「登录态取 JWT `region_id` / `user_id`、未登录按默认值」的场景（product-svc `GET /products` / `GET /products/{id}` / `GET /categories`，PR3 / PR4 / §9.2）；**不得用于「携带了非法 token 也应放行」的语义**——带了 token 就必须验签通过，否则 401（防客户端持过期 token 静默降级导致计价区域错乱）。**当前消费方 = product-svc（PR3 / PR4 / §9.2），其余 REST 服务按需取用** |

### 3.9 proto/ — Proto 定义 + buf 配置

| # | 需求 |
| --- | ------ |
| P1 | `proto/buf.yaml` — lint + breaking change 检测（STANDARD lint / FILE breaking）。**登记例外：** `except: PACKAGE_DIRECTORY_MATCH` 是 P4（目录 `<svc>/v1/`）与 P5（包名 `ceramic_trade.<svc>.v1`）结构互斥的必然结果——去掉该例外后 7 个 proto 全部报错，故保留；代价是该规则对全模块失效（文件放错目录不再被 lint 拦截）。**`except: ENUM_ZERO_VALUE_SUFFIX`（2026-10-19 登记）：** `common/v1` 的 `QualityStandard` 枚举零值按 P3 登记为 `QUALITY_STANDARD_NONE=0`（数值↔名称唯一源；0 = NONE 是 U9 的合法质量等级值、非「未设置」），与 STANDARD 规则的 `_UNSPECIFIED` 后缀要求冲突；为不引入 P3 未登记的别名名称（`allow_alias` 双名会让 `String()` 与名称表对零值给出不一致结果），登记该例外。代价：全模块枚举的零值后缀检查失效——其余枚举一律沿用 `_UNSPECIFIED` 惯例，不因本例外改变 |
| P2 | `proto/buf.gen.yaml` — Go 代码生成到 `proto/gen/go/`（.gitignore）；模板设 **`clean: true`**（生成前清空各插件 out 目录，使 P4 那类「目录退役后 `gen/go/` 残留陈旧产物」不再需人工清理），代价是**不得用 `buf generate --path` 局部生成**——`clean` 会清空整个 `gen/go/`，局部生成会把未指定的包产物一并删掉，一律走整体 `make proto` |
| P3 | `proto/common/v1/` — 共享消息：Pagination / Money / TimeRange / StatsOptions（Dashboard 统计公共可选项：`top_n`）。**另含共享枚举 `QualityStandard`（2026-10-17 登记，数值↔名称映射的唯一源）：** 6 值 `QUALITY_STANDARD_NONE=0` / `_SGS=1` / `_ISO9001=2` / `_CE=3` / `_FDA=4` / `_LFGB=5`（即 U9 的 0 NONE / 1 SGS / 2 ISO9001 / 3 CE / 4 FDA / 5 LFGB），供各服务渲染与取名；**U9 仍为值域与可比较语义的权威源、PR23 仍为系数表的唯一定义处，本枚举不重复二者**；**各服务现有 `quality_standard` 数值字段（`uint32` / `int32` / TINYINT）不因本枚举改类型**（改类型即 wire 级 breaking，且 PR23 / U9 的落库口径不变）；值名一经登记不得改写（属对外契约，同 E10 精神）。**取舍：不将本词汇入 `pkg/locale`——LO1–LO3 的内容严格限定为区域 / 国家 / 语言三类，新增第四类业务词汇即破坏该包边界（材质 / 器型同此取向，其权威源在各服务 model）**。**不含 Address**——订单 / 合同地址一律为单行字符串快照（CR2 `delivery_address VARCHAR(255)`，随 CR3 落 orders 列），不做结构化拆分（CL68）；**不含 Error 消息**（gRPC 错误走 grpc/status 标准机制）；**不含排序枚举**（SortOrder / SortField 由各服务按自身排序需求定义）；**已退役字段保留 `reserved`（字段号 + 字段名双留）**——各被调服务的共享消息对「曾定义后按 §2.1「无调用点的字段一律不出 gRPC」移除」的字段，须以 `reserved` 永久标记其字段号与字段名，使后续复用该槽位的改动在 diff 上**显式可见为新增**而非静默复用退役号；`user.v1.User` 即按此登记（`reserved 5, 6, 7, 8` + `reserved "country", "region", "status", "cert_id"`，完整字段走 REST `GET /api/v1/users/me` / U21 证书列表）；**扩大解释例外（登记在案）：需求明列「不出现在某消息」但从未在该消息定义过的字段名，也一并 `reserved` 其名，把纯文字约束变成 `buf build` 可拦的机械约束（误加即报 `use of reserved message field name`）——`user.v1.User` 现为 `reserved "cert_status", "cert_issued_at"`（U10 ①）；`language` 不在此列，因它按 U10 ② 合法出现在 `UserContact`，同名并列易致阅读混淆**；**不含金额字段**——金额一律经 `common.v1.Money` 传递（GC26），被调服务 proto 不得自定义金额消息；**`Pagination` 单消息兼作请求与响应**：`total` 仅响应侧有意义（按 COUNT 填充），请求侧取值**一律忽略、不作校验**——以此避免为区分请求/响应方向而拆分消息造成的**全服务级 breaking change**（本包被 6 个服务 proto import，任何字段级改名或改号均为全服务级破坏）；`Pagination` 的嵌入面**仅限分页 List RPC**（当前仅 product-svc `ListProducts`），user-svc 的 `ListUserIDsByRole` / `ListUsersByIDs` 按 U10 / PR14 ③ 有意不分页。**校验注解执行责任（P1 lint 为声明式、非运行时）：** 本包 `(buf.validate.field)` 注解须由各被调服务在实现阶段经 `pkg/grpcx` 的 protovalidate 拦截器**装配点**生效（服务端一元/流式装配点 `grpcx.NewServerUnaryInterceptors` / `grpcx.NewServerStreamInterceptors`，G13——流式方法的注解只在挂接流式装配点后才会在 `RecvMsg` 上执行）——各服务建 gRPC server 时必须挂接，否则注解静默失效（`page_size>100` 等穿透到 SQL）。**另有两类服务端义务不因 proto 声明而免除：**① **本条仅描述 proto 声明**（消息定义、注解、共享范围），**服务端实现进度见各服务件**——proto 已嵌入 `TimeRange` / `StatsOptions` 不等于该服务的 stats handler 已实现；② `TimeRange` 的 **`start_time > end_time` 空区间处理**（U14：返回全零聚合 + WARN）由服务层承担、本包注解不拦（`Timestamp` 具显式存在性，「该侧不限」以 `nil` 表达；epoch 0 是合法边界值不得拦截）——**该判定由各 stats 服务在服务层实现（返回全零聚合 + WARN），不得留给 proto 注解**；**同名改号且本包无 wire 消费者的退役字段只留名不留号（登记在案，2026-11-06）：** `sourcing.v1.GetSourcingStatsResponse` 原字段 2 名 `pending_review` 改名为 `awaiting_selection` 并复用字段号 2，仅 `reserved "pending_review"`（S20）；此时双留号会与在用号冲突，号槽位复用由 `reserved` 名与 `buf build` 的代码评审承担。其余退役字段一律按本条原文双留 |
| P4 | proto 目录**共 7 个**：`common/v1/`（共享消息，非服务）、`user/v1/`、`product/v1/`（含优惠券服务）、`order/v1/`、`payment/v1/`、`ca/v1/`（含合同模块）、`sourcing/v1/`——**每个对外提供 gRPC server 的服务一个目录；gateway 与 notify-svc 不提供 gRPC server（§2.5 / 4.8 / §八），不设 `gateway/v1/` 与 `notify/v1/`**。现存 `coupon/v1/`（并入 product）、`contract/v1/`（并入 ca）、`review/v1/`（服务已删）、`notify/v1/`（无 gRPC server）四个目录与对应 `proto/gen/go/` 产物已清理（2026-09-15） |
| P5 | gRPC package 命名：`ceramic_trade.<service>.v1` |
| P6 | `make proto` 一键生成 |
| P7 | gRPC 文档：`protoc-gen-doc` 生成 Markdown/HTML，CI 自动产出。**文档生成独立于 `buf.gen.yaml`**——`buf.gen.docs.yaml` 为单独模板，输出到仓库根 `docs/grpc/`；`make proto` 只产 Go 代码，`make proto-docs` 才产文档，两套模板需同步维护 |
| P8 | REST API 文档：swaggo/swag 注解（OpenAPI 3.0），Swagger UI 挂载 gateway `/api/docs` |
| P9 | 废弃接口 `Deprecation: true` + `Sunset: <date>`，旧版本保留 30 天 |

### 3.10 pkg/outbox — Outbox Worker 框架

| # | 需求 |
| --- | ------ |
| OB1 | 通用 Worker 框架封装在 `pkg/outbox`，**3 个服务**（order / user / sourcing-svc）共用，各服务仅实现事件序列化接口和表名配置 |
| OB2 | Outbox 表（**列清单与类型为权威源**）：`id VARCHAR(36)` PK / `aggregate_id VARCHAR(36) NOT NULL` / `event_type VARCHAR(128) NOT NULL`(PascalCase) / `payload JSON NOT NULL` / `delivery_attempts INT NOT NULL DEFAULT 0`(上限 10) / `trace_context JSON NULL`(W3C JSON，与 OB5 同类型) / `created_at DATETIME(3) NOT NULL` / `published_at DATETIME(3) NULL` **另含** `next_retry_at DATETIME(3) NULL`（退避重试的下次投递时间，OB5）；索引 `(published_at, created_at)` / `(published_at, next_retry_at)` / `(aggregate_id)`；**认领标记列 = `next_retry_at`**（OB3 的 `claimTTL` 落点：认领即写 `DATE_ADD(NOW(3), INTERVAL 5 MINUTE)`；poll 谓词 `published_at IS NULL AND (next_retry_at IS NULL OR next_retry_at <= NOW())`（与 OB3「认领与退避截止点一律 DB 侧时钟」、与 `claim` 的 `DATE_ADD(NOW(3),…)` 比较**同源**；OB3 口径下poll/claim 的比较式即 `NOW()`），不另增列）；列清单与 `pkg/outbox` 的 `OutboxTableDDL` 对齐；**行生命周期（本条为权威口径）：`published_at IS NOT NULL` 的已投递行保留 7 天后按 `published_at` 批量删除**（与已声明索引 `(published_at, created_at)` 同向、不另建索引；删除天然幂等，多副本各跑各的、清理不需 leader 选举，认领与退避截止点仍走 DB 时钟 OB3）；未投递行永不删除（超 10 次移入 `outbox_dead_letter`，OB5） |
| OB3 | 轮询：Worker 周期读取未发布记录（`published_at IS NULL`），poll 固定按 **`created_at ASC, id ASC`** 排序，多副本并发采用**原子认领**（`claimTTL=5min` 为认领可见性超时，实现见 `pkg/outbox` 的 `claim`；**本条为认领协议唯一口径——EV6 / U22 所称 `SELECT … FOR UPDATE SKIP LOCKED` 为旧表述，一律以本机制为准**；**认领与退避截止点一律 DB 侧时钟**（`DATE_ADD(NOW(3),…)`，与 poll/claim 的 `NOW()` 比较同源，防 Pod/DB 时钟偏移——D10 仅钉时区、不保证偏移））。**聚合顺序护栏（本条为 GC19「同一聚合内事件有序」的发布端权威机制）**：认领语句以目标表自连接检查同一 `aggregate_id` 是否仍存在 `(created_at,id)` 小于目标行的未发布记录；存在则目标行 affected=0、不得认领或投递，**前序行处于退避、认领 TTL、在途发送或失败重试均不例外**；前序行发布成功，或重试耗尽移入死信并从事务内删除后，后续行才可获得认领。不同聚合可并行，单条 UPDATE 原子完成前序检查与认领，禁止多副本分别认领同聚合前后两行。**人工重放按重新插入 Outbox 时的新 `created_at` 参与当前排序，不能恢复原始业务时序，消费侧仍须按 S2 / S17 / EV1 / EV2 的持久化乱序口径收敛**。每批默认 100 行（可经 `OUTBOX_BATCH_SIZE` 注入覆盖），**不依赖 leader 选举**；间隔和批量大小通过配置注入（`OUTBOX_POLL_INTERVAL` / `OUTBOX_BATCH_SIZE`，GC43；**服务须读取注入值传入 worker，不得以 `pkg/outbox` 默认值代替**） |
| OB4 | Kafka 投递：发布到对应 topic，注入 W3C `traceparent`/`tracestate` 消息头（**默认开启**——`NewDefaultSerializer` 构造即生效，消除「调用方漏装配 → 链路静默断裂」的契约陷阱；可经 `DisableTraceInjection` 显式关闭） |
| OB5 | 失败重试：`delivery_attempts` 递增 + 指数退避（`BaseRetryDelay` 1s → `MaxRetryDelay` 30s；**含 0~20% 随机抖动后 clamp 至 `MaxRetryDelay`**），耗尽（10 次）移入 `outbox_dead_letter` 表 **`outbox_dead_letter` 列清单（权威源）：** `id VARCHAR(36)` PK / `original_id VARCHAR(36) NOT NULL`（原 outbox 行 ID，**UNIQUE**；**人工重放时的 `event_id` 即取本列**，OR20 ④）/ `aggregate_id VARCHAR(36) NOT NULL` / `event_type VARCHAR(128) NOT NULL` / `payload JSON NOT NULL` / `delivery_attempts INT NOT NULL`（死信时次数）/ `trace_context JSON NULL` / `error_message TEXT NULL`（最后一次错误）/ `original_created_at DATETIME(3) NOT NULL` / `moved_at DATETIME(3) NOT NULL`（`NOW(3)` 毫秒写入）；索引 `(moved_at)` / `(event_type)`（`original_id` 已 UNIQUE），与 `DeadLetterTableDDL` 对齐；**行生命周期（本条为权威口径）：死信行不自动清理、无 TTL**——须保留至人工重放闭环完成（OR20 ④ 重放后本行保留不删、OB9）；**同一 `original_id` 再次移入（含人工重放后再次耗尽）不得按首次写入的幂等命中吞掉：保留死信行 `id`，按 `original_id` 更新 `delivery_attempts` / `trace_context` / `error_message` / `original_created_at` / `moved_at`，使列表始终呈现本轮失败** |
| OB6 | 死信：移入后 `outbox_dead_letter_total` 递增，Grafana 告警；死信行在管理后台"待人工处理"可见，支持人工重放 |
| OB7 | **Kafka 消费端通用模式（本条为全项目权威源，GC16 只留指针）：** 由框架提供 MySQL 版实现，闭环入口 `ProcessedEvents.Process`（`processed_events` 表幂等去重 + handler 逐次独立事务的应用层重试 + `consumer_dead_letter` 库表死信 + **手动 commit 由框架驱动**：DB 终态（已标记 / 已落死信）落盘后经 `ProcessParams.Commit` 闭包提交 offset，调用方仅注册 handler 与提供该闭包），各服务不各自复制一套；**人工重放结果口径：`ProcessParams.OnDeadLetter` 在重试耗尽且死信落盘（含重复 `event_id` 幂等命中）后、offset Commit 前回调；普通消费仍可在死信终态提交 offset，人工重放必须据该回调返回业务失败，不得把既有死信的重复键幂等成功误报为 `replayed=true`**；**行内认领（本条为权威口径）：** 业务副作用自身没有 DB 唯一约束兜底、或要求业务状态与去重标记同事务的消费方（当前登记：**order-svc `payment.succeeded`**（OR6 状态推进 + Outbox 同事务）/ **sourcing-svc `order.confirmed` / `order.cancelled`**（S2 / S17 墓碑与状态推进）/ **product-svc `order.completed` 行为发券**——PR14 ① 的 `(template_id, schedule_date, customer_id)` 唯一键在行为模式 `schedule_date` 为 NULL，MySQL UNIQUE 不约束 NULL，因此无兜底），**必须**在 `RunTx` 内调框架导出的 `ProcessedEvents.ClaimProcessed(ctx, tx, eventID, eventType) (bool, error)`，把去重行与业务写入压进**同一事务**——不这样会有「handler 事务已提交、框架的 `markProcessedTx` 未落、offset 未提交、重投后二次执行」的窗口（重复发券无法回收）。返回 `true` = 首次认领、`false` = 已被认领（取 `INSERT … ON DUPLICATE KEY UPDATE event_id=event_id` 的 `RowsAffected` 1/0 判定：重复键时显式写回原值、MySQL 判「行未变化」返回 0），认领行随事务回滚一并消失，故 Process 的逐次独立事务重试不会造成永久认领；`tx` 为 nil（`DirectTxRunner` 形态）即报错而非 panic。框架的 `MarkProcessed` 仍是终态标记（重复键幂等容忍），两者**同表同 DDL 源**（`ProcessedEventsTableDDL` / `WithTable`），**服务侧不得自行对 `processed_events` 写 SQL**；**入参必填校验（`Process` 统一收口，缺项即拒、不进重试）**：`EventID` / `EventType` / `Topic` / `ConsumerGroup` 四项非空 + `RunTx` 非 nil——`ConsumerGroup` 既是本条 `consumer_dead_letter` 的 `NOT NULL` 列、又是 GC52 `kafka_dlq_total{consumer_group,topic}` 的标签维度，而 MySQL 的 `NOT NULL` 只挡 `NULL`、空串照样写入成功，故必须在入口拒绝；**payload 顶层 `event_id` 缺失的处置（本条为权威口径）：** 该情形属 §2.2 事件命名契约被上游破坏，`Process` 入口拒绝后由消费方 **WARN + 提交 offset 丢弃**——不得伪造 ID（伪造会使同一条坏事件在重投时产不同 ID、反而突破去重），**不得写 `consumer_dead_letter`**（本表 `event_id VARCHAR(255) NOT NULL` 对无 ID 事件无承载面，要为其另立取值口径须先改本条）；**消费侧重试参数（本条为权威值——场景清单「消费端重试与死信」按此断言）：** 指数退避 `BaseRetryDelay 1s → MaxRetryDelay 30s`（与发布侧同款，**同样含 0~20% 抖动并 clamp**）、**上限 5 次**（**与发布侧 `delivery_attempts` 达 10 不同义**：发布侧计投递尝试、消费侧计 handler 总调用次数（含首次），`retry_count` 落库值即该计数）、耗尽写 `consumer_dead_letter` 后**手动 commit 续消费**（不阻塞后续消息）；notify-svc 在自身 `internal/` 中实现 MongoDB 等效版本（差异：集合替代表、`event_id` 唯一索引替代 UNIQUE 列，N37；消费死信集合落盘成功后复用 `pkg/outbox.NewConsumerMetrics` 递增 `kafka_dlq_total`，GC52）。**notify-svc 是本规则的唯一 MongoDB 差异实现** **`processed_events` 列清单：** `event_id VARCHAR(255)` PK（**取值 = 事件 payload 顶层 `event_id` 字段**，产生与传递口径见 §2.2 事件命名契约） / `event_type VARCHAR(128) NOT NULL`（dot.case）/ `processed_at DATETIME(3) NOT NULL`（+ 索引）；**`consumer_dead_letter` 列清单：** `id VARCHAR(36)` PK / `event_id VARCHAR(255) NOT NULL`（**UNIQUE**，与 OB5 的 `original_id` 同构——本表无 TTL、保留至人工重放闭环完成，无 UNIQUE 时同一事件反复重投会堆积无限重复行、人工重放无法判断哪条最新） / `event_type VARCHAR(128) NOT NULL` / `topic VARCHAR(128) NOT NULL` / `consumer_group VARCHAR(128) NOT NULL` / `payload JSON NULL` / `error_message TEXT NULL` / `trace_context JSON NULL` / `retry_count INT NOT NULL DEFAULT 0` / `created_at DATETIME(3) NOT NULL`（+ 索引 `(created_at)` / `(consumer_group, created_at)` / `(event_id)`；**重投时按 `event_id` 重复键判为已达终态、幂等容忍不新增行**）；两表分别与 `ProcessedEventsTableDDL` / `ConsumerDeadLetterTableDDL` 对齐；**行生命周期（本条为权威口径，与 D10 引用的「`processed_events` 清理」对齐）：① `processed_events` 的去重只需覆盖消费位程内的重复投递，`processed_at` 早于 7 天的行按 `processed_at` 批量删除**（复用已声明的 `processed_at` 索引；删除幂等、不需 leader）；② **`consumer_dead_letter` 不自动清理、无 TTL**，保留至人工重放闭环完成（OR20 ④）；③ notify-svc 的 MongoDB 等效集合同款：`processed_events` 以 TTL 索引实现 7 天保留（与 N17 的两套 180 天 TTL 分列、不合并），消费死信集合同款不清理 |
| OB8 | 不使用 Outbox 的服务：**payment-svc**（事件仅作加速器，丢失由 order-svc 查单兜底）与 **product-svc**（优惠券通知 #25/#26）——直接发布 |
| OB9 | **已发布行清理：** `published_at IS NOT NULL` 的行**保留 7 天后删除**（与 Kafka topic 保留期对齐），由各服务 worker 每轮顺带批量 `DELETE ... WHERE published_at < NOW() - INTERVAL 7 DAY LIMIT N`（幂等、无需 leader 选举）；`outbox_dead_letter` 表**不自动清理**；**`processed_events` 保留 7 天后删除**（与 Kafka topic 保留期对齐；消费端无轮询循环，由框架 `ProcessedEvents.CleanupProcessedEvents` 提供同款批次删除，各消费服务按自身周期——每批消费后或定时器——调用，幂等、无需 leader 选举），`consumer_dead_letter` 表同样**不自动清理**（人工重放依赖，同 `outbox_dead_letter`） |
| OB10 | **实现参数（OB1–OB9 未定义项的登记落点）：** ① Kafka producer：`Producer.Timeout 5s` + `RequiredAcks=WaitForAll` + `Idempotent=true` + `Net.MaxOpenRequests=1` + Snappy 压缩；② 批内连续投递失败熔断阈值 `MaxConsecutiveSendFailures 3`——达到即放弃本批剩余记录、留待下一轮 poll（避免 Kafka 故障期 `BatchSize × Producer.Timeout` 串行阻塞拖垮优雅关闭，GC53 ④），`pkg/outbox` 可配置注入；③ 死信移入失败兜底延迟 `DLQFallbackDelay 1h`——持久化 `delivery_attempts` 并把 `next_retry_at` 推迟该时长后重试移入；**已达投递上限的记录在死信移入成功前只能重试移入，不得再次调用 Kafka 投递**；④ 已发布行清理批次上限 `CleanupBatchSize 1000`（OB9 的 `LIMIT N` 取值） |

`event_type` 命名双轨制：表内 PascalCase，Kafka dot.case（**§2.2 表的 dot.case 名即跨服务契约**），Worker 内映射。**映射全清单（本条为权威清单，发布方服务件各条目已逐一内联本映射）**——Outbox 事件 21 个（order-svc 11 / sourcing-svc 5 / user-svc 5）：`order.confirmed`→`OrderConfirmed` / `order.completed`→`OrderCompleted` / `order.cancelled`→`OrderCancelled` / `order.cancelled.notified`→`OrderCancelledNotified` / `order.qc.recorded`→`OrderQcRecorded` / `order.deposit.paid`→`OrderDepositPaid` / `contract.signed`→`ContractSigned` / `order.production.started`→`OrderProductionStarted` / `order.progress.updated`→`OrderProgressUpdated` / `order.bl.generated`→`OrderBlGenerated` / `order.shipped`→`OrderShipped` / `sourcing.review.started`→`SourcingReviewStarted` / `sourcing.supplier.selected`→`SourcingSupplierSelected` / `sourcing.published`→`SourcingPublished` / `sourcing.quote.deadline`→`SourcingQuoteDeadline` / `sourcing.cancelled`→`SourcingCancelled` / `user.name.changed`→`UserNameChanged` / `user.supplier_tag.changed`→`UserSupplierTagChanged` / `user.supplier.changed`→`UserSupplierChanged` / `user.supplier_registration.submitted`→`UserSupplierRegistrationSubmitted` / `user.supplier_review.completed`→`UserSupplierReviewCompleted`；直接发布事件 5 个（**不落 `outbox` 表、`event_type` 不入库，映射仅用于代码内常量与日志对齐**）：`payment.succeeded`→`PaymentSucceeded` / `payment.closed`→`PaymentClosed` / `payment.refunded`→`PaymentRefunded` / `coupon.expiring`→`CouponExpiring` / `coupon.issued`→`CouponIssued`。**ca-svc 有 MySQL 但不参与 Kafka，不涉及 Outbox。**

### 3.11 Makefile + CI 骨架

| # | 需求 |
| --- | ------ |
| CI1 | `make migrate-up` / `migrate-down`（转调 `scripts/migrate.sh`）/ `mongo-init`（幂等重放 MongoDB 索引初始化脚本 `scripts/init-mongo.js` 到本地 mongodb 容器，与 K8s 迁移 hook Job 同款口径——compose 只在空卷首次启动时执行 initdb、`make migrate-up` 不含本步，改脚本后对既有卷须经本目标重放；2026-11-24 新增；**Makefile 仅对 `MONGO_URI` 以 `?=` 从仓库根 `.env` 兜底读取（同 `scripts/migrate.sh` 读根 `.env` 的本地惯例），命令行 / 环境变量优先；`make mongo-init MONGO_URI=…` 仍是推荐写法（2026-11-24 登记；2026-11-26 校正措辞：原「Makefile 不自动加载 `.env`——须显式导出或经命令行传入」与实测不符）**）/ `docker-build` / `docker-push` / `dev-up` / `proto` / `lint` / `test` / `build` / `helm-sync-migrations` **已由 `Makefile` 提供**（2026-10-15 实测，原「骨架期 Makefile 暂未提供」注记已过期）；**`make dead-letter-replay` 仍缺、为待实现项**——死信人工重放的现有口径是 §九 的 `POST /api/v1/admin/ops/{service}/dead-letters/{id}/replay`（复用原 `event_id` 保幂等），勿凭本条假造既有命令。迁移分批与就绪门见 DP3（方案 §13.10） |
| CI2 | `.github/workflows/ci.yml`：checkout → lint(golangci-lint+proto lint) → test(`go test -race -cover`) → **配置门禁**（`helm lint` + `helm template` × dev/staging/prod + 「非 dev 且 `xpack=false` 的集群内 ES 必须渲染失败」回归 + `docker compose config -q` ×2 + `make helm-sync-migrations` 后 `git status --porcelain` 校验迁移副本无漂移（含未跟踪的新副本） + `doclint`）→ **集成测试**（`MIGRATE_REQUIRE_DSN=1 make migrate-up` 后校验 `user_db.schema_migrations.version ≥ 3`、`ca_db ≥ 5`，杜绝"Run migrations 实际空跑"；**`ca_db` 的期望值由 2 上调为 5（2026-10-17 登记，与 DP3a `migration.expectedVersions.ca-svc` 同源）——`.github/workflows/ci.yml` 的 `check ca_db` 实参必须与 `000004`–`000005` 迁移文件同一提交同步，迁移未落地前不得先改 CI（否则门禁恒红）**；**`user_db` 的期望值 2026-10-24 由 8 下调为 3（与 4.1-user-svc.md 迁移清单合并收敛同源：项目未上线未建库，历史序号 000005–000008 已回并 create 迁移，helm values `migration.expectedVersions.user-svc` 与 `check user_db` 实参须与最大序号 3 同提交同步）**）→ docker build → push GHCR |
| CI3 | 测试分层：单元测试(每次 commit)、集成测试(testcontainers-go, PR)、契约测试(proto lint, PR)、E2E(合并 main 前) |
| CI4 | 镜像仓库：`ghcr.io/cfac120/<service>`，后缀与服务目录名一致。**Tag 生产线（R520-2）：** CI（main push）只产 **`:<sha>` + `:latest`**（`:latest` 仅 dev 用）；staging / prod 的 **`:staging` / `:stable` 属手动 promotion**——`make docker-push TAG=stable`（Makefile 支持 `TAG=`，缺省 `latest`），或从已验证的 `<sha>` 镜像 `docker pull` + `docker tag` + `docker push` 提升；**不得依赖未被 promotion 过的 tag** |

### 3.12 docker-compose.infra.yml — 基础设施（已完成）

> **范围：** 本节承载**本地两个 compose 文件**的口径（`docker-compose.infra.yml` 基础设施栈 + `docker-compose.yml` 全栈联调）；K8s 侧的部署形态见 DP1–DP4。条目编号 `INF1…`。

| # | 需求 |
| --- | ------ |
| INF1 | **组件清单与版本基线：** 本地栈 = MySQL / Redis / Kafka / MongoDB / RustFS / Elasticsearch / Filebeat / Jaeger / Prometheus / Grafana / **MailPit（本地 SMTP mock——GC43 SMTP 默认 `localhost:1025` 的落点；仅 compose，生产用真实 SMTP，helm 不含）** 十一个组件；**`docker-compose.infra.yml` 的镜像 tag 与 helm `infra.*.image` 必须一致**（同一次发布两侧同步升级，禁止单侧漂移；适用于两侧均有的组件，compose-only 组件除外） |
| INF2 | **启动顺序与健康门：** 依赖一律以 `depends_on: {condition: service_healthy}` 表达，**禁止 sleep 兜底**；健康检查须为组件级真实探活（如 `mysqladmin ping` / `kafka-topics.sh --list` / `_cluster/health`）；一次性初始化容器（kafka-init / rustfs-init）必须幂等且在其依赖就绪后才运行；**业务服务同样定义 healthcheck（R500-2）**：REST 服务 `wget -q -O /dev/null http://localhost:<port>/health`、纯 gRPC 服务 `wget -q -O /dev/null http://localhost:<METRICS_PORT>/metrics`——业务服务间依赖同样用 `service_healthy`（如 user-svc → ca-svc） |
| INF3 | **宿主端口映射（固定，不复用）：** MySQL `3306` / Redis `6379` / Kafka `9092`（容器内）+ `9094`（宿主客户端）/ MongoDB `27017` / RustFS `9000`（S3 API）+ `9001`（控制台）/ Elasticsearch `9200` / Jaeger `16686`（UI）+ `4317`（OTLP gRPC）+ `4318`（OTLP HTTP）/ Prometheus `9090` / Grafana `3000` / MailPit `1025`（SMTP）+ `8025`（Web UI） |
| INF4 | **初始化脚本单一事实源：** `scripts/init-databases.sql`（6 库 + **每服务独立账号**，GC41）/ `scripts/init-mongo.js`（notify_db 用户与索引）/ `scripts/init-kafka-topics.sh`（**5 个 topic**，GC19）/ `scripts/init-rustfs.sh`（3 个 bucket + 权限分级，GC29）/ `scripts/init-es.sh`（ILM `logs-app-policy` 7 天 / `logs-audit-policy` 365 天 + 两个索引模板，GC46/F1）——compose 与 helm 内嵌副本（`infra-initdb-configmaps.yaml` 及 `files/`）引用同一内容，**改动须两侧同步**；**`init-mongo.js` 另有第三份副本 `services/notify-svc/migrations/init-mongo.js`（ST1），三份（scripts 权威源 / service migrations / helm 内嵌块）改动须三侧同步——CI2 已门禁 scripts↔service 副本漂移（`diff`），helm 内嵌块随本条同步**；**执行入口（登记）：K8s 侧由 helm 迁移 hook Job（`migration-hook.yaml`，`migration` 标签——MongoDB 入站策略显式放行该标签）在每次 install / upgrade 以应用账号幂等重放（只建索引不建号，`MONGO_SKIP_USER_INIT=1`）；本地 compose 只在空卷首次启动时执行 initdb（INF6），对既有卷的重放入口 = `make mongo-init`（同一脚本、同款口径），`make migrate-up` 不含本步**；**迁移 SQL 同理**：`services/<svc>/migrations/` 为单一事实源，chart 内副本（`helm/ceramic-trade/migrations/`）由 `make helm-sync-migrations` 同步（CI2 有漂移门禁）；DSN 注入点 = 仓库根 `.env` 的 `MIGRATE_DSN_<SERVICE>`（`.env.example` 给出 dev 值，本地 `make migrate-up` 与 CI 集成测试共用） |
| INF5 | **认证基线（本地同样按 GC41 落地）：** Redis `requirepass` + ACL 分账号、MySQL 每服务独立账号且仅授权自身库、MongoDB 应用账号；ACL 账号文件落地为 `configs/redis/users.acl`（账号名与 key 前缀以 GC17 附表 B 为唯一源；**Redis aclfile 只接受 `user` 行、不接受注释**，故说明只写在本节与 compose/helm 注释里），helm 内嵌 Secret 副本须与其同步——**唯一差异：生产版对 `default` 账号也禁用 `FLUSHDB`**，服务账号两版都禁用；**唯一开发豁免 = Elasticsearch 关闭 security（明文 HTTP）**，该豁免不得外溢到 K8s（K8s 侧 ES 必须开认证，GC41）；**K8s 侧 ES 认证口径（E4）**：生产 = `https` + **API Key**（gateway 只读 `ES_API_KEY` / Filebeat 只写 `ES_WRITER_API_KEY`，分开发放、可单独吊销），Filebeat 只校验 CA（`ssl.certificate_authorities`，禁用 `verification_mode: none`），且 `:9200` 仅放行 Filebeat 与 gateway（`infra-elasticsearch-netpol.yaml`） |
| INF6 | **持久化与重置：** 每组件独立 named volume（K8s 侧为 StatefulSet PVC）；初始化脚本仅在"空卷首次启动"时生效，改脚本对既有卷无效——重置数据须显式删除卷（`docker compose down -v`） |
| INF7 | **日志采集接线（L7）：** 两套落点、同一 Filebeat 与同一分流口径（`msg`，GC46）。**本地开发（compose）：** 业务容器 dev 落点写 `LOG_DIR=./logs`（console + `<svc>_log.json` / `<svc>_audit.json`）并挂到宿主 `./logs`，Filebeat 只读挂同一目录采 `*.json`（另含 `cri-sim` 仿真输入，本地回归容器日志解析层）。**K8s：** 应用写 stdout（production 落点），不挂任何日志卷、无 chown initContainer；容器日志由 kubelet 轮转（`containerLogMaxSize` / `containerLogMaxFiles`，默认 10Mi × 5），Filebeat 只读挂 `/var/log/pods` 与 `/var/log/containers`（symlink）采集，并以 `add_kubernetes_metadata` 富化 pod 元数据（SA/ClusterRole 随 chart 渲染） |
| INF8 | **观测配置权威源：** `configs/prometheus.yml` / `configs/filebeat.yml` 为**权威源**；helm 内嵌副本（`infra-observability.yaml` 的 `prometheus-config` / `filebeat-config`）为 K8s 专用副本，**改动必须同步**。抓取方式：本地静态抓取（单副本），K8s 必须 `kubernetes_sd_configs`（GC52 / 方案 §13.18）。**Filebeat 两版差异（L7 改造后）：** input 段按环境不同——本地 `filestream + ndjson` 采 `LOG_DIR` 文件（附 `cri-sim` 仿真输入），K8s `filestream + container parser + add_kubernetes_metadata` 采容器日志；**两版必须一致的部分**：`msg` 分流判据、索引路由（`logs-audit-*` / `logs-app-*`）、WS URL 脱敏 processors、`setup.template/ilm=false`、只写 API Key（生产 K8s 注入；本地 dev 走 ES 免认证豁免，故 `configs` 版不带 Key） |
| INF9 | **本地专用豁免与暴露边界：** Grafana 匿名 Admin、ES 免认证、RustFS 控制台（`9001`）**仅限本地**；Prometheus / Grafana / Jaeger / Elasticsearch / RustFS 控制台**不进 Ingress**（GC41 / DP1b） |
| INF10 | **全栈联调（`docker-compose.yml`）：** 8 服务 + 基础设施（`include: docker-compose.infra.yml`）；变量按 GC43 注入（根 `.env` 全局 + `services/<svc>/.env` 服务专属），容器内地址覆盖宿主 `localhost` 值（DP8） |

### 3.13 pkg/locale — 区域/国家/语言词汇单一事实源（已实现）

| # | 需求 |
| --- | ------ |
| LO1 | `region.go`：**固定 9 区域（ID 1-9 ↔ 英文名）的唯一权威源**（服务与 DB 均不复制第二份：**DB 不存任何区域表**——`users.region_id` 不建外键参照，合法性一律由 `ValidRegionID*` 在应用层判定；原 `regions` 表已随「无运行时价值（无外键 / 无读取方 / 内容恒定）」删除，U1 / PR13 同步引用），`ValidRegionID(int8)` / `ValidRegionIDInt(int)`（int 版防截断绕过）/ `RegionName(id int8) (string, error)`。**合法集 = 取值域界内（1 ≤ id < 10）且在 `regionNames` 中有非空名称**——两条件同源，删掉某区域的名称即等价于下线该区域（`ValidRegionID*` 与 `RegionName` 同步拒绝），杜绝「校验通过但名称为空」的半可用状态与「值域 / 名称表」两处边界漂移 |
| LO2 | `country.go`：ISO 3166-1 alpha-2 全量 249 国家码白名单，`ValidCountry(code)`；**仅接受大写两字母原样匹配，不做大小写 / 空白归一化**（alpha-2 定义即大写；`users.country` 存入参原值，不存在 `cn` / `CN` 等价变体） |
| LO3 | `language.go`：固定 13 语言白名单（zh/en/es/de/ru/hi/fr/id/pt/ja/it/bn/ar）+ `Language*` 常量，`ValidLanguage(lang)` |
| LO4 | 消费方约定：user-svc model 层以**别名转发**（`model.ValidCountry`/`ValidLanguage`/`ValidRegionID`/`RegionName` 均一行转发 `pkg/locale`），服务内不复制词汇表；后续服务需要同款校验时直接依赖 `pkg/locale`，不在各自 model 重建。**例外（登记在案）：** `requirements-frontend.md` CL1a / CL63 的区域 / 国家 / 语言静态列表为前端第二副本（无后端列表接口），词汇变更时须两处同步；本条约束仍适用于全部后端服务 |

零内部依赖的纯数据词汇包（无 I/O），作为 U1 regions 种子、U2 注册校验、U8 语言匹配、proto User.region 名称映射的同源词汇表。

### 3.14 pkg/testutil — 跨服务测试辅助（已实现）

纯技术测试 helper（零领域知识）：`JSONContext`/`QueryContext` 构造测试 `gin.Context`（`JSONContext` 内置 `Content-Type: application/json`，`QueryContext` 不设 Content-Type，调用方无须手抄）、`ObserverLogger` 供审计 / WARN 日志断言、`BubbleSafeLogger` 供 synctest bubble 内替换全局 logger——development 模式 lumberjack mill goroutine 首次写入时惰性 spawn，在 bubble 内成为永不退出 goroutine 必判死锁，故 bubble 测试一律用它，需读文件断言日志内容的测试不进 bubble。**gin 模式口径：testutil 是进程内 `gin.SetMode` 的唯一写者**（经 `sync.Once` 钉为 `TestMode`，Once 由 `JSONContext` / `QueryContext` 首次构造 context 与显式入口 **`testutil.PinGinTestMode()`** 共用），调用方无须亦不得手抄 `gin.SetMode`——Once 语义下后写不落，跨包互踩时静默失效。**不构造 `gin.Context` 的测试形态（如 `router := gin.New()` + `router.ServeHTTP`）一律调 `testutil.PinGinTestMode()`**，不得绕过本包自行 `SetMode`。两个 logger helper 进入时保存前值、cleanup 时恢复（经 logger `Current()`）：前值为 nil（未初始化 / 已 Reset）走 `Reset()` 而非 `SetTestLogger(nil)`（后者按 L24 panic，两条路径不可合并）；**L26 回退 WARN 为 best-effort 运维信号，不纳入测试断言面**——`pseudoWarnOnce` 是进程级 Once（logger 未装时告警丢失但 Once 已消耗），对其断言必成顺序脆弱点；「缺 pepper 无声降级」的运维告警职责归装配层启动自检（各服务实现阶段登记，非 testutil / logger 契约）。恢复以「最近一次安装」为准，嵌套安装后外层不得继续断言，复位为 nil 后 `logger.L()` / `S()` 按 L24 panic；不可与 `t.Parallel()` 混用（全局态互踩）。按日志条数 / 内容断言一律基于 `ObserverLogger` 返回的 recorded（计数 helper 不在本包契约内），**不得绕开本包自行安装 observer 全局 core**（破坏保存-恢复）。各服务测试不得复制这些样板，存量本地转发包装仅作稳定过渡、**新调用点一律直用本包**（口径：新调用点含**既有服务内新增**的调用点，不限于新服务；转发包装已在 user-svc 全部删除，后续不再新增）；与存储结构耦合的 helper（sqlmock / redis）留在服务内。**空 body 边界（`JSONContext` body 传 `""`）：** 语义 = 有 JSON 头、body 缺失（Content-Type 仍置，绑定得 `io.EOF`），合法用途仅两种——无 payload POST 的 happy path（handler 不得绑定 body，须容忍 EOF）与 EOF→400 错误映射的定点测试；有 payload 语义的场景禁用空串。

### 3.15 pkg/otelx — 链路追踪（方案 §1.4 / §11.2）

| # | 需求 |
| --- | ------ |
| OT1 | `InitTracer(ctx, serviceName) (trace.TracerProvider, func())` — 初始化 OTel SDK tracer（OTLP/HTTP exporter），返回 provider（供 otelgin 等显式注入）与 shutdown 函数；端点取数唯一来源是 `OTEL_EXPORTER_OTLP_ENDPOINT` 标准 env（默认 `localhost:4318`，GC43），**不设 endpoint 参数**（2026-09-26 裁准：签名省略 endpoint，代码现状为准）；**失败不阻断服务启动**（WARN + 降级为 noop tracer，可观测性不得成为可用性依赖）；`serviceName` 取 `SERVICE_NAME` 注入值（GC43 附表 A），不硬编码字面量；**降级须同步 `otel.SetTracerProvider(noop)`**（otelgrpc 等读全局、不接返回 provider，2026-09-26 本轮审查裁准：仅返回 noop 不构成降级）；**降级前须 `Shutdown` 已创建的 exporter**（`otlptracehttp.New` 内部已 Start，不回收会残留到进程结束）；**幂等**：重复调用返回首次装配的 provider 与 shutdown，不重建 exporter（重建会覆盖全局 provider，且上一个 provider 的 batcher/exporter 无人回收）；resource 取 `resource.Default()` **合并** `service.name`（**合并而非替换**——只传 `WithAttributes` 会把 SDK 默认属性整体替换掉，每条 trace 将丢失 `telemetry.sdk.language` / `name` / `version`；`Default()` 的 `unknown_service:<binary>` 占位由本服务真值让位） |
| OT2 | 传播器固定 **W3C TraceContext**（`traceparent` / `tracestate`），覆盖 **HTTP（gateway / REST）+ gRPC + Kafka** 三类载体 |
| OT3 | gRPC 与 HTTP 的 server/client 拦截器统一注入与提取 span context；与 `pkg/grpcx` 拦截器链整合（由装配层挂载，不重复实现） |
| OT4 | **Kafka 载体**：发布端在消息头注入 `traceparent` / `tracestate`——**两条发布路径各有落点：Outbox 投递由 worker 注入（EV6 / OB4，`NewDefaultSerializer` 默认开启）；直接发布（OB8：payment-svc 三类支付结果事件（PAY13）、product-svc 的 `coupon-events`（PR10））由发布方在 producer 侧注入，一律复用 `pkg/outbox` 导出的 `TraceContextFromCtx` + `InjectTraceHeader`（本包内为 Kafka 载体 tracing 原语的唯一实现，§2.3），不得自建 propagator 副本**；消费端提取并恢复为 parent span |
| OT5 | trace_id 提取的**判据统一为 `spanCtx.HasTraceID()`**（span context 只要携带 trace_id 即提取）。**实现分散在两处且均不得反向依赖 `pkg/otelx`**：`pkg/apperr.TraceIDFromCtx`（E6，§2.3 的零内部依赖）与 `pkg/logger`（L12，§2.3 声明 logger 是 otelx 的依赖方，成环即不可引用）——两处各自独立实现同一判据，**`pkg/otelx` 不导出 `TraceID`**（无消费者；再加一份只会多一个漂移点，与「口径一致」的初衷相悖） |
| OT6 | 导出目标为 Jaeger Collector（OTLP/HTTP）；**全量采样**（2026-09-26 裁准：本项目不引入降采样，各环境一律全量） |
| OT7 | `InitMeter() (*metric.MeterProvider, func(), error)` — 初始化全局 MeterProvider：OTel Prometheus exporter 桥接 client_golang **默认注册表**（`promhttp.Handler()` 直接暴露，无需额外注册，GC52）；**失败返回 error、调用方 Fatal**（与 OT1 的 tracer 降级不对称属有意：otelprom 失败即注册冲突类编程错误，fail-fast 暴露）；shutdown 5s 超时；**幂等**：重复调用返回首次装配的 provider 与 shutdown，不重建 reader（重建会覆盖全局 MeterProvider，且上一个的 reader/exporter 无人回收） |
| OT8 | `StartMetricsServer(addr) (func(), error)` — 独立 `/metrics` HTTP 服务（`promhttp.Handler` + `ReadHeaderTimeout` 5s）；**监听同步建立**：端口被占等绑定失败立即返回 error，调用方 fail-fast——不得静默丢指标后照常就绪；**bind 前须拒绝空地址与端口 0**（两者均绑定成功但落到随机端口，Prometheus 抓固定端口全失败，同属本条禁止的「静默丢指标后照常 ready」）；返回 stop 可重复调用（5s graceful shutdown），且**须等待 Serve goroutine 收干后返回**——保证其内日志不越过 main 侧 logger cleanup，并使「stop 返回即完全停止」可断言；main 侧在主服务 graceful 完成后停止（显式调用或 defer 注册于 outbox workerShutdown 之前，ST9：**metrics 最后停**，关停窗口保留可观测性） |

---

### 3.16 pkg/certreason — 验签原因映射（已实现）

`pkg/certreason` 是零内部依赖的纯字符串映射包，供 user-svc 调试验签与 order-svc 合同签章共用（U21 ② / CT3）：

- `Map(reason string) string`：按 U21 ② 的四条 substring 规则返回 `certificate_revoked` / `cert_expired` / `cert_not_yet_valid` / `signature_verification_failed`，大小写不敏感，未命中返回 `other`。
- `Message(code string) string`：返回与 `reason_code` 同源的稳定英文文案；未知 code 返回 `verification failed`。
- 两服务只调用本包，不得在服务内复制映射表；包本身不按 reason 做业务分支。

## 四、业务服务

> **本章已于 2026-09-13 拆分**：各服务细节**逐字搬迁**至 `requirements/` 目录，**小节号 `4.1`–`4.8` 原样保留**——文档内外的 `§4.x` 引用无需改动。
> **规则：服务细节改对应拆分件；跨服务口径（§一 / §二 / §三 / §九）改本文件。**

| 小节 | 服务 | 拆分件 | 本件定义编号 |
| --- | --- | --- | --- |
| 4.1 | user-svc | [`requirements/4.1-user-svc.md`](requirements/4.1-user-svc.md) | U1–U25（27 条，含后缀变体 U18a / U18b） |
| 4.2 | product-svc | [`requirements/4.2-product-svc.md`](requirements/4.2-product-svc.md) | PR1–PR23（23 条） |
| 4.3、4.5 | ca-svc | [`requirements/4.3-4.5-ca-svc.md`](requirements/4.3-4.5-ca-svc.md) | CA1–CA10（10 条）；CT1–CT12（12 条） |
| 4.4 | payment-svc | [`requirements/4.4-payment-svc.md`](requirements/4.4-payment-svc.md) | PAY1–PAY19（19 条） |
| 4.6 | sourcing-svc | [`requirements/4.6-sourcing-svc.md`](requirements/4.6-sourcing-svc.md) | S1–S23（23 条） |
| 4.7 | order-svc | [`requirements/4.7-order-svc.md`](requirements/4.7-order-svc.md) | CR1–CR8（8 条）；EV1–EV10（9 条，**缺 4 号**：EV4 封存，缺号台账见 `requirements-id-registry.md`）；FF1–FF11（11 条）；O1–O1（1 条）；OR1–OR20（20 条） |
| 4.8 | notify-svc | [`requirements/4.8-notify-svc.md`](requirements/4.8-notify-svc.md) | N1–N44（44 条） |

> 拆分件头部含「来源小节 / 编号段 / 上游依赖」元数据；全局导航见 [requirements-index.md](requirements-index.md)。

## 五、Gateway 网关

### 5.1 路由与安全（:8080）

| # | 需求 |
| --- | ------ |
| GW1 | JWT 鉴权（pkg/jwtx）保护所有受保护路由。验证后从 claims 提取 `user_id` 和 `role`，转发前**先剥离并覆盖客户端自带的全部 `X-User-*` 头**再注入 `X-User-ID` 和 `X-User-Role`。**注入的头仅供下游日志与链路标注，不参与鉴权**——业务服务端按方案 §13.17 由 M4 `JWTAuth` 自行验签，作为 `RequireRole` 的**唯一依据**。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥，禁止字面量 |
| GW2 | HTTP 路由转发：`httputil.ReverseProxy`，服务地址通过环境变量注入，路由表代码中集中定义（**同名路径按 §九 通用约定 ⑥ 消歧**：`/api/v1/admin/ops/{service}/**` 按 `{service}` 段直接转发）。不做服务发现。**上游失败口径（R280-1①）：** 反代无法连通或读取上游（连接被拒 / DNS 失败 / 上游提前断开）→ 自定义 `ErrorHandler` 统一返回 **HTTP 502 + 标准 envelope**（E5 `{code,message,trace_id}`，`code = ErrUpstreamUnavailable`(50200)，E3 / E4）；**上游超时仍按 504**（`ErrStatusGatewayTimeout`），两者不得混用；**502 响应体必须是 envelope**（禁止透出 Go 默认错误体，否则破坏 E10 / FW10 的 `message` 契约）。**客户端真实 IP 传递口径（U5 IP 锁 / M1 IP 限流 / CT4 签名 IP 的唯一数据源）：** 反向代理转发时由 gateway **覆盖**（而非追加）`X-Forwarded-For`，取值为 Ingress 已校验的客户端 IP；gateway 自身**丢弃客户端自带的 `X-Forwarded-For`**（与 GW1 剥离 `X-User-*` 同款防伪处理），下游服务一律取该头首段、不得取 `RemoteAddr`；**防御性例外仅包括 order-svc 签章 `client_ip`（CT4）与 user-svc 登录限流 IP（U5）：两者仅当 TCP 直接对端命中 `TRUSTED_PROXY_CIDRS` 时才接受 gateway 覆盖后的单 IP XFF；受信对端的 XFF 缺失、多段或非法均 400，其中 user-svc 不得转为空 IP 跳过登录限流；非受信直连忽略 XFF 并取经验证的 TCP `RemoteAddr`，空网段列表不信任任何代理。此例外不扩散到 M1 的通用限流口径** |
| GW3 | 令牌桶限流（pkg/middleware）：按 IP + 按角色。**实现形态（R560-2）：进程内令牌桶**（`golang.org/x/time/rate`，无外部依赖）——**多副本下实际限额 = 配置值 × 副本数**（gateway prod 3 副本 → 3×），属 MVP 取舍；**GC17 的 `ratelimit:{type}:{id}` 键为预留（当前实现不写）**，如需精确全局限额再切换 Redis + Lua。限流触发一律 **429 + E5 envelope**（`code=42900` / E10 ⑥ 文案 / **`Retry-After: 1`**），审计按 GW16 ②；**装配与关停（M3 的调用侧口径细化）：** ① **env 消费方**——`RATELIMIT_IP_RPS` 与 `RATELIMIT_ROLE_RPS_<ROLE>` 由 gateway 的 `cmd/config.go` 读取（ST9：专项配置收口到该文件），解析后经 M3 的 `WithIPLimit(rps, burst)` / `WithRoleLimitRPS(role, rps)` 注入；两个 env **不直接进 `pkg/middleware`**（本包不读环境变量，只接受 functional options）② **启动时机**——清理 goroutine 由 `sync.Once` 在**首个请求**时惰性启动，构造期不起（避免未收到流量即驻留 goroutine）③ **关停**——装配时传入的 `ctx` 须为服务根 context，gateway 在关停序列中 cancel 它以收敛 goroutine；cancel 早于首个请求会使清理永不启动，但不影响限流本身生效 ④ **探针豁免**——`/health`、`/ready`、`/metrics` 的豁免按 GW17 以独立 Gin Group 实现，不依赖本条 |
| GW4 | 暴露 `/health` + `/ready` + `/metrics` |
| GW17 | **探针/admin 独立端口（gateway 专用）：** `/health` / `/ready` **只注册在独立 admin 监听器**（端口由 `ADMIN_PORT` 注入，Helm 取值 `services.gateway.adminPort`，当前 9080）；**对外端口 `:8080` 只跑业务与 SSR，禁止注册这两个端点**。原因：Ingress 以 `path: /` + `pathType: Prefix` 把任意路径转到 gateway:8080（DP1b），而 `/ready` 的 503 响应体会回 checker 的错误原文（含内网地址等排障信息），挂在 8080 即经公网可读——**其余 7 个服务不经 Ingress，探针端口维持业务端口**。**`/metrics` 仍在业务端口**（GC52 抓取口径不变）。K8s 探针端口取 adminPort（R500）；ClusterIP Service 不暴露该端口（kubelet 直连 Pod IP），NetworkPolicy 仅放行 kubelet 探针网段（`networkPolicy.kubeletPodCIDR`）到该端口 |
| GW15 | **CORS 与 CSP（GC49 的落地，gateway 对全部 HTML 响应下发）：** MVP 三端 SSR 同源不触发 CORS，仅 RustFS 直传 / Flutter / web-svc 拆分后需要；`CORS_ORIGINS` 显式列表（dev 可 `*`，**生产禁止**）。CSP 指令集：`default-src 'self'`；`script-src 'self' 'unsafe-inline'`；`style-src 'self' 'unsafe-inline'`；`img-src 'self' https://s3.<domain> data:`；`media-src https://s3.<domain>`；`connect-src 'self' wss://<host>`；`frame-ancestors 'none'`；`base-uri 'self'`。其他响应头：`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: strict-origin-when-cross-origin`（**HSTS 在 Ingress 下发**，gateway 不管）。**`script-src` 含 `'unsafe-inline'` 属已登记接受项，必须与"refresh token 存 localStorage"（FW6）组合评估**，不得单独论证。**`script-src` 不含 `'unsafe-eval'`，故前端库一律采用 CSP 构建（Alpine 用 `@alpinejs/csp`、禁用 `hx-on:` 内联表达式），不得为兼容标准构建而放开 `'unsafe-eval'`**。**补偿控制：** ① CSP 构建落地后评估把 `'unsafe-inline'` 收敛为 nonce / hash；本轮不收敛则残余风险接受（触发器 = XSS 归档事件）。**refresh token 存 localStorage 无设备绑定补偿**（曾登记的设备指纹方案已删除：同浏览器 XSS 场景下攻击者可读取同一指纹，无防护价值），残余风险依赖上述 CSP 收敛计划 |
| GW5 | **审计日志查询代理（gateway → Elasticsearch）：** 供管理后台使用，**仅 `senior_admin` 可访问**（前端 AD66）。**只接受白名单参数** `time_from` / `time_to` / `service` / `action` / `user_id` / `resource` / `result`，内部拼装 bool query，**禁止透传客户端 DSL**。**`action` / `result` / `resource` 三个筛选参数均为精确匹配**（不做前缀 / 模糊匹配；取值见 L18 / L19 / L20）。限额：`size ≤ 200`、`from + size ≤ 10000`（ES 默认 `max_result_window`）、**必带时间范围**（缺省默认 24h、最大跳度 90d，超限返 400）。HTMX 分页，参数白名单外的查询键一律丢弃 + WARN |

**pkg/middleware 使用约定**（GW3 补充）

| # | 约定 |
| --- | ------ |
| GW3a | 环境变量：IP 限流 `RATELIMIT_IP_RPS`（默认 10）；角色限流 `RATELIMIT_ROLE_RPS_<ROLE>`（role 取大写，如 `RATELIMIT_ROLE_RPS_CUSTOMER=5`） |
| GW3b | 推荐默认速率（**6 角色**）：customer 5 / supplier 10 / sales 15 / inspector 10 / admin 20 / senior_admin 20。**无 `order_tracker` 档位**，不注入 `RATELIMIT_ROLE_RPS_ORDER_TRACKER` 环境变量 |
| GW3c | 角色限流不区分端点——所有 API 共享同一令牌桶。如需按端点差异化（如 `/api/v1/orders` vs `/api/v1/products`），创建多个 `RateLimitMiddleware` 实例通过 Gin Group 分别应用。**FE4 落地（强制）：** `GET /api/v1/notifications/unread-count` 与 `GET /api/v1/conversations/unread-count` 两个 30–60s 轮询端点以独立 Gin Group 挂载、**豁免角色限流**（IP 限流照常），不得与业务 API 共享角色令牌桶 |
| GW3d | burst 默认 `rps × 2`（2 秒突发窗口）。调用方可按需显式传入更大 burst（如 Dashboard 并发场景 `WithIPLimit(10, 30)`）。**必须确保 `burst ≥ rps`**。**实现落点（R560-4）：** IP 维度的 ×2 默认在 `RateLimitMiddleware` 内（10/20）；**角色维度用 `WithRoleLimitRPS(role, rps)`**（内部 burst = rps × 2）——`WithRoleLimit(role, rps, burst)` 保留给需自定义 burst 的场景 |
| GW3e | 集成测试须覆盖 jwtx → middleware 完整链路：设置 JWT secret、签发 token、通过 middleware 发起请求、验证角色限流生效。防止 jwtx context key 名变更导致角色限流静默失效 |

**健康端点豁免**（GW4 补充）

`/health`、`/ready`、`/metrics` 使用独立 Gin Group，不挂载 `RateLimitMiddleware`（K8s 探针与 Prometheus 抓取目标豁免限流）。**gateway 侧按 GW17 分端口：** `/health` / `/ready` 只挂在 admin 监听器（`:9080`，`ADMIN_PORT`），对外端口 `:8080` 不注册两者；`/metrics` 仍随业务端口（GC52 抓取口径不变）。

### 5.2 Dashboard 聚合

| # | 需求 |
| --- | ------ |
| GW6 | 管理后台 Dashboard：errgroup 并行 gRPC 调用各服务统计接口。order-svc GetOrderStats、user-svc GetUserStats、product-svc GetProductStats、payment-svc GetPaymentStats、sourcing-svc GetSourcingStats。各服务统计按卡片独立渲染。**5 个调用一律经 metadata 透传终端用户 JWT（`authorization: Bearer <access token>`）**——order-svc `GetOrderStats` 据此做按销售维度的范围过滤（OR10 / AD9）；**五个接口缺失终端 JWT 一律返回 `PermissionDenied`；order-svc 与其他统计服务均不得设置非 gateway 内部调用的全量放行例外**。**五个 `Get*Stats` 服务端一律以 `pkg/jwtx` 验签该透传 JWT 并 `RequireRole(sales, inspector, admin, senior_admin)`（内部角色，U7 / GC54；GC50 透传口径）——JWT 缺失、验签失败或角色不符均返回 `PermissionDenied`；不得因“仅 order-svc 需按销售过滤”而对其余四个（`GetUserStats` / `GetProductStats` / `GetPaymentStats` / `GetSourcingStats`）免鉴权**；**验签 + 角色门禁的实现一律经 `grpcx.StatsAuthenticator`（§3.6 G16 唯一实现点，含 GC54 的 admin 自动追加），五个服务端不得在各自 `internal/grpc` 手搓一份**。**`Get*Stats` 内部 gRPC 入口不检查 `user:revoked_at`（现状保留，2026-10-27 登记）**：吊销边界仍以 GC37 的 6 个 REST 入口与 notify-svc WS 握手为准；统计接口在 access token 剩余有效期内可继续使用，待后续统一升级为跨服务吊销校验时再扩展校验方清单。 |
| GW7 | 供应商 Portal Dashboard：Gateway SSR 渲染时 errgroup 并行调 sourcing-svc REST（按 supplier_id 过滤）+ order-svc REST。不经过管理后台 gRPC 路径 |
| GW8 | 部分降级：单服务失败独立报错（卡片显示"—"），不拖垮整页 |

> **gRPC 调用方连接管理**（Dashboard 聚合专用）：
>
> - 下游服务：**5 个 Dashboard 统计接口**——order-svc `GetOrderStats`、user-svc `GetUserStats`、product-svc `GetProductStats`、payment-svc `GetPaymentStats`、sourcing-svc `GetSourcingStats`（GW6）
> - 连接方式：在 `main` 中为**每个下游**各创建**独立长连接** `*grpc.ClientConn`，`defer Close()`，服务生命周期内复用——5 个独立连接（Dashboard 聚合并行调用，每服务独立熔断）
> - 拦截器链配置：5 个下游均为只读统计接口，**统一经 G14 装配**：`grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{CallerService: "gateway", Downstream: <svc>, Timeout: 3*time.Second, MaxRetries: 2, Breaker: cb})...)` + `ctx = grpcx.WithRetryable(ctx)` 标记；不得手写 `ChainUnaryClient` 展开各层
> - 各服务独立熔断器实例（`grpcx.NewCircuitBreaker(<svc>, 5, 30*time.Second)`，G3 三参签名）——单服务熔断不影响其他卡片（GW8）
> - K8s 部署：每个下游配 headless Service + `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` 启用客户端负载均衡
> - GW7 供应商 Portal Dashboard 走 REST 路径，不经过本连接管理约束

### 5.3 SSR 模板渲染

| # | 需求 |
| --- | ------ |
| GW9 | SSR 数据获取：模板渲染前通过 REST 调用后端服务获取数据（复用已有 REST API）；**gateway 以 GC55 的 SSR 会话 cookie 认证，并将终端用户 JWT 以 `Authorization` 透传下游（GC50）**；**未携带有效 SSR cookie 时按未登录渲染——须跳过需认证的取数区块（可用优惠券、inbox 未读等），不得因 401 渲染错误页**。**SSR 过期首屏的补偿交互（有意行为，FW6 同步）：** SSR 首屏按未登录渲染后（GC55 cookie 过期），前端立即以 refresh token 调 `POST /api/v1/auth/refresh`；成功则对认证区块（Header 用户名、可用优惠券、inbox 未读）做一次 HTMX 局部刷新重建，**不整页 reload**；失败（refresh 过期）才跳转登录页。获取失败渲染错误页面（**区分网关层 502 与业务错误**：`code=50200` → 渲染「服务暂时不可用」+ 重试；业务错误按 `code` / `message` 展示，GW2 / FW11） |
| GW10 | 模板嵌入：`web/` 目录通过 `go:embed` 编译嵌入二进制 |
| GW11 | 布局系统：base 模板定义公共骨架，各页面模板继承。三端各一套 base |
| GW12 | HTMX partial 响应：检测 `HX-Request` 头，true 时仅渲染目标片段，false 时渲染完整页面 |
| GW13 | 三端模板组织：`web/client/`（客户）/ `web/admin/`（管理后台）/ `web/supplier/`（供应商） |
| GW14 | webrender 包内部隔离（仅暴露 `RenderPage`/`RenderPartial`），不依赖其他 gateway 包 |
| GW16 | **gateway 自身审计（`action` / `result` 取值见 L18 / L19）**：① **鉴权失败**（JWT 验签失败 / 过期 / 吊销命中）→ `action=auth_failed`，`result` 携 HTTP 状态（`401` / `403`）；② **限流触发** → `action=ratelimit_exceeded`、`result=quota_exceeded`、`resource=-`（L19 / L20；无单一实体动作固定占位）、429 与 `ErrRateLimitExceeded` 对齐、文案见 E10 ⑥；③ **路由转发异常** → `action=proxy_upstream_error`（上游不可达 502 / 上游超时 504，与 GW2 / E3 的 `ErrUpstreamUnavailable` 口径一致）；④ **审计日志查询本身**（GW5，仅 `senior_admin`）→ `action=audit_query`。**SSR 页面访问不是审计事件**（GC46：不得带 `action` 进入 `logs-audit-*`）；本行事件的行内 `service=gateway` |

WebSocket 不处理（notify-svc 独立管理）。TLS 不配置（K8s Ingress 终止）。无数据库。

---

## 六、前端

> **定位：引用 + 后端契约。** 前端页面、交互与组件需求的权威源为 [requirements-frontend.md](requirements-frontend.md)。本章不复制页面清单与前端约束（FW / CL / AD / SP 系列），只定义**后端必须满足的契约**——前端依赖、且由后端单方面决定的接口行为。凡本章与前端文档冲突，以本章为后端实现依据，并同步修订前端文档。

### 6.1 后端必须满足的前端契约

| # | 契约 | 后端落地位置 |
| --- | ------ | ------------- |
| FE1 | **金额一律以十进制字符串传输（GC26 已择定，禁止 number）**（`DECIMAL(12,2)`，四舍五入到分，不转「分」的 int64）。前端只做展示格式化与 `currency_code` 符号拼接，**禁止乘除 100**（GC26） | 全部金额字段（order / payment / product 券 / ca 合同金额） |
| FE2 | **`Idempotency-Key` 请求头**：`POST /api/v1/orders` 必填；权威判据为 `orders.idempotency_key` UNIQUE；**只读校验失败不产生订单行、不消耗幂等键**（OR16 / CR2） | order-svc |
| FE3 | **分页双口径**：REST 列表用 `page` + `page_size`（默认 20 / 上限 100 / 超限 400，响应含 `total`）；inbox 与会话历史用游标分页（`created_at` + `_id` / `seq`），**不提供 `skip`**（GC23 / N34 / N36） | 全部列表端点 + notify-svc |
| FE4 | **未读数轮询端点**：`GET /api/v1/notifications/unread-count` 须支撑 30–60s 高频调用（轻量 count，走 MongoDB 索引），**不得被角色限流误伤**（N25 / GW3c） | notify-svc、gateway |
| FE5 | **内容协商分流**：同一 `/api/v1/` 路径按 `Accept` / `HX-Request` 分流——Web 返回 HTML（完整页或 partial）、Flutter 返回 JSON，**服务层零适配**（GC21 / GW12） | gateway |
| FE6 | **vendor 静态资源**：`/static/vendor/*` 由 gateway `embed` 自托管（HTMX / Alpine.js **CSP 构建** / Tailwind 3.4.16 **预编译 CSS 产物** / jsPDF 四个文件，方案 §1.3）；该路径**不挂载鉴权与限流中间件**，且不得列出目录 | gateway |
| FE7 | **错误响应统一**：`{"code":N,"message":"...","trace_id":"..."}`（结构化明细经可选 `details` 字段承载：**仅 CR2 ② 的价格复核 / 起订量复核失败回带逐行差异行**——`sku_id` / `server_price` / `moq`，只含差异行；**其余错误响应恒为三字段**，无明细时不出现，E5 / CR2）；`code`→HTTP 映射见 **E4 / E7**（`pkg/apperr` 为唯一实现源，不再指向方案文档）；状态机非法迁移一律 `FailedPrecondition`（409）（GC2 / E4） | 全部 REST 服务 |
| FE8 | **401 语义单一**：未认证 / token 过期 / 已吊销一律 401，前端据此 refresh 或跳登录；**不得用 403 表示未认证**（M4 / GW1）。**登录端点的状态拒绝除外**：凭证正确但 `pending_review` / `disabled` 按 U5 / U20 返回 403：「审核中」文案仅适用于 `pending_review`（E10 ③ 契约文案）；`disabled`（含审核拒绝终态）同样 403 但**文案单列、不得复用「审核中」**（其终态语义与 #32 `rejected` 以 U20 为准），两者统属凭证校验之后的状态拒绝、非"未认证"（SP1 原样展示、不计输错锁定） | gateway + 6 个 REST 服务 |
| FE9 | **WebSocket 握手**：`GET /ws/chat?token=...` 验签失败返 401；Ingress 单列 `/ws/chat` 直连 notify-svc:8089，**不经 gateway**（N1 / DP1） | notify-svc、Ingress |
| FE10 | **预签名 URL 双端点**：PUT 5min（上传，限定 `Content-Type`；大小约束由回流 HeadObject 复核承担——SigV4 预签名 PUT 不支持 POST 式 policy 条件）；`order-media` GET 1h（客户端下载，签发前按 `order_media.purpose` 校验资源归属与用途权限；**唯一例外为 #16 邮件附件的 24h 内部 GET，见 GC29 / FF8 / N19**）；**一律用 `S3_PUBLIC_ENDPOINT` 签发**（GC29 / 方案 §13.13） | product-svc、order-svc |
| FE11 | **日期一律 ISO 8601 UTC**（`2026-06-10T14:30:00Z`），前端按用户时区本地化；后端不返回本地化时间字符串 | 全部服务 |
| FE12 | **当前用户信息端点** `GET /api/v1/users/me`：SSR 每次渲染（Header 用户名、账号安全页、`must_change_password` 拦截、证书补发入口可用性）都依赖它——**access token 的 claims 仅 `sub`/`role`/`region_id` 等身份标识（不含姓名 / 邮箱 / `must_change_password`），登录响应只在登录当刻有效**，故本端点是登录态的常规取数入口，须任一页面刷新后可用（U23）；**gateway 侧凭据为 GC55 的 SSR 会话 cookie**（硬刷新时浏览器不携带 `Authorization`，refresh token 又只存 localStorage，服务端读不到） | user-svc |
| FE13 | **会话已读位点上报** `POST /api/v1/conversations/{id}/read`（body `last_read_seq`，须为整数且 `0 ≤ 提交值 ≤ 当前 last_seq`，越界返回 400 且不写位点，通过后单调推进）：没有它会话维度未读数无法清零（CL66 的会话红点会常亮），前端在会话打开 / 滚动到底时上报（N42 / N36） | notify-svc |
| FE14 | **质量等级契约**：`POST /api/v1/orders` 与产品列表 / 详情可选携 `quality_standard`（0–5，**缺省 1 = SGS**，越界 400）；**价格一律由服务端按该等级下发**，前端只展示、**不持有质量系数表、不自行乘系数**（GC26 / PR23）。切换等级会触发一次 `ErrPriceMismatch`（40002 / HTTP 409，属正常流程，非错误），响应经 `details` 回带**差异行**的最新价（E5 / CR2 ②），前端按 CL26 展示新旧价对比后以同一 `Idempotency-Key` 重试（E2 / CR2） | product-svc / order-svc |

### 6.2 页面清单与交互需求

见 [requirements-frontend.md](requirements-frontend.md) 的对应章节——§一 全局前端约束、§二 客户 Web（完整产品形态）、§三 管理后台 Web（功能优先）、§四 供应商 Web Portal（功能优先）。

后端只须保证 §6.1 契约与各页面「关联后端需求 / 关联后端」列所引编号的实现；**页面级交互与 UI 状态由前端文档独立演进，后端不因前端页面与交互的调整而增删后端需求条目；涉及契约的前后端编号引用仍须双向同步（前端编号封存 / 变更时须同步修订后端引用）**。

---

## 七、部署与基础设施

| # | 需求 |
| --- | ------ |
| DP1 | K8s：**8 服务 Deployment**（gateway / user-svc / product-svc / order-svc / sourcing-svc / payment-svc / ca-svc / notify-svc）+ 6 基础设施 StatefulSet（MySQL/Redis/Kafka/MongoDB/RustFS/ES）+ 3 Deployment（Jaeger/Prometheus/Grafana）+ 1 DaemonSet（Filebeat）。NetworkPolicy 见 DP1a；Ingress 与暴露边界见 DP1b（端口与双协议口径见**方案 §2.2——非本文件 §2.2（异步依赖 / Kafka 事件）**；实际端口以 GC43 为准） |
| DP1a | **NetworkPolicy（集群内网最小放行，方案 §13.8）：** ① **gateway :8080 放行 Ingress Controller**（Ingress `/` 的下一跳；Ingress 控制器所在 namespace 由 `networkPolicy.ingressNamespace` 配置、默认 `ingress-nginx`，按 namespace 标签精确匹配而非放行任意 namespace）+ Prometheus；② REST 端口（8081–8084、8089）仅放行 gateway，8089 额外允许 Ingress Controller（`/ws/chat`，WebSocket 不经 gateway）；③ **同端口 gRPC（8081–8084）按调用方白名单放行——8081 额外允许 notify-svc**（N5 `GetUser` / N21 `ListUserIDsByRole`；REST 与 gRPC 同端口，见 §4.1）**与 order-svc**（CR2 ① `GetUser` / OR15 inspector 角色校验 / OR11 `customer_id` 归属校验）**与 product-svc**（PR3 `ListUsersByIDs` 分类语言 / PR14 ①②③ `ListUserIDsByRole` 发券目录 / **PR14 ③ `ListUsersByIDs` 定向清单存在性校验**（§9.2 该行） / PR15 `GetUser` 归属校验），**8082 额外允许 order-svc**（`GetSku` / `GetProductPrice` / `ValidateCoupon` / `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`），8083 / 8084 仅 gateway（Dashboard `Get*Stats`）；④ 独立 gRPC 端口（8085、8086）按调用方白名单——ca-svc :8086 仅放行 `[order-svc, user-svc]`，payment-svc :8085 放行 `[order-svc, gateway]`（gateway 调 `GetPaymentStats`，GW6）；⑤ `METRICS_PORT`（9081、9085、9086）及各服务 `/metrics` 放行 Prometheus（**含 user-svc 与纯 gRPC 服务的独立 `METRICS_PORT`**，见 GC1；**与上述同端口放行项叠加**：REST 服务同端口须同时放行 gateway 与 Prometheus）；⑥ MySQL 3306 放行 **6 个持库服务** + migration hook Job；⑦ Redis 6379 放行 **8 个服务**（gateway / user-svc / ca-svc / payment-svc / product-svc〔券幂等 + 发放 leader〕/ sourcing-svc / order-svc / notify-svc）；⑧ Kafka 9092 放行 **6 个服务**（order / sourcing / product / user / payment / notify-svc；**gateway 与 ca-svc 不接 Kafka**）；⑨ MongoDB 27017 放行 notify-svc + `migration`（notify-svc 的索引初始化 Job，以应用账号幂等重放 `init-mongo.js`；2026-11-24 登记——此前该 Job 借用 `notify-svc` 标签过策略，会被 notify-svc Service 的 selector 选为 :8089 endpoint）；⑩ ES 9200 放行 Filebeat（写）+ gateway（读 `logs-audit-*`）；⑪ RustFS 9000 放行 Ingress Controller + product-svc + order-svc + notify-svc（#16 邮件附件经 `bl_download_url` 预签名 URL 下载，`S3_PUBLIC_ENDPOINT` 为空时即集群内 RustFS，notify-svc N19；2026-11-24 登记）；**⑫ Jaeger Collector :4318 放行全部 8 服务**（OTLP/HTTP；OT1 / GC43 的 `OTEL_EXPORTER_OTLP_ENDPOINT`；端口不通时按 OT1 降级为 noop tracer、不阻断启动，故须显式放行以免链路静默全丢）；**⑬ kubelet 探针放行——探针通常来源于节点 IP 而非 Pod IP，`networkPolicy.kubeletPodCIDR` 虽保留键名但实际表示「kubelet 探针来源网段」。本地 docker-compose 不涉及 NetworkPolicy；本地 k3s 默认 Flannel 不强制执行，允许该值为空（开发豁免）；阿里云 / 京东云等多节点 K8s 使用强制执行 NetworkPolicy 的 CNI 时，staging / prod 必须填覆盖全部节点的实际 VPC 子网 CIDR，模板执行非空 fail-fast，仅放行到 REST 探针端口 8081–8084、8089、纯 gRPC 8085 / 8086 与 gateway adminPort 9080（GW17），缺值或填错会使 Pod 恒 NotReady**。**上述各组件的入站策略须同时放行相应的一次性 Job**：`migration` / `seedadmin`（⑥ 的 MySQL）、`mysql-backup`（⑥ 的 MySQL 备份 CronJob）、`init-kafka-topics`（⑧）、`init-es`（⑩，F1 的 ILM / 索引模板创建）、`init-rustfs`（⑪）、`migration`（⑨ 的 MongoDB 索引初始化 Job，同 ⑥ 标签）——Job 的 Pod 标签由 `migration-hook.yaml` / `infra-init-jobs.yaml` 显式打上，**不得借用业务服务的标签（会被该服务的 Service selector 选为 endpoint）**，**否则严格 CNI 下迁移与初始化会被挡在库外**。**身份防伪的生产边界是业务服务端自行验签（M4 / 方案 §13.17），NetworkPolicy 只承担网络层隔离**，不再作为 header 信任的依据（GW1） |
| DP1b | **Ingress 路由共 3 条：** `/` → gateway:8080、**`/ws/chat` → notify-svc:8089**（WebSocket 不经 gateway，N1；`wss://` 在此终止 TLS；访问日志脱敏要求见 N2）、`s3.<domain>/` → rustfs:9000。Ingress Controller 以 LoadBalancer 暴露；RustFS 9001 控制台、Prometheus、Grafana、Jaeger、Elasticsearch **不经 Ingress 暴露**。**控制器访问日志脱敏（N2③ 的公共配置落点）：** 启用 Ingress 时由 `templates/ingress-controller-configmap.yaml` 在 `networkPolicy.ingressNamespace` 渲染 `log-format-upstream`，资源名取 `ingress.controllerConfigMapName`（默认 `ingress-nginx-controller`）；格式以 `$uri` 替代 `$request`，**不得出现 `$request_uri` / `$args`**，使 `/ws/chat?token=<JWT>` 的查询串不进入控制器原生日志。**接线硬要求：** ingress-nginx controller 的 `--configmap` 必须指向该 namespace/name，否则本资源不生效；自定义控制器部署须同步调整启动参数或 values。验收须实际命中 `/ws/chat` 并检查控制器日志不含 `token=` |
| DP2 | Helm Chart：单 chart，环境区分 values（dev/staging/prod）；**服务清单驱动统一模板**——`templates/deployments.yaml` / `services.yaml` 以 `range .Values.services` 渲染，不逐服务复制模板。**`values*.yaml` 与 `templates/` 中的服务清单需同步为 8 个**（coupon-svc / review-svc / contract-svc 三个条目已于 2026-09-15 删除） |
| DP3 | 迁移编排：**6 个 MySQL 库 + 1 个 MongoDB 索引初始化**，跨库无物理外键，顺序按业务层数据引用（方案 §13.10）。Helm hook post-install/pre-upgrade Job 按序执行（pre-install 阶段 infra 尚未创建，不可用）。**分批：batch 1（无跨库依赖，但 Helm 同权重 hook 仍按名称逐个创建并等待完成，故实际串行 migrate up）`user_db` / `product_db` / `payment_db` / `ca_db` → batch 2（引用 batch 1，串行）`sourcing_db`（供应商副本 ← user-svc）→ `order_db`（user_id / product_id / sales_id / 证书引用）→ batch 3 notify-svc MongoDB 索引初始化**（helm values 中位于 `migration.batch2` 列表末位、hook-weight 30——与 batch 2 同属一个递增权重的串行序列，位于 `order-svc` 之后；本条按方案 §13.10 称其为 batch 3，两处指同一 Job）。`product_db` 含优惠券模板 / 实例 / 核销表；`ca_db` 含 CA 证书表与合同 / 签名表。就绪门见 DP3a；expand-contract 约束见 DP3b。user-svc 首个 senior_admin 引导（seedadmin）于迁移完成后以一次性 Job 执行（U18a） |
| DP3a | **就绪门：** 本地由脚本按 batch 执行 `migrate up`（带重试）；K8s 业务 Pod 的 init container 轮询 MySQL 端口可达**且** `schema_migrations` 版本 ≥ 期望值——**期望值由 helm values 的 `migration.expectedVersions.<服务名>`（**map；某服务期望值为 0 时不渲染该服务的 init container**）注入为环境变量 `MIGRATION_EXPECTED_VERSION`（登记见 GC43 附表），随迁移文件新增同步递增**——之后才启动业务容器；纯 gRPC 服务的就绪探针为 gRPC Health（`service: ready`，H6），不存在 `/ready` |
| DP3b | **兼容性约束（强制 expand-contract）：** 同一发布内只允许加表 / 加列 / 加索引，禁止删列、改列类型、重命名；删除类变更隔一个发布周期执行。**豁免（2026-10-17 登记）：** 尚未上生产、且每张表只有单一读写方的库，其**整改型 `MODIFY`**（列类型 / 宽度 / 时间精度对齐；历史唯一用例为 `ca_db` 原 000003 的 `user_id VARCHAR(255)`→`VARCHAR(36)` 与时间列 `TIMESTAMP`→`DATETIME(3)`，2026-10-22 因项目处于未建库窗口、该支迁移已删除并把列变更并入 000001 / 000002 建表语句（登记见 4.3 的 CT1 迁移登记块），故本豁免暂无现役用例、规则保留供将来的已建库整改引用）不受本条「禁止改列类型」约束——前置条件三条：① 无第二个读写方（无并发查询依赖旧类型语义）；② 存量可在 up.sql 内回填且不填零值；③ down.sql 只还原列定义、不删数据。**删列与重命名的禁止不放宽**；已上生产的库一律适用本条原文 |
| DP4 | CD：`.github/workflows/cd.yml` 触发 ArgoCD 同步，ArgoCD 监控 helm/ 自动同步 k3s |
| DP5 | CI 流水线见 3.11 节 CI2 |
| DP6 | 可观测性：Prometheus /metrics + Grafana / OpenTelemetry→Jaeger / Filebeat→ES |
| DP7 | 备份：Velero PVC 快照（**集群级组件，不随本 chart 发布**——快照范围须含 **GC42 的快照最低集**：`mongodb` / `rustfs` / `elasticsearch` / `<release>-mysql-backup`）+ MySQL CronJob mysqldump（`templates/backup-cronjobs.yaml`，仅 `infra.mysql.enabled` 时渲染；生产为外部托管 MySQL 时由托管方负责） |
| DP8 | 本地开发：docker-compose.infra.yml + .env → viper；.env 中 localhost，容器内通过 compose environment 覆盖为容器名 |

---

## 八、项目结构（Monorepo 目录布局）

> **定位：** 本节为目录布局的**权威源**（方案 §九 只保留模块边界概述）。逐目录职责与服务内部划分以 §四 各服务节为准，本树只定位置。

```
ceramic-trade/
├── services/                     # 8 个微服务
│   ├── gateway/                  # API 网关（无数据库，无 migrations/）
│   │   ├── cmd/                  # 入口 main.go
│   │   ├── internal/             # auth（JWT 验签）/ proxy（路由转发）/ ratelimit（限流）/
│   │   │                         # dashboard（gRPC 聚合）/ auditlog（ES 代理）/ webrender（SSR 渲染 + 收银台页）
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── user-svc/                 # 用户与权限服务（MySQL: user_db）
│   │   ├── cmd/                  # main.go + seedadmin/（独立二进制 user-svc-seedadmin，U18）
│   │   ├── internal/             # 注册登录 / RBAC / 销售自动分配 / 供应商能力标签 / 证书管理入口
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── product-svc/              # 产品服务（MySQL: product_db；内含优惠券模块）
│   │   ├── cmd/
│   │   ├── internal/             # 产品 CRUD / 分类 / 区域定价 / 媒体 / 搜索 /
│   │   │                         # coupon（模板 CRUD / 定时发放 / 行为触发 / 核验与核销）
│   │   ├── migrations/           # 含优惠券模板 / 实例 / 核销表
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── order-svc/                # 订单编排服务（MySQL: order_db）
│   │   ├── cmd/
│   │   ├── internal/             # order / fulfillment / event（无 inquiry：询盘为 notify-svc 会话，订单侧无业务对象）
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── sourcing-svc/             # 采购寻源竞价服务（MySQL: sourcing_db）
│   │   ├── cmd/
│   │   ├── internal/             # 寻源单生成 / 供应商匹配 / 报价排序 / 供应商选定 / 供应商副本同步
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── payment-svc/              # 模拟第三方支付网关（MySQL: payment_db；纯 gRPC，收银台由 gateway 渲染）
│   │   ├── cmd/
│   │   ├── internal/             # 支付单状态机 / 退款 / 交易记录 / 幂等去重 / 惰性关单
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── ca-svc/                   # 签名域服务（MySQL: ca_db；Redis 仅承载 CRL 集合；纯 gRPC）
│   │   ├── cmd/
│   │   ├── internal/
│   │   │   ├── certificate/      # CA 模块：crypto/rsa + x509 签发 / 验签 / 吊销 / CRL
│   │   │   └── contract/         # 合同模块：模板渲染(HTML) / 签章协调 / 签名数据存储 / 合同状态
│   │   ├── migrations/           # 含合同与签名表
│   │   ├── Dockerfile
│   │   └── go.mod
│   └── notify-svc/               # 通知与实时通信服务（MongoDB）
│       ├── cmd/
│       ├── internal/             # 在线询盘 WS（连接管理 / 离线补投）/ inbox 站内消息 / 邮件 / 角色解析
│       ├── migrations/           # MongoDB 索引初始化脚本
│       ├── Dockerfile
│       └── go.mod
├── web/                          # 前端（Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS）
│   ├── client/                   # 客户 Web（完整产品形态）
│   ├── admin/                    # 管理后台 Web（后期可迁移 Flutter，方案 §八）
│   ├── supplier/                 # 供应商 Web Portal（后期可迁移 Flutter，方案 §八）
│   └── vendor/                   # 自托管第三方脚本（htmx / alpine csp 构建 / tailwind 3.4.16 预编译 CSS / jspdf 四个文件），gateway embed
├── proto/                        # 共享 Protobuf 定义（集中式，buf 管理）
│   ├── buf.yaml                  # lint + breaking change 规则
│   ├── buf.gen.yaml              # 代码生成配置（Go 输出路径）
│   ├── buf.gen.docs.yaml         # 文档生成配置
│   ├── common/v1/                # 共享消息：Pagination / Money / TimeRange / StatsOptions
│   ├── user/v1/  product/v1/  order/v1/  sourcing/v1/
│   ├── payment/v1/                         # notify-svc 无 gRPC server（§2.5 / 4.8），不设 notify/v1 目录
│   ├── ca/v1/                    # CertificateService + ContractService（同一 proto 包两个 service）
│   │                             # product/v1 含 ProductService + CouponService
│   └── gen/go/                   # buf generate 产出（.gitignore）
├── pkg/                          # 公共 Go 模块（独立 go.mod，经 go.work 引用）
│   ├── go.mod
│   ├── logger/  config/  apperr/  health/  jwtx/  grpcx/  certreason/
│   ├── db/  middleware/  outbox/  locale/  otelx/  testutil/
├── configs/                      # 基础设施配置文件
│   ├── prometheus.yml            # 抓取目标（8 个：5 业务端口 + 3 个独立 METRICS_PORT——user 9081 / payment 9085 / ca 9086）
│   ├── filebeat.yml              # 日志采集（含 /ws/chat* query string 剥离规则）
│   ├── grafana/datasources/      # Grafana 数据源
│   └── redis/users.acl           # Redis ACL 分账号文件（INF5 / GC17 附表 B；Redis aclfile 不接受注释）
├── scripts/                      # 开发与部署辅助脚本
│   ├── init-databases.sql        # MySQL 首次启动创建 6 个服务 Database（含每服务独立账号）
│   ├── init-kafka-topics.sh      # Kafka topic 预创建（5 个业务 topic）
│   ├── init-mongo.js             # MongoDB 应用用户与库初始化
│   ├── init-rustfs.sh            # RustFS bucket 创建、匿名读策略、CORS（浏览器直传前提，GC47）；控制台凭据由部署清单 env/Secret 注入（GC41）
│   ├── migrate.sh                # 按 batch 带重试执行 migrate up（本地就绪门，DP3a / CI1）
│   ├── init-es.sh                # ES 索引模板 + ILM 保留策略（GC46 / F1；chart 内嵌副本见 files/）
│   └── review/                    # 需求文档机械检查（`doclint.py`；CI2 配置门禁引用）
├── docs/
│   ├── grpc/                     # protoc-gen-doc 产出（无 adr/：历史 ADR 001 / 002 已删除，技术决策以本文件与方案 v4.6 为准）
│   └── superpowers/              # 需求（本文件）与实施计划
│       ├── requirements/         # §四 拆分件：4.1–4.8 七个服务需求
│       ├── requirements-index.md       # 索引（不用通读即可定位）
│       ├── requirements-governance.md  # 治理规则（唯一事实源 / 编号 / 验收门槛）
│       └── requirements-id-registry.md # 编号台账（封存缺号 + 校验规则）
├── helm/
│   └── ceramic-trade/            # Helm Chart（8 服务 Deployment + Service + 基础设施 StatefulSet + NetworkPolicy）
│       ├── templates/            # 渲染模板（含 infra-networkpolicies.yaml / backup-cronjobs.yaml / infra-init-jobs.yaml）
│       ├── files/                # chart 内嵌初始化脚本（init-kafka-topics.sh / init-rustfs.sh / init-es.sh，INF4）
│       └── migrations/<svc>/     # services/<svc>/migrations/ 的同步副本（DP2；CI 有漂移门禁）
├── docker-compose.yml            # 本地全栈联调（8 微服务 + 基础设施）
├── docker-compose.infra.yml      # 仅基础设施（MySQL/Redis/Kafka/MongoDB/RustFS/ES/Filebeat/Jaeger/Prometheus/Grafana）
├── .github/workflows/
│   ├── ci.yml                    # lint → test(unit+integration) → docker build → push GHCR
│   └── cd.yml                    # 触发 ArgoCD 同步
├── go.work                       # Go workspace（use ./services/* ./pkg）
├── Makefile                      # make test / lint / proto / migrate-up（dead-letter-replay 待实现）
├── .env.example                  # 环境变量模板（提交到仓库，不含真实密钥）
├── .env                          # 本地环境变量（.gitignore）
├── .gitignore
└── README.md
```

| # | 需求 |
| --- | ------ |
| ST1 | **每服务标准布局：** `cmd/` + `internal/` + `migrations/` + `Dockerfile` + 独立 `go.mod`。**gateway 无 `migrations/`**（无数据库）；notify-svc 的 `migrations/` 存 MongoDB 索引初始化脚本而非 SQL |
| ST2 | **`internal/` 不得跨服务引用：** 服务间只经 REST / gRPC / Kafka 通信（方案 §12.1）；共用代码一律下沉 `pkg/` |
| ST3 | **`gateway/internal/webrender/` 内部代码隔离：** SSR 渲染与收银台页集中在此包，不与 `proxy` / `auth` 交叉引用，以便后续整体拆为独立 **web-svc**（方案 §八 Flutter 备注中的拆分触发条件） |
| ST4 | **合并模块以子目录承载，不新建服务目录：** `ca-svc/internal/{certificate,contract}/` 两个模块共用 `:8086` 与 `ca_db`（§4.3 / §4.5）；`product-svc/internal/coupon/` 与产品共用 `:8082` 与 `product_db`（§4.2）。`proto/ca/v1/ca.proto` 内含 `CertificateService` + `ContractService` 两个 service，`proto/product/v1/product.proto` 内含 `ProductService` + `CouponService` |
| ST5 | **`proto/` 集中式单一目录：** 全部服务共用，buf 管理 lint 与 breaking change；`gen/go/` 为生成产出，入 `.gitignore` 不提交（§3.9） |
| ST6 | **`pkg/` 为独立 Go module：** 自有 `go.mod`，经根 `go.work` 的 `use ./pkg` 被各服务引用；`pkg/outbox` 的依赖方 = order-svc / user-svc / sourcing-svc 三个发布端（OB1）**另加 product-svc（仅消费端，OB7 / GC16）**、**notify-svc（仅消费端指标 `NewConsumerMetrics` 与消费端链路提取原语 `ContextFromTraceHeaders`，OB7 / GC52 / OT4）**（§2.3） |
| ST7 | **骨架占位：** 各服务 `Dockerfile`、`docker-compose.yml`、`ci.yml` / `cd.yml`、`helm/` 模板在项目初始化时为骨架占位，在对应 Phase 实现时填充（§2.4 构建顺序） |
| ST8 | **`cmd/` 形态：** `cmd/main.go` 只做依赖组装与生命周期（bootstrap 按 logger → config → otel → DB/Redis → clients → services → router/gRPC → metrics → outbox worker → listen/graceful 编号注释；**第 1 步固定为 `logger.MustNewFromEnv()`（L27），其 cleanup 必须在第 1 步就 `defer`——注册最早则退出时最后执行，保证日志 flushing / 写入器关闭（L11）晚于一切业务关停**）；服务专项配置集中在 `cmd/config.go` 的 `svcConfig` + `loadSvcConfig`（**嵌套 key 的 env 绑定一律用 `pkg/config.BindEnv`**（C9；直接调 `viper.BindEnv` 仅覆盖 os env，「仅 `.env` 文件」的本地裸跑取不到值），**禁止 `viper.GetString` 散落 main**；**config 装载后须调用 `pkg/config.Validate` 校验必需键**（各服务应传的子集见 §一 附表 GC43-B），config 加载统一用 `pkg/config.MustLoad`（C10）。**显式依赖组装，不引入 DI 框架**（wire / fx）；构造参数 ≤4 用位置参数，更多用 Deps/Options struct。**一次性 Job 用独立 binary `cmd/<job>/main.go`**（禁主 main 内 `os.Args` 分支），与 Dockerfile / Makefile 同步构建（U18 seedadmin 即此形态） |
| ST9 | **关停顺序：** 主服务 graceful shutdown → outbox worker → **metrics 最后停**（关停窗口保留可观测性）；排空预算读 `SHUTDOWN_GRACE` 注入值（GC43 / GC53，禁硬编码） |
| ST10 | **明确不做（防过度设计）：** ① 不拆 `store` 大接口（单库单服务下聚合接口 + 测试内嵌覆写 mock 已够用）；② 不拆 `service` 子包（约 15 文件以内单包，超规模再按域拆）；③ **事件契约不 proto 化**（GC18 已定 JSON + outbox 标准信封；事件类型常量与 payload 是产生方领域知识，留服务 `internal/service/event.go`）；④ `model` 不依赖服务内 `service`/`store`/`handler`（可引 pkg 基础包）；⑤ `handler` 不手写分页 / RBAC / 错误映射，一律走 pkg（GC23 / GC54 / E2） |
| ST11 | **新服务骨架 checklist：** ① 建 `services/<name>-svc`（ST1 形态）+ `go mod init` + 加入 `go.work` / `go.work.sum`；② `cmd/main.go` 以 user-svc 为底稿替换依赖组装（ST8）；③ proto 契约先行（`make proto`），gRPC server 经 `grpcx.NewServerUnaryInterceptors`（流式：`grpcx.NewServerStreamInterceptors`）一次性挂接 protovalidate + 调用方白名单（DP1a / G13），**不得手写拦截器列表**；④ 路由逐端点按 §九 角色列声明 `middleware.RequireRole`（GC54）；⑤ migrations 与 model 结构体逐字段对齐（GC24 / GC27）；⑥ 列表端点内嵌 `middleware.PagingQuery`（GC23）；⑦ 有 Kafka 事件：service 层定义事件类型映射与 payload，**与业务写同事务落 outbox**（禁先发事件后落库；列口径 OB2；OB8 直接发布的服务除外）；⑧ 测试按 GC14（service 编排 mock store + handler 绑定 / 错误映射；横切件已由 pkg 测试覆盖，不重复测） |

---

## 九、REST 端点总表（全项目唯一权威源）

> **定位：** 全项目 REST 端点的**唯一定义处**（方案文档 §三 流程图中出现的端点仅为步骤标注，不再重复定义）。新增 / 修改端点**先改本表**再改代码与各节需求。
> **通用约定：** ① 全部业务端点前缀 `/api/v1/`，经 gateway 转发（`/ws/chat` 除外，直连 notify-svc）；② 分页遵守 GC23（列表 `page` + `page_size`，inbox 与会话历史用游标；**游标分页端点的 `limit` 统一默认 20、上限 100，超限返 400**——`GET /notifications` / `GET /conversations/{id}/messages` / `GET /conversations` 三行同此口径；**游标列表响应统一为 `items[]` + `next_cursor`（缺省 = 无更多）——上述三行与 §9.5 死信列表行同此信封，数组键为 `items`（2026-11-26 登记：此前仅 WS `catchup_messages` 帧在 N44 定义了 `messages[]`，REST 游标列表的数组键无登记处）**）；③ 每个端点显式 `RequireRole`，跨用户资源另做归属校验（M4 / GC8）；④ Web 返回 HTML、Flutter 返回 JSON，同一路径两种表述（GC21 / GW12）；⑤ 写操作幂等键：`POST /orders` 用 `Idempotency-Key` 头（OR16），支付用 `biz_no` / `refund_no`（PAY5），核销用 `coupon:idem:{order_id}` 的 DB 唯一索引（PR18），签章用 `order_id`（CT8）；⑥ **路径的服务归属 = 该行所在小节**；同名路径出现在多个小节时**必须显式消歧**（否则视为缺陷）——现存唯一例：`/api/v1/admin/ops/{service}/dead-letters`（5 个服务各一份，`service` 取 `order-svc` / `user-svc` / `sourcing-svc` / `product-svc` / `notify-svc` 白名单，非法值 400；gateway 按 `{service}` 段直接转发，**不经 §9.6 的 `/api/v1/**` 通配转发**）；⑦ **成功码口径：** 默认 **200**（携响应体）；**仅创建资源用 201**（已登记：`POST /api/v1/auth/register` → 201，携 `sales_bind_fallback` / `sales_id`，CL62）；**无响应体的成功用 204**（已登记：两个 OTP 发送端点、`POST /api/v1/admin/employees/{id}/reset-password`、`POST /api/v1/admin/suppliers/{id}/approve` 与 `…/reject`、`POST /api/v1/auth/logout`、`POST /api/v1/auth/change-password`、`POST /api/v1/auth/password-reset`、`DELETE /api/v1/admin/products/{id}`、`DELETE /api/v1/admin/coupon-templates/{id}`、`POST /api/v1/notifications/{id}/read`、`POST /api/v1/notifications/read-all`、`POST /api/v1/conversations/{id}/read`（notify-svc 三个已读写端点，无响应体））；新增端点须在本表登记成功码，未登记一律视为 200。**下列五个订单写端点的默认响应（本条为权威口径；不表示五者均直接推进状态）：`POST /orders/{id}/cancel`、`PUT /orders/{id}/assignment`、`POST /orders/{id}/production`、`POST /orders/{id}/progress`、`POST /orders/{id}/qc` 五行成功时返回该订单变更后快照；**`POST /orders/{id}/contract/signatures` 不适用本默认响应，采用 §9.3 该行的 `{verified, signature_id, signed_at}` / `{verified:false, reason_code}` 专用契约**，字段集 = OR11 详情字段（含 `status` 与本步写入的状态时间戳列），成功码 200**；**五行的 `payment_status` 一律取 `QueryPayment` 权威值（2026-11-21 裁决；台账最近已知值仅作查询失败回退），但本五端点不因此新增 `QueryPayment` 惰性关单 / 兜底推进的写副作用——该副作用仍只由⑧已登记的三个 GET 端点承担**；**sourcing-svc `POST /api/v1/sourcing/{id}/select` 同此口径：成功码 200，返回该寻源单变更后快照，字段集 = §9.4 详情行 A / SA / S 视角（S12）**；与「无响应体用 204」并列表述冲突时以本条为准，重复触发按⑧③ 状态机兜底返回 `FailedPrecondition`。**⑧ 写端点幂等的默认口径（本表全部 POST / PUT / DELETE 端点适用，服务件与备注只需声明例外）：** 未显式声明幂等的写端点按下列三类默认口径执行——**① 唯一约束兜底**（`users.email` / `users.employee_no`、`media.object_key`、`coupon_templates.name`、`signatures.order_id`、`transactions.biz_no` / `payment_no`、`refunds.refund_no`、`orders.idempotency_key`、`coupon_usages.idempotency_key`、`order_payments` 的 PK 等：约束冲突即判幂等命中，不新增行、不重复发事件、不重复发通知）；**② 覆盖语义**（`PUT` 全量覆盖类与状态设置类 `/status`、`/tags` upsert：重复提交同值幂等且**不写审计**；取值变化视为改派 / 改绑，按对应服务件口径处理）；**③ 状态机兜底**（重复触发状态迁移按各服务状态机返回 `FailedPrecondition`（409、`ErrFailedPrecondition=40900`，E2 / E7 落地码），见 OR1 / PAY16 / S14）。**各服务状态机已登记的幂等重放例外按该状态机口径执行**（例：S14 已 `SUPPLIER_SELECTED` 的同目标重复选定为幂等成功，S12 / §9.4）。**例外必须显式声明**——已声明者：`POST /admin/coupons/issue` 与 `POST /sales/coupons/issue`（无幂等键、按新发放处理）、`POST /admin/products` 与两处预签名端点（天然非幂等）、`POST /admin/employees/{id}/reset-password`（以最后一次为准）、`PUT /orders/{id}/assignment`（OR15 口径）、`POST /orders`（OR16 `Idempotency-Key`）、`POST /orders/{id}/shipment` 与 `…/shipment/bl`（`QC_PASSED` 下同内容幂等返回、异内容 409；`SHIPPED` 后重放返 409）、`POST /users/me/certificate/reissue`（`nonce_id` 幂等）、`POST /auth/password-reset`（OTP 单次消费）、`POST /sourcing/{id}/bids`（upsert）、`POST /conversations/{id}/read`（`max` 单调推进）、`POST /orders/{id}/qc`（追加式 + `report_object_keys` 同内容去重，见该行）、`POST /orders/{id}/progress`（追加式、天然非幂等，每次追加一条进度并发布一条 #12，FF2 / 该行）、`POST /orders/{id}/payments` 与 `POST /orders/{id}/acceptance`（均以 `order_payments` 台账为判据、不读 `Idempotency-Key` 头，见该两行 / FF9）、`POST /admin/ops/stuck-orders/{id}/finish`（先 CAS 推进、affected = 0 返 409 且不写事件，见该行）。**`GET` 一律不计入幂等项**（读端点无副作用，天然幂等无需声明）；**已登记例外（2026-11-03；2026-11-18 增补订单详情端点）：`GET /api/v1/payments/{payment_no}`、`GET /api/v1/orders/{id}/payments/latest` 与 `GET /api/v1/orders/{id}`（订单详情的权威 `payment_status` 取数，OR11）三个端点承担 `QueryPayment` 惰性关单写副作用与订单兜底推进（PAY11 ③ / OR4），响应头一律 `Cache-Control: no-store`，重复调用幂等、无副作用**
> **角色缩写：** 公 = 无需认证 / 登录 = 任意已认证用户 / C = customer / S = sales / I = inspector / A = admin / SA = senior_admin / SUP = supplier。 **角色列书写规范：** 角色列只写枚举集合（`公` / `登录` / `C` / `S` / `I` / `A` / `SA` / `SUP` 及其 `/` 组合）；资源归属与视角限定（「本人」「本人订单」「供应商视角」等）写在备注列；**禁止未枚举表述**（如「订单参与者」「会话双方」「内部角色」）

### 9.1 user-svc（:8081）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| GET | `/api/v1/auth/challenge` | 取注册 PoP nonce（响应 `{nonce_id, nonce}`，注册请求须回传 `nonce_id`） | 公 | `user:challenge:{nonce_id}`，GETDEL 单次使用（U2 / CA2） |
| POST | `/api/v1/auth/otp/send` | 发送邮箱 OTP | 公 | 统一 204，60s / 10 次每日闸门（U2 / GC17）；**幂等：限流非幂等**——无请求级幂等键，重复提交由 60s 冷却 / 每日 10 次两道闸门拦为 429（`ErrRateLimitExceeded`，E2 / U2），**非幂等命中** |
| POST | `/api/v1/auth/register` | 注册（**customer / supplier**） | 公 | 必填 `code` + `public_key_pem` + **`nonce_id`** + `pop_signature`（U2 / U4）；`role` 白名单 `customer\|supplier`，缺省 customer；supplier 注册落 `status='pending_review'`，不可登录、待 U20 审核通过后转 `active`；**另有可选字段 `sales_employee_no`（U3 销售工号；无效不返 400，WARN + 回退自动分配）**。**响应 `{user_id, role, status, cert_id, sales_id, sales_bind_fallback}`**（U3 / U4；CL62 据此提示销售绑定回退）；**成功 201**（CL62 / §九 通用约定 ⑦） |
| POST | `/api/v1/auth/login` | 登录 → access(15min) + refresh(7d) | 公 | 5 次/自然日锁定（U5）；**响应 `{access_token, refresh_token, expires_in, must_change_password}` 见 U6 响应字段清单**（成功 200）；**幂等：刻意非幂等**——每次成功登录签发一对新 access / refresh token（U24 支持多设备同时在线、各条目独立可追溯），重复提交产生多对 token 属已接受口径 |
| POST | `/api/v1/auth/refresh` | 刷新 token（rotation + 复用检测） | 公 | **豁免 `JWTAuth`**：以请求体 refresh token 认证；access 过期后必须仍可调（U6 / FE8）；**请求体 `{refresh_token}`、响应 `{access_token, refresh_token, expires_in}` 见 U6 响应字段清单**；复用检测与异常吊销语义见 U24 / J9 / J10（`> 60s` 判定泄露并首次即 `RevokeAll`） |
| POST | `/api/v1/auth/logout` | 登出，吊销本用户全部 refresh | 登录 | U6；**幂等：天然幂等**——`RevokeAll` 重复执行无副作用（U24 按 `user:refresh_idx:{user_id}` 批量删除，键已不存在即空操作），重复提交仍返回成功 |
| POST | `/api/v1/auth/change-password` | 改密，成功后吊销全部会话 | 登录 | U6；**幂等：天然幂等（重复提交不产生第二份有效凭据）**——首次成功后旧口令已失效，重复提交因旧口令校验不通过返 `ErrInvalidParam`（40001 / 400），不写第二份 hash、不重复 `RevokeAll`（fail-closed 时序，U6） |
| POST | `/api/v1/auth/password-reset/otp/send` | 发送密码重置 OTP（邮箱） | 公 | 复用 U2 两道闸门与 `user:otp:{email}`（`purpose=reset`）；已注册邮箱才发信，未注册同样返回 204（防枚举），U6；**幂等：限流非幂等**——同 `otp/send`，重复提交由 60s 冷却 / 每日 10 次闸门拦为 429，非幂等命中 |
| POST | `/api/v1/auth/password-reset` | 校验 OTP + 新口令重置 | 公 | 成功后 `RevokeAll` 吊销全部会话（fail-closed 同改密时序），U6 / U25；**请求体 `{email, code, new_password}`**——`code` 为 `purpose=reset` 的 OTP，`new_password` 强度同 U25 |
| GET | `/api/v1/users/me` | **当前用户信息**（SSR Header / 账号安全页 / 证书状态取数） | 登录 | 仅本人，U23 |
| PUT | `/api/v1/users/me/name` | 本人改名 | 登录 | 仅本人（路径无 id），U16 |
| POST | `/api/v1/users/me/certificate/reissue` | 证书自助补发 | 登录 | 新公钥来自浏览器，U21 |
| GET | `/api/v1/admin/certificates` | 证书列表（查 users 冗余字段） | A / SA | U21 |
| POST | `/api/v1/admin/certificates/{cert_id}/revoke` | 吊销证书 | A / SA | 转 ca-svc gRPC；**请求体可携 `reason`（吊销原因，可选），透传 `RevokeCertificate` 落 `certificates.reason`（CA7）**；**成功 204、无响应体**（§九 通用约定 ⑦）；吊销仅对未来生效、历史已签章合同状态不变（CA4 / CT5）；**幂等：天然幂等**——已 `revoked` 的证书重复吊销返回成功、`revoked_at` 仅首次写入不覆盖（CA4：as-of 判定的时间基准不得被重试后移）；**审计落点（登记）：user-svc 侧写 `action=revoke_cert`（L18 user-svc 组）/ `resource=cert:{cert_id}`，`user_id` 取证书属主 UUID、附加字段 `operator_id` 取操作者 JWT 身份（GC8 敏感操作）；ca-svc 侧同 action 但 `user_id` 记 `-`（CA4，无发起人入参通道）——两侧不得省略，否则按当前需求文字发起人在 365 天审计索引里无从追溯** |
| POST | `/api/v1/admin/certificates/verify` | 调试验签 | A / SA | 转 ca-svc gRPC；**请求体 `{cert_id, document_hash, signature, verify_at?}`**（前三项必填；`verify_at` 可选，历史签章 as-of 重验 CA9，缺省按当前时刻实时判定；字段口径同 CT3 / CL38 / AD69）；**响应 `{valid, reason_code?, message?}`**——`valid` 为 bool，判定按 CA3 四段无条件递进，`reason_code` 取 `certificate_revoked` / `cert_expired` / `cert_not_yet_valid` / `signature_verification_failed` / `other`（兜底；**`certificate_not_found` 不在 200 响应体枚举内**——证书不存在按 CA3 ① 走 `FailedPrecondition`→409，E7），自由文本 `reason` → `reason_code` 的映射表见 U21 ②（user-svc 编排层最佳努力映射；CA3 明令调用方不得按文案分支）；`message` 为与 `reason_code` 同源的稳定英文文案（E10）；成功码 200；**错误码不在本行另设，一律经 E7 统一映射**：`Unavailable`（MySQL 不可用、CA5 fail-closed，绝不伪装 `valid=false`）→ `ErrServiceUnavailable`（50300 / 503）、`FailedPrecondition`（证书不存在、CA3①）→ `ErrFailedPrecondition`（40900 / 409）；前端据 HTTP 503 与 `valid=false` 区分「服务不可用」与「验签不通过」（AD69）；**幂等：天然幂等**——纯只读验签查询、无业务写入（`verify_at` 是可选入参而非状态迁移），重复提交结果相同、可安全重试；**入参编码与透传义务（登记，不得收下即丢弃）：`document_hash` 为 64 字符小写 hex 字符串（§9.3 下发口径），user-svc 必须 hex 解码为 32 字节再填 `VerifySignatureRequest.document_hash`（proto 侧 `bytes.len = 32`，原样传 64 字符即被 protovalidate 拒成 `InvalidArgument`、误报为验签不通过）；非 64 位十六进制 → `ErrInvalidParam`（40001 / 400）；`signature` 为 base64 解码后的签名字节（≤ 4096，CA2）；`verify_at` 为 ISO 8601 UTC（FE11）解析成 `google.protobuf.Timestamp` 后**原样透传 ca-svc**（CA9 的 as-of 入参；未传则留空由 ca-svc 按当前时刻判定），user-svc 不得自行忽略或本地判定** |
| GET | `/api/v1/admin/customers` | 客户列表（搜索 / 筛选 / 分页；**筛选参数 `sales_id=unassigned` 返回待分配（无绑定销售）客户清单**，U8 / AD51） | S / A / SA | 销售仅见本人名下（U16）；`sales_id=unassigned` 取 `sales_id IS NULL` 的客户，不受该归属限制（其本就无归属销售）；**查询参数 `q`（邮箱 / 姓名模糊，SQL `LIKE`，同 U21）/ `status` / `region_id` / `sales_id` / `page` / `page_size`（GC23）；响应 `{user_id, email, name, region_id, country, language, status, sales_id, sales_bound_at, created_at}`（仅基础信息，U16）** |
| GET | `/api/v1/admin/customers/{id}` | 客户详情（仅基础信息） | S / A / SA | U16；**响应字段 = 客户列表项同构 `{user_id, email, name, region_id, country, language, status, sales_id, sales_bound_at, created_at}`（同 `GET /admin/customers`，不含订单统计）；订单状态统计（AD52）由 gateway SSR 层对该客户逐状态调 `GET /api/v1/orders?customer_id={id}&status={S}&page_size=1` 读 `total` 聚合（10 状态），不新增专用统计端点（分页 `total` 即该状态行数）** |
| PUT | `/api/v1/admin/customers/{id}/sales` | 绑定 / 更换绑定销售 | A / SA | U17；**请求体 `{sales_id}`（必填，目标须为 `role=sales` 且 `status=active`，否则 400；无「解绑」语义，更换即覆盖）** |
| GET | `/api/v1/admin/employees` | 员工列表 | SA | U18；**查询参数 `q`（姓名 / 邮箱 / 工号模糊，SQL `LIKE`）/ `role`（4 个内部角色）/ `status` / `page` / `page_size`（GC23）；响应 `{user_id, email, name, role, employee_no, region_id, country, language, status, must_change_password, created_at}`（不含口令哈希与任何 token）** |
| POST | `/api/v1/admin/employees` | 创建员工（含工号 / 初始密码） | SA | 置 `must_change_password=1`，U18（**请求字段见 U18 请求体字段清单**；响应 = 详情结构且 `must_change_password` 必为 `1`，成功 200） |
| GET | `/api/v1/admin/employees/{id}` | 员工详情 | SA | U18 |
| GET | `/api/v1/admin/employees/options` | **员工选项（OR15 指派驻场监造的下拉数据源）**：查询参数 `role`（必填，仅 `inspector`），返回 minimal `{user_id, name, employee_no}`，按 `name` 排序 | A / SA | U18 / OR15 / AD73；员工全量列表为 SA 独占（U18），无本端点则 admin 视角的指派表单无数据可填 |
| PUT | `/api/v1/admin/employees/{id}` | 编辑员工（含改名 / 改角色） | SA | 改角色先 RevokeAll 再落库，U18 |
| POST | `/api/v1/admin/employees/{id}/status` | 禁用 / 启用 | SA | U18；**请求体 `{status}`，枚举 `active` / `disabled` 二值必填**（与 `users.status` 三值同列，另 `pending_review` 不由本端点设置）；响应 = 详情结构（含 `disabled_at`），成功 200；禁用先 `RevokeAll` 再落库、启用置 `disabled_at = NULL`（U18） |
| POST | `/api/v1/admin/employees/{id}/reset-password` | **重置员工口令**（生成一次性口令 + 邮件直发 + 置 `must_change_password=1` + `RevokeAll`） | SA | GC33 / U18 |
| GET | `/api/v1/admin/suppliers` | 供应商列表（含能力标签；`status=pending_review` 为待审核列表） | A / SA | U19；**查询参数 `q`（姓名 / 邮箱模糊，SQL `LIKE`）/ `status`（`pending_review` / `active` / `disabled`）/ `region_id` / `category`（L1 材质 code，命中含该标签者）/ `page` / `page_size`（GC23）；响应 `{user_id, email, name, country, region_id, language, status, created_at, tags[{category, quality_standard}]}`** |
| GET | `/api/v1/admin/suppliers/{id}` | **供应商详情（基础信息 + 能力标签；AD56 审核页的数据源）** | A / SA | U19 / AD56 |
| POST | `/api/v1/admin/suppliers/{id}/approve` | 供应商审核通过（`pending_review` → `active`） | A / SA | U20 |
| POST | `/api/v1/admin/suppliers/{id}/reject` | 供应商审核拒绝（`pending_review` → `disabled`，`reason` 必填） | A / SA | U20 |
| PUT | `/api/v1/admin/suppliers/{id}` | 编辑供应商 | A / SA | U19 |
| POST | `/api/v1/admin/suppliers/{id}/status` | 禁用 / 启用（**作用域仅 `active ↔ disabled`**；`pending_review` → 409，须走审核端点） | A / SA | U19 / U20；**请求体 `{status}`，枚举 `active` / `disabled` 二值必填**；响应 **204、无响应体**（§九 通用约定 ⑦）；禁用先 `RevokeAll` 再落库（U19 / U24） |
| PUT | `/api/v1/admin/suppliers/{id}/tags` | 能力标签 upsert（L1 材质 + 质量等级） | A / SA | U9 |
| DELETE | `/api/v1/admin/suppliers/{id}/tags/{category}` | 删除某材质标签 | A / SA | U9 |
| GET | `/api/v1/admin/ops/{service}/dead-letters` | 本服务 outbox 死信列表 | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/{service}/dead-letters/{id}/replay` | 死信人工重放（**复用原事件 `event_id` 保证幂等**） | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；`event_id` 取值口径见 OR20 ④ |

### 9.2 product-svc（:8082，含优惠券模块）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| GET | `/api/v1/products` | 产品列表（**SPU 花色系列**：搜索 / L1 材质筛选 / 分页 + 可选 `quality_standard`） | 公 | **列表项 = 花色系列（SPU，PR1）**：响应项含 `product_id` / `name` / `pattern` / `category`（L1 材质 code）/ **`thumbnail_url`（card 列表卡图的完整公开 URL，可为 `null`——由 product-svc 按 PR5 拼接，前端与 gateway SSR 直接渲染，无图时降级占位，PR7；同一 SPU 有多张 `usable=1` gallery card 时取 `judged_at` 升序首张（即最早完成回流复核者）——该选取与排序规则以本行为唯一登记处，与 `GET /products/{id}` 的 `gallery_images[]` 同序）** / **`price_from`（该 SPU 全部 SKU 展示价最小值，PR4）**；金额一律十进制字符串（GC26 / FE1）；`category` 查询参数只接受 L1 材质 code（器型不是分类维度，在详情页内选择，PR3 / PR8）。按访问者区域展示价格；**未登录 / 无区域按 `DEFAULT_REGION_ID`**（PR4 / PR8）。**默认仅返回在售产品**（PR22 首页取在售、PR8 浏览侧口径；公开端点不返回草稿 / 下架，管理端读全状态走 `GET /api/v1/admin/products`）。**可选查询参数 `quality_standard`（0–5，缺省按 SGS(1) 计价）**——浏览态用缺省、确认订单页切换质量时带上以取该等级价（PR23）。**可选 `sort`（默认 `created_at DESC`）、`limit`（≤20，首页推荐用，PR22——`limit=N` 等价 `page_size=N&page=1` 的 GC23 分页请求、响应同 GC23 结构含 `total`，与 `page` / `page_size` 同传时以后者为准、`limit` 忽略）；`featured` 置顶参与排序**。**不接受 `region_id` 查询参数——登录态一律按 JWT `region_id` claim，未登录或 claim 缺失一律按 `DEFAULT_REGION_ID` 计价**（PR4 / J12 / CL12）。**身份口径：挂 `middleware.OptionalJWTAuth`（M7）——无 token 匿名计价，携带 token 须验签通过（失败 401）** |
| GET | `/api/v1/products/{id}` | 产品详情（**SPU 图文 + SKU 矩阵** + 可用券提示 + 可选 `quality_standard`） | 公 | **响应含 SPU 信息（字段集：`product_id` / `name` / `pattern` / `category`（L1 材质 code——CL22 询价车快照数据源）/ `description`（CL13 图文描述）/ `featured`；与 `GET /products` 列表项同构并增补 `description`）、`gallery_images[]{thumbnail_url}`（轮播 / 列表 card 图集合，可为空；**按 `judged_at` 升序，与 `GET /products` 的 `thumbnail_url` 同序同规则——首张即列表卡图，PR7**）与 `detail_image_url`（唯一详情长图完整公开 URL，可为 `null`；二者均由 product-svc 拼接，不暴露 env）与 `available_coupon_count`（**int ≥ 0，仅 customer 登录态返回、匿名 / 非 customer 为 `null`**：判定 = 当前 JWT `user_id` 名下 `status='unused'` 且 `NOW()` 落实例快照 `valid_from`～`expires_at` 区间内、且按 PR16「命中行」谓词的品类 ∩ 花色两维（不含最小订单数量——详情页无订单行）命中本 SPU 的实例数；CL13 据此提示「N 张券可用」，选券走 CL24 询价车）与其下全部 SKU（`sku_id` / `shape_code` / `size_label` / `specs` / `moq` / `price`（该访问者区域的 SKU 展示价，十进制字符串，PR4 / GC26 / FE1））——价格随详情一次性下发，前端选器型 / 尺寸 / 套装不发额外请求（CL13）；套装为 `shape_code='set'` 的 SKU（PR1）**；PR9；未登录按 `DEFAULT_REGION_ID`（PR4）；`quality_standard` 同上一行；**身份口径同 `GET /products`（M7）**；**非在售 SPU → `ErrNotFound`（404，公开浏览不暴露非在售商品——与 PR9 的 gRPC 下单路径 `FailedPrecondition` 分属两条链路）** |
| GET | `/api/v1/categories` | 材质列表（**仅 L1**，固定 5 值） | 公 | 亦为打标下拉数据源（PR3 / AD55）；**响应扁平 `{id, code, name}` 列表，无 `children`、无 `level`——分类仅 L1 材质单层，器型为 SKU 维度（PR3）；材质标识一律用 `code` 作提交入参、`id` 仅供客户端关联（PR3）**；`name` 由 `name_i18n` 按请求者语言选取（登录态取该用户 `language`、未登录取 `en`，缺失回退 `en`，LO3 白名单；端点不接受语言参数）；**身份口径同 `GET /products`（M7，登录态取 `language` 依赖身份 ctx；上游 `Unavailable` 回退 `en` + WARN，PR3）** |
| GET | `/api/v1/admin/products` | 产品（SPU）列表（管理端，**含草稿 / 在售 / 下架全状态** + 搜索 / L1 材质筛选 / 分页） | A / SA | PR2 / PR8 / AD47 / AD50；公开 `GET /products` 只回在售，管理端读全状态走本端点；**响应项字段 = 公开 `GET /products` 列表项同构并增 `status`**（三值 `on_sale` / `draft` / `off_shelf`，字面值以 PR1 列为唯一源）；**计价基线固定 `region_id=1`（东亚）且缺省 `SGS(1)`，不取管理员 JWT region**，另增 `description`（编辑表单首屏用，AD47）+ `featured`（置顶开关回填，PR22） |
| GET | `/api/v1/admin/products/{id}` | 产品（SPU）详情（管理端，**全状态**，**含 SKU 行**，AD47 编辑表单数据源） | A / SA | PR2 / AD47；不受 PR9 在售约束（管理端 CRUD 与读端点不受限）；**响应含 `gallery_images[]{thumbnail_url}` 与 `detail_image_url`（可为 `null`）及 SKU 行，供媒体管理与详情长图预览；SKU `price` 同样固定 `region_id=1`（东亚）、`SGS(1)`，`base_price` 另行回填** |
| POST | `/api/v1/admin/products` | 创建产品（SPU） | A / SA | PR2；**请求体携 SPU 字段（`name` / `description` / `category`（L1 材质 code，PR3 提交口径）/ `pattern` / 可选 `featured`（PR22））与 `skus[]`（`shape_code` / `size_label` / `specs` / `base_price` / `moq`；`base_price` 必须 > 0，且采用 GC26 的 REST 金额规范形（整数位 ≤10、无多余前导零、小数位 ≤2；0、负值及其他越界均返回 400；同值比较按数值语义）；**`moq` 必须 ≥ 1（PR1 登记），传 0 同样 400；`name` ≤255 / `pattern` ≤64 / `size_label` ≤64 字符（PR1 列宽，超长 → 400，不得穿透到 MySQL 严格模式而变 500）**），SPU 与 SKU 行同事务创建；套装即 `shape_code='set'` 行（PR1）**。**幂等口径（本行自持声明，与 `POST /admin/coupons/issue` 同款写法）：无请求级幂等键——重复提交（双击 / 超时重试）按新建处理，生成多个 SPU 及各自 `skus[]` 行；防重由 AD47 列表按 `name` 人工核对承担** |
| PUT | `/api/v1/admin/products/{id}` | 编辑产品（SPU） | A / SA | PR2；**`skus[]` 全量覆盖该 SPU 的 SKU 集（无独立 SKU 端点，PR2）；SPU 字段（含 `featured`）同创建端点** |
| DELETE | `/api/v1/admin/products/{id}` | 删除产品（SPU） | A / SA | PR2；**级联删除其下 SKU 行——订单侧为一次性快照，不受影响（PR1 / O1）** |
| POST | `/api/v1/admin/products/{id}/status` | 上架 / 下架 | A / SA | PR2；**作用于 SPU，其下全部 SKU 随之上下架（SKU 无独立状态，PR1）**；**请求体 `{status}`，枚举 `on_sale` / `off_shelf` 二值必填**（字面值以 PR1 `products.status` 列为唯一源；`draft` 为创建默认态、**不可由本端点设置**）；响应 = SPU 详情结构（含 `status`），成功 200 |
| POST | `/api/v1/admin/media/presign` | 产品 / 宣传图预签名 PUT | A / SA | 5min，限定 Content-Type（PR5 / GC29）；**请求体 `{bucket, product_id?, kind, content_type}`**（`bucket` 取 `product-media` / `promotion-media`；`product-media` 的 `kind` 必填 `gallery` / `detail`，`promotion-media` 仅 `gallery`；`product_id` 在两类产品图均必填；`content_type` 取 PR6 图片 MIME 白名单并用于签名）；**响应 `{object_key, upload_url, expires_at}`**（`object_key` 由服务端生成，GC39）。**每次签发生成新 `object_key`，并写入 `media` 登记行（`bucket` / `product_id` / `kind`、`usable=0`、`judged_at=NULL`），供回流逐字段比对**（`object_key` PK 兜底重复提交）。**幂等口径（天然非幂等，显式声明）：无请求级幂等键，重复签发即生成新对象键与新登记行**；未回流的直传对象按 GC29 / GC39 的生命周期口径清理 |
| POST | `/api/v1/admin/media` | **媒体回流提交**：直传成功后提交 `object_key` → 服务端 `HeadObject` 复核存在性 / 大小 / MIME（GC39）→ 通过则写 `media` 表（关联 `product_id` 或宣传位）+ **同步生成 card / detail 展示图**（PR7；`promotion-media` 仅 card）+ 置可用；不合规 `DeleteObject` + **写 `usable=0` 的失败判定行（不得进入展示，供 GC29a 重复回流幂等）** + `upload_rejected_total`（GC39） | A / SA | PR5 / PR7 / GC29 / GC39 / AD49；`GET /api/v1/promotions`（PR22）与产品图展示的数据源即本端点写入的 `media` 表；**请求体 `{object_key, bucket, product_id?, kind}`**（`bucket` 取 `product-media` / `promotion-media`；`product-media` 的 `kind` 必填；`promotion-media` 仅 `gallery`；产品图必填 `product_id`、宣传位图可空；**`bucket` / `product_id` / `kind` 必须与预签名登记行完全一致，不一致返回 `ErrInvalidParam`（40001 / 400），不得写 `judged_at` 或触发首次判定 `DECR`**；字段与 `POST /admin/media/presign` 入参同源，GC39）；**响应按 kind 二选一：`gallery` → `{object_key, thumbnail_object_key, thumbnail_url, usable}`；`detail` → `{object_key, detail_object_key, detail_url, usable}`**（URL 为 product-svc 拼接的完整公开地址；detail 仅在 2:5 且宽度 ≥1200 的源图复核通过后写入该 SPU 的当前展示行；**回流事务须先 `SELECT ... FOR UPDATE` 锁定所属 SPU 的 `products` 行再查写 `media`，保证并发下每 SPU 至多一条 `usable=1` detail（待判定/失败历史行除外）**；覆盖时删除该 SPU 的旧 `usable=1` detail 行、把本次预签名登记行置 `usable=1` 与 `judged_at`（`object_key` 为 PK、每次签发即新键新行，**不得就地更新旧行主键**，PR1 / PR7），并删除旧对象（**旧源对象与旧派生对象**，PR7）；`usable=1`）；成功码 200；幂等按 `media.object_key` PK 判重复提交（§九 通用约定 ⑧①，重复提交不新增行）；不合规返 `ErrInvalidParam`（40001 / 400）并按 GC39 递增 `upload_rejected_total` |
| GET | `/api/v1/coupons/available` | 当前客户可用优惠券 | C | 询价车选券数据源（CL24）；**「可用」过滤谓词（本行为唯一登记处）：`coupon_instances.customer_id =` 当前 JWT `user_id` AND `status='unused'` AND `NOW()` 落实例快照 `valid_from`～`expires_at` 区间内（实时有效期，不能只按 status——PR10 过期翻转为每日 00:30 批处理，存在「已过 `expires_at` 而 `status` 仍 `unused`」窗口；`expires_at` 与**发放时**模板 `valid_to` 恒等，不随后续模板编辑变化，见 PR1 / PR12）；软删（`enabled=0`）模板的未用实例仍列入（PR12：已发放实例可核验核销）；不按品类/区域适配过滤（适配判定由 PR16 `ValidateCoupon` 下单时承担）；不分页、按 `valid_to` 升序全量返回（B2B 客户持券量级小、即将过期排前供选券）**；**响应 `{coupon_id, template_id, name, discount_rate, category_scope, pattern, min_order_qty, region_scope, valid_from, valid_to}`**（**全部读 `coupon_instances` 发放时快照：`name=coupon_name`、`valid_to=expires_at`，不回读模板当前值**；`discount_rate` 为减免比例，`0.05` = 95 折）；折扣后金额由客户端按 FW23 估算、以服务端复核为准 |
| GET | `/api/v1/promotions` | 首页宣传图列表（`promotion-media` 公开读） | 公 | 仅返回 `usable=1` 的最近完成上传回流 **`items[]{object_key, public_url}`**（默认 ≤5，按首次回流判定时刻 `judged_at` 倒序，失败判定行不得返回；`public_url` 由 product-svc 拼接且**指向 `thumbnail_object_key` 的 card 派生图而非源对象**，SSR / 客户端直接渲染），PR22 / CL7a |
| GET | `/api/v1/admin/coupon-templates` | 券模板列表 | A / SA | PR12；**分页遵守 GC23；响应项 = PR12 全部字段 + `id` / `created_at`（含 `enabled=0` 软删行——软删恢复入口需要，PR12）** |
| POST | `/api/v1/admin/coupon-templates` | 创建券模板 | A / SA | PR12 **`name` 唯一，重名 409**（PR12）；**请求体 = PR12 全部字段（`id` 由服务端生成）；成功 200、响应 = 创建后完整模板** |
| PUT | `/api/v1/admin/coupon-templates/{id}` | 编辑券模板 | A / SA | PR12；**请求体 = PR12 全部字段（含 `enabled`——软删恢复即 `enabled=1` 的编辑，PR12）；成功 200、响应 = 更新后完整模板** |
| DELETE | `/api/v1/admin/coupon-templates/{id}` | 删除券模板（**软删**：置 `enabled=0`，已发放实例仍可核验核销） | A / SA | PR12；**成功 204、无响应体（§九 通用约定 ⑦）** |
| POST | `/api/v1/admin/coupons/issue` | 管理发券（可批量 / 定向） | A / SA | PR14 ③；**请求体 `{template_id, customer_ids[]}`**——`customer_ids` 为定向清单；缺省或空数组时按模板 `target_scope` 解析（`all_customer` 全量取 `ListUserIDsByRole`、`region` 按 `region_scope` 逐区域取），模板 `target_scope=customers` 时 `customer_ids[]` 必填非空；**`customer_ids[]` 校验口径（本行为唯一登记处，PR14 ③）：** 发放前经 user-svc **两次目录调用**校验——`ListUsersByIDs` 承担**存在性**、`ListUserIDsByRole("customer")` 的全量 active 客户清单承担**角色与 active**（两者求交集）；不存在的 user_id 与非 `customer` 角色 / 非 active 的项**跳过并 WARN**（#26 对无效 user_id 不产生有效投递），有效项照发（**请求内重复的 user_id 只发一张**）；**全部无效 → `ErrInvalidParam`（40001 / 400）不发放、不发事件**；**角色维度不得依赖 `ListUsersByIDs`**——其 `UserContact` 为排他最小集（U10 ②：`user_id` / `email` / `name` / `language`，**无 `role`**，且含批量 PII 不宜为此扩字段）；两次目录调用任一失败 → 503 且不落任何实例（PR14 ③ 目录失败语义）；**幂等口径：无请求级幂等键——重复提交（双击 / 超时重试）按新发放处理，同客户同模板允许多实例并存、按实例各自核销（PR20 无券叠加约束针对单笔订单选券，不限制持有数），#26 按实际发放逐户发布（各携独立 `event_id`，N32 幂等键按新事件计）**；**成功 200、响应 `{issued_count, coupon_ids[]}`（`coupon_ids` = 本次新建的 `coupon_instances.id` 列表，供 AD57 回填）** |
| POST | `/api/v1/sales/coupons/issue` | 销售定向发券（本人绑定客户） | S | 无需审批，PR15；请求体 `{template_id, customer_id}`（单发），服务端经 user-svc `GetUser` 校验绑定关系（非本人客户 403；配额超限 `ErrFailedPrecondition`（40900 / 409，`message="quota exceeded"`））；**幂等口径同上一条（无请求级幂等键，重复提交按新发放处理、多实例并存各自核销）**；**成功 200、响应 `{coupon_id}`（本次新建的 `coupon_instances.id`，供询盘会话内回填可用券）** |
| GET | `/api/v1/sales/coupon-templates` | 销售发券模板列表（只读，AD13 数据源） | S | PR12 / PR15；仅读，无 CRUD 权限；**仅返回 `enabled=1`（软删模板从发放入口移除，PR12）；分页遵守 GC23；响应项字段 = 管理端列表同构** |
| GET | `/api/v1/admin/coupons/stats` | 券发放统计（按模板 / 发放时间分组返回已发放 / 已使用 / 已过期数量） | A / SA | 数据源 `coupon_instances`，PR14 / AD59；**查询参数：`template_id`（可选，缺省全部模板）/ `issued_from` / `issued_to`（均可选、ISO 8601 UTC，分别按 `issued_at` 含边界过滤）+ `page` / `page_size`（GC23）；响应 `{items:[{template_id, issued_count, used_count, expired_count}], total, page, page_size}`——按 `template_id` 分组，`issued_count` 为匹配实例总数，`used_count` / `expired_count` 分别按当前 `status='used'` / `'expired'` 计数，回滚已删除的 `coupon_usages` 不影响实例发放数；成功 200** |
| GET | `/api/v1/admin/coupons/usages` | 核销记录（`order_id` / `customer_id` / 核销时间） | A / SA | 数据源 `coupon_usages`，分页遵守 GC23，PR18 / AD59 |
| GET | `/api/v1/admin/ops/{service}/dead-letters` | 本服务死信列表（**消费侧 `consumer_dead_letter`**——行为发券消费 `order.completed` 的失败记录，GC16 / OB7；product-svc 无 Outbox 发布侧死信） | SA | OR20 ④ / PR14 ②（**响应字段见 OR20 ④**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/{service}/dead-letters/{id}/replay` | 死信人工重放（复用原事件 `event_id` 保证幂等） | SA | OR20 ④（**响应字段见 OR20 ④**） |

### 9.3 order-svc（:8083）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| POST | `/api/v1/orders` | **确认订单**：幂等创建 `PENDING`（可选 `quality_standard`，缺省 1 = SGS） | C | `Idempotency-Key` 必填；质量等级越界 400（CR1–CR4 / OR16 / O1）；**成功 200 的响应 `{order, payment_no, pay_token, expire_at}` 见 OR16 响应字段清单，且仅当 `prepared_at IS NOT NULL` 时返回；④⑤⑥ 编排失败一律非 200，客户端保留同键续跑** |
| GET | `/api/v1/orders` | 订单列表（按角色与归属过滤 + `status` / `created_from` / `created_to` / `customer_id` 筛选） | 登录 | 查询参数、归属过滤与**响应项字段清单**均见 OR11 |
| GET | `/api/v1/orders/{id}` | 订单详情 + 状态时间线 + 支付状态 | C / S / I / SUP / A / SA | OR11 |
| POST | `/api/v1/orders/{id}/cancel` | 取消订单（按状态区间规则） | C / A / SA | §四 取消规则 / OR7–OR9；**客户限本人订单（归属校验口径同 OR11）** |
| GET | `/api/v1/orders/{id}/contract` | 合同 HTML + `signing_payload` + `document_hash` + **`status`（`generated` / `signed` / `voided`，内部经 `GetContractStatus` 取，CT10）+ `signed_at`（NULL = 未签）** | C | CR5 / CT2；**限本人订单**（归属校验口径同 OR11）；`status` / `signed_at` 为 CL40「签章状态展示 + 签名时间戳」的唯一数据源。**取数机制（登记）：** ① 先调 `GetContractStatus`（CT10）——**无合同记录 → `NotFound` → 本端点 404**（`ErrNotFound`，E2）；`status` / `signed_at` / `document_hash`（hex，即 `signing_payload` 原值，CL37）均取自该 RPC；② `status='voided'` 时**不再调 `ContractRender`**（CT2 对 voided 返回 `FailedPrecondition`），直接 200 + `status='voided'` + `signed_at` / `voided_at`、HTML 为空串、`document_hash` 照常下发；③ 其余状态（`generated` / `signed`）经**幂等 `ContractRender` 回放**取 HTML（CT2 幂等命中既有行直接返回既有 `content`、不重渲染——行已存在，回放为只读语义） |
| POST | `/api/v1/orders/{id}/contract/signatures` | 提交签章 | C | **限本人订单**（归属校验口径同 OR11）。**请求体字段与 CT3 入参一一对应；REST JSON 的 `document_hash` 为 64 字符小写 hex（order-svc 解码为 32 字节后填 gRPC `bytes`），`signature` 为 RFC 4648 标准 base64（带 padding，解码后 ≤4096 字节）；格式非法 → `ErrInvalidParam`（40001 / 400），不得把 hex 文本直接当 `bytes` 透传。`client_ip` 由 order-svc 在 REST 层取 gateway 覆盖后的 `X-Forwarded-For` 首段透传（GW2 / CT3），不得落 gateway / 本服务 Pod IP（CT4），缺失或非法 → `InvalidArgument`**。以 `order_id` 幂等，CT3 / CT8；**幂等重放优先于前置校验，但须区分本地判据**：① `orders.contract_signed_at` 已非空 → 不重写、不重复发布 #6；**随后不以本地台账状态为前置，统一执行 CR5 已付款补推进（逐行 `QueryPayment` 确认后裁决：有待推进事实则推进，无待推进事实则直接返回既有签章结果），同时覆盖补推进前崩溃窗口与支付事件丢失窗口**；② 合同已 `signed` 且 CA 命中既有 `signatures` 行、但本地仍为 NULL → 以 `SubmitSignatureResponse.timestamp`（既有 `signatures.signed_at`）补齐 `contract_signed_at`，与 #6 Outbox 同一 DB 事务提交，并执行 CR5 的已付款补推进；本地列与 #6 原子提交保证该恢复不重复通知。两种成功分支均返回 200 `{verified:true, signature_id, signed_at}`（CR5 / CT8）；**首次签章前置状态 `PENDING` 且合同 `status='generated'`**——已 `voided` / 无合同记录 / 订单非 `PENDING`（含已 `CANCELLED`，且不属上述幂等重放）→ `FailedPrecondition`（409）且**不得写入 `contract_signed_at`**（CR5 所述签章前置校验在本端点落地）；**`SubmitSignature` 返回 `OK` + `verified=false`**（前三步通过而验签不通过 / 证书超期，CT3）→ **200 + `{verified: false, reason_code}`（`reason_code` 的数据源 = ca-svc `SubmitSignatureResponse.reason` 自由文本原值（CT3 登记；该字段不存在时本行 `reason_code` 无法产出），经 U21 ② 的 substring 映射表转换，order-svc 不得按文案做分支；取值同 §9.1 `POST /api/v1/admin/certificates/verify` 行枚举、映射见 U21 ②），不写 `contract_signed_at`、不发 #6**（PR17「业务失败以状态字段 + `OK` 表达」同口径；调用方须同时判 status code 与 `verified`，CT3） |
| POST | `/api/v1/orders/{id}/payments` | 重开支付单（请求体 `payment_type` = `DEPOSIT`\|`BALANCE`，缺省 `DEPOSIT`）：按 `order_payments` 台账取该类型最大 `seq+1` 生成新 `biz_no` 后调 `CreatePayment`，PAY17 / O1 | C | CR6 / FF9；首张定金单由 CR4 创建、首张尾款单由 FF9 创建，二者之外的重开走本端点（原单须为 `CLOSED` / `FAILED`）；**订单状态前置：`DEPOSIT` 重开要求订单 `PENDING`、`BALANCE` 重开要求订单 `SHIPPED`**；累计 5 张上限由 payment-svc 裁决；**响应回带 `{payment_no, pay_token, expire_at, biz_no, seq}`**；**幂等口径（本端点不读 `Idempotency-Key` 头——该头是 `POST /api/v1/orders` 的下单幂等键，权威判据为 `orders.idempotency_key`，OR16）：以 `order_payments` 台账为判据**——先查该订单 `(order_id, payment_type)` 最大 `seq` 行，**`payment_no IS NULL` 是未确认受理的优先分支：直接以既有 `biz_no` 重驱 `CreatePayment`，不得先 `QueryPayment` 后误入状态分支，也不得 `seq+1`**；否则本地 `status` 为 `INIT` / `SUCCESS` / `FAILED` → **一律先经 `QueryPayment` 刷新权威状态再决策，本地值仅为最近已知，FAILED 也可能已有 CONFIRM 在飞**：返回未过期 `INIT` / `SUCCESS` → 返回原单、不新建（PAY17 `reopen_rejected` 同口径，并按 O1 台账调和规则处理）；返回 `IN_PROGRESS` → `ErrFailedPrecondition`（409），不得落新台账；返回 `CLOSED` / `FAILED` → `seq+1` 落新台账行再调 `CreatePayment`；**`CreatePayment` 返回后必须按 `CreatePaymentResponse.status` 回写台账，既有终态不得被默认 `INIT` 覆盖**；**`CreatePayment` 返回 `FailedPrecondition`（含累计上限 5 张）或 `InvalidArgument` 等确定性拒绝时，删除本次预插且 `payment_no IS NULL` 的台账行后再返回；仅 `Unavailable` / `DeadlineExceeded` / `Aborted` 保留空号行续跑**；**并发双写以台账 PK `(order_id, payment_type, seq)` 唯一约束兜底**（PK 冲突即视为已写，继续调 `CreatePayment`，由 payment-svc 按 `biz_no` 幂等返回原单，O1）；**客户限本人订单（归属校验口径同 OR11）** |
| GET | `/api/v1/orders/{id}/payments/latest` | `QueryPayment` 查单 + 兜底推进 | C / S / I / SUP / A / SA | **可选查询参数 `payment_type`（`DEPOSIT` / `BALANCE`，缺省 `DEPOSIT`）**；`payment_no` 取自 `order_payments` 台账中该类型最大 `seq` 行（**该类型无台账行——如 `PENDING` 且 `prepared_at IS NULL`、编排 ⑤ 未执行——→ `ErrNotFound`（40400 / 404，E2），不返回空响应**；**最大 `seq` 行 `payment_no IS NULL` 时先按既有 `biz_no` 调 `QueryPayment` 并回填 `payment_no` / `status`，不得跳过或返回空号**）；**响应回带该 `payment_no`**（故无须先知支付单号即可表示收银台入口）；**本端点成功响应为 `{payment_no, payment_type, order_id, status, amount, currency_code, expire_at}`，明确不含 `pay_token`；支付凭据只允许经客户专属 `GET /api/v1/payments/{payment_no}` 下发，供应商另按 OR11 剔除金额**；PAY11 / OR4 / O1；**响应头 `Cache-Control: no-store`**；兜底推进为幂等 CAS，重复调用无副作用。**与 `GET /api/v1/payments/{payment_no}`（OR19）为同一底层 `QueryPayment` 的两个 REST 出口——同一支付单的状态与金额口径必须一致，不得做出两份不一致的查单** |
| GET | `/api/v1/payments/{payment_no}` | 收银台取数：`payment_no` / `amount` / `currency_code` / `expire_at` / `status` / `payment_type` / `pay_token` / `order_id`（内部 `QueryPayment` by `payment_no`；字段集以 PAY11 / OR19 为权威） | C | OR19；**限本人订单**（归属校验口径同 OR11；**归属拒绝落地码 = 404 `ErrNotFound`，不是 E2 的 403——本行是 `pay_token` 的唯一 REST 出口，404 使跨租户探测无法区分「支付单不存在」与「越权」，与 OR16 幂等键跨租户命中按未命中 → 404 同款防泄露例外；2026-11-22 登记，本行为该例外的唯一登记处，收银台 confirm / cancel 两行引用本句**）；**响应头 `Cache-Control: no-store`**；gateway SSR 调用时按 GC50 / GC55 携带终端用户 JWT，不得使用 gateway 自身服务身份 |
| POST | `/api/v1/cashier/{payment_no}/confirm` | `ConfirmPay` 模拟付款 | C | PAY6；**限本人订单**（归属校验口径同 OR11，**归属拒绝 404——同 `GET /api/v1/payments/{payment_no}` 行登记的 `pay_token` 防泄露例外**）；**调用 payment-svc 前按支付单 `payment_type` 复核订单状态且 `cancel_requested_at IS NULL`：DEPOSIT 仅 `PENDING`、BALANCE 仅 `SHIPPED`，其他状态（含 `CANCELLED` / `COMPLETED`）或已有取消声明一律 `ErrFailedPrecondition`（409），不得发起扣款**；**收银台页面本身由 gateway SSR 渲染，见 §9.6，**不落在 order-svc；**请求体 `{pay_token}`（必填，`payment_no` 取自路径）**——透传 PAY6 的 HMAC 校验，`pay_token` 由 `GET /api/v1/payments/{payment_no}` 下发、前端原样回传不得构造（OR19 / CL32c）；**响应 `{payment_no, status}`**（`status` ∈ `SUCCESS` / `FAILED`；PAY6 模拟 90% 成功 / 10% 失败，`FAILED` 为非终态、可对同一 `payment_no` 重试本端点，PAY16）；成功码 200；**本端点无请求级幂等键**——并发互斥与幂等由 payment-svc 的 `pay:idem:{biz_no}:CONFIRM` 占位承担（PAY5 ① / PAY12 在飞判定） |
| POST | `/api/v1/cashier/{payment_no}/cancel` | 收银台「取消」：内部 `ClosePayment` 关闭支付单，**订单状态不变**（关单只改支付单：定金单保持 `PENDING`、尾款单保持 `SHIPPED`，可重开） | C | PAY12 / CR6；**限本人订单**（归属校验口径同 OR11，**归属拒绝 404——同 `GET /api/v1/payments/{payment_no}` 行登记的 `pay_token` 防泄露例外**）；**不等同于取消订单**——不退款、不作废合同、不回滚券；**响应 `{payment_no, status}`**（`status` 为关单后支付单状态，与 confirm 行同构；成功码 200） |
| POST | `/api/v1/orders/{id}/acceptance` | 客户确认验收 → 创建尾款支付单 | C | **限本人订单**（归属校验口径同 OR11）；**前置状态 `SHIPPED`**；FF9；**响应回带新建 BALANCE 支付单的 `payment_no`**（客户端据此跳转 `GET /api/v1/cashier/{payment_no}`，CL48）；**重复提交幂等：既有 BALANCE 台账 `payment_no IS NULL` 时优先以原 `biz_no` 重驱 `CreatePayment` 并回写响应状态，不得返回空单号或递增 seq；已有 `payment_no` 且本地状态为 `INIT` / `SUCCESS` / `FAILED` 时一律先 `QueryPayment`：权威未过期 `INIT` / `SUCCESS` 复用既有 `seq` / `biz_no` 返回原单、不重算 `seq+1`（PAY17 准入同口径）；`IN_PROGRESS` 返回 409；仅权威状态为 `CLOSED` / `FAILED` 才 `seq+1` 重开。返回凭据前的状态复核与人工完结竞态处理同 FF9** |
| PUT | `/api/v1/orders/{id}/assignment` | 指派驻场监造 | A / SA | 仅 SUPPLIER_SELECTED 及之后，OR15；**幂等与改派口径见 OR15**（同值重复提交幂等成功、不写审计；改派为显式覆盖并写审计） |
| POST | `/api/v1/orders/{id}/production` | 确认生产开始（SUPPLIER_SELECTED → IN_PRODUCTION） | I | 前置 `orders.inspector_id` 已指派（OR15），未指派返回 FailedPrecondition(409)；操作者须为 `inspector_id` 本人；FF1 |
| POST | `/api/v1/orders/{id}/progress` | 生产进度更新 | I | FF2；**请求体 `{stage_name, percent, remark?}`：`stage_name` 必填 ≤64 字符、`percent` 必填 0–100、`remark` 可选 ≤512 字符，映射 `fulfillment_progress` 同名列**；**前置状态 `IN_PRODUCTION`，否则 `FailedPrecondition`（409）**；**操作者须为该订单的 `inspector_id` 本人**（对称 FF1，GC8）；**幂等：追加式、天然非幂等（每次提交追加一条进度 + 发布一条 #12），口径见 FF2** |
| POST | `/api/v1/orders/{id}/qc` | 质检结果录入（通过 / 不通过） | I | 可多次，FF5 / FF6；**前置状态 `IN_PRODUCTION`，否则 `FailedPrecondition`（409）**；**已登记例外（2026-11-21 裁决）：`passed` 推进 `QC_PASSED` 后，以同 `result` + 归一化 `rework_reason` + 归一化 `report_object_keys` 集合重放同一次结论时，放行至事务内指纹判重并幂等返回既有记录（不新增行、不发 #13、不重复推进）；`QC_PASSED` 下键集合不同的新录入、以及 `result` 或 `rework_reason` 不同的同键提交仍按 409，与 FF5 同口径**；**操作者须为该订单的 `inspector_id` 本人**（对称 FF1，GC8）。请求体：`result`（passed/failed）/ `rework_reason`（failed 必填）/ `report_object_keys[]`（**必填非空数组**，每次质检至少一份；对象键经 `media/presign` `purpose=qc_report` 预签名并直传后回传）——落 `qc_reports.report_object_keys`，并对这些 key 做 `HeadObject` 复核后置 `order_media.usable=1`（FF4）；**幂等：追加式 + 同内容去重（本行与 FF5 共同为本条权威口径，措辞对齐 FF2 的显式声明）：在事务内先 `SELECT ... FOR UPDATE` 锁定订单行再重读最近一次录入，以 `result` + 归一化 `rework_reason` + 归一化 `report_object_keys` 集合为去重指纹：三者全同 → 幂等返回既有记录、不新增行、不发 #13、不重复推进；键集合相同但 `result` 或 `rework_reason` 不同 → `ErrFailedPrecondition`（409）；键集合不同 → 追加一行并各发一条 #13（`event_id` 独立，N32 按新事件计）。比较、追加、状态推进与 Outbox 须同事务，锁等待后按最新记录重新判重；**无请求级去重键**（FF6）** |
| POST | `/api/v1/orders/{id}/shipment` | 出运登记（船名 / 航次 / 柜号 / ETD） | S / A / SA | **请求体 `{vessel_name, voyage_no, container_no, etd, remark?}`**（前四项必填、`remark` 可空，列名同 `shipping` 表，O1；`etd` 为 ISO 8601 UTC，与 FE11 / 表内「存储 UTC」口径一致）；**响应 `{order_id, status, vessel_name, voyage_no, container_no, etd, bl_object_key}`**（本端点只登记订舱，`bl_object_key` 恒为 NULL——提单由 `…/shipment/bl` 落库，FF8；`status` 仍为 `QC_PASSED`）；**前置状态 `QC_PASSED`**；写 shipping 表，FF7；**操作者须为该订单的 `sales_id` 本人**（`admin` / `senior_admin` 豁免，GC8） **重放语义：** `QC_PASSED` 且 `shipping` 已存在时，四项订舱字段与 `remark` 全部同值 → 200 返回既有记录、不重复写；任一值不同 → `ErrFailedPrecondition`（409），不得覆盖；状态已为 `SHIPPED` 的重放 → 返回 `FailedPrecondition`（409，`message` = “order already shipped”，E10 ④），**不得重复写 `shipping` 表、不得重复发布 #16 / #17**；客户端仅在该稳定文案下刷新订单详情并提示「订单已出运」，不得宣称本次写入成功或把其他 409 当成功（FF7 / AD20） |
| POST | `/api/v1/orders/{id}/shipment/bl` | 提单 `object_key` 落库 → 推进 `SHIPPED` | S / A / SA | HeadObject 复核后落库并写 `order_media` 登记（`purpose=bl`），FF8；**请求体 `{object_key}`**（由 `POST /api/v1/orders/{id}/media/presign` 以 `purpose=bl` 预签名直传后回传，O1 / FF8）；**响应 `{order_id, status, bl_object_key}`**（`status` = `SHIPPED`，`shipped_at` 同事务写入，O1）；成功码 200；**操作者须为该订单的 `sales_id` 本人**（`admin` / `senior_admin` 豁免，GC8）；**重放语义：** 订单已 `SHIPPED` → `FailedPrecondition`（409），**不覆盖 `shipping.bl_object_key`、不重复落库、不重复发布 #16 / #17**（口径同 `POST /api/v1/orders/{id}/shipment`；重复事件的新 `event_id` 会突破 N32 `{event_id, target_user_id}` 幂等，产生重复 inbox 与重复带附件邮件，FF8） |
| POST | `/api/v1/orders/{id}/media/presign` | 订单单据预签名 PUT（**按用途分角色**：质检报告 `I`、提单 `S` / `A`；`A` / `SA` 两用均可，见备注） | I / S / A / SA | `order-media` 私有桶，GC29；**客户不可申请**（避免对私有桶任意上传，GC8）。**请求体：** `{purpose, content_type}`（`purpose` 取 `qc_report` / `bl`，须与角色交叉校验——`I` 仅可 `qc_report`、`S` 仅可 `bl`；**`A` / `SA` 两用均可（2026-11-22 裁决登记：交叉校验约束的是操作者与本订单的绑定关系〔`inspector_id` / `sales_id` 本人〕，不剥夺 `admin` / `senior_admin` 的全量管理豁免——与本行下方「`admin` / `senior_admin` 豁免」、GC54 `senior_admin ⊇ admin` 及下载行允许 A / SA 下载 `purpose=qc_report` 同源，否则会形成「管理端可下载质检报告却不可补传」的不对称）**；`qc_report` 的 `content_type` 允许 `image/jpeg` / `image/png` / `image/webp` / `application/pdf`，`bl` 仅允许 `application/pdf`；服务端据此限定签名 Content-Type 并映射对象扩展名，缺失或不匹配 → `ErrInvalidParam`）；**操作者归属校验：** 须为该订单的 `inspector_id`（`qc_report`）或 `sales_id`（`bl`）本人，`admin` / `senior_admin` 豁免。**状态前置（登记）：** `qc_report` 须订单 `IN_PRODUCTION`、`bl` 须订单 `QC_PASSED`，不满足 → `ErrFailedPrecondition`（40900 / 409）；与 FF4（质检在 IN_PRODUCTION 录入）/ FF8（提单紧接 QC_PASSED 订舱）流程一致。**响应：** `{object_key, upload_url, expires_at}`（`object_key` 由服务端生成，GC39）。**签发时同一事务向 `order_media`（O1）写登记行 `(order_id, object_key, purpose, uploaded_by)`**；回流 `HeadObject` 复核通过后置 `usable=1`。**幂等口径（天然非幂等，显式声明）：每次签发生成新 `object_key` 并写一条 `order_media` 登记行，无请求级幂等键**——客户端重试即产生新 key（GC29a 限流兜底，不构成幂等）；**`usable=0` 且 `judged_at IS NULL`、签发超过 24h 未回流的登记行由 order-svc 定时批量幂等清理，与卡单扫描 / 补偿重试共用 `lock:cron-leader-order` leader 选举循环（EV8 / EV9 / OR13），抢锁失败按 GC28 ⑤ 本轮跳过；清理阈值 24h 以本行为登记处**——GC29a 的 30min 是 Redis 在飞键 `upload:presign_pend` 的 TTL，非 DB 登记行清理阈值；已判定行（`judged_at` 非空，含失败判定 `usable=0`）保留不清理，供 GC29a 重复回流幂等与审计追溯。**对象清理与认领（必须实现）：** 每轮先以 CAS 认领候选（`UPDATE ... SET cleanup_claimed_at=NOW(3) WHERE usable=0 AND judged_at IS NULL AND created_at < NOW(3)-INTERVAL 24 HOUR AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at <= NOW(3)-INTERVAL 5 MINUTE)`，affected=1 才处理）：先 `DeleteObject`（对象不存在按成功，幂等），成功后删除该登记行；删除对象失败则清空本次 `cleanup_claimed_at` 待下轮重试。认领后该行禁止回流（质检 / 提单提交 CAS 须带 `cleanup_claimed_at IS NULL`；登记行缺失或不属于本订单 → 404，登记行存在但已认领 → 409 `ErrFailedPrecondition` + 固定文案 `media upload expired`，用途 / 角色不符仍按下载行规则 403）；进程崩溃留下的认领由 5min 超时重新认领） |
| GET | `/api/v1/orders/{id}/media/download` | 预签名 GET 下载（按需重签，1h） | C / S / I / SUP / A / SA | **查询参数 `object_key`（必填，指定下载哪个对象；不传时不猜默认值）**；服务端以 `order_media`（O1）登记行判定 `purpose` 与归属，**登记行缺失、不属于本订单或 `usable != 1` → 404**（不得靠 object_key 路径字符串猜测用途；预签名后尚未通过 `HeadObject` 复核或复核失败的对象一律不得签发下载 URL）。**按用途二次校验：`purpose=qc_report` 仅 `inspector` / 绑定销售 / `admin` / `senior_admin` / 客户本人可下，`purpose=bl` 为该订单的客户 / 绑定销售 / 驻场监造 / `admin` / `senior_admin` / 选定供应商（`supplier` 限 `orders.supplier_id` 为自身，口径同 OR11；**用途不符一律 403（`ErrForbidden`）——404 仅用于登记行缺失、非本订单或未通过复核**）**；GC29；**成功固定 200 JSON `{download_url, expires_at}`：`download_url` 为 `S3_PUBLIC_ENDPOINT` 签发的 1h 预签名 GET，`expires_at` 为 ISO 8601 UTC；不采用 302、不直接代理文件流**；**供应商视角按 OR11 裁剪金额字段** |
| GET | `/api/v1/admin/ops/saga-compensations` | Saga 补偿失败列表（订单号 / 动作 / 失败原因 / 重试次数） | SA | OR20 / AD75（**响应字段见 OR20 ①**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/saga-compensations/{id}/replay` | 补偿人工重放 | SA | OR20 / AD75（**响应字段见 OR20 ①**） |
| GET | `/api/v1/admin/ops/payment-reopen-exhausted` | 支付重开超限（累计 5 张）订单列表 | SA | OR20 / PAY17 / AD76（**响应字段见 OR20 ②**）；**分页遵守 GC23** |
| GET | `/api/v1/admin/ops/stuck-orders` | 卡单滞留订单列表（含 `SHIPPED` 30d） | SA | OR20 / EV8（**响应字段见 OR20 ③**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/stuck-orders/{id}/finish` | 人工标记完结（**仅 `SHIPPED` 滞留订单**） | SA | OR20 / EV8 ④（**响应字段见 OR20 ③**）；**幂等与校验顺序（本端点为双发事件防护口径的权威源，与 `shipment/bl` 重放口径同款，FF8）：**先按 OR20③ 完成全部 BALANCE 台账查单、关单与在飞拒判，再 CAS 推进 `SHIPPED → COMPLETED`（`WHERE id = ? AND status = 'SHIPPED' AND shipped_at < NOW(3) - INTERVAL 30 DAY AND version = ?`，同事务写 `completed_at=NOW(3)`、`version=version+1`）**，affected = 1 才在同事务写入 outbox `order.completed`；**提交后按 OR20③ 再查全部 BALANCE 台账，对 CAS 后新出现的 `SUCCESS` 全额退款；`IN_PROGRESS` / 查询失败也必须写 `refund_after_completed` 持久调和任务，不得只在内存等待或直接返回成功掩盖**；重复调用 affected = 0 → `FailedPrecondition`（40900 / 409，E7）且不写事件、不重复发券、不重复 #19**——**顺序不可颠倒**：先写事件后校验会使重复调用绕过 OR1 终态、产出第二条 `order.completed`，新 `event_id` 突破 N32 `{event_id, target_user_id}` 幂等并触发 PR14 ② 二次发券 |
| GET | `/api/v1/admin/ops/{service}/dead-letters` | 本服务死信列表（发布侧 `outbox_dead_letter` + 消费侧 `consumer_dead_letter` 两类，事件类型 / payload / 失败原因） | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/{service}/dead-letters/{id}/replay` | 死信人工重放（**复用原事件 `event_id` 保证幂等**） | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；`event_id` 取值口径见 OR20 ④ |

> **§9.3 补充：** 供应商（`role=supplier`）查询订单与支付时，响应按 **OR11 字段裁剪**剔除金额与客户身份字段（`customer_id` / `customer_name` / `sales_id`）；`/api/v1/admin/ops/{service}/dead-letters` 在 **order-svc / sourcing-svc** 两个 Outbox 服务上各有一份（路径与角色一致，**覆盖发布侧 `outbox_dead_letter` 与消费侧 `consumer_dead_letter` 两类——user-svc 例外：纯发布方、无 Kafka 消费（GC16），仅覆盖发布侧**）；**user-svc 亦有一份但仅覆盖发布侧**（无 Kafka 消费，U1 迁移无 `consumer_dead_letter` 表）；**product-svc 与 notify-svc 亦各有一份**（消费侧死信，§9.2 / §9.5），管理后台按服务维度分别拉取（**`{service}` 段消歧**：路径为 `/api/v1/admin/ops/{service}/dead-letters`，见 §九 通用约定 ⑥）。**角色列口径：** `GET /api/v1/orders/{id}`、`GET /api/v1/orders/{id}/payments/latest`、`GET /api/v1/orders/{id}/media/download` 三行的角色列只写枚举集合，其「限该订单参与者」的归属限定一律以 OR11 为准。

### 9.4 sourcing-svc（:8084）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| GET | `/api/v1/sourcing` | 寻源单列表（管理全量；**供应商仅见邀约含自身或当前 `supplier_id` 为自身的寻源单**，S1 / S11） | A / SA / S / SUP | S11；**销售为只读**（本服务对销售无写端点）；SUP 过滤依据为邀约快照或当前中标归属，非查询时重算匹配；**SUP 视角每行附 `bid_submitted`（自身是否已报价，SP4 待报价数）**。**查询参数：`status`（可重复，多值 OR：`OPEN` / `UNDER_REVIEW` / `SUPPLIER_SELECTED` / `CANCELLED`）、`bid_submitted`（bool，仅 SUP 视角生效）、`win`（bool，仅 SUP：缺省不过滤；`true` = 当前 `supplier_id` 为自身且 `status='SUPPLIER_SELECTED'`，`false` = 不属当前本人中标）、`page` / `page_size`（GC23）；统一按 `created_at DESC, id ASC` 稳定排序。SP4 待报价数 = `status=OPEN&bid_submitted=false` 的 `total`、SP5 中标数 = `GET /api/v1/sourcing?status=SUPPLIER_SELECTED&win=true` 的 `total`（以 `sourcing_requests` 为准，**含无报价 manual 中标**；不得省略 `win=true`，否则会把他人中标的受邀竞价计入）、SP8 待报价列表 = `status=OPEN&bid_submitted=false`——`total` 为筛选后计数（GC23），不传筛选则回全量**；响应项字段集（本行为唯一源）：**A / SA / S 视角** = S1 `sourcing_requests` 完整列清单，不含 `items` 明细与 `top3`；**SUP 视角为显式白名单：`id` / `status` / `deadline` / `categories` / `quality_standard` / `bid_submitted` / `selected_at` / `supplier_id`**（中标判定 = `supplier_id` 与认证用户一致；`bid_submitted` = 自身是否已报价），不返回其他供应商报价与 `top3`（竞对信息）、不返回 `sales_id` / `quote_deadline_notified_at` / `order_id` 等内部列；「竞价单号」即 `id`（UUID 整串，AD42） |
| GET | `/api/v1/sourcing/{id}` | 寻源单详情（报价列表 + Top 3） | A / SA / S / SUP | S8 / S15；**销售为只读、SUP 为供应商视角**（响应按角色裁剪，见下）；**SUP 须在该寻源单 `sourcing_invitations` 内，或当前 `sourcing_requests.supplier_id` 为自身（manual 非受邀中标者放行；其余 403，S1 / S11）；响应按角色裁剪：剔除报价列表与 Top 3（竞对信息），仅返回 `status` / `items` 明细 / `categories` / `quality_standard` / `deadline` + **`bid`（自身报价对象，无报价时 `bid=null`；对象字段 = S6 的 `sourcing_id/quote_amount/quote_lead_days/created_at/updated_at`，不平铺、不改为数组）**（`status` 供 SP11 对非 `OPEN` 单禁用报价表单）**，裁剪口径与 OR11 同款；SUP 在本端点上无写操作，报价一律经 S6 的 `/api/v1/sourcing/{id}/bids`；**A / SA / S 视角响应字段集（本行为唯一源）= 列表项字段集 + `items`（S1 明细快照）+ `bids[]`（逐供应商，列口径见 S6 `bids` 列清单；**按 `quote_amount` 数值升序、并列按 `supplier_id ASC`，由 sourcing-svc 排好后返回，供 AD35 直接渲染**）+ `top3`（S1 `[{supplier_id, quote_amount, quote_lead_days, score}]`）** |
| POST | `/api/v1/sourcing/{id}/bids` | 提交 / 修改报价（价格 + 交期） | SUP | **先校验在该寻源单 `sourcing_invitations` 内（否则 403，同详情端点，S6）**，再在事务内锁定寻源单行并复核其为 `OPEN` 且未过 `deadline`——非 `OPEN` 或过期提交均返回 `FailedPrecondition`（409），锁内完成 upsert，与 S7 截止事务串行（S6）；入参 `quote_amount` / `quote_lead_days` 均须 > 0，否则 `InvalidArgument`（400），S6 |
| GET | `/api/v1/sourcing/bids` | 我的历史报价（**服务侧权威口径见 S23**） | SUP | S23 / SP13；**仅本人**（`bids.supplier_id` = 认证用户，GC8 归属）；**查询参数 `win`（bool，可选）：缺省不过滤，`true` 仅本人当前中标记录，`false` 仅非本人当前中标记录（均按响应 `win` 判定）；SP5 中标数改由寻源列表 `status=SUPPLIER_SELECTED&win=true` 的 `total` 提供，不取本端点，以覆盖无报价 manual 中标（§9.4 列表行 / S23）**；**分页遵守 GC23**（`page` / `page_size`，响应含 `total`）；**排序 `COALESCE(updated_at, created_at)` 倒序**（并列按 `sourcing_id` 升序，稳定排序）；**响应 `{sourcing_id, status, quote_amount, quote_lead_days, created_at, updated_at, win}`**（`status` 取 `OPEN` / `UNDER_REVIEW` / `SUPPLIER_SELECTED` / `CANCELLED` 四值；`win` = 该寻源单已选定且中标方为本人，S14–S16） |
| POST | `/api/v1/sourcing/{id}/select` | 选定供应商 | SA | **基本输入校验先行：缺 `supplier_id/selection_source`、UUID 形态非法、未知 `selection_source`（非 `top3/manual`）→ `ErrInvalidParam`（40001 / 400）；通过基本校验后的状态 / Top3 / quote_count / active 名录不一致 → 409，已选定同目标幂等例外不变**。≥3 家 `selection_source=top3`；<3 家 `manual`，S11–S13；**前置状态 `UNDER_REVIEW`——已 `SUPPLIER_SELECTED` 且本次 `supplier_id` 与已写入值一致 → 幂等成功（不写库、不发事件，S14 / S12）；目标不一致或已 `CANCELLED` → `FailedPrecondition`（409），不重复写 `supplier_id`、不重复发布 `sourcing.supplier.selected`（重复事件的新 `event_id` 会突破 N32 `{event_id, target_user_id}` 幂等、产生重复 #10）。** **并发与原子性（S12 / S17 共用）：事务内 `SELECT ... FOR UPDATE` 锁定寻源单行，再执行前置状态与一致性校验；仅当前状态校验通过的事务写选定字段及 Outbox，锁后回读已 `CANCELLED` 者返回 409，已同目标选定者按幂等成功处理** |
| GET | `/api/v1/sourcing/suppliers` | manual 选定的本地 active 供应商名录 | SA | S11 / S12 / AD39；**仅查询本地 `suppliers` 副本并强制 `status='active'`，不接受 status 参数、不同步调用 user-svc；响应 `{items:[{supplier_id,supplier_name,status}],total,page,page_size}`，`supplier_name` 映射 `suppliers.name`，按 `supplier_id ASC`；分页遵守 GC23（默认 20 / 上限 100 / 超限 400），成功码 200；本名录只提供候选，select 仍在行锁内复核目标当前为 active** |
| GET | `/api/v1/sourcing/suppliers/stats` | 供应商竞标成功率统计 | A / SA | S21；**查询参数 `supplier_id?`（缺省全量）/ `time_from?` / `time_to?`**（ISO 8601 UTC，FE11；各自缺省即该侧不限，按 `bids.created_at` 含边界筛选）。**响应 `{items:[{supplier_id, supplier_name, total_bids, wins, win_rate}]}`，按 `supplier_id ASC`，指定 `supplier_id` 时仍同构；行集合 = `suppliers` 副本（可由 `supplier_id` 收窄，不在副本 → `items=[]`），`supplier_name` 映射 `suppliers.name`；副本中无有效报价的供应商保留全零行，无法关联副本的 `bids` 脏行 WARN 跳过。**统计基集 = 当前供应商在时间窗内的有效报价（S9 口径）；`total_bids` = 基集大小，`wins` = 基集中关联 `sourcing_requests.status='SUPPLIER_SELECTED'` 且 `supplier_id` 为当前供应商的记录数，**无报价 manual 选定不计入本竞标成功率**；`win_rate = wins ÷ total_bids`（`double` 0.0~1.0，分母 0 取 0、禁 NaN / ±Inf）。`time_from > time_to` 时所有匹配供应商行均返回全零 + WARN；全量返回、不分页（GC23 例外）；成功码 200 |
| GET | `/api/v1/admin/ops/{service}/dead-letters` | 本服务死信列表（发布侧 `outbox_dead_letter` + 消费侧 `consumer_dead_letter` 两类） | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；**分页遵守 GC23** |
| POST | `/api/v1/admin/ops/{service}/dead-letters/{id}/replay` | 死信人工重放（**复用原事件 `event_id` 保证幂等**） | SA | OR20 / EV7 / AD77（**响应字段见 OR20 ④**）；`event_id` 取值口径见 OR20 ④ |

### 9.5 notify-svc（:8089）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| GET | `/ws/chat?token=<JWT>` | WebSocket 握手（不经 gateway） | 登录 | N1 / N2 日志脱敏；**错误码**：token 缺失 / 验签失败或过期 / 吊销命中 401（E10 ⑦），`GetUser` 返回 `NotFound` 401；客户无绑定销售 403（E10 ⑲，N5）；`GetUser` 上游不可用 503、超 `WS_MAX_CONNECTIONS` 503、超单用户连接上限 429（N10） |
| GET | `/api/v1/notifications` | 站内消息列表（游标分页；可选 `type`（通知编号）/ `created_from` / `created_to` / `limit`（默认 20、上限 100，超限 400）筛选；**游标参数 `cursor`（不透明串，前端原样回传、不得自行拼接）；响应 `next_cursor`（缺省 = 无更多）**——AD70 下拉最近 20 条 / AD71 按类型与时间筛选）；**响应每行含 `ref_type` / `ref_id`（N32）供前端跳转业务详情（§2.2 通知事件公共 payload ③）；响应行字段（2026-11-24 登记）= `id`（ObjectId hex）/ `type` / `title` / `body` / `read` / `ref_type` / `ref_id` / `created_at`（N32 去内部列 `user_id` / `event_id` / `target_user_id` / `language` / `email_status`）；`created_from` / `created_to` 为 RFC 3339（FE11），非法或 `created_from > created_to` → 400；`type` 取通知编号 `#N`（URL 编码 `%23`），非 N12 矩阵编号 → 400（均 `ErrInvalidParam`）** | 登录 | N36 |
| GET | `/api/v1/notifications/unread-count` | 未读数（30–60s 轮询） | 登录 | N25，不得被角色限流误伤；**响应 `{unread_count}`**（整数；按当前用户 `user_id` 过滤的 `read=false` 计数，N33；成功码 200） |
| POST | `/api/v1/notifications/{id}/read` | 单条置已读 | 登录 | N36；**仅本人（按行 `user_id` 过滤，N33）**；**`{id}` = `notifications._id`（ObjectId hex 串，N32 / GC27 例外）**；**幂等：天然幂等**——按 `user_id` 过滤后重复置已读无副作用（`read` 已为 `true` 即空操作，N33）；**`{id}` 不存在 / 非本人 → 404（`ErrNotFound`，防枚举）、`{id}` 非 ObjectId hex → 400（2026-11-24 登记）**；**成功 204 无响应体（⑦）** |
| POST | `/api/v1/notifications/read-all` | 全部置已读 | 登录 | N36；**仅本人（按 `user_id` 过滤，N33）**；**幂等：天然幂等**——按 `user_id` 过滤的批量置位，重复提交无副作用（第二次匹配 0 行即空操作，N33）；**成功 204 无响应体（⑦）** |
| GET | `/api/v1/conversations/{id}/messages` | 询盘会话历史（按 `seq` 升序，游标分页；**`cursor` = 上一页最后一条的 `seq`，响应 `next_cursor`**；**`limit`（默认 20、上限 100）**） | C / S | N36；**限该会话双方**，参与者定义见 N42；**首屏（无 `cursor`）自 `seq > 0` 起升序取 `limit` 条（oldest-first；2026-11-24 登记：不做「首屏最新、上翻更早」，不新增 `desc` / `before_seq` 参数）**；非参与者 → 403（`ErrForbidden`，GC8 归属校验拒绝码）、会话不存在 → 404（`ErrNotFound`）、`{id}` 非 UUID → 400（`ErrInvalidParam`）（2026-11-24 登记） |
| GET | `/api/v1/conversations` | 询盘会话列表（对方摘要 / 最后消息 / **会话维度未读数**，游标分页；**游标参数 `cursor`（不透明串，前端原样回传、不得自行拼接）；响应 `next_cursor`（缺省 = 无更多）**，游标值按 `last_message_at` + `_id` 编码；**`limit`（默认 20、上限 100）**） | 登录 | N39 / AD10；**客户见本人会话、销售见本人绑定客户会话**（其余角色无会话 → 空列表）；**响应每行字段 `conversation_id` / `peer_user_id` / `peer_name` / `peer_role` / `last_message` / `last_message_at` / `unread_count`（N39）；路径 `{id}` = `conversation_id`（N42，非 ObjectId）** |
| GET | `/api/v1/conversations/unread-count` | **会话维度**未读数（与 inbox 未读数分列，不合并） | 登录 | N40 / CL66；**响应 `{unread_count}`**（整数；按 N39 以实际 `messages` 汇总本人各会话中 `seq > last_read_seq` 且 `sender_id != 当前 user_id` 的行数，永久空洞与 TTL 已清理消息不计入；成功码 200） |
| POST | `/api/v1/conversations/{id}/read` | **会话已读位点上报**（body `last_read_seq`，须为整数且 `0 ≤ 提交值 ≤ 当前 last_seq`，越界返回 `ErrInvalidParam`（40001 / 400）且不写位点，通过后单调推进） | C / S | N42 / N36；**限该会话双方**，参与者定义见 N42；非参与者 → 403、会话不存在 → 404、`{id}` 非 UUID → 400（同上一行口径，2026-11-24 登记）；**成功 204 无响应体（⑦）** |
| GET | `/api/v1/admin/ops/{service}/dead-letters` | 本服务死信列表（**MongoDB 消费死信集合**，N37——含邮件投递失败与 #22 `target_roles` 解析失败，N20 / N21；可选 `consumer_group` 筛选（取值 = GC19 附表的本服务消费组）；按 `created_at` 倒序、游标按 `created_at` + `_id` 编码，N34 / N37） | SA | OR20 ④ / N37（**响应字段见 OR20 ④**）；**分页为游标口径、不适用 GC23**（notify-svc 无 MySQL，MongoDB 集合按 N34 同款：`limit` 默认 20、上限 100、超限 400，`cursor` 为不透明串，响应含 `next_cursor`，**不用 `skip`**——深分页在 MongoDB 上为 O(n) 扫描，N34） |
| POST | `/api/v1/admin/ops/{service}/dead-letters/{id}/replay` | 死信人工重放（复用原事件 `event_id` 保证幂等） | SA | OR20 ④ / N37（**响应字段与失败语义见 OR20 ④**：`{id}` 不存在 404、`replayable=false` 409、重放处理失败 500 且不返 `replayed=true`，2026-11-24 登记） |

### 9.6 gateway（:8080）

| 方法 | 路径 | 作用 | 角色 | 备注 |
| --- | --- | --- | --- | --- |
| GET | `/health` `/ready` `/metrics` | 健康与指标（豁免限流） | 公 | GC1 / GW4；仅内网可达 |
| GET | `/static/vendor/*` | 自托管前端脚本（embed） | 公 | 不挂鉴权与限流，FE6 |
| GET | `/api/v1/dashboard` | 管理后台 Dashboard（SSR + gRPC 聚合） | S / I / A / SA | GW6 / GW8；**限内部员工角色**（customer / supplier 无入口，U7） |
| GET | `/api/v1/admin/audit-logs` | 审计日志查询代理（ES） | SA | 参数白名单，GW5（**响应字段见 AD67**） |
| GET | `/api/v1/cashier/{payment_no}` | 收银台页（gateway SSR，扮演第三方支付页） | C | GW12 / 方案 §5.4；渲染前经 order-svc `GET /api/v1/payments/{payment_no}` 取数（OR19） |
| * | `/api/v1/**` | 反向代理到对应业务服务（**同名路径例外**：`/api/v1/admin/ops/{service}/**` 按 `{service}` 段直接转发到该服务，§九 通用约定 ⑥） | — | GW2 |

> **新增端点流程：** 在对应服务小节追加行 → 同步该服务需求节的编号条目（CR / OR / FF / S / PR / N 系列）→ 前端需求文档同步修订关联编号引用（`requirements-frontend.md`）
