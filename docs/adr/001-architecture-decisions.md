# ADR-001: CeramicTrade 核心架构决策

> 日期：2026-05-15（2026-05-19 修订：同步 sourcing/review 通信模式变更，通信图重绘，新增 MinIO/sqlx 决策见 ADR-002；2026-06-03 同步方案 v2.19；2026-08-26 新增决策 6：三端单域名+路径前缀，不拆子域）
> 状态：已接受  
> 关联方案：`ganfanon.md` v2.19（本 ADR 记录决策理由，当前方案可能已更新，以方案正文为准）

## 背景

CeramicTrade 是一个 11 微服务的练习项目。在方案审查和架构头脑风暴中，针对 6 个关键架构决策进行了深入讨论，本 ADR 记录最终结论和理由。

---

## 决策 1：服务粒度 — 维持 11 个服务，order-svc 不再拆分

**决定**：order-svc 保持当前职责边界（询盘/报价/审批/下单/状态机/提单/进度追踪），通过内部 package 划分控制复杂度。sourcing-svc 拥有独立的竞价生命周期状态机，通过 Kafka 事件与 order-svc 异步通信（非同步 gRPC），各自管理自己的状态完整性。

**替代方案**：
- 拆出 fulfillment-svc（提单/生产/质检）→ 否决，会导致 12 状态状态机跨两个服务分布，同步复杂
- 抽取独立 orchestrator-svc → 否决，增加一层 gRPC 调用，编排逻辑与订单领域知识高度重叠
- 将 sourcing-svc 作为 order-svc 的同步下游（原方案）→ 已否决并修正。寻源流程以小时/天计，同步阻塞无意义。sourcing-svc 改为消费 Kafka 事件启动、发布事件回推 order-svc 推进状态

**影响**：order-svc 仍是最大服务，但状态机完整性得以保持。sourcing-svc 在寻源/竞价域内自治，两个服务通过事件衔接而非同步耦合。若未来订单域复杂度进一步增长，优先拆出 fulfillment 域。

---

## 决策 2：API Gateway — 自建 Gin Gateway

**决定**：保持 Gin 自建 gateway（JWT + 路由 + 限流），不引入 Kong/APISIX。路由转发使用 `httputil.ReverseProxy`，后端服务地址通过环境变量注入，路由表在代码中集中定义。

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

## 决策 4：服务间通信 — 接受编排与异步混合模式

**决定**：order-svc 作为订单流程编排器，同步调用 4 个下游服务（payment/contract/coupon/product），其中 payment/contract/coupon 各有超时（3s）+ 熔断（连续失败 5 次 → 熔断 30s），product-svc 为只读价格查询仅配置超时。sourcing-svc 通过 Kafka 异步通信（寻源以小时/天计，同步阻塞无意义）。review-svc 消费 order.completed Kafka 事件记录"已购"资格，客户提交评价时本地查表验证，与 order-svc 无同步耦合。

**替代方案**：
- 事件驱动异步链 → 部分采纳折中方案。支付验证、优惠券核销、合同签章保持同步（必须实时返回结果给用户）；寻源竞价改为异步事件驱动（sourcing-svc 内部管理完整竞价生命周期，通过 Kafka 事件驱动 order-svc 推进状态）；review-svc 通过 Kafka 事件消费获得已购资格，本地查表验证，与 order-svc 彻底解耦
- 独立 orchestrator-svc → 否决，与 order-svc 共享状态上下文，两个服务难以划清边界

**影响**：order-svc 是订单流程的关键路径单点，熔断机制是必要的防护。

---

## 决策 5：前端架构 — 统一 API，Gateway 轻量聚合

**决定**：不引入 BFF 层（Backend for Frontend），所有端（客户 Web / 管理后台 / 供应商 Web / Flutter）共用同一套 REST API。Dashboard 等少数需要跨服务数据的场景，由 gateway 通过 `errgroup` 并行 gRPC 调用做聚合。

**替代方案**：
- 独立 BFF（client-bff / admin-bff / supplier-bff / mobile-bff）→ 否决，服务数从 11 膨胀到 15，MVP 严重过度设计
- 纯透传（前端多次请求）→ 否决，Dashboard 需要聚合 5 个服务数据，前端多次请求体验差

**影响**：gateway 职责从纯透传扩展为"透传 + 轻量聚合"。聚合逻辑限定在 Dashboard 等高频场景，不泛化为通用 BFF。

---

## 决策 6：三端入口 — 单域名 + 路径前缀，不拆子域

**决定**：客户 / 管理后台 / 供应商三端共用同一域名，由 gateway 按路径前缀区分：`/`（客户端页面）、`/admin`（管理后台页面）、`/supplier`（供应商 Portal 页面）、`/api/v1/*`（三端共用 REST API）。Ingress 仅配置单 host（TLS 在此终止），不按端拆分 `client.` / `admin.` / `supplier.` 子域。后端业务服务（user-svc 等）只认 JWT claims 中的角色做门禁（`RequireRole`），完全不感知域名。

**理由**：
- **FW4 同源假设**：SSR 页面与 REST API 均来自 gateway，同源不触发 CORS；拆子域会使页面与 API 跨域，被迫引入 CORS 配置与跨域 refresh token 处理，与现行前端约束冲突。
- **Token 方案不依赖 cookie 域隔离**：access token 存内存、refresh token 存 localStorage（FW6），非 cookie 承载，子域隔离（cookie 作用域）在本方案中没有收益。
- **权限收敛在角色门禁**：三端的访问控制差异已由 claims 角色 + 逐端点 `RequireRole` 表达，域名不是安全边界，拆子域不带来额外隔离强度。
- **成本不对称**：拆子域引入通配符/多域名 TLS 证书、多 host Ingress 规则、三套 host 配置，而收益在 MVP 阶段不可见。

**替代方案**：
- 三端各拆独立子域 → 否决，破坏同源前提（FW4），额外引入 CORS、通配符证书与多 host 运维成本，隔离收益不成立。
- 管理后台单独子域（常见安全惯例）→ 暂不采纳，管理后台已由角色门禁 + 限流保护；若未来确有独立访问控制面需求，见下方演进路径。

**演进路径（预留）**：若将来确有拆子域理由（如管理后台独立访问控制面、安全审计要求），改动面仅两处——Ingress `rules` 增加对应 host（需通配符 TLS 证书）+ gateway 路由表按 `r.Host` 分流；后端业务服务零改动（只看 claims，不看 Host）。届时需同步修订 FW4 的同源假设。

---

## 架构总览

外部（Web/Flutter）→ Ingress（TLS+域名）→ Gateway（JWT+路由+限流+聚合）。完整的服务拓扑和通信边界见 `ganfanon.md` §2.2–2.3。

---

*此 ADR 在 `ganfanon.md` 修订时同步更新。*
