# ADR-001: CeramicTrade 核心架构决策

> 日期：2026-05-15  
> 状态：已接受  
> 关联方案：`ganfanon.md` v2.2

## 背景

CeramicTrade 是一个 11 微服务的练习项目。在方案审查和架构头脑风暴中，针对 5 个关键架构决策进行了深入讨论，本 ADR 记录最终结论和理由。

---

## 决策 1：服务粒度 — 维持 11 个服务，order-svc 不再拆分

**决定**：order-svc 保持当前职责边界（询盘/报价/审批/下单/状态机/提单/进度追踪），通过内部 package 划分控制复杂度。

**替代方案**：
- 拆出 fulfillment-svc（提单/生产/质检）→ 否决，会导致 12 状态状态机跨两个服务分布，同步复杂
- 抽取独立 orchestrator-svc → 否决，增加一层 gRPC 调用，编排逻辑与订单领域知识高度重叠

**影响**：order-svc 仍是最大服务，但状态机完整性得以保持。若未来订单域复杂度进一步增长，优先拆出 fulfillment 域。

---

## 决策 2：API Gateway — 自建 Gin Gateway

**决定**：保持 Gin 自建 gateway（JWT + 路由 + 限流），不引入 Kong/APISIX。

**替代方案**：
- Kong/APISIX → 否决，运维复杂度（Postgres + 插件开发）偏离"练习 Go 微服务"核心目标
- 限流下沉到 Ingress 层 → 部分否决，Ingress 层限流与 gateway 层互为补充，但按用户/角色粒度的限流必须在应用层

**影响**：需自行实现令牌桶限流和 gRPC 调用熔断。gateway 额外承担 Dashboard 聚合职责（errgroup 并行 gRPC 调用），从纯透传变为"透传 + 少量聚合"。

---

## 决策 3：消息队列 — 保留 Kafka

**决定**：保持 Kafka 事件驱动方案，使用 Outbox 模式 + Saga 补偿。

**替代方案**：
- Redis Streams → 否决，该项目明确将 Kafka 列为练习目标
- 纯 gRPC + goroutine → 否决，丢失 Outbox + Saga 的核心练习价值
- MVP Redis → 二期 Kafka → 否决，接口抽象层增加当前复杂度且"二期重构"风险高

**影响**：本地开发需运行 Kafka 容器（3 broker 或 KRaft 单节点），调试复杂度略高，但这是主动选择的学习代价。

---

## 决策 4：服务间通信 — 接受编排模式

**决定**：order-svc 作为订单流程编排器，同步调用 5 个下游服务（payment/contract/coupon/sourcing/review），每个调用配置超时（3s）+ 熔断（连续失败 5 次 → 熔断 30s）。

**替代方案**：
- 事件驱动异步链 → 否决，支付验证和优惠券核销必须同步返回结果给用户
- 独立 orchestrator-svc → 否决，与 order-svc 共享状态上下文，两个服务难以划清边界

**影响**：order-svc 是订单流程的关键路径单点，熔断机制是必要的防护。

---

## 决策 5：前端架构 — 统一 API，Gateway 轻量聚合

**决定**：不引入 BFF 层（Backend for Frontend），所有端（客户 Web / 管理后台 / 供应商 Web / Flutter）共用同一套 REST API。Dashboard 等少数需要跨服务数据的场景，由 gateway 通过 `errgroup` 并行 gRPC 调用做聚合。

**替代方案**：
- 独立 BFF（client-bff / admin-bff / supplier-bff / mobile-bff）→ 否决，服务数从 11 膨胀到 15，MVP 严重过度设计
- 纯透传（前端多次请求）→ 否决，Dashboard 需要聚合 4+ 个服务数据，前端多次请求体验差

**影响**：gateway 职责从纯透传扩展为"透传 + 轻量聚合"。聚合逻辑限定在 Dashboard 等高频场景，不泛化为通用 BFF。

---

## 架构总览

```
外部 (Web/Flutter) → Ingress (TLS+域名) → Gateway (JWT+路由+限流+聚合)
                                              │ REST
    ┌──────────┬──────────┬──────────┬─────────┼─────────┬──────────┬──────────┐
    ▼          ▼          ▼          ▼         │         ▼          ▼          ▼
user-svc  product-svc  order-svc  contract  sourcing  payment  ca-svc  coupon-svc
                        │ 编排器      -svc      -svc      -svc              │
                        │ gRPC (超时+熔断)      │                            │
                        ├──────────┬───────────┤                            │
                        ▼          ▼           ▼                            │
                   payment-svc  contract-svc  coupon-svc                    │
                                                            │               │
                                                    Kafka ◄──┴───────────────┘
                                                       │
                                                    notify-svc
                                                  (WebSocket+邮件+站内)
```

---

*此 ADR 在 `ganfanon.md` 修订时同步更新。*
