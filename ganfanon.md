# 陶瓷餐具外贸管理系统 — 初步方案

> **项目代号：** CeramicTrade  
> **文档版本：** v3.0  
> **日期：** 2026-06-10  
> **定位：** 贴近生产实际的微服务全栈练习项目  

> **关联文档：** `CLAUDE.md`（AI 工作上下文摘要），`docs/adr/001-architecture-decisions.md`（架构决策记录），`docs/adr/002-technical-decisions.md`（技术决策记录）。本方案反映最终决定，ADR 记录决策理由和否决过的替代方案。  

---

## 目录

- [陶瓷餐具外贸管理系统 — 初步方案](#陶瓷餐具外贸管理系统--初步方案)
  - [目录](#目录)
  - [一、项目概述](#一项目概述)
    - [1.1 项目背景](#11-项目背景)
    - [1.2 项目目标](#12-项目目标)
    - [1.3 主要技术栈](#13-主要技术栈)
    - [1.4 开发 \& 部署流程](#14-开发--部署流程)
  - [二、业务架构](#二业务架构)
    - [2.1 核心业务角色](#21-核心业务角色)
    - [2.2 各服务职责明细](#22-各服务职责明细)
      - [端口分配](#端口分配)
    - [2.3 服务间通信关系图](#23-服务间通信关系图)
  - [三、业务流程（按角色视角）](#三业务流程按角色视角)
    - [3.1 客户注册 \& 销售绑定](#31-客户注册--销售绑定)
    - [3.2 客户下单流程（含在线询盘 + 合同签章）](#32-客户下单流程含在线询盘--合同签章)
    - [3.3 采购寻源竞价流程（核心新增）](#33-采购寻源竞价流程核心新增)
    - [3.4 生产 \& 质检流程](#34-生产--质检流程)
    - [3.5 出货流程（产地装箱，工厂直发）](#35-出货流程产地装箱工厂直发)
    - [3.6 收货 \& 完结](#36-收货--完结)
    - [3.7 优惠券流程](#37-优惠券流程)
  - [四、订单状态机（按系统视角）](#四订单状态机按系统视角)
    - [转换类型汇总](#转换类型汇总)
    - [支付状态叠加](#支付状态叠加)
  - [五、在线签章 \& 模拟 CA 流程 \& 模拟支付流程](#五在线签章--模拟-ca-流程--模拟支付流程)
    - [5.1 密钥生成与证书签发（客户注册时）](#51-密钥生成与证书签发客户注册时)
    - [5.2 签章流程](#52-签章流程)
    - [5.3 证书吊销与历史签名](#53-证书吊销与历史签名)
    - [5.4 模拟支付接口定义](#54-模拟支付接口定义)
  - [六、在线询盘（客户 - 销售 WebSocket 通信）](#六在线询盘客户---销售-websocket-通信)
    - [6.1 连接认证](#61-连接认证)
    - [6.2 消息路由](#62-消息路由)
    - [6.3 多副本路由](#63-多副本路由)
  - [七、关键事件 \& 通知矩阵](#七关键事件--通知矩阵)
    - [服务间事件（非通知类）](#服务间事件非通知类)
  - [八、前端页面规划](#八前端页面规划)
    - [8.1 客户 Web（客户用）— 完整产品形态](#81-客户-web客户用-完整产品形态)
    - [8.2 管理后台 Web（内部用）— 功能优先](#82-管理后台-web内部用-功能优先)
    - [8.3 供应商 Web Portal（供应商用）— 功能优先，简洁清晰 🆕](#83-供应商-web-portal供应商用-功能优先简洁清晰-)
  - [九、项目结构（Monorepo）](#九项目结构monorepo)
  - [十、MVP 范围 \& 后续规划](#十mvp-范围--后续规划)
    - [10.1 MVP（第一期）](#101-mvp第一期)
    - [10.2 二期（后续扩展）](#102-二期后续扩展)
  - [十一、分布式事务与最终一致性](#十一分布式事务与最终一致性)
    - [11.1 策略概述](#111-策略概述)
    - [11.2 核心模式](#112-核心模式)
    - [11.3 支付幂等性](#113-支付幂等性)
    - [11.4 gRPC 调用弹性](#114-grpc-调用弹性)
    - [11.5 Kafka 消费端错误处理与幂等](#115-kafka-消费端错误处理与幂等)
  - [十二、跨服务数据查询策略](#十二跨服务数据查询策略)
    - [12.1 原则](#121-原则)
    - [12.2 按场景选择](#122-按场景选择)
    - [12.3 冗余字段同步示例](#123-冗余字段同步示例)
  - [十三、补充设计规范](#十三补充设计规范)
    - [13.1 健康检查](#131-健康检查)
    - [13.2 统一错误响应格式](#132-统一错误响应格式)
    - [13.3 测试策略](#133-测试策略)
    - [13.4 API 版本管理](#134-api-版本管理)
    - [13.5 JWT Token 管理](#135-jwt-token-管理)
    - [13.6 输入校验与安全](#136-输入校验与安全)
    - [13.7 Go Workspace](#137-go-workspace)
    - [13.8 基础设施部署策略](#138-基础设施部署策略)
    - [13.9 本地开发配置策略](#139-本地开发配置策略)
    - [13.10 数据库迁移编排](#1310-数据库迁移编排)
    - [13.11 API 文档](#1311-api-文档)
    - [13.12 全局审计日志规范](#1312-全局审计日志规范)
    - [13.13 媒体存储策略](#1313-媒体存储策略)
    - [13.14 数据库访问层](#1314-数据库访问层)
    - [13.15 Redis Key 命名规范](#1315-redis-key-命名规范)
    - [13.16 CORS 配置](#1316-cors-配置)
  - [十四、附录：架构审查决议记录](#十四附录架构审查决议记录)

---

## 一、项目概述

### 1.1 项目背景

本项目是一个面向陶瓷餐具外贸企业的综合业务管理系统。企业采用内部驱动的产品设计模式，设计团队根据市场分析和各地区饮食文化审美定期提交设计稿，经内部评审后打样入库。所有产品由外部供应商生产——不同于指定供应商，每个订单需向多家供应商询价竞价，择优选定。公司派驻场监造人员负责进度跟踪和质量检查。

### 1.2 项目目标

核心目标：完整练习 §1.3 所列技术栈的微服务全栈开发能力。

### 1.3 主要技术栈

| 层级 | 技术选型 |
|------|----------|
| 后端语言 | Go |
| Web 框架 | Gin |
| 服务间通信 | gRPC + Protobuf |
| 消息队列 | Kafka |
| 主数据库 | MySQL（每服务独立 Database） |
| 缓存 | Redis |
| 日志存储 | Elasticsearch |
| 消息存储 | MongoDB（notify-svc 专用） |
| 对象存储 | MinIO（MVP，S3 兼容）→ 阿里云 OSS / AWS S3（二期） |
| 日志框架 | zap |
| 配置管理 | viper |
| DB 迁移 | golang-migrate |
| DB 访问 | database/sql（Go 标准库，手写 SQL + 手动 Scan） |
| 监控 | Prometheus + Grafana |
| 链路追踪 | OpenTelemetry + Jaeger |
| 容器化 | Docker + Docker Compose（本地） |
| 编排 | k3s + Helm Charts（云部署） |
| CI/CD | GitHub Actions |
| GitOps | ArgoCD |
| API 网关 | Gin 自建 Gateway（JWT 鉴权 + 路由转发 + 限流 + Dashboard 聚合 + 审计日志查询代理 + SSR 模板渲染） |
| 前端 MVP — 客户 Web | Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS（完整产品形态，功能 + 视觉 + 美观） |
| 前端 MVP — 管理后台 | Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS（功能优先，简洁清晰） |
| 前端 MVP — 供应商 Web | Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS（功能优先） |
| 前端后期 | Flutter（管理后台 + 供应商端：移动端 iOS/Android + Windows 桌面端，未来可扩展鸿蒙。Web 版保留作为备用） |

> **前端策略（§8.1 前言）：** 三个 Web 端均采用 **Go 模板服务端渲染（SSR）**，HTMX 处理局部刷新替代全页跳转，Alpine.js 处理纯客户端 UI 状态（弹窗、下拉、Tab），Tailwind CSS 统一样式。**CDN 引入，零构建步骤，无 npm/webpack。** 后期 Flutter 客户端对接同一套后端 gRPC/REST API，Gateway 对 Web 返回 HTML、对 Flutter 返回 JSON，服务层无需改动。**WebSocket 客户端和 Web Crypto API 签章需要手写原生 JS，不属于 HTMX/Alpine.js 覆盖范围。**

### 1.4 开发 & 部署流程

以下为 CeramicTrade 完整的端到端开发与部署流程概览，端口分配见 §2.2，详细技术规范见 §十三。

**1. 本地开发**

Windows 物理机 → WSL2 (Ubuntu) + VS Code Remote-WSL。`docker compose up` 启动全部依赖（MySQL/Redis/Kafka/MongoDB/MinIO/Filebeat/Elasticsearch/Jaeger/Prometheus/Grafana），服务以 Docker Compose 联调。各服务通过 viper 读取仓库根目录 `.env` 共享环境变量。

**2. CI 流水线（GitHub Actions）**

代码 push → GitHub 私有仓库（Monorepo）→ CI 触发流水线：`golangci-lint` + proto lint → 单元测试（`go test`）→ 集成测试（`testcontainers-go`，真实 DB/Kafka/Redis）→ 多阶段构建 Docker 镜像 → 推送 GitHub Container Registry（`ghcr.io/ceramic-trade/<service>`）。

**3. CD 流水线（ArgoCD GitOps）**

ArgoCD 监控 Helm Chart 目录变更，自动同步到 k3s 集群。目标状态声明在 Git 仓库 `helm/` 目录，集群实际状态持续向 Git 收敛，手动 `kubectl` 操作会被 ArgoCD 回退。

**4. K8s 基础设施**

MySQL / Redis / Kafka / MongoDB / MinIO / Elasticsearch 以 **StatefulSet** 部署在 k3s 内，Jaeger / Prometheus / Grafana 以 **Deployment** 部署，Filebeat 以 **DaemonSet** 部署。微服务以 **Deployment** 部署。Gateway 以 NodePort/LoadBalancer 暴露 HTTP 入口。详见 §13.8。

**5. Helm Chart 部署结构**

单 Helm Chart（`helm/ceramic-trade/`），`values.yaml` 按环境拆分（dev / staging / prod）。K8s 命名空间按环境划分（`dev` / `staging` / `prod`），每个环境内所有服务部署在同一命名空间，通过 Service name + port 互相发现。Secret / ConfigMap 按环境各维护一份。每个微服务对应一个子模板（Deployment + Service + ConfigMap），共享基础设施模板（MySQL / Redis / Kafka / MongoDB / MinIO / Elasticsearch StatefulSet + Jaeger / Prometheus / Grafana Deployment + Filebeat DaemonSet）。

**6. 迁移编排**

Helm hook（post-install / pre-upgrade Job）+ init container 按依赖顺序执行 `golang-migrate up`。采用 post-install 是因为 pre-install 阶段基础设施（MySQL）尚未创建、无库可连；init container 轮询 MySQL 端口就绪后执行，批间按 hook-weight 串行。完整顺序见 §13.10。

**7. 配置管理**

本地开发：仓库根目录 `.env` → `docker-compose env_file` → `viper.AutomaticEnv()`。K8s：Secret / ConfigMap 每命名空间复制，`envFrom` 注入 Pod。详见 §13.9。

**8. 可观测性栈**

- **日志**：zap 结构化日志 → Filebeat → Elasticsearch。
- **指标**：Prometheus 抓取各服务 `/metrics` 端点 → Grafana 可视化面板。
- **链路追踪**：OpenTelemetry SDK 内嵌（gRPC + HTTP + Kafka 传播）→ Jaeger Collector。

完整流程总览：

```
Windows(WSL2+VS Code) → docker compose up( infra+服务, .env注入, migrate up；详见 §13.10 )
    │
    ▼ git push
GitHub Actions: lint → test(unit+integration) → docker build → push GHCR
    │
    ▼
ArgoCD: 监控 helm/ → 自动同步 k3s → Helm hooks(Job→migrate up, init container按序+探活)
    │
    ▼
k3s 集群: StatefulSet(MySQL/Redis/Kafka/MongoDB/MinIO/ES) + Deployment(11 微服务 + Jaeger/Prometheus/Grafana) + DaemonSet(Filebeat)
          + Secret/ConfigMap(每 ns) + Velero 备份
    │
    ▼
可观测性: Prometheus → Grafana | OpenTelemetry → Jaeger | Filebeat → ES
```

---

## 二、业务架构

### 2.1 核心业务角色

| 角色 | 说明 | 系统权限 |
|------|------|----------|
| 客户 | 海外买家，注册时绑定销售，浏览产品、下单、支付、签章、评价 | 查看产品、管理自己订单、在线客服、评价 |
| 销售 | 对接客户，处理询盘、在线客服、报价、有限调价 | 订单管理、有限调价（≤10%）、与绑定客户在线聊天 |
| 跟单员 | 订单确认后全程协调，采购寻源、选定供应商 | 订单状态推进、采购竞价管理、提单录入 |
| 驻场监造 | 在供应商工厂跟踪进度、质检 | 进度更新、质检报告 |
| 管理 | 运营管理人员 | 产品管理、供应商管理、优惠券管理、评价审核、客户管理 |
| 高级管理 | 公司管理层 | 全部权限、调价审批、竞价审批、Dashboard、用户管理、审计日志 |
| 供应商 | 外部生产工厂，参与竞价抢单 | 接收采购需求、报价、查看通知/记录 |



### 2.2 各服务职责明细

| 服务 | 职责 | 对外 API | 内部通信 |
|------|------|----------|----------|
| **gateway** | JWT 鉴权、路由转发、限流、**Dashboard 聚合**（errgroup 并行 gRPC 调用）、审计日志查询（代理 Elasticsearch）、**Web SSR 模板渲染**（Go 模板 + HTMX partial 响应） | REST（唯一 HTTP 入口） | gRPC（调 order/user/product/payment/sourcing-svc 聚合 Dashboard 统计） |
| **user-svc** | 用户/员工/供应商 CRUD、登录注册、区域管理、RBAC 角色权限、**销售自动分配引擎**、**供应商能力标签（权威数据源，管理员后台维护）** | REST | gRPC（供其他服务查用户，调 ca-svc 签发/吊销证书）、Kafka（发布用户名称/供应商标签变更事件 → order-svc/sourcing-svc 冗余字段同步） |
| **product-svc** | 产品 CRUD、分类管理、区域定价、图片视频媒体、搜索 | REST | gRPC（供 order-svc 查产品/价格）、Kafka（发布产品变更事件 → order-svc 冗余字段同步） |
| **order-svc** | 询盘/报价（含调价+审批）、下单、12 状态订单状态机、进度追踪、提单录入（内部 package 划分：inquiry/approval/order/fulfillment/event） | REST | gRPC（同步调 payment/contract/coupon 含超时+熔断，调 product-svc 查价格）、Kafka（与 sourcing-svc/coupon-svc 异步通信；发布订单事件 → sourcing-svc/coupon-svc/review-svc/notify-svc） |
| **contract-svc** 🆕 | 合同模板渲染（HTML）、签章协调（调 ca-svc 验签）、签名数据存储、合同状态管理。PDF 渲染与签名可视化由浏览器端完成 | REST | gRPC（供 order-svc 调用，调 ca-svc）、Kafka（发布合同事件 → notify-svc） |
| **sourcing-svc** 🆕 | 采购寻源发布、供应商匹配（基于本地冗余的供应商能力标签副本，user-svc 为权威数据源；L1 材质 code 精确匹配 + 质量等级 ≥ 订单要求）、报价收集与排序、竞价审批、供应商选定。拥有独立的竞价生命周期状态机。消费 user-svc 事件同步供应商标签副本 | REST | Kafka（与 order-svc 异步通信：消费 order.confirmed 启动寻源、order.cancelled 中止竞价，发布 sourcing.review.started / sourcing.supplier.selected 驱动订单状态推进；发布采购需求推送、报价截止提醒等通知事件 → notify-svc；消费 user-svc 供应商标签变更事件同步本地副本） |
| **payment-svc** | 模拟支付（定金 + 尾款）、交易记录、退款。不直接面对客户端，所有支付操作由 order-svc 编排后通过 gRPC 调用 | — | gRPC（供 order-svc 调用）、Kafka（发布支付事件） |
| **ca-svc** | 模拟 CA 证书签发、签名验证、证书吊销。不直接面对客户端，所有证书操作由上游服务通过 gRPC 编排。证书数据（cert_id + public_key + CRL）持久化在 ca-svc MySQL，Redis 为热缓存 | — | gRPC（供 user-svc 签发/吊销证书、contract-svc 签章验证）。吊销状态在 MySQL + Redis CRL 中维护，每次 VerifySignature 调用时实时检查，不通过 Kafka 发布 |
| **coupon-svc** | 优惠券 CRUD、定时发放（节日/黑五）、行为触发发放、下单核销验证 | REST | gRPC（供 order-svc 同步核验/核销）、Kafka（消费订单事件 + 发布到期提醒/新券发放/核销事件） |
| **review-svc** | 评价 CRUD（图文+评分）、后台审核、问答。消费 order.completed 事件记录"已购"资格，客户提交评价时本地查表验证 | REST | Kafka（消费 order.completed；发布评价创建/审核结果事件 → notify-svc） |
| **notify-svc** | WebSocket 双向实时推送（独立管理连接）、邮件发送（含提单附件）、站内消息 | REST + WebSocket | Kafka（消费所有事件） |

> **Gateway 路由转发机制：** gateway 使用 `httputil.ReverseProxy` 将 HTTP 请求反向代理到后端服务。服务地址通过环境变量注入（如 `USER_SVC_ADDR=user-svc:8081`），路由表在代码中集中定义（URL 前缀 → 后端服务映射）。gateway 不处理服务发现——Docker Compose 环境下依赖 DNS 解析，K8s 环境下依赖 Service name。

> notify-svc 使用 **MongoDB** 存储聊天记录、消息历史和站内消息（文档模型，灵活 schema）。migrations/ 目录保留用于 MongoDB 索引初始化脚本。

#### 端口分配

Docker Compose 本地联调环境下，各服务统一使用 `0.0.0.0:{port}` 监听，端口分配如下：

| 端口 | 服务 | 说明 |
|------|------|------|
| 8080 | gateway | HTTP 入口（鉴权 + 路由 + 限流 + Dashboard 聚合 + 审计日志代理 + SSR 渲染） |
| 8081 | user-svc | 用户/认证/RBAC |
| 8082 | product-svc | 产品/分类/定价 |
| 8083 | order-svc | 订单/状态机/编排 |
| 8084 | sourcing-svc | 采购寻源/竞价 |
| 8085 | payment-svc | 支付/退款（仅 gRPC） |
| 8086 | ca-svc | CA 证书/签名验证（仅 gRPC） |
| 8087 | coupon-svc | 优惠券/核销 |
| 8088 | review-svc | 评价/问答 |
| 8089 | notify-svc | 通知/WebSocket |
| 8090 | contract-svc | 合同/签章协调 |

> 端口 8080-8090 按服务在 Prometheus `ceramic-services` job 中出现的顺序排列，容器内服务名即 DNS 可解析名称（Docker Compose 网络）。

### 2.3 服务间通信关系图

> **TLS 终止：** 所有外部请求的 TLS 终止在 K8s Ingress 层完成，Gateway 仅处理 HTTP 明文流量。Gateway 不配置 TLS 证书，不监听 443 端口。本地开发无 Ingress，浏览器直连 `http://localhost:8080`。

```
外部请求（客户 Web / 管理后台 Web / 供应商 Web）
        │
        ▼
┌─────────────────────┐
│       gateway       │  HTTP（唯一入口，JWT 鉴权 + 路由转发 + 限流 + Dashboard 聚合 + 审计日志代理 + SSR 渲染(通过REST单调各service)）
└──┬──┬──┬──┬──┬──┬──┬──┘
   │  │  │  │  │  │  │  │  REST 透传
   ▼  ▼  ▼  ▼  ▼  ▼  ▼  ▼
┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐
│user││prod││ordr││cont││src ││cpn ││rev ││notif│
│svc ││svc ││svc ││svc ││svc ││svc ││svc ││svc  │
└──┬─┘└──┬─┘└─┬──┘└─┬───┘└─┬──┘└──┬─┘└──┬─┘└──┬──┘
   │     │     │      │       │      │      │      │

纯 gRPC 服务（不直接面对客户端，无 REST 端点）：
              ┌────┐  ┌────┐
              │pay │  │ca  │
              │svc │  │svc │
              └──┬─┘  └──┬─┘
                 │       │

同步 gRPC 调用（阻塞，实时返回，用于必须立即确认的操作）：

  order-svc    ────►  payment-svc     支付定金/尾款
  order-svc    ────►  contract-svc    合同生成与签章协调
  order-svc    ────►  coupon-svc      优惠券核验与核销
  order-svc    ────►  product-svc     查询产品信息与实时价格
  contract-svc ────►  ca-svc          签名验证
  user-svc     ────►  ca-svc          证书签发/吊销
  notify-svc   ────►  user-svc        查询客户绑定的 sales_id（WebSocket 连接建立时）

Gateway 聚合 gRPC（管理后台 Dashboard 跨服务数据，errgroup 并行调用，部分降级）。供应商 Portal Dashboard 不经过管理后台的 gRPC 聚合路径——供应商端由 Gateway SSR 渲染时 errgroup 并行调 sourcing-svc / order-svc REST 查询自身数据，单服务失败显示"—"不阻塞页面。SSR 模板渲染亦在 Gateway 内完成（web/ 模板目录编译嵌入二进制，Go 模板渲染 HTML 页面及 HTMX partial 片段）：

  gateway      ────►  order-svc       订单/销售额统计
  gateway      ────►  user-svc        用户统计
  gateway      ────►  product-svc     产品统计
  gateway      ────►  payment-svc     支付统计
  gateway      ────►  sourcing-svc    竞价统计

异步 Kafka — 服务间事件流（服务各自消费 Kafka，不经过 notify-svc）：

  order-svc    ════►  sourcing-svc    order.confirmed → 启动寻源
  sourcing-svc ════►  order-svc       sourcing.* → 推进订单状态
  product-svc  ════►  order-svc       产品名变更 → 冗余字段同步
  user-svc     ════►  order-svc       客户名/销售名变更 → 冗余字段同步
  user-svc     ════►  sourcing-svc    供应商标签变更 → 冗余字段同步
  order-svc    ════►  coupon-svc      order.completed → 触发优惠券行为发放
  order-svc    ════►  sourcing-svc    order.cancelled → 中止竞价
  order-svc    ════►  review-svc      order.completed → 记录已购资格

异步 Kafka — 通知事件流（notify-svc 消费后通过 WebSocket 推送给用户）：

  order-svc    ════►  notify-svc      订单事件 → WebSocket/邮件/站内消息
  payment-svc  ════►  notify-svc      支付事件 → WebSocket/站内消息
  contract-svc ════►  notify-svc      合同事件 → WebSocket/邮件
  sourcing-svc ════►  notify-svc      寻源事件 → WebSocket/站内消息
  review-svc   ════►  notify-svc      评价事件 → WebSocket/站内消息
  coupon-svc   ════►  notify-svc      优惠券事件 → WebSocket/邮件/站内消息
  user-svc     ════►  notify-svc      用户事件 → WebSocket/邮件/站内消息


WebSocket 连接由 notify-svc 独立管理，不经过 gateway。notify-svc 是 Kafka consumer，
消费各服务发布的事件后转换为面向用户的通知，而非服务间通信的中转站。

**sourcing-svc 事件消费模式：** sourcing-svc 每个里程碑事件（报价截止、供应商选定）发布一条 Kafka 消息，order-svc 和 notify-svc 以不同 consumer group 各自消费——order-svc 用于推进状态机，notify-svc 用于推送用户通知。不是两次 publish，而是一次 publish + 两个 consumer group。

**Kafka Topic 规划：** 采用按服务聚合策略，每个服务一个 topic，通过 `event_type` 字段区分事件类型：

| Topic | 所属服务 | 分区策略 | 保留时间 |
|-------|----------|----------|----------|
| `order-events` | order-svc | 按 `order_id` hash | 7 天 |
| `sourcing-events` | sourcing-svc | 按 `sourcing_id` hash | 7 天 |
| `product-events` | product-svc | 按 `product_id` hash | 7 天 |
| `user-events` | user-svc | 按 `user_id` hash | 7 天 |
| `payment-events` | payment-svc | 按 `order_id` hash | 7 天 |
| `contract-events` | contract-svc | 按 `order_id` hash | 7 天 |
| `coupon-events` | coupon-svc | 按 `coupon_id` hash | 7 天 |
| `review-events` | review-svc | 按 `review_id` hash | 7 天 |

> Consumer Group 命名规范：`{service}-{purpose}`，如 `order-svc-sourcing`（order-svc 消费 sourcing-events）、`notify-svc-order`（notify-svc 消费 order-events）。按业务实体 ID 分区保证同一订单/产品的事件有序。

图例：
  ────  同步 gRPC（阻塞，实时返回，用于必须立即确认的操作）
  ════  异步 Kafka（发布-订阅，不阻塞，服务各自直连 Kafka 消费。ca-svc 为纯 gRPC 服务，不参与 Kafka）

可观测性（所有服务）：
  zap ──► Filebeat ──► Elasticsearch
  OpenTelemetry ──► Jaeger（链路追踪）
  Prometheus ──► Grafana（监控面板）
```

---

## 三、业务流程（按角色视角）

### 3.1 客户注册 & 销售绑定

```
客户访问客户端 Web
    │
    ├── 注册（邮箱 OTP 验证码）
    │   ├── 选择国家/地区
    │   ├── 填销售工号（可选）
    │   │   ├── 填了 → 直接绑定该销售
    │   │   └── 没填 → 自动分配引擎（user-svc）：
    │   │       ├── 语言匹配（必要条件）：销售语言与客户一致；无匹配回退英语销售（国际通用语言）；再无 → 不分配人工后补
    │   │       └── 综合打分：负载因子（当前绑定客户数，权重最高）+ 业绩因子（近 90 天新绑定客户数，微调权重；真实成交业绩二期经 Kafka 冗余字段引入，见 requirements.md U8）
    │   └── 调用 ca-svc 签发数字证书（公钥上传，私钥不出浏览器）
    │
    └── 登录 → 进入产品浏览
```

### 3.2 客户下单流程（含在线询盘 + 合同签章）

所有订单 100% 线上发起（含展会现场销售代客下单）。两路径均从 DRAFT 出发：客户提交选品列表后 order-svc 创建 DRAFT（orders + order_items，含快照价格，关联绑定销售），再根据是否已与销售确认价格选择路径。

```
客户登录
    │
    ▼
浏览产品（自动显示区域价格）
├── 查看产品详情（图文 + 视频 + 评价 + 问答）
├── 可用优惠券提示
├── 在线客服按钮 → WebSocket 连接绑定销售（实时聊天）
└── 选品加入询价车（Alpine.js 客户端存储，MVP 不持久化）
        │
        ▼
   客户点击"生成询盘单" → 提交选品列表 → order-svc 创建 DRAFT
   （orders + order_items，含 snapshot 价格和数量，关联 sales_id）
        │
   ┌────┴────┐
   ▼         ▼
路径A：      路径B：
直接确认     销售改价
（已通过在线    │
 客服和销售    销售在 DRAFT 上修改价格/条款
 确认最终价格）  ├── 修改记录写入 price_adjustments 表
   │           │   （original_price 永不变）
   │           ├── 累计调价 ≤10%：直接生效，通知客户
   │           └── 累计调价 >10%：提交主管审批
   │                │
   │           审批通过 → 通知客户
   │                │
   │           客户确认改价后的 DRAFT
   │                │
   └─────┬─────┘
         │
    DRAFT → PENDING（客户确认）
         │
         ▼
   PENDING 状态：AND 门编排（同步 gRPC，三者均成功才推进）
   ├── 选优惠券 → coupon-svc 核验/核销
   ├── contract-svc 生成合同 HTML → 客户在线签章
   │   （Web Crypto API 本地签名 → contract-svc 调 ca-svc 验签
   │    → 浏览器端 PDF 渲染 + 签名可视化）
   └── payment-svc 支付定金（含幂等键）
         │
    三者均成功 ▼
   订单状态：CONFIRMED（合同已签 + 定金已付 + 优惠券已核销）
```

> **AND 门编排：** PENDING 状态下，order-svc 通过同步 gRPC 依次调用 coupon-svc（核验/核销）、contract-svc（签章）、payment-svc（定金）。三者全部成功才推进至 CONFIRMED，任一步失败则状态保持 PENDING，客户可重试。签章以 `order_id` 幂等（contract-svc 返回已有签名数据不重复写入），支付以 `{order_id}-DEPOSIT` 幂等（payment-svc Redis 去重），核销以 `{order_id}` 幂等。

**调价累计控制：** 销售调价基于订单原始报价累计计算，防止分次调价绕过 10% 限制。`累计调价幅度 = (current_price - original_price) / original_price × 100%`。累计 ≤10% 销售直接生效，>10% 提交主管审批。每次报价变更记录 `original_price`（首次报价，永不变更）和 `current_price`，计算基于 `original_price`。调价仅对 DRAFT 状态有效。

### 3.3 采购寻源竞价流程（核心新增）

order-svc 与 sourcing-svc 之间通过 Kafka 异步通信，不阻塞订单主流程。客户只需知道订单已进入"寻源排产中"即可。

```
order-svc: CONFIRMED
    │
    ├── 发布 Kafka 事件 order.confirmed
    └── 自身状态推进至 SOURCING（不等 sourcing-svc 返回）

sourcing-svc:
    ├── 消费 order.confirmed → 生成采购需求单
    ├── 匹配供应商 → 推送采购需求（Kafka → notify-svc → WebSocket）
    ├── 供应商报价（价格+交货期）→ 报价截止 → 自动排序
    │   └── 发布 sourcing.review.started → order-svc 消费 → 推进至 SOURCING_REVIEW
    ├── 跟单员审阅 Top 3 → 管理层审批 → 选定供应商
    │   └── 发布 sourcing.supplier.selected → order-svc 消费 → 推进至 SUPPLIER_SELECTED
    │   └── 管理层亦可不从 Top 3 中选定，直接从供应商名录指定（selection_source=management_directed）
    ├── 异常路径：报价截止后无有效报价 → 跟单员手动选取供应商（标注 selection_source=manual）→ 管理层审批
    ├── 通知中标/未中标方
    └── 下发正式生产单（sourcing-svc 生命周期结束，后续 IN_PRODUCTION 由 order-svc 管理）

sourcing-svc 管理竞价完整生命周期（从发布到选定），order-svc 只消费关键里程碑事件推进状态。
寻源流程可能持续数小时到数天，全程通过 sourcing-svc 的 REST API + 管理后台操作。
```

**供应商匹配口径：** 基于 sourcing-svc 本地供应商能力标签副本（消费 `user.supplier_tag.changed` 全量覆盖同步，user-svc 为权威数据源，变更仅对新寻源生效）：**L1 材质 code 精确匹配（打标与寻源单均为品类树 L1 材质——业务口径：供应商能做某材质即视为能做该材质下所有器型；材质固定 5 值：bone-china/porcelain/stoneware/earthenware/glass，寻源单 category 取订单明细下单时快照的 L1 code，见 requirements.md U9/S1/S4/O1）+ quality_standard ≥ 需求要求**（质量等级覆盖——供应商等级高于等于订单要求即匹配，非精确匹配）。quality_standard 为可比较大小的固定 6 值枚举（0 NONE 常规品质 < 1 SGS 第三方检验 < 2 ISO9001 < 3 CE 欧盟合规 < 4 FDA 美国食品接触 < 5 LFGB 德国食品接触，user-svc U9 常量权威，两服务枚举变更须同步）。**标签仅由管理员在管理后台维护**（供应商注册不采集，8.3 Portal 无标签维护页面），副本中仅已打标签供应商——无标签供应商不被匹配，副本无需 status 字段。采购需求单自动生成（消费 `order.confirmed`）时质量要求默认 0（无特定要求），跟单员手动发布寻源时可指定更高要求。

**竞价评分公式：** 供应商报价排序采用加权评分：报价价格 60% + 交货期 30% + 历史质量 10%。MVP schema 预置 `on_time_rate`（`DECIMAL(3,2) DEFAULT NULL`）和 `quality_pass_rate`（`DECIMAL(3,2) DEFAULT NULL`）列，`NULL` 表示"无历史数据"。sourcing-svc 评分逻辑检查 `NULL` → 回退为仅价格+交期评分。二期填充真实数据时无需 schema 迁移。

### 3.4 生产 & 质检流程

```
IN_PRODUCTION（驻场监造追踪进度）
    │
驻场监造定期更新系统进度
    │
    ▼
生产完成 → 驻场质检
    │
    ├── 通过 → QC_PASSED + 质检报告（即意味着货物备齐可出运，不再另设发货申请步骤）
    └── 不通过 → 返工（回到 IN_PRODUCTION）
```

### 3.5 出货流程（产地装箱，工厂直发）

```
QC_PASSED（货物备齐可出运）
    │
跟单/物流联系货代订舱
    │
订舱确认 → 跟单员录入订舱信息（船名/航次/柜号/ETD，写入 shipping 表）→ 通知驻场监造 + 供应商（拖车时间/柜号）
    │
工厂装柜（驻场监造监装）→ 报关 → 送港 → 装船
    │
跟单员点击"生成提单" → order-svc 根据 shipping 表数据 + 订单产品明细组装提单信息 → 浏览器端渲染 PDF（jsPDF / window.print()，复用合同 PDF 模式） → 跟单员确认 → 触发 QC_PASSED → SHIPPED
    │
    ▼
状态 → SHIPPED
    │
【系统自动】发送邮件给客户，附带电子提单
```

### 3.6 收货 & 完结

```
SHIPPED
    │
货物到港 → 客户清关提货 → 验收
    │
    ▼
验收通过 → 模拟支付尾款（payment-svc，同步 gRPC）
    │
    ▼
COMPLETED ✅
    │
    ├── 发布 order.completed 事件
    │
    ▼
review-svc 消费 order.completed → 记录用户"已购"资格
    │
    ▼
客户可对已购产品图文评价（review-svc 本地查表验证购买资格）
```

> 评价不影响订单完结。订单尾款支付后即 COMPLETED，客户评价可在订单完成后任意时间进行。

### 3.7 优惠券流程

```
后台配置优惠券规则
    │
    ├── 定时发放（节日/黑五 → coupon-svc 内 goroutine cron scheduler，不依赖外部调度器。多副本部署时通过 Redis `SETNX` 分布式锁选举 leader（`SETNX lock:cron-leader {instance_id} EX 30`，30s TTL + leader 每 10s 续约；leader 崩溃后锁自动过期，其他实例重新选举），仅 leader 执行定时任务，避免重复发放）
    ├── 行为触发（order-svc 发布 `order.placed` 事件，coupon-svc 消费后按规则匹配发放）
    └── 手动发放（后台操作）
    │
    ▼
用户端可见可用优惠券
    │
下单时选择 → coupon-svc 验证（有效期/最低消费/区域）
    │
核销 → 订单金额扣减
```

---

## 四、订单状态机（按系统视角）

> 每条转换标注条件与通信类型。`[同步]` = order-svc 通过 gRPC 等待下游返回后推进。`[异步]` = 外部服务通过 Kafka 事件驱动 order-svc 推进。`[内部]` = order-svc 内操作，不依赖外部服务。

```
                    ┌──────────┐
                    │  DRAFT   │  询盘草稿（客户已提交选品列表生成询盘单，含快照价格和关联销售）
                    └────┬─────┘
                         │ 条件：客户确认（路径 A 直接确认；路径 B 销售改价后客户确认）
                         │ [内部]
                         ▼
                    ┌──────────┐
                    │ PENDING  │  待确认（客户已确认价格，等待签章 + 定金 + 核销优惠券）
                    └────┬─────┘
                         │ 条件(AND)：客户签章成功 + 定金支付成功 + 优惠券核验/核销成功
                         │ [同步] gRPC → contract-svc(签章) + payment-svc(定金) + coupon-svc(核验/核销)
                         ▼
                    ┌──────────┐
                    │CONFIRMED │  已确认（合同已签 + 定金已付 + 优惠券已核销）
                    └────┬─────┘
                         │ 条件：系统自动推进（不等寻源完成）
                         │ [异步] 发布 order.confirmed → sourcing-svc 启动寻源
                         ▼
                    ┌──────────┐        sourcing-svc 内部生命周期
                    │SOURCING  │  寻源中  ├── 生成采购需求 → 匹配供应商
                    └────┬─────┘         ├── 供应商报价（数小时~数天）
                         │               └── 报价截止 → 自动排序
                         │ 条件：报价截止 + 排序完成
                         │ [异步] 消费 sourcing.review.started
                         ▼
                    ┌──────────┐        sourcing-svc 内部生命周期
                    │SOURCING  │  审批中  ├── 跟单审阅 Top 3
                    │_REVIEW   │         ├── 管理层审批 → 选定供应商
                    │          │         └── 或管理层直接指定供应商
                    └────┬─────┘
                         │ 条件：管理层选定供应商（Top 3 选定 / 直接指定 / 手动选取后审批）
                         │ [异步] 消费 sourcing.supplier.selected
                         ▼
                    ┌──────────┐
                    │SUPPLIER  │  已选定供应商 → 下发生产单（sourcing-svc 生命周期结束）
                    │_SELECTED │
                    └────┬─────┘
                         │ 条件：生产开始（驻场监造确认）
                         │ [内部]
                         ▼
                    ┌──────────┐
                    │IN_PRODUCTION│ 生产中（驻场监造追踪进度）
                    └────┬─────┘
                         │ 条件：生产完成 → 驻场质检
                         │ [内部]
                         ▼
                    ┌──────────┐
                    │QC_CHECK  │  质检中
                    └───┬──┬──┘
                 通过   │  │  不通过
                        │  │  条件：质检不通过 → 返工 [内部]
                        │  └──→ 回到 IN_PRODUCTION
                        ▼
                    ┌──────────┐
                    │QC_PASSED │  质检通过（即货物备齐可出运）
                    └────┬─────┘
                         │ 条件：订舱 → 装柜 → 装船 → 提单生成 + 跟单员确认
                         │ [内部]
                         ▼
                    ┌──────────┐
                    │ SHIPPED  │  已出运（自动发邮件+提单）
                    └────┬─────┘
                         │ 条件：尾款支付成功（客户点击验收通过即同步支付尾款）
                         │ [同步] gRPC → payment-svc(尾款)
                         ▼
                    ┌──────────┐
                    │COMPLETED │  已完成（发布 order.completed 事件）
                    └──────────┘
                         │
                         ▼
              review-svc 消费 order.completed
              → 记录"已购"资格 → 客户可评价

SHIPPED 之前的任一环节可进入 ──►  CANCELLED（已取消）

取消规则：
├── DRAFT ~ PENDING：无条件取消，全额退款（如有已付款项），优惠券自动回滚
├── CONFIRMED ~ SUPPLIER_SELECTED（排产前）：取消退定金 + 优惠券回滚 + 合同作废，发布 order.cancelled → sourcing-svc 中止竞价（见 §11.2 补偿表）
├── IN_PRODUCTION ~ QC_PASSED（已排产中）：取消不退定金、不退回优惠券，合同作废（sourcing-svc 已结束，供应商已投产，不发 order.cancelled）
└── SHIPPED 及之后：不可取消
```

### 转换类型汇总

| 转换 | 类型 | 外部依赖 |
|------|------|----------|
| DRAFT → PENDING | 内部 | — |
| PENDING → CONFIRMED | **同步 gRPC** | contract-svc + payment-svc + coupon-svc |
| CONFIRMED → SOURCING | **异步 Kafka** | 发布 order.confirmed |
| SOURCING → SOURCING_REVIEW | **异步 Kafka** | 消费 sourcing.review.started |
| SOURCING_REVIEW → SUPPLIER_SELECTED | **异步 Kafka** | 消费 sourcing.supplier.selected |
| SUPPLIER_SELECTED → IN_PRODUCTION | 内部 | — |
| IN_PRODUCTION → QC_CHECK | 内部 | — |
| QC_CHECK → QC_PASSED | 内部 | — |
| QC_CHECK → IN_PRODUCTION（返工） | 内部 | — |
| QC_PASSED → SHIPPED | 内部 | 提单生成 + 跟单员确认 |
| SHIPPED → COMPLETED | **同步 gRPC** | payment-svc（尾款） |
| DRAFT ~ PENDING → CANCELLED | 内部 | 全额退款 |
| CONFIRMED ~ SUPPLIER_SELECTED → CANCELLED | **异步 Kafka** + 内部 | 退定金，发布 order.cancelled |
| IN_PRODUCTION ~ QC_PASSED → CANCELLED | 内部 | 不退定金 |

### 支付状态叠加

| 订单状态 | 支付状态 |
|----------|----------|
| DRAFT | 未支付 |
| PENDING | 等待定金 |
| CONFIRMED ~ SHIPPED | 定金已付 |
| COMPLETED | 全款已付（定金 + 尾款） |
| CANCELLED | 按取消规则退款（见上） |

> 注：订单状态和支付状态为两个独立维度。订单追踪业务流程，支付追踪资金流。仅 PENDING → CONFIRMED（定金）和 SHIPPED → COMPLETED（尾款）两处需要同步等待支付结果。

**状态机实现**：代码内 `map[Status][]Status` 表达转换规则（非数据库驱动）。`[同步]` 转换先调外部成功再推进状态（失败则状态不变）。`[异步]` 转换由 Kafka consumer 在 order-svc 内消费外部事件后调用状态推进。详见 `docs/adr/002-technical-decisions.md`。

---

## 五、在线签章 & 模拟 CA 流程 & 模拟支付流程

### 5.1 密钥生成与证书签发（客户注册时）

采用 **Web Crypto API** 在浏览器端生成密钥对，私钥永不出浏览器：

```
客户注册
    │
    ▼
浏览器端：Web Crypto API 生成 RSA 密钥对
    │
    ├── 私钥存储在 IndexedDB（可加密存储）
    └── 公钥随注册请求发送给 user-svc
            │
            ▼
       user-svc 接收注册请求：
       ├── gRPC 调 ca-svc 签发证书（传入 user_id / email / public_key）
       │       │
       │       ▼
       │   ca-svc 用模拟 CA 根证书签发用户证书，写入 MySQL（cert_id/user_id/public_key/status）+ Redis 缓存
       │       │
       │       ▼
       │   Response: gRPC 返回 { cert_id, certificate }
       │
       ├── 创建用户记录，存入 cert_id（MySQL）
       │   └── 失败 → Saga 补偿：调 ca-svc RevokeCertificate 吊销已签发证书
       │
       └── 返回 cert_id 给浏览器（浏览器存 localStorage，无需下载 .crt 文件，CL3）
```

> ca-svc 依赖 MySQL 做持久化存储 + Redis 做热缓存（Cache-Aside 模式）。验签时先从 Redis 查公钥和 CRL；若 Redis 未命中，降级到本地 MySQL 查询。cert_id + public_key + CRL 权威数据均在 ca-svc MySQL。浏览器端将 cert_id 存入 localStorage，签章时随签名一同提交；客户无需下载 .crt 证书文件。
>
> **注册与证书签发原子性：** 先调 ca-svc 签发证书（成功后 cert_id + public_key + status 写入 ca-svc MySQL + Redis 缓存），再写 user 记录（仅 cert_id 引用）；若 user 记录写入失败，通过 Saga 补偿吊销已签发的证书（user-svc 调 ca-svc RevokeCertificate，见 §11.2 补偿表）。
>
> **进程崩溃边界：** 若 user-svc 在 ca-svc 签发成功后、写 user 记录前崩溃，Saga 补偿代码无法执行，ca-svc MySQL 中留下孤儿证书。可通过定时扫描 ca-svc MySQL 中无对应 user 记录的 cert_id 清理（二期考虑）。

### 5.2 签章流程

订单进入 PENDING 后，order-svc 通过同步 gRPC 依次执行优惠券核验/核销、合同签章、支付定金（AND 门，三者均成功才推进至 CONFIRMED）。以下为签章环节的详细流程：

```
DRAFT → PENDING（客户确认价格后）
    │
    ▼
order-svc AND 门编排（同步 gRPC，依次调用）：
    ├── (1) coupon-svc：核验优惠券有效性 → 核销
    ├── (2) contract-svc：渲染合同 HTML → 客户签章
    └── (3) payment-svc：支付定金
         │
    三者均成功 ▼
CONFIRMED
```

**签章环节内部流程：**

```
order-svc → gRPC → contract-svc 生成合同 HTML（Go 模板渲染）
    │
    ▼
客户查看合同 HTML → 点击"签章"
    ├── 浏览器端：Web Crypto API 用本地私钥对合同哈希签名（私钥不出浏览器）
    ├── 发送 {cert_id, document_hash, signature} 给 contract-svc
    ├── contract-svc → gRPC → ca-svc 验证签名
    ├── contract-svc 存储签名数据（含时间戳 + IP）
    ├── 浏览器端：jsPDF / window.print() 渲染合同 PDF + 签名可视化叠加
    └── 合同状态 → 已签章 ✅
```

> **AND 门编排顺序：** order-svc 先调 coupon-svc 核验/核销优惠券（优惠券无效则快速失败，避免后续无效操作），再调 contract-svc 签章，最后调 payment-svc 付定金。任一步失败则状态保持 PENDING，客户可重试。签章以 `order_id` 幂等（contract-svc 返回已有签名数据不重复写入），支付以 `{order_id}-DEPOSIT` 幂等（payment-svc Redis 去重），核销以 `{order_id}` 幂等。
>
> **contract-svc 数据来源：** order-svc 作为编排者负责组装合同渲染所需全部数据（客户名/地址来自本地冗余、销售名来自本地冗余、产品名/规格/单价来自 order-svc 本地冗余 + gRPC 调 product-svc 验证实时价格、数量/总金额/支付条款来自订单明细），通过 gRPC `ContractRenderRequest` 传给 contract-svc。contract-svc 收到数据后直接渲染 HTML 模板，不再回查其他服务。数据量约几十字段 + 几行明细（几 KB），不存在请求体臃肿问题。contract-svc 保持无状态渲染器角色，职责单一。
>
> contract-svc 不负责 PDF 生成和签名图片叠加——Go 生态中 HTML→PDF（需 headless Chrome/CGO）和 PDF 签名叠加（需 pdfcpu/unidoc）的实现成本与练习价值不匹配。合同以 HTML 模板渲染，PDF 生成和签名可视化下沉到浏览器端。contract-svc 专注签章流程协调和签名数据存储，替换真实 CA 时无需改动。

### 5.3 证书吊销与历史签名

吊销仅对未来生效（阻止新签名），历史已签章合同保持有效：

- 吊销后，该证书对**新签名请求**返回 `cert_revoked` 错误
- 已签章的历史合同**状态不变**，法律效力不受影响。吊销仅影响未来签章，每次签章时 contract-svc 调 ca-svc `VerifySignature`，ca-svc 实时检查 CRL（MySQL 持久化 + Redis 缓存），已吊销证书直接拒绝
- CRL 不可用时（Redis + MySQL 均不可用）`VerifySignature` 拒绝并返回临时不可用错误（fail-closed），不降级放行
- 审计日志记录 `action=revoke_cert resource=cert:CERT-xxx result=revoked`

**CA 证书操作（纯 gRPC，与 payment-svc 同为纯 gRPC 服务，不暴露 REST 端点）：**

证书签发和吊销由 user-svc 编排，签名验证由 contract-svc 编排，均通过 gRPC 调用。管理后台的手动证书管理操作（补发证书、吊销证书、调试验签）通过 user-svc 的 REST 接口间接完成——user-svc 内部持有 ca-svc 的 gRPC client，在已有调用基础上增加对应的 handler 包装即可。

### 5.4 模拟支付接口定义

**调用路径：** 客户端 REST → gateway → order-svc → payment-svc（gRPC）。payment-svc 不直接面对客户端——所有支付操作由 order-svc 编排后通过 gRPC 调用，确保状态机一致性和 AND 门语义（签章+支付均成功 → CONFIRMED）。

**gRPC 接口 `Pay`：**

| 参数 | 类型 | 说明 |
|------|------|------|
| `idempotency_key` | string | 幂等去重键，order-svc 按 `{order_id}-{payment_type}` 生成 |
| `order_id` | string | 订单 ID |
| `amount` | decimal | 金额 |
| `payment_type` | enum | `DEPOSIT`（定金）/ `BALANCE`（尾款） |
| `payment_method` | enum | `PAYPAL` / `ALIPAY` / `T_T` |

**行为：** payment-svc 以 `idempotency_key` 做 Redis 去重（已存在则返回原结果）。完整幂等策略见 §11.3。

**退款：** 订单取消的 Saga 补偿中，order-svc 通过同一 gRPC 接口调 payment-svc 执行退款（原路返回），见 §11.2。退款幂等键格式为 `{order_id}-REFUND`，与支付幂等键 `{order_id}-{payment_type}` 不冲突。

**gRPC 查询接口 `QueryPayment`：** 超时后 order-svc 通过此接口查询支付结果（区分"超时但成功"与"超时但失败"），见 §11.4。

---

## 六、在线询盘（客户 - 销售 WebSocket 通信）

### 6.1 连接认证

WebSocket 升级请求在 HTTP 握手阶段携带 JWT access token 作为查询参数：

```
GET /ws/chat?token=eyJhbG... HTTP/1.1
Upgrade: websocket
```

notify-svc 在握手阶段验证 JWT（使用与 gateway 相同的 `pkg/jwtx` 对称密钥验签），提取 `user_id` 和 `role`，拒绝无效 token 的连接。客户端 JS 从 `localStorage` 读取 token 拼接 URL。

> **URL scheme：** 生产环境（K8s Ingress 终止 TLS）使用 `wss://<host>/ws/chat?token=...`；本地开发无 Ingress 使用 `ws://localhost:8089/ws/chat?token=...`（notify-svc 直连 8089，不经 gateway）。

### 6.2 消息路由

```
客户点击"联系销售"按钮
    │
    ▼
notify-svc 建立 WebSocket 连接（JWT 已认证）
    │
    ├── 根据客户绑定的 sales_id 路由
    ├── 销售端收到通知（WebSocket push）
    └── 建立一对一聊天通道
    │
▼
双向实时通信
├── 客户发消息 → notify-svc 广播 → 销售端
├── 销售回复 → notify-svc 广播 → 客户端
└── 消息持久化 → MongoDB（聊天记录 + 消息历史）
```

### 6.3 多副本路由

多副本部署时，客户和销售可能连接不同 notify-svc 实例。采用 **Redis Pub/Sub** 作为消息底板：

```
实例 A（客户连接）──→ Redis Pub/Sub ──→ 实例 B（销售连接）
```

每个实例订阅全局频道，收到消息后检查目标用户是否在本实例连接表中，命中则本地推送。用户-销售映射在 WebSocket 连接建立时通过 gRPC 调 user-svc 查询 `sales_id` 并缓存到连接上下文中，不做持续同步（与产品名冗余同步场景不同——订单冗余字段需要高频实时查询，而销售绑定仅在连接建立时查询一次）。

**WebSocket 连接生命周期管理：**

| 机制 | 说明 |
|------|------|
| 心跳 | 服务端每 30s 发送 ping 帧，客户端 pong 响应；60s 无响应断开连接 |
| 断线重连 | 客户端采用指数退避重连（1s/2s/4s/8s…上限 30s） |
| 连接上限 | 单实例最大连接数通过配置限制，超限返回 503 |
| 多设备登录 | 同一用户允许多设备登录，所有活跃连接均收到推送 |

**供应商连接：** 供应商 WebSocket 通知连接使用相同的 JWT 认证机制（`/ws/chat?token=...`），notify-svc 根据 JWT 中的 `role=supplier` 区分路由。供应商收到的事件由 Kafka 消息中的 `target_user_ids` 过滤，notify-svc 不反向查询。

---

## 七、关键事件 & 通知矩阵

> **事件 Payload 设计原则：** 发布到 Kafka 的事件消息须携带 `target_user_ids`（已解析的目标用户 ID 列表），由事件发布方在发布前完成用户解析。notify-svc 仅根据 `target_user_ids` 做路由推送，不反向查询其他服务解析"该订单的跟单员/销售是谁"。其他服务间事件（如字段同步）的消息体由发布方携带最新字段值（如 `{supplier_id, 全量标签列表}`），消费方直接更新本地副本，不做回查（例外：订单冗余名称列为下单时一次性快照，改名事件不回写，见 S4/S5 快照口径）。
>
> 通知事件的 Kafka `event_type` 标识符（dot.case 格式）在需求提取阶段定义，遵循服务间事件已确立的命名惯例（如 `order.inquiry.created`、`contract.generated`）。

| # | 事件 | 业务触发方 | 发布服务 | 通知对象 | 通知方式 |
|---|------|-----------|----------|----------|----------|
| 1 | 新询盘 | 客户 | order-svc | 绑定销售 | WebSocket + 站内消息 |
| 2 | 在线客服消息 | 客户/销售 | notify-svc（WebSocket 直传） | 对方 | WebSocket |
| 3 | 报价单已发送 / 销售改价 | 销售 | order-svc | 客户 | WebSocket + 邮件 |
| 4 | 定金支付成功 | 客户 | payment-svc | 跟单员 + 销售 | WebSocket + 站内消息 |
| 5 | 合同已生成 | 系统 | contract-svc | 客户 | WebSocket + 邮件（含合同链接） |
| 6 | 合同已签章 | 客户 | contract-svc | 跟单员 + 销售 | WebSocket + 站内消息 |
| 7 | **采购需求已发布** | 系统 | sourcing-svc | 匹配供应商 | WebSocket + 站内消息 🆕 |
| 8 | **报价即将截止** | 系统 | sourcing-svc | 未报价供应商 | WebSocket（提醒）🆕 |
| 9 | **报价已截止** | 系统 | sourcing-svc | 跟单员 | WebSocket + 站内消息 🆕 |
| 10 | **供应商已选定** | 管理层 | sourcing-svc | 中标/未中标供应商 + 驻场监造 | WebSocket + 站内消息 🆕 |
| 11 | 生产单已下发 | 跟单员 | order-svc | 供应商 + 驻场监造 | WebSocket + 站内消息 |
| 12 | 生产进度更新 | 驻场监造 | order-svc | 跟单员 + 销售 | WebSocket + 站内消息 |
| 13 | 质检通过 | 驻场监造 | order-svc | 跟单员 | WebSocket + 站内消息 |
| 14 | 质检不通过 | 驻场监造 | order-svc | 跟单员 | WebSocket + 站内消息 |
| 15 | 订舱已确认 | 跟单/物流 | order-svc | 供应商 + 驻场监造 | WebSocket + 站内消息 |
| 16 | 提单已录入 | 跟单员 | order-svc | **客户（自动邮件+电子提单）** | 邮件 |
| 17 | 订单已出运 | 系统 | order-svc | 客户 + 销售 + 跟单 + 供应商 | WebSocket + 站内消息 |
| 18 | 尾款支付成功 | 客户 | payment-svc | 销售 + 跟单 + 管理 | WebSocket + 站内消息 |
| 19 | 订单完成 | 系统 | order-svc | 客户 + 销售 + 跟单员 + 供应商 | WebSocket + 站内消息 |
| 20 | 调价审批请求 | 销售 | order-svc | 高级管理 | WebSocket + 站内消息 |
| 21 | 调价审批结果 | 高级管理 | order-svc | 销售 | WebSocket + 站内消息 |
| 22 | 竞价审批请求 | 跟单员 | sourcing-svc | 高级管理 | WebSocket + 站内消息 🆕 |
| 23 | 竞价审批结果 | 高级管理 | sourcing-svc | 跟单员 | WebSocket + 站内消息 🆕 |
| 24 | 评价待审核 | 客户 | review-svc | 管理 | WebSocket + 站内消息 |
| 25 | 优惠券到期提醒 | 系统 | coupon-svc | 客户 | 邮件 + 站内消息 |
| 26 | 新优惠券发放 | 系统/管理 | coupon-svc | 客户 | 邮件 + 站内消息 |
| 27 | 优惠券已核销 | 客户 | coupon-svc | 客户 | WebSocket + 站内消息 |
| 28 | 评价审核通过 | 管理 | review-svc | 客户（评价作者） | WebSocket + 站内消息 |
| 29 | 评价审核驳回 | 管理 | review-svc | 客户（评价作者） | WebSocket + 站内消息 |
| 30 | 订单已取消 | 系统/客户 | order-svc | 客户 + 绑定销售 + 跟单员 + 相关供应商 | WebSocket + 站内消息 |
| 31 | 供应商注册待审核 🆕 | 供应商 | user-svc | 管理 + 高级管理（target_user_ids 由 user-svc 本地查询解析） | WebSocket + 站内消息 |
| 32 | 供应商审核结果（通过/拒绝）🆕 | 管理 | user-svc | 供应商本人（审核通过时尚无在线会话，邮件必达） | WebSocket + 站内消息 + 邮件 |

> 支付事件（#4 定金、#18 尾款）仅通知后台角色，不推送给付款客户本人——客户在浏览器端已通过同步接口获得即时确认，无需重复推送。

### 服务间事件（非通知类）

以下事件用于服务间业务逻辑（状态机推进、数据同步、行为触发），notify-svc 以独立 consumer group 消费其中部分事件用于用户通知（见 §2.3 通知事件流）：

| # | 事件 (Kafka topic) | 发布方 | 消费方 | 用途 |
|---|-------------------|--------|--------|------|
| S1 | `order.confirmed` | order-svc | sourcing-svc | 启动采购寻源 |
| S2 | `sourcing.review.started` | sourcing-svc | order-svc | 推进订单至 SOURCING_REVIEW |
| S3 | `sourcing.supplier.selected` | sourcing-svc | order-svc | 推进订单至 SUPPLIER_SELECTED |
| S4 | `product.name.changed` | product-svc | —（不消费） | 产品改名审计账（事件保留）；订单冗余 product_name 为下单时一次性快照，不随事件回写 |
| S5 | `user.name.changed` | user-svc | —（不消费） | 用户改名审计账（事件保留）；订单冗余 customer_name/sales_name 为下单时一次性快照，不随事件回写 |
| S6 | `user.supplier_tag.changed` | user-svc | sourcing-svc | 同步供应商能力标签副本（变更仅对新寻源生效，进行中竞价使用快照；标签由管理员维护产生，供应商注册不采集） |
| S7 | `order.placed` | order-svc | coupon-svc | 触发行为优惠券发放（PENDING→CONFIRMED 转换时发布，即合同签+定金付后才触发，避免未确认订单滥用发券） |
| S8 | `order.cancelled` | order-svc | sourcing-svc | 中止进行中的竞价流程，通知已报价供应商 |
| S9 | `order.completed` | order-svc | review-svc | 记录用户已购资格，供评价时本地查表验证 |

> S2/S3 同时被 notify-svc 以不同 consumer group 消费，用于推送 #9/#10 用户通知；S8 同时被 notify-svc 消费，用于推送 #30 订单取消通知（见上表）。
>
> **S4/S5 快照口径（2026-08-23 决策）**：订单上的冗余名称列（product_name/customer_name/sales_name）一律**下单时一次性快照，不随改名事件回写历史订单**——真实外键是 product_id/customer_id/sales_id，需要最新名称时按 ID 读时解析。理由：① 订单是交易凭证，快照语义保全历史保真（改名不改历史单据）；② 改名触发全历史订单 UPDATE 的写扇出随时间无界增长；③ 与 OR10 category 下单时落库的快照口径对齐。改名事件本身保留（outbox 审计账 + 未来扩展），order-svc 不订阅。

---

## 八、前端页面规划

> **渲染策略：** 三个 Web 端均采用 Go 模板 SSR。HTMX 负责所有"请求服务器→拿到 HTML→替换页面区域"的交互（表单提交、分页、筛选、状态更新），Alpine.js 负责纯客户端 UI 状态（弹窗开关、下拉菜单、Tab 切换），Tailwind CSS 统一样式。CDN 引入，零构建。页面间不刷新（HTMX `hx-boost`），交互体验接近 SPA。管理后台与供应商 Portal 后期迁移 Flutter 时，Go 模板直接废弃，后端 API 保持不变。

### 8.1 客户 Web（客户用）— 完整产品形态

> 功能齐全、视觉美观，按最终产品标准开发。

| 页面 | 功能 | 调用的微服务 |
|------|------|-------------|
| 首页 | 产品推荐、优惠券展示、公告 | product-svc, coupon-svc |
| 产品列表 | 分类筛选、搜索、区域价格 | product-svc |
| 产品详情 | 图文+视频+评价+问答+直接下单入口 | product-svc, review-svc |
| 在线客服 | WebSocket 实时聊天（嵌入各页面） | notify-svc（WebSocket） |
| 询价车 | 选品管理、数量调整、优惠券选择 | product-svc, coupon-svc |
| 下单/支付 | 确认订单、支付定金（order-svc 编排，内部调 payment-svc gRPC） | order-svc |
| 合同签章 | 查看合同 HTML、Web Crypto API 签章、浏览器端 PDF 渲染 | order-svc, contract-svc |
| 我的订单 | 订单列表、状态时间线、支付状态 | order-svc |
| 订单详情 | 完整状态追踪、物流节点 | order-svc |
| 评价 | 图文评价+评分（已购产品） | review-svc |
| 消息中心 | 站内消息列表 | notify-svc |
| 账号设置 | 改密、证书补发、姓名修改（仅本人） | user-svc |

### 8.2 管理后台 Web（内部用）— 功能优先

> 以满足功能为主，清晰简洁。

| 页面 | 功能 | 使用角色 |
|------|------|----------|
| Dashboard | 订单统计、销售额、各状态数量 | 全部（按权限） |
| 询盘管理 | 列表、在线客服、生成报价 | 销售 |
| 订单管理 | 列表/详情、状态推进、调价、订舱确认、提单录入 | 销售/跟单员/驻场监造/管理 |
| 进度更新 | 更新生产进度、上报工序完成情况 | 驻场监造 |
| 质检录入 | 录入质检结果、上传质检报告 | 驻场监造 |
| **采购寻源** | 发布采购需求、查看报价排序、选择 Top 3 | 跟单 🆕 |
| 审批中心 | 调价审批 + **竞价审批** | 高级管理 |
| 产品管理 | CRUD、区域定价、媒体管理 | 管理 |
| 客户管理 | 客户列表、详情、订单历史（销售仅见本人名下）、销售绑定（**仅管理**） | 销售/管理 |
| 供应商管理 | 基础信息、能力标签（**管理员维护**，品类下拉取自 product-svc 品类树**仅 L1 材质层**（固定 5 值） + 质量标准 6 值枚举下拉，见 §3.3 供应商匹配口径） | 管理 |
| 优惠券管理 | 创建/发放/统计 | 管理 |
| 评价审核 | 评价审核（通过/驳回）、问答审核（仅审核回答） | 管理 |
| 用户管理 | 员工账号管理、角色分配 | 高级管理 |
| 审计日志 | 关键操作日志查询（gateway 代理 Elasticsearch 查询） | 高级管理 |

### 8.3 供应商 Web Portal（供应商用）— 功能优先，简洁清晰 🆕

> MVP 阶段满足功能即可，视觉从简。后期迁移 Flutter。

| 页面 | 功能 |
|------|------|
| 登录/改密 | 管理统一注册，供应商改密码/姓名（仅本人） |
| Dashboard | 待报价数、中标数、进行中订单数（数据来源：sourcing-svc REST，按当前供应商 ID 过滤；进行中订单数来自 order-svc REST。**Gateway SSR 渲染时 errgroup 并行调用两个服务，单服务失败显示"—"不阻塞页面**） |
| 竞价单 | 待报价列表 + 填写报价/交期 |
| 竞价记录 | 历史报价记录（含中标/未中标） |
| 采购单 | 已中标的采购单列表 + 详情 |
| 消息 | 接收排产通知、出货通知（只读） |

> Portal 不含能力标签维护页面——标签由管理员在管理后台维护（8.2 供应商管理），供应商注册亦不采集（见 §3.3 供应商匹配口径）。

---

## 九、项目结构（Monorepo）

```
ceramic-trade/
├── services/                     # 11 个微服务
│   ├── gateway/                  # API 网关（无数据库，无 migrations/）
│   │   ├── cmd/                  # 入口 main.go
│   │   ├── internal/             # auth（JWT 鉴权）/ proxy（路由转发）/ ratelimit  限流）/ dashboard（聚合）/ auditlog（ES 代理）/ webrender（SSR 模板渲染） # ⚠️ webrender 模块内部代码隔离，后期可独立拆分为 web-svc（Gateway 仅保留反向代理到 web-svc）
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── user-svc/                 # 用户与权限服务（MySQL: user_db）
│   │   ├── cmd/
│   │   ├── internal/             # 注册登录 / RBAC / 销售自动分配 / 供应商能力标签
│   │   ├── migrations/           # golang-migrate SQL
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── product-svc/              # 产品服务（MySQL: product_db）
│   │   ├── cmd/
│   │   ├── internal/             # 产品 CRUD / 分类 / 区域定价 / 媒体 / 搜索
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── order-svc/                # 订单编排服务（MySQL: order_db）
│   │   ├── cmd/
│   │   ├── internal/             # inquiry/approval/order/fulfillment/event
│   │   │                         # 询盘→报价→下单→状态机→进度追踪→提单
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── contract-svc/             # 合同与签章服务（MySQL: contract_db）
│   │   ├── cmd/
│   │   ├── internal/             # 模板渲染(HTML) / 签章协调 / 签名数据存储
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── sourcing-svc/             # 采购寻源竞价服务（MySQL: sourcing_db）
│   │   ├── cmd/
│   │   ├── internal/             # 寻源发布 / 供应商匹配 / 报价排序 / 竞价审批
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── payment-svc/              # 模拟支付服务（MySQL: payment_db）
│   │   ├── cmd/
│   │   ├── internal/             # 支付 / 退款 / 交易记录 / 幂等去重
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── ca-svc/                   # 模拟 CA 证书服务（MySQL: ca_db + Redis 热缓存）
│   │   ├── cmd/
│   │   ├── internal/             # crypto/rsa + x509：签发 / 验签 / 吊销
│   │   ├── migrations/           # golang-migrate SQL
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── coupon-svc/               # 优惠券服务（MySQL: coupon_db）
│   │   ├── cmd/
│   │   ├── internal/             # 优惠券 CRUD / 定时发放 / 行为触发 / 核销验证
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── review-svc/               # 评价服务（MySQL: review_db）
│   │   ├── cmd/
│   │   ├── internal/             # 评价 CRUD / 审核 / 问答
│   │   ├── migrations/
│   │   ├── Dockerfile
│   │   └── go.mod
│   └── notify-svc/               # 通知与实时通信服务（MongoDB）
│       ├── cmd/
│       ├── internal/             # WebSocket / 邮件 / 站内消息
│       ├── migrations/           # MongoDB 索引初始化脚本
│       ├── Dockerfile
│       └── go.mod
├── web/                          # 前端（Phase 5 实现）—— Go 模板 SSR + HTMX + Alpine.
|   |                                js   + Tailwind CSS
│   ├── client/                   # 客户 Web（完整产品形态）
│   ├── admin/                    # 管理后台 Web（功能优先，后期迁移 Flutter）
│   └── supplier/                 # 供应商 Web Portal（功能优先，后期迁移 Flutter）
├── proto/                        # 共享 Protobuf 定义（集中式，buf 管理）
│   ├── buf.yaml                  # buf 配置（lint + breaking change 规则）
│   ├── buf.gen.yaml              # 代码生成配置（Go 输出路径）
│   ├── common/v1/                # 共享消息：Pagination / Money / Address
│   ├── order/v1/                 # 各服务 gRPC 接口定义
│   ├── payment/v1/
│   └── gen/go/                   # buf generate 产出（.gitignore）
├── pkg/                          # 公共 Go 模块（独立 go.mod，通过 go.work 引用）
│   ├── go.mod
│   ├── logger/                   # 统一 zap 日志封装（dev/prod 模式切换）
│   ├── config/                   # 统一 viper 配置封装（.env + 环境变量）
│   ├── errors/                   # 统一错误码 + REST/gRPC 错误映射
│   ├── health/                   # /health /ready Gin handler（K8s 探针）
│   ├── jwtx/                     # JWT access+refresh token 生成/验证/中间件
│   ├── grpcx/                    # gRPC 拦截器（超时/重试/熔断，洋葱模型）
│   ├── db/                       # database/sql 轻量封装（列名映射 Scan 辅助）
│   └── middleware/               # HTTP 中间件（令牌桶限流等）
├── configs/                      # 基础设施配置文件
│   └── prometheus.yml            # Prometheus 抓取目标配置
├── scripts/                      # 开发与部署辅助脚本
│   └── init-databases.sql        # MySQL 首次启动创建各服务 Database
├── docs/                         # 项目文档
│   ├── adr/                      # 架构决策记录（001, 002）
│   └── superpowers/plans/        # 实施计划
├── k8s/
│   ├── base/                     # 基础 K8s 清单（Namespace / RBAC 等）
│   └── overlays/                 # 环境覆盖（dev / staging / prod）
├── helm/
│   └── ceramic-trade/            # Helm Chart（11 服务 Deployment + Service + StatefulSet 模板）
├── docker-compose.yml            # 本地全栈联调（11 微服务 + 基础设施，Phase 2+ 逐步补充）
├── docker-compose.infra.yml      # 仅基础设施（MySQL/Redis/Kafka/MongoDB/ES/Jaeger/Prometheus/Grafana）
├── .github/workflows/
│   ├── ci.yml                    # CI：lint → test(unit+integration) → docker build → push GHCR
│   └── cd.yml                    # CD：触发 ArgoCD 同步
├── go.work                       # Go workspace（use ./services/* ./pkg）
├── Makefile                      # 开发命令统一入口（make test / make lint / make proto / make migrate-up）
├── .env.example                  # 环境变量模板（提交到仓库，不含真实密钥）
├── .env                          # 本地环境变量（.gitignore，不提交，从 .env.example 复制）
├── .gitignore
└── README.md
```

> **说明：** 部分文件（如各服务 `Dockerfile`、`docker-compose.yml`、`ci.yml` / `cd.yml`）在项目初始化时为骨架占位，将在对应 Phase 实现时填充。`helm/ceramic-trade/` 同理，等各服务建成后再编写 Helm 模板。

---

## 十、MVP 范围 & 后续规划

### 10.1 MVP（第一期）

| 模块 | 包含 | 不包含 |
|------|------|--------|
| 用户系统 | 登录注册、RBAC 角色权限、区域管理、**邮箱 OTP 验证**、**销售自动分配** | 手机短信验证（涉及第三方 SMS 平台，二期考虑） |
| 产品管理 | CRUD、分类、区域定价、图片视频 | 设计评审工作流 |
| 订单系统 | 询盘→报价→调价审批→下单→**采购竞价**→状态机→提单→完成 | 供应商协同 Portal（完整版） |
| **合同签章** 🆕 | 合同模板渲染（HTML）、在线签章、签名数据存储。PDF 渲染与签名可视化由浏览器端完成 | — |
| **CA 证书** 🆕 | 模拟签发、签名验证、吊销 | 真实 CA 机构对接 |
| **在线询盘** 🆕 | 客户-销售 WebSocket 实时聊天 | — |
| **采购竞价** 🆕 | 寻源发布→供应商报价→排序→审批→选定 | — |
| 支付系统 | 模拟支付（定金+尾款）、交易记录 | 真实支付网关对接 |
| 优惠券 | CRUD、定时发放、行为触发、核销 | 复杂叠加规则 |
| 评价系统 | 图文评价+评分、审核、问答 | — |
| 通知系统 | **WebSocket** 推送、邮件（提单）、站内消息 | SMS 短信 |
| 日志审计 | zap 结构化日志、关键操作审计 | — |
| 媒体存储 | MinIO 对象存储（S3 兼容 API，产品图/视频/评价图片） | — |
| 审批 | 调价审批 + **竞价审批** | — |
| 前端 | Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS。客户 Web（完整形态）+ 管理后台（简洁）+ **供应商 Web Portal（功能优先）**。CDN 引入，零构建步骤 | — |

### 10.2 二期（后续扩展）

**产品生命周期（设计→评审→打样→入库）：**

```
市场分析 + 各地饮食文化审美
        │
        ▼
设计团队出设计稿
        │
        ▼
内部评审委员会 ──► 通过 → 打样
              │
              └── 修改 → 重新评审
        │
        ▼
样品制作（供应商打样）
        │
        ▼
样品评审通过 → 录入产品库 → 可接单 ✅
```

- 设计→评审→打样→入库完整工作流（上述流程的系统化实现）
- 供应商完整协同 Portal（主动操作：确认排产、上报进度等）
- 排产智能分配
- 质检报告模板
- 销售绩效统计 & 可视化大屏
- **Gateway 拆分：** SSR 模板渲染与 API 网关解耦，独立为 **web-svc**。Gateway 职责回归纯网关（鉴权 + 路由 + 限流 + Dashboard 聚合 + 审计日志代理），web-svc 专注模板渲染与页面编排。拆分触发条件：web 模板文件 >50 个 或 Flutter 客户端接入时
- **媒体存储从 MinIO 迁移到云 OSS（阿里云 OSS / AWS S3）**
- **Flutter 移动/桌面端（管理后台 + 供应商端：iOS/Android/Windows/鸿蒙，Web 版保留备用）**
- 多语言国际化
- 真实 PayPal/Stripe 支付对接
- 真实 CA 机构对接（e签宝/法大大）
- 供应商竞价增强（加急/保证金/二次竞价）

---

## 十一、分布式事务与最终一致性

### 11.1 策略概述

跨服务操作（下单→扣优惠券→支付→签章验证）采用 **Kafka 事件驱动 + 补偿** 实现最终一致性，不使用分布式事务（2PC）。

### 11.2 核心模式

**Outbox 模式**：需要 Outbox 的 4 个服务（order-svc、product-svc、user-svc、sourcing-svc）在本地事务中同时写入业务数据和待发布事件到 outbox 表，由独立 worker 读取 outbox 并投递到 Kafka，保证业务操作和事件发布原子性（各服务 Outbox 必要性分析见 `docs/adr/002-technical-decisions.md` 决策 2）。

**死信机制**：outbox 表包含 `delivery_attempts` 列（默认 0，上限 10）和 `trace_context` 列（`TEXT`，存储 W3C trace context JSON）。Worker 投递 Kafka 时注入 `traceparent`/`tracestate` 消息头，消费者提取并恢复 span context，保证链路在 Kafka 边界不断裂。消息进入死信队列后触发 Prometheus 指标 `outbox_dead_letter_total` 递增，Grafana 配置对应告警规则。order-svc 对 SOURCING 状态超过 24 小时未推进的订单通过定时扫描上报 `order_stuck_total` 指标，供运维排查。

**Saga 补偿模式**：订单取消时，order-svc 通过 gRPC 同步编排下游服务执行补偿操作——调 payment-svc 退款、调 coupon-svc 回滚优惠券、调 contract-svc 标记合同作废。sourcing-svc 的供应商释放补偿则由其消费 `order.cancelled` Kafka 事件（S8）触发（见 §2.2 sourcing-svc 职责、§7 事件表）。CA 证书吊销补偿由 user-svc 编排（见 §5.1）。补偿触发方式：

| 正向操作 | 补偿操作 | 所属服务 | 触发方式 |
|----------|----------|----------|----------|
| 优惠券核销 | 优惠券回滚（恢复未使用） | coupon-svc | gRPC（order-svc → coupon-svc） |
| 支付扣款 | 退款（原路返回） | payment-svc | gRPC（order-svc → payment-svc） |
| 合同签章 | 标记合同作废 | contract-svc | gRPC（order-svc → contract-svc） |
| 供应商选定 | 释放供应商、通知未中标方 | sourcing-svc | Kafka 事件（order-svc 发布 `order.cancelled`，sourcing-svc 消费） |
| CA 证书签发 | 吊销证书 | ca-svc | gRPC（user-svc → ca-svc） |

> sourcing-svc 供应商选定后的补偿：若订单取消发生在 `SUPPLIER_SELECTED` 之后、`IN_PRODUCTION` 之前，释放供应商并通知中标方竞价取消。`IN_PRODUCTION` 起供应商已投产，取消订单不再释放供应商；`SHIPPED` 及之后不可取消。

### 11.3 支付幂等性

支付操作由 order-svc 通过 gRPC 调用 payment-svc，客户端不直接访问 payment-svc。order-svc 按 `{order_id}-{payment_type}` 格式生成 `idempotency_key`（如 `ORD-001-DEPOSIT`）：

gRPC 接口签名：`Pay(idempotency_key, order_id, amount, payment_type, payment_method) → PayResponse`（完整参数定义见 §5.4）

payment-svc 收到 gRPC 请求后：
1. 以 idempotency_key 检查 Redis，若已存在则直接返回原结果
2. 若不存在，执行支付逻辑，结果写入 Redis（TTL 24h）
3. 返回 `PayResponse`，order-svc 据此推进订单状态

### 11.4 gRPC 调用弹性

order-svc 作为编排服务同步调用 4 个下游服务（payment-svc / contract-svc / coupon-svc / product-svc），其中 payment-svc / contract-svc / coupon-svc 各有**独立熔断器实例**（防止一个故障下游短路所有调用），product-svc 为只读价格查询，仅配置超时不设熔断（下单必须验证实时价格，熔断提前阻断会导致所有订单创建失败；超时虽有一定延迟，但仅在 product-svc 实际故障时才发生——熔断器的额外快速失败在此场景下无益）。sourcing-svc 和 review-svc 不通过同步 gRPC 通信。

此外 contract-svc → ca-svc 和 user-svc → ca-svc 两条 gRPC 路径亦需配置弹性策略：ca-svc 依赖 MySQL + Redis（证书持久化+热缓存）。contract-svc → ca-svc 的 VerifySignature 为只读操作，可重试；user-svc → ca-svc 的 IssueCertificate / RevokeCertificate 为非幂等写操作，不设重试。ca-svc 验签时 Redis miss 降级到本地 MySQL 查询（无跨服务 gRPC 调用）：

| 机制 | 配置 | 说明 |
|------|------|------|
| **超时** | 3s（默认） | 支付/签章等关键操作可放宽到 5s。嵌套调用通过 `context.Deadline()` 传播剩余预算（如 order→contract→ca 链：order 设 3s，contract 调 ca 前取 `time.Until(deadline)` 作为子超时） |
| **熔断** | 连续失败 5 次 → 熔断 30s | 每个下游独立熔断器实例，互不影响。计入熔断计数的错误：`Unavailable`、`DeadlineExceeded`、`ResourceExhausted`、`Aborted`（均为 gRPC 瞬态错误）。不计入：`InvalidArgument`、`NotFound`、`PermissionDenied`（调用方错误） |
| **重试** | 最多 2 次，仅幂等操作 | 支付/核销等非幂等写操作不重试（coupon-svc 的核验 ValidateCoupon 为只读操作可重试；ca-svc 的验签 VerifySignature 为只读操作可重试；核销 RedeemCoupon / 证书签发 IssueCertificate / 吊销 RevokeCertificate 为非幂等写操作不重试）。超时后通过幂等键查询支付/核销结果（payment-svc 和 coupon-svc 均提供幂等查询端点），区分"超时但成功"与"超时但失败" |

> 熔断状态通过 `pkg/grpcx/` 拦截器实现，采用洋葱模型：Timeout（最外层）→ Retry（中间）→ CircuitBreaker（最内层），连续计数（非滑动窗口）。
>
> 弹性方案选型理由（为什么自建拦截器而非引入 Hystrix/Resilience4j）见 `docs/adr/002-technical-decisions.md` 决策 1。
>
> **ca-svc 路径弹性配置汇总：**
>
> | 调用方 → ca-svc 接口 | 重试 | 超时 | 说明 |
> |----------------------|------|------|------|
> | contract-svc → `VerifySignature` | 可重试（只读，幂等，最多 2 次） | 取 propagated deadline（order 链中嵌套传播） | 验签操作 |
> | user-svc → `IssueCertificate` | 永不（非幂等写） | 3s | 注册时签发 |
> | user-svc → `RevokeCertificate` | 永不（非幂等写） | 3s | 证书吊销/补发时旧证吊销 |

### 11.5 Kafka 消费端错误处理与幂等

发布端通过 Outbox 保证业务写入与事件发布的原子性（§11.2），消费端同样需要处理失败和重复消费：

| 环节 | 机制 | 说明 |
|------|------|------|
| 幂等消费 | `event_id` 去重表（MySQL `processed_events`；notify-svc 无 MySQL，使用 MongoDB 集合 `processed_events` 实现，`event_id` 唯一索引 + 处理成功后插入记录） | 消费前检查 `event_id` 是否已处理，已处理则跳过，保证 at-least-once 语义下的幂等性 |
| 应用层重试 | 指数退避（1s/2s/4s…上限 30s），最多 5 次 | 处理失败时不提交 offset，触发重试 |
| 死信处理 | 重试耗尽后记录 WARN 日志 + Prometheus `kafka_dlq_total` 指标 | 不阻塞后续消息消费，运维通过 Grafana 告警介入 |
| Offset 管理 | 手动提交（处理成功后 commit） | 确保 crash 重启后从上次成功位置继续消费 |

> `processed_events` 表结构：`event_id VARCHAR(255) PRIMARY KEY, event_type VARCHAR(100), processed_at TIMESTAMP`。定期清理超过保留期的记录。

---

## 十二、跨服务数据查询策略

### 12.1 原则

**能冗余就别调，能并行就别串行，能不同步就别同步。**

### 12.2 按场景选择

| 场景 | 方式 | 示例 |
|------|------|------|
| 订单需要产品名/客户名 | 下单时一次性快照 | order 表存 product_name/customer_name/sales_name，仅下单时写入；改名不回写历史订单，真实外键为 ID，需最新名称读时解析 |
| 订单需要实时价格 | gRPC 单次调用 | 下单前调 product-svc 验证当前价格 |
| 管理后台 Dashboard 聚合统计 | gRPC 并行调用 + 部分降级 | 各服务数据独立渲染为卡片，单服务失败显示错误状态而非整体 500，可用数据正常展示 |
| 跨服务列表查询 | 按归属方查询 | 按主要归属方查，对方只提供 ID 列表 |

### 12.3 冗余字段处理示例

```
product-svc 产品改名
    │
    ▼
本地事务：UPDATE product SET name='新名称' + outbox: {event: ProductNameChanged}
    │
    ▼
Kafka: product.name.changed {product_id, new_name}
    │
    ▼
order-svc 不消费：orders.product_name 为下单时一次性快照，不随事件回写（2026-08-23 快照口径）
事件保留为审计账；"变更仅对新业务生效、进行中流程用快照"的现行同步示例见 S6 SupplierTagChanged → sourcing-svc
```

> Outbox 事件类型命名：表内 `event_type` 字段采用 PascalCase（如 `ProductNameChanged`），发布到 Kafka 的 topic/type 采用 dot.case（如 `product.name.changed`）。两套命名体系选择反映各自生态惯例，实现时在 Outbox worker 内做映射。
>
> 本项目无库存概念（下单后排产），因此不需要 product-svc 和 order-svc 之间做实时数量同步，冗余方案完全够用。

---

## 十三、补充设计规范

### 13.1 健康检查

除纯 gRPC 服务（payment-svc、ca-svc）外，每个服务必须暴露两个 HTTP 端点：

| 端点 | 用途 | 行为 |
|------|------|------|
| `GET /health` | K8s livenessProbe | 返回 200 即存活 |
| `GET /ready` | K8s readinessProbe | 检查 DB/Redis/Kafka 连通性，全部就绪返回 200 |

> payment-svc 和 ca-svc 为纯 gRPC 服务，采用 gRPC Health Checking Protocol（`google.golang.org/grpc/health/grpc_health_v1`）暴露健康状态，K8s 通过 `exec` 探针调用 `grpc_health_probe` 二进制检查。`pkg/health` 同时提供 gRPC 健康服务实现（`RegisterHealthServer`），两个服务复用即可，无需启动 HTTP server。

### 13.2 统一错误响应格式

```json
{
  "code": 40001,
  "message": "订单状态不允许此操作",
  "trace_id": "abc123"
}
```

gRPC 错误码映射：

| gRPC Code | HTTP Status | 场景 |
|-----------|-------------|------|
| InvalidArgument | 400 | 参数校验失败 |
| Unauthenticated | 401 | Token 无效 |
| PermissionDenied | 403 | 无权限 |
| NotFound | 404 | 资源不存在 |
| AlreadyExists | 409 | 幂等冲突 |
| Internal | 500 | 服务内部错误 |

### 13.3 测试策略

| 层级 | 范围 | 工具 | CI 阶段 |
|------|------|------|---------|
| 单元测试 | 服务内部逻辑 | `go test` | 每次 commit |
| 集成测试 | 单服务 + 真实 DB | `testcontainers-go` | PR |
| 契约测试 | gRPC/HTTP 接口 | 自定义 + Protobuf lint | PR |
| E2E | 核心业务流程 | Docker Compose + 脚本 | 合并到 main 前 |

### 13.4 API 版本管理

- URL 路径版本化：`/api/v1/`、`/api/v2/`
- gRPC 通过 Protobuf package + 目录版本化：`package ceramic_trade.order.v1`，目录 `order/v1/`
- 旧版本至少保留一个版本周期（新版本上线后 30 天）
- 废弃接口通过响应头 `Deprecation: true` 和 `Sunset: <date>` 通知调用方

### 13.5 JWT Token 管理

- **access token**：短期有效（15 分钟），用于 API 鉴权
- **refresh token**：长期有效（7 天），存储在 Redis，用于续期 access token
- 刷新端点：`POST /api/v1/auth/refresh`
- refresh token 泄露时可通过吊销接口作废
- **异常检测**：每次 Refresh Token Rotation 后旧 token 立即失效。若旧 token 被使用（攻击者持有），记录 WARN 日志 + Prometheus 计数器 `refresh_token_reuse_total` 递增。若同一用户 5 分钟内出现 3 次以上复用（已使用过的）token 尝试，吊销该用户所有 refresh token，发送告警通知

> 双 Token 设计理由（为什么不用单长期 Token 或 Access 存 Redis）见 `docs/adr/002-technical-decisions.md` 决策 3。

### 13.6 输入校验与安全

- 所有 REST 输入通过 Gin binding 校验（`binding:"required,min=1,max=200"`）
- **禁止拼接 SQL**，统一使用参数化查询
- 文件上传限制：最大 10MB，白名单 MIME 类型（image/jpeg, image/png, image/webp, video/mp4）
- 用户输入的富文本（评价、问答、产品描述）渲染前做 XSS 过滤
- 敏感操作（支付、签章、审批）必须校验用户权限 + 资源归属

### 13.7 Go Workspace

项目采用 Go workspace（`go.work`），所有服务和 `pkg/` 共享同一个 workspace：

```
ceramic-trade/
├── go.work              # use(./services/* ./pkg)
├── pkg/                 # 公共模块（独立 go.mod）
└── services/
    ├── gateway/go.mod   # 各服务独立 go.mod，通过 workspace 引用 pkg/
    ├── order-svc/go.mod
    └── ...
```

### 13.8 基础设施部署策略

本地开发：全部基础设施（MySQL/Redis/Kafka/MongoDB/MinIO/ES/Filebeat/Jaeger/Prometheus/Grafana）通过 `docker-compose.infra.yml` 运行。K8s 部署：数据存储类（MySQL/Redis/Kafka/MongoDB/MinIO/Elasticsearch）以 **StatefulSet** 部署，可观测性工具（Jaeger/Prometheus/Grafana）以 **Deployment** 部署，Filebeat 以 **DaemonSet** 部署。微服务以 Deployment 部署。

| 组件 | 本地 | K8s |
|------|------|-----|
| MySQL | Docker 容器 | StatefulSet（每服务独立 Database，共享实例） |
| Redis | Docker 容器 | StatefulSet（单实例，用于缓存+幂等键+Pub/Sub） |
| Kafka | Docker 容器（KRaft 单节点） | StatefulSet（KRaft 模式，3 节点） |
| MongoDB | Docker 容器 | StatefulSet（notify-svc 专用） |
| MinIO | Docker 容器（单节点） | StatefulSet（单节点 + PVC，S3 兼容） |
| Elasticsearch | Docker 容器（单节点） | StatefulSet（单节点，日志存储） |
| Filebeat | Docker 容器（共享 logs 卷） | DaemonSet（每节点采集日志） |
| Jaeger | Docker 容器（v2 单镜像） | Deployment（链路追踪，无持久化） |
| Prometheus | Docker 容器 | Deployment + PVC（指标采集） |
| Grafana | Docker 容器 | Deployment（监控面板） |

备份策略：K8s PVC 通过 Velero 做定期快照；MySQL 额外通过 CronJob 按服务 `mysqldump` 备份。

> Redis 单实例承载多职责（CA 热缓存、refresh token、幂等键、Pub/Sub、限流计数器、cron leader 选举），MVP 阶段接受此 trade-off；生产环境应拆分到独立实例或 Redis Cluster。
> 
> Redis 数据不单独备份——无持久化要求的数据（幂等键 24h TTL、限流计数器）丢失后自动重建；refresh token（7d TTL）丢失后用户需重新登录；CA 证书热缓存丢失后 ca-svc 通过本地 MySQL 降级路径恢复（cert_id + public_key + CRL 权威数据均在 ca-svc MySQL）。如需 Redis 持久化，可开启 AOF + RDB 并纳入 Velero PVC 快照，但 MVP 阶段不要求。

### 13.9 本地开发配置策略

采用约定优于配置：仓库根目录 `.env` 文件定义共享变量（`JWT_SECRET`、`KAFKA_BROKER`、`REDIS_ADDR`、`DB_DSN` 等）。

```
docker-compose.yml → env_file: .env → 注入各容器环境变量
各服务 → viper.AutomaticEnv() → 读取环境变量
```

> **容器内外地址差异：** `.env` 中 `MYSQL_HOST=localhost`、`KAFKA_BROKERS=localhost:9094` 供物理机直接调试使用。docker-compose 内启动的服务容器需通过容器 DNS 连接基础设施，因此在 `docker-compose.yml` 中通过每个服务的 `environment` 字段覆盖连接地址（如 `MYSQL_HOST=mysql`、`KAFKA_BROKERS=kafka:9092`）。物理机调试与容器内服务使用同一份 `.env`，容器内通过 compose 级别的变量覆盖实现地址切换。

K8s 部署：Secret / ConfigMap 按环境各维护一份（dev / staging / prod），通过 `envFrom` 注入 Pod。

### 13.10 数据库迁移编排

数据库实例独立迁移存在隐式逻辑依赖（9 个 MySQL + 1 个 MongoDB 索引初始化）。迁移执行顺序（基于逻辑数据依赖关系，跨库无物理外键，此处指业务层面的数据引用顺序）：

```
1. user-svc        （无依赖）
2. product-svc     （无依赖）
3. coupon-svc      （无依赖）
4. payment-svc     （无依赖）
5. ca-svc          （无依赖）
6. sourcing-svc    （引用 supplier_tags → user-svc）
7. order-svc       （引用 user_id/product_id/sales_id）
8. contract-svc    （引用 order_id FK + cert_id → ca-svc）
9. review-svc      （引用 product_id/user_id/order_id）
10. notify-svc     （MongoDB 索引初始化）
```

> ca-svc 有 MySQL（ca_db），参与迁移（第 5 步，无依赖，可与 1-4 并行）。标注"无依赖"的项目（1-5）可并行执行 `migrate up`；6-10 需等待所依赖服务迁移完成后串行。

本地开发：`docker compose up -d` 后脚本按 batch 执行 `migrate up`（batch 1：1-5 并行；batch 2：6-10 串行；带重试，等待依赖服务 `/ready` 就绪）。K8s：Helm hook + init container 按 `depends_on` 语义执行。

### 13.11 API 文档

| 接口类型 | 工具 | 说明 |
|----------|------|------|
| REST | [swaggo/swag](https://github.com/swaggo/swag) | Gin handler 加注解（`@Summary`, `@Param`, `@Success`），`swag init` 生成 OpenAPI 3.0 spec，`/api/docs` 暴露 Swagger UI |
| gRPC | [protoc-gen-doc](https://github.com/pseudomuto/protoc-gen-doc) | 从 proto 文件生成 Markdown/HTML，CI 自动产出，随 PR 查看 |

> CI 流程：每次 PR 自动生成 API 文档，diff 作为 PR 评审的一部分。

### 13.12 全局审计日志规范

所有微服务必须记录关键操作：

```
格式：[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]

示例：
2026-05-13T10:30:00.000Z order-svc trace-abc123 user-42 
  action=sign_contract resource=order:ORD-001 result=signed
```

| 服务 | 需审计的操作 | 备注 |
|------|------------|------|
| gateway | 鉴权失败（401/403）、限流触发（429）、路由转发异常（502/504） | 无 DB，审计日志通过 stdout 输出，Filebeat 采集 |
| user-svc | 登录、注册、角色变更、权限变更、销售分配 | |
| product-svc | 产品创建/修改/删除、区域定价变更 | |
| order-svc | 调价、状态推进、审批、提单录入 | |
| contract-svc | 合同生成、签章验证、签章叠加 | |
| sourcing-svc | 寻源发布、报价排序、竞价选定、竞价审批 | |
| payment-svc | 支付成功/失败、退款 | |
| ca-svc | 证书签发、验证、吊销 | |
| coupon-svc | 优惠券创建/发放/核销 | |
| review-svc | 评价提交、回答提交、评价审核（通过/驳回） | |
| notify-svc | WebSocket 连接/断开、消息投递成功/失败、邮件发送 | |

### 13.13 媒体存储策略

CeramicTrade 涉及的媒体数据（产品图/视频、宣传素材、评价图片/视频）统一通过 S3 兼容接口操作。MVP 阶段使用自建 MinIO，二期迁移到云 OSS，业务代码无需修改——仅切换 endpoint 和凭证。

**MVP 阶段：MinIO**

- 本地：`docker-compose.infra.yml` 单节点 MinIO 容器，API 端口 9000，Web 控制台 9001
- K8s：StatefulSet（单节点）+ PVC 持久化，Velero 一并备份
- 服务代码使用 AWS S3 SDK（`github.com/aws/aws-sdk-go-v2/service/s3`），MinIO 完全兼容 S3 API

**存储结构（Bucket 规划）：**

| Bucket | 用途 | 访问控制 |
|--------|------|----------|
| `product-media` | 产品图片、视频 | 公开读（CDN 加速），product-svc 写 |
| `review-media` | 评价图片、视频 | 公开读，review-svc 写 |
| `promotion-media` | 宣传图、视频 | 公开读，管理后台写 |
| `order-media` | 质检报告（QC）、提单相关附件 | 公开读，order-svc 写 |

**上传流程：**

```
浏览器端（直传 MinIO）
    │
    ├── 1. 客户端请求 product-svc → 获取预签名 URL（PUT，有效期 5 分钟）
    ├── 2. 浏览器直传文件到 MinIO（不经过后端，减少带宽占用）
    ├── 3. 上传完成后回调 product-svc → 校验 + 记录元数据到 MySQL
    └── 4. product-svc 异步生成缩略图（image/jpeg → WebP 多尺寸）
```

**安全约束：**
- 文件上传限制：图片最大 10MB，视频最大 100MB
- 白名单 MIME 类型：`image/jpeg, image/png, image/webp, video/mp4`
- 预签名 URL 设置合理过期时间（上传 5min，下载 1h）
- 评价图片需审核通过后才可公开访问

**二期迁移到云 OSS：**

- 候选：阿里云 OSS / AWS S3
- 切换方式：修改 `.env` 中 `S3_ENDPOINT`、`S3_ACCESS_KEY`、`S3_SECRET_KEY`、`S3_BUCKET_PREFIX`
- 历史数据：MinIO 存量文件通过 `rclone` 或 OSS 迁移工具批量同步
- 业务代码无需修改（S3 SDK 统一抽象）

### 13.14 数据库访问层

9 个 MySQL 服务统一使用 Go 标准库 `database/sql`。notify-svc 使用 MongoDB，gateway 无数据库。不引入 ORM 或第三方封装库——手动 `rows.Scan` 样板代码可控，复杂查询（order-svc 状态机转换、sourcing-svc 竞价排序）手写 SQL 最直观。单测通过 `testcontainers-go` 起真实 MySQL 验证 SQL 正确性。

方案选型理由见 `docs/adr/002-technical-decisions.md` 决策 7（标准库 vs ORM vs sqlx）。

### 13.15 Redis Key 命名规范

Redis 单实例承载多职责（CA 热缓存、refresh token、幂等键、Pub/Sub、限流计数器、cron leader 选举），通过统一的 key 命名前缀防止 key 冲突和误操作：

| 前缀 | 用途 | 所属服务 | 示例 |
|------|------|----------|------|
| `ca:cert:{cert_id}` | 证书缓存（公钥 + 元数据，MySQL 为权威数据源） | ca-svc | `ca:cert:CERT-001` |
| `ca:crl` | 证书吊销列表（Set） | ca-svc | `ca:crl` |
| `user:refresh:{user_id}` | Refresh Token | user-svc | `user:refresh:U-042` |
| `pay:idem:{key}` | 支付幂等键 | payment-svc | `pay:idem:ORD-001-DEPOSIT` |
| `ratelimit:{type}:{id}` | 限流计数器 | gateway | `ratelimit:ip:192.168.1.1` |
| `lock:{name}` | 分布式锁（SETNX） | coupon-svc 等 | `lock:cron-leader` |
| `coupon:idem:{key}` | 优惠券核销幂等键 | coupon-svc | `coupon:idem:ORD-001` |

> 所有 key 必须设置 TTL（CA 缓存除外，启动时从 MySQL 重建）。`FLUSHDB` 仅限开发环境使用。

### 13.16 CORS 配置

三个前端（客户 Web / 管理后台 / 供应商 Web）从各自的源访问 Gateway API，部分场景（产品媒体上传）需浏览器直传 MinIO：

> **SSR 模式适用说明：** MVP 阶段三个前端均为 Gateway Go 模板 SSR，页面与 REST API 同源（均来自 Gateway），浏览器不触发 CORS。Gateway CORS 配置为后续 Gateway SSR 拆分（§10.2 web-svc）预留。MinIO 直传和 Flutter 客户端（§10.2）仍需 CORS。

| 组件 | CORS 配置 | 说明 |
|------|-----------|------|
| MinIO | 启动时配置允许的 origin + PUT/GET 方法 | 浏览器直传产品图/视频/评价图片 |
| Gateway | HTTP 响应头添加 `Access-Control-Allow-Origin` | SSR 拆分后前端跨域访问 REST API（当前 SSR 同源不需要） |

> 允许的 origin 通过环境变量配置（`CORS_ORIGINS=http://localhost:5173,http://localhost:5174,...`），开发环境可用通配符 `*`，生产环境必须显式指定。

---

## 十四、附录：架构审查决议记录

> 以下 11 项问题在 2026-05-16 架构审查中识别，已于 2026-05-17 全部决议。决议内容已融入正文对应章节。此附录为历史记录，2026-05-29 审查发现的新问题（§2.3/§8.3/§13.8 等）已直接修订正文。2026-06-03 审查新增 §3.3/§4 寻源异常路径（管理层直接指定/手动选取/无报价处理）。

| # | 问题 | 决议 | 融入章节 |
|---|------|------|----------|
| 1 | notify-svc 存储策略 | MongoDB，migrations/ 保留用于索引初始化 | §2.2 |
| 2 | WebSocket 认证 | JWT access token 作为查询参数，握手阶段验证 | §6.1 |
| 3 | WebSocket 多副本路由 | Redis Pub/Sub 消息底板，本地连接表检查 | §6.3 |
| 4 | Dashboard 聚合降级 | 部分降级，单服务失败不影响其他卡片 | §12.2 |
| 5 | Outbox 重试/死信 | delivery_attempts（上限 10）+ 移入 outbox_dead_letter | §11.2 |
| 6 | 熔断器错误分类 | `Unavailable`/`DeadlineExceeded`/`ResourceExhausted`/`Aborted` 计入 | §11.4 |
| 7 | Kafka trace 传播 | outbox 存 trace_context，Worker 注入 W3C 消息头 | §11.2 |
| 8 | 迁移编排 | 10 项 DB 迁移顺序定义（9 MySQL + 1 MongoDB），ca-svc 有独立 MySQL（ca_db）参与迁移 | §13.10 |
| 9 | 配置策略 | 本地 .env + viper，K8s Secret/ConfigMap 复制 | §13.9 |
| 10 | 基础设施部署 | K8s 内 StatefulSet，Velero + mysqldump 备份 | §13.8 |
| 11 | 用户-销售映射 | WebSocket 连接建立时 gRPC 查 user-svc 缓存到连接上下文，不做持续同步 | §6.3 |

---

*文档结束。*
