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
- [四、业务服务](#四业务服务)
- [五、Gateway 网关](#五gateway-网关)
- [六、前端](#六前端)
- [七、部署与基础设施](#七部署与基础设施)
- [八、项目结构（Monorepo 目录布局）](#八项目结构monorepo-目录布局)
- [九、REST 端点总表（全项目唯一权威源）](#九rest-端点总表全项目唯一权威源)

---

## 一、全局约束

| # | 约束 | 适用范围 |
|---|------|---------|
| GC1 | 健康检查与就绪判定的实现口径（`/health` / `/ready` / checker / gRPC Health Checking Protocol）**以 pkg/health H1–H6 为权威源**。本表只保留三条跨服务附加口径：① **例外——发布走 Outbox 的服务（order / user / sourcing-svc）Kafka 不纳入 `/ready`**；② 纯 gRPC 服务不启业务 HTTP server，但必须另起 `METRICS_PORT` 暴露 `/metrics`（env 见 GC43）；③ K8s 探针：REST 服务 httpGet、纯 gRPC 服务 `exec` + `grpc_health_probe` | 全部 8 服务 |
| GC2 | **统一错误响应格式的实现以 pkg/apperr E1–E9 为权威源**（响应结构 / 码段 / gRPC→HTTP 映射 / `trace_id` 提取 / 未列 code 兜底）。本表只保留一条跨服务口径：**订单与竞价状态机的非法迁移统一返回 `FailedPrecondition`（409）** | 全部 8 服务 |
| GC5 | 废弃接口 `Deprecation: true` + `Sunset: <date>` 头、旧版本保留 30 天——**实现口径见 proto P9** | 6 个 REST 服务 |
| GC6 | 所有 REST 输入通过 Gin binding 校验；gRPC 输入通过 `buf.validate` 规则校验 | 6 个 REST 服务 + 2 个纯 gRPC 服务 |
| GC7 | 禁止拼接 SQL，统一参数化查询 | 7 个有 DB 的服务（6 MySQL + notify-svc MongoDB） |
| GC8 | 敏感操作（支付 / 签章 / 取消订单 / 选定供应商 / 审计查询 / 媒体上传与订单单据预签名 / 进度与质检录入 / 出运登记与提单落库）必须校验角色 + 资源归属 | order-svc、user-svc、sourcing-svc、product-svc、gateway |
| GC14 | TDD：先写测试再写实现,测试只测试项目逻辑和功能,不测第三库本身组件,不测ddl | 全部 |
| GC15 | Outbox 表列（`trace_context` / `delivery_attempts` 等）**以 pkg/outbox OB2 为权威源** | 3 个 Outbox 服务（order-svc / user-svc / sourcing-svc） |
| GC16 | Kafka 消费端通用模式（`processed_events` 幂等去重 + 应用层退避重试 + `consumer_dead_letter` 库表死信 + 手动 commit）**以 pkg/outbox OB7 为权威源**（含 notify-svc 的 MongoDB 等效实现口径，N37） | 3 个 MySQL Kafka 消费服务（order / sourcing / product-svc）+ notify-svc |
| GC17 | **Redis 使用规范（唯一权威源）：** ① **key 全清单见下方「Redis key 全清单（GC17 附表 A）」**；② 通用规则——除 `ca:crl` 与 Pub/Sub 频道外**所有 key 必须带 TTL**、禁止裸 key（必须带归属服务前缀）、**下单幂等不用 Redis**（OR16）、`maxmemory-policy=noeviction`；③ **实例配置与 ACL 分账号见「Redis 实例配置与 ACL（GC17 附表 B）」**。分布式锁的抢锁 / 续约 / 释放协议见 GC28 | 8 个 Redis 使用服务 |
| GC18 | **Kafka 通知事件 Payload 目标字段双轨制：** 事件必须携带 `target_user_ids` 或 `target_roles` 二者之一，由发布方在发布前填好。① `target_user_ids`（用户 ID 列表）由**发布方**解析；② `target_roles`（角色名列表，**仅 #22** 使用）由 **notify-svc** 经 user-svc `ListUserIDsByRole` 解析（N21）。**订单不写 `coordinator_id`**；`sales_id` / `supplier_id` / `inspector_id` 为「当前负责人」引用（可更新），与 `customer_name` / `sales_name` 的下单一次性快照口径相反 | 5 个 Kafka 发布服务（**ca-svc 不接 Kafka**） |
| GC19 | **Kafka Topic 按服务聚合：** 5 个 topic（`order-events` / `sourcing-events` / `user-events` / `payment-events` / `coupon-events`），分区按业务实体 ID hash，保留 7 天。Consumer Group 命名 `{service}-{purpose}`。**ca-svc 不接 Kafka**（见 CT9）；优惠券事件走 `coupon-events` 由 **product-svc** 发布 | 5 个发布服务 + 4 个消费服务 |
| GC20 | 每服务独立 Database（共 6 库：`user_db` / `product_db` / `order_db` / `sourcing_db` / `payment_db` / `ca_db`；notify-svc 用 MongoDB `notify_db`），禁止跨库 JOIN。跨服务数据通过冗余字段 + Kafka 同步，实时数据 gRPC 单次调用 | 6 个 MySQL 服务 |
| GC21 | **三端共用同一套 REST API（`/api/v1/`）：** gateway 对 Web 返回 HTML、对 Flutter 返回 JSON（按 `Accept` / `HX-Request` 分流，GW12），**服务层零适配**。后期 Flutter 客户端（管理后台 + 供应商端）零后端改动 | gateway + 全部业务服务 |
| GC23 | REST 分页（默认 `page_size=20` / 上限 100 / 超限 400 / 响应含 `total`/`page`/`page_size` / SQL `LIMIT OFFSET`）的**实现权威源为 pkg/db D5（`Paginate` 归一化）与 pkg/middleware M6（`PagingQuery`）**。**例外：notify-svc 的 inbox 与会话历史用游标分页**（`created_at`+`_id` / `seq`，禁用 `skip`，N34 / FE3），不适用本条的 `LIMIT OFFSET` | 6 个含列表接口的服务 + notify-svc |
| GC24 | 迁移工具（`golang-migrate`）、文件命名、批次与就绪门、**expand-contract 兼容性约束以 DP3 / DP3a / DP3b 为权威源** | 6 个 MySQL + 1 MongoDB 服务 |
| GC25 | **分层架构（user-svc 范式）：** model 零依赖纯领域模型、store 仅持久化不含业务规则、handler/grpc 入站薄壳（参数绑定 + 错误码映射）、client 出站适配，业务逻辑与事务编排只允许在 service 层 | 7 个业务服务（gateway 除外） |
| GC26 | **金额与币种（单一口径）：** 一律 `DECIMAL(12,2)`、四舍五入到分，**不用浮点、不转换为「分」的 int64**；MVP 单币种 `USD`（列名统一 **`currency_code CHAR(3)`**，订单 / 支付 / 券 / 区域定价一致，禁止另起 `currency` 别名）；定金固定 30%，尾款 = 订单总额 − 定金（减法，不重算百分比）；`original_price` 为整条金额链锚点，落库后不变。**单价唯一公式：** `original_price = ROUND(base_price × 区域系数 × 质量系数, 2)`——区域系数见 PR13、**质量系数见 PR23**（0→0.95 / 1→**1.00** / 2→1.05 / 3→1.10 / 4→1.15 / 5→1.20，默认质量 SGS）；**两张系数表均由 product-svc 持有，前端不持有系数表、不自行计算**（只做服务端下发价的展示格式化）。**前端同口径**：JSON 传输十进制字符串或 number，前端仅做展示格式化，**禁止乘除 100**（FW23） | order / payment / product（券）/ ca（合同金额）/ 前端三端 |
| GC27 | **业务实体 ID：** 对外暴露的主键一律应用层生成 UUID v4（`google/uuid`），**禁止用 MySQL 自增主键对外**；自增列仅作库内物理排序。UUID 由 service 层生成后随 gRPC 请求预传（见 CA1 `IssueCertificate` 的 `user_id`），避免依赖 DB 返回值跨服务传递 | 全部有 DB 的服务 |
| GC28 | **Redis 分布式锁统一口径：** `SET key <holder_id> NX PX 30000` 抢锁 → 持有期每 10s 续约 → 释放**必须**用 Lua 校验 `holder_id` 后再 `DEL`（`if redis.call("get",KEYS[1])==ARGV[1] then return redis.call("del",KEYS[1]) else return 0 end`），**禁止裸 `DEL`**。用于 leader 选举（四个 `lock:cron-leader-*`：product 优惠券定时发放 / sourcing 报价截止与排序 / order 卡单扫描 / user 每日供应商全量快照） | product-svc / sourcing-svc / order-svc / user-svc |
| GC29 | **RustFS bucket 权限分级：** `product-media` / `promotion-media` 公开读；**`order-media` 私有**。上传一律服务端生成 object key + 预签名 PUT（5min，限定 `Content-Type`）；**客户端回传的 `object_key` 落库前必须 `HeadObject` 复核存在性与大小**；私有 bucket 读取一律后端签发预签名 GET（**客户端下载 1h**）+ 资源归属校验，**禁止依赖「URL 不泄露」**。**唯一例外（登记在案，不得再增第二个例外）：#16 供 notify-svc 下载提单 PDF 作邮件附件的 GET 为 24h**——经 Kafka 内部传递、不入前端与日志（FF8 / N19 / N20）；除该例外外一律 1h，包括邮件与 inbox 正文可能透出的任何链接（后者事实上不下发链接，只附回订单详情页重签的引导）。**大小与 MIME（本条为唯一权威源）：**图片 ≤10MB（jpeg/png/webp）、PDF ≤20MB；**已知限制：** SigV4 预签名 PUT 不支持 POST 式 policy 条件，大小 / 类型只能靠上传后 `HeadObject` 复核（GC39）拦截，故须配套「单账号并发预签名数 / 单日预签名数限流」（**GC29a**）与「超限对象即时 `DeleteObject`」 | product / order / 前端三端 |
| GC29a | **预签名限流（GC29「单账号并发预签名数 / 单日预签名数限流」的落地）：** product-svc / order-svc 签发预签名 PUT 前计数——`upload:presign:{user_id}:{day}`（`INCR` + 首次 `EXPIREAT 次日零点` 于同一 Lua，**日上限 50**）与 `upload:presign_pend:{user_id}`（`INCR`，回流 `HeadObject` 复核通过后 `DECR`，**并发上限 5**；30min TTL 兜底防泄漏）；任一超限 → 429（`ErrRateLimitExceeded`）+ 审计 `action=presign result=quota_exceeded`。key 登记见 GC17 附表 A，指标 `upload_presign_rejected_total{reason}` 见 §一 指标表 | product-svc / order-svc |
| GC32 | **测试分层与必测场景：** 分层见 CI3；**必测场景清单见 §一 末尾附表**（并发竞态与自愈类场景为强制项） | 全部 |
| GC33 | **口令策略（argon2id 参数 / 强度 / 只存哈希 / 管理员一次性口令）以 user-svc U25 为权威源**——注册（U2）、改密（U6）、员工创建（U18）、重置口令（U18b）四处共用同一策略，端点见 §9.1 | user-svc |
| GC34 | **JWT 的算法白名单、claims 逐项、access 寿命与双密钥轮换以 pkg/jwtx J12 为权威源**（密钥注入见 J0） | 全部 |
| GC35 | **refresh token 的生成 / 哈希 / 密文封装以 pkg/jwtx J3 / J4 / J13 为权威源**；其 Redis 存储与生命周期以 user-svc U24 为权威源 | user-svc |
| GC36 | **refresh 的存储结构、rotation 状态机、复用判定与 RevokeAll 落地以 user-svc U24 为权威源**（键与 TTL 见 GC17 附表 A；语义契约见 pkg/jwtx J8 / J9 / J10） | user-svc |
| GC37 | **吊销生效边界：** 写入方 = user-svc U24（`user:revoked_at:{user_id}`，TTL 900s）；校验方 = 6 个 REST 服务的 **M4 `JWTAuth`**（本条校验口径的权威源）+ notify-svc WS 握手（N2，用同一校验）——`token.iat < revoked_at` → 401；Redis 不可用降级为仅校验 `exp`（放行）+ WARN + `auth_revocation_check_unavailable_total` 递增 | user-svc（写入方）/ 全部 6 个 REST 服务 + notify-svc（校验方） |
| GC38 | **XSS 与输出过滤：** SSR 一律 `html/template` 自动转义；用户富文本**入库保留原文、出库（渲染）时过滤**；**WS 推送帧与历史消息接口输出视同出库**，与 SSR 复用同一过滤器；客户端手写 JS 渲染一律 `textContent`，禁止 `innerHTML` | 6 个 REST 服务 + notify-svc |
| GC39 | **上传安全（本条只记 GC29 的增量，重复部分一律以 GC29 为准）：** ① object key 由服务端生成 `{bucket}/{entity}/{uuid}.{ext}`（`ext` 按声明 MIME 映射，**客户端不可指定**——放大到 GC29 的"服务端生成"要求，明确禁止客户端参与拼名）；② 回流 `HeadObject` 除存在性与大小外**追加 MIME 复核**，不合规 → `DeleteObject` + 拒绝入库 + 审计 + `upload_rejected_total` 递增。预签名时长、大小上限、GET 下载与归属校验见 GC29 | product-svc / order-svc |
| GC40 | **基础设施版本与部署：** MySQL 固定 **8.4 LTS**，字符集/排序规则统一 `utf8mb4` + `utf8mb4_0900_ai_ci`（禁止混用）；Kafka KRaft（K8s 3 broker）；微服务一律 Deployment、基础设施 StatefulSet（RustFS / ES 单节点）；TLS 在 Ingress 终止，gateway 不配 TLS；**Ingress 仅 3 条**：`/`→gateway:8080、`/ws/chat`→notify-svc:8089、`s3.<domain>/`→rustfs:9000 | 部署 |
| GC41 | **基础设施认证基线：** Redis `requirepass` + ACL 分账号（`FLUSHDB` 仅 dev）；MySQL 每服务独立账号、仅授权自身库（root 仅用于初始化与迁移）；MongoDB 用 `init-mongo.js` 应用账号、禁 root 远程；ES 开安全认证（Filebeat 账号仅写、gateway 账号仅读 `logs-audit-*`）；RustFS 凭据 Secret 注入且禁用默认 `rustfsadmin/rustfsadmin`；Prometheus / Grafana / Jaeger / ES 不经 Ingress（Grafana 开登录） | 部署 |
| GC42 | **备份：** K8s PVC 经 Velero 定期快照 + MySQL 按服务 `mysqldump` CronJob；**Redis 不单独备份**（丢失后果见 GC17 附表 B） | 部署 |
| GC43 | **环境变量：** 全量表见 §一 末尾附表；本地 `.env`（`.gitignore`）+ `.env.example`（提交，不含真实值），K8s 每服务一个 Secret **不使用跨服务共享 `envFrom`**；**纯 gRPC 服务的 gRPC 监听端口复用 `HTTP_PORT`**（payment 8085 / ca 8086，不另设 `GRPC_PORT`），`/metrics` 走 `METRICS_PORT`（= `HTTP_PORT` + 1000） | 全部 |
| GC44 | **Kafka 可靠性参数：** 生产端 `acks=all` + `enable.idempotence=true`；消费端手动提交 offset + `auto.offset.reset=earliest`；topic `replication.factor=3` / `min.insync.replicas=2`（本地 compose 为 `1` / `1`） | 6 个 Kafka 服务 |
| GC45 | API 文档（REST swaggo → OpenAPI 3.0 + `/api/docs`，`ENV=prod` 不注册；gRPC `protoc-gen-doc` → `docs/grpc/`）**以 proto P7 / P8 为权威源** | gateway / proto |
| GC46 | **审计落地：** ES 索引 `logs-app-*` 7 天 / `logs-audit-*` 365 天；**SSR 页面访问不是审计事件**（不得带 `action` 进入 365 天索引）；**禁止入日志字段**：口令、OTP code、access / refresh token、`pay_token`、私钥与证书 PEM、S3 与 SMTP 凭据、WS URL 的 `token` 参数；PII 按需脱敏（`a***@b.com`），`pkg/logger` 统一实现 | 全部 |
| GC47 | **媒体存储实现：** SDK 用 `aws-sdk-go-v2/service/s3`，只用 S3 子集（`PutObject` / `GetObject` / `HeadObject` / `DeleteObject` / 预签名 PUT\|GET / 匿名读策略 / CORS）；**双端点**：SDK 调用用 `S3_ENDPOINT`，预签名一律用 `S3_PUBLIC_ENDPOINT`；bucket 实际名 = `{S3_BUCKET_PREFIX}{logical_name}`；上传为浏览器直传（服务端不在传输链上）；缩略图**同步**生成（无独立 worker / 无 leader 选举） | product-svc / order-svc |
| GC48 | **已并入 GC17 附表 B**（实例容量与淘汰策略、职责收敛、不持久化不备份的取舍、ACL 分账号）。本条保留编号以避免引用悬空，不再独立表述 | 8 个 Redis 使用服务 |
| GC49 | **CORS 与 CSP 的完整指令集与下发位置以 gateway GW15 为权威源**（gateway 对全部 HTML 响应下发） | gateway |
| GC50 | **安全基线：** 集群内明文通信（MVP 不启 mTLS），隔离靠 NetworkPolicy + 调用方白名单；gateway **剥离并覆盖**客户端自带 `X-User-*` 头，注入头仅供日志与链路标注、不参与鉴权；`grpcx.ServiceAuthInterceptor` 只是 `x-caller-service` metadata **声明**（非密码学认证，不得写成"认证"）；**透传**（终端用户触发的内部调用：下单 / Dashboard 聚合）透传原 JWT 并照常验签 + `RequireRole`；**豁免**（Kafka consumer / 定时器等后台链路）不做 `RequireRole`，访问控制 = NetworkPolicy + 白名单 + 参数级归属校验；前端签名私钥 `extractable=false` 存 IndexedDB；CI 跑 `golangci-lint` + `buf lint` / `buf breaking`，镜像多阶段构建、基础镜像固定 tag；**升级触发条件：** 出现跨命名空间调用或合规要求时，切换为 mTLS 或对 `x-caller-service` metadata 加 HMAC 签名 | 全部 |
| GC52 | **指标与告警：** 指标清单、抓取目标与告警阈值见 §一 末尾附表；**K8s 必须用 `kubernetes_sd_configs`（`role: pod` + `prometheus.io/scrape` 注解 + 按端口 relabel），禁止静态抓取 ClusterIP Service**；告警由 Grafana Alerting 经 SMTP 发送 | 全部 |
| GC53 | **优雅停机与 HTTP 硬化：** SIGTERM 按序执行 ① 停新连接（HTTP `Shutdown` / gRPC `GracefulStop`；`/ready` 立即非 200）② 排空进行中请求（`SHUTDOWN_GRACE` 默认 25s）③ Kafka 消费者处理完已拉取批次**并 commit offset 后**才退出 ④ Outbox worker 完成当前批次 ⑤ notify-svc 向全部 WS 连接发关闭帧 `1001 going away` ⑥ 主动释放 `lock:cron-leader-*`（Lua 校验 value）⑦ 超时强制退出非零码；K8s `terminationGracePeriodSeconds` > `SHUTDOWN_GRACE` + 排空上限并配 `preStop` sleep。HTTP 参数：`ReadHeaderTimeout` 5s / `ReadTimeout` 30s / `WriteTimeout` 30s / `IdleTimeout` 120s / 请求体上限 1MB（`http.MaxBytesReader`，超限 413）；纯 gRPC 服务改设 `MaxRecvMsgSize` 1MB + Keepalive（`Time` 30s / `Timeout` 10s / `MinTime` 5s） | 全部 |
| GC54 | **角色权限的唯一包含关系（方案 §2.1）：** `senior_admin ⊇ admin`——**凡端点声明含 `admin` 即隐含放行 `senior_admin`**，由 `middleware.RequireRole` 统一处理（入参含 `admin` 时自动追加 `senior_admin`，各路由不再逐处补写）；§9 端点总表中"角色 = A"等价于"A / SA"（产品 CRUD / 区域定价 / 媒体预签名等只写 A 的端点同样对 SA 放行）。其余 5 个角色**两两互不包含**，一律按端点显式声明；`senior_admin` 独占端点（员工管理 U18、审计查询 GW5、待人工处理 OR20、供应商选定 S11）仍须显式只写 `SA` | 全部 6 个 REST 服务 |
| GC55 | **SSR 凭据通道：** 登录 / 刷新成功时由 **gateway 拦截响应补发** `HttpOnly` + `Secure` + `SameSite=Lax` 的 **SSR 会话 cookie**（短期签名会话，仅用于 gateway 服务端渲染取数，不参与业务鉴权；机制定义见本条下方注释）；gateway SSR 以该 cookie 认证，并将终端用户 JWT 以 `Authorization` 透传调用下游 REST（GC50 透传口径）；HTMX 局部请求仍走 `Authorization`（FW7） | gateway |

> **GC55 机制定义（gateway 落地）：** ① **签发方与密钥：** gateway 拦截（代理）登录 / 刷新成功响应，以自有密钥 `SSR_COOKIE_KEY`（GC43，≥32B base64 Secret 注入、多副本共享）对内嵌的「access token + 其 `exp`」做 HMAC 签名签发加密 cookie，user-svc 不感知；② **有效期：** 等于内嵌 access token 的 `exp`（≤15min），过期即按 GW9 未登录渲染，客户端 refresh 成功后经代理响应重建；③ **撤销联动：** gateway 以该 cookie 认证时对内嵌 token 执行与 M4 相同的验签 + `user:revoked_at` 吊销检查（GC17 附表 B gateway 账号已有 `user:revoked_at:*` 只读权限）；登出 / 改密响应经代理时附带清除 cookie 的过期 `Set-Cookie`，`RevokeAll` 场景靠吊销检查即时失效（GC37）

### Redis key 全清单（GC17 附表 A · 权威源）

> 归属服务即 ACL 分账号的放行主体（见附表 B）；**除 `ca:crl` 与 Pub/Sub 频道外所有 key 必须带 TTL**。**凡「次日零点」TTL（`user:login_fail` / `user:pwd_fail` / `user:otp_send` / `upload:presign:{user_id}:{day}`；`user:login_fail_ip` 除外——其为 1h）一律按 `Asia/Shanghai` 计算**（同 OR18 / 方案 §3.1）。

| key 模式 | 类型 | TTL | 归属服务 | 用途 |
|---|---|---|---|---|
| `ca:crl` | Set | **无**（全清单唯一例外） | ca-svc | CRL 吊销集合，成员为证书 `serial_number`；**放行永远以 MySQL `status` 为准**，本集合只是纵深防御（CA3 ②） |
| `user:refresh:{user_id}:{token_hash}` | Hash | 7d（各条目独立，不互相续期） | user-svc | 字段 `status` / `rotated_from` / `replaced_by` / `payload`（AES-256-GCM 密文，仅 `active` 持有，J13）/ `created_at` / `used_at`（U24） |
| `user:refresh_idx:{user_id}` | Set | 7d，每次 SADD 刷新至与最新条目同寿命 | user-svc | 该用户 refresh 条目索引，供 `RevokeAll` 枚举（缺失时 `SCAN` 兜底，U24） |
| `user:revoked_at:{user_id}` | String | 900s | user-svc（写）/ M4（校验） | 吊销时刻；`token.iat < revoked_at` → 401（GC37） |
| `user:challenge:{nonce_id}` | String | 5min | user-svc | 注册 / 补发 PoP nonce，**GETDEL 单次使用**（U2 / U21③） |
| `user:otp:{email}` | String | 5min | user-svc | 邮箱 OTP，**注册与密码重置共用**（payload 含 `purpose`，后发覆盖先发），单次使用、验证失败 3 次作废（U2 / U6） |
| `user:otp_cooldown:{email}` | String | **60s** | user-svc | OTP **冷却闸门**：`SET NX EX 60`——抢到即放行，键已存在即 429。**单命令原子，同时充当并发去重**（两个并发请求只会有一个发出邮件）；TTL 即窗口，不跨日（U2） |
| `user:otp_send:{email}` | String（计数） | **EXPIREAT 次日零点** | user-svc | OTP **每日配额闸门**：`INCR` 后 ≥10 即 429；**首次 INCR 必须在同一 Lua 内 `EXPIREAT`**（分两步则 INCR 成功而 TTL 未设时计数器永不过期，该邮箱被永久锁死）。与冷却闸门**语义独立、各自 429、文案可区分**（U2） |
| `user:login_fail:{email}` | String | EXPIREAT 次日零点 | user-svc | 密码错误 5 次 / 自然日锁定至次日零点（U5） |
| `user:login_fail_ip:{ip}` | String | 1h | user-svc | **仅计数**：20 次 / 小时（U5） |
| `user:login_lock_ip:{ip}` | String | **900s** | user-svc | IP 锁：触顶写入，期间拒绝该 IP 全部登录；**锁定时长由本键承载，不得用计数键 TTL 1h 兼任**（U5） |
| `user:pwd_fail:{userID}` | String | EXPIREAT 次日零点 | user-svc | 改密旧密码错误 5 次 / 自然日（U6） |
| `pay:idem:{biz_no}:{op}` | String | 60s（处理中占位）/ 24h（终态） | payment-svc | `op ∈ CREATE\|CONFIRM\|REFUND`；**仅加速层**，权威判据为 `transactions.biz_no` / `refunds.refund_no` UNIQUE（PAY5） |
| `coupon:idem:{order_id}` | String | 24h | product-svc | 核销结果缓存；**仅加速**，权威为 `coupon_usages.idempotency_key` UNIQUE（PR18） |
| `coupon:lock:{order_id}` | String | 5s | product-svc | 核销并发互斥锁（SETNX）；**与 `coupon:idem:*` 是两个独立 key，不得合并**（PR17） |
| `upload:presign:{user_id}:{day}` | String（计数） | EXPIREAT 次日零点 | product-svc / order-svc | 预签名 PUT 日配额计数（上限 50，GC29a） |
| `upload:presign_pend:{user_id}` | String（计数） | 30min（兜底） | product-svc / order-svc | 预签名 PUT 并发在飞数（上限 5，回流复核后 DECR，GC29a） |
| `ratelimit:{type}:{id}` | String（计数 / 令牌） | 按限流窗口 | gateway | IP / 角色令牌桶（GW3、GW3a–GW3e） |
| `order:seq:{yyyymmdd}` | String（`INCR`） | 48h | order-svc | `order_no` 日序号原子自增（OR18） |
| `lock:cron-leader-product` | String | 30s + 每 10s 续约 | product-svc | 定时发券 leader 选举（GC28 / PR14） |
| `lock:cron-leader-sourcing` | String | 同上 | sourcing-svc | 报价截止与排序 leader 选举（GC28 / S7） |
| `lock:cron-leader-order` | String | 同上 | order-svc | 卡单扫描 leader 选举（GC28 / EV9） |
| `lock:cron-leader-user` | String | 同上 | user-svc | 每日供应商全量快照 leader 选举（GC28 / U22） |
| Pub/Sub 频道 | pub/sub | 无（不适用） | notify-svc | WS 多副本消息底板（N4；**无持久化，故必须实现 N24 ② 活连接跳号自愈**） |
| `notify:role_members:{role}` | String（JSON） | 5min | notify-svc | `target_roles` 解析结果缓存（N21） |

### Redis 实例配置与 ACL（GC17 附表 B）

| 项 | 口径 |
|---|---|
| 职责收敛 | **单实例**承载 10 类职责：CRL / refresh / 吊销时间戳 / 幂等键 / Pub-Sub / 限流 / leader 锁 / 登录与改密失败计数 / OTP 与 challenge nonce / 计数器与缓存（`order:seq`、`notify:role_members`） |
| 容量与淘汰 | `maxmemory 256mb` + **`maxmemory-policy=noeviction`**——幂等键 / CRL / leader 锁 / refresh 都不允许被驱逐；写满**宁可报错**也不能静默丢关键键（驱逐后果是双重扣款、双 leader、验签放行） |
| 持久化与备份 | **不持久化、不备份**（GC42）。丢失后果逐项登记：幂等键与限流计数自动重建、refresh 丢失 → 用户重新登录、`ca:crl` 丢失 → CA3 第 ③ 段 MySQL 兜底、leader 锁丢失 → 下轮重选（GC28） |
| ACL 分账号 | ca=`ca:*`；user=`user:*` + `lock:cron-leader-user`；payment=`pay:idem:*`；product=`coupon:*` + `upload:presign*` + `lock:cron-leader-product` + `user:revoked_at:*`（只读）；sourcing=`lock:cron-leader-sourcing` + `user:revoked_at:*`（只读）；order=`lock:cron-leader-order` + `order:seq:*` + `upload:presign*` + `user:revoked_at:*`（只读）；gateway=`ratelimit:*` + `user:revoked_at:*`（只读）；notify=Pub/Sub + `notify:role_members:*` + `user:revoked_at:*`（只读） |
| 账号基线 | `requirepass` + 上表 ACL 分账号；`FLUSHDB` 仅 dev 放行（GC41） |
| 上生产前置条件 | **单实例为 MVP 取舍、非终态：** 上生产前至少将 refresh 与「限流 / 计数」拆实例，或为 refresh 实例开启 AOF；并明确 `noeviction` 写满时的降级行为与告警 |

### 审计日志汇总（实现约束）

**审计动作清单的权威源为方案 §13.12，本处不复制表格。** 实现侧约束：

- 级别与字段名由 `pkg/logger` 保证：`Audit`=Info、`AuditFailure`=Warn、`AuditWithFields`；字段 `user_id` / `action` / `resource` / `result`（L14–L17）。
- 落盘：结构化 JSON，stdout → Filebeat → ES `logs-audit-*`（365 天）；`trace_id` 由 L12 `LFromContext` 注入。
- 脱敏字段清单见 GC46，统一在 `pkg/logger` 实现。
- 方案表未列、由本文件各节新增且实现须覆盖的审计动作（**非仅一项**）：order-svc `auto_refund_after_cancel`（OR13 ③）/ `auto_cancel_stuck`（EV8）/ `manual_finish` / `ops_replay`（OR20）/ `order_staff_assigned`（OR15）；user-svc `sales_assign`（U8）/ `login_locked`（U5）/ `password_reset`（U6）/ `employee_password_reset`（U18b）/ `supplier_enabled`（U20）/ `reissue_cert`（U21）；product-svc `issue_coupon`（PR15）/ `presign`（GC29a）——**上列动作与方案 §13.12 表一并实现，其余未列动作以方案 §13.12 表为准**。
- ca-svc 只审计渲染 / 验签（含 `hash_mismatch`）/ 作废，**无「签名叠加」审计项**（PDF 在浏览器端生成）。

### gRPC 弹性策略汇总（逐路径配置权威源）

各服务节（§4.1–§4.8、§5.2）的拦截器链装配须与本表一致；**可重试一律按方法标记 `grpcx.WithRetryable(ctx)`**，链上有 Retry 拦截器但调用未标记则不重试。

| 下游 | 调用方 | 熔断 | 重试 | 超时 |
|------|--------|------|------|------|
| payment-svc | order-svc | **不设** | **仅 `QueryPayment` 可重试 2 次**；`CreatePayment` / `ConfirmPay` / `Refund` **永不**（超时改走幂等键查询） | 3s；客户操作路径（`CreatePayment` / `ConfirmPay`）调用前手动覆盖为 5s |
| ca-svc（合同路径） | order-svc | 独立实例 | `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus` 均可重试，最多 2 次 | 5s |
| product-svc（券路径） | order-svc | **不设** | `ValidateCoupon` 可重试 2 次；`RedeemCoupon` + `RollbackCoupon` **永不**（超时改走幂等查询） | 3s |
| product-svc（价格路径） | order-svc | **不设** | `GetProduct` / `GetProductPrice` 可重试 2 次（CR2 ② 下单快照与实时价两个调用） | 3s |
| user-svc | order-svc | **不设** | `GetUser` 可重试 2 次 | 3s |
| user-svc | product-svc | **不设** | `GetUser` / `ListUserIDsByRole` 可重试 2 次（只读） | 3s |
| ca-svc（证书路径） | user-svc | 无（永不盲重试，不熔断） | `IssueCertificate` + `RevokeCertificate` **永不**（吊销超时改走 `GetCertificate`（CA10）查询；签发超时注册失败重试，孤儿证书为已接受风险）；`GetCertificate` / `VerifySignature`（只读）可重试 2 次（调用前标记 `grpcx.WithRetryable(ctx)`） | 3s |
| user-svc | notify-svc | 独立实例 | `GetUser` / `ListUserIDsByRole` / `ListUsersByIDs` 可重试 2 次（只读） | 3s |
| 5 个 `Get*Stats` 接口 | gateway | 各服务独立实例（GW8 部分降级依赖） | 可重试 2 次（只读） | 3s |

计入熔断的 gRPC 状态码：`Unavailable` / `DeadlineExceeded` / `ResourceExhausted` / `Aborted`；不计入：`InvalidArgument` / `NotFound` / `PermissionDenied` / `FailedPrecondition`（口径同方案 §11.4）。

> **ca-svc 合同模块的 gRPC 方法尚未写入 `proto/ca/v1/ca.proto`**（现有仅 `IssueCertificate` / `VerifySignature` / `RevokeCertificate`）。按方案 §5.2 / §11.4，待新增的合同路径方法名为 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`（只读，OR4 签章校验用；**方法名以本条为准，`RenderContract` / `CoordinateSignature` 不得使用**）。

### 必测场景清单（GC32 的强制项）

| 场景 | 断言 |
|------|------|
| 支付事件丢失 | 轮询 `QueryPayment` 兜底推进到目标状态；乐观锁版本拒绝重复推进 |
| 事件重复 / 乱序投递 | `processed_events` 去重；重复 `payment.succeeded` 只推进一次 |
| 支付失败后重开 | `FAILED` → order-svc 按台账取 `seq+1` 生成新 `biz_no` → 新建支付单；达 5 张上限返回 `FailedPrecondition` |
| **幂等键不得派生新单** | 同一 `biz_no` 连续两次 `CreatePayment`（含上一张已 `CLOSED` / `FAILED` 的情形）→ `transactions` 仍只有一行，返回该行当前状态，**不产生第二张支付单**（PAY5 ② / PAY17） |
| **活连接 seq 跳号自愈** | 订阅闪断致跳号（WS 未断开、无重连）→ 客户端按 `last_seq` 主动补拉，缺口补齐后按序回放，无消息永久丢失（N24 ②） |
| **会话已读位点单调** | 并发上报较小 `last_read_seq` 不得回退位点；上报后 `GET /api/v1/conversations/unread-count` 归零（N42 / N36） |
| **寻源邀约快照不随标签变动** | 寻源单生成后修改 / 删除供应商标签或禁用账号 → 该寻源单的可见范围与 #8 收件人不变（`sourcing_invitations` 为准）；新寻源单才生效（S1 / S4） |
| **质量等级匹配** | 寻源单要求 SGS(1) → 相关材质行 `quality_standard` 为 0(NONE) 的供应商**不匹配**；含两个材质且其中之一仅 0 的供应商**整体不匹配**（取最低，S4 ③）；要求 NONE(0) 时全部有标签供应商匹配 |
| **质量等级价格** | `GetProductPrice` 按 `quality_standard` 返回 `ROUND(base_price × 区域系数 × 质量系数, 2)`；0→×0.95、1→×1.00、2→×1.05、3→×1.10、4→×1.15、5→×1.20；缺省（未传）按 SGS(1) 处理；**order-svc 不自行乘系数、前端不持有系数表**（PR23 / GC26） |
| **质量等级切换不落单** | 客户改质量等级后以旧 `snapshot_price` 提交 → 返回 `price_mismatch` + 最新价，`orders` 无新行、`Idempotency-Key` 未被消耗；以同一键重提（携新快照价）→ 成单且 `orders.quality_standard` = 所选值（CR2 / CR3 / OR16） |
| **取消与付款竞态** | 订单已 `CANCELLED` 时收到 `payment.succeeded` → 自动全额退款、不推进状态；**`QueryPayment` 返回 `IN_PROGRESS`（`pay:idem:{biz_no}:CONFIRM` 占位为 PENDING）时取消被拒**（方案 §四） |
| 关单与付款竞态 | 支付单已 `SUCCESS` 时 `ClosePayment` 的 CAS 返回 affected rows = 0 → 回读转 `Refund`，不得把 `SUCCESS` 覆盖为 `CLOSED` |
| 退款双路径去重 | 取消编排退款与 `auto_refund_after_cancel` 并发 → `refunds` 只落一行（`{biz_no}-REFUND-CANCEL`），不产生第二笔退款 |
| 密钥轮换后会话存活 | `JWT_SECRET` 轮换（prev 保留 ≥15min）后，轮换前签发的 token 仍可正常刷新，已登录会话不被强制下线 |
| 合同本地判据自愈 | ca-svc 已签但 order-svc 未落 `contract_signed_at` → 客户端以 `order_id` 幂等重试签章端点后判据补齐，订单可推进 `CONFIRMED` |
| Outbox worker 多副本 | `FOR UPDATE SKIP LOCKED` 下无重复投递、无漏投 |
| 消费端重试与死信 | 5 次耗尽写 `consumer_dead_letter`，不阻塞后续消息 |
| CRL 四段判定 | Redis 集合为空 → 第 3 段 MySQL 拒绝；Redis 不可用 → 继续第 3 段；MySQL 不可用 → `Unavailable`；**不存在的 `cert_id` → `FailedPrecondition`（`certificate not found`），熔断计数不变、不触发重试** |
| 签章哈希比对 | `document_hash` 不一致 → `InvalidArgument` + `hash_mismatch` 审计，不落库 |
| **竞价排序与选定** | 价格 65 / 交期 35；同分稳定排序；**有效报价 < 3（含 0）不排序、转 `UNDER_REVIEW` 且 `top3=[]`**（无 `/0.9` 归一化分支） |
| Saga 补偿重试 | 10 次耗尽置 `status=FAILED` 并进入"待人工处理" |
| 直传回流校验 | 超限或 MIME 不符 → `DeleteObject` + 拒绝入库 + `upload_rejected_total` |
| refresh token 复用 | `used_at` 60s 内复用 → **返回 `replaced_by` 指向的同一 token（新响应的 token 值与上次 rotation 完全一致，不产生第三条）**；超 60s → `RevokeAll` + `refresh_token_reuse_total`；`replaced_by` 缺失时降级新发 + WARN |
| **PoP 校验** | `pop_signature` 无效或公钥模长 < 2048 → 拒绝签发（PoP 消息 = `email ‖ public_key_pem ‖ nonce`，**不含 `user_id`**）；服务端验签 digest = `SHA256(SHA256(PoP 消息))`（双重哈希，同 CT3）；请求缺 `nonce_id` → 400（U2） |
| **N5 角色限定回归** | 销售与供应商 WS 建连不被「无绑定销售拒绝」逻辑误拒——该逻辑仅 `role=customer` 执行（N5）；客户无绑定销售仍被拒绝且不产生会话行（N42） |
| **#10 未中标集合口径** | 选定后 `sourcing_invitations` 邀约全集 − 中标者均收 #10（含被邀约未报价供应商）；集合不得缩小为「已报价 − 中标者」（S16） |

### 环境变量全表（GC43）

| 变量 | 归属 | 默认值 | Secret |
|------|------|--------|--------|
| `ENV` | 全部 | `dev` | 否 |
| `LOG_LEVEL` | 全部 | `info` | 否 |
| `LOG_MODE` | 全部 | `production` | 否 |
| `HTTP_PORT` | 全部 8 服务 | 见 §2.2 端口表（**纯 gRPC 服务同用该键注入 gRPC 监听端口**：payment 8085 / ca 8086，不另设 `GRPC_PORT`） | 否 |
| `METRICS_PORT` | **仅纯 gRPC 服务**：payment 9085 / ca 9086（= `HTTP_PORT` + 1000） | — | 否 |
| `JWT_SECRET` / `JWT_SECRET_PREV` | gateway、notify-svc 与全部业务服务 | 无（≥32B base64）/ 空 | 是 |
| `SSR_COOKIE_KEY` | gateway | 无，必填（≥32B base64，HMAC 签名 SSR 会话 cookie，GC55） | 是 |
| `MYSQL_HOST` / `MYSQL_PORT` / `MYSQL_DATABASE` | 6 个持库服务 | `localhost` / `3306` / 各自库名 | 否 |
| `MYSQL_USER` / `MYSQL_PASSWORD` | 同上（每服务独立账号） | 无 | 是 |
| `REDIS_ADDR` / `REDIS_PASSWORD` | 使用 Redis 的 8 个服务 | `localhost:6379` / 无 | 否 / 是 |
| `KAFKA_BROKERS` | 6 个 Kafka 客户端服务（ca-svc 与 gateway 不接） | `localhost:9094`（容器内 `kafka:9092`） | 否 |
| `KAFKA_TOPIC_ORDER` / `_SOURCING` / `_USER` / `_PAYMENT` / `_COUPON` | 对应发布与消费服务 | 5 个 topic 名（GC19） | 否 |
| `MONGO_URI` | notify-svc | `mongodb://localhost:27017` | 是 |
| `SMTP_HOST` / `SMTP_PORT` / `SMTP_FROM` | user-svc（OTP）、notify-svc（业务邮件） | `localhost` / `1025` / `noreply@ceramic.local` | 否 |
| `SMTP_USERNAME` / `SMTP_PASSWORD` | 同上 | 无 | 是 |
| `S3_ENDPOINT` / `S3_PUBLIC_ENDPOINT` / `S3_REGION` | product-svc、order-svc | `http://localhost:9000` / `https://s3.<domain>` / `us-east-1` | 否 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` / `S3_BUCKET_PREFIX` | 同上 | 无 / 无 / 空 | 是 / 是 / 否 |
| `CORS_ORIGINS` | gateway | 空（生产必须显式列表） | 否 |
| `SOURCING_QUOTE_WINDOW_HOURS` | sourcing-svc | `72` | 否 |
| `WS_MAX_CONNECTIONS` | notify-svc（单实例 WS 连接上限，N10） | `1000` | 否 |
| `SHUTDOWN_GRACE` | 全部 8 服务 | `25s` | 否 |
| `PAYMENT_HMAC_KEY` | payment-svc | 无，必填 | 是 |
| `CA_ROOT_KEY` | ca-svc | 无，必填（≥32B base64，AES-256-GCM 加密 CA 根私钥） | 是 |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | 全部 | `localhost:4318` | 否 |
| `ES_URL` / `ES_USERNAME` / `ES_PASSWORD` | gateway（+ Filebeat） | `http://localhost:9200` / 无 | 否 / 否 / 是 |
| `RATELIMIT_IP_RPS` / `RATELIMIT_ROLE_RPS_<ROLE>` | gateway | 见 GW3a / GW3b | 否 |
| `USER_SVC_ADDR` / `PRODUCT_SVC_ADDR` / `ORDER_SVC_ADDR` / `SOURCING_SVC_ADDR` / `NOTIFY_SVC_ADDR` | gateway（REST 反向代理与 SSR 取数目标，方案 §2.2） | `user-svc:8081` / `product-svc:8082` / `order-svc:8083` / `sourcing-svc:8084` / `notify-svc:8089` | 否 |
| `<下游>_SVC_GRPC_ADDR`（如 `PAYMENT_SVC_GRPC_ADDR` / `CA_SVC_GRPC_ADDR` / `PRODUCT_SVC_GRPC_ADDR` / `USER_SVC_GRPC_ADDR`） | 各 gRPC 调用方（order-svc / user-svc / notify-svc / gateway），见 §2.5 与 §4.7 连接管理 | `payment-svc:8085` 等；K8s 用 `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` | 否 |
| `DEFAULT_REGION_ID` | product-svc（未登录 / 无区域时的展示价区域，PR4） | `1` | 否 |
| `BOOTSTRAP_ADMIN_EMAIL` / `_PASSWORD` / `_NAME` / `_EMPLOYEE_NO` / `_REGION_ID` / `_COUNTRY` / `_LANGUAGE` | user-svc `cmd/seedadmin` 独立二进制（U18） | 无，7 项必填 | 是 |

### 指标与告警（GC52）

**既有指标（`pkg/` 已实现，直接复用）：** `ca_signature_verifications_total{result}`、`ca_crl_fallback_total`、`ca_certificates_issued_total` / `ca_certificates_revoked_total`、`grpc_circuit_breaker_state{target}`、`grpc_retry_attempts_total{method}`、`outbox_published_total` / `outbox_publish_errors_total{event_type}`、`outbox_pending_count`、`outbox_poll_duration_seconds`、`outbox_dead_letter_total` / `outbox_dead_letter_errors_total`、`kafka_dlq_total{topic}`、`refresh_token_reuse_total`、`user_ca_compensation_failure_total`。

| 新增指标 | 类型 | 标签 | 告警阈值 |
|---|---|---|---|
| `order_saga_compensation_failure_total` | Counter | `action` | > 0 → 告警（进"待人工处理"） |
| `payment_reopen_exhausted_total` | Counter | `payment_type` | > 0 → 告警 |
| `payment_succeeded_after_cancel_total` | Counter | — | > 0 → 告警（自动退款已触发） |
| `auth_revocation_check_unavailable_total` | Counter | — | > 0 持续 5min → 告警 |
| `sourcing_ranking_failed_total` | Counter | — | > 0 持续 10min → 告警 |
| `order_stuck_count` | Gauge | `status` | > 0 → 告警（`PENDING` 48h / `SOURCING` = 报价窗口 + 24h（默认 96h）/ `SOURCING_REVIEW` 24h / `SHIPPED` 30d；**Gauge 不用 `_total` 后缀**，避免被误套 `rate()`） |
| `upload_rejected_total` | Counter | `reason` | > 10 / 5min → 告警 |
| `upload_presign_rejected_total` | Counter | `reason` | > 10 / 5min → 告警（GC29a 预签名限流命中） |

**通用指标（全部服务）：** `http_request_duration_seconds`（Histogram，`method` / `path` / `status`）、`grpc_server_handled_total`（`method` / `code`）、`go_*` 运行时指标。

**抓取目标（8 个）：** 业务端口承载 `/metrics`——gateway `:8080`、user-svc `:8081`、product-svc `:8082`、order-svc `:8083`、sourcing-svc `:8084`、notify-svc `:8089`；独立 `METRICS_PORT`——payment-svc `:9085`、ca-svc `:9086`。**本地 compose 用 `configs/prometheus.yml` 静态抓取（单副本可行），K8s 用 `kubernetes_sd_configs`**（不引入 prometheus-operator；静态抓 ClusterIP 在多副本下会使 `rate()` 全错）。

---

## 二、模块依赖关系

### 2.1 同步依赖（gRPC 调用）

调用方 → 被调用方。超时/熔断/重试策略详见 §一 gRPC 弹性策略汇总表。

| 调用方 | → | 被调用方 | 调用接口 |
|--------|:-:|----------|----------|
| order-svc | → | payment-svc | `CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` |
| order-svc | → | product-svc（价格） | `GetProduct` / `GetProductPrice` |
| order-svc | → | product-svc（优惠券模块） | `ValidateCoupon`（只读）/ `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`（超时后幂等查询，PR18） |
| order-svc | → | ca-svc（合同模块） | `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`（审计 / 对账，非推进热路径） |
| user-svc | → | ca-svc（CA 模块） | `IssueCertificate` / `RevokeCertificate` |
| notify-svc | → | user-svc | `GetUser`（WS 连接时查 `sales_id`）/ `ListUserIDsByRole`（N21 解析 `target_roles`）/ `ListUsersByIDs`（N32 / N19 批量取邮箱 / 姓名 / 语言偏好） |
| order-svc | → | user-svc | `GetUser`（下单只读校验阶段查客户绑定 `sales_id`，CR2 ①；指派驻场监造前校验目标为 `inspector` 角色，OR15） |
| product-svc | → | user-svc | `GetUser`（PR15 发券前校验目标客户为本人绑定客户）+ `ListUserIDsByRole`（PR14 ③ 全量发券 / ①② `target_scope=region` 区域发券的 active 客户清单——可选 `region_id` 入参，U10；B2B 客户量级为数百，全量返回即可） |
| gateway | → | order/user/product/payment/sourcing-svc | `Get*Stats`（Dashboard 聚合，errgroup 并行） |

ca-svc 内部：合同模块 → CA 模块 `VerifySignature` 为**同进程本地调用**（不计 gRPC 跳数、不入弹性表）。

gRPC 调用链深度：gateway → order-svc → ca-svc（最深 2 跳，deadline 逐层传播）。

**sourcing-svc 无同步 gRPC 通信**（供应商副本由 Kafka `user.supplier.changed` / `user.supplier_tag.changed` 同步，manual 指定只从本地副本选 `status=active` 供应商）。

### 2.2 异步依赖（Kafka 事件）

发布方 → 消费方。Outbox = 使用 Outbox Worker 框架（pkg/outbox），直接 = 直接发布。

> **S# / SE# 编号口径（两套空间并存，务必区分）：** 方案 §七的事件编号为 **SE#**（SE1=`order.confirmed` … **SE13=`order.cancelled.notified`**；**SE4 为已删除事件的缺号，不存在**）；而 §4.6 sourcing-svc 的 `S1–S22` 是**本文件的需求编号**（S1=迁移、S2=生成寻源单、S3=发布 #7 …）。**本文件内一律使用需求编号；引用方案事件编号时强制带「方案」前缀**（如"方案 SE9"）；跨文档引用优先用事件名（如 `user.supplier.changed`）而非编号。

| 发布方 | 事件 | 消费方 | 发布方式 |
|--------|------|--------|----------|
| order-svc | `order.confirmed`（方案 SE1；payload 必携 `order_id` / `sales_id` / `categories`（L1 材质集合）/ `quality_standard` / `currency_code` / `total_amount` / **`items[]`（明细快照：`product_name` / `spec` / `qty`，S1 `sourcing_requests.items` 的唯一数据源；**快照在 CR3 落 `order_items`（含 `spec` 列，O1），事件在 OR6 发布时从该表读出**——`order.confirmed` 的发布时机是 CONFIRMED → SOURCING，不在 CR3 请求内）**） | sourcing-svc（自动生成寻源单） | Outbox |
| order-svc | `order.completed`（方案 SE7；payload 携 `order_id` / `product_ids` 列表 / **`target_user_ids`**（客户 + 绑定销售 + `supplier_id` 非空时的选定供应商，由 order-svc 解析，供 notify-svc 推 #19，GC18 / N18 / N32——与 `order.cancelled.notified` 同口径，不得只发 `product_ids`）/ **`customer_id` 与 `region_id`**（供 product-svc PR14 ② 行为发券按 `target_scope=region\|customers` 定向到完成订单的客户，避免退化为全量广播）） | product-svc（行为发券）、notify-svc（#19） | Outbox |
| order-svc | `order.cancelled`（方案 SE8） | sourcing-svc（中止竞价 → #33；**无对应寻源单 → 幂等忽略**，S17）。**notify-svc 不消费本事件** | Outbox |
| order-svc | `order.cancelled.notified`（方案 SE13） | notify-svc（#30） | Outbox |
| order-svc | `order.qc.recorded`（#13；携 `result=passed\|failed` 与 `rework_reason`） | notify-svc | Outbox |
| order-svc | `order.deposit.paid`（#4 定金支付成功）/ `contract.signed`（#6 合同已签章）/ `order.production.started`（#11 生产单已下发）/ `order.progress.updated`（#12 生产进度更新）/ `order.bl.generated`（#16 提单已生成）/ `order.shipped`（#17 订单已出运）——**#19 = `order.completed`、#30 = `order.cancelled.notified`，见上方具名行，本行不另发独立事件** | notify-svc | Outbox |
| sourcing-svc | `sourcing.review.started`（方案 SE2；**payload 必携 `order_id`**——topic 按 `sourcing_id` 分区、不含订单维度，order-svc 据此映射回订单，与 SE3 同口径；取自 `sourcing_requests.order_id`，S1 / S15 / EV1） | order-svc（推进 SOURCING_REVIEW）、notify-svc（独立 consumer group 推 #22） | Outbox |
| sourcing-svc | `sourcing.supplier.selected`（方案 SE3；payload 必显式携 `order_id`——topic 按 `sourcing_id` 分区，不含订单维度——以及中标报价的 **`quote_lead_days`**，供 order-svc 落 `orders.supplier_lead_days`，OR11 / SP16 的"交期"唯一数据源；**不携报价金额**，避免与 OR11 的供应商视角金额裁剪冲突） | order-svc（推进 SUPPLIER_SELECTED，同事务写 `supplier_id`）、notify-svc（#10） | Outbox |
| sourcing-svc | `sourcing.published`（#7 采购需求已发布）/ `sourcing.quote.deadline`（#8 报价即将截止）/ `sourcing.cancelled`（#33 竞价中止）——**#22 = `sourcing.review.started`、#10 = `sourcing.supplier.selected`，见上方具名行，本行不另发独立事件** | notify-svc | Outbox |
| user-svc | `user.name.changed`（方案 SE5） | —（不消费，用户改名审计账；订单冗余 `customer_name` / `sales_name` 为下单快照，不回写） | Outbox |
| user-svc | `user.supplier_tag.changed`（方案 SE6） | sourcing-svc（能力标签副本全量覆盖） | Outbox |
| user-svc | `user.supplier.changed`（方案 SE9；`{supplier_id, name, status, tags[], full_snapshot}`） | sourcing-svc（主数据副本全量覆盖） | Outbox |
| user-svc | `user.supplier_registration.submitted`（#31；`{supplier_id, email, name, target_user_ids}`） | notify-svc（#31 供应商注册待审核 → 全部 admin / senior_admin，U20） | Outbox |
| user-svc | `user.supplier_review.completed`（#32；`{supplier_id, result, target_user_ids}`） | notify-svc（#32 审核结果 → 供应商本人，U20） | Outbox |
| payment-svc | `payment.succeeded`（方案 SE10）/ `payment.closed`（方案 SE11）/ `payment.refunded`（方案 SE12） | order-svc | 直接（**事件仅作加速器**：丢失/延迟由 order-svc 查单兜底推进补偿，见 OR4；payment-svc 为纯 gRPC 服务，不引入 Outbox） |
| product-svc（优惠券模块） | `coupon.expiring`（#25 到期提醒）/ `coupon.issued`（#26 新券发放） | notify-svc | 直接 |
| ca-svc | **不发布任何 Kafka 事件**（不接 Kafka；#6 签章完成由 order-svc 发布） | — | — |

**副本一致性兜底：** user-svc 每日 00:00 发布一次 `full_snapshot=true` 的 `user.supplier.changed`，sourcing-svc 消费后全量覆盖本地供应商副本（口径见 U22 / S22）。

**事件命名契约：** 上表的 dot.case 事件名即跨服务契约（Outbox 表内 PascalCase 与之映射，OB2），发布方与消费方一律以具名事件为准，**不得为汇总行内的通知再起别名或另发独立事件**——#13 / #19 / #22 / #30 已分别由 `order.qc.recorded` / `order.completed` / `sourcing.review.started` / `order.cancelled.notified` 承载，重复发布会让 notify-svc 因 `event_id` 不同而突破 N32 的 `{event_id, target_user_id}` 幂等，产生重复 inbox。

**notify-svc 是纯消费方**：经 Kafka 接收 **18 条**通知事件（矩阵 19 条中 #1 在线询盘为 WS 直传，不经 Kafka；新增 #31 / #32 来自 `user-events`），自身不发布任何 Kafka 事件。

### 2.3 共享包依赖

| 共享包 | 依赖 | 被依赖方 |
|--------|------|----------|
| pkg/logger | 无（最先实现） | 全部 8 服务 + 其他 pkg |
| pkg/config | logger | 全部 8 服务 |
| pkg/apperr | 无内部 pkg 依赖（OTel SDK + 标准库） | 全部 8 服务 |
| pkg/health | logger | 全部 8 服务 |
| pkg/jwtx | 无外部 pkg 依赖 | **全部 8 服务**——gateway 与 notify-svc 验签入站 token，6 个业务服务端按方案 §13.17 自行验签作为 `RequireRole` 的唯一依据（M4） |
| pkg/grpcx | logger、apperr | order-svc、user-svc、ca-svc、notify-svc、gateway（全部 gRPC 调用方与被调方） |
| pkg/db | config、logger | 6 个 MySQL 服务（notify-svc 用 MongoDB） |
| pkg/middleware | jwtx、logger、apperr | gateway（限流）+ 6 个 REST 服务（`JWTAuth` / `RequireRole` / `PagingQuery`） |
| pkg/locale | 无（纯数据词汇包） | user-svc（model 层别名转发；国家/区域/语言校验单一事实源，后续服务如需同款校验直接依赖） |
| pkg/testutil | logger | 各服务测试代码（gin 测试上下文 + zap observer 审计断言） |
| pkg/outbox | logger、config、db | order-svc、user-svc、sourcing-svc（product-svc 与 payment-svc 直接发布，不用 Outbox） |
| proto/ | 无代码依赖 | 全部 gRPC 服务 |

### 2.4 构建顺序

基于以上依赖，模块构建顺序为：

```
Phase 1: pkg/ 共享包
  logger → config + apperr + locale（并行，零内部依赖）
        → health/jwtx/grpcx/db/otelx（可并行）→ middleware + outbox（并行）→ testutil → proto/

Phase 2: 无外部依赖的核心服务
  ca-svc（零服务依赖，最先完成）
  user-svc（→ ca-svc gRPC，注册时 Saga 编排，集成测试需 ca-svc 先行）/ product-svc（可并行）

Phase 3: 有服务间依赖的业务服务
  payment-svc → ca-svc（合同模块）→ sourcing-svc
  order-svc 最后（编排 payment / ca / product 三个下游）

Phase 4: 通信层
  notify-svc（消费全部 Kafka 事件）
  gateway（路由到全部服务 + Dashboard 聚合）

Phase 5: 前端（依赖 gateway + notify-svc WebSocket）
```

### 2.5 服务间 gRPC 调用方标识（声明式，非认证）

服务间 gRPC 调用一律经 `pkg/grpcx` 的 `ServiceAuthInterceptor`（被调方校验调用方白名单）与 `CallerServiceClientInterceptor`（调用方注入身份）实现调用方标识与白名单校验（声明式，非密码学认证）。**无"先平面信任、后续补标识"的过渡阶段**——各服务在自身实现阶段即接入拦截器（§4.1–§4.7 各服务节的白名单为本条权威口径）。

**Metadata 约定：** 调用方注入 `x-caller-service`（常量 `grpcx.MDKeyCallerService`），被调方校验白名单。拦截器实现参见 `pkg/grpcx/auth.go`。

| 服务（被调方） | 白名单 | 服务（调用方） | metadata 注入 |
|---------------|--------|---------------|--------------|
| ca-svc | order-svc, user-svc | user-svc → ca-svc（证书） | `CallerServiceClientInterceptor("user-svc")` |
| | | order-svc → ca-svc（合同） | `CallerServiceClientInterceptor("order-svc")` |
| payment-svc | order-svc, gateway | order-svc → payment-svc | `CallerServiceClientInterceptor("order-svc")` |
| | | gateway → payment-svc | `CallerServiceClientInterceptor("gateway")` |
| user-svc | notify-svc, order-svc, gateway, product-svc | notify-svc → user-svc | `CallerServiceClientInterceptor("notify-svc")` |
| | | order-svc → user-svc（CR2 ① `GetUser`；OR15 inspector 角色校验） | `CallerServiceClientInterceptor("order-svc")` |
| | | product-svc → user-svc（PR15 ① 目标客户绑定关系校验；PR14 ③ 全量发券客户清单） | `CallerServiceClientInterceptor("product-svc")` |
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
|---|------|
| L1 | `New(opts ...WithOption) (func(), error)` functional options 模式初始化 |
| L2 | `WithMode("development"\|"production")` — dev=console(彩色)+JSON 文件，prod=仅 JSON 文件 |
| L3 | `WithServiceName(string)` — 注入 `"service"` 字段到每条日志 |
| L4 | `WithLogDir(string)` — 日志文件目录，默认 `./logs` |
| L5 | `WithLevel("debug"\|"info"\|"warn"\|"error")` — 独立于 mode |
| L6 | `WithRotation(maxSizeMB, maxBackups, maxAgeDays)` — lumberjack 轮转，默认(100,10,30) |
| L7 | 双输出（dev）：stderr console + 文件 JSON（ndjson）；prod 仅文件 |
| L8 | `L()` / `S()` 全局单例访问 |
| L9 | `MustNew(opts ...WithOption) func()` — panic-on-error 便捷包装 |
| L10 | `NewFromEnv()` 从环境变量读取配置，委托给 `New()` |
| L11 | cleanup 函数用 `sync.Once` 包装 `Sync()`，多次调用不 panic |
| L12 | `LFromContext(ctx) *zap.Logger` — 自动提取 W3C trace_id/span_id 注入 logger（实际函数名 LFromContext，与实现一致） |
| L13 | `LFromContext` 优雅降级：无有效 span 上下文（含 nil ctx）返回 base logger 不 panic；logger 未初始化时 panic（须先 `MustNew`） |
| L14 | `Audit(l, userID, action, resource, result)` — Info 级别（l 为 logger，常取 `LFromContext(ctx)`，与实现一致） |
| L15 | `AuditFailure(l, userID, action, resource, result)` — Warn 级别 |
| L16 | `AuditWithFields(l, userID, action, resource, result, fields ...zap.Field)` |
| L17 | 审计字段名强制一致：`user_id`/`action`/`resource`/`result` |

日志每行合法 JSON（ndjson 供 Filebeat）。不用 `zap.NewDevelopment()`/`NewProduction()`，手动构建 core。无效 mode/level 返回 error。options 结构体不导出。

### 3.2 pkg/config — 统一配置

| # | 需求 |
|---|------|
| C1 | `Load(".env")` 加载 .env 文件 |
| C2 | `AutomaticEnv()` 自动绑定环境变量 |
| C3 | 环境变量覆盖 .env 文件值（支持 K8s Secret/ConfigMap 注入） |
| C4 | `Validate(keys []string)` 缺失关键配置项时启动失败（fail-fast） |
| C5 | `BaseConfig` 结构体含 DB/Redis/Kafka/JWT 等共享基础配置 |
| C6 | `UnmarshalBaseConfig()` 将 viper 解析为结构体 |
| C7 | S3/RustFS 配置项：`S3_ENDPOINT`/`S3_ACCESS_KEY`/`S3_SECRET_KEY`/`S3_BUCKET_PREFIX` |

### 3.3 pkg/apperr — 统一错误码

| # | 需求 |
|---|------|
| E1 | `AppError` 结构体：`Code int` / `Message string` / `HTTPStatus int` |
| E2 | 客户端错误码段 **40000-49999（4xxxx）**：`ErrInvalidParam=40001` / `ErrRateLimitExceeded=42900`（HTTP 429，登录/改密锁定与限流共用，U5/U6/CL64）等 |
| E3 | 服务端错误码段 50000-50999：`ErrInternal=50000` / `ErrServiceUnavailable=50300`（上游依赖故障/fail-closed 拒绝，如改密吊销失败、员工创建落库失败）/ `ErrStatusGatewayTimeout=50400` |
| E4 | `HTTPStatus(code) int` 错误码 → HTTP 状态映射：4xxxx→4xx / 5xxxx→5xx，其中 **`ErrServiceUnavailable`(50300)→503**、**`ErrStatusGatewayTimeout`(50400)→504**、限流→429。**503 与 504 必须独立成码**，不可笼统兜成 500 |
| E5 | `ErrorResponse`：`Code`/`Message`/`TraceID`（含 `json` tag），提供 `NewErrorResponse(appErr, traceID)` 构造函数；序列化使用 `json.Marshal` |
| E6 | `TraceIDFromCtx(ctx) string` 从 OTel span context 提取 trace_id |
| E7 | gRPC 错误码映射完整实现方案 §13.2 映射表：须覆盖 `FailedPrecondition` / `Aborted`→409、`ResourceExhausted`→429、`Unavailable`→503、`DeadlineExceeded`→504、`Unimplemented`→501 |
| E8 | `IsTransient(err) bool` — Unavailable/DeadlineExceeded/ResourceExhausted/Aborted |
| E9 | **未列 code 兜底（GC2 的落地）：** 未登记的 code 一律落 `ErrInternal`(50000) → HTTP 500，并输出 **WARN 审计**（带原始 error 与 `trace_id`）——避免新增错误码漏配时静默 500 无痕、或误配成 2xx |

### 3.4 pkg/health — 健康检查端点

| # | 需求 |
|---|------|
| H1 | `HealthHandler()` — `GET /health` 返回 `{"status":"ok"}` + 200，不做依赖检查 |
| H2 | `ReadyHandler(deps ...NamedChecker)` — 全部通过返回 `{"status":"ready"}` + 200 |
| H3 | 任一 Checker 失败返回 `{"status":"not ready","errors":[...]}` + 503 |
| H4 | `NamedChecker` 接口：`Name() string` + `Check(ctx context.Context) error`（Name 供失败日志定位依赖），每 Checker 超时 2s |
| H5 | 内置 Checker：MySQLChecker / RedisChecker / KafkaChecker |
| H6 | `RegisterGRPCHealth(server *grpc.Server, checkers ...NamedChecker) (*health.Server, func())` — 为 gRPC 服务注册 gRPC Health Checking Protocol。传入 checkers 时启动后台协程**每 5s 轮询**，任一失败置整体状态 NOT_SERVING、全部恢复切回 SERVING，**启动时立即首检**；返回的 cleanup 阻塞等待轮询协程退出（由装配层在进程退出前 defer，不得在装配函数内 defer）；不传 checkers 时 cleanup 为空操作 |

### 3.5 pkg/jwtx — JWT 工具

| # | 需求 |
|---|------|
| J0 | **JWT_SECRET 注入约定**：所有服务从 `viper.GetString("jwt.secret")` 读取密钥；`pkg/jwtx` 所有函数接收 `secret string` 参数，不持有全局状态、不读环境变量；禁止调用方传入字面量 |
| J1 | `GenerateAccessToken(userID, role, secret)` — HS256，15 分钟 |
| J2 | `ValidateAccessToken(tokenString, secret)` — 返回 Claims 或区分过期/签名无效/格式错误 |
| J3 | `GenerateRefreshToken() (string, error)` — **不透明随机串**（32B `crypto/rand` → base64url），7 天；**不是 JWT、不经 `JWT_SECRET` 签发**（GC35）。服务端只存 `SHA-256(token)` 哈希，校验即对提交串求哈希后读 key，不存在即拒绝 |
| J4 | `HashRefreshToken(token string) string` — 返回 `SHA-256(token)` hex，**直接作为 Redis key 后缀**（GC35 / GC36）；无 `ValidateRefreshToken`（不透明串无签可验） |
| J5 | `UserIDFromToken()` / `RoleFromToken()` 便捷提取 |
| J6 | `JWTAuthMiddleware(secret) gin.HandlerFunc` — Bearer token 验证，失败返回 401 |
| J7 | 验证通过后设 `user_id` 和 `role` 到 Gin context |
| J8 | Refresh token rotation：每次刷新签发新 token，旧条目状态由 `active` 翻转为 `used` + `used_at`，**保留至原 TTL 到期、不得提前删除**（GC36）。服务端只存 `SHA-256(token)` 哈希，禁止明文 |
| J9 | **复用检测（修正：窗口内不得新发）：** 收到状态为 `used` 的 token 时——**60s 内**视为同一设备的重试/并发刷新，**返回该条目 `replaced_by` 所指向的已签发 token（同一条，不新发）**，不计异常；**超过 60s** → 判定为凭据泄露，WARN + `refresh_token_reuse_total` 递增，处置见 J10。`replaced_by` 缺失（脏数据）时降级为窗口内正常 rotation 新发 + WARN + 审计，不得直接判泄露。存储为 `user:refresh:{user_id}:{token_hash}` Hash（字段 `status` / `rotated_from` / `replaced_by` / `payload` / `created_at` / `used_at`，TTL 7d，GC17 / GC35）+ `user:refresh_idx:{user_id}` Set（TTL 随 SADD 刷新至与最新条目同寿命，GC17），**支持多设备同时在线**（N11） |
| J10 | **异常吊销：首次判定复用即吊销该用户全部 refresh token + 告警**（不设累计阈值）。吊销经 `user:refresh_idx:{user_id}` Set 枚举后批量删除 Hash 键；Set 异常缺失时以 `SCAN user:refresh:{user_id}:*` 兜底枚举 |
| J11 | WebSocket 认证共享：notify-svc 使用同一对称密钥验签（握手实现见 notify-svc N2，校验口径同 M4，不另建一套） |
| J12 | **access token 全量契约（GC34 的落地）：** 固定 **HS256**、**拒绝 `alg` 非 HS256**（含 `none`）；claims `sub`(user_id) / `role` / `region_id` / `token_type` / `iat` / `exp` / `nbf` / `iss=ceramic-trade` / `aud=ceramic-trade-web` **逐项校验**（`region_id` 为用户所属区域，服务端计价的区域来源分两处（**非单值来源**）——**浏览态**（PR4 / PR9 REST）取 JWT `region_id` claim、**下单复核**（CR2）由 order-svc 取 `GetUser` 权威 `region_id`；二者因区域变更触发 `RevokeAll`（U18 / U19）而收敛，短暂不一致时表现为 `price_mismatch` 阻断下单而非错价；区域变更须 `RevokeAll`，U18 / U19）；access 15min。**双密钥轮换：** `JWT_SECRET` + `JWT_SECRET_PREV` + `kid` 头（当前 `k1` / 前驱 `k0`），**签发只用当前、验签先当前后 prev**，`prev` 保留 ≥15min（覆盖 access 寿命，避免轮换即全量强制重新登录）；`JWT_SECRET` ≥32B base64 经 Secret 注入（J0） |
| J13 | **refresh token 的密文封装（GC35 的落地；J9「窗口内返回同一 token」的前提）：** 当前**有效条目**（`status=active`）额外以 **AES-256-GCM** 持有该 token 的密文；密钥由 `JWT_SECRET` 经 **HKDF-SHA256** 派生，**必须使用独立 info / salt 域，不得与 JWT 签名、`PAYMENT_HMAC_KEY`、`CA_ROOT_KEY` 等其他密钥用途复用**；rotation 时密文迁移至新条目并**立即从被替换条目摘除**（`used` 条目不保留）；`RevokeAll` 时随 Hash 键一并删除。密文属凭据材料，**禁止入日志**（GC46 脱敏清单）。Redis 键结构见 GC17 附表 A |

> **多副本一致性：** J8 / J9 / J10 的判定与处置**全部基于 Redis 共享状态**（`user:refresh*` / `user:refresh_idx:*` / `user:revoked_at:*`），不依赖进程内计数，K8s 多副本下天然一致；实现时不得退化为本地缓存或本地计数。Redis 的键结构、TTL、枚举与 `RevokeAll` 落地见 **user-svc U24** 与 **GC17 附表 A**。

### 3.6 pkg/grpcx — gRPC 拦截器

| # | 需求 |
|---|------|
| G1 | `TimeoutInterceptor(defaultTimeout)` — 默认 3s，关键操作（支付/签章）5s |
| G2 | 嵌套 deadline 传播：已有 deadline 取 `min(existing, configured)` |
| G3 | `NewCircuitBreaker(failThreshold, openDuration)` — 连续 5 次失败 → 熔断 30s |
| G4 | 熔断状态机：Closed → Open → HalfOpen → Closed/Open |
| G5 | 每个下游独立熔断器实例 |
| G6 | 熔断仅计入瞬态错误（Unavailable/DeadlineExceeded/ResourceExhausted/Aborted） |
| G7 | 不计入：InvalidArgument/NotFound/PermissionDenied/FailedPrecondition |
| G8 | `RetryInterceptor(maxRetries)` — 最多 2 次重试，仅幂等操作 |
| G9 | 支付/核销不重试；超时后通过幂等键查询结果 |
| G10 | 重试间隔 100ms ± 50ms 随机抖动（防 thundering herd），每次前检查 ctx |
| G11 | `ChainUnaryClient(...)` 洋葱模型：**Timeout(外) → Retry(中) → CircuitBreaker(内)**，连续计数 |
| G12 | `WithRetryable(ctx)` 标记可重试；未标记的调用不被重试 |

### 3.7 pkg/db — 数据库轻量封装

| # | 需求 |
|---|------|
| D1 | `NewMySQL(dsn) (*sql.DB, error)` — 连接池：MaxOpen(25)/MaxIdle(5)/ConnMaxLifetime(5min)/ConnMaxIdleTime(1min) + ping |
| D2 | `ScanRows(rows, dest)` — 列名→结构体字段映射，dest 为 `*[]*Struct` |
| D3 | 无匹配列的 tag 跳过不报错；无对应列保持零值 |
| D4 | 仅平铺列→平铺 struct，不支持嵌套/关联。不引入 ORM |
| D5 🆕 | `Paginate(page, pageSize int) (limit, offset int, error)` — 分页参数标准化：默认 pageSize=20，最大 100，超限返回 error（400）。**本条为 GC23 分页数值的实现权威源**。响应须含 `total`/`page`/`page_size`（调用方负责 COUNT 查询获取 total） |
| D6 🆕 | `InClause(prefix string, values []any) (query string, args []any, err error)` — IN 子句展开，自动生成 `?` 占位符并拼接 args。空 values 返回 error |
| D7 🆕 | `InsertRow[T any](ctx context.Context, exec Execer, table string, src *T) (sql.Result, error)` — 基于 `db:` tag 反射生成 `INSERT`；`Execer` 接口（`ExecContext`）由 `*sql.DB` 与 `*sql.Tx` 共同实现。**零值字段（0 / "" / false / nil 指针 / 零值 time.Time）跳过不写入**，交由数据库默认值填充；NOT NULL 且无默认值的列调用方必须显式赋非零值 |
| D8 🆕 | `WithTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error` — 事务辅助：自动 Begin/Commit/Rollback，fn 返回 nil 才 Commit，否则 Rollback 并传播 error。panic 时仍 Rollback |
| D9 🆕 | `UpdateWithVersion(ctx context.Context, db *sql.DB, opt UpdateVersionOpt, args ...any) (bool, error)` — 乐观锁更新：`UpdateVersionOpt{Table, Set, Where, Version}` 显式组装 SQL，自动注入 `SET version = version + 1` 和 `AND version = ?`。`RowsAffected==0` 返回 `(false, nil)`（版本冲突，非错误） |

### 3.8 pkg/middleware — HTTP 中间件

| # | 需求 |
|---|------|
| M1 | 令牌桶 IP 限流：每 IP 速率可配置（默认 10 req/s，`RATELIMIT_IP_RPS`），超限 429。**「IP」取 gateway 覆盖后的 `X-Forwarded-For` 首段（GW2 口径），不得取 `RemoteAddr`**——gateway 位于 Ingress 之后，`RemoteAddr` 为 Ingress Controller Pod IP，会把全站流量算进同一个桶 |
| M2 | 令牌桶角色限流：按 JWT role 不同速率（`RATELIMIT_ROLE_RPS_<ROLE>`） |
| M3 | `RateLimitMiddleware()` Gin handler |
| M4 🆕 | `JWTAuth(secret)` Gin 中间件（REST 身份中间件，**各服务共用**，落地方案 §13.17 身份来源口径）：从 `Authorization: Bearer <access token>` 取 token，用 `pkg/jwtx.ValidateAccessToken` **自行验签**，提取 `user_id`/`role` 写入 gin.Context，失败 → 401；顺带校验 Redis `user:revoked_at:{user_id}`（`token.iat < revoked_at` → 401；Redis 不可用时降级为仅校验 `exp` + WARN + `auth_revocation_check_unavailable_total` 递增，方案 §13.5）。**本条为 GC37 校验侧的权威源**——notify-svc 的 WS 握手（N2）与 6 个 REST 服务共用同一口径，不得各写一套。**gateway 注入的 `X-User-ID`/`X-User-Role` 一律不参与鉴权**，仅供日志与链路标注（GW1）。开发模式（`LOG_MODE=development`）首请求 WARN 提示共享对称密钥模型。secret 一律从 `viper.GetString("jwt.secret")` 读取（J0），禁止字面量 |
| M5 🆕 | `RequireRole(roles ...string)` 角色门禁：ctx 中角色不在允许列表 → 403；允许列表由各服务 router 路由注册处按端点声明（AD2/AD63），入参用 `jwtx.Role*`/model 角色常量。**内置唯一包含关系（GC54）：入参含 `admin` 时自动把 `senior_admin` 追加进允许集**，路由处不必逐个补写；其余角色不做任何隐式扩展 |
| M6 🆕 | `CtxUserID`/`CtxUserRole` 从 gin.Context 取认证身份；`PagingQuery` 结构（`page`/`page_size` form tag，binding `max=100` 拦截）为统一分页入参（GC23 的实现权威源），各服务列表查询结构内嵌之，避免分页校验规则多处复制 |

### 3.9 proto/ — Proto 定义 + buf 配置

| # | 需求 |
|---|------|
| P1 | `proto/buf.yaml` — lint + breaking change 检测 |
| P2 | `proto/buf.gen.yaml` — Go 代码生成到 `proto/gen/go/`（.gitignore） |
| P3 | `proto/common/v1/` — 共享消息：Pagination / Money / Address / TimeRange |
| P4 | 各服务 proto 目录：`common/v1/`、`user/v1/`、`product/v1/`（含优惠券服务）、`order/v1/`、`payment/v1/`、`ca/v1/`（含合同模块）、`sourcing/v1/`、`notify/v1/`——**共 8 个，与 8 服务一一对应**。现存 `coupon/v1/`（并入 product）、`contract/v1/`（并入 ca）、`review/v1/`（服务已删）三个目录与对应 `proto/gen/go/` 产物待清理 |
| P5 | gRPC package 命名：`ceramic_trade.<service>.v1` |
| P6 | `make proto` 一键生成 |
| P7 | gRPC 文档：`protoc-gen-doc` 生成 Markdown/HTML，CI 自动产出 |
| P8 | REST API 文档：swaggo/swag 注解（OpenAPI 3.0），Swagger UI 挂载 gateway `/api/docs` |
| P9 | 废弃接口 `Deprecation: true` + `Sunset: <date>`，旧版本保留 30 天 |

### 3.10 pkg/outbox — Outbox Worker 框架

| # | 需求 |
|---|------|
| OB1 | 通用 Worker 框架封装在 `pkg/outbox`，**3 个服务**（order / user / sourcing-svc）共用，各服务仅实现事件序列化接口和表名配置 |
| OB2 | Outbox 表：`id`/`aggregate_id`/`event_type`(PascalCase)/`payload`(JSON)/`delivery_attempts`(默认 0, 上限 10)/`trace_context`(TEXT, W3C JSON)/`created_at`/`published_at`(nullable) |
| OB3 | 轮询：Worker 周期读取未发布记录（`published_at IS NULL`），多副本并发采用 `SELECT ... FOR UPDATE SKIP LOCKED`（每批 100 行），**不依赖 leader 选举**；间隔和批量大小通过配置注入 |
| OB4 | Kafka 投递：发布到对应 topic，注入 W3C `traceparent`/`tracestate` 消息头 |
| OB5 | 失败重试：`delivery_attempts` 递增 + 指数退避（`BaseRetryDelay` 1s → `MaxRetryDelay` 30s），耗尽（10 次）移入 `outbox_dead_letter` 表 |
| OB6 | 死信：移入后 `outbox_dead_letter_total` 递增，Grafana 告警；死信行在管理后台"待人工处理"可见，支持人工重放 |
| OB7 | **Kafka 消费端通用模式（本条为全项目权威源，GC16 只留指针）：** 由框架提供 MySQL 版实现（`processed_events` 表幂等去重 + 应用层重试 + `consumer_dead_letter` 库表死信 + 手动 commit），各服务只注册 handler，不各自复制一套；notify-svc 在自身 `internal/` 中实现 MongoDB 等效版本（差异：集合替代表、`event_id` 唯一索引替代 UNIQUE 列，N37）。**notify-svc 是本规则的唯一 MongoDB 差异实现** |
| OB8 | 不使用 Outbox 的服务：**payment-svc**（事件仅作加速器，丢失由 order-svc 查单兜底）与 **product-svc**（优惠券通知 #25/#26）——直接发布 |
| OB9 | **已发布行清理：** `published_at IS NOT NULL` 的行**保留 7 天后删除**（与 Kafka topic 保留期对齐），由各服务 worker 每轮顺带批量 `DELETE ... WHERE published_at < NOW() - INTERVAL 7 DAY LIMIT N`（幂等、无需 leader 选举）；`outbox_dead_letter` 表**不自动清理** |

`event_type` 命名双轨制：表内 PascalCase（`OrderConfirmed`），Kafka dot.case（`order.confirmed`），Worker 内映射。**ca-svc 有 MySQL 但不参与 Kafka，不涉及 Outbox。**

### 3.11 Makefile + CI 骨架

| # | 需求 |
|---|------|
| CI1 | `make migrate-up`/`migrate-down`/`docker-build`/`docker-push`/`dev-up`/`dead-letter-replay`。迁移分批与就绪门见 DP3（方案 §13.10） |
| CI2 | `.github/workflows/ci.yml`：checkout → lint(golangci-lint+proto lint) → test(`go test -race -cover`) → docker build → push GHCR |
| CI3 | 测试分层：单元测试(每次 commit)、集成测试(testcontainers-go, PR)、契约测试(proto lint, PR)、E2E(合并 main 前) |
| CI4 | 镜像仓库：`ghcr.io/ceramic-trade/<service>`，后缀与服务目录名一致 |

### 3.12 docker-compose.infra.yml — 基础设施（已完成）

### 3.13 pkg/locale — 区域/国家/语言词汇单一事实源（已实现）

| # | 需求 |
|---|------|
| LO1 | `region.go`：固定 9 区域（ID 1-9 ↔ 英文名），`ValidRegionID(int8)` / `ValidRegionIDInt(int)`（int 版防截断绕过）/ `RegionName(id int8) (string, error)` |
| LO2 | `country.go`：ISO 3166-1 alpha-2 全量 249 国家码白名单，`ValidCountry(code)` |
| LO3 | `language.go`：固定 13 语言白名单（zh/en/es/de/ru/hi/fr/id/pt/ja/it/bn/ar）+ `Language*` 常量，`ValidLanguage(lang)` |
| LO4 | 消费方约定：user-svc model 层以**别名转发**（`model.ValidCountry`/`ValidLanguage`/`ValidRegionID`/`RegionName` 均一行转发 `pkg/locale`），服务内不复制词汇表；后续服务需要同款校验时直接依赖 `pkg/locale`，不在各自 model 重建。**例外（登记在案）：** `requirements-frontend.md` CL1a / CL63 的区域 / 国家 / 语言静态列表为前端第二副本（无后端列表接口），词汇变更时须两处同步；本条约束仍适用于全部后端服务 |

零内部依赖的纯数据词汇包（无 I/O），作为 U1 regions 种子、U2 注册校验、U8 语言匹配、proto User.region 名称映射的同源词汇表。

### 3.14 pkg/testutil — 跨服务测试辅助（已实现）

纯技术测试 helper（零领域知识）：`JSONContext`/`QueryContext` 构造测试 `gin.Context`、`ObserverLogger` 供审计 / WARN 日志断言。各服务测试不得复制这些样板；与存储结构耦合的 helper（sqlmock / redis）留在服务内。

### 3.15 pkg/otelx — 链路追踪（方案 §1.4 / §11.2）

| # | 需求 |
|---|------|
| OT1 | `Init(ctx, serviceName, endpoint)` — 初始化 OTel SDK（`OTEL_EXPORTER_OTLP_ENDPOINT`，默认 `localhost:4318`），返回 shutdown 函数；**失败不阻断服务启动**（WARN + 降级为 noop tracer，可观测性不得成为可用性依赖） |
| OT2 | 传播器固定 **W3C TraceContext**（`traceparent` / `tracestate`），覆盖 **HTTP（gateway / REST）+ gRPC + Kafka** 三类载体 |
| OT3 | gRPC 与 HTTP 的 server/client 拦截器统一注入与提取 span context；与 `pkg/grpcx` 拦截器链整合（由装配层挂载，不重复实现） |
| OT4 | **Kafka 载体**：发布端在消息头注入 `traceparent` / `tracestate`（Outbox worker 投递时注入，EV6 / OB4）；消费端提取并恢复为 parent span |
| OT5 | `TraceID(ctx) string` — 供 `pkg/apperr`（E6）与 `pkg/logger`（L12）提取 trace_id，**三处口径必须一致** |
| OT6 | 导出目标为 Jaeger Collector（OTLP/HTTP）；MVP 全量采样，`ENV=prod` 可按比例降采样 |

---

## 四、业务服务

### 4.1 user-svc — 用户与权限（:8081）

| # | 需求 |
|---|------|
| U1 | 数据库迁移：users / **regions** / supplier_tags / outbox / outbox_dead_letter 表（**不设 roles/user_roles 表**：单角色模型，users 直存 `role VARCHAR(32) NOT NULL`，固定 6 角色由 model.Role* 常量 + ValidRole 白名单校验承载；**建 regions 表（9 行种子）**：user-svc 为区域定义权威源，users.region_id 引用 regions.id；product-svc 不建 regions 表）。users 表含证书冗余字段 `cert_id` / `cert_status`(`active`/`revoked`,NULL=未签发）/ `cert_issued_at`（管理后台证书列表的权威查询源，GC20 禁止跨库查 ca_db）；另含 `language VARCHAR(8) NOT NULL`（必填无默认值，见 U8）、`country CHAR(2)`（ISO 3166-1 alpha-2）、`employee_no VARCHAR(32)`（员工工号 UNIQUE，仅员工持有，客户/供应商为 NULL）、`sales_bound_at DATETIME NULL`（销售绑定时间，U3 / U8 / U17 写入；U8 业绩因子"近 90 天新绑定客户数"的聚合依据，缺失则业绩因子无数据源）、`must_change_password TINYINT(1)`（仅员工适用）、`status ENUM('pending_review','active','disabled') NOT NULL DEFAULT 'active'`（`pending_review` = 供应商自助注册待审核态，U2 / U20；`disabled` 亦为审核拒绝终态） |
| U2 | 注册：邮箱 OTP 验证码——先调 `POST /api/v1/auth/otp/send`（入参 email，6 位 OTP TTL 5min，**Redis 两道独立闸门**（键见 GC17 附表 A）：① **冷却 60s/次**——`SET NX EX 60` 单命令原子、顺带挡并发重复发送；② **每日 10 次**（自然日计数、跨零点重置）——`INCR` + 首次 `EXPIREAT 次日零点` 须在同一 Lua 内完成。**两者不可合并为单 key**——窗口语义不同（滚动 60s vs 自然日），合并会让跨零点的 60s 冷却失效，且读-判-写不原子会双发；任一触发均 429（`ErrRateLimitExceeded`），`message` 区分"请稍后再试"与"今日发送次数已用完"；**发送成功返回 204 不返码**（验证码仅经邮件送达）；**已注册邮箱同样返回 204，但不发注册 OTP，改发"账号已存在"提示邮件（防枚举口径见方案 §3.1）**；**无独立公开 OTP 验证端点**——验证码由注册请求的必填 `code` 字段在注册流程内核验（验证失败不作废，同一 OTP 最多 3 次验证失败后作废），**公开注册接受 customer 与 supplier 两个角色**（`POST /api/v1/auth/register` 的 `role` 字段白名单 `customer|supplier`，缺省 customer；**供应商走与客户完全相同的注册流程**——OTP / 公钥 + PoP / CA 签发 / 字段校验同口径；**4 个内部员工角色一律 400**）；**角色决定落库状态**：customer → `status='active'` 即时生效，supplier → `status='pending_review'`（状态约束见 U20）；**注册前先调 `GET /api/v1/auth/challenge` 取 nonce**（响应 `{nonce_id, nonce}`——`nonce_id` 是 Redis 键 `user:challenge:{nonce_id}` 的定位符，注册请求必须回传），浏览器端生成 RSA 密钥对后计算 PoP 签名 `pop_signature = sign(SHA-256(email ‖ public_key_pem ‖ nonce))`（**不含 `user_id`**；客户端对 32 字节摘要执行 `crypto.subtle.sign({name:"RSASSA-PKCS1-v1_5", hash:"SHA-256"}, privateKey, digest)`，**服务端验 PoP 的 digest 口径为双重哈希 `SHA256(SHA256(email ‖ public_key_pem ‖ nonce))`，与 CT3 签约数据契约同款**——单哈希与双哈希混用会令全部注册验签失败），公钥 SPKI PEM、**`nonce_id`** 与 `pop_signature` 随注册请求提交（`nonce_id` **必填**：服务端凭它定位并 GETDEL 单次消耗 `user:challenge:{nonce_id}`，缺失则 PoP 验签无法执行；字段口径同 U21 ③ 补发端点）；user-svc 校验公钥算法为 RSA、模长 ≥ 2048、PEM 为合法 PKIX，并**在 user-svc 侧验 PoP**（GETDEL 单次消耗 `user:challenge:{nonce_id}` + 公钥验签）后才转 CA 签发；ca-svc `IssueCertificate` 不接收 / 不校验 `pop_signature`。**OTP 邮件由 user-svc 自身 SMTP 直发，不经 notify-svc**。采集字段：国家（ISO 3166-1 alpha-2，白名单校验）、区域（固定 9 区域，无 ListRegions 端点，按常量校验存 `region_id`）、语言（必填，固定 13 种，见 LO3）、姓名（必填，users.name NOT NULL；改名走 U16）。密码：argon2id（memory 64MB / iterations 3 / parallelism 2 / salt 16B / hash 32B），最小长度 10 且含字母 + 数字（与 U18 同款）。默认角色 customer；**注册不采集能力标签**（供应商能力标签由管理员在审核后维护，U9 / AD55）；**供应商注册响应返回 `status='pending_review'`，前端据此提示「已提交，待管理员审核」**；**不置 `must_change_password`**（自助注册为自设密码，无初始密码带外交付，与管理员创建的员工账号 U18 不同） |
| U3 | 注册时可选填销售工号（即员工 users.employee_no，U18 创建员工时指定）：填了→按工号查 role=sales 且 active 的员工直接绑定（**工号无效（不存在/非销售/已禁用）不返 400——WARN + 回退自动分配，不阻塞注册**；注册响应携带 `sales_bind_fallback` 回退标志与 `sales_id`（可为空）供前端提示用户，见前端 CL62），没填→自动分配引擎（显式或自动分配成功均**同事务写 `users.sales_bound_at = NOW()`**——U8 业绩因子 90 天窗口的聚合依据，U1）。**供应商注册跳过销售分配**（`sales_id` 恒 NULL——销售绑定是客户维度概念，U2 / U20） |
| U4 | 注册时调用 ca-svc gRPC 签发证书（`IssueCertificate`，传入 user_id/email/public_key）——**customer 与 supplier 两角色注册均即时签发**（U2「流程一致」口径；**供应商证书为统一注册流程而签发——不参与合同签章、MVP 不维护，到期（1 年）不续期，Portal 无补发入口**，方案 §5.2 / SP2 / CL58）——**`user_id` 必须在注册事务开始「前」由应用层 `uuid.NewString()` 预生成 36 字符 UUIDv4**（先签发证书再写 user 记录）。`users.id` 为 UUID 字符串主键（表内可另设自增代理主键供 JOIN，对外一律用 UUID，见 GC27）。签发成功返回 cert_id+证书，写 user 记录（存 `cert_id` + `cert_status='active'` + `cert_issued_at`）；user 写入失败须 Saga 补偿：调 ca-svc `RevokeCertificate` 吊销。吊销成功（含管理后台吊销与补偿吊销）须同步更新 users 记录 `cert_status='revoked'`——**守卫条件（必须实现）：仅当 `users.cert_id` 仍等于「本次被吊销的 `cert_id`」时才写 `cert_status='revoked'`**；不匹配（用户已换发到新证）时**只记 WARN + 审计，不得回写 users 三字段**，补发路径即属于此情形（U21 ③）；补发为用户自助（见 U21）：先签发新证覆盖三个证书字段（`cert_status='active'`、`cert_id`=新证），再吊销旧证，此时守卫条件不满足，故**补发不会自我作废**（旧证已吊销时幂等跳过；吊销失败不回滚新证，ERROR + 补偿指标 + 审计） |
| U5 | 登录：邮箱+密码验证，返回 access token(15min) + refresh token(7d)。**每自然日输错密码 5 次锁定至次日零点**（次日零点按 `Asia/Shanghai`，同 OR18 / 方案 §3.1；Redis `user:login_fail:{email}` INCR + EXPIREAT 次日零点自动解锁；**无 OTP 自解锁端点**（方案 §3.1 已删除，5 次/日已足够宽限），被锁用户等至次日零点自动恢复；仅"邮箱不存在/密码错"计入，状态拒绝（禁用 / 待审核）不计数，对存在/不存在邮箱行为一致不破坏防枚举；登录成功清零计数。**IP 维度（与邮箱维度并存）：** `user:login_fail_ip:{ip}` INCR（TTL 1h）达 **20 次/小时** → 写独立锁键 `user:login_lock_ip:{ip}`（TTL **900s**），锁定期内该 IP 全部登录请求直接拒绝（429，E2 `ErrRateLimitExceeded`）+ 审计 `action=login_locked result=ip`；**锁定时长由锁键承载，不得用计数键 TTL 1h 兼任**（锁定时长口径见方案 §3.1）。**`{ip}` 取值口径：** 一律取 gateway 覆盖后的 `X-Forwarded-For` 首段（GW2）；取不到或格式非法时**跳过 IP 维度计数**（邮箱维度照常）+ WARN 一次，**不得退化为取 TCP `RemoteAddr`**（user-svc 直连对端是 gateway，取 `RemoteAddr` 会把 gateway Pod IP 锁成全站共锁）。**fail-open**：Redis 故障仅记日志放行，可用性优先，gateway IP 限流兜底）。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥，禁止字面量 |
| U6 | Token 刷新 `POST /api/v1/auth/refresh`，rotation + 复用检测 + 异常吊销（J10 吊销对该用户**全部** refresh token 生效，含当前持有的活 token；吊销后重新登录获得的新 token 不受影响）。遵从 **J0** 密钥注入约定。另提供改密 `POST /api/v1/auth/change-password`（登录态，校验旧密码后更新 argon2id hash，成功后吊销该用户全部 refresh token，全部会话强制重新登录；**改密同样每自然日旧密码输错 5 次锁定至次日**（`user:pwd_fail:{userID}`，锁定拒绝不吊销不落库，成功改密清零计数，fail-open 同 U5）；**时序为 fail-closed：先写吊销时间戳再落新 hash，吊销失败→报错且不落新 hash（旧密码仍有效可重试）**）。另提供登出 `POST /api/v1/auth/logout`（登录态，**全部 6 角色可用**；服务端 `RevokeAll` 吊销该用户全部 refresh token（revoked-at 时间戳，同改密机制，fail-closed：吊销失败直接返错），不改变密码，前端清除本地 token）；users 表 `must_change_password` 标记**仅适用于管理员创建的员工账号**（U18 创建时置 1，改密成功置 0），登录响应返回该标记供前端强制跳转（AD1）。**服务端强制（必须实现）：** `must_change_password=1` 的用户调用除 `POST /api/v1/auth/change-password` / `POST /api/v1/auth/logout` / `GET /api/v1/users/me` 之外的任何 REST 端点一律返回 `FailedPrecondition`（409，`message` = "请先修改初始密码"）——仅靠前端跳转可被直接构造 API 调用绕过，员工得以长期沿用创建者带外交付的初始口令（U18 创建 / U18b 重置）；改密成功置 0 后立即恢复全量访问。**忘记密码（自助重置）：** `POST /api/v1/auth/password-reset/otp/send` 按邮箱发送重置 OTP（复用 U2 两道闸门与 `user:otp:{email}`，`purpose=reset`；已注册邮箱才发信，未注册邮箱同样返回 204 不发信以维持防枚举），`POST /api/v1/auth/password-reset` 校验 OTP + 新口令（强度同 U25）→ 落新 hash 并 `RevokeAll` 吊销全部会话（fail-closed，同改密时序），审计 `action=password_reset`；**客户与供应商均可自助重置**，无需管理员介入 |
| U7 | RBAC：**6 角色**（客户 customer / 销售 sales / 驻场监造 inspector / 管理 admin / 高级管理 senior_admin / 供应商 supplier），权限中间件。**无 `order_tracker`（跟单员）角色**：寻源单由 `order.confirmed` 自动生成、无手动发布入口，供应商选定由高级管理直接执行（S11），进度与质检通知对象为绑定销售。内部员工角色为 4 个（sales / inspector / admin / senior_admin） |
| U8 | 销售自动分配算法（**语言为必要条件、非打分因子**）：候选 = `role=sales AND status=active` 员工。语言两级匹配：先取 `language` 与客户一致的销售；无匹配回退英语销售（`language='en'`）；再无 → 不分配（sales_id NULL + WARN）。得分 = 负载因子（当前绑定 active 客户数，权重最高）+ 业绩因子（近 90 天新绑定客户数 = `sales_bound_at ≥ NOW() − 90d` 的计数，users 本地聚合；`sales_bound_at` 列见 U1，由 U3 / U17 写入——无该列则业绩因子无聚合依据）。显式绑定（U3 填工号）不做语言校验；工号无效时 WARN + 回退自动分配。**无销售客户的可观测性：** 分配失败（含自动分配无匹配）一律 WARN + 审计 `action=sales_assign result=unassigned`；`GetUserStats` 增加 `unassigned_customers` 计数，管理后台客户列表支持 `sales_id=unassigned` 筛选（待分配清单，U16 / AD51） |
| U9 | 供应商能力标签 CRUD，user-svc 为权威数据源。每供应商每品类一行（自然键 `(supplier_id, category)`）。**打标粒度固定为 L1 材质**，category 存品类树 **L1 材质 code（固定 5 值枚举，见 PR3）**；**`quality_standard` 为可比较大小的固定枚举**（`TINYINT UNSIGNED`，必填）：0 NONE < 1 SGS < 2 ISO9001 < 3 CE < 4 FDA < 5 LFGB。**录入方为管理员**（admin/senior_admin），**注册不采集标签**；**upsert 语义**：同品类重复提交 = 更新；标签操作前校验供应商存在（不存在/非供应商 → 404）。同品类多认证取最高等级单值。变更经 `user.supplier_tag.changed`（U15）同步 sourcing-svc |
| U10 | gRPC：`GetUser`（**权威返回字段含 `name` / `sales_id` / `role` / `region_id`——`name` 为用户姓名（U16 维护的权威值），供 order-svc 在 CR2 ① 落 `orders.customer_name` 一次性快照；**`sales_id` 供 notify-svc 查询客户绑定的销售（N5）、供 order-svc 下单只读校验阶段取绑定销售（CR2 ①）；`role` 供 order-svc 指派驻场监造前校验目标用户为 inspector（OR15）；**`region_id` 供 order-svc 取客户权威区域并作为 `GetProductPrice` 入参（CR2 ② / PR9）**；**`GetUser` 可被 order-svc 二次调用以解析其他用户的 `name`——CR2 ① 据此以 `sales_id` 取绑定销售姓名作 `sales_name` 快照（CR3 两列均为服务端权威来源，禁止由客户端提交）**）/`GetUserStats`/`ListUserIDsByRole`（入参 `role`（必填）+ **可选 `region_id`**（传入时仅返回该区域 active 用户，供 product-svc 的 `target_scope=region` 发券客户清单，PR14 ①②），返回该角色下 active 用户的 user_id 列表；供 notify-svc 解析 `target_roles`（N21）与 product-svc 取全量发券的 active 客户清单（PR14 ③，`role=customer`；B2B 客户量级为数百，MVP 不分页、全量返回）。属静态角色成员目录查询，非业务实体关联查询，故不违反 N18 边界）/`ListUsersByIDs`（入参 user_id 列表，返回 email / name / language，供 notify-svc 邮件投递与 inbox 渲染批量解析 `target_user_ids`，方案 §2.2）。调用方白名单 `[notify-svc, order-svc, gateway, product-svc]`（**与 §2.5 / §4.1 被调方注 / DP1a ③ 一致，含 product-svc 的 PR15 归属校验与 PR14 ③ 全量发券只读调用**），见 CA8 同款 `ServiceAuthInterceptor`） |
| U11 | 审计日志：注册、登录、OTP 发送、登录失败锁定、改密、角色变更、权限变更、销售分配、员工账号管理、供应商主数据与能力标签变更、**供应商注册提交 / 审核通过 / 审核拒绝（U20）**、证书补发 |
| U12 | Kafka（Outbox）：`user.name.changed {user_id, new_name}`——事件保留为审计账；订单冗余名称列为下单时一次性快照，order-svc 不消费本事件 |
| U13 | 证书管理通过 user-svc REST 间接完成，内部持有 ca-svc gRPC client：管理后台负责列表/吊销/调试验签，**补发为用户自助**（公钥只能来自用户自己的浏览器，CL2 私钥托管模型，见 U21/前端 CL58；管理员对问题证书的处置是吊销，用户自行补发）。**证书列表不调用 ca-svc**（ca-svc 无列表类 RPC，口径见 CA10 / §4.3）：直接分页查询 user_db 的 users 表冗余字段，返回 cert_id / 所属 user / cert_status / cert_issued_at 等关键信息 |
| U14 | gRPC `GetUserStats` — Dashboard 聚合：响应含 `total_users` / `role_distribution`（角色→人数）/ `active_customers` / `total_suppliers` / `region_distribution`（**区域名**→customer 数，region_id→区域名映射在 grpc 层完成，脏数据区域 ID WARN 跳过不致聚合失败）；可选 `time_range`（start/end 均含边界，各自缺省=该侧不限，空=全量）；**另含 `unassigned_customers`（无绑定销售客户数，U8）** |
| U15 | Kafka（Outbox）：`user.supplier_tag.changed` → sourcing-svc 同步标签副本。变更仅对新寻源生效，进行中竞价使用快照 |
| U16 | 客户管理 REST（**`RequireRole(sales, admin, senior_admin)`**；销售仅见本人名下客户，U17）：列表（搜索/筛选/分页）+ 详情（**仅基础信息**：sales_id/region/注册时间等，**不含订单统计**）；姓名变更 `PUT /api/v1/users/me/name`（登录态**全 6 角色**、仅本人：路径无 id，user_id 取自认证上下文；binding name required/trim/≤128、404 用户不存在、200 返回新 name、审计 user_name_changed）。**员工亦可经本端点自助改名（全角色可用）；管理员另可经 U18 改员工名——两路径并存、均同事务发布 UserNameChanged**（前端 CL61 账号安全页对员工同样开放自助改名入口，与 U18 管理路径不冲突；仅审计账，订单冗余名称不回写，与 U18 同口径） |
| U17 | 客户销售绑定/变更 REST：**仅管理/高级管理可分配或更换绑定销售**——销售无权换绑客户销售（含本人名下客户；业务口径：销售是被分配者，不是分配决策者）。绑定 / 换绑成功**同事务写 `users.sales_bound_at = NOW()`**（U8 业绩因子口径，U3）。销售对客户列表/详情的查看权限不受影响（U16：仅见本人名下客户） |
| U18 | 员工管理 REST（**全部端点——列表/详情/创建/编辑/禁用启用/**`重置口令`**——均 `RequireRole(senior_admin)` 门禁**）：列表+详情+创建+编辑+禁用/启用+**重置口令**；创建时含工号 employee_no（管理员指定，全局唯一，重复工号 409）、language 字段（**必填**，见 U8 语言匹配——列 NOT NULL 无默认值）、region_id/country（管理员指定，同注册常量校验——两列均 NOT NULL 无默认值，不可缺省）、初始密码（同注册强度校验：最小长度 10 且含字母+数字，前端 AD63 同步校验）并置 `must_change_password=1`（见 U6）；角色下拉仅 4 个内部角色（sales / inspector / admin / senior_admin，U7）。**编辑**（含 name/language/role/**region_id/country**（region_id 可编辑，变更同 U19 先 `RevokeAll`，见下）；**name 变更时同事务发布 UserNameChanged 事件**——事件为审计账，订单冗余名称列为下单时一次性快照不随事件回写，**方案 SE5** `user.name.changed` 快照口径，与 U16 本人改名同口径；**角色或 `region_id` 变更先 `RevokeAll` 吊销该员工全部会话再落库**（fail-closed，对齐改密时序，吊销失败 503 且角色不变更），审计 action=role_changed）；**禁用动作同样先 `RevokeAll` 吊销该员工全部会话并写 `user:revoked_at` 再落库**（fail-closed，吊销失败 503 且状态不变更）——否则被禁用员工凭既有 refresh token（7d）仍可继续访问（M4 只查 `user:revoked_at` 不查 `status`，与 U19 供应商禁用同款理由）；启用动作不涉及吊销）。另提供只读选项端点 `GET /api/v1/admin/employees/options?role=inspector`（**A / SA**，非管理端点、不适用上文 SA 门禁；返回 minimal `{user_id, name, employee_no}`）——OR15 指派驻场监造（A/SA）的下拉数据源（员工全量列表为 SA 独占，缺此端点则 admin 指派无数据可填）。**bootstrap 见 U18a；重置口令端点见 U18b。** |
| U18a | **首个管理员引导（bootstrap）**：创建员工要求操作者为 senior_admin，故首个 senior_admin 经**独立二进制 `user-svc-seedadmin`**（`cmd/seedadmin`，不初始化主服务运行时，只需 MySQL；与主程序同镜像双二进制构建）创建：凭证经 **7 个 `BOOTSTRAP_ADMIN_*` 环境变量**（EMAIL/PASSWORD/NAME/EMPLOYEE_NO/REGION_ID/COUNTRY/LANGUAGE）Secret 注入（任一缺失 fail-fast），幂等（已存在 senior_admin 则直接成功），置 `must_change_password=1`，cert 三字段 NULL；引导失败非零退出；迁移完成后一次性 Job 执行（DP3） |
| U18b | **重置口令端点（落地 GC33 的"管理员重置生成一次性口令"）：** `POST /api/v1/admin/employees/{id}/reset-password`（`RequireRole(senior_admin)`）——服务端生成满足 GC33 强度的**一次性口令**（同 U18 创建员工的强度校验），经 user-svc 自身 SMTP 直发该员工邮箱（**不经 notify-svc**，与 U2 注册 OTP 同款 SMTP 通道）；**响应体不返回口令明文**（仅 204），同事务置 `must_change_password=1` 并 `RevokeAll` 吊销该员工全部会话（fail-closed：吊销失败返 503 且不落新 hash、不改标记，同 U6 改密时序）；审计 `action=employee_password_reset result=reset_by_admin`。目标用户须存在且 `status='active'`（否则 404 / `FailedPrecondition`）；**仅对 4 个内部员工角色有效**，客户与供应商不适用（二者密码由本人自助改密，U6 / U20） |
| U19 | 供应商管理 REST（`RequireRole(admin, senior_admin)`）：列表（搜索/筛选——**含 `status=pending_review` 待审核筛选**，含能力标签）+ 详情（`GET /api/v1/admin/suppliers/{id}`）+ **审核（`POST /api/v1/admin/suppliers/{id}/approve` / `.../reject`）** + 编辑 + 禁用/启用（AD54-56）。**无创建端点**——供应商账号改为公开自助注册（U2 / U20）。**编辑可改字段（白名单，与 U18 员工编辑同款显式声明）：`name` / `country` / `region_id` / `language`**；`email` / `role` / `password` / `cert_*` 不可改，`status` 只能经审核端点或 `/status` 变更，能力标签只能经 `/tags`（U9）；`name` 变更同事务发布 `UserNameChanged`（审计账）+ `user.supplier.changed`（U22 副本同步）；**`region_id` 变更须先 `RevokeAll` 吊销该用户全部会话再落库**（JWT `region_id` claim 需失效，J12 / U18 同款时序）。**`POST /api/v1/admin/suppliers/{id}/status` 的作用域限 `active ↔ disabled`**：目标为 `pending_review` 时返回 `FailedPrecondition`（409，"待审核账号请走审核端点"）——否则会绕过 U20 的审核并发防线且不发 #32；**禁用动作须先 `RevokeAll` 吊销该供应商全部会话并写 `user:revoked_at` 再落库（fail-closed，同 U18 员工禁用时序，U24；吊销失败返 503 且状态不变更）——否则被禁用供应商凭既有 refresh token（7d）仍可继续访问 Portal 与报价；启用动作不涉及吊销**。**既有 WS 连接不强制断开**——notify-svc 侧不额外处理，残留窗口（≤ access token 15min）与方案 §13.17「access token 无状态、最坏 15min 权限残留」风险同口径接受（N2 仅在握手时校验吊销） |
| U20 | **供应商账号：公开自助注册（U2 客户同流程）+ 管理审核**。**注册**：与 customer 共用 `POST /api/v1/auth/register`（`role=supplier`），落 `status='pending_review'`，**同流程签发 CA 证书**（U4）、**无销售分配**（U3）、**不采集能力标签**（U9）。**待审核态约束**：`pending_review` 账号**不可登录**（U5 登录在凭证校验之后按状态拒绝，返 403「审核中」，**状态拒绝不计入输错锁定计数**）、不进 sourcing 供应商名录（不发布 `user.supplier.changed`，S4）。**审核端点** `POST /api/v1/admin/suppliers/{id}/approve` / `.../reject`（`RequireRole(admin, senior_admin)`，U19）：approve → `status='active'`；reject → `status='disabled'`（**`reason` 必填**，审计附原因）。**并发双防线**：事务外读 `status != pending_review` → 409；事务内条件更新 `WHERE status='pending_review'` 未命中 → 409（防并发重复审核各自写库发事件）。**事件**：注册提交同事务发布 `user.supplier_registration.submitted`（#31，`target_user_ids` = 事务外经本地 store 查询（不自调 gRPC，N41）解析的全部 admin / senior_admin，N18）；审核同事务发布 `user.supplier_review.completed`（#32，`target_user_ids` = 供应商本人）**并在 approve 时同事务发布 `user.supplier.changed`（U22）全量同步 sourcing-svc**。**无 `POST /api/v1/admin/suppliers` 创建端点**（管理不再代建供应商账号）、**无初始密码带外交付 / 无 `must_change_password`**（自助注册自设密码）；供应商可自主改密码 / 改姓名（仅本人，同 U6 / U16，前端 SP2）。能力标签由管理员在审核后独立维护（U9 / AD55），无标签供应商不参与 sourcing 匹配（S4）。**被拒供应商的恢复路径（唯一）：** `reject` 后账号为 `disabled` 终态，**自助重新注册不可行**（邮箱已存在，U2 防枚举口径下只回"账号已存在"提示邮件），如需恢复由管理员经 `POST /api/v1/admin/suppliers/{id}/status` 启用（`disabled → active`），**同事务发布 #32（`result=approved`，让供应商知道可以登录了）+ `user.supplier.changed`（U22）**，审计 `action=supplier_enabled result=recovered_from_rejected`；**approve 端点不受理 `disabled`**（仅 `pending_review`，保持"审核"语义单一） |
| U21 | **证书管理 REST**（管理/高级管理，落地 U13）：① 证书列表 `GET /api/v1/admin/certificates` —— 分页查询 users 表冗余字段（见 U1），仅列出 `cert_id IS NOT NULL` 的记录，返回 `cert_id`/`cert_status`/`cert_issued_at` + 所属 user 邮箱/姓名，支持按 cert_status 筛选与用户邮箱/姓名模糊搜索（`q` 参数，SQL `LIKE`，与客户列表 U16 同款；列表为服务端分页，搜索必须是后端参数，前端无全量数据不可本地过滤）；分页遵守 GC23（默认 `page_size=20`、上限 100、响应含 `total`/`page`/`page_size`、SQL `LIMIT OFFSET`，使用 `pkg/db.Paginate`）。② 吊销/调试验签为管理员 REST 端点对 ca-svc gRPC 的编排，属敏感操作，按 GC8 校验操作者角色（管理/高级管理）。③ 补发为用户自助端点 `POST /api/v1/users/me/certificate/reissue`（登录态、仅本人、**customer 与 supplier 均可**（两角色注册即签发证书，U2 / U4）——其余 4 个员工角色 cert 三字段为 NULL，直接 400（与前端 CL58 同口径））：入参 `public_key_pem`（浏览器重新生成的新公钥）+ `nonce_id` + `pop_signature`，**强制 PoP，与注册同口径**（先 `GET /api/v1/auth/challenge` 取 nonce，签名 `sign(SHA-256(email ‖ public_key_pem ‖ nonce))`，user-svc 侧 GETDEL 单次消耗 + 公钥验签，U2 同款；验签失败 → 400 + 审计 `action=reissue_cert result=pop_invalid`）。**PoP 强制理由见方案 §5.1。**先签发新证并覆盖 users 三字段（`cert_status='active'`、`cert_id`=新证），再吊销旧证（旧证吊销**成功时不得回写 users.cert_status**——受 U4 的守卫条件保护：`users.cert_id` 已指向新证 ≠ 被吊销旧证的 `cert_id`，故不写；实现时若省略该守卫，补发出的新证书会被立即标记为 revoked，等同于"补发即作废"；吊销超时经 `GetCertificate`（CA10）查询结果：已 revoked → 幂等跳过；仍 active → 吊销未落地，ERROR + 补偿指标 + 审计，不回滚新证、不影响成功响应）；无证可补 → 400。ca-svc client 连接见 §2.5、签发/吊销后 users 表同步逻辑见 U4、审计日志见 U11 |
| U22 | **供应商主数据同步（方案 SE9）：** Kafka（Outbox）发布 `user.supplier.changed`，payload `{supplier_id, name, status, tags[], full_snapshot}` → sourcing-svc 全量覆盖本地供应商副本。**`tags[]` 的消费落点：仅当 `full_snapshot=true` 时由 S22 用于全量重建 `supplier_tags` 副本；增量标签变更以 SE6（`user.supplier_tag.changed`）→ S5 为准，非全量的 SE9 事件所携 `tags[]` 为冗余信息、S22 不据此改标签副本**。触发时机：**审核通过（U20 approve——供应商首次进入 sourcing 副本）** / 编辑 / 禁用启用（U19-U20）与能力标签变更（U15）同事务写入。**`pending_review` 供应商不发布本事件**（未过审不进寻源名录，U20 / S4）；审核拒绝（`disabled`）同样不发布。**副本一致性兜底：每日 00:00 发布一次 `full_snapshot=true` 的全量快照**（含无标签供应商，携 `tags[]` 供 S22 重建标签副本），修正 SE6 / SE9 丢失导致的不一致。多副本下定时任务用 Redis leader 选举（`lock:cron-leader-user`，口径见 GC28）；Outbox Worker 本身用 `FOR UPDATE SKIP LOCKED` 不依赖 leader（OB3） |
| U23 | **当前用户信息 `GET /api/v1/users/me`（登录态，全 6 角色，仅返回本人）：** 响应 `{user_id, email, name, role, language, country, region_id, region_name, status, must_change_password, sales_id（客户）, cert_id, cert_status, cert_issued_at, created_at}`——**SSR 每次渲染都需要它**（Header 用户名、账号安全页当前姓名/邮箱、CL58 判断"有无证书可补发"、AD1 强制改密拦截刷新后仍生效）；access token 的 claims 只有 `sub`/`role`，登录响应只在登录那一刻可用，故必须有独立端点。**不返回口令哈希与任何 token**；`region_name` 由 `pkg/locale` 映射（LO1），脏 `region_id` 记 WARN 并返回空串不报错。无分页、无查询参数、不接受 `id` 路径参数（避免退化成"查任意用户"） |
| U24 | **refresh token 的存储与生命周期（GC35 / GC36 / GC37 的服务端落地；键与 TTL 见 GC17 附表 A，算法原语见 pkg/jwtx J3 / J4 / J13）：** 存储 `user:refresh:{user_id}:{token_hash}` Hash（字段 `status` / `rotated_from` / `replaced_by` / `payload` / `created_at` / `used_at`，TTL 7d、各键独立不互相续期）+ `user:refresh_idx:{user_id}` Set（TTL 随 SADD 刷新至与最新条目同寿命），**支持多设备同时在线**（N11）。**rotation：** 每次刷新签发新 token，旧条目置 `used` + `used_at` 并**保留至原 TTL 到期、不得提前删除**；回填旧条目 `replaced_by` = 新 token_hash（新条目 `rotated_from` = 旧 token_hash，双向可追溯），`payload` 密文迁移至新条目并从旧条目摘除（J13）。**复用判定（J9 / J10 的落地）：** `now − used_at ≤ 60s` → 视为客户端重试，**返回 `replaced_by` 指向的同一条 token（不新发）**；`replaced_by` 缺失（脏数据）→ 降级为窗口内正常 rotation 新发 + WARN + 审计；`> 60s` → 判定凭据泄露，WARN + `refresh_token_reuse_total` + **首次即 `RevokeAll`**（不设累计阈值）。**`RevokeAll`：** 经 `user:refresh_idx:{user_id}` 枚举批量删除 Hash 键，Set 异常缺失时以 `SCAN user:refresh:{user_id}:*` 兜底；**同时写 `user:revoked_at:{user_id}`（值 = 吊销时刻，TTL 900s），供 M4 / notify-svc WS 握手拒绝旧 access token**（GC37）。**时序一律 fail-closed：先写吊销时间戳，再落新 hash / 再改业务状态**（改密 U6、角色变更 U18、重置口令 U18b、员工禁用与供应商禁用（U19）同款）；Redis 故障时按各端点既定 fail-open 语义处理（U5 登录放行 / U6 改密返错） |
| U25 | **口令策略（GC33 的落地，user-svc 内统一，四处共用）：** **argon2id**（memory 64MB / iterations 3 / parallelism 2 / salt 16B / hash 32B）；最小长度 10 且须含字母 + 数字；**只存哈希**（禁止明文与可逆加密）；校验失败对外文案统一，不区分"邮箱不存在 / 口令错"（U2 防枚举）。**管理员一次性口令**（U18b）：服务端生成满足同款强度的随机口令 → SMTP 直发 → 置 `must_change_password=1` + `RevokeAll`，**响应不返回口令明文**。适用范围：注册（U2）、改密（U6）、员工创建（U18）、重置口令（U18b） |

> **进程崩溃边界：** 若 user-svc 在 ca-svc 签发成功后、写 user 记录前崩溃，Saga 补偿无法执行，ca-svc MySQL 中留下孤儿证书（`cert_id` 无对应 users 行）。孤儿证书无业务引用、不参与验签放行路径（验签以提交的 `cert_id` 为入口），仅占用存储，MVP 接受此残留，不引入清理任务。
>
> **同端口双协议（已实现）：** REST 与 gRPC **共用 :8081**（同端口分流）：装配层 `http.Server` 以 Go 1.24+ 原生 `http.Protocols.UnencryptedHTTP2=true` 开启 h2c（不依赖已废弃的 x/net/http2/h2c 包），handler 按 `ProtoMajor==2` 且 `Content-Type` 前缀 `application/grpc` 分流到 `grpc.Server`（实现 http.Handler），其余走 Gin。gRPC server 同时注册 Health Checking Protocol（MySQL checker，pkg/health H6 5s 轮询）。DP1 NetworkPolicy 对 :8081 单端口同时覆盖 REST 与 gRPC 流量。
>
> **迁移清单（已实现，共 5 个）：** 000001 users（19 列）/ 000002 supplier_tags / 000003 outbox + outbox_dead_letter / 000004 regions（9 行种子）/ 000005 users 补充查询索引。

> **gRPC 调用方连接管理**：
> - 下游服务：**ca-svc**（`IssueCertificate` / `RevokeCertificate` 写操作，**永不盲重试**）
> - 连接方式：在 `main` 中为 ca-svc 创建独立长连接 `*grpc.ClientConn`（`grpc.NewClient`），`defer Close()`
> - 拦截器链：`ChainUnaryClient(CallerServiceClientInterceptor("user-svc"), TimeoutInterceptor(3s), RetryInterceptor(2))`（无 CB；RetryInterceptor 仅对标记 `grpcx.WithRetryable(ctx)` 的调用生效：`GetCertificate`（CA10）/ `VerifySignature` 可重试 2 次；`IssueCertificate` / `RevokeCertificate` 不标记、永不重试；吊销超时改走 `GetCertificate`（CA10）查询，签发超时注册失败重试）
> - K8s 部署：ca-svc 配 headless Service + `dns://ca-svc-headless.ceramic-trade.svc.cluster.local:8086` 启用客户端负载均衡
> - **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[notify-svc, order-svc, gateway, product-svc]`。提供 `GetUser`/`GetUserStats`/`ListUserIDsByRole`/`ListUsersByIDs`。

### 4.2 product-svc — 产品与优惠券（:8082）

产品与优惠券为**同进程同库的两个内部模块**：优惠券表落 `product_db`，`CouponService` 与 `ProductService` 共用同一 gRPC server 与 MySQL 连接池；对外契约（gRPC 方法名、`coupon-events` topic、`coupon:idem:*` Redis key）以模块名而非服务名为准。

| # | 需求 |
|---|------|
| PR1 | 数据库迁移：products / categories / **region_prices（PK `(product_id, region_id)`，见 PR13）** / media / **coupon_templates / coupon_instances / coupon_usages** / processed_events 表（**无 outbox 表**，见 PR10）。**`coupon_usages` 必须含 `idempotency_key VARCHAR(64) UNIQUE`**（核销幂等权威判据，Redis 仅加速）。**券三表列级定义（汇整 PR12 / PR14 散落字段）：** `coupon_templates`（`id` / `name` / `discount_rate DECIMAL(4,3)` / `category_scope JSON`（L1+L2）/ `pattern` / `min_order_qty` / `customer_scope JSON` / `region_scope JSON` / `valid_from` / `valid_to` / `quota` / `schedule_type` / `schedule_at` / `trigger_type` / `target_scope` / `enabled` / `created_at`）；`coupon_instances`（`id` / `template_id` / `customer_id` / `status`（unused/used/expired）/ `issued_at` / `expires_at` / `expiry_notified_at NULL`（#25 幂等）/ `used_at NULL` / `schedule_date NULL`（PR14 ① 定时发放幂等键 `(template_id, schedule_date)` UNIQUE））；`coupon_usages`（`id` / `coupon_instance_id` / `order_id` / `customer_id` / `idempotency_key VARCHAR(64) UNIQUE` / `coupon_amount` / `used_at`）。**products 粒度为货号级**（材质×器型×规格×花色 = 一行，无库存变体）：含 `base_price` / `moq` / **`pattern VARCHAR(64) NOT NULL`（花色——券模板花色限定条件的校验数据源，PR12 / PR16）** / `specs JSON`（直径/容量/高/重/装箱量等）；同款花色多尺寸 = 多个货号行；**categories 为两级分类树**（见 PR3） |
| PR2 | 产品 CRUD：状态（草稿/在售/下架） |
| PR3 | 两级分类树（categories 表 `parent_id` 邻接表，迁移随附种子数据，预留三级扩展不改表结构）：**L1 材质固定 5 类**——bone-china 骨瓷 / porcelain 瓷（含白瓷、新骨瓷、强化瓷）/ stoneware 炻器 / earthenware 陶 / glass 玻璃；**L2 功能器型 5 类（每材质下同款）**——plates 盘碟（餐盘/点心盘/浅盘/深盘/汤盘）/ bowls 碗（饭碗/汤碗/面碗/沙拉碗）/ cups-mugs 杯（咖啡杯/茶杯/马克杯/浓缩杯）/ sets 套装（餐具套组/咖啡茶具套组，外贸大单品类单列）/ serving 服务器皿（大浅盘/鱼盘/汤盅/糖缸奶盅/茶壶咖啡壶）。**节点标识用稳定英文 code（slug），展示名多语言独立存列**；产品 products.category_id 挂 L2 节点；**L1 材质 code 同时是供应商打标与寻源匹配的统一口径**（U9/S1/S4）；提供品类树查询 REST（客户端筛选、管理端产品表单与打标下拉数据源，见 AD47/AD55） |
| PR4 | 区域定价：同一产品按区域不同价格，客户端按区域自动展示。**区域取值口径（服务端权威）：登录态一律取 JWT `region_id` claim（J12）；未登录访客 / claim 缺失：服务端一律按 `DEFAULT_REGION_ID`（默认 `1`）取系数计算展示价**（前端不设默认兜底分支，CL12；9 区域系数由管理端全量维护，PR13）。**展示价 = `ROUND(base_price × 区域系数 × 质量系数, 2)`**：产品列表 / 详情 / 询价车等**浏览态一律按默认质量等级 `SGS`（系数 1.00）**计算（数值与"基础价 × 区域系数"完全一致）；订单结算价按订单所选质量等级计算（PR23 / CR2） |
| PR5 | 媒体管理：RustFS 预签名上传 URL（PUT, 5min 过期），浏览器直传。bucket 共 **3 个**：`product-media`（产品图，本服务）/ `promotion-media`（宣传图，本服务）为**公开读**，读取走 `S3_PUBLIC_ENDPOINT` 公开端点直链、不需要预签名；`order-media`（质检报告、提单 PDF，order-svc 持有）为**私有**，预签名下载 URL（GET, 1h 过期）仅用于该 bucket（见 FF4）。**共 3 个 bucket，无评价类 bucket** |
| PR6 | 文件限制（**数值以 GC29 为权威源**）：**图片 ≤10MB、PDF ≤20MB**——**无视频上传、无 mp4 分支**；MIME 白名单：`product-media` / `promotion-media` = `image/jpeg`、`image/png`、`image/webp`；`order-media` = 上述三类 + `application/pdf` |
| PR7 | 上传回流复核通过后**同步**生成缩略图（image→WebP 多尺寸；上传为低频操作，无独立 worker、无 leader 选举）——**与 GC47 同源，以 GC47 为权威源** |
| PR8 | 产品搜索：名称+描述搜索，分类筛选（任意节点及其子树——选 L1 材质即覆盖其下全部器型），分页 |
| PR9 | gRPC：`GetProduct`/`ListProducts`/`GetProductPrice`/`GetProductStats`。**`GetProductPrice` 入参必含 `quality_standard`**（**0–5 六值枚举**，即 U9 同款；缺省按 SGS(1) 处理）**与 `region_id`**（计价区域，由调用方传入：order-svc 取自 CR2 ① `GetUser`，PR4 / CR2 ②），返回 `ROUND(base_price × 区域系数 × 质量系数, 2)`（PR13 / PR23）——order-svc 下单复核必须按订单所选质量取值，否则"选了高质量却按基准价成交"。**`GetProduct` 响应必须包含 ① 产品所属 L1 材质 `category` code、② `product_name`、③ 规格摘要 `spec`（由 `products.specs JSON` 拼装的单行可读字符串，如 `"φ27cm / 850ml"`）**——order-svc 确认订单创建 `PENDING` 时用它们写 `order_items` 的 `category` / `product_name` / `spec` 快照（O1 / CR3），再随 `order.confirmed.items[]` 供寻源匹配与供应商报价（S1/S2/S4/SP9）；缺 `category` 则寻源拿不到材质维度，缺 `spec` 则供应商看不到规格。**`GetProduct` 响应另须含 `moq`（CR2 ② 下单逐行校验 `qty ≥ moq` 的数据源）。在售状态约束：`GetProduct` / `GetProductPrice` 对 `status != '在售'` 的产品一律返回 `FailedPrecondition`（"产品未上架"）——CR2 ② 据此天然拒绝非在售产品的下单（价格照算、快照照落的漏洞即被堵住），无需额外分支；管理端 CRUD（PR2）与管理端读端点（`GET /api/v1/admin/products` / `{id}`，§9.2）不受本在售约束** |
| PR10 | Kafka：**直接发布**（不入 Outbox）`coupon-events` → notify-svc，两类通知事件——优惠券到期提醒(#25) / 新券发放(#26)；**#25 触发时机：优惠券模块 leader 定时器每日扫描 `coupon_instances` 中 `expires_at ∈ [NOW(), NOW()+提前量]` 且 `expiry_notified_at IS NULL` 的实例，逐户发 #25 并同事务回写 `expiry_notified_at`（提前量默认 3 天、每实例仅一次）**；同一 leader 扫描顺带翻转过期状态：`UPDATE coupon_instances SET status='expired' WHERE status='unused' AND expires_at < NOW()`（幂等、不发事件）——AD59「已过期数量」按 `status='expired'` 计数，不得按 `expires_at` 派生**；**消费** `order-events` 的 `order.completed`（方案 SE7）→ 行为触发发券。**product-svc 不发布产品变更类事件、不入 Outbox 发布方**（无 `product-events` topic）；订单冗余 `product_name` 为下单时一次性快照，不随改名回写 |
| PR11 | 审计日志：产品创建 / 修改 / 删除、区域定价变更、媒体上传回流校验结果、优惠券模板创建 / 修改、发放（定时 / 行为 / 手动）、核验、核销、回滚 |
| PR12 | **优惠券模板 CRUD**（`RequireRole(admin, senior_admin)`）：**模板只有一种类型——单价折扣券**。字段：名称 / `discount_rate` 折扣率（**`DECIMAL(4,3)`，取值区间 `0 < rate < 1`**——语义为减免比例，`0.05` = 95 折；`≤ 0` 或 `≥ 1` 一律 400，防止 `coupon_amount ≥ 订单总额` 造成零元或负金额订单，PR20）/ 适用品类（**二级：L1 材质 + L2 器型**）/ 限定条件（花色、**最小订单数量**、客户、区域）/ 有效期 / 配额 / **定时与行为触发扩展字段（PR14 ① ② 的规则载体、AD58「规则查看」的唯一数据源）：`schedule_type`（`none` / `once` / `yearly`，缺省 `none`）、`schedule_at`（`once` 为 ISO 8601 时刻、`yearly` 为 `MM-DD`）、`trigger_type`（`none` / `order_completed`，缺省 `none`）、`target_scope`（`all_customer` / `region` / `customers`）、`enabled TINYINT(1) DEFAULT 1`**。**无满减券、无固定额立减券、无叠加规则**；**折扣率与配额即治理边界**——销售只能从既有模板中选取发放，不能自定义折扣率与规则（方案 §3.2 / §3.7）。核销时**直接在行单价 `original_price`（= `base_price × 区域系数 × 质量系数`，GC26 / PR23）上按折扣率打折**。**DELETE 为软删：** 置 `enabled=0`——模板从发放入口（AD57 / AD58 / AD13 列表）移除、不可再发放；**已发放实例仍可正常核验与核销**，历史发放 / 核销记录与 AD59 统计不受影响（`coupon_instances` / `coupon_usages` 引用 `template_id`，物理删除会切断在飞核验与统计的数据源） |
| PR13 | **区域价格系数（按产品维护，主键 `(product_id, region_id)`）：** 全球固定 9 区域（东亚/东南亚/中东/西欧/中东欧/北美/南美/非洲/大洋洲），区域定义（ID↔名称）权威源在 user-svc（U1 regions 表）；**product-svc 不建 regions 表**，`region_id` 与 user-svc `regions.id` 对齐。表 `region_prices`：`product_id` + `region_id` + `coefficient DECIMAL(5,2)`，**PK `(product_id, region_id)`**，展示价 = `products.base_price × 本表 coefficient × 质量系数`（PR4 / PR23 / CL12）——**本表只提供区域维度因子**，质量维度因子见 PR23，两表乘算后四舍五入到分（GC26）。**默认系数**以 migration 内联的 9 区域常量表达（不另建表）；**基准区域 `DEFAULT_REGION_ID=1`（东亚）系数固定 1.00**，其余 8 区域系数由 migration 种子给出业务值（本文件不复制数值、以 migration 为唯一权威源）——未登录访客展示价 = `base_price × 1.00 × 质量系数`：**产品创建（PR2）时同事务按默认系数为该产品生成 9 行**，此后管理端经 `PUT /api/v1/admin/products/{id}/region-prices` 就地覆盖（AD48）；**`coefficient > 0`**，越界 400。缺行（脏数据）时按 `DEFAULT_REGION_ID` 行取系数，仍缺则按 1.00 并记 WARN |
| PR14 | **三种发放模式：** ① **定时**（节日 / 黑五）——优惠券模块内 goroutine cron scheduler，多副本下 Redis `SETNX lock:cron-leader-product {instance_id} EX 30`（30s TTL + leader 每 10s 续约）选举，仅 leader 执行，续约与释放必须用 Lua 校验 value；**规则落 `coupon_templates` 扩展字段（PR12：`schedule_type` / `schedule_at` / `target_scope` / `enabled`），leader 定时器按模板配置到期发放，幂等判据为 `(template_id, schedule_date)` 唯一键（加列 + 唯一索引，符合 DP3b）**；② **行为触发**——消费 `order.completed`（PR10），**规则同样落模板扩展字段（PR12：`trigger_type='order_completed'` + `target_scope` + `enabled`），按 `enabled=true AND trigger_type='order_completed'` 的模板匹配发放**；③ **手动**——管理后台（管理 / 高级管理，可批量、可定向）与销售定向发放（PR15）。**全量发放的客户清单数据源：** ③ 的「全量」= 调 user-svc `ListUserIDsByRole("customer")` 取 active 客户清单（§2.5 已开通只读调用；B2B 客户量级为数百，一次性返回），逐户写 `coupon_instances` 并填 #26 的 `target_user_ids`（GC18 发布方解析）。**`target_scope=region` 的客户清单数据源（①② 共用，缺此通路 region 定向发放无法实现）：** 调 user-svc `ListUserIDsByRole("customer", region_id)`（U10 可选入参，§2.5 已开通只读调用）取该区域 active 客户清单——① 的 `region_id` 逐一取自模板 `region_scope`（逐区域调用后合并去重，9 区域封顶），② 的取自 `order.completed` 事件 payload 的 `region_id`（§2.2）。**发放统计与核销记录的数据源分别为 `coupon_instances` 与 `coupon_usages`（端点见 §9.2，AD59）**。**配额校验（三种发放模式统一，PR12 `quota` 的落地）：** 发放前在同一事务内 `SELECT COUNT(*) ... FOR UPDATE` 校验该模板已发行量 < `quota`（按 `coupon_instances.template_id` 计数；`quota` 为 NULL 视为不限），超限跳过发放并 WARN + 审计 `action=issue_coupon result=quota_exceeded`——无该校验则并发发放必然超发 |
| PR15 | **销售定向发券 REST**（`RequireRole(sales)`，目标须为本人绑定客户）：询盘会话中的让利路径（方案 §3.2）——从模板选取一张定向发给客户，**无需管理审批**。**请求体契约：** `{template_id, customer_id}`（单发；销售端模板列表数据源为 `GET /api/v1/sales/coupon-templates`（§9.2，只读））。**服务端归属校验（本条为权威口径）：** 发券前调 user-svc `GetUser` 取目标客户的 `sales_id`（§2.5 已开通 product-svc → user-svc 只读调用），与请求者 JWT `user_id` 不相等 → 403（`PermissionDenied`）+ 审计 `action=issue_coupon result=cross_bound_rejected`，不发放。发券成功发布 #26，客户刷新询价车可用券列表 |
| PR16 | gRPC `ValidateCoupon`（只读，可重试 2 次）：校验品类（L1 材质 + L2 器型）/ 花色 / **最小订单数量**（**判定口径：指「本单命中该券适用品类的行 `qty` 合计 ≥ N」**，非单行、非全单行数） / 客户 / 区域 / 有效期，**只读不核销**——order-svc 在确认订单落库前调用（CR2）。**入参契约：** `{coupon_id, customer_id, region_id, items:[{product_id, qty}]}`——花色与品类均由 product-svc 按 `product_id` 本地反查（`products.pattern`（PR1）与分类表），调用方不传、这些字段也不存在于 `order_items`；**无「最低消费」概念**（券为单价折扣，门槛由品类与最小数量表达，PR12）。**出参契约（CR3 落库金额的唯一数据源）：** 响应须含 `valid`（bool）、不可用原因码、`coupon_amount`（按 PR20 对本次 `items` 逐行累计、四舍五入到分；无效时为 0）、`discount_rate`、`matched_item_indexes`（命中行下标，供前端展示与对账）。**CR3 的 `coupon_amount` 一律采用本响应值，order-svc 不重算**——折扣率与适用范围只在 `product_db`，且 PR23 规定价格计算只允许出现在 product-svc |
| PR17 | gRPC `RedeemCoupon`（**永不盲重试**——即使以 `coupon:idem:{order_id}` 幂等，超时也走核销记录查询，方案 §11.4）：**定金支付成功后**才核销（方案 §3.2）；Redis `SETNX coupon:lock:{order_id}`（TTL 5s）原子加锁防并发核销竞态 + 行锁 `UPDATE status='used'`。**并发互斥锁与幂等结果缓存是两个 key**（`coupon:lock:*` 5s / `coupon:idem:*` 24h，GC17），不得合并 |
| PR18 | 核销幂等：权威判据为 `coupon_usages.idempotency_key` UNIQUE（PR1），Redis `coupon:idem:{order_id}`（TTL 24h）仅加速；核销 / 核验超时后经 gRPC `QueryCouponOperation` 幂等查询结果，区分"超时但成功"与"超时但失败" |
| PR19 | gRPC `RollbackCoupon`（**永不盲重试**——幂等回滚，超时后查询核销记录确认结果）：订单取消（PENDING / CONFIRMED ~ SUPPLIER_SELECTED 区间**一律幂等调用**，未核销即空操作）时恢复券为未使用（OR7 / OR8 Saga 补偿） |
| PR20 | 金额口径：命中行按 `ROUND(original_price × discount_rate, 2) × qty` 逐行累计为 `coupon_amount`（四舍五入到分），`total_amount = Σ(original_price × qty) − coupon_amount`；`original_price` 全程不变，价格链只有"快照 + 减券"两个动作，**无改价分支、无调价审批、无券叠加**；`coupon_amount` 的计算发生在 product-svc 的 `ValidateCoupon` 响应内（PR16 出参契约），order-svc 只落库不重算（PR23） |
| PR21 | Redis ACL 独立账号：`coupon:*` 读写 + `lock:cron-leader-product`（方案 §13.15） |
| PR22 | **首页推荐数据源（CL7 的后端支撑）：** 产品列表端点支持 `sort=newest`（`created_at DESC`）与 `limit`（≤20，供首页取前 N 条在售产品），**不新增独立推荐端点**。"热销"在本项目**无数据来源**（无库存 / 销量 / 订单量聚合维度，product-svc 不持订单数据），**MVP 不做热销榜**；首页推荐 = **在售产品按上架时间倒序**（可选叠加人工置顶：`products.featured TINYINT(1) DEFAULT 0`，先 featured 后 created_at），前端 CL7 相应只展示"新品"。**首页宣传位（promotion-media 的展示消费方，CL7a）：** `GET /api/v1/promotions`（§9.2）返回最近上传的宣传图 `object_key` 列表（默认 ≤5 条、按上传时间倒序，数据源 media 表）——`promotion-media` 公开读，前端经 `S3_PUBLIC_ENDPOINT` 直链渲染，无图返回空列表 |
| PR23 | **质量等级系数（唯一定义处，PR4 / PR9 / GC26 的取值来源）：** 与供应商质量枚举 6 值（U9 同款：0 NONE / 1 SGS / 2 ISO9001 / 3 CE / 4 FDA / 5 LFGB）一一对应：**0→0.95、1 SGS→1.00、2→1.05、3→1.10、4→1.15、5→1.20**（即 `0.95 + 0.05 × level`，**单调递增，SGS 为基准 1.00**）。存储 `quality_coefficients`（`product_db`）：`quality_standard TINYINT UNSIGNED PK`（0–5）+ `coefficient DECIMAL(4,2) NOT NULL`，随 migration 种子 6 行；**MVP 只读、不提供管理端点**（调整走 migration，避免"表里改值"与"代码常量"双源）。**价格计算只允许出现在 product-svc**：`GetProductPrice`（PR9）与产品 REST 展示价（PR4）；**order-svc 只透传 `quality_standard` 整数、不乘系数**，前端只展示服务端下发的价格、**不持有系数表**（GC26 / CL12） |

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, gateway]`。提供 `GetProduct` / `ListProducts` / `GetProductPrice` / `GetProductStats` / `ValidateCoupon` / `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`。
>
> **弹性（方案 §11.4）：** product-svc **不设熔断器**（下单只读必经路径）；`ValidateCoupon` / `GetProductPrice` 可重试 2 次，`RedeemCoupon` / `RollbackCoupon` 永不重试，超时 3s。
>
> **gRPC 调用方连接管理（PR15 ① / PR14 ③）：** 下游为 user-svc（`GetUser` / `ListUserIDsByRole`，均只读）。`main` 中创建独立长连接 `*grpc.ClientConn`（`grpc.NewClient`）复用；拦截器链 `ChainUnaryClient(CallerServiceClientInterceptor("product-svc"), TimeoutInterceptor(3s), RetryInterceptor(2))`，调用前 `grpcx.WithRetryable(ctx)` 标记可重试、不设熔断（与 §一 弹性表一致）；K8s 复用 user-svc 既有 headless Service 客户端负载均衡。

### 4.3 ca-svc — CA 证书模块（:8086，纯 gRPC）

不直接面对客户端、无 REST 端点。证书签发 / 吊销由 user-svc 编排，签名验证由合同模块（§4.5）在签章流程内**同进程本地调用**。

| # | 需求 |
|---|------|
| CA1 | **首次启动自签 CA 根证书（RSA 2048）并持久化；后续启动从 MySQL `ca_root` 表（权威源）解密加载到进程内存**——自签仅在 `ca_root` 表为空时发生，**不得每次启动重签**。私钥以 AES-256-GCM 加密存储、仅驻留进程内存；不设 Redis 缓存 |
| CA2 | gRPC `IssueCertificate` — 签发 X.509，接收 PEM 公钥，写 MySQL（不写 Redis 证书缓存，验签热路径 MySQL-first），返回 cert_id+证书。**实现细节（已实现）：** `cert_id` = `CERT-` + UUID（41 字符，与 users.cert_id VARCHAR(41) 对齐）；**仅接受 RSA 公钥且 ≥ 2048 位**（非 RSA/弱密钥 → InvalidArgument 拒绝）；证书有效期 1 年，NotBefore 回拨 5 分钟；128 位随机序列号（`crypto/rand`），serial_number 随证书记录落库（供 CRL 成员，见 CA7）。**PoP 校验不在此处**：由 user-svc 在注册流程内完成（U2），本方法不接收 / 不校验 `pop_signature` |
| CA3 | gRPC `VerifySignature` — 接收 `cert_id` + `document_hash` + `signature`，**四段无条件递进判定（本条为权威源）**：① 查 MySQL 证书记录（MySQL-first）——**MySQL 不可用** → gRPC `Unavailable`（fail-closed，**绝不伪装成 `valid=false`**）；**记录不存在** → `FailedPrecondition`（`certificate not found`，业务拒绝，**不计入熔断、不触发重试**）；② Redis `SISMEMBER ca:crl {serial_number}` 命中 → 立即拒绝（`certificate revoked`）；本段**不作为放行依据**，Redis 出错时 WARN + `ca_crl_fallback_total` 递增后继续下一段；③ **无论 Redis 是否可用**判 MySQL `status == "revoked"`，命中即拒绝；④ 证书有效期（`not_before` / `not_after`）+ 公钥解析 + `rsa.VerifyPKCS1v15(pub, crypto.SHA256, SHA256(document_hash), signature)`——超期 → `cert_expired` / `cert_not_yet_valid`；验签失败 → `signature verification failed`；全部通过 → `valid=true` |
| CA4 | gRPC `RevokeCertificate` — **先 MySQL `UPDATE status='revoked'`，同事务提交后 `SADD ca:crl {serial_number}`**；Redis 写入失败不回滚 MySQL（下一次验签由 CA3 第 ③ 段兜底）。吊销仅对未来生效（阻止新签名），历史已签章合同状态不变。审计 `action=revoke_cert resource=cert:{cert_id} result=revoked` |
| CA5 | **CRL fail-closed 安全模型**：MySQL 不可用时 `VerifySignature` 返回 gRPC `Unavailable`（绝不伪装成 `valid=false`）；Redis CRL 不可用但 MySQL 正常时降级为纯 MySQL status 检查（WARN + `ca_crl_fallback_total` 递增）；两者均不可用 → 拒绝，不降级放行 |
| CA6 | 审计日志：证书签发/验证/吊销 |
| CA7 | MySQL 持久化（已实现列清单）：cert_id / user_id / email / public_key_pem / certificate_pem / serial_number / status / reason / issued_at / revoked_at / created_at / updated_at；Redis 仅承载 `ca:crl` 吊销集合（TOCTOU 窗口收窄，非性能加速，无 TTL，**成员为证书 `serial_number`**（非 cert_id），SADD/SISMEMBER 操作），验签直接查 MySQL |
| CA8 | **gRPC 被调方调用方标识校验（声明式，非认证）：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, user-svc]`（order-svc 调合同模块，user-svc 调证书模块）。不在白名单的调用方收到 `PermissionDenied` |
| CA9 | **历史签章重验（as-of 判定）：** 管理后台调试验签与纠纷取证按**签约时刻**判定——`VerifySignature` 增加可选 `verify_at` 参数（缺省 = 当前时刻，实时判定走 CA3 四段无条件递进）。显式传入 `verify_at` 时对四段做修正：① **跳过第 ② 段**（Redis CRL 无时间维度，命中只代表"当前已吊销"，不代表 `verify_at` 时刻已吊销）；② **第 ③ 段**改判 `revoked_at IS NOT NULL AND revoked_at ≤ verify_at`（而非当前 `status`）；③ **第 ④ 段**有效期以 `verify_at` 为准（`not_before ≤ verify_at ≤ not_after`），验签公式不变。`ca_db` 证书表以 `revoked_at` 时间戳（吊销时写入）作为 as-of 判定依据 |
| CA10 | gRPC `GetCertificate` — 入参 `cert_id`，返回证书记录（`cert_id` / `status` / `serial_number` / `issued_at` / `revoked_at` / `reason`），只读、可重试 2 次。用途：user-svc 在 `RevokeCertificate` 超时后的幂等查询（区分"超时但成功"与"超时但失败"，方案 §11.4"证书查询"的落地原语）；**`IssueCertificate` 超时无查询原语**（`cert_id` 尚未产生）——注册失败由客户端重试，可能残留孤儿证书（已接受风险，与 §一 进程崩溃边界同口径） |

存储 MySQL+Redis（MySQL 权威源）。**不接 Kafka**——CA 模块与合同模块均不发布 / 不消费任何事件。gRPC Health Checking Protocol——**健康检查仅将 MySQL 作为硬依赖**：Redis checker 不得纳入 gRPC 健康状态（CA5 允许 Redis 故障降级服务）。读操作（`VerifySignature` / `GetCertificate`）可重试 2 次，写操作（`IssueCertificate` / `RevokeCertificate`）永不重试，超时 3s。

> **证书列表归属：** ca-svc 不提供列表类 RPC（`GetCertificate` 单证查询（CA10）除外）。管理后台"证书管理"页面的证书列表由 user-svc users 表冗余字段（`cert_id`/`cert_status`/`cert_issued_at`，见 U1/U4/U13/U21）直接查询支撑，ca-svc 仅负责签发/验签/吊销三个写读原语 + `GetCertificate` 单证查询。
>
> **user-svc 侧配套落地项（Phase 2 实现 user-svc 时执行）：**
> 1. 迁移：users 表按 U1 新增 `cert_id` / `cert_status` / `cert_issued_at` 三列；
> 2. 同步逻辑：注册签发（U4）、管理后台吊销、用户自助补发（U21）在 ca-svc 调用成功后同步更新 users 表对应字段；
> 3. 证书列表 REST：按 U21 实现，分页查 users 表（GC23），不调用 ca-svc。

### 4.4 payment-svc — 模拟支付网关（:8085，纯 gRPC）

以支付宝为模板的模拟第三方支付网关，无 REST 端点；**收银台页面由 gateway SSR 渲染**（扮演第三方网关页面，GW12）。调用路径：客户端 REST → gateway → order-svc → payment-svc（gRPC）。

| # | 需求 |
|---|------|
| PAY1 | 数据库迁移：transactions / **refunds** 表。transactions 列：`biz_no VARCHAR(64) NOT NULL UNIQUE`（幂等键，order-svc 按 `{order_id}-{payment_type}-{seq}` 生成，**权威判据**）/ `seq TINYINT UNSIGNED NOT NULL`（= `biz_no` 尾段，**独立成列**，供 PAY17 取最大 seq 与统计累计张数，禁止靠字符串解析 `biz_no`；`(order_id, payment_type, seq)` 建唯一索引）/ `payment_no VARCHAR(32) NOT NULL UNIQUE`（对外支付单号，收银台展示，与支付单一一对应）/ `trade_no VARCHAR(64) NULL`（模拟第三方交易号，付款成功时生成）/ `order_id` / `amount DECIMAL(12,2)` / `currency_code` / `payment_type` / `payment_method` / `status` / `expire_at DATETIME`（惰性关单依据）/ `created_at`。refunds 列：`refund_no VARCHAR(64) NOT NULL UNIQUE`（= `{biz_no}-REFUND-{seq}`；**取消类退款一律取确定性后缀 `{biz_no}-REFUND-CANCEL`，见 PAY7**）/ `biz_no` / `amount` / `reason` / `idempotency_key` / `created_at` |
| PAY2 | gRPC `CreatePayment`（模拟支付宝 `alipay.trade.page.pay` 下单）— 入参 `biz_no` / `order_id` / `amount` / `currency_code` / `payment_type` / `payment_method` / `timeout_minutes`（**默认 30**，order-svc 创建时传入，CR4）→ `{payment_no, pay_token, expire_at, status=INIT}`。**同步返回只表示"支付单已受理"，不代表已付款** |
| PAY3 | `payment_type` = DEPOSIT（定金）/ BALANCE（尾款） |
| PAY4 | `payment_method` = PAYPAL / ALIPAY / T_T。**仅作展示字段，三者走同一套模拟流程** |
| PAY5 | **幂等的权威判据是 MySQL（`payment_db`）的 UNIQUE 索引（PAY1），Redis 仅作加速层。幂等键作用域按操作类型区分：** `pay:idem:{biz_no}:{op}`，`op ∈ CREATE \| CONFIRM \| REFUND`（SETNX EX 60s）；`transactions.biz_no` 与 `refunds.refund_no` 为两个业务 UNIQUE 键，`idempotency_key` 不作为独立 UNIQUE 列。流程：① **占位与在飞判定（处理前）：** 先 `GET pay:idem:{biz_no}:{op}`；值存在且为**终态**（`SUCCESS` / `CLOSED` / `REFUNDED`——**不含 `FAILED`**：PAY6 / PAY16 定义 FAILED 为非终态、同一支付单可重试扣款，故 FAILED 既不写缓存也不在此短路）→ 直接按 ② 返回该终态；值为 `PENDING` → 返回 `Aborted`（处理中），由 order-svc 走 PAY11 查询路径重试，不得重复扣款；键不存在 → `SETNX pay:idem:{biz_no}:{op} PENDING EX 60`，`SETNX` 失败则重读一次值并按上述规则处理；② **查历史（权威判据）**：`CREATE` 按 `biz_no` 查 transactions、`CONFIRM` 按 `payment_no` 查当前状态、`REFUND` 按 `refund_no` 查 refunds，**命中终态（`SUCCESS` / `CLOSED` / `REFUNDED`）即返回该 `biz_no` / `payment_no` / `refund_no` 自身的当前结果、不派生新单**；**但 `CONFIRM` 命中 `INIT` 或 `FAILED`（均为非终态，PAY6 / PAY16）时不短路，继续走 ③ 执行模拟扣款**（此即“同一支付单失败后重试”路径，不得因幂等而永久返回 FAILED）——"重开"是另一个 `biz_no`（`seq+1`）的新请求，由 order-svc 发起并受 PAY17 准入校验，二者不得混为一谈；③ **执行并落库**（同一事务内写入），UNIQUE 冲突等价于命中 ②；④ **写缓存（处理后）** **仅终态（`SUCCESS` / `CLOSED` / `REFUNDED`）结果**写 Redis `pay:idem:{biz_no}:{op}`（TTL 24h）**仅作加速**；`FAILED` 为非终态**不写缓存**（否则 24h 内同单重试被缓存挡住，PAY16）；⑤ **返回响应**。**禁止**"只写 Redis、且在处理之后才写"。PAY7 / PAY8 退款同此规则 |
| PAY6 | gRPC `ConfirmPay`（模拟用户在第三方收银台点击付款）— 入参 `payment_no` + `pay_token`。**必须校验 `pay_token`**：用服务密钥（`PAYMENT_HMAC_KEY`）对 `{payment_no}\|{amount}\|{expire_at}` 计算 HMAC-SHA256 并校验未过期（防绕过收银台直调，方案 §5.4）。**仅当支付单为 `INIT` 或 `FAILED` 且未过期时执行模拟扣款**；`SUCCESS` 返回原结果，`CLOSED` / `REFUNDED` / 已过期返回 `FailedPrecondition`。付款模拟 **90% 成功 / 10% 失败**；成功落 `trade_no` + 终态 `SUCCESS`，**并发布 Kafka `payment.succeeded`**；失败落 `FAILED`（**非终态**，可对同一 `payment_no` 重试 `ConfirmPay`，也可重开新单，见 PAY17） |
| PAY7 | gRPC `Refund`（模拟 `alipay.trade.refund`）— 入参 `refund_no`（= `{biz_no}-REFUND-{seq}`）/ `biz_no` / `amount` / `reason` / `idempotency_key`。**同步返回结果**并发布 `payment.refunded`。**取消类退款一律用确定性 `refund_no = {biz_no}-REFUND-CANCEL`**（取消编排与 `auto_refund_after_cancel` 两条路径共用，防止两路径各取不同 `seq` 生成不同单号、绕过 `refunds.refund_no` UNIQUE 造成双重退款）；两条路径另须"退款前按 `biz_no` 查 `refunds`、存在已受理 / 成功退款即跳过"作为第二道防线 |
| PAY8 | Refund 实现：查原支付记录 → 写 refunds → 更新原支付 `status=REFUNDED`。幂等键为 `refunds.refund_no` UNIQUE（**不用 `{order_id}-{payment_type}-REFUND` 拼接键**） |
| PAY9 | Saga 补偿：订单取消时由 order-svc 调 `Refund` 退定金 / 尾款。**退款金额 = 该支付单 `SUCCESS` 金额**（MVP 全额退，不支持部分退款） |
| PAY10 | gRPC 接口仅供 order-svc（业务编排）与 gateway（`GetPaymentStats` Dashboard）调用，**客户端不直接访问** |
| PAY11 | gRPC `QueryPayment` — 入参 `biz_no` 或 `payment_no`，四个用途：① 超时后查询支付结果（区分"超时但成功"和"超时但失败"）；② **前端收银台/订单页轮询拿终态**（异步事件可能延迟，不能只等 WebSocket）；③ **惰性关单**：发现 `NOW() > expire_at` 且仍为 `INIT` → 置 `CLOSED`（幂等 UPDATE）并发布 `payment.closed`；**读路径承担写副作用，故经 REST 暴露的 `QueryPayment` 端点（§9.3）响应头一律 `Cache-Control: no-store`，且惰性关单与兜底推进必须幂等、重复调用无副作用**；④ **order-svc 查单兜底推进的数据源**（OR4）；⑤ **处理中判定**：`pay:idem:{biz_no}:CONFIRM` 占位为 PENDING（有 `ConfirmPay` 在飞）时返回 `IN_PROGRESS`，取消编排据此拒绝取消（方案 §四 / OR7）。**不设专用定时扫描器**（订单侧 `PENDING` 长期滞留由卡单扫描 48h 阈值自动取消兜底，EV8） |
| PAY12 | gRPC `ClosePayment`（模拟 `alipay.trade.close`）— 入参 `payment_no`，**在飞判定：CAS 前先查 `pay:idem:{biz_no}:CONFIRM`——为 `PENDING`（有 `ConfirmPay` 在飞）时返回 `Aborted`（处理中），由调用方稍后重试，不得关掉正在被确认的单**（与 QueryPayment PAY11 ⑤ / OR7 取消拒判同口径）；**条件更新（CAS）**：`UPDATE ... SET status='CLOSED' WHERE payment_no=? AND status='INIT'`；affected rows = 1 → 发布 `payment.closed`；**= 0 → 回读当前状态**（回读分支穷尽非-INIT 态，因 CAS 仅匹配 INIT）——`SUCCESS` 返回 `FailedPrecondition`（调用方转 `Refund`，**禁止覆盖 `SUCCESS`**）、`CLOSED` 视为幂等成功、`FAILED` / `REFUNDED` 返回当前状态。订单侧收到后**保持 `PENDING`**，可重开支付单（方案 SE11）。**无 `QueryRefund` 方法**：`Refund` 同步返回结果，不模拟异步退款与退款查单（PAY19） |
| PAY13 | Kafka（**直接发布，不入 Outbox**）：`payment-events` 三类支付结果事件——`payment.succeeded`（SE10）/ `payment.closed`（SE11）/ `payment.refunded`（SE12）。**仅 order-svc 消费**：收到 `payment.succeeded` → product-svc 优惠券模块 `RedeemCoupon` 核销 → 推进订单状态（定金：PENDING → CONFIRMED；尾款：SHIPPED → COMPLETED）→ 发布通知 #4（定金）/ #19（尾款支付成功即订单完成，两者为同一时刻、共用一条通知）。payment-svc 不持有订单数据、无 user-svc 调用路径，无法解析 `target_user_ids`（GC18），故不直发通知。**事件仅作加速器**：直接发布可能丢失/延迟，order-svc 在查单路径上做**兜底推进**（见 OR4）；**notify-svc 不消费本 topic** |
| PAY14 | 审计日志：支付单创建、支付成功 / 失败、关单、退款、重开超限、幂等重放命中 |
| PAY15 | gRPC `GetPaymentStats` — Dashboard（支付金额/成功率/退款金额/数量） |
| PAY16 | **支付单状态机（5 态）：** `INIT`（已受理待付款，未过 `expire_at`，**非终态**）→ `SUCCESS`（付款成功、已落 `trade_no`，终态）/ `FAILED`（模拟扣款失败，**非终态**）/ `CLOSED`（过期或主动关单，终态）/ `REFUNDED`（已退款，终态）。**`IN_PROGRESS` 非持久状态**：由 `QueryPayment` 在处理中占位命中时派生返回（PAY11 ⑤），不落库 |
| PAY17 | **重开与上限（幂等键与重开的分工，方案 §5.4）：** **`seq` 由 order-svc 递增**（它持有本地支付单台账，O1 `order_payments`）并写入 `biz_no`；**同一 `biz_no` 永远只对应一张支付单**——重放一律走 PAY5 ② 返回原结果，**绝不派生新单**（否则一次网络重试就多一张单）。`biz_no` 未出现过（即 order-svc 发起的重开）时，payment-svc 按 `(order_id, payment_type)` 取 `seq` 最大的既有单做**准入校验**：`INIT`（未过期）或 `SUCCESS` → **不新建**，返回该原单（附 `reopen_rejected` 原因，order-svc 据此纠正本地台账）；`FAILED` / `CLOSED` / `REFUNDED` → 落新单（要求 `seq` = 最大 seq + 1，不连续则 `InvalidArgument`）。同一 `(order_id, payment_type)` 累计上限 **5** 张，超出返回 `FailedPrecondition` + `payment_reopen_exhausted_total` 递增，转人工处理（AD76） |
| PAY18 | **金额与币种口径：** MVP 单币种 **USD**，`currency_code` 在订单、支付单、优惠券、区域定价上均落库并透传，不做汇率转换（区域定价配置的就是 USD 单价）；金额类型 `DECIMAL(12,2)` 四舍五入到分（不用浮点、不转换为分）；定金 `deposit_amount = ROUND(total_amount × 0.30, 2)`，尾款 `balance_amount = total_amount − deposit_amount`（减法消除舍入差额） |
| PAY19 | **不做清单：** ① 不模拟异步退款与退款查单（`Refund` 同步返回）；② 金额不改为分（int64），统一用 decimal 元；③ 不做对账文件与差错处理；④ 不做支付方式差异（PAYPAL / ALIPAY / T_T 仅展示字段） |

gRPC Health Checking Protocol。超时 3s（客户操作路径 `CreatePayment` / `ConfirmPay` 由 order-svc 调用前手动覆盖为 5s）。**调用方不设熔断器**（`QueryPayment` 为支付链路唯一裁决通道，理由见方案 §11.4）；`ConfirmPay` / `Refund` / `CreatePayment` 非幂等永不重试，`QueryPayment` 只读可重试 2 次。

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, gateway]`。提供 `CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` / `GetPaymentStats`（**无 `QueryRefund`**）。

### 4.5 ca-svc — 合同与签章模块（:8086，纯 gRPC）

合同模块与 CA 证书模块（§4.3）**同进程同库**（`ca_db`）、共用同一 `*grpc.Server` 与拦截器链；签章时的验签为**进程内本地调用**（不计 gRPC 跳数、不入弹性表）。

| # | 需求 |
|---|------|
| CT1 | 数据库迁移：contracts / signatures 表（落 **ca_db**，随 ca-svc 迁移执行，**无独立 `contract_db`**）。**`signatures` 必须含 `order_id ... UNIQUE`**——CT8 要求签章以 `order_id` 幂等（同一订单重复签章返回已有签名数据，不重复写入），唯一索引是该幂等的数据库层保证，不能只靠应用层判空 |
| CT2 | gRPC `ContractRender` — **无状态合同 HTML 渲染**（Go 模板，非 PDF）。order-svc 传入全部渲染数据（客户名与地址、销售名取自 order-svc 本地冗余；产品名 / 规格 / 单价取自下单时已落库的**服务端实时价快照**；数量 / 总金额 / 支付条款取自订单明细；**质量等级取自 `orders.quality_standard`，随订单渲染进合同条款**——质量是交付承诺的一部分，客户看到的合同必须与其下单时所选一致），合同模块直接渲染、**不回查其他服务**。**渲染前不再二次校验价格**（全程唯一一道实时价校验在创建订单落库前，CR2）。渲染后计算 `canonical_text`（模板输出的 UTF-8 原文字节，不含 `signed_at` / IP / 签名值等签署时才产生的字段）→ `document_hash = SHA-256(canonical_text)`（32 字节）→ 落库合同 `status=generated`，**不发任何事件**（CT9）。以 `order_id` 幂等。**请求必须携带 `customer_id` 与 `order_id`**：用于合同与订单 / 客户的归属关联（审计与按客户查询），**不用于通知路由**——渲染数据里的客户名是展示用字符串、不是可路由的用户 ID |
| CT3 | gRPC `SubmitSignature` — 接收 `{cert_id, document_hash, signature, client_ip}`（**`client_ip` 由 order-svc 在签章 REST 层从 gateway 覆盖后的 `X-Forwarded-For` 首段提取后透传（GW2）——ca-svc 为纯 gRPC 被调方、无 HTTP 层，不得自行取值；缺失或非法 → `InvalidArgument`。CT4 的签名 IP 落库以本字段为唯一数据源**）→ **先自行重算 `canonical_text` 的 SHA-256 并与客户端提交的 `document_hash` 比对，不等即拒绝（`InvalidArgument`，不落库、不验签）** → 比对通过后**校验证书归属**：`cert.user_id == 合同 customer_id`，不一致即拒绝（`PermissionDenied` + 审计 `action=sign_contract result=cert_owner_mismatch`，方案 §5.2）；归属通过后**同进程本地调用** CA 模块 `VerifySignature` 验签（CA3 四段判定）。**签名算法固定 RSASSA-PKCS#1 v1.5 + SHA-256**（与 CA3 的 `rsa.VerifyPKCS1v15` 对齐）。比对失败 → WARN + 审计 `action=sign_contract result=hash_mismatch`；成功 → 审计 `action=sign_contract resource=order:{id} result=signed`。**签约数据契约（`signing_payload` 与 `document_hash` 关系的唯一定义处，CL2 / CL37 同步）：** ① `canonical_text` = 模板输出 UTF-8 原文字节（CT2）；② `document_hash` = `SHA-256(canonical_text)`，32 字节二进制，随 `GET /orders/{id}/contract` 以 hex 字符串下发；③ **`signing_payload` 即该 32 字节 `document_hash` 本身**——响应中与 `document_hash` **同以 hex 字符串下发，客户端签名前先 hex 解码为 32 字节**（编码口径不钉死会令两端签名输入不一致）；客户端执行 `crypto.subtle.sign({name:"RSASSA-PKCS1-v1_5", hash:"SHA-256"}, privateKey, document_hash_bytes)`（`hash` 为 WebCrypto `RsaSsaParams` **必填成员**，省略即 TypeError；SHA-256 作用于 `document_hash` 后再签名），与 CA3 第 ④ 段 `SHA256(document_hash)` 的输入一致；④ 服务端以自行重算的 `document_hash` 验签，落库签名数据用服务端计算值（CT4） |
| CT4 | 签名数据存储：**服务端计算的 `document_hash`**（非客户端提交值，后者仅用于比对不落库）+ 时间戳 + IP（**取自 `SubmitSignature` 请求的 `client_ip` 字段——由 order-svc 从 gateway 覆盖后的 `X-Forwarded-For` 首段提取后透传（GW2 / CT3），不得落 gateway / order-svc Pod IP，否则审计取证失真**）。合同内容签署后必须冻结不可编辑 |
| CT5 | 合同状态机：`generated`（渲染落库）→ `signed`（签章完成、内容冻结）→ `voided`（作废）。**无 `draft` 态**——合同只在 `POST /api/v1/orders` 编排内一次性渲染落库，无"先建草稿再渲染"的两步 |
| CT6 | gRPC `VoidContract`：订单取消时标记合同作废（OR7 Saga 补偿）。**幂等与缺失分支：以 `order_id` 定位合同——已 `voided` → 幂等成功返回；`generated` / `signed` → 置 `voided`（`signed` 情形 order-svc 侧置空 `contract_signed_at`，OR7）；合同记录不存在 → 返回 `NotFound`（order-svc 据此视为「无合同、空操作」继续取消编排，不当失败、不计入熔断，G7）** |
| CT7 | 审计日志：合同渲染、签章验证（含 `result=hash_mismatch` / `cert_owner_mismatch` / `signed`）、合同作废 |
| CT8 | 签章重试幂等：以 `order_id` 去重，同一订单重复签章返回已有签名数据（CT1 唯一索引兜底）。**签章不构成订单状态转换**：合同 `status` 在 ca-svc 侧 `generated` → `signed`，订单保持 `PENDING`（方案 §5.2） |
| CT9 | **ca-svc 不发布也不消费任何 Kafka 事件**：无 `contract-events` topic、无「合同已生成」通知。签章完成后 **#6（合同已签章）由 order-svc 发布**（通知绑定销售；合同模块不持有订单上下文、无法解析）。ca-svc **无 Kafka 客户端依赖、不注入 `KAFKA_*` 环境变量** |
| CT10 | gRPC `GetContractStatus` — 入参 `order_id`，返回合同状态（`generated` / `signed` / `voided`），只读、以 `order_id` 幂等，调用方白名单含 order-svc。**不在消费热路径上**：PENDING → CONFIRMED 的推进判据为 order-svc 本地 `orders.contract_signed_at`（OR4 / 方案 §5.2），本 RPC 供审计、对账、争议查询与契约测试使用 |
| CT11 | PDF 在**浏览器端**生成（jsPDF / `window.print()`）+ 签名可视化叠加，合同模块不做 PDF 生成 |
| CT12 | **提交链路：** 客户端 → gateway → **order-svc（REST）** → **ca-svc（gRPC）**。ca-svc 不暴露 REST，浏览器不直接调用 ca-svc |

> **弹性（方案 §11.4）：** order-svc → `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus` **最多重试 2 次**（签章以 `order_id` 幂等、渲染无副作用），超时 **5s**，独立熔断器实例（连续失败 5 次 → 熔断 30s）。
>
> **超时传播：** order-svc 设 5s → 合同模块取 `time.Until(deadline)` 作为进程内验签调用的预算；验签为本地调用，不另设超时。
>
> **gRPC 被调方：** 与 CA 模块共用 `*grpc.Server` 与 `grpcx.ServiceAuthInterceptor`，白名单 `[order-svc, user-svc]`（CA8）；合同模块三个方法仅 order-svc 调用。**合同模块不作为 gRPC 调用方**（验签为进程内本地调用），无额外连接管理。

### 4.6 sourcing-svc — 采购寻源竞价（:8084）

| # | 需求 |
|---|------|
| S1 | 数据库迁移：sourcing_requests（含 **`order_id VARCHAR(36) NOT NULL`（关联订单，S2 生成时自 `order.confirmed` payload 写入并建索引；是 SE2 `sourcing.review.started` 与 SE3 `sourcing.supplier.selected` 事件回填 `order_id`、以及 S17 消费 `order.cancelled` 时「订单 → 寻源单」映射的唯一来源——缺此列则寻源与订单在数据层无从关联，EV1 / EV2 / S16 / S17 全部断裂）** + `status VARCHAR(32) NOT NULL DEFAULT 'OPEN'` 竞价状态列 + `deadline DATETIME NOT NULL`（报价截止时间，S2 生成时写入，见 S7）+ `quote_deadline_notified_at DATETIME NULL`（#8 已发标记，S7 幂等去重载体）+ `sales_id VARCHAR(36) NULL`（绑定销售，S2 生成时自 `order.confirmed` payload 写入，供 S16 解析 #10 的绑定销售 `target_user_ids`，方案 §七；**客户无绑定销售时为 NULL，S16 据此不解析销售侧 `target_user_ids`**（按 CR2 ① 无绑定销售即阻断创建，该情形不可达，本分支为防御性口径））+ **`categories JSON NOT NULL` 目标材质集合（订单涉及的全部 L1 材质 code 数组、去重，与供应商标签同粒度，见 U9/S4；单供应商约束下用 JSON 数组存多材质，不另建关联表） + `items JSON NOT NULL`（**订单明细快照** `[{product_name, spec, qty}]`，取自 `order.confirmed` payload 的 `items[]`，S2 生成时随行写入——SP9 与 AD34 的"数量 / 规格"的唯一数据源） + `quality_standard TINYINT UNSIGNED NOT NULL` 质量要求**——枚举与 user-svc U9 同款 6 值，**取自 `order.confirmed` payload 的 `quality_standard`（= 订单级质量要求，O1 / CR2）**，S2 生成时随行写入；**本列是 S4 ③ 匹配判据的比较基准**（不再是恒 0 的预留位）；**不设默认值**——payload 必携，缺失即视为事件非法（按 GC16 重试 / 死信，不静默取 0））/ bids / **suppliers（主数据副本表）**：`supplier_id` PK / `name` / `status` / `updated_at`，消费 S22 全量覆盖；`manual`（名录指定）只从本副本选 `status=active` 供应商 / supplier_tags（**能力标签副本表**：`supplier_id`/`category`/`quality_standard TINYINT UNSIGNED`/`updated_at`，PK `(supplier_id, category)`，消费 S5 全量覆盖同步，无 id 无 status——标签仅由管理员维护（user-svc U9/U20），**账号有效性一律以 suppliers 副本的 `status` 为准**：匹配（S4）与名录指定（S11）都必须 join `suppliers.status='active'`，**不得因标签副本无 status 就跳过该过滤**（否则已禁用供应商仍会被匹配并收到 #7）） / **`sourcing_invitations`（邀约快照表，方案 §3.3）**：`sourcing_id` / `supplier_id` / `invited_at`，PK `(sourcing_id, supplier_id)`，S2 生成寻源单时按 S4 匹配结果**一次性写入并从此不变**——它是"进行中竞价使用快照"的落地物，也是 #7 收件人、#8「未报价供应商」（= 本表 − bids）、供应商 Portal「待报价列表」与寻源详情可见范围（§9.4 SUP 视角）的**唯一依据**；标签或账号状态后续变化均不回溯已生成的寻源单） / outbox / outbox_dead_letter / processed_events 表 |
| S2 | 消费 Kafka `order.confirmed` → **按订单生成单个采购需求单**（不是按订单明细逐行）：`categories` 取该订单 `order_items` 的 `category` 快照**去重集合**；**`quality_standard` 取自 payload 的 `quality_standard`**（订单级质量要求，O1 / CR2，S4 ③ 的匹配门槛）；**`deadline` 在生成时写入**：`created_at + SOURCING_QUOTE_WINDOW_HOURS`（默认 72h，配置项，S7）；**`sales_id` 在生成时写入**（取自 `order.confirmed` payload——供 S16 选定后解析 #10 的绑定销售 `target_user_ids`，方案 §七）；**`items` 在生成时写入**（取自同一 payload 的 `items[]` 明细快照——供应商报价所需的数量 / 规格的唯一数据源，SP9；S4 匹配不使用本列）；**`order_id` 在生成时写入**（取自同一 payload 的 `order_id`，建索引——SE2 / SE3 事件回填与 S17 订单→寻源单映射的唯一来源，S1）；**邀约快照在同一事务内写入**：按 S4 匹配出的供应商集合逐行写 `sourcing_invitations`（S1），空集合时不写行、寻源单照常落 `OPEN` 并 WARN + 不发 #7（无人可通知，等 deadline 后按 <3 家路径走 manual 指定）。**单供应商约束**：一个订单只允许一个供应商承接，订单与寻源单 1:1 |
| S3 | 生成采购需求单后发布 Kafka 通知 **#7（采购需求已发布）**→ notify-svc → 匹配供应商（**inbox + 邮件；不走 WS**——供应商无需立即行动，方案 §七 通道分层） |
| S4 | 供应商匹配（**全量覆盖**口径，**仅在 S2 生成寻源单时执行一次，结果落 `sourcing_invitations`**）：基于本地供应商副本，须**同时**满足 ① **材质全量覆盖**——订单材质集合 **⊆** 供应商标签材质集合（缺一种即不匹配，**不得降为单 category 精确匹配**）；② **账号有效**——join `suppliers` 副本（S22）取 `status='active'`，待审核 / 已禁用一律排除（与 S11 manual 名录同一门槛；标签副本无 status 不等于免过滤，S1）；③ **质量等级覆盖**——供应商在**订单涉及材质行上的最低 `quality_standard`** ≥ 寻源单 `quality_standard`（数值比较：0 NONE < 1 SGS < 2 ISO9001 < 3 CE < 4 FDA < 5 LFGB）。**取"最低"而非"任一"**：只要在任一所涉材质上不达标即整体不匹配（与 ① 的"全量覆盖"同口径）。寻源要求的来源是订单（O1 / CR2 / S2），默认 SGS——**故"无认证（0 NONE）"的供应商在默认质量下不进入匹配**，只有客户主动选 NONE 才会收到其报价。打标与寻源均为 L1 材质粒度；标签与账号状态变更**仅对新寻源生效**，进行中竞价一律以 `sourcing_invitations` 快照为准（S1）。无标签供应商不被匹配 |
| S5 | 消费 Kafka `user.supplier_tag.changed` → 同步本地供应商标签副本 |
| S6 | 供应商报价 REST：价格+交货期，**先校验报价者在该寻源单的 `sourcing_invitations` 内（否则 403，与详情端点 §9.4 同款邀约校验——未被邀约供应商不得报价，GC8 归属）**，再校验报价截止时间（按 `deadline` 而非 `status`，S7） |
| S7 | 报价截止：超时自动截止 → 触发评分排序（S8）。**`deadline` 前 2h** 发布 Kafka 通知 **#8（报价即将截止）**（同寻源单仅一次——**幂等载体为 `sourcing_requests.quote_deadline_notified_at`（S1）：leader 定时器按 `WHERE quote_deadline_notified_at IS NULL AND deadline BETWEEN NOW() AND NOW()+2h` 选取、发布后同事务回写该列，杜绝多副本 / 多轮重发**）→ notify-svc → **未报价供应商（inbox + WS**，接收方须在 deadline 前行动**）**。**定时器必须做 Redis `SETNX` leader 选举**（`SETNX lock:cron-leader-sourcing {instance_id} EX 30` + leader 每 10s 续约，续约与释放用 Lua 校验 value，GC28）——多副本下不选举则每个副本都会触发截止判定，导致重复排序与重复发布事件。**截止判定 + 评分排序（S8）+ 转 `UNDER_REVIEW` 在同一次 leader 执行内同步完成，不留 `CLOSED` 中间态**；排序失败则保持 `OPEN` 由下次执行重试（`deadline` 判定幂等；报价 REST 按 `deadline` 校验而非 `status`，停在 `OPEN` 不重开报价窗口），连续失败经 `sourcing_ranking_failed_total` 指标暴露 |
| S8 | 加权评分排序：**价格 65% + 交货期 35%**,子分各自归一化到 `[0,1]`：`price_score = min_quote_price / quote_price`、`lead_time_score = min_lead_days / quote_lead_days`，`score = 0.65 × price_score + 0.35 × lead_time_score`；报价价格 ≤ 0 或交期 ≤ 0 视为无效报价剔除；同分按 `quote_price` 升序、再按提交时间升序，取前 3 为 Top 3 |
| S9 | **仅当有效报价 ≥ 3 家时才排序**；有效报价 **< 3 家（含 0 家）→ 不排序**，直接转 `UNDER_REVIEW` 并发布同一事件（`quote_count` < 3、`top3=[]`；报价照常展示供参考）。**`quote_count` 口径（S12 / S13 / S15 同款，本条为权威定义）：一律指有效报价数**（价格 ≤ 0 或交期 ≤ 0 的无效报价按 S8 剔除、不计入）——若按全部报价计数，"4 家报价 2 家无效"时 S9 走 <3 分支不排序、而 S12 的 ≥3 校验分支拿到空 `top3`，选定校验自相矛盾 |
| S10 | Schema **不设** `on_time_rate` / `quality_pass_rate` 列（随 S8 一并删除，不留空壳列） |
| S11 | **供应商选定由高级管理直接执行**（`POST /api/v1/sourcing/{id}/select`，`RequireRole(senior_admin)`）：**两种情况、无第三种**——① 有效报价 ≥ 3：`selection_source=top3`，**只能从 Top 3 内**指定；② 有效报价 < 3：`selection_source=manual`，**直接从供应商主数据副本名录**指定（仅 `status=active`，无同步 gRPC 依赖）。**两条路径均无销售审阅、无审批环节**（`management_directed` 已废弃，不再存在"有排序却跳过 Top 3"的分支）。选定后写 `sourcing_requests.supplier_id` + 转 `SUPPLIER_SELECTED` + 同事务 Outbox 发布 `sourcing.supplier.selected`（S16）。**销售对寻源全流程只有查看权**（后续出运登记等动作仍由销售执行） |
| S12 | 端点实现约束：`select` 请求体含 `supplier_id` + `selection_source`；服务端按寻源单当前 `quote_count` **校验二者一致**（≥3 时目标必须在 `top3` 内、且 `selection_source=top3`；<3 时 `selection_source=manual` 且目标在名录副本中 `status=active`）——不一致返回 `FailedPrecondition`。**前端只在 <3 家时展示名录选择器**，≥3 家时 Top 3 外的供应商不可选（AD38 / AD39） |
| S13 | `UNDER_REVIEW` 的进入条件为「报价截止」而非「排序成功」：`sourcing.review.started` 在两种情况下都发布（payload 含 `quote_count` / `top3`，`top3` 可为空数组），order-svc 消费后统一推进 `SOURCING_REVIEW`，notify-svc 推 #22。**无审批环节、无「排序失败」独立分支**（计算异常仍保持 `OPEN` 由下次定时器重试，S7） |
| S14 | 竞价生命周期状态机（独立于 order-svc，经 Kafka 事件同步）。**4 状态**：`OPEN`（接受报价）→ `UNDER_REVIEW`（已截止，等高级管理选定）→ `SUPPLIER_SELECTED` → 终态；`CANCELLED` 为取消终态。**无 `CLOSED` 中间态**（截止与排序在同一次 leader 执行内完成，S7） |
| S15 | 发布 Kafka `sourcing.review.started`（Outbox，payload **必携 `order_id`**（取自 `sourcing_requests.order_id`，S1——topic 按 `sourcing_id` 分区，order-svc 据此映射回订单推进 SOURCING_REVIEW，EV1）+ `quote_count` / `top3`，`top3` 在不足 3 家时为空数组）→ order-svc 推进至 SOURCING_REVIEW；notify-svc 以**独立 consumer group** 消费推送 **#22（待选定供应商）**→ 高级管理（`target_roles=["senior_admin"]`，inbox + WS）。**无「报价已截止」通知**（截止后无需接收方行动）；**#22 语义为「待选定供应商」**，不区分是否排序 |
| S16 | 发布 Kafka `sourcing.supplier.selected`（Outbox，含 `supplier_id`、`order_id`（取自 `sourcing_requests.order_id`，S1）与中标报价的 **`quote_lead_days`**——order-svc 据此落 `orders.supplier_lead_days`，供 OR11 / SP16 展示交期；`manual` 指定且该供应商无报价时该字段为空，前端显示"—"）→ order-svc 推进至 SUPPLIER_SELECTED；notify-svc 推送 **#10（供应商已选定）**→ 中标 / 未中标供应商 + 绑定销售（`target_user_ids`，inbox + WS）。**中标与未中标共用 #10**——同一事件 `sourcing.supplier.selected` 的两批接收方，一次解析投递；**「未中标」集合口径（本条为权威源）：`sourcing_invitations` 邀约快照全集 − 中标者，无论是否已报价**——被邀约未报价的供应商亦须得知竞价结束（方案 §七「未中标方停止投入」）；不得取「已报价 − 中标者」，该口径会漏发被邀约未报价者；**`sales_id` 为空（客户无绑定销售）时只投供应商侧**（按 CR2 ① 该情形不可达，防御性口径） |
| S17 | 订单取消处理：消费 Kafka `order.cancelled`（方案 SE8）——**按 payload `order_id` 查 `sourcing_requests.order_id`（S1）定位对应寻源单**；**无对应寻源单（订单未过 `CONFIRMED`，如 PENDING 取消 / 卡单自动取消）→ 幂等忽略，不计死信不告警**（此为该事件的常见情形）；`status ∈ [OPEN, UNDER_REVIEW]` → 设为 `CANCELLED` + 发布 **#33（竞价中止）**通知已报价供应商（inbox + WS，须立即停止报价）；`status=SUPPLIER_SELECTED` 且订单未进入 `IN_PRODUCTION` → 释放供应商 + 同样发布 #33 通知中标方；`IN_PRODUCTION` 起不释放（order-svc 此时不发 `order.cancelled`）；`SHIPPED` 后不可取消；`status=CANCELLED` → 幂等忽略 |
| S18 | 与 order-svc 纯 Kafka 异步通信（无同步 gRPC）。里程碑事件一次 publish + 两个 consumer group。Dashboard 用 gRPC `GetSourcingStats` |
| S19 | 审计日志：寻源单生成、报价提交与修改、报价截止与评分排序、供应商选定（含 `selection_source`）、竞价中止。**无「寻源发布」与「竞价审批」审计项**（无手动发布端点、无审批环节） |
| S20 | gRPC `GetSourcingStats` — Dashboard 聚合接口（竞价状态概览 / 供应商参与度 / 完成质量 / 供应商分布） |
| S21 | REST `GET /api/v1/sourcing/suppliers/stats` — 供应商个体竞标成功率（supplier_id / total_bids / wins / win_rate），前端管理后台供应商管理模块展示。数据来源为 sourcing-svc 本地 bids 表 + `sourcing.supplier.selected` 事件，无需跨库 |
| S22 | 消费 Kafka `user.supplier.changed`（方案 SE9）→ **供应商主数据副本全量覆盖**（payload `{supplier_id, name, status, tags[], full_snapshot}`）：`full_snapshot=true` 时清空重建（含无标签供应商；user-svc 每日 00:00 经 Redis leader 选举兜底发布一次，修正 SE6 / SE9 丢失导致的不一致），否则按 `supplier_id` upsert。本副本与能力标签副本（S5）共同支撑匹配（S4）与名录指定（S11 / S12），**保持无同步 gRPC 依赖** |

> **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[gateway]`（order-svc 与本服务纯 Kafka 通信，无 gRPC 入站，见 S18）。提供 `GetSourcingStats`。

### 4.7 order-svc — 订单编排核心（:8083）

订单编排核心。内部 package：`order` / `fulfillment` / `event`（**无 `inquiry` package**——询盘是 notify-svc 的 WS 会话，订单侧无任何业务对象）。

#### 数据库

| # | 需求 |
|---|------|
| O1 | 迁移：orders / order_items / fulfillment_progress / qc_reports / shipping / **saga_compensations** / **order_seq**（OR18 的 Redis 降级序号表） / **order_payments**（支付单本地台账，见本条末段） / outbox / outbox_dead_letter / processed_events / **order_media**（媒体登记表，`purpose` 的唯一落库点，见本条末段）表（**无 `price_adjustments` 表**）。**orders 含 `order_no VARCHAR(20) NOT NULL UNIQUE`**（面向用户的业务单号 `ORD-{yyyymmdd}-{seq}`，OR18 生成；唯一索引是重号的最后一道防线）。**orders 含 `quality_standard TINYINT UNSIGNED NOT NULL DEFAULT 1`**——**订单级质量要求、单值**（一个订单所有明细共享，不做逐行质量）；缺省 `1` = SGS；枚举同 U9 六值（0–5，白名单校验）；来源为 CR2 请求体，消费方：合同渲染数据（CT2）、`order.confirmed` payload → 寻源匹配门槛（S2 / S4）、订单详情与列表展示（OR11 / 前端 CL31 / CL43）。**qc_reports 含 `report_object_keys JSON NULL`**（一次质检可上传多份报告，AD30；单值列无法承载，禁止用逗号拼接字符串）。orders 含 `version INT NOT NULL DEFAULT 0` 乐观锁列，所有状态推进和关键更新通过 `WHERE version = ?` 控制并发，版本冲突返回 409。**order_items 冗余 `product_name`、`spec VARCHAR(255) NOT NULL`（规格摘要，取自 `GetProduct`，PR9）与 `category VARCHAR(64) NOT NULL`（产品所属 L1 材质 code）均为下单时一次性快照**——`category` 供寻源匹配、`spec` + `qty` + `product_name` 组成 `order.confirmed.items[]`（OR6 发布时从本表读出，供 `sourcing_requests.items` 与 SP9 展示），改名 / 改规格事件均不回写（EV3）；**orders 另含下单一次性快照列 `customer_name VARCHAR(128) NOT NULL` / `sales_name VARCHAR(128) NOT NULL` / `delivery_address VARCHAR(255) NOT NULL`**（CT2 合同渲染与 GC18 / U12 / EV3 同名口径的数据源，随 CR3 一次写入，改名不回写）。**另含三列：** `idempotency_key VARCHAR(36) UNIQUE`（客户端 `Idempotency-Key`，OR16）、`prepared_at DATETIME NULL`（合同与定金支付单就绪时间戳，OR17）与 `contract_signed_at DATETIME NULL`（合同签章时间戳，方案 §5.2 的 PENDING → CONFIRMED 本地推进判据）——三列共同承接下单的可重试职责，**不新增任何表**。**orders 另含 `customer_id VARCHAR(36) NOT NULL`（下单者 `user_id`，取自 JWT `user_id`，建索引；随 CR3 写入，OR11 / CT2 / CT3 / GC18 的取值源）；另含金额与券列 `currency_code CHAR(3) NOT NULL`（GC26 / PAY18）、`total_amount DECIMAL(12,2) NOT NULL`（= Σ(original_price × qty) − coupon_amount，PR20 / CR3）、`coupon_id VARCHAR(36) NULL`（CR2 请求体所选券，无券为 NULL——**定金成功后异步 `RedeemCoupon`（PR17）与取消时 `RollbackCoupon`（PR19）都发生在下单请求之后，order-svc 必须持久化本列才能定位该订单所用券，否则核销 / 回滚无数据源**）、`coupon_amount DECIMAL(12,2) NOT NULL DEFAULT 0`（PR20 逐行累计的减免额，OR11 供应商视角裁剪字段）；另含 `sales_id` / `supplier_id` / `inspector_id` 三个可空 UUID 列**（均为"当前负责人"引用、可更新，与 `product_name` 的下单一次性快照口径相反；GC18/N18 要求 `target_user_ids` 由发布方解析，故这三列必需）+ **`supplier_lead_days SMALLINT UNSIGNED NULL`**（中标报价交期，消费 `sourcing.supplier.selected` 时与 `supplier_id` 同事务写入，EV2；OR11 供应商视角与 SP16 "交期"的唯一数据源，manual 指定无报价时为 NULL）。**无 `coordinator_id` 列**。**orders 另含状态时间戳列 `confirmed_at` / `sourcing_at` / `sourcing_review_at` / `supplier_selected_at` / `production_at` / `qc_passed_at` / `shipped_at` / `completed_at` / `cancelled_at`（均 `DATETIME NULL`，随对应状态推进在同一事务内写入；`sourcing_review_at` 由消费 `sourcing.review.started` 推进时写入，EV1）**——9 节点主链映射：`PENDING`=`created_at`、`CONFIRMED`=`confirmed_at`、`SOURCING`=`sourcing_at`、`SOURCING_REVIEW`=`sourcing_review_at`、`SUPPLIER_SELECTED`=`supplier_selected_at`、`IN_PRODUCTION`=`production_at`、`QC_PASSED`=`qc_passed_at`、`SHIPPED`=`shipped_at`、`COMPLETED`=`completed_at`（`CANCELLED`=`cancelled_at`），**本组列是状态时间线（OR11 / CL43 / AD18）的唯一数据源**；「操作历史」（AD18）：非 SA 角色由本组状态时间戳列呈现，SA 视角附加审计日志 `logs-audit-*`（GW5）明细，不另建历史表。

**其余四张表的列定义（O1 权威口径，补 orders / order_items / qc_reports / order_payments 之外的逐列精度）：** ① **`shipping`（每订单至多一行）**：`order_id` / `vessel_name`（船名）/ `voyage_no`（航次）/ `container_no`（柜号）/ `etd` / `remark` / **`bl_object_key VARCHAR(255) NULL`（提单 PDF 对象键，`order-media` 私有桶，FF8 回流复核后落库；#16 payload 的 `bl_object_key` 与下载端点 `purpose=bl` 的唯一取值源）** / `created_at`；② **`fulfillment_progress`**：`order_id` / `stage_name`（工序名称）/ `percent`（完成百分比）/ `remark` / `created_at`（多次追加，AD27 按 `created_at` 倒序）；③ **`saga_compensations`**：`order_id` / `action`（补偿动作）/ `reason`（失败原因）/ **`attempts`（重试次数，上限 10）** / `status`（`RETRYING` / `FAILED`） / `created_at` / `updated_at`（AD75 列表四列的取值源，OR13）；④ **`order_seq`**：`date` PK / `seq`（OR18 的 Redis 降级序号表）；⑤ **`order_media`（媒体登记表，§9.3 下载二次校验 `purpose` 的唯一落库点）：** `order_id` / `object_key`（服务端预生成，GC39；**PK**）/ `purpose`（`qc_report` / `bl`）/ `uploaded_by` / `usable TINYINT(1) DEFAULT 0`（回流 `HeadObject` 复核通过后置 1）/ `created_at` + `order_id` 索引——**在预签名签发时写入**，下载端点据此判 `purpose` 与归属，不得靠 object_key 路径字符串猜测；`qc_reports.report_object_keys` 与 `shipping.bl_object_key` 仍为业务侧关联，与本表并行不冲突。

**`order_payments` 支付单本地台账（方案 §七"支付单引用"）：** `order_id` / `payment_type`（DEPOSIT\|BALANCE）/ `seq TINYINT UNSIGNED` / `biz_no VARCHAR(64)` / `payment_no VARCHAR(32) NULL`（`CreatePayment` 受理后回填）/ `status VARCHAR(16)`（最近一次已知的支付单状态，仅作展示与判断，**权威仍是 payment-svc**；**更新点（必须实现，否则 CR5 补推进与 OR11「SUCCESS 台账行」判据永不成立）：① `CreatePayment` 受理回填 `payment_no` 时置 `INIT`；② 消费 `payment.succeeded` / `payment.closed` / `payment.refunded`（PAY13）时按事件置 `SUCCESS` / `CLOSED` / `REFUNDED`；③ OR4 查单兜底、OR7 取消编排、`payments/latest` 经 `QueryPayment` 回读到终态时同步回写本列——三处均以 payment-svc 返回值为准、幂等 CAS**）/ `created_at`，**PK `(order_id, payment_type, seq)`** + `biz_no` UNIQUE。用途三个：① `GET /orders/{id}/payments/latest`（OR4 查单兜底推进）据此取"该类型最大 seq 的 `payment_no`"再调 `QueryPayment`；② 重开时据此算 `seq+1` 并生成新 `biz_no`（PAY17：`seq` 由 order-svc 递增，同一 `biz_no` 绝不派生第二张单）；③ 取消编排（OR7）定位应查 / 应关 / 应退的支付单。**创建支付单前先写台账行（同一事务外的前置步骤），受理成功后回填 `payment_no`**；写台账失败即不调 `CreatePayment`（否则出现无引用的支付单）。**幂等续跑（OR16 ④⑤⑥ 重入）时按 PK `(order_id, payment_type, seq)` 复用既有台账行**——PK 冲突即视为已写、继续调 `CreatePayment`（同一 `biz_no` 由 payment-svc 幂等返回原单），不得因台账已存在而跳过编排步骤 |

| 列 | 赋值时机 | 依赖它的通知与用途 |
|---|---|---|
| `sales_id` | **确认订单（创建 `PENDING`）时**写入，数据源为 user-svc 的客户绑定关系（CR3）；**创建后不随客户换绑（U17）回写**（历史订单保留下单时的销售路由，换绑只影响新订单与新会话 N42；GC18「可更新」仅指 `supplier_id`（EV2）/ `inspector_id`（OR15）） | #4 / #6 / #12 / #13 / #17 / #19 / #30；并随 `order.confirmed` 传给 sourcing-svc 供 #10 解析；**`sales_id` 为空时上述通知跳过并记 WARN**（无路由目标，N5；按 CR2 ① 该情形不可达，防御性口径） |
| `supplier_id` | 消费 `sourcing.supplier.selected` 推进至 SUPPLIER_SELECTED 时**同事务**写入（EV2） | #11 / #17 / #19 / #30；供应商 Portal 按自身过滤订单数据（SP6 / SP15 / GW7） |
| `inspector_id` | 供应商选定之后由管理 / 高级管理指派（OR15），可为空 | #11 / #17（未指派则不推送该类通知） |

#### 确认订单（create）

| # | 需求 |
|---|------|
| CR1 | **唯一入口 `POST /api/v1/orders`（确认订单）：单请求内一次性创建 `PENDING` 订单，无草稿态**（`PENDING` 为入口状态）。前置的客户行为——在线询盘（notify-svc WS 会话）与选品加询价车（Alpine.js `localStorage`，MVP 不持久化到服务端）——**两步不分先后、均在客户端自由进行，不产生任何服务端对象**。**无「生成询盘单」环节** |
| CR2 | **请求体字段（本条为 `POST /api/v1/orders` 入参口径）：** `items[]`（`product_id` / `qty` / `snapshot_price`）+ `coupon_id`（可选）+ **`quality_standard`（可选，0–5 六值枚举，**缺省 `1` = SGS**；**订单级单值、所有明细共享**——`ValidQualityStandard` 白名单校验、越界 400；随 CR3 落 `orders.quality_standard`，并作为 `GetProductPrice` 入参与 `order.confirmed` payload 的取值来源，O1 / OR6）** + **`delivery_address`（必填，`VARCHAR(255)`，合同抬头与发货使用的收货地址快照，随 CR3 落 orders 列）**；**不收 `payment_method`**（CR4 固定默认值）。**只读校验前置于落库（顺序不可颠倒）：** ① 调 user-svc `GetUser` 取客户 `name` / 绑定 `sales_id` / `region_id`（凭据为 JWT `user_id`；无绑定销售 → 阻断创建，提示先联系销售），**并针对 `sales_id` 再次 `GetUser` 取绑定销售的 `name`（两次调用构成 `customer_name` / `sales_name` 的服务端权威快照来源，U10；CR2 请求体不得接收任何姓名字段）**；② **并行**调 product-svc **`GetProduct`**（取 `product_name`、规格摘要 `spec`、产品所属 L1 `category` code 快照与 **`moq`**，PR9；非在售产品由 PR9 返回 `FailedPrecondition`（"产品未上架"）天然拒绝，本步无需额外分支）+ **`GetProductPrice`**（**按请求的 `quality_standard` 与 ① 取到的 `region_id` 取**服务端实时价 `original_price = ROUND(base_price × 区域系数 × 质量系数, 2)`，PR9 / PR13 / PR23）（**errgroup 并行 + 请求整体 deadline 10s**，禁止串行逐行——方案 §12.2），与客户端提交的 `snapshot_price` 比对；**逐行校验 `item.qty ≥ moq`（PR1 / PR9），不满足 → `InvalidArgument`（400）+ 逐行差异明细，`result=moq_not_met`，不落库、不消耗幂等键（与 `price_mismatch` / `coupon_invalid` 同口径记 WARN + 审计，CR8）**；③ product-svc `ValidateCoupon` 核验优惠券（**只读不核销**，与 ② 同一服务但为**两次独立 gRPC 调用**，不合并）。①②③ 任一失败 → 直接返回业务错误 + 最新价，**不落库、无订单行、不消耗幂等键**（客户修正后可用同一键重试）。**禁止静默沿用客户端价、禁止静默覆盖**；失败记 WARN + 审计 `action=create_order result=price_mismatch` / `coupon_invalid` / `sales_unbound` |
| CR3 | **落库（事务内不做任何网络调用，避免长事务持锁跨 gRPC）：** INSERT `orders`（`status=PENDING`、`prepared_at=NULL`、`sales_id`（= CR2 ①）、**`quality_standard`（订单级质量要求，取值见 CR2 请求体，缺省 1）**、**`customer_id`（下单者 `user_id`，取自 JWT `user_id`；OR11 归属过滤、CT2 / CT3 合同归属、GC18 客户端 `target_user_ids` 解析的唯一取值源）、`customer_name` / `sales_name`（下单一次性快照，**服务端权威来源为 CR2 ① 的两次 `GetUser`，禁止由客户端提交**）、`delivery_address`（下单一次性快照，三者中唯一由 CR2 请求体提交的字段）**、`idempotency_key`、`currency_code`、`total_amount`、**`coupon_id`（CR2 请求体所选券，可空）、`coupon_amount`（取自 `ValidateCoupon` 响应，PR16 出参契约；无券为 0，order-svc 不重算）**）+ `order_items`（服务端实时价快照 `original_price` / `product_name` / **`spec`** / `category` / `qty`）→ COMMIT。`total_amount = Σ(original_price × qty) − coupon_amount`（PR20） |
| CR4 | **落库后编排：** ④ ca-svc `ContractRender` 生成合同 HTML（以 `order_id` 幂等，**不发事件**，CT9）→ ⑤ **先写 `order_payments` 台账行**（`payment_type=DEPOSIT`、`seq=1`、`biz_no={order_id}-DEPOSIT-1`，O1）再调 payment-svc `CreatePayment`（DEPOSIT，`timeout_minutes=30`，**`payment_method` 由 order-svc 填固定默认 `ALIPAY`** —— MVP 三渠道走同一套模拟流程（PAY4），`POST /orders` 请求体不收该字段、收银台亦无改选途径（CR6 / CL32），以此消除"输入来源未定义"的缺口；以 `biz_no` 幂等）取 `payment_no` / `pay_token` / `expire_at` → ⑥ `UPDATE prepared_at=NOW()` → 返回订单 + 支付凭据。④⑤⑥ 任一失败 → 订单停在 `PENDING` 且 `prepared_at IS NULL`，客户以同一 `Idempotency-Key` 重试即幂等续跑剩余步骤（OR16）；长期滞留由卡单扫描 **48h 阈值自动取消**（EV8） |
| CR5 | **签章是 `PENDING` 内部的独立请求，不构成状态转换**（方案 §5.2）：`GET /api/v1/orders/{id}/contract` 取合同 HTML + `signing_payload` + `document_hash` → 浏览器 Web Crypto 签名（**必须用户手势触发**，签名前弹确认框显示订单号与 `document_hash` 前 8 字节；禁止客户端对 HTML / DOM 自行求哈希）→ `POST /api/v1/orders/{id}/contract/signatures` → ca-svc `SubmitSignature`（CT3）→ 成功后 order-svc **在同一请求内写 `orders.contract_signed_at = NOW()`**（PENDING → CONFIRMED 推进的本地判据，方案 §5.2）并发布 **#6（合同已签章）**通知绑定销售。**补推进触发点（必须实现）：** 写时间戳后须检查 `order_payments` 台账——若该订单 `DEPOSIT` 类型已存在终态 `SUCCESS` 的行（「先付款后签章」倒序情形，OR4 允许该中间态存在），**就地执行与 OR4 完全相同的推进逻辑**（经 `QueryPayment` 确认 SUCCESS → `RedeemCoupon` → 乐观锁推进 CONFIRMED → 发布 #4），幂等且重复调用无副作用。缺此触发点时该订单的消费路径已用尽，除前端再次查单外无任何自动重试，将滞留 `PENDING` 直至 EV8 ① 的 48h 卡单扫描对其执行自动取消退款。`PENDING` 语义为「**已就绪待签章待付款**」 |
| CR6 | **定金支付：** 收银台由 gateway SSR 渲染（GW12，扮演第三方网关页面），客户点「确认付款」→ `ConfirmPay`（90% 成功 / 10% 失败，失败可在同一支付单重试）→ 成功发布 `payment.succeeded` → order-svc 消费 → 本地判据合同已签（`contract_signed_at NOT NULL`，OR4）+ product-svc `RedeemCoupon` 核销 → 推进 `CONFIRMED` → 发布 **#4（定金支付成功）**通知绑定销售（OR4）。**核销失败**（券被并发抢用）→ Saga 补偿：退定金 + ca-svc `VoidContract` + 自动取消订单（走 OR7 的 PENDING 取消路径）→ 发布 #30 提示重新下单（OR13）。客户取消 / 超时 → `ClosePayment` → `payment.closed`（惰性关单），订单保持 `PENDING` 可重开支付单 |
| CR7 | **销售让利统一走优惠券，无改价分支：** 销售在询盘会话中经 product-svc 优惠券 REST 定向发券（PR15，无需审批），客户在询价车选券下单，`original_price` 全程不变。**无销售改价 / 调价累计控制 / >10% 主管审批 / `price_adjustments` 表 / 改价类通知** |
| CR8 | 审计日志：订单创建（含 `Idempotency-Key` 幂等重放与续跑）、只读校验拒绝（`result=price_mismatch` / `coupon_invalid` / `moq_not_met`）、签章提交、定金支付单创建 |

#### 下单与取消（order）

| # | 需求 |
|---|------|
| OR1 | 状态机：`map[Status][]Status` 硬编码。**10 状态**（`PENDING` 为入口状态，**无草稿态**；质检无独立状态，归入 IN_PRODUCTION）：`PENDING → CONFIRMED → SOURCING → SOURCING_REVIEW → SUPPLIER_SELECTED → IN_PRODUCTION → QC_PASSED → SHIPPED → COMPLETED`，`SHIPPED` 之前任一环节可 → `CANCELLED`。所有模块引用此定义作为单一事实来源。`PENDING` 由创建请求直接写入，`map` 中无以它为目标的常规转换（定金已付但核销失败时订单**保持** `PENDING`，见 OR13）；非法迁移统一返回 `FailedPrecondition`（HTTP 409） |
| OR2 | 支付状态独立维度：PENDING 等待定金 / CONFIRMED~SHIPPED 定金已付 / COMPLETED 全款已付（定金 + 尾款）/ CANCELLED 按取消规则退款。与订单状态解耦；仅 PENDING→CONFIRMED（定金）与 SHIPPED→COMPLETED（尾款）两处需等待支付结果，均为异步等待（消费 `payment.succeeded`） |
| OR3 | 客户视角状态映射：SOURCING/SOURCING_REVIEW/SUPPLIER_SELECTED → 统一"寻源排产中"。映射仅在 handler 层 |
| OR4 | **PENDING → CONFIRMED（异步为主）：** 消费 `payment.succeeded`（定金）→ 本地判据 `orders.contract_signed_at NOT NULL`（方案 §5.2，**无跨服务调用**——ca-svc 故障不影响推进）→ product-svc `RedeemCoupon` 核销 → 推进 CONFIRMED。**价格复核与券核验已在创建请求内前置完成（CR2），本步不再二次校验**。**合同未签** → 不推进，订单保持 PENDING（定金已付、待签章），提示客户先签章；**倒序情形（先付款后签章）的补推进由 CR5 的「补推进触发点」承担**（写 `contract_signed_at` 后就地重走本推进逻辑），不依赖本事件重复投递；两者皆未命中时由 48h 卡单扫描兜底取消退款（EV8）。核销失败（券被并发抢用）→ 退定金 + ca-svc `VoidContract` + 取消订单（PENDING 取消路径，OR7）→ 发布 #30，提示客户凭询价车重新下单（新 `Idempotency-Key`；券未被核销、仍可再次使用）。**查单兜底推进：** order-svc 响应前端查单时，若 `QueryPayment` 为 SUCCESS 而订单仍 PENDING（事件丢失 / 延迟）→ 幂等补推 CONFIRMED（乐观锁版本控制，走同一推进逻辑：含合同已签本地判据与核销）。**兜底退款分支：** 若 `QueryPayment` 返回 `SUCCESS` 而订单已 `CANCELLED` → 不推进状态，按 OR13 ③ 同款执行自动全额 `Refund`（确定性 `refund_no = {biz_no}-REFUND-CANCEL` + 审计 `action=auto_refund_after_cancel`，幂等）——占位键 60s 过期（`ConfirmPay` 超慢）与事件丢失同时发生时，本分支是唯一的自动退款路径。**事件只是加速器，查单才是裁决** |
| OR5 | 签章幂等：ca-svc（合同模块）以 `order_id` 去重 |
| OR6 | CONFIRMED → SOURCING：写入 outbox 发布 `order.confirmed`（payload 含 `order_id` / `sales_id` / `categories` / **`quality_standard`（**取自 `orders.quality_standard`**，订单级质量要求，S1 / S2 的匹配门槛）** / `currency_code` / `total_amount` / **`items[]`（`product_name` / `spec` / `qty`，**发布时从 `order_items` 的下单快照读出**——快照在 CR3 写入，本步只读不再回查 product-svc；`sourcing_requests.items` 的唯一数据源，S1 / S2）**，方案 SE1 的前提），自身同步推进至 SOURCING |
| OR7 | 取消编排（Saga，`PENDING` 路径）：`prepared_at IS NULL`（支付单尚未创建）→ 直接取消；否则先 `QueryPayment`（**按 `order_payments` 中该订单 `DEPOSIT` 类型最大 `seq` 的 `payment_no` 查**，O1）：`SUCCESS` → `Refund` 全额退款；`INIT` / `FAILED` → `ClosePayment`（CAS，冲突回读重决策，PAY12）；`CLOSED` / `REFUNDED` → 直接取消；`IN_PROGRESS`（`ConfirmPay` 处理中，PAY11 ⑤）→ **拒绝取消**（`FailedPrecondition` + 提示"支付处理中，请稍后重试"，方案 §四）。**一律幂等 `RollbackCoupon`**（未核销即空操作——覆盖核销成功但推进未完成的窗口）；**合同存在（`generated` 或 `signed`）时一律追加幂等 `VoidContract`**（无合同记录才空操作；`signed` 情况下 `VoidContract` 成功后置空 `contract_signed_at`，方案 §5.2）。发布 `order.cancelled` + #30 |
| OR8 | 取消规则（4 段）：**PENDING** 可取消，走 OR7；**CONFIRMED ~ SUPPLIER_SELECTED** 可取消 → `Refund`（退定金）+ product-svc 券回滚 + ca-svc `VoidContract`，发布 `order.cancelled` → sourcing-svc 中止竞价（#30 + #33）；**IN_PRODUCTION ~ QC_PASSED** 可取消 → 仅 ca-svc `VoidContract`，**不退定金、不回滚券、不发布 `order.cancelled`**（sourcing 已结束、供应商已投产），#30 仅通知客户 + 销售 + 供应商；**SHIPPED 及之后**不可取消 |
| OR9 | 发布通知 #30（订单已取消）→ 客户 + 绑定销售 +（`supplier_id` 非空时）选定供应商。**投递口径（全区间统一，方案 §四 / SE13）：#30 一律由 order-svc 以独立通知事件 `order.cancelled.notified`（Outbox，`order-events`，payload 已解析 `target_user_ids`）发布，notify-svc 只从该事件推 #30**；服务间事件 `order.cancelled`（SE8）消费方**仅 sourcing-svc**，notify-svc 不消费（双轨理由见方案 §四 / SE13）。`CONFIRMED ~ SUPPLIER_SELECTED` 区间取消另发 #33（竞价中止）由 sourcing-svc 消费 `order.cancelled` 后发布 |
| OR10 | gRPC `GetOrderStats` — Dashboard（订单数/销售额/各状态数量；`prepared_at` 不计入状态维度）。**调用方身份透传（AD9 的前提）：** gateway → order-svc 的 Dashboard gRPC 调用在 metadata 注入原终端用户 JWT（`authorization: Bearer <access token>`，GC50 透传口径），order-svc 侧由 gRPC 拦截器提取并以 `pkg/jwtx` 验签，写入 context 供本接口使用；服务自身持有通过长连接调用时无终端用户 JWT。**统计范围规则（本条为权威口径）：** `role=sales` → 仅统计 `sales_id = 自身 user_id` 的订单（AD9）；`role=inspector` / `admin` / `senior_admin` → 全量（AD9 同口径）；**JWT 未透传（内部调用）** → 返回全量 + WARN；**JWT 已透传但验签失败 → `PermissionDenied`（不降级、不返回全量）**。gateway 若不透传 JWT，则一律退化为全量，此时 AD9 不成立 |
| OR11 | REST API：客户查看订单列表详情（含状态时间线 + 支付状态 + 合同签章入口 + 收银台入口）、销售 / 管理订单管理；供应商按 `supplier_id` 过滤查看自己中标的订单（SP6 进行中订单数 / SP15 采购单列表）。**列表查询参数（本条为权威口径，前端 CL41 / AD17 / AD52 与 SP6 / SP15 均依赖）：** `status`（可重复，多值 OR）、`created_from` / `created_to`（ISO 8601 UTC，各自缺省即该侧不限）、`customer_id`（**仅 `sales` / `admin` / `senior_admin` 可用**，AD52 客户详情的订单历史；`sales` 传入非本人名下客户 → 403）、`page` / `page_size`（GC23）。**归属过滤恒在参数之上**：`customer` 只见本人订单、`sales` 只见 `sales_id=自身`、`inspector` 只见 `inspector_id=自身`、`supplier` 只见 `supplier_id=自身`（且状态限 `SUPPLIER_SELECTED` 及之后；**已选定过该供应商后被 `CANCELLED` 的订单（`supplier_selected_at` 非空）亦可见并标「已取消」——供应商曾收 #10 / #30，不得因取消而从其列表消失**）、`admin` / `senior_admin` 全量——参数只能收窄、不能放宽。**"交期"字段取 `orders.supplier_lead_days`**（O1 / EV2），非实时回查 sourcing-svc。**详情响应必须含当前有效支付单的 `payment_no`**（`DEPOSIT` 类型最大 `seq` 行，存在 `SUCCESS` 台账行时取该行），使整页刷新 / 稍后进入时仍可重建收银台入口（CL32b）；**详情响应还须含质检报告 `qc_reports.report_object_keys` 与提单 `shipping.bl_object_key`（按 `order_media.purpose` 归属），供前端构造 `GET /api/v1/orders/{id}/media/download?object_key=...` 下载链接（CL46 / CL47 / §9.3）——供应商视角只含 `purpose=bl` 的提单键、不含质检报告键（AD30 / SP19）**；**响应必须含 `quality_standard`**（订单级质量要求，O1）——客户 / 销售 / 管理 / 驻场监造均可见；**供应商视角保留该字段**（其报价正是针对该质量要求，不属金额裁剪范围）。**供应商视角字段裁剪（商业边界，必做）：** `role=supplier` 查询订单 / 订单详情 / `GET /api/v1/orders/{id}/payments/latest` 时，响应**剔除** `original_price` / `coupon_amount` / `total_amount` 与支付单金额（定金 / 尾款），仅返回产品名 / 规格 / 数量 / 交期 / 状态——供应商只见与自身报价对应的采购信息，不得见对客户零售价与让利幅度；客户与内部角色不受此裁剪 |
| OR12 | 审计日志：状态推进、编排各步骤（含支付单创建 / 核销）、编排补偿、取消操作、`action=auto_cancel_stuck`、`action=auto_refund_after_cancel` |
| OR13 | **补偿链：** ① 创建阶段（CR4）④⑤⑥ 失败**不触发补偿**——订单停在 `PENDING` 且 `prepared_at IS NULL`，客户以同一 `Idempotency-Key` 续跑（含签章已完成而 `CreatePayment` 失败的情形：合同保持有效，订单取消时由 OR7 追加 `VoidContract`）；② **异步补偿**：`payment.succeeded` 消费后核销失败 → `Refund` 退定金 + ca-svc `VoidContract` + 取消订单（OR7）→ 发布 #30 提示重新下单（券未核销仍可用）；③ **取消与异步支付竞态**：消费 `payment.succeeded` 时订单已为 `CANCELLED` → 不推进状态，立即全额 `Refund` + 审计 `action=auto_refund_after_cancel` + `payment_succeeded_after_cancel_total` 递增。补偿动作与状态变更**同事务**写 `saga_compensations` 表，worker 指数退避重试（1s → 30s，最多 10 次）；耗尽置 `status=FAILED` + `order_saga_compensation_failure_total` 递增 + 管理后台"待人工处理"可见 + ERROR 告警 |
| OR14 | 乐观并发控制：所有状态推进和关键更新携带当前 version，版本不匹配返回 409 |
| OR15 | **驻场监造指派 REST：** `PUT /api/v1/orders/{id}/assignment`，`RequireRole(admin, senior_admin)`；入参 `inspector_id`（须经 user-svc `GetUser`（U10）校验目标用户确为 `inspector` 角色）。**前置条件：订单状态须为 SUPPLIER_SELECTED 及之后**。写入 orders 列，审计 `action=order_staff_assigned`。MVP 仅支持后台人工指派，不实现自动分配规则。**无 `coordinator_id` 入参与列** |
| OR16 | **订单创建幂等（Stripe 式 `Idempotency-Key`）：** 客户端生成 UUID 随询价车存 `localStorage`，请求头携带。**权威判据为 `orders.idempotency_key` UNIQUE（MySQL），不引入 Redis 键**。命中已有行：`prepared_at IS NOT NULL` → 直接返回首次结果（订单 + `payment_no` / `pay_token` / `expire_at`）；`IS NULL` → 续跑编排 ④⑤⑥（CR4）。UNIQUE 冲突等价于命中已有行（并发重试双写以先提交者为准，后者转读）。**键的生成时机（与 FW24 / CL30 同口径）：** 每次**新的下单意图**生成新 UUID——即客户重新勾选并提交询价车、或上一次提交已成功成单（成单后沿用旧键会命中历史订单并返回旧结果）；**同一次提交的重试（超时 / 网络异常 / 重复点击）必须复用原键，不得重新生成**。只读校验失败**不产生订单行也不消耗幂等键** |
| OR17 | **`prepared_at` 就绪标记（nullable 时间戳，不是状态）：** 标记「合同已渲染 + 定金支付单已创建」的就绪点。**不设为状态机状态**：不进转换校验 / 测试矩阵 / Dashboard「各状态数量」；判据只有两种（`IS NULL` / `NOT NULL`）。未就绪订单由卡单扫描 48h 阈值自动取消（EV8） |
| OR18 | **`order_no` 日序号生成器（面向用户的业务单号，方案 §5.1）：** 格式 `ORD-{yyyymmdd}-{seq}`，日期段与序号段均按 `Asia/Shanghai` 计算（与 §3.1 锁定时区一致）。序号由 order-svc 侧**原子序号器**保证同日单调递增、并发不重号：Redis `INCR` 日键（key `order:seq:{yyyymmdd}`，TTL 48h）为主，Redis 不可用时降级 DB 序号表 `UPDATE order_seq SET seq = LAST_INSERT_ID(seq + 1) WHERE date = ?` + 唯一索引冲突重取。**幂等重试命中既有订单时直接返回原 `order_no`、不重新取号**（与 OR16 `Idempotency-Key` 命中口径一致——先查幂等键，命中即返回，不进序号器路径） |
| OR19 | **收银台取数端点 `GET /api/v1/payments/{payment_no}`（`RequireRole(customer)` + 订单归属校验）：** order-svc 内部以 `QueryPayment`（按 `payment_no`）返回 `amount` / `currency_code` / `expire_at` / `status` / `pay_token` / **`order_id`**（收银台超时后重开支付单 `POST /api/v1/orders/{id}/payments` 所需，CL34），供 **gateway SSR 渲染收银台页**（`GET /api/v1/cashier/{payment_no}`，§9.6 / 方案 §5.4）取数。`pay_token` 由服务端下发用于 `ConfirmPay`，客户端不得自行构造；**本端点是收银台页唯一数据来源**，避免 gateway 无 DB 却需渲染金额与倒计时；**gateway SSR 调用时按 GC50 / GC55 携带终端用户 JWT，不得使用 gateway 自身服务身份** |
| OR20 | **"待人工处理"管理端点（`RequireRole(senior_admin)`，见 §9.1 / §9.3 / §9.4）：** ① Saga 补偿失败列表 + 人工重放（OR13）；② 支付重开超限（≥5 张）订单列表（PAY17）；③ 卡单滞留订单列表 + 仅 `SHIPPED` 滞留的"人工标记完结"（EV8 ④：**= 尾款已线下结清后与 FF9 同口径先写入 outbox `order.completed`（含 `product_ids`，PR10——保证行为发券（PR14 ②）与 #19 两条消费路径一致，不出现两类 COMPLETED），再推进 `SHIPPED → COMPLETED` 并发布 #19；尾款未结清不得标记完结，仍按 PAY17 重开尾款单催收**；审计 `action=manual_finish`）；④ 死信列表 + 人工重放（EV7，**两类死信都覆盖——发布侧 `outbox_dead_letter` 与消费侧 `consumer_dead_letter`（GC16 / OB7）**；**order-svc / user-svc / sourcing-svc 三个 Outbox 服务与 product-svc（行为发券消费方）各暴露一份同路径端点（MySQL 两类死信），notify-svc 暴露同路径端点覆盖其 MongoDB 消费死信集合（N37）**——N20 邮件附件死信（重放降级语义见 N20：`url_expires_at` 已过即无附件发送、不再进死信）与 N21 #22 解析死信的「人工重放」均经 notify-svc 的该端点）。重放动作须审计 `action=ops_replay`，并复用原事件的 `event_id` 保证幂等 |

> **payment-svc 侧幂等实现步骤（gRPC 被调方）：以 PAY5 / PAY17 为权威源，本文件不重复复述**——order-svc 是 `payment-svc` 的唯一调用方，非幂等调用（`CreatePayment` / `ConfirmPay` / `Refund`）超时后一律经 `QueryPayment` 幂等查询结果（PAY11），不盲重试。

#### 履约（fulfillment）

SUPPLIER_SELECTED 之后的物理流程：生产跟踪、质检、出货、尾款。sourcing-svc 选定后生命周期结束，后续全由 order-svc fulfillment 管理。

| # | 需求 |
|---|------|
| FF1 | 驻场监造经 `POST /api/v1/orders/{id}/production` 确认生产开始 → SUPPLIER_SELECTED → IN_PRODUCTION。**前置：`orders.inspector_id` 已指派（OR15），未指派 → `FailedPrecondition`**（与方案 §四「指派 + 确认生产开始」一致；否则 #11 的驻场监造接收方为空、后续进度 / 质检的归属校验无据，GC8）。操作者须为该订单的 `inspector_id` 本人。发布通知 #11（生产单已下发）→ 供应商 + 驻场监造（**此时才持有 `inspector_id`**，故 #11 由 order-svc 而非 sourcing-svc 发布） |
| FF2 | 驻场监造定期更新生产进度（工序 / 百分比），写入 fulfillment_progress。发布通知 #12（生产进度更新）→ 绑定销售。**操作者须为该订单的 `inspector_id` 本人**（与 FF1 对称；否则任一驻场监造可改动非指派订单的进度，GC8） |
| FF3 | 生产完成 → 驻场质检（**质检在 IN_PRODUCTION 内录入结果，无独立"质检中"状态**） |
| FF4 | 质检结果录入：通过 / 不通过 + 质检报告上传（RustFS `order-media` 预签名上传）。**`order-media` 为私有 bucket，禁止公开读**；读取一律经预签名 URL（GET，**客户端下载 1h**，FF8 的邮件附件 GET 24h 为唯一例外）。上传须先经 §9.3 的 `media/presign`（`purpose=qc_report`）签发 `object_key` 并落 `order_media` 登记行。**操作者须为该订单的 `inspector_id` 本人**（对称 FF1，GC8） |
| FF5 | **质检通过与不通过合并为一条事件 `order.qc.recorded`，payload 携 `result=passed\|failed` 与 `rework_reason`（不通过时必填），发布通知 #13（质检结果）→ 绑定销售**。**通过与不通过共用 #13 这一条通知**。通过 → 推进 QC_PASSED（即货物备齐可出运） |
| FF6 | 质检不通过 → 留在 IN_PRODUCTION 返工（**不回退状态**），可多次录入，**每次录入各产生一条 #13**（`result=failed`） |
| FF7 | **出运登记（含订舱信息，与提单生成为一次操作）**：销售一次提交船名 / 航次 / 柜号 / ETD → 写入 shipping 表 → order-svc 据 shipping + 订单产品明细组装提单数据返回。**无独立订舱确认端点、无订舱通知**（装柜 / 装船 / 报关在系统里无端点、无数据、无通知）。#17 接收方：客户 / 销售 / 供应商 / 驻场监造 |
| FF8 | 提单生成（销售，紧接 FF7 的出运登记，同一操作流程）：浏览器端 **jsPDF 生成 PDF Blob**（`window.print()` 仅用于本地打印、无法产出可上传文件，不参与上传链路）→ **前端将生成的 PDF 经预签名 PUT 直传 `order-media`（私有 bucket），成功后提交 `object_key` 由 order-svc 落库（shipping 表）** → **`object_key` 落库成功即推进 QC_PASSED → SHIPPED**（**无「销售确认」二次点击**；落库失败则状态不变、可重试）→ 同批发布 #16 与 #17：**#16（提单已生成，客户邮件含电子提单附件）→ 仅客户**（O1 负责人列三行均不含 #16，AD72 / SP21 同口径，供应商从 SP19 下载）；**#17（订单已出运）→ 客户 / 销售 / 供应商 / 驻场监造**（FF7 为权威口径，本处不再重复罗列）。**PDF 必须回流**（#16 邮件附件需要存储中的文件对象）。**#16 事件 payload 携 `bl_object_key` 与 `bl_download_url`**（`S3_PUBLIC_ENDPOINT` 签发的 **24h** 预签名 GET——URL 仅经 Kafka 内部传递、不入前端与日志；payload 另携 `url_expires_at` 供 notify-svc 判超时，覆盖消费延迟与邮件重试窗口，N20），notify-svc 直接下载该 URL 作邮件附件、**不持有 S3 凭据**；邮件与 inbox 均附「到订单详情页重新获取下载链接」指引 |
| FF9 | 客户确认验收 → order-svc **先写 `order_payments` 台账行**（`payment_type=BALANCE`、`seq` 取该类型最大 seq + 1、生成 `biz_no`，O1 / PAY17）再调 payment-svc `CreatePayment`（BALANCE）创建尾款支付单 → 模拟收银台付款 → 消费 `payment.succeeded` → SHIPPED → COMPLETED（异步推进，查单兜底同 OR4）。**尾款支付成功与订单完成是同一时刻**，共用一条 #19（订单完成）→ 客户 + 绑定销售 + 供应商。写入 outbox `order.completed`（payload 见 §2.2：`order_id` / `product_ids` / `target_user_ids` / `customer_id` / `region_id`）→ product-svc（优惠券模块）触发行为发券、notify-svc 推 #19。**尾款单 `CLOSED` / `FAILED` 后经 `POST /api/v1/orders/{id}/payments`（`payment_type=BALANCE`）重开，seq 取该类型最大 seq + 1（PAY17 / O1）** |
| FF10 | REST API：驻场监造确认生产开始 / 进度更新 / 质检录入、销售出运登记（含提单生成）、客户确认验收 / 尾款重开。**无跟单员类端点**，进度与质检相关通知接收方为绑定销售 |
| FF11 | 审计日志：生产开始、质检结果（含 `result`）、出运登记（含提单生成与 `object_key` 落库）、尾款支付 |

#### 事件消费（event）

| # | 需求 |
|---|------|
| EV1 | 消费 `sourcing.review.started`（**payload 携 `order_id`，S15 / §2.2——据此映射回订单**）→ SOURCING → SOURCING_REVIEW，同事务写 `sourcing_review_at`（O1）（订单与寻源单 1:1，S2） |
| EV2 | 消费 `sourcing.supplier.selected` → SOURCING_REVIEW → SUPPLIER_SELECTED，并将 `supplier_id` 与 **`supplier_lead_days`**（事件携带的中标交期，S16；缺省为 NULL）**同事务**写入 orders。事件 payload 须显式携带 `order_id`（topic 按 `sourcing_id` 分区，order-svc 需据此映射回订单） |
| EV3 | **不订阅任何名称变更事件：** 订单冗余名称列（`product_name` / `customer_name` / `sales_name`）为下单时一次性快照，不随改名事件回写。**无产品改名事件**（无 `product-events` topic）；`user.name.changed`（SE5）仅作用户改名审计账，order-svc 不消费 |
| EV5 | **消费端通用模式见 pkg/outbox OB7**（权威源）。order-svc 无本层差异，直接复用 pkg/outbox 的 MySQL 版实现 |
| EV6 | Outbox Worker：轮询 outbox 表，PascalCase→dot.case 映射，注入 W3C trace header。使用 pkg/outbox 框架；多副本并发采用 `SELECT ... FOR UPDATE SKIP LOCKED`（每批 100 行），不依赖 leader 选举 |
| EV7 | 死信：`delivery_attempts` 达 10 → `outbox_dead_letter` 表（**库表死信，非 Kafka DLQ topic**）+ `outbox_dead_letter_total` 递增 + Grafana 告警；死信行在管理后台"待人工处理"可见，支持人工重放 |
| EV8 | **卡单扫描（4 个阈值）：** 定时扫描未推进订单并上报 `order_stuck_count{status=...}`（Gauge，不用 `_total` 后缀，GC52）。**① `PENDING` 超 48h：** 计时起点为 `orders.created_at`（**不是** `prepared_at`），覆盖两类残留——`prepared_at IS NULL`（合同渲染或 `CreatePayment` 失败后客户未重试）与 `prepared_at` 已写但客户长期不签章 / 不付款。触发条件 `status=PENDING AND created_at < NOW() - INTERVAL 48 HOUR`；动作为**自动取消**，复用 OR7 的 `PENDING` 路径（幂等券回滚 + 合同存在时 `VoidContract`），发布 `order.cancelled` + #30，审计 `action=auto_cancel_stuck`。支付单 `expire_at` 惰性关单（§4.4）是**天然兜底**：客户不付款则支付单先过期为 `CLOSED`，本扫描只需处理取消动作、不必再判支付竞态。**② `SOURCING` 超「报价窗口 + 24h」（默认 96h，计时起点 `sourcing_at`）** → `order_stuck_count{status="sourcing"}` 递增 + 告警（阈值必须严格大于报价窗口，方案 §11.2）。**③ `SOURCING_REVIEW` 超 24h**（高级管理未选定滞留，计时起点 `sourcing_review_at`）→ `order_stuck_count{status="sourcing_review"}` 递增 + 告警。**④ `SHIPPED` 超 30d**（计时起点 `shipped_at`）→ `order_stuck_count{status="shipped"}` 递增 + 告警 + 转管理后台"待人工处理"（人工催收 / **标记完结经 OR20 端点 `POST /api/v1/admin/ops/stuck-orders/{id}/finish`，语义见 OR20 ③**，系统不做自动状态推进，方案 §四） |
| EV9 | 定时扫描由 goroutine 定时器驱动，多副本下使用 Redis `SETNX lock:cron-leader-order {instance_id} EX 30` 选举（leader 每 10s 续约，**续约与释放均校验 value**，释放用 Lua 保证"比对 + 删除"原子） |
| EV10 | 审计日志：事件消费成功 / 失败、死信产生、卡单检测与自动取消 |

> **gRPC 调用方连接管理（4 个下游，全项目最复杂的编排服务）：**
> - 下游服务（**共 4 个**）：**payment-svc** / **ca-svc（合同路径）** / **product-svc（价格与优惠券）** / **user-svc（`GetUser`：CR2 ① 下单取绑定 `sales_id`、OR15 校验 inspector 角色，只读）**
> - 连接方式：在 `main` 中为**每个下游**各创建**独立长连接** `*grpc.ClientConn`，`defer Close()`，服务生命周期内复用——4 个独立连接，不共享
> - **熔断器仅 ca-svc 配独立实例**（`grpcx.NewCircuitBreaker(5, 30*time.Second)`，按 service name 标识）；payment-svc / product-svc / user-svc 三个下游均**不设熔断**（理由见方案 §11.4）
> - 拦截器链配置（**各下游不同**，与 §一 弹性汇总表一致）：
>   - `payment-svc`：`ChainUnaryClient(CallerServiceClientInterceptor("order-svc"), TimeoutInterceptor(3s), RetryInterceptor(2))`，无 CB。**仅 `QueryPayment` 标记 `WithRetryable(ctx)`**（PAY11 / OR4）；`CreatePayment` / `ConfirmPay` / `Refund` 不标记，超时改走 `QueryPayment` 幂等查询。客户操作路径用 `context.WithTimeout(parent, 5s)` 覆盖 deadline
>   - `ca-svc`（合同路径）：`ChainUnaryClient(CallerServiceClientInterceptor("order-svc"), TimeoutInterceptor(5s), RetryInterceptor(2), CircuitBreakerInterceptor(cb))`；`ContractRender` / `SubmitSignature` / `VoidContract` 均标记 `WithRetryable(ctx)`
>   - `product-svc`：`ChainUnaryClient(CallerServiceClientInterceptor("order-svc"), TimeoutInterceptor(3s), RetryInterceptor(2))`，无 CB；`GetProduct` / `GetProductPrice` / `ValidateCoupon` 标记可重试，`RedeemCoupon` / `RollbackCoupon` 不标记
>   - `user-svc`：`ChainUnaryClient(CallerServiceClientInterceptor("order-svc"), TimeoutInterceptor(3s), RetryInterceptor(2))`，无 CB（与 product-svc 同配置）；`GetUser` 标记 `WithRetryable(ctx)`
> - K8s 部署：每个下游配 headless Service + `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` scheme 启用客户端负载均衡（helm services.yaml 按 values.yaml `headless: true` 渲染 `{name}-headless`，ClusterIP 版保留给 REST 转发与 Prometheus 静态抓取）
> - **调用方标识注入：** 4 个 gRPC client 各含 `grpcx.CallerServiceClientInterceptor("order-svc")`，自动注入 `x-caller-service` metadata
> - 与自身 gRPC server（`GetOrderStats`）共用 `*grpc.Server`，无需额外连接管理
> - **gRPC 被调方：** 拦截器链含 `grpcx.ServiceAuthInterceptor`，白名单 `[gateway]`。提供 `GetOrderStats`。

### 4.8 notify-svc — 通知与实时通信（:8089）

全项目唯一使用 MongoDB 的服务（无 MySQL）；也是唯一直接面向浏览器的 WebSocket 服务。对外只有三类出口：WebSocket / Kafka 消费 / SMTP，**无 gRPC server 入站**。

#### WebSocket 连接与认证

| # | 需求 |
|---|------|
| N1 | WebSocket 端点 `GET /ws/chat?token=<JWT>`，握手阶段 JWT 验证 |
| N2 | 使用 pkg/jwtx 对称密钥验签，提取 user_id+role，拒绝无效 token。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥。**强制日志脱敏**（token 在 URL 查询参数中，见 GC46）：① 记录升级请求时剥离 `token` 查询参数，只记 `user_id` 与连接结果；② Filebeat 对 `/ws/chat*` 路径剥离 query string，ES 中不出现原始 URL；③ Ingress 访问日志关闭 query string 记录 |
| N3 | 客户-销售一对一聊天：基于 sales_id 路由。**售前询盘与售后共用同一条会话**（**无独立的「新询盘」入口，也不存在询盘单对象**）。**`sales_id=NULL`（客户无绑定销售，U8）时不存在会话——按 N5 拒绝建连，不得出现"消息落库却无接收方"的路径** |
| N4 | Redis Pub/Sub 多副本路由底板：全局频道 + 本地连接表检查。多副本部署时客户与销售可能连接不同实例，每实例订阅全局频道，收到消息后检查目标用户是否在本实例连接表中，命中则本地推送 |
| N5 | 用户-销售映射（**仅 `role=customer` 的连接执行**）：WebSocket 连接建立时 gRPC 调 user-svc `GetUser` 查询 sales_id，缓存到连接上下文。仅连接时查询一次。**无绑定销售（`sales_id` NULL，U8）的行为定义：** 拒绝建立会话——WS 握手验签通过后即返回业务错误并关闭连接（**不得创建 `sales_id=NULL` 的会话行，也不得接收该客户的消息发送**，N3 / N42，杜绝"消息落库却无接收方"的静默黑洞）；客户端按 CL18 展示"暂无专属销售，请等待分配"提示（对应 U8 `sales_assign result=unassigned` 待分配清单），前端在 `/api/v1/users/me` 的 `sales_id` 为空时禁用输入框（U23）。**`role=sales` / `role=supplier` 的连接跳过本条的查询与「NULL 即拒」逻辑，直接注册连接并进入推送路由**（销售按 `sales_id=自身` 关联会话（N39），供应商按 `target_user_ids` 过滤推送（N6））——销售与供应商自身无绑定销售（销售绑定是客户维度概念，U3），对其执行本逻辑会误拒全部连接 |
| N6 | 供应商 WebSocket 使用相同 JWT 认证（`/ws/chat?token=...`），按 `role=supplier` 区分路由；竞价类事件（#8 / #10 / #33）按 `target_user_ids` 过滤，notify-svc 不反向查询 |

#### WebSocket 生命周期

| # | 需求 |
|---|------|
| N7 | 心跳：服务端每 30s ping，客户端 pong |
| N8 | 超时断开：60s 无 pong |
| N9 | 断线重连：客户端指数退避（1s/2s/4s/8s…上限 30s）；**重连时携带 `last_seq` 触发离线补投（N24）** |
| N10 | 连接上限：单实例最大连接数可配置，超限 503 |
| N11 | 多设备登录：同一用户允许多连接，所有活跃连接均收推送 |

#### 事件消费与通知路由

| # | 需求 |
|---|------|
| N12 | **消费 18 条通知事件（矩阵共 19 条，#1 为 WebSocket 直传不经 Kafka）**，按 `target_user_ids` + `target_roles`（N21 解析后合并去重）路由推送。**通知编号非连续**：矩阵 19 条为 #1 / #4 / #6 / #7 / #8 / #10 / #11 / #12 / #13 / #16 / #17 / #19 / #22 / #25 / #26 / #30 / #31 / #32 / #33，**缺号不复用**（实现时不得按 1..19 重新编号）。**#31 / #32 来自 `user-events` topic**（N41） |
| N13 | 路由规则 — **inbox + WS**（4 条）：#8（报价即将截止）、#10（供应商已选定）、#22（待选定供应商，`target_roles=["senior_admin"]`）、#33（竞价中止）。**#1（在线询盘）单独走 WS 直传 + 聊天记录落库，不进 inbox**（未读以会话维度独立计数，N26） |
| N14 | 路由规则 — **inbox + 邮件**（6 条）：#7（采购需求已发布）、#16（提单已生成，**含电子提单附件**）、#17（订单已出运）、#25（优惠券到期提醒）、#26（新优惠券发放）、#30（订单已取消） |
| N15 | 路由规则 — **仅 inbox**（8 条）：#4（定金支付成功）、#6（合同已签章）、#11（生产单已下发）、#12（生产进度更新）、#13（质检结果）、#19（订单完成）、**#31（供应商注册待审核）**、**#32（供应商审核结果）**。**低频且用户容忍分钟级延迟，不再维护 WS 帧类型**（N23；#31 / #32 详见 N41） |
| N16 | MongoDB 存聊天记录 / 会话元数据 / 站内消息（含 CRUD）；**聊天记录（N26）、会话元数据（N42）与 inbox（N32）为三套独立集合**；Redis 仅用于 Pub/Sub 路由与角色解析缓存（N21） |
| N17 | MongoDB 索引初始化脚本（在 migrations/ 目录）：至少含 `{user_id, read, created_at}`（inbox）、`{conversation_id, seq}`、`{conversation_id, client_msg_id}` 唯一索引（聊天记录）、**`{customer_id}` 唯一索引 + `{participants.user_id, last_message_at}`（会话元数据，N42）**、`event_id` 唯一索引（processed_events），以及两套 TTL 180 天索引（N35，**会话元数据集合不设 TTL**——消息清空后会话仍需在列表中可见） |
| N18 | 不反向查询业务实体关联（订单→人员 / 产品→订单 / 供应商→竞价）——所有事件 `target_user_ids` 由发布方解析完成；**允许**调用 user-svc `ListUserIDsByRole` 解析 `target_roles`（静态角色目录查询，N21） |
| N19 | SMTP 邮件发送：N14 六类邮件事件通过 SMTP 投递（收件人邮箱经 user-svc `ListUsersByIDs`（U10）批量解析，N32），支持附件（#16 需从 `bl_download_url` 下载提单 PDF 作附件，**notify-svc 不持有 S3 凭据**，见 FF8）。邮件正文与 inbox 消息均附「到订单详情页重新获取下载链接」指引（**下发给客户端的预签名 URL 一律 1h 过期，不得当持久链接**；**唯一例外是 FF8 的 `bl_download_url`——24h、仅经 Kafka 内部传递给 notify-svc 用于下载附件，不入前端与日志**） |
| N20 | 邮件发送失败处理：重试 + 死信 + 审计日志记录（**不阻塞主流程、不影响 inbox 已写入的可达性**）。**附件下载失败（`url_expires_at` 已过或 GET 失败）须审计 `action=email_attachment_failed result=url_expired` + 指标，不得静默发无附件邮件**（FF8 的 24h 时效覆盖常规消费延迟与重试；仍失效则死信走人工重放，OR20 ④ / AD77）。**死信人工重放的降级语义（本条为权威口径）：** 重放复用原事件 payload，`bl_download_url` 在 24h 后必然过期、重放再失败会形成死信循环——故重放时若 `url_expires_at` 已过，**降级为无附件邮件发送**（正文附「到订单详情页重新获取下载链接」指引，与 inbox 同款）并记为成功、不再进死信；如需重新携带附件由客户经订单详情页重签获取（CL47），不引入"重放时向 order-svc 换取新 URL"的同步依赖 |
| N21 | **`target_roles` 解析：** 事件携带 `target_roles` 时，notify-svc 经既有 user-svc gRPC 客户端调用 `ListUserIDsByRole` 解析为 user_id 列表；结果经 **Redis** `notify:role_members:{role}` 缓存（TTL 5min，多副本共享，避免每条事件都打一次 gRPC，角色成员变动低频）。与 `target_user_ids` 并存时取**并集去重**；解析结果为空（该角色下无用户）→ 记 WARN 不报错、不阻塞消费。user-svc 不可用时视为解析失败：对仅携 `target_user_ids` 的通知 WARN + 跳过（不阻塞主流程）；**但 #22（唯一依赖 `target_roles` 解析者）不得静默丢弃——按 OB7 应用层重试，耗尽后计入 MongoDB 消费死信（N37）+ 告警，user-svc 恢复后人工重放（OR20 ④ 同路径）**（否则 user-svc 故障期间 #22 无声丢失、高级管理无从得知有竞价待选定，仅靠 EV8 ③ `SOURCING_REVIEW` 24h 卡单告警兜底）。**仅 #22 使用 `target_roles`** |

#### 通道分层与投递保障

| # | 需求 |
|---|------|
| N22 | **inbox 先行，推送后置（顺序不可颠倒）：** 除 #1 外的全部 **18 条通知必须先写 MongoDB inbox 再推 WS / 发邮件**（推送失败不影响可达性） |
| N23 | **WS 收窄判据：** 仅当「接收方需立即行动或立即停止行动」时才走 WS，共 5 条——#1 + N13 的 #8 / #10 / #22 / #33。**#31 / #32（供应商注册审核）归 N15 仅 inbox，不新增 WS 帧类型**（管理员靠 inbox + 待审核列表，供应商靠下次登录 inbox） |
| N24 | **离线补投（两条触发路径，缺一不可，方案 §6.4）：** ① **WS 重连**——客户端携带 `last_seq`（本地已收到的最大会话序号），notify-svc 按 `conversation_id` + `seq > last_seq` 从 MongoDB 补投增量，**单次上限 200 条，超出则分页续拉**，**补投完成后才开始转发实时消息**；② **活连接 `seq` 跳号自愈**——Redis Pub/Sub 无持久化，实例与 Redis 的订阅连接闪断期间发布的消息不会补发，而该实例上的 WS 仍健康、**不触发重连**，"重连补投"永不发生。故客户端每收一条消息即校验 `seq` 连续性（应等于本地 `last_seq + 1`），**发现跳号立即以当前 `last_seq` 主动补拉**（复用 `GET /api/v1/conversations/{id}/messages` 或 WS 补投帧，服务端处理与 ① 同一逻辑、同 200 条上限），补拉期间**缓存实时消息、补完按 `seq` 序回放**，不得直接渲染跳号后的消息。服务端侧不做"是否重连"的区分——两条路径共用同一"按 `conversation_id` + `seq >` 取增量"实现 |
| N25 | **未读数轮询（不可移除）：** 客户端每 30–60s 调 `GET /api/v1/notifications/unread-count`（轻量 count，走 MongoDB 索引）刷新红点；WS 在线时可由服务端主动推 count 增量以降低轮询频率，但**轮询是 WS 断连期间的兜底** |

#### 聊天记录与选品清单卡片

| # | 需求 |
|---|------|
| N26 | **聊天记录集合字段（与会话元数据 N42、inbox 为三套独立集合）：** `conversation_id`（客户 ↔ 绑定销售一对一会话，售前询盘与售后共用）、`seq`（会话内单调递增）、`kind`、`payload`、`client_msg_id`、`sent_at`。**会话消息不进 inbox，未读以会话维度独立计数** |
| N27 | **`seq` 由服务端落库时按会话单调递增分配（`findAndModify` 原子自增），客户端不得自行编号**——离线补投（N24）与历史拉取均以 `seq` 为序，客户端编号会产生空洞与重复 |
| N28 | **消息幂等：** 客户端为每条消息携 `client_msg_id`，`{conversation_id, client_msg_id}` 唯一索引，WS 重发不产生重复消息 |
| N29 | **`kind` 字段：** `text`（默认）/ `product_list`（选品清单卡片）。**仅影响客户端渲染，服务端不做业务解析** |
| N30 | **`kind=product_list` 选品清单卡片：** 客户点「把选品清单发给销售」时，客户端将询价车快照（`{items:[{product_id, name, spec, qty, snapshot_price}], total, currency_code, sent_at}`）作为**一条普通 IM 消息**发进会话。**不经 Kafka、不经 order-svc**，走与客户手打消息完全相同的落库 + Pub/Sub 广播路径。**纯展示数据**：服务端不采信其中价格、不校验 `product_id` 存在性、**不创建任何业务对象**（下单仍走询价车 → `POST /api/v1/orders`，CR1）。**安全校验：** 服务端对卡片字段（`name` / `spec` 等客户端组包内容）做**长度上限 + 字符白名单校验**（与"不采信价格、不校验 `product_id` 存在性"的业务口径不冲突，方案 §6.4 ②） |
| N31 | **先落库再推送：** 聊天消息一律先写 MongoDB 再经 Redis Pub/Sub 广播。推送失败（目标用户离线、实例崩溃）**不影响消息可达性**——对方重连时经补投取得 |

#### 站内消息 inbox 与 REST 端点

| # | 需求 |
|---|------|
| N32 | **inbox 写入（写扩散）：** notify-svc 消费 Kafka 事件后，按接收方**逐人写一行**（行含通知编号 `type` 与 `created_at`，供 §9.5 按类型 / 时间筛选，AD71），再按矩阵推 WS / 发邮件。接收方邮箱 / 姓名 / 语言偏好经 user-svc `ListUsersByIDs`（U10）批量解析（供 inbox 渲染与 N19 邮件投递）。幂等：`{event_id, target_user_id}` 唯一索引，Kafka 重复消费不产生重复站内消息 |
| N33 | **已读与未读数：** 支持单条已读与全部已读；未读数 = `read=false` 计数 |
| N34 | **索引与分页：** `{user_id, read, created_at}` 复合索引支撑未读数与列表分页；列表用**游标分页**（`created_at` + `_id`），**不使用 `skip`**（深分页在 MongoDB 上为 O(n) 扫描） |
| N35 | **保留期：** inbox 与聊天记录均 TTL 180 天，由 MongoDB TTL 索引自动清理 |
| N36 | **REST 端点（8 个，经 gateway 转发）：** `GET /api/v1/notifications`（站内消息列表，游标分页）、`GET /api/v1/notifications/unread-count`（未读数，N25 轮询）、`POST /api/v1/notifications/{id}/read`（单条置已读）、`POST /api/v1/notifications/read-all`（全部置已读）、`GET /api/v1/conversations/{id}/messages`（询盘会话历史，按 `seq` 升序、游标分页；亦供 N24 ② 主动补拉）、`GET /api/v1/conversations`（**会话列表**，N39）、`GET /api/v1/conversations/unread-count`（**会话维度**未读数，N39）、**`POST /api/v1/conversations/{id}/read`（会话已读位点上报，body `last_read_seq`，N42）**——没有本端点则会话未读数永远无法清零 |
| N37 | Kafka 消费端幂等：MongoDB 集合 `processed_events`（`event_id` 唯一索引 + 处理成功后插入）。**notify-svc 无 MySQL**，故不用 `processed_events` 表而用同名集合 |
| N38 | 审计日志：通知投递结果（inbox / WS / 邮件各通道）、邮件失败与死信、`target_roles` 解析失败 |
| N39 | **询盘会话列表 REST `GET /api/v1/conversations`（游标分页，按最后消息时间倒序）：** 每行含 `conversation_id` / 对方摘要（姓名 + 角色）/ 最后一条消息摘要 / **会话维度未读数**（按 `last_seq − last_read_seq` 计，两值均取自会话元数据集合 N42，**不扫消息集合**）。数据范围：客户仅本人会话；销售仅本人绑定客户的会话（sales_id 口径同 N5）；其余角色无会话 → 空列表。**支撑前端 AD10 会话列表**（此前无端点，销售端无法取得 `conversation_id`） |
| N40 | **会话未读数与 inbox 未读数为两个独立端点：** `GET /api/v1/conversations/unread-count` 与 `GET /api/v1/notifications/unread-count`（N25）分别轮询、分别展示，**禁止合并为一个接口**（CL66 分列红点）。两者同样豁免角色限流误伤（FE4） |
| N41 | **#31 / #32 供应商注册审核通知（N15 仅 inbox，无 WS、无邮件）：** ① **#31 供应商注册待审核**——user-svc 注册 Saga 在写 users 的**同一事务**内发布 `user.supplier_registration.submitted`（payload `{supplier_id, email, name, target_user_ids}`），`target_user_ids` 由发布方（user-svc）在**事务外**经**本地 store 层查询**解析全部 admin / senior_admin——语义等价 `ListUserIDsByRole`，但**不得自调自身 gRPC**（U10 / §2.5 的 user-svc 被调用方白名单为 `[notify-svc, order-svc, gateway, product-svc]`，不含 user-svc，自调一律 `PermissionDenied`；N18 发布方解析口径；解析为空仅 WARN，不阻塞注册）；② **#32 审核结果**——审核事务内同事务发布 `user.supplier_review.completed`（`result=approved\|rejected`，`target_user_ids` = 供应商本人）。二者均 inbox 先行（N22），幂等键 `{event_id, target_user_id}` 同 N32 |
| N42 | **会话元数据集合（第三类集合，方案 §6.4）：** 字段 `conversation_id`（UUIDv4，**首次建连或首条消息时创建**，以 `customer_id` 唯一索引保证一客户一会话，并发创建冲突转读；**创建前置条件：客户 `sales_id` 非空——NULL 时按 N5 拒绝建连，不产生无销售会话行**）/ `customer_id` / `sales_id` / `participants[{user_id, role, last_read_seq}]` / `last_seq` / `last_message`（摘要，≤120 字符，出库同样过 XSS 过滤 GC38）/ `last_message_at` / `created_at`。写入时机：① 落库消息时同步更新 `last_seq` / `last_message` / `last_message_at`（与 N27 的 `findAndModify` 取号合并为一次原子更新），**并在同一次原子更新中将发送方 participant 的 `last_read_seq` 推进至新 `seq`——未读数只反映对方消息，发送方不回读自己的消息**；② `POST /api/v1/conversations/{id}/read`（N36）以 `max(现值, 提交值)` 单调推进该调用方的 `last_read_seq`（**不得回退**，且只能改自己那条 participant）。**客户换绑销售（U17）后**：下次 WS 建连时 N5 已取到新 `sales_id`，据此更新会话的 `sales_id` 与对应 participant（**历史消息保留在同一会话**，不迁移不复制）；原销售自此在 N39 列表中不再看到该会话。**本集合不设 TTL**（消息 180 天清理后会话仍应可见，N17） |

> **gRPC 调用方连接管理**：
> - 下游服务：**user-svc**（N5 WebSocket 连接时调 `GetUser` 查询 sales_id；N21 调 `ListUserIDsByRole` 解析 `target_roles`；N32 / N19 调 `ListUsersByIDs` 批量取邮箱/姓名/语言偏好；均为只读操作）
> - 连接方式：在 `main` 中为 user-svc 创建**独立长连接** `*grpc.ClientConn`（`grpc.NewClient`），`defer Close()`，服务生命周期内复用同一连接
> - **调用方标识注入：** gRPC client 拦截器链含 `grpcx.CallerServiceClientInterceptor("notify-svc")`，自动注入 `x-caller-service` metadata
> - 拦截器链：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("notify-svc"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))`（只读操作全可重试 2 次；CB 独立实例；3s 固定超时）
> - 调用前 `ctx = grpcx.WithRetryable(ctx)` 标记可重试
> - K8s 部署：user-svc 配 headless Service + `dns://user-svc-headless.ceramic-trade.svc.cluster.local:8081` 启用客户端负载均衡
> - **gRPC 被调方：** notify-svc 无 gRPC server 入站，不适用服务间调用方标识拦截器
>
> **Kafka 消费端：** 订阅 **四个 topic**（`order-events` / `sourcing-events` / `coupon-events` / **`user-events`**），与 N12 消费的 18 条通知事件一一对应（order-svc 9 条 + sourcing-svc 5 条 + product-svc 2 条 + **user-svc 2 条 #31 / #32，N41**）。**不订阅 `payment-events`**（支付结果由 order-svc 消费后转发布 #4 / #19，PAY13）；**`user-events` 仅消费 #31 / #32**——`user.name.changed` 为审计账、`user.supplier.changed` / `user.supplier_tag.changed` 由 sourcing-svc 消费，notify-svc 均不消费；**无 `product-events` / `contract-events` topic**（方案 §2.2）。独立 consumer group，与业务消费方（order-svc / sourcing-svc / product-svc）**同事件不同 group**（如 `sourcing.supplier.selected` 既推 order-svc 推进状态、又推 notify-svc 发 #10）。应用层重试与死信规则**见 pkg/outbox OB7**（notify-svc 的 MongoDB 等效实现，N37），不阻塞后续消费。

---

## 五、Gateway 网关

### 5.1 路由与安全（:8080）

| # | 需求 |
|---|------|
| GW1 | JWT 鉴权（pkg/jwtx）保护所有受保护路由。验证后从 claims 提取 `user_id` 和 `role`，转发前**先剥离并覆盖客户端自带的全部 `X-User-*` 头**再注入 `X-User-ID` 和 `X-User-Role`。**注入的头仅供下游日志与链路标注，不参与鉴权**——业务服务端按方案 §13.17 由 M4 `JWTAuth` 自行验签，作为 `RequireRole` 的**唯一依据**。遵从 **J0**：从 `viper.GetString("jwt.secret")` 读取密钥，禁止字面量 |
| GW2 | HTTP 路由转发：`httputil.ReverseProxy`，服务地址通过环境变量注入，路由表代码中集中定义。不做服务发现。**客户端真实 IP 传递口径（U5 IP 锁 / M1 IP 限流 / CT4 签名 IP 的唯一数据源）：** 反向代理转发时由 gateway **覆盖**（而非追加）`X-Forwarded-For`，取值为 Ingress 已校验的客户端 IP；gateway 自身**丢弃客户端自带的 `X-Forwarded-For`**（与 GW1 剥离 `X-User-*` 同款防伪处理），下游服务一律取该头首段、不得取 `RemoteAddr` |
| GW3 | 令牌桶限流（pkg/middleware）：按 IP + 按角色 |
| GW4 | 暴露 `/health` + `/ready` + `/metrics` |
| GW15 | **CORS 与 CSP（GC49 的落地，gateway 对全部 HTML 响应下发）：** MVP 三端 SSR 同源不触发 CORS，仅 RustFS 直传 / Flutter / web-svc 拆分后需要；`CORS_ORIGINS` 显式列表（dev 可 `*`，**生产禁止**）。CSP 指令集：`default-src 'self'`；`script-src 'self' 'unsafe-inline'`；`style-src 'self' 'unsafe-inline'`；`img-src 'self' https://s3.<domain> data:`；`media-src https://s3.<domain>`；`connect-src 'self' wss://<host>`；`frame-ancestors 'none'`；`base-uri 'self'`。其他响应头：`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: strict-origin-when-cross-origin`（**HSTS 在 Ingress 下发**，gateway 不管）。**`script-src` 含 `'unsafe-inline'` 属已登记接受项，必须与"refresh token 存 localStorage"（FW6）组合评估**，不得单独论证。**`script-src` 不含 `'unsafe-eval'`，故前端库一律采用 CSP 构建（Alpine 用 `@alpinejs/csp`、禁用 `hx-on:` 内联表达式），不得为兼容标准构建而放开 `'unsafe-eval'`**。**补偿控制：** ① CSP 构建落地后评估把 `'unsafe-inline'` 收敛为 nonce / hash；本轮不收敛则残余风险接受（触发器 = XSS 归档事件）。**refresh token 存 localStorage 无设备绑定补偿**（曾登记的设备指纹方案已删除：同浏览器 XSS 场景下攻击者可读取同一指纹，无防护价值），残余风险依赖上述 CSP 收敛计划 |
| GW5 | **审计日志查询代理（gateway → Elasticsearch）：** 供管理后台使用，**仅 `senior_admin` 可访问**（前端 AD66）。**只接受白名单参数** `time_from` / `time_to` / `service` / `action` / `user_id` / `resource` / `result`，内部拼装 bool query，**禁止透传客户端 DSL**。限额：`size ≤ 200`、`from + size ≤ 10000`（ES 默认 `max_result_window`）、**必带时间范围**（缺省默认 24h、最大跳度 90d，超限返 400）。HTMX 分页，参数白名单外的查询键一律丢弃 + WARN |

**pkg/middleware 使用约定**（GW3 补充）

| # | 约定 |
|---|------|
| GW3a | 环境变量：IP 限流 `RATELIMIT_IP_RPS`（默认 10）；角色限流 `RATELIMIT_ROLE_RPS_<ROLE>`（role 取大写，如 `RATELIMIT_ROLE_RPS_CUSTOMER=5`） |
| GW3b | 推荐默认速率（**6 角色**）：customer 5 / supplier 10 / sales 15 / inspector 10 / admin 20 / senior_admin 20。**无 `order_tracker` 档位**，不注入 `RATELIMIT_ROLE_RPS_ORDER_TRACKER` 环境变量 |
| GW3c | 角色限流不区分端点——所有 API 共享同一令牌桶。如需按端点差异化（如 `/api/v1/orders` vs `/api/v1/products`），创建多个 `RateLimitMiddleware` 实例通过 Gin Group 分别应用。**FE4 落地（强制）：** `GET /api/v1/notifications/unread-count` 与 `GET /api/v1/conversations/unread-count` 两个 30–60s 轮询端点以独立 Gin Group 挂载、**豁免角色限流**（IP 限流照常），不得与业务 API 共享角色令牌桶 |
| GW3d | burst 默认 `rps × 2`（2 秒突发窗口）。调用方可按需显式传入更大 burst（如 Dashboard 并发场景 `WithIPLimit(10, 30)`）。**必须确保 `burst ≥ rps`** |
| GW3e | 集成测试须覆盖 jwtx → middleware 完整链路：设置 JWT secret、签发 token、通过 middleware 发起请求、验证角色限流生效。防止 jwtx context key 名变更导致角色限流静默失效 |

**健康端点豁免**（GW4 补充）

`/health`、`/ready`、`/metrics` 使用独立 Gin Group，不挂载 `RateLimitMiddleware`（K8s 探针与 Prometheus 抓取目标豁免限流）。

### 5.2 Dashboard 聚合

| # | 需求 |
|---|------|
| GW6 | 管理后台 Dashboard：errgroup 并行 gRPC 调用各服务统计接口。order-svc GetOrderStats、user-svc GetUserStats、product-svc GetProductStats、payment-svc GetPaymentStats、sourcing-svc GetSourcingStats。各服务统计按卡片独立渲染。**5 个调用一律经 metadata 透传终端用户 JWT（`authorization: Bearer <access token>`）**——order-svc `GetOrderStats` 据此做按销售维度的范围过滤（OR10 / AD9）；缺失时各服务按未有身份处理（OR10 的退化规则）。**五个 `Get*Stats` 服务端一律以 `pkg/jwtx` 验签该透传 JWT 并 `RequireRole(sales, inspector, admin, senior_admin)`（内部角色，U7 / GC54；GC50 透传口径）——验签失败或角色不符返回 `PermissionDenied`；不得因“仅 order-svc 需按销售过滤”而对其余四个（`GetUserStats` / `GetProductStats` / `GetPaymentStats` / `GetSourcingStats`）免鉴权** |
| GW7 | 供应商 Portal Dashboard：Gateway SSR 渲染时 errgroup 并行调 sourcing-svc REST（按 supplier_id 过滤）+ order-svc REST。不经过管理后台 gRPC 路径 |
| GW8 | 部分降级：单服务失败独立报错（卡片显示"—"），不拖垮整页 |

> **gRPC 调用方连接管理**（Dashboard 聚合专用）：
> - 下游服务：**5 个 Dashboard 统计接口**——order-svc `GetOrderStats`、user-svc `GetUserStats`、product-svc `GetProductStats`、payment-svc `GetPaymentStats`、sourcing-svc `GetSourcingStats`（GW6）
> - 连接方式：在 `main` 中为**每个下游**各创建**独立长连接** `*grpc.ClientConn`，`defer Close()`，服务生命周期内复用——5 个独立连接（Dashboard 聚合并行调用，每服务独立熔断）
> - 拦截器链配置：5 个下游均为只读统计接口，**统一配置**：`grpcx.ChainUnaryClient(grpcx.CallerServiceClientInterceptor("gateway"), grpcx.TimeoutInterceptor(3s), grpcx.RetryInterceptor(2), grpcx.CircuitBreakerInterceptor(cb))` + `ctx = grpcx.WithRetryable(ctx)` 标记
> - 各服务独立熔断器实例（`grpcx.NewCircuitBreaker(5, 30*time.Second)`）——单服务熔断不影响其他卡片（GW8）
> - K8s 部署：每个下游配 headless Service + `dns://<svc>-headless.ceramic-trade.svc.cluster.local:<port>` 启用客户端负载均衡
> - GW7 供应商 Portal Dashboard 走 REST 路径，不经过本连接管理约束

### 5.3 SSR 模板渲染

| # | 需求 |
|---|------|
| GW9 | SSR 数据获取：模板渲染前通过 REST 调用后端服务获取数据（复用已有 REST API）；**gateway 以 GC55 的 SSR 会话 cookie 认证，并将终端用户 JWT 以 `Authorization` 透传下游（GC50）**；**未携带有效 SSR cookie 时按未登录渲染——须跳过需认证的取数区块（可用优惠券、inbox 未读等），不得因 401 渲染错误页**。**SSR 过期首屏的补偿交互（有意行为，FW6 同步）：** SSR 首屏按未登录渲染后（GC55 cookie 过期），前端立即以 refresh token 调 `POST /api/v1/auth/refresh`；成功则对认证区块（Header 用户名、可用优惠券、inbox 未读）做一次 HTMX 局部刷新重建，**不整页 reload**；失败（refresh 过期）才跳转登录页。获取失败渲染错误页面（区分 502 与业务错误） |
| GW10 | 模板嵌入：`web/` 目录通过 `go:embed` 编译嵌入二进制 |
| GW11 | 布局系统：base 模板定义公共骨架，各页面模板继承。三端各一套 base |
| GW12 | HTMX partial 响应：检测 `HX-Request` 头，true 时仅渲染目标片段，false 时渲染完整页面 |
| GW13 | 三端模板组织：`web/client/`（客户）/ `web/admin/`（管理后台）/ `web/supplier/`（供应商） |
| GW14 | webrender 包内部隔离（仅暴露 `RenderPage`/`RenderPartial`），不依赖其他 gateway 包 |

WebSocket 不处理（notify-svc 独立管理）。TLS 不配置（K8s Ingress 终止）。无数据库。

---

## 六、前端

> **定位：引用 + 后端契约。** 前端页面、交互与组件需求的权威源为 [requirements-frontend.md](requirements-frontend.md)。本章不复制页面清单与前端约束（FW / CL / AD / SP 系列），只定义**后端必须满足的契约**——前端依赖、且由后端单方面决定的接口行为。凡本章与前端文档冲突，以本章为后端实现依据，并同步修订前端文档。

### 6.1 后端必须满足的前端契约

| # | 契约 | 后端落地位置 |
|---|------|-------------|
| FE1 | **金额以十进制字符串或 number 传输（口径以 GC26 为准）**（`DECIMAL(12,2)`，四舍五入到分，不转「分」的 int64）。前端只做展示格式化与 `currency_code` 符号拼接，**禁止乘除 100**（GC26） | 全部金额字段（order / payment / product 券 / ca 合同金额） |
| FE2 | **`Idempotency-Key` 请求头**：`POST /api/v1/orders` 必填；权威判据为 `orders.idempotency_key` UNIQUE；**只读校验失败不产生订单行、不消耗幂等键**（OR16 / CR2） | order-svc |
| FE3 | **分页双口径**：REST 列表用 `page` + `page_size`（默认 20 / 上限 100 / 超限 400，响应含 `total`）；inbox 与会话历史用游标分页（`created_at` + `_id` / `seq`），**不提供 `skip`**（GC23 / N34 / N36） | 全部列表端点 + notify-svc |
| FE4 | **未读数轮询端点**：`GET /api/v1/notifications/unread-count` 须支撑 30–60s 高频调用（轻量 count，走 MongoDB 索引），**不得被角色限流误伤**（N25 / GW3c） | notify-svc、gateway |
| FE5 | **内容协商分流**：同一 `/api/v1/` 路径按 `Accept` / `HX-Request` 分流——Web 返回 HTML（完整页或 partial）、Flutter 返回 JSON，**服务层零适配**（GC21 / GW12） | gateway |
| FE6 | **vendor 静态资源**：`/static/vendor/*` 由 gateway `embed` 自托管（HTMX / Alpine.js **CSP 构建** / Tailwind 3.4.16 **预编译 CSS 产物** / jsPDF 四个文件，方案 §1.3）；该路径**不挂载鉴权与限流中间件**，且不得列出目录 | gateway |
| FE7 | **错误响应统一**：`{"code":N,"message":"...","trace_id":"..."}`；`code`→HTTP 映射见方案 §13.2；状态机非法迁移一律 `FailedPrecondition`（409）（GC2 / E4） | 全部 REST 服务 |
| FE8 | **401 语义单一**：未认证 / token 过期 / 已吊销一律 401，前端据此 refresh 或跳登录；**不得用 403 表示未认证**（M4 / GW1）。**登录端点的状态拒绝除外**：凭证正确但 `pending_review` / `disabled` 按 U5 / U20 返回 403「审核中」，属凭证校验之后的状态拒绝、非"未认证"（SP1 原样展示、不计输错锁定） | gateway + 6 个 REST 服务 |
| FE9 | **WebSocket 握手**：`GET /ws/chat?token=...` 验签失败返 401；Ingress 单列 `/ws/chat` 直连 notify-svc:8089，**不经 gateway**（N1 / DP1） | notify-svc、Ingress |
| FE10 | **预签名 URL 双端点**：PUT 5min（上传，限定 `Content-Type`；大小约束由回流 HeadObject 复核承担——SigV4 预签名 PUT 不支持 POST 式 policy 条件）；`order-media` GET 1h（客户端下载，签发前按 `order_media.purpose` 校验资源归属与用途权限；**唯一例外为 #16 邮件附件的 24h 内部 GET，见 GC29 / FF8 / N19**）；**一律用 `S3_PUBLIC_ENDPOINT` 签发**（GC29 / 方案 §13.13） | product-svc、order-svc |
| FE11 | **日期一律 ISO 8601 UTC**（`2026-06-10T14:30:00Z`），前端按用户时区本地化；后端不返回本地化时间字符串 | 全部服务 |
| FE12 | **当前用户信息端点** `GET /api/v1/users/me`：SSR 每次渲染（Header 用户名、账号安全页、`must_change_password` 拦截、证书补发入口可用性）都依赖它——**access token 的 claims 仅 `sub`/`role`/`region_id` 等身份标识（不含姓名 / 邮箱 / `must_change_password`），登录响应只在登录当刻有效**，故本端点是登录态的常规取数入口，须任一页面刷新后可用（U23）；**gateway 侧凭据为 GC55 的 SSR 会话 cookie**（硬刷新时浏览器不携带 `Authorization`，refresh token 又只存 localStorage，服务端读不到） | user-svc |
| FE13 | **会话已读位点上报** `POST /api/v1/conversations/{id}/read`（body `last_read_seq`，单调推进）：没有它会话维度未读数无法清零（CL66 的会话红点会常亮），前端在会话打开 / 滚动到底时上报（N42 / N36） | notify-svc |
| FE14 | **质量等级契约**：`POST /api/v1/orders` 与产品列表 / 详情可选携 `quality_standard`（0–5，**缺省 1 = SGS**，越界 400）；**价格一律由服务端按该等级下发**，前端只展示、**不持有质量系数表、不自行乘系数**（GC26 / PR23）。切换等级会触发一次 `price_mismatch`（属正常流程，非错误），前端按 CL26 展示新旧价对比后以同一 `Idempotency-Key` 重试 | product-svc / order-svc |

### 6.2 页面清单与交互需求

见 [requirements-frontend.md](requirements-frontend.md) 的对应章节——§一 全局前端约束、§二 客户 Web（完整产品形态）、§三 管理后台 Web（功能优先）、§四 供应商 Web Portal（功能优先）。

后端只须保证 §6.1 契约与各页面「关联后端需求 / 关联后端」列所引编号的实现；**页面级交互与 UI 状态由前端文档独立演进，后端不因前端页面与交互的调整而增删后端需求条目；涉及契约的前后端编号引用仍须双向同步（前端编号封存 / 变更时须同步修订后端引用）**。

---

## 七、部署与基础设施

| # | 需求 |
|---|------|
| DP1 | K8s：**8 服务 Deployment**（gateway / user-svc / product-svc / order-svc / sourcing-svc / payment-svc / ca-svc / notify-svc）+ 6 基础设施 StatefulSet（MySQL/Redis/Kafka/MongoDB/RustFS/ES）+ 3 Deployment（Jaeger/Prometheus/Grafana）+ 1 DaemonSet（Filebeat）。NetworkPolicy 见 DP1a；Ingress 与暴露边界见 DP1b（端口与双协议口径见方案 §2.2） |
| DP1a | **NetworkPolicy（集群内网最小放行，方案 §13.8）：** ① **gateway :8080 放行 Ingress Controller**（Ingress `/` 的下一跳）+ Prometheus；② REST 端口（8081–8084、8089）仅放行 gateway，8089 额外允许 Ingress Controller（`/ws/chat`，WebSocket 不经 gateway）；③ **同端口 gRPC（8081–8084）按调用方白名单放行——8081 额外允许 notify-svc**（N5 `GetUser` / N21 `ListUserIDsByRole`；REST 与 gRPC 同端口，见 §4.1）**与 order-svc**（CR2 ① `GetUser` / OR15 inspector 角色校验）**与 product-svc**（PR15 `GetUser` 归属校验 / PR14 ③ `ListUserIDsByRole` 全量发券客户清单），**8082 额外允许 order-svc**（`GetProduct` / `GetProductPrice` / `ValidateCoupon` / `RedeemCoupon` / `RollbackCoupon` / `QueryCouponOperation`），8083 / 8084 仅 gateway（Dashboard `Get*Stats`）；④ 独立 gRPC 端口（8085、8086）按调用方白名单——ca-svc :8086 仅放行 `[order-svc, user-svc]`，payment-svc :8085 放行 `[order-svc, gateway]`（gateway 调 `GetPaymentStats`，GW6）；⑤ `METRICS_PORT`（9085、9086）及各服务 `/metrics` 放行 Prometheus（**含纯 gRPC 服务的独立 `METRICS_PORT`**，见 GC1；**与上述同端口放行项叠加**：REST 服务同端口须同时放行 gateway 与 Prometheus）；⑥ MySQL 3306 放行 **6 个持库服务** + migration hook Job；⑦ Redis 6379 放行 **8 个服务**（gateway / user-svc / ca-svc / payment-svc / product-svc〔券幂等 + 发放 leader〕/ sourcing-svc / order-svc / notify-svc）；⑧ Kafka 9092 放行 **6 个服务**（order / sourcing / product / user / payment / notify-svc；**gateway 与 ca-svc 不接 Kafka**）；⑨ MongoDB 27017 仅 notify-svc；⑩ ES 9200 放行 Filebeat（写）+ gateway（读 `logs-audit-*`）；⑪ RustFS 9000 放行 Ingress Controller + product-svc + order-svc。**身份防伪的生产边界是业务服务端自行验签（M4 / 方案 §13.17），NetworkPolicy 只承担网络层隔离**，不再作为 header 信任的依据（GW1） |
| DP1b | **Ingress 路由共 3 条：** `/` → gateway:8080、**`/ws/chat` → notify-svc:8089**（WebSocket 不经 gateway，N1；`wss://` 在此终止 TLS；访问日志脱敏要求见 N2）、`s3.<domain>/` → rustfs:9000。Ingress Controller 以 LoadBalancer 暴露；RustFS 9001 控制台、Prometheus、Grafana、Jaeger、Elasticsearch **不经 Ingress 暴露** |
| DP2 | Helm Chart：单 chart，环境区分 values（dev/staging/prod），每服务子模板。**`values*.yaml` 与 `templates/` 中的服务清单需同步为 8 个**（删 coupon-svc / review-svc / contract-svc 条目） |
| DP3 | 迁移编排：**6 个 MySQL 库 + 1 个 MongoDB 索引初始化**，跨库无物理外键，顺序按业务层数据引用（方案 §13.10）。Helm hook post-install/pre-upgrade Job 按序执行（pre-install 阶段 infra 尚未创建，不可用）。**分批：batch 1（无依赖，并行 migrate up）`user_db` / `product_db` / `payment_db` / `ca_db` → batch 2（引用 batch 1，串行）`sourcing_db`（供应商副本 ← user-svc）→ `order_db`（user_id / product_id / sales_id / 证书引用）→ batch 3 notify-svc MongoDB 索引初始化**。`product_db` 含优惠券模板 / 实例 / 核销表；`ca_db` 含 CA 证书表与合同 / 签名表。就绪门见 DP3a；expand-contract 约束见 DP3b。user-svc 首个 senior_admin 引导（seedadmin）于迁移完成后以一次性 Job 执行（U18a） |
| DP3a | **就绪门：** 本地由脚本按 batch 执行 `migrate up`（带重试）；K8s 业务 Pod 的 init container 轮询 MySQL 端口可达**且** `schema_migrations` 版本 ≥ 期望值，之后才启动业务容器；纯 gRPC 服务的就绪探针为 gRPC Health，不存在 `/ready` |
| DP3b | **兼容性约束（强制 expand-contract）：** 同一发布内只允许加表 / 加列 / 加索引，禁止删列、改列类型、重命名；删除类变更隔一个发布周期执行 |
| DP4 | CD：`.github/workflows/cd.yml` 触发 ArgoCD 同步，ArgoCD 监控 helm/ 自动同步 k3s |
| DP5 | CI 流水线见 3.11 节 CI2 |
| DP6 | 可观测性：Prometheus /metrics + Grafana / OpenTelemetry→Jaeger / Filebeat→ES |
| DP7 | 备份：Velero PVC 快照 + MySQL CronJob mysqldump |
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
│   ├── common/v1/                # 共享消息：Pagination / Money / Address
│   ├── user/v1/  product/v1/  order/v1/  sourcing/v1/
│   ├── payment/v1/  notify/v1/
│   ├── ca/v1/                    # CertificateService + ContractService（同一 proto 包两个 service）
│   │                             # product/v1 含 ProductService + CouponService
│   └── gen/go/                   # buf generate 产出（.gitignore）
├── pkg/                          # 公共 Go 模块（独立 go.mod，经 go.work 引用）
│   ├── go.mod
│   ├── logger/  config/  apperr/  health/  jwtx/  grpcx/
│   ├── db/  middleware/  outbox/  locale/  otelx/  testutil/
├── configs/                      # 基础设施配置文件
│   ├── prometheus.yml            # 抓取目标（8 服务 + 两个 METRICS_PORT）
│   ├── filebeat.yml              # 日志采集（含 /ws/chat* query string 剥离规则）
│   └── grafana/datasources/      # Grafana 数据源
├── scripts/                      # 开发与部署辅助脚本
│   ├── init-databases.sql        # MySQL 首次启动创建 6 个服务 Database（含每服务独立账号）
│   ├── init-kafka-topics.sh      # Kafka topic 预创建（5 个业务 topic）
│   ├── init-mongo.js             # MongoDB 应用用户与库初始化
│   └── init-rustfs.sh            # RustFS bucket 创建、匿名读策略、CORS、控制台凭据（方案 §13.13）
├── docs/
│   ├── adr/                      # 架构与技术决策记录（001、002）
│   ├── grpc/                     # protoc-gen-doc 产出
│   └── superpowers/              # 需求（本文件）与实施计划
├── helm/
│   └── ceramic-trade/            # Helm Chart（8 服务 Deployment + Service + 基础设施 StatefulSet + NetworkPolicy）
├── docker-compose.yml            # 本地全栈联调（8 微服务 + 基础设施）
├── docker-compose.infra.yml      # 仅基础设施（MySQL/Redis/Kafka/MongoDB/RustFS/ES/Filebeat/Jaeger/Prometheus/Grafana）
├── .github/workflows/
│   ├── ci.yml                    # lint → test(unit+integration) → docker build → push GHCR
│   └── cd.yml                    # 触发 ArgoCD 同步
├── go.work                       # Go workspace（use ./services/* ./pkg）
├── Makefile                      # make test / lint / proto / migrate-up / dead-letter-replay
├── .env.example                  # 环境变量模板（提交到仓库，不含真实密钥）
├── .env                          # 本地环境变量（.gitignore）
├── .gitignore
└── README.md
```

| # | 需求 |
|---|------|
| ST1 | **每服务标准布局：** `cmd/` + `internal/` + `migrations/` + `Dockerfile` + 独立 `go.mod`。**gateway 无 `migrations/`**（无数据库）；notify-svc 的 `migrations/` 存 MongoDB 索引初始化脚本而非 SQL |
| ST2 | **`internal/` 不得跨服务引用：** 服务间只经 REST / gRPC / Kafka 通信（方案 §12.1）；共用代码一律下沉 `pkg/` |
| ST3 | **`gateway/internal/webrender/` 内部代码隔离：** SSR 渲染与收银台页集中在此包，不与 `proxy` / `auth` 交叉引用，以便后续整体拆为独立 **web-svc**（方案 §八 Flutter 备注中的拆分触发条件） |
| ST4 | **合并模块以子目录承载，不新建服务目录：** `ca-svc/internal/{certificate,contract}/` 两个模块共用 `:8086` 与 `ca_db`（§4.3 / §4.5）；`product-svc/internal/coupon/` 与产品共用 `:8082` 与 `product_db`（§4.2）。`proto/ca/v1/ca.proto` 内含 `CertificateService` + `ContractService` 两个 service，`proto/product/v1/product.proto` 内含 `ProductService` + `CouponService` |
| ST5 | **`proto/` 集中式单一目录：** 全部服务共用，buf 管理 lint 与 breaking change；`gen/go/` 为生成产出，入 `.gitignore` 不提交（§3.9） |
| ST6 | **`pkg/` 为独立 Go module：** 自有 `go.mod`，经根 `go.work` 的 `use ./pkg` 被各服务引用；`pkg/outbox` 仅 order-svc / user-svc / sourcing-svc 三个发布服务依赖（§2.3） |
| ST7 | **骨架占位：** 各服务 `Dockerfile`、`docker-compose.yml`、`ci.yml` / `cd.yml`、`helm/` 模板在项目初始化时为骨架占位，在对应 Phase 实现时填充（§2.4 构建顺序） |

---

## 九、REST 端点总表（全项目唯一权威源）

> **定位：** 全项目 REST 端点的**唯一定义处**（方案文档 §三 流程图中出现的端点仅为步骤标注，不再重复定义）。新增 / 修改端点**先改本表**再改代码与各节需求。
> **通用约定：** ① 全部业务端点前缀 `/api/v1/`，经 gateway 转发（`/ws/chat` 除外，直连 notify-svc）；② 分页遵守 GC23（列表 `page` + `page_size`，inbox 与会话历史用游标）；③ 每个端点显式 `RequireRole`，跨用户资源另做归属校验（M4 / GC8）；④ Web 返回 HTML、Flutter 返回 JSON，同一路径两种表述（GC21 / GW12）；⑤ 写操作幂等键：`POST /orders` 用 `Idempotency-Key` 头（OR16），支付用 `biz_no` / `refund_no`（PAY5），核销用 `coupon:idem:{order_id}` 的 DB 唯一索引（PR18），签章用 `order_id`（CT8）。
> **角色缩写：** 公 = 无需认证 / 登录 = 任意已认证用户 / C = customer / S = sales / I = inspector / A = admin / SA = senior_admin / SUP = supplier。

### 9.1 user-svc（:8081）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| GET | `/api/v1/auth/challenge` | 取注册 PoP nonce（响应 `{nonce_id, nonce}`，注册请求须回传 `nonce_id`） | 公 | `user:challenge:{nonce_id}`，GETDEL 单次使用（U2 / CA2） |
| POST | `/api/v1/auth/otp/send` | 发送邮箱 OTP | 公 | 统一 204，60s / 10 次每日闸门（U2 / GC17） |
| POST | `/api/v1/auth/register` | 注册（**customer / supplier**） | 公 | 必填 `code` + `public_key_pem` + **`nonce_id`** + `pop_signature`（U2 / U4）；`role` 白名单 `customer\|supplier`，缺省 customer；supplier 注册落 `status='pending_review'`，不可登录、待 U20 审核通过后转 `active` |
| POST | `/api/v1/auth/login` | 登录 → access(15min) + refresh(7d) | 公 | 5 次/自然日锁定（U5） |
| POST | `/api/v1/auth/refresh` | 刷新 token（rotation + 复用检测） | **公（豁免 `JWTAuth`）** | 以请求体 refresh token 认证；access 过期后必须仍可调（U6 / FE8） |
| POST | `/api/v1/auth/logout` | 登出，吊销本用户全部 refresh | 登录 | U6 |
| POST | `/api/v1/auth/change-password` | 改密，成功后吊销全部会话 | 登录 | U6 |
| POST | `/api/v1/auth/password-reset/otp/send` | 发送密码重置 OTP（邮箱） | 公 | 复用 U2 两道闸门与 `user:otp:{email}`（`purpose=reset`）；已注册邮箱才发信，未注册同样返回 204（防枚举），U6 |
| POST | `/api/v1/auth/password-reset` | 校验 OTP + 新口令重置 | 公 | 成功后 `RevokeAll` 吊销全部会话（fail-closed 同改密时序），U6 / U25 |
| GET | `/api/v1/users/me` | **当前用户信息**（SSR Header / 账号安全页 / 证书状态取数） | 登录 | 仅本人，U23 |
| PUT | `/api/v1/users/me/name` | 本人改名 | 登录 | 仅本人（路径无 id），U16 |
| POST | `/api/v1/users/me/certificate/reissue` | 证书自助补发 | 登录 | 新公钥来自浏览器，U21 |
| GET | `/api/v1/admin/certificates` | 证书列表（查 users 冗余字段） | A / SA | U21 |
| POST | `/api/v1/admin/certificates/{cert_id}/revoke` | 吊销证书 | A / SA | 转 ca-svc gRPC |
| POST | `/api/v1/admin/certificates/verify` | 调试验签 | A / SA | 转 ca-svc gRPC |
| GET | `/api/v1/admin/customers` | 客户列表（搜索 / 筛选 / 分页；**筛选参数 `sales_id=unassigned` 返回待分配（无绑定销售）客户清单**，U8 / AD51） | S / A / SA | 销售仅见本人名下（U16）；`sales_id=unassigned` 取 `sales_id IS NULL` 的客户，不受该归属限制（其本就无归属销售） |
| GET | `/api/v1/admin/customers/{id}` | 客户详情（仅基础信息） | S / A / SA | U16；**订单状态统计（AD52）由 gateway SSR 层对该客户逐状态调 `GET /api/v1/orders?customer_id={id}&status={S}&page_size=1` 读 `total` 聚合（10 状态），不新增专用统计端点（分页 `total` 即该状态行数）** |
| PUT | `/api/v1/admin/customers/{id}/sales` | 绑定 / 更换绑定销售 | A / SA | U17 |
| GET | `/api/v1/admin/employees` | 员工列表 | SA | U18 |
| POST | `/api/v1/admin/employees` | 创建员工（含工号 / 初始密码） | SA | 置 `must_change_password=1`，U18 |
| GET | `/api/v1/admin/employees/{id}` | 员工详情 | SA | U18 |
| GET | `/api/v1/admin/employees/options` | **员工选项（OR15 指派驻场监造的下拉数据源）**：查询参数 `role`（必填，仅 `inspector`），返回 minimal `{user_id, name, employee_no}`，按 `name` 排序 | A / SA | U18 / OR15 / AD73；员工全量列表为 SA 独占（U18），无本端点则 admin 视角的指派表单无数据可填 |
| PUT | `/api/v1/admin/employees/{id}` | 编辑员工（含改名 / 改角色） | SA | 改角色先 RevokeAll 再落库，U18 |
| POST | `/api/v1/admin/employees/{id}/status` | 禁用 / 启用 | SA | U18 |
| POST | `/api/v1/admin/employees/{id}/reset-password` | **重置员工口令**（生成一次性口令 + 邮件直发 + 置 `must_change_password=1` + `RevokeAll`） | SA | GC33 / U18 |
| GET | `/api/v1/admin/suppliers` | 供应商列表（含能力标签；`status=pending_review` 为待审核列表） | A / SA | U19 |
| GET | `/api/v1/admin/suppliers/{id}` | **供应商详情（基础信息 + 能力标签；AD56 审核页的数据源）** | A / SA | U19 / AD56 |
| POST | `/api/v1/admin/suppliers/{id}/approve` | 供应商审核通过（`pending_review` → `active`） | A / SA | U20 |
| POST | `/api/v1/admin/suppliers/{id}/reject` | 供应商审核拒绝（`pending_review` → `disabled`，`reason` 必填） | A / SA | U20 |
| PUT | `/api/v1/admin/suppliers/{id}` | 编辑供应商 | A / SA | U19 |
| POST | `/api/v1/admin/suppliers/{id}/status` | 禁用 / 启用（**作用域仅 `active ↔ disabled`**；`pending_review` → 409，须走审核端点） | A / SA | U19 / U20 |
| PUT | `/api/v1/admin/suppliers/{id}/tags` | 能力标签 upsert（L1 材质 + 质量等级） | A / SA | U9 |
| DELETE | `/api/v1/admin/suppliers/{id}/tags/{category}` | 删除某材质标签 | A / SA | U9 |
| GET | `/api/v1/admin/ops/dead-letters` | 本服务 outbox 死信列表 | SA | OR20 / EV7 / AD77 |
| POST | `/api/v1/admin/ops/dead-letters/{id}/replay` | 死信人工重放 | SA | OR20 / EV7 / AD77 |

### 9.2 product-svc（:8082，含优惠券模块）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| GET | `/api/v1/products` | 产品列表（搜索 / 分类筛选 / 分页 + 可选 `quality_standard`） | 公 | 按访问者区域展示价格；**未登录 / 无区域按 `DEFAULT_REGION_ID`**（PR4 / PR8）。**默认仅返回在售产品**（PR22 首页取在售、PR8 浏览侧口径；公开端点不返回草稿 / 下架，管理端读全状态走 `GET /api/v1/admin/products`）。**可选查询参数 `quality_standard`（0–5，缺省按 SGS(1) 计价）**——浏览态用缺省、确认订单页切换质量时带上以取该等级价（PR23）。**可选 `sort`（默认 `created_at DESC`）、`limit`（≤20，首页推荐用，PR22）；`featured` 置顶参与排序**。**可选 `region_id`——登录态由服务端按 JWT `region_id` claim 覆盖客户端传值，未登录访客才允许按 `region_id` 或 `DEFAULT_REGION_ID` 计价**（PR4 / J12） |
| GET | `/api/v1/products/{id}` | 产品详情（图文 + 区域价 + 可用券提示 + 可选 `quality_standard`） | 公 | PR9；未登录按 `DEFAULT_REGION_ID`（PR4）；`quality_standard` 同上一行 |
| GET | `/api/v1/categories` | 品类树（L1 材质 + L2 器型） | 公 | 亦为打标下拉数据源（PR3 / AD55） |
| GET | `/api/v1/admin/products` | 产品列表（管理端，**含草稿 / 在售 / 下架全状态** + 搜索 / 分类筛选 / 分页） | A / SA | PR2 / PR8 / AD47 / AD50；公开 `GET /products` 只回在售，管理端读全状态走本端点 |
| GET | `/api/v1/admin/products/{id}` | 产品详情（管理端，**全状态**，AD47 编辑表单数据源） | A / SA | PR2 / AD47；不受 PR9 在售约束（管理端 CRUD 与读端点不受限） |
| POST | `/api/v1/admin/products` | 创建产品 | A | PR2 |
| PUT | `/api/v1/admin/products/{id}` | 编辑产品 | A | PR2 |
| DELETE | `/api/v1/admin/products/{id}` | 删除产品 | A | PR2 |
| POST | `/api/v1/admin/products/{id}/status` | 上架 / 下架 | A | PR2 |
| PUT | `/api/v1/admin/products/{id}/region-prices` | 区域定价系数维护 | A | PR13 |
| POST | `/api/v1/admin/media/presign` | 产品 / 宣传图预签名 PUT | A | 5min，限定 Content-Type（PR5 / GC29）；**响应回带服务端生成的 `object_key`**（GC39），入参含 `bucket`（`product-media` / `promotion-media`）与关联 `product_id`（宣传图可空） |
| POST | `/api/v1/admin/media` | **媒体回流提交**：直传成功后提交 `object_key` → 服务端 `HeadObject` 复核存在性 / 大小 / MIME（GC39）→ 通过则写 `media` 表（关联 `product_id` 或宣传位）+ **同步生成 WebP 缩略图**（PR7）+ 置可用；不合规 `DeleteObject` + 拒绝入库 + `upload_rejected_total`（GC39） | A | PR5 / PR7 / GC29 / GC39 / AD49；`GET /api/v1/promotions`（PR22）与产品图展示的数据源即本端点写入的 `media` 表 |
| GET | `/api/v1/coupons/available` | 当前客户可用优惠券 | C | 询价车选券数据源（CL24） |
| GET | `/api/v1/promotions` | 首页宣传图列表（`promotion-media` 公开读） | 公 | 返回最近上传 `object_key` 列表（默认 ≤5，按上传时间倒序），PR22 / CL7a |
| GET | `/api/v1/admin/coupon-templates` | 券模板列表 | A / SA | PR12 |
| POST | `/api/v1/admin/coupon-templates` | 创建券模板 | A / SA | PR12 |
| PUT | `/api/v1/admin/coupon-templates/{id}` | 编辑券模板 | A / SA | PR12 |
| DELETE | `/api/v1/admin/coupon-templates/{id}` | 删除券模板（**软删**：置 `enabled=0`，已发放实例仍可核验核销） | A / SA | PR12 |
| POST | `/api/v1/admin/coupons/issue` | 管理发券（可批量 / 定向） | A / SA | PR14 ③ |
| POST | `/api/v1/sales/coupons/issue` | 销售定向发券（本人绑定客户） | S | 无需审批，PR15；请求体 `{template_id, customer_id}`（单发），服务端经 user-svc `GetUser` 校验绑定关系（非本人客户 403） |
| GET | `/api/v1/sales/coupon-templates` | 销售发券模板列表（只读，AD13 数据源） | S | PR12 / PR15；仅读，无 CRUD 权限 |
| GET | `/api/v1/admin/coupons/stats` | 券发放统计（按模板 / 时间返回已发放 / 已使用 / 已过期数量） | A / SA | 数据源 `coupon_instances`，PR14 / AD59 |
| GET | `/api/v1/admin/coupons/usages` | 核销记录（`order_id` / `customer_id` / 核销时间） | A / SA | 数据源 `coupon_usages`，分页遵守 GC23，PR18 / AD59 |
| GET | `/api/v1/admin/ops/dead-letters` | 本服务死信列表（**消费侧 `consumer_dead_letter`**——行为发券消费 `order.completed` 的失败记录，GC16 / OB7；product-svc 无 Outbox 发布侧死信） | SA | OR20 ④ / PR14 ② |
| POST | `/api/v1/admin/ops/dead-letters/{id}/replay` | 死信人工重放（复用原事件 `event_id` 保证幂等） | SA | OR20 ④ |

### 9.3 order-svc（:8083）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| POST | `/api/v1/orders` | **确认订单**：幂等创建 `PENDING`（可选 `quality_standard`，缺省 1 = SGS） | C | `Idempotency-Key` 必填；质量等级越界 400（CR1–CR4 / OR16 / O1） |
| GET | `/api/v1/orders` | 订单列表（按角色与归属过滤 + `status` / `created_from` / `created_to` / `customer_id` 筛选） | 登录 | 参数与归属口径见 OR11 |
| GET | `/api/v1/orders/{id}` | 订单详情 + 状态时间线 + 支付状态 | 订单参与者 | OR11 |
| POST | `/api/v1/orders/{id}/cancel` | 取消订单（按状态区间规则） | C / A / SA | §四 取消规则 / OR7–OR9 |
| GET | `/api/v1/orders/{id}/contract` | 合同 HTML + `signing_payload` + `document_hash` | C（本人） | CR5 / CT2 |
| POST | `/api/v1/orders/{id}/contract/signatures` | 提交签章 | C（本人） | 以 `order_id` 幂等，CT3 / CT8 |
| POST | `/api/v1/orders/{id}/payments` | 重开支付单（请求体 `payment_type` = `DEPOSIT`\|`BALANCE`，缺省 `DEPOSIT`）：按 `order_payments` 台账取该类型最大 `seq+1` 生成新 `biz_no` 后调 `CreatePayment`，PAY17 / O1 | C | CR6 / FF9；首张定金单由 CR4 创建、首张尾款单由 FF9 创建，二者之外的重开走本端点（原单须为 `CLOSED` / `FAILED`）；**订单状态前置：`DEPOSIT` 重开要求订单 `PENDING`、`BALANCE` 重开要求订单 `SHIPPED`**；累计 5 张上限由 payment-svc 裁决 |
| GET | `/api/v1/orders/{id}/payments/latest` | `QueryPayment` 查单 + 兜底推进 | 订单参与者 | **可选查询参数 `payment_type`（`DEPOSIT` / `BALANCE`，缺省 `DEPOSIT`）**；`payment_no` 取自 `order_payments` 台账中该类型最大 `seq` 行；**响应回带该 `payment_no`**（故无须先知支付单号即可表示收银台入口）；PAY11 / OR4 / O1；**响应头 `Cache-Control: no-store`**；兜底推进为幂等 CAS，重复调用无副作用。**与 `GET /api/v1/payments/{payment_no}`（OR19）为同一底层 `QueryPayment` 的两个 REST 出口——同一支付单的状态与金额口径必须一致，不得做出两份不一致的查单** |
| GET | `/api/v1/payments/{payment_no}` | 收银台取数：`amount` / `currency_code` / `expire_at` / `status` / `pay_token` / `order_id`（内部 `QueryPayment` by `payment_no`） | C（本人订单） | OR19；**响应头 `Cache-Control: no-store`**；gateway SSR 调用时按 GC50 / GC55 携带终端用户 JWT，不得使用 gateway 自身服务身份 |
| POST | `/api/v1/cashier/{payment_no}/confirm` | `ConfirmPay` 模拟付款 | C（本人订单） | PAY6；**收银台页面本身由 gateway SSR 渲染，见 §9.6，**不落在 order-svc |
| POST | `/api/v1/cashier/{payment_no}/cancel` | 收银台「取消」：内部 `ClosePayment` 关闭支付单，订单保持 `PENDING` 可重开 | C（本人订单） | PAY12 / CR6；**不等同于取消订单**——不退款、不作废合同、不回滚券 |
| POST | `/api/v1/orders/{id}/acceptance` | 客户确认验收 → 创建尾款支付单 | C（本人） | **前置状态 `SHIPPED`**；FF9；**响应回带新建 BALANCE 支付单的 `payment_no`**（客户端据此跳转 `GET /api/v1/cashier/{payment_no}`，CL48）；**重复提交幂等：若该订单已有 BALANCE 台账行且其支付单为 `INIT`（未过期）/ `SUCCESS`，复用既有 `seq` / `biz_no` 返回原单、不重算 `seq+1`（PAY17 准入同口径）；仅当既有尾款单为 `CLOSED` / `FAILED` 才 `seq+1` 重开** |
| PUT | `/api/v1/orders/{id}/assignment` | 指派驻场监造 | A / SA | 仅 SUPPLIER_SELECTED 及之后，OR15 |
| POST | `/api/v1/orders/{id}/production` | 确认生产开始（SUPPLIER_SELECTED → IN_PRODUCTION） | I | 前置 `orders.inspector_id` 已指派（OR15），未指派返回 FailedPrecondition(409)；操作者须为 `inspector_id` 本人；FF1 |
| POST | `/api/v1/orders/{id}/progress` | 生产进度更新 | I | FF2；**操作者须为该订单的 `inspector_id` 本人**（对称 FF1，GC8） |
| POST | `/api/v1/orders/{id}/qc` | 质检结果录入（通过 / 不通过） | I | 可多次，FF5 / FF6；**操作者须为该订单的 `inspector_id` 本人**（对称 FF1，GC8）。**请求体：`result`（passed/failed）/ `rework_reason`（failed 必填）/ `report_object_keys[]`（质检报告对象键，经 `media/presign` `purpose=qc_report` 预签名并直传后回传）——落 `qc_reports.report_object_keys`，并对这些 key 做 `HeadObject` 复核后置 `order_media.usable=1`（FF4）** |
| POST | `/api/v1/orders/{id}/shipment` | 出运登记（船名 / 航次 / 柜号 / ETD） | S / A | **前置状态 `QC_PASSED`**；写 shipping 表，FF7；**操作者须为该订单的 `sales_id` 本人**（`admin` / `senior_admin` 豁免，GC8） |
| POST | `/api/v1/orders/{id}/shipment/bl` | 提单 `object_key` 落库 → 推进 `SHIPPED` | S / A | HeadObject 复核后落库并写 `order_media` 登记（`purpose=bl`），FF8；**操作者须为该订单的 `sales_id` 本人**（`admin` / `senior_admin` 豁免，GC8） |
| POST | `/api/v1/orders/{id}/media/presign` | 订单单据预签名 PUT（**按用途分角色**：质检报告 `I`、提单 `S` / `A`） | I / S / A | `order-media` 私有桶，GC29；**客户不可申请**（避免对私有桶任意上传，GC8）。**请求体：** `{purpose}`（`qc_report` / `bl`，须与角色交叉校验——`I` 仅可 `qc_report`、`S` / `A` 仅可 `bl`）；**操作者归属校验：** 须为该订单的 `inspector_id`（`qc_report`）或 `sales_id`（`bl`）本人，`admin` / `senior_admin` 豁免。**响应：** `{object_key, upload_url, expires_at}`（`object_key` 由服务端生成，GC39）。**签发时同一事务向 `order_media`（O1）写登记行 `(order_id, object_key, purpose, uploaded_by)`**；回流 `HeadObject` 复核通过后置 `usable=1` |
| GET | `/api/v1/orders/{id}/media/download` | 预签名 GET 下载（按需重签，1h） | 订单参与者 | **查询参数 `object_key`（必填，指定下载哪个对象；不传时不猜默认值）**；服务端以 `order_media`（O1）登记行判定 `purpose` 与归属，**登记行缺失或不属于本订单 → 404**（不得靠 object_key 路径字符串猜测用途）。**按用途二次校验：`purpose=qc_report` 仅 `inspector` / `admin` / `senior_admin` / 客户本人可下，`purpose=bl` 为订单参与者（含供应商）**；GC29；**供应商视角按 OR11 裁剪金额字段** |
| GET | `/api/v1/admin/ops/saga-compensations` | Saga 补偿失败列表（订单号 / 动作 / 失败原因 / 重试次数） | SA | OR20 / AD75 |
| POST | `/api/v1/admin/ops/saga-compensations/{id}/replay` | 补偿人工重放 | SA | OR20 / AD75 |
| GET | `/api/v1/admin/ops/payment-reopen-exhausted` | 支付重开超限（累计 5 张）订单列表 | SA | OR20 / PAY17 / AD76 |
| GET | `/api/v1/admin/ops/stuck-orders` | 卡单滞留订单列表（含 `SHIPPED` 30d） | SA | OR20 / EV8 |
| POST | `/api/v1/admin/ops/stuck-orders/{id}/finish` | 人工标记完结（**仅 `SHIPPED` 滞留订单**） | SA | OR20 / EV8 ④ |
| GET | `/api/v1/admin/ops/dead-letters` | 本服务 outbox 死信列表（事件类型 / payload / 失败原因） | SA | OR20 / EV7 / AD77 |
| POST | `/api/v1/admin/ops/dead-letters/{id}/replay` | 死信人工重放 | SA | OR20 / EV7 / AD77 |

> **§9.3 补充：** 供应商（`role=supplier`）查询订单与支付时，响应按 **OR11 字段裁剪**剔除金额；`/api/v1/admin/ops/dead-letters` 在 **order-svc / user-svc / sourcing-svc** 三个 Outbox 服务上各有一份（路径与角色一致，**覆盖发布侧 `outbox_dead_letter` 与消费侧 `consumer_dead_letter` 两类**）；**product-svc 与 notify-svc 亦各有一份**（消费侧死信，§9.2 / §9.5），管理后台按服务维度分别拉取。

### 9.4 sourcing-svc（:8084）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| GET | `/api/v1/sourcing` | 寻源单列表（管理全量；**供应商仅见 `sourcing_invitations` 中含自身的寻源单**，S1） | A / SA / S（只读）/ SUP | S11 / 销售只读；SUP 过滤依据为邀约快照，非查询时重算匹配；**SUP 视角每行附 `bid_submitted`（自身是否已报价，SP4 待报价数）**。**查询参数：`status`（可重复，多值 OR：`OPEN` / `UNDER_REVIEW` / `SUPPLIER_SELECTED` / `CANCELLED`）、`bid_submitted`（bool，仅 SUP 视角生效）、`page` / `page_size`（GC23）；SP4 待报价数 = `status=OPEN&bid_submitted=false` 的 `total`、SP5 中标数 = `status=SUPPLIER_SELECTED` 的 `total`、SP8 待报价列表 = `status=OPEN&bid_submitted=false`——`total` 为筛选后计数（GC23），不传筛选则回全量** |
| GET | `/api/v1/sourcing/{id}` | 寻源单详情（报价列表 + Top 3） | A / SA / S（只读）/ **SUP（供应商视角）** | S8 / S15；**SUP 须在该寻源单的 `sourcing_invitations` 内（否则 403，S1）；响应按角色裁剪：剔除报价列表与 Top 3（竞对信息），仅返回 `items` 明细 / `categories` / `quality_standard` / `deadline` + 自身报价（S6）**，裁剪口径与 OR11 同款；SUP 在本端点上无写操作，报价一律经 S6 的 `/api/v1/sourcing/{id}/bids` |
| POST | `/api/v1/sourcing/{id}/bids` | 提交 / 修改报价（价格 + 交期） | SUP | **先校验在该寻源单 `sourcing_invitations` 内（否则 403，同详情端点，S6）**，再按 `deadline` 校验，S6 |
| GET | `/api/v1/sourcing/bids` | 我的历史报价 | SUP | SP 竞价记录页 |
| POST | `/api/v1/sourcing/{id}/select` | 选定供应商 | SA | ≥3 家 `selection_source=top3`；<3 家 `manual`，S11–S13 |
| GET | `/api/v1/sourcing/suppliers/stats` | 供应商竞标成功率统计 | A / SA | S21 |
| GET | `/api/v1/admin/ops/dead-letters` | 本服务 outbox 死信列表 | SA | OR20 / EV7 / AD77 |
| POST | `/api/v1/admin/ops/dead-letters/{id}/replay` | 死信人工重放 | SA | OR20 / EV7 / AD77 |

### 9.5 notify-svc（:8089）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| GET | `/ws/chat?token=<JWT>` | WebSocket 握手（不经 gateway） | 登录 | N1 / N2 日志脱敏 |
| GET | `/api/v1/notifications` | 站内消息列表（游标分页；可选 `type`（通知编号）/ `created_from` / `created_to` / `limit`（默认 20）筛选——AD70 下拉最近 20 条 / AD71 按类型与时间筛选） | 登录 | N36 |
| GET | `/api/v1/notifications/unread-count` | 未读数（30–60s 轮询） | 登录 | N25，不得被角色限流误伤 |
| POST | `/api/v1/notifications/{id}/read` | 单条置已读 | 登录 | N36 |
| POST | `/api/v1/notifications/read-all` | 全部置已读 | 登录 | N36 |
| GET | `/api/v1/conversations/{id}/messages` | 询盘会话历史（按 `seq` 升序，游标分页） | 会话双方 | N36 |
| GET | `/api/v1/conversations` | 询盘会话列表（对方摘要 / 最后消息 / **会话维度未读数**，游标分页） | 登录（客户见本人会话；销售见本人绑定客户会话） | N39 / AD10 |
| GET | `/api/v1/conversations/unread-count` | **会话维度**未读数（与 inbox 未读数分列，不合并） | 登录 | N40 / CL66 |
| POST | `/api/v1/conversations/{id}/read` | **会话已读位点上报**（body `last_read_seq`，单调推进） | 会话双方 | N42 / N36 |
| GET | `/api/v1/admin/ops/dead-letters` | 本服务死信列表（**MongoDB 消费死信集合**，N37——含邮件投递失败与 #22 `target_roles` 解析失败，N20 / N21） | SA | OR20 ④ / N37 |
| POST | `/api/v1/admin/ops/dead-letters/{id}/replay` | 死信人工重放（复用原事件 `event_id` 保证幂等） | SA | OR20 ④ / N37 |

### 9.6 gateway（:8080）

| 方法 | 路径 | 作用 | 角色 | 备注 |
|---|---|---|---|---|
| GET | `/health` `/ready` `/metrics` | 健康与指标（豁免限流） | 公（内网） | GC1 / GW4 |
| GET | `/static/vendor/*` | 自托管前端脚本（embed） | 公 | 不挂鉴权与限流，FE6 |
| GET | `/api/v1/dashboard` | 管理后台 Dashboard（SSR + gRPC 聚合） | 内部角色 | GW6 / GW8 |
| GET | `/api/v1/admin/audit-logs` | 审计日志查询代理（ES） | SA | 参数白名单，GW5 |
| GET | `/api/v1/cashier/{payment_no}` | 收银台页（gateway SSR，扮演第三方支付页） | C | GW12 / 方案 §5.4；渲染前经 order-svc `GET /api/v1/payments/{payment_no}` 取数（OR19） |
| * | `/api/v1/**` | 反向代理到对应业务服务 | — | GW2 |

> **新增端点流程：** 在对应服务小节追加行 → 同步该服务需求节的编号条目（CR / OR / FF / S / PR / N 系列）→ 前端需�