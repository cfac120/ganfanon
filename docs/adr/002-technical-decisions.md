# ADR-002: 关键技术实现决策

> 日期：2026-05-16  
> 状态：已接受  
> 关联：ADR-001（架构决策）、`ganfanon.md` v2.3

## 背景

在 ADR-001 确认了 11 服务架构的合理性之后，针对 6 个关键技术实现点进行了深入讨论，本 ADR 记录每个决策的原理和理由。

---

## 决策 1：gRPC 弹性 — pkg/grpcx/ 公共拦截器

**决定**：在 `pkg/grpcx/` 实现三个 gRPC 拦截器，所有服务复用。

**拦截器链（洋葱模型）**：Timeout（最外层）→ Retry（中间）→ CircuitBreaker（最内层）

| 拦截器 | 配置 | 关键设计 |
|--------|------|----------|
| Timeout | 默认 3s，支付等可放宽到 5s | 下游超时必须小于上游；defer cancel() 防止 goroutine 泄漏 |
| Retry | 最多 2 次，指数退避 100ms→200ms | 仅幂等操作重试；支付/核销不重试 |
| CircuitBreaker | 连续失败 5 次→熔断 30s | 连续计数（非滑动窗口）；只对网络/超时错误计数，业务错误不计入 |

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
| 消费端 | 消费者幂等（event_id 去重） | at-least-once 语义下的重复消费 |

**多实例 Worker 并发**：`SELECT ... FOR UPDATE SKIP LOCKED` 确保同一行不被多个 Worker 重复投递。

**Saga 补偿**：任一正向操作失败 → 发布 Failure 事件 → 之前成功的服务各自消费并回滚（逆序补偿）。

**替代方案**：纯 gRPC + goroutine（否决——丢失 Outbox + Saga 练习价值）；Redis Streams（否决——Kafka 是明确的学习目标）

---

## 决策 3：JWT 双 Token — Access + Refresh

**决定**：Access Token（15min，无状态，Header 传输）+ Refresh Token（7d，存 Redis，httpOnly Cookie 传输）。

| Token | 存储位置 | 传输方式 | 吊销方式 |
|-------|---------|---------|---------|
| Access | 不存储（JWT 签名自验证） | Authorization Header | 等自然过期 |
| Refresh | Redis（key=user_id） | httpOnly Cookie | 从 Redis 删除 |

**Refresh Token Rotation**：每次刷新签发新的一对 Token，旧 Refresh Token 立即失效。若旧 Token 被攻击者使用则检测异常。

**替代方案**：单 Token 长期有效（否决——无法吊销）；Access 也存 Redis（否决——失去 JWT 无状态优势）

---

## 决策 4：订单状态机 — 代码内 map 表达

**决定**：在 order-svc 代码内用 `map[Status][]Status` 定义合法转换，不使用数据库状态表。

**原因**：12 个状态的转换规则是业务固化的，不会频繁变动。代码内定义具备编译期检查和单测覆盖能力，数据库驱动对练习项目过度设计。

**涉及外部服务的转换**：先调外部服务成功，再推进状态（如 CONFIRMED → SOURCING 前必须 contract-svc 签章 + payment-svc 定金成功）。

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

**决定**：密钥对在浏览器通过 Web Crypto API 生成，私钥存 IndexedDB，签名在浏览器本地完成，私钥永不出浏览器。

**职责分离**：

| 组件 | 职责 |
|------|------|
| 浏览器（Web Crypto API） | 生成密钥对、存储私钥、对文档哈希签名 |
| ca-svc | 签发证书（持有公钥）、验签、吊销 |
| contract-svc | 合同 PDF 生成、协调签章流程、签名图片叠加 |

**替代方案**：服务端生成密钥对 + 用户下载私钥（否决——私钥传输过程暴露，不符合电子签名安全原则）；完全服务端签名（否决——无法保证不可抵赖性，CA 证书失去意义）

---

*此 ADR 在 `ganfanon.md` 修订时同步更新。*
