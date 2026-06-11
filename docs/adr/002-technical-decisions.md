# ADR-002: 关键技术实现决策

> 日期：2026-05-16（2026-05-19 修订：同步 sourcing/review 通信模式变更，状态机转换示例修正，新增决策 7 database/sql、决策 8 MinIO→OSS；2026-06-03 同步方案 v2.19）
> 状态：已接受  
> 关联：ADR-001（架构决策）、`ganfanon.md` v2.19（本 ADR 记录决策理由，当前方案可能已更新，以方案正文为准）

## 背景

在 ADR-001 确认了 11 服务架构的合理性之后，针对 6 个关键技术实现点进行了深入讨论，本 ADR 记录每个决策的原理和理由。

---

## 决策 1：gRPC 弹性 — pkg/grpcx/ 公共拦截器

**决定**：在 `pkg/grpcx/` 实现三个 gRPC 拦截器（Timeout/Retry/CircuitBreaker），所有服务复用。

实现细节（洋葱模型顺序、超时值、重试策略、熔断阈值、错误分类、截止时间传播）见 `ganfanon.md` §11.4。

**熔断器状态机**：CLOSED →（连续失败 5 次）→ OPEN →（30s 后）→ HALF_OPEN →（试探成功）→ CLOSED

**替代方案**：各服务各自实现（否决——重复代码）；引入 Hystrix/Resilience4j Go 版（否决——增加外部依赖，项目目标是练习原理）

---

## 决策 2：消息可靠性 — Outbox + Kafka + Saga

**决定**：采用 Outbox 模式保证"业务写入"和"事件发布"的原子性。

**三个环节的分工**：

| 环节 | 机制 | 解决的问题 |
|------|------|-----------|
| 发布端 | MySQL 本地事务（业务 INSERT + outbox INSERT） | 双写原子性 |
| 传输 | Kafka acks=all + min.insync.replicas=2 | 消息不丢、按 order_id 分区有序 |
| 消费端 | 幂等消费（`processed_events` 表 event_id 去重）+ 应用层重试 + 死信指标 | at-least-once 语义下的重复消费和失败处理 |

> **共享 Outbox Worker 框架：** 需要 Outbox 的 4 个服务（order-svc、product-svc、user-svc、sourcing-svc）共用 `pkg/outbox` 提供的通用 Worker 框架。这 4 个服务发布的 Kafka 事件驱动其他服务的业务逻辑（状态机推进、冗余字段同步、行为触发），需要保证业务写入与事件发布的原子性。框架封装轮询 outbox 表、投递 Kafka、重试、死信处理等通用逻辑，各服务只需实现事件序列化和表名配置。消费端在 `pkg/outbox` 基础上提供应用层重试（指数退避）和 event_id 幂等去重。
>
> **不使用 Outbox 的服务：** payment-svc、contract-svc、coupon-svc、review-svc 也发布 Kafka 事件（§2.3 通知事件流），但不需要 Outbox。原因：payment-svc 和 contract-svc 的操作由 order-svc 通过 gRPC 同步编排，业务结果已确定，Kafka 事件仅为通知 notify-svc 推送用户通知；coupon-svc 和 review-svc 发布的事件也仅由 notify-svc 消费用于用户通知。事件丢失影响通知及时性但不损害数据一致性（用户可主动查询订单状态），因此直接发布即可，不引入 Outbox 复杂度。
>
> ca-svc 无 MySQL 且不参与 Kafka（纯 gRPC 服务），不涉及 Outbox。

详细的 outbox worker 流程、死信队列设计和 Saga 补偿映射见 `ganfanon.md` §11.2。

**替代方案**：纯 gRPC + goroutine（否决——丢失 Outbox + Saga 练习价值）；Redis Streams（否决——Kafka 是明确的学习目标）

---

## 决策 3：JWT 双 Token — Access + Refresh

**决定**：Access Token（15min，无状态）+ Refresh Token（7d，存 Redis），双 Token 轮换机制。

Token 配置细节（有效期、存储位置、传输方式、吊销策略、异常检测规则）见 `ganfanon.md` §13.5。

**替代方案**：单 Token 长期有效（否决——无法吊销）；Access 也存 Redis（否决——失去 JWT 无状态优势）

---

## 决策 4：订单状态机 — 代码内 map 表达

**决定**：在 order-svc 代码内用 `map[Status][]Status` 定义合法转换，不使用数据库状态表。

**原因**：12 个状态的转换规则是业务固化的，不会频繁变动。代码内定义具备编译期检查和单测覆盖能力，数据库驱动对练习项目过度设计。

**转换分为三种类型**（详见 `ganfanon.md` §四"转换类型汇总"表）：

| 类型 | 机制 | 示例 |
|------|------|------|
| `[同步]` | 先调外部 gRPC 成功，再推进状态 | PENDING → CONFIRMED：contract-svc 签章 + payment-svc 定金 |
| `[异步]` | Kafka consumer 在 order-svc 内消费外部事件后推进 | SOURCING → SOURCING_REVIEW：消费 sourcing.review.started |
| `[内部]` | order-svc 内操作，不依赖外部服务 | DRAFT → PENDING、IN_PRODUCTION → QC_CHECK 等 |

**替代方案**：数据库 transition 表（否决——状态规则不常变，多一次 DB 查询不必要）；工作流引擎（否决——引入 Temporal/Cadence 等外部依赖偏离练习目标）

---

## 决策 5：Protobuf 目录 — 集中式根目录

**决定**：删除各服务内的 `api/proto/`，所有 proto 定义集中在根目录 `proto/`，用 buf 管理。

```
proto/
├── buf.yaml
├── order/v1/order.proto
├── payment/v1/payment.proto
├── common/v1/common.proto
└── gen/go/          # buf generate 产出（.gitignore）
```

**原因**：Monorepo + 跨服务 gRPC 引用（order-svc 编译时需要 payment-svc 的 proto 定义），集中式是自然匹配。各服务通过 go.mod 的 `replace` 指令引用 `proto/gen/go`。

**替代方案**：各服务独立维护 api/proto/（否决——跨服务引用需互相拷贝 proto 文件或通过 git submodule，在 monorepo 中是反模式）

---

## 决策 6：电子签章 — Web Crypto API 浏览器端签名

**决定**：密钥对在浏览器通过 Web Crypto API 生成，私钥存 IndexedDB，签名在浏览器本地完成，私钥永不出浏览器。合同渲染和 PDF 生成均在浏览器端完成。

**职责分离**：

| 组件 | 职责 |
|------|------|
| 浏览器（Web Crypto API） | 生成密钥对、存储私钥、对文档哈希签名 |
| 浏览器（jsPDF / window.print） | 合同 PDF 渲染 + 签名可视化叠加 |
| ca-svc | 签发证书（持有公钥）、验签、吊销 |
| contract-svc | 合同 HTML 模板渲染、签章流程协调、签名数据存储 |

> 浏览器端 PDF 方案避免了 Go 生态中 HTML→PDF（需 headless Chrome/CGO 依赖）和 PDF 签名叠加（需 pdfcpu/unidoc）的高实现成本。contract-svc 专注业务逻辑，PDF 操作利用浏览器原生能力。

签章流程细节（API 载荷、验证步骤、吊销语义）见 `ganfanon.md` §5。

**替代方案**：服务端生成密钥对 + 用户下载私钥（否决——私钥传输过程暴露，不符合电子签名安全原则）；完全服务端签名（否决——无法保证不可抵赖性，CA 证书失去意义）；服务端 PDF 生成 + 签名叠加（否决——headless Chrome/CGO 依赖 + PDF 操作复杂度与练习价值不匹配）

---

## 决策 7：MySQL 访问层 — database/sql 标准库

**决定**：8 个 MySQL 服务统一使用 Go 标准库 `database/sql` 操作 MySQL，不引入 ORM 或第三方封装库。

**原因**：
- 标准库无外部依赖，不会因第三方库停维而被迫迁移
- 手动 `rows.Scan` 样板代码量在 11 个服务规模下通过 `pkg/db` 提供基于列名映射的 Scan 辅助可有效控制，无需引入 ORM
- 复杂查询（order-svc 状态机转换、sourcing-svc 竞价排序）手写 SQL 最直观
- 与项目"理解底层原理"定位一致——直面 SQL，不依赖 ORM 魔法
- 单测通过 `testcontainers-go` 起真实 MySQL 验证，不需要 mock 数据库层
- `pkg/db` 包装 `database/sql` 的 `rows.Scan` 为按列名映射（而非列位置），减少字段顺序对齐的调试时间

**替代方案**：
- GORM（否决——复杂查询链式调用不直观，反射开销，隐藏 SQL 不利于学习）
- sqlx（否决——已停维 2 年，虽然功能稳定但引入外部依赖的收益不足以抵消维护风险）
- sqlc（否决——动态查询灵活性不足，需 fallback 手写 SQL）

---

## 决策 8：媒体存储 — MinIO（MVP）→ 云 OSS（二期）

**决定**：MVP 阶段使用自建 MinIO（S3 兼容），二期迁移到阿里云 OSS / AWS S3。业务代码全程使用 S3 SDK，切换时仅改配置不改代码。

**原因**：
- MinIO 完全兼容 S3 API，本地 Docker Compose 即可运行，与项目"完全自托管"理念一致
- S3 SDK 抽象层保证未来切换成本极低（改 endpoint + 密钥）
- K8s 以 StatefulSet + PVC 部署，Velero 统一备份
- 二期迁移到云 OSS 时，存量数据通过 rclone 批量同步
- 同时练习了自建对象存储和云 OSS 两种模式

**替代方案**：
- MVP 直接使用云 OSS（否决——本地开发需要公网连接，且与自托管理念冲突）
- 本地文件系统 + NFS（否决——K8s 跨节点共享运维复杂，无对象存储学习价值）
- 全程 MinIO 不上云（否决——用户明确希望在二期练习主流云 OSS）

---

*此 ADR 在 `ganfanon.md` 修订时同步更新。*
