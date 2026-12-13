# 陶瓷餐具外贸管理系统 — 初步方案

> **项目代号：** CeramicTrade  
> **文档版本：** v4.6  
> **日期：** 2026-09-10  
> **定位：** 贴近生产实际的微服务全栈练习项目  
> **关联文档：** `CLAUDE.md`（历史 ADR 001 / 002 已删除，本文只保留规范性结论）  
> **粒度定位：** 本文为**纲领性 / 原则性方案**，只定口径与边界；实现步骤与可执行约束下沉到 `docs/superpowers/requirements.md`（后端）与 `requirements-frontend.md`（前端）。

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
    - [3.3 采购寻源竞价流程](#33-采购寻源竞价流程)
    - [3.4 生产 \& 质检流程](#34-生产--质检流程)
    - [3.5 出货流程（产地装箱，工厂直发）](#35-出货流程产地装箱工厂直发)
    - [3.6 收货 \& 完结](#36-收货--完结)
    - [3.7 优惠券流程](#37-优惠券流程)
  - [四、订单状态机（按系统视角）](#四订单状态机按系统视角)
    - [转换类型汇总](#转换类型汇总)
    - [支付状态叠加](#支付状态叠加)
  - [五、在线签章 \& 模拟 CA 流程 \& 模拟支付流程](#五在线签章--模拟-ca-流程--模拟支付流程)
    - [5.1 密钥生成与证书签发](#51-密钥生成与证书签发)
    - [5.2 签章流程](#52-签章流程)
    - [5.3 证书吊销与验签判定](#53-证书吊销与验签判定)
    - [5.4 模拟支付网关](#54-模拟支付网关)
  - [六、在线询盘（客户 - 销售 WebSocket 通信）](#六在线询盘客户---销售-websocket-通信)
    - [6.1 连接认证](#61-连接认证)
    - [6.2 消息路由](#62-消息路由)
    - [6.3 多副本路由](#63-多副本路由)
    - [6.4 持久层：先落库再推送与离线补投](#64-持久层先落库再推送与离线补投)
  - [七、关键事件 \& 通知矩阵](#七关键事件--通知矩阵)
    - [通知矩阵（19 条）](#通知矩阵19-条)
    - [服务间事件（非通知类）](#服务间事件非通知类)
  - [八、前端页面规划](#八前端页面规划)
    - [8.1 客户 Web（完整产品形态）](#81-客户-web完整产品形态)
    - [8.2 管理后台 Web（功能优先）](#82-管理后台-web功能优先)
    - [8.3 供应商 Web Portal（功能优先）](#83-供应商-web-portal功能优先)
  - [九、项目结构（Monorepo）](#九项目结构monorepo)
  - [十一、分布式事务与最终一致性](#十一分布式事务与最终一致性)
    - [11.1 策略概述](#111-策略概述)
    - [11.2 核心模式](#112-核心模式)
    - [11.3 幂等性（订单创建与支付）](#113-幂等性订单创建与支付)
    - [11.4 gRPC 调用弹性](#114-grpc-调用弹性)
    - [11.5 Kafka 消费端错误处理与幂等](#115-kafka-消费端错误处理与幂等)
  - [十二、跨服务数据查询策略](#十二跨服务数据查询策略)
    - [12.1 原则](#121-原则)
    - [12.2 按场景选择](#122-按场景选择)
    - [12.3 冗余字段同步口径](#123-冗余字段同步口径)
  - [十三、补充设计规范](#十三补充设计规范)
    - [13.1 健康检查](#131-健康检查)
    - [13.2 统一错误响应格式](#132-统一错误响应格式)
    - [13.3 测试策略](#133-测试策略)
    - [13.4 API 版本管理](#134-api-版本管理)
    - [13.5 口令与 JWT](#135-口令与-jwt)
    - [13.6 输入校验与上传安全](#136-输入校验与上传安全)
    - [13.7 Go Workspace](#137-go-workspace)
    - [13.8 基础设施部署策略](#138-基础设施部署策略)
    - [13.9 配置与环境变量](#139-配置与环境变量)
    - [13.10 数据库迁移编排](#1310-数据库迁移编排)
    - [13.11 API 文档](#1311-api-文档)
    - [13.12 全局审计日志规范](#1312-全局审计日志规范)
    - [13.13 媒体存储策略](#1313-媒体存储策略)
    - [13.14 数据库访问层](#1314-数据库访问层)
    - [13.15 Redis 使用规范](#1315-redis-使用规范)
    - [13.16 CORS 与 CSP](#1316-cors-与-csp)
    - [13.17 安全基线](#1317-安全基线)
    - [13.18 指标与告警](#1318-指标与告警)
    - [13.19 优雅停机与 HTTP 服务器硬化](#1319-优雅停机与-http-服务器硬化)

---

## 一、项目概述

### 1.1 项目背景

面向陶瓷餐具外贸企业的综合业务管理系统。企业采用内部驱动的产品设计模式：设计团队根据市场分析与各地区饮食文化审美定期提交设计稿，经内部评审后打样入库。所有产品由外部供应商生产——每个订单需向多家供应商询价竞价，择优选定；公司派驻场监造人员负责进度跟踪与质量检查。

### 1.2 项目目标

完整练习 §1.3 所列技术栈的微服务全栈开发能力。

### 1.3 主要技术栈

| 层级 | 技术选型 |
|------|----------|
| 后端语言 | Go |
| Web 框架 | Gin |
| 服务间通信 | gRPC + Protobuf（buf 管理） |
| 消息队列 | Kafka |
| 主数据库 | MySQL（每服务独立 Database，共 6 个） |
| 缓存 | Redis |
| 日志存储 | Elasticsearch |
| 消息存储 | MongoDB（notify-svc 专用） |
| 对象存储 | RustFS（自建单节点，S3 兼容子集） |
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
| API 网关 | Gin 自建 Gateway（JWT 验签 + 路由转发 + 限流 + Dashboard 聚合 + 审计日志查询代理 + SSR 模板渲染） |
| 前端 MVP（三端） | Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS |
| 前端后期 | Flutter（管理后台 + 供应商端：iOS / Android / Windows，可扩展鸿蒙；Web 版保留备用） |

**前端策略：** 三个 Web 端（客户 Web = 完整产品形态；管理后台、供应商 Portal = 功能优先）均为 Gateway Go 模板 SSR。HTMX 负责"请求服务器 → 替换页面区域"的局部交互（`hx-boost` 实现无刷新导航），Alpine.js 负责纯客户端 UI 状态（弹窗、下拉、Tab），Tailwind CSS 统一样式。vendor 脚本**自托管**：HTMX、Alpine.js（CSP 构建）、Tailwind 3.4.16 预编译 CSS 产物、jsPDF **四个**文件本体存放于 `web/vendor/`，**四者均锁定确切版本**（Tailwind 3.4.16 预编译产物；HTMX / Alpine.js / jsPDF 版本以 `web/vendor/` 提交的文件本体为准，升级须显式替换文件并复核兼容性），随 gateway 二进制 `embed`，对外路径 `/static/vendor/*`；API 文档专用的 Swagger UI 自托管资产是上述业务四库之外的补充，文件清单与版本以需求 FE6 / P8 为准；**运行期零构建**（Tailwind 为开发期一次性 CLI 预编译、产物随仓库提交，实现口径见需求 FW1），**无 npm / webpack，无任何第三方 CDN 依赖**（CSP `script-src` 不引入任何外部源——仅 `'self'` 与已登记接受项 `'unsafe-inline'`，§13.16 / 需求 GC49）。WebSocket 客户端与 Web Crypto API 签章为手写原生 JS，不在 HTMX / Alpine.js 覆盖范围内（浏览器端 PDF 渲染与签名可视化依赖 jsPDF，故其一并纳入 vendor 自托管）。后期 Flutter 客户端对接同一套后端 API：gateway 对 Web 返回 HTML、对 Flutter 返回 JSON，服务层无需改动。

**Tailwind 边界：** 采用 **Tailwind CLI 一次性预编译**产出 `web/vendor/tailwind.css` 并提交（**禁止运行时 JIT / Play CDN**——Play CDN 脚本为运行时 JIT、全量 CSS 无 tree-shaking，且与 CSP `script-src` 收紧目标冲突，实现口径见需求 FW1）。禁止引用无版本号的 `cdn.tailwindcss.com`。**版本选择：** 知悉 Tailwind v4 已发布（转向 CSS-first 构建链），本项目零构建策略下**主动停留 v3 + 预编译产物（3.4.16）**，属知悉后的主动取舍而非疏漏；若后续引入完整构建链再评估升级 v4。

### 1.4 开发 & 部署流程

**1. 本地开发**

Windows 物理机 → WSL2 (Ubuntu) + VS Code Remote-WSL。`docker compose up` 启动全部依赖（MySQL / Redis / Kafka / MongoDB / RustFS / Mailpit（SMTP 邮件捕获，1025 收信 / 8025 Web 界面） / Filebeat / Elasticsearch / Jaeger / Prometheus / Grafana），服务以 Docker Compose 联调。各服务通过 viper 读取 `.env`：compose 下由 `env_file`（仓库根 `.env` + 服务级 `.env`）注入环境变量；裸跑（宿主机 `go run`）时 `config.MustLoad(".env")` 按工作目录读服务级 `.env`，共享基础设施键须先 `set -a; source .env` 导出仓库根 `.env`（GC43）。

**2. CI 流水线（GitHub Actions）**

代码 push → GitHub 私有仓库（Monorepo）→ `golangci-lint` + proto lint → 单元测试（`go test`）→ 集成测试（`testcontainers-go`，真实 DB / Kafka / Redis）→ 多阶段构建 Docker 镜像 → 推送 GHCR（`ghcr.io/cfac120/<service>`）。

**3. CD 流水线（ArgoCD GitOps）**

ArgoCD 监控 `helm/` 目录变更并自动同步到 k3s。集群实际状态持续向 Git 收敛，手动 `kubectl` 操作会被回退。

**4. K8s 基础设施与入口**

MySQL / Redis / Kafka / MongoDB / RustFS / Elasticsearch 以 **StatefulSet** 部署，Jaeger / Prometheus / Grafana 以 **Deployment** 部署，Filebeat 以 **DaemonSet** 部署，微服务以 **Deployment** 部署。对外入口由 **Ingress** 承担（TLS 终止），gateway 不直接暴露、不配置 TLS（详见 §13.17）。

**5. Helm Chart 部署结构**

单 Chart（`helm/ceramic-trade/`），`values.yaml` 按环境拆分（dev / staging / prod）。命名空间按环境划分（`dev` / `staging` / `prod`），同一环境内所有服务在同一命名空间，通过 Service name + port 互相发现。Secret / ConfigMap 每环境一份、**每服务一个 Secret**（§13.9）。

**6. 迁移编排**

Helm hook（post-install / pre-upgrade Job）执行 `golang-migrate up`；业务 Pod 的 init container 轮询 MySQL 端口与 `schema_migrations` 版本就绪后启动业务容器。完整顺序与兼容性约束见 §13.10。

**7. 配置管理**

本地：仓库根目录 `.env` → `docker-compose env_file` → `viper.AutomaticEnv()`。K8s：Secret / ConfigMap 按命名空间复制，`envFrom` 注入。详见 §13.9。

**8. 可观测性栈**

- **日志**：zap 结构化日志 → Filebeat → Elasticsearch（应用日志 7 天、审计日志 365 天，§13.12）
- **指标**：Prometheus 抓取各服务 `/metrics` → Grafana（指标清单见 §13.18）
- **链路追踪**：OpenTelemetry SDK（gRPC + HTTP + Kafka 传播）→ Jaeger Collector

```
Windows(WSL2+VS Code) → docker compose up( infra+服务, .env 注入, migrate up )
    │
    ▼ git push
GitHub Actions: lint → test(unit+integration) → docker build → push GHCR
    │
    ▼
ArgoCD: 监控 helm/ → 自动同步 k3s → Helm hooks(Job→migrate up；Pod init container 探活 MySQL + 迁移版本)
    │
    ▼
k3s 集群: StatefulSet(MySQL/Redis/Kafka/MongoDB/RustFS/ES) + Deployment(8 微服务 + Jaeger/Prometheus/Grafana)
          + DaemonSet(Filebeat) + Ingress(TLS) + Secret/ConfigMap(每 ns 每服务) + Velero 备份
    │
    ▼
可观测性: Prometheus → Grafana | OpenTelemetry → Jaeger | Filebeat → ES
```

---

## 二、业务架构

### 2.1 核心业务角色

角色共 6 个（`pkg/jwtx/roles.go` 常量与之一致）。

| 角色 | 说明 | 系统权限 |
|------|------|----------|
| 客户 | 海外买家，注册时绑定销售 | 浏览产品、下单、支付、在线签章、**在线询盘**（售前与售后统一联系绑定销售）、管理自己的订单 |
| 销售 | 对接客户，处理在线询盘（售前 + 售后）；订单全程跟踪（状态推进、出运登记）；手动发放优惠券给绑定客户 | 订单管理、手动发券（限管理员维护的模板）、与绑定客户在线询盘、采购竞价**只读**、出运登记（含提单生成） |
| 驻场监造 | 在供应商工厂跟踪进度、质检 | 生产进度更新、质检结果录入 |
| 管理 | 运营管理人员 | 产品管理、供应商管理（含能力标签维护）、优惠券模板管理、客户管理 |
| 高级管理 | 公司管理层 | **含管理的全部权限**，另有：**竞价选定供应商**、Dashboard、用户管理、审计日志查询、待人工处理 |
| 供应商 | 外部生产工厂，参与竞价抢单 | 接收采购需求、报价、查看通知与记录（**账号为公开自助注册 + 管理审核**：注册流程与客户一致，落待审核态，审核通过后方可登录；能力标签仍由管理员维护，注册不采集） |

**唯一的权限包含关系：`senior_admin ⊇ admin`**（高级管理天然拥有管理的全部端点权限；端点声明只写 `admin` 时隐含放行 `senior_admin`，实现口径见需求 GC54）。其余 5 个角色**两两互不包含**，一律按端点显式声明。

### 2.2 各服务职责明细

服务共 **8 个**：gateway、user-svc、product-svc、order-svc、sourcing-svc、payment-svc、ca-svc、notify-svc。其中 payment-svc 与 ca-svc 为**纯 gRPC 服务**（无 REST 端点）；notify-svc 使用 MongoDB；gateway 无数据库；其余 6 个服务各持一个 MySQL 库。**优惠券为 product-svc 内部模块**：优惠券表落 `product_db`，`CouponService` 与 `ProductService` 同进程同库。

| 服务 | 职责 | 对外 API | 内部通信 |
|------|------|----------|----------|
| **gateway** | JWT 验签、限流、路由转发、SSR 模板渲染（Go 模板 + HTMX partial）、Dashboard 聚合（errgroup 并行）、审计日志查询（代理 Elasticsearch）、模拟收银台页渲染。**剥离并覆盖入站请求中客户端自带的全部 `X-User-*` 头**（§13.17） | REST（唯一业务 HTTP 入口） | gRPC（Dashboard 聚合：调 order / user / product / payment / sourcing-svc，部分降级）+ REST（SSR 页面数据：`httputil.ReverseProxy` 反向代理到后端服务） |
| **user-svc** | 用户 / 员工 CRUD、**供应商注册审核与主数据维护**（无代建账号）、登录注册（邮箱 OTP）、区域管理、RBAC、销售自动分配引擎、供应商能力标签（**权威数据源**，管理员维护）、证书管理入口（包装 ca-svc gRPC） | REST | gRPC（供其他服务查用户；调 ca-svc 签发 / 吊销证书）、Kafka（发布 `user.name.changed`【无消费方，审计账】、`user.supplier_tag.changed` 与 `user.supplier.changed` → sourcing-svc 同步副本；发布 `user.supplier_registration.submitted`（#31）与 `user.supplier_review.completed`（#32）→ notify-svc） |
| **product-svc** | 产品 CRUD（SPU 花色系列 + SKU 行）、分类管理（L1 材质单层）、区域定价（全局系数表）、图片媒体（无视频）、搜索；**优惠券模块**（模板 CRUD（管理员维护，折扣率与配额即治理边界）、定时发放、行为触发发放、销售定向手动发放、下单核验与支付成功后核销） | REST | gRPC（供 order-svc 查产品与实时价格、核验 / 核销 / 回滚优惠券；调 user-svc——`GetUser` 销售定向发券归属校验 / `ListUserIDsByRole` 全量发券客户清单，均只读〔需求 PR15 / PR14③〕）、Kafka（消费 `order.completed`【行为发券】；直接发布 `coupon-events` 到期提醒 / 新券发放 → notify-svc，不入 Outbox）、Redis（`coupon:idem:*` 核销幂等结果 + `coupon:lock:*` 核销并发互斥 + `lock:cron-leader-product` 定时发放 leader + `upload:presign*` 预签名限流〔GC29a〕） |
| **order-svc** | 下单（确认订单即创建 `PENDING`，**无草稿态**）、10 状态订单状态机、进度追踪、出运登记、Saga 编排与补偿、卡单扫描。内部 package：`order` / `fulfillment` / `event`（无 `inquiry`：询盘为 notify-svc 会话，订单侧无业务对象） | REST | gRPC（同步调 user-svc〔下单取绑定 sales_id〕、payment-svc、ca-svc、product-svc〔价格复核 + 优惠券核验 / 核销 / 回滚〕）、Kafka（消费 `sourcing-events`、`payment-events`；发布 `order-events` → sourcing-svc / product-svc（行为发券）/ notify-svc） |
| **sourcing-svc** | 采购寻源（由 `order.confirmed` **自动生成寻源单**，无手动发布端点）、供应商匹配（基于本地供应商标签副本）、报价收集与排序、供应商选定（高级管理操作）。持有独立的竞价生命周期状态机 | REST | Kafka（消费 `order.confirmed` / `order.cancelled` / `user-events`；发布 `sourcing.review.started`、`sourcing.supplier.selected`、`sourcing.cancelled` 等 → order-svc 与 notify-svc）。**无同步 gRPC 依赖** |
| **payment-svc** | 模拟第三方支付网关（以支付宝为模板）：`CreatePayment` / `ConfirmPay` / `QueryPayment` / `ClosePayment` / `Refund` / `GetPaymentStats`。收银台页面由 gateway SSR 渲染。**同步返回值只表示"受理"，付款结果以 Kafka `payment-events` 异步通知** | — | gRPC（供 order-svc 调用；gateway 调 `GetPaymentStats` 聚合 Dashboard）、Kafka（直接发布 `payment.succeeded` / `payment.closed` / `payment.refunded` → order-svc 消费） |
| **ca-svc** | **签名域服务**，两个内部模块：① **CA 模块**——证书签发、签名验证、吊销（`cert_id` / `public_key` / CRL 持久化在 ca-svc MySQL，Redis 仅承载 CRL 集合）；② **合同模块**——合同 HTML 渲染、签章协调（验签为同进程本地调用）、签名数据存储、合同状态管理。PDF 渲染与签名可视化由浏览器端完成 | — | gRPC（供 user-svc 签发 / 吊销证书、供 order-svc 合同渲染 / 签章 / 作废；**合同状态查询不在消费热路径上**——"是否已签"由 order-svc 本地 `contract_signed_at` 判定，§5.2）。**不接 Kafka**——合同生成是客户下单同步编排内的一环，客户当场签章，无需异步通知；吊销状态在 MySQL + Redis CRL 中维护，每次验签实时检查 |
| **notify-svc** | 在线询盘 IM（WebSocket 双向通信 + 聊天记录持久化）、站内消息 inbox（全量通知的事实源）、邮件发送（含提单附件） | REST + WebSocket | Kafka（消费 `order-events` / `sourcing-events` / `coupon-events`【product-svc 发布】/ `user-events`【**仅 #31 / #32 两条供应商审核通知**，其余 user 事件不消费】四个 topic；**不消费** `payment-events`）、gRPC（调 user-svc：`GetUser` 查 `sales_id`、`ListUserIDsByRole` 按角色解析 `target_roles`、`ListUsersByIDs` 按 `target_user_ids` 批量取邮箱 / 姓名 / 语言偏好用于邮件投递与 inbox 渲染） |

**Gateway 路由转发：** 使用 `httputil.ReverseProxy` 反向代理到后端服务；服务地址由环境变量注入（如 `USER_SVC_ADDR=user-svc:8081`），路由表在代码中集中定义（URL 前缀 → 后端服务）。不做服务发现——Docker Compose 依赖 DNS，K8s 依赖 Service name。

**Dashboard 与 SSR 的数据取用口径：** 管理后台 Dashboard 走 **gRPC 聚合**（errgroup 并行，单服务失败降级显示）；SSR 页面数据走 **REST 反向代理**（含供应商 Portal Dashboard：并行调 sourcing-svc / order-svc REST，单服务失败显示"—"不阻塞页面）。

**notify-svc 存储：** 使用 MongoDB，三类集合职责分离——① **聊天记录**（在线询盘会话消息，按 `conversation_id` + `seq` 有序，支撑历史漫游与 WS 重连离线补投）；② **会话元数据**（参与者、最后消息摘要、各方已读位点，支撑会话列表与会话维度未读数，§6.4）；③ **站内消息 inbox**（除在线询盘外 18 条通知的持久层，支撑消息中心分页与未读数）。`migrations/` 目录存放 MongoDB 索引初始化脚本。

**通道分层原则：**

| 通道 | 定位 | 覆盖范围 |
|------|------|----------|
| **站内消息 inbox** | **唯一事实源**，必须先落库再推送；推送失败不影响可达性 | 除在线询盘外的全部通知 |
| **WebSocket** | 瞬时加速器，仅用于「接收方需立即行动或立即停止行动」的交互场景 | 在线询盘 IM（#1）+ 竞价域（#8 / #10 / #22 / #33） |
| **邮件** | 离线强触达，用于需跨系统留痕或携带附件的通知 | #7 / #16 / #17 / #25 / #26 / #30 |
| **轮询** | 未读数红点，30–60s 拉一次轻量 count 接口 | 全部站内消息 |

在线询盘消息不进 inbox，其「未读」以会话维度独立计数（IM 语义）。

**事件发布可靠性：** order-svc / user-svc / sourcing-svc 使用 `pkg/outbox`（本地事务内写 outbox 表，worker 投递 Kafka）；payment-svc / product-svc **直接发布**（不入 Outbox）——payment-svc 发布支付结果（order-svc 以查单兜底推进，§5.4），product-svc 仅发布优惠券通知事件（`coupon-events`），丢失不影响数据一致性（核销结果以 `product_db` 核销表唯一索引为准）。**ca-svc 不发布任何事件**，不接 Kafka。

#### 端口分配

Docker Compose 本地联调下各服务监听 `0.0.0.0:{port}`：

| 端口 | 服务 | 说明 |
|------|------|------|
| 8080 | gateway | HTTP 入口（**无 gRPC server**，仅 gRPC 调用方） |
| 8081 | user-svc | 用户 / 认证 / RBAC（REST + gRPC 同端口） |
| 8082 | product-svc | 产品 / 分类 / 定价（REST + gRPC 同端口） |
| 8083 | order-svc | 订单 / 状态机 / 编排（REST + gRPC 同端口） |
| 8084 | sourcing-svc | 采购寻源 / 竞价（REST + gRPC 同端口） |
| 8085 | payment-svc | 支付 / 退款（**纯 gRPC**，端口独占） |
| 8086 | ca-svc | CA 证书 + 合同签章（**纯 gRPC**，端口独占） |
| 8089 | notify-svc | 通知 / WebSocket（**无 gRPC server**，仅 gRPC 调用方） |
| 9081 | user-svc | `METRICS_PORT`（仅 `/metrics`，= REST+gRPC 混合端口 8081 + 1000；混合端口不承载指标） |
| 9085 | payment-svc | `METRICS_PORT`（仅 `/metrics`，= gRPC 端口 + 1000） |
| 9086 | ca-svc | `METRICS_PORT`（仅 `/metrics`，= gRPC 端口 + 1000） |

8087 / 8088 / 8090 为空缺端口，**不复用**；容器内服务名即 DNS 可解析名称。

**双协议口径（统一，无例外）：** 提供 gRPC server 的服务共 **6 个**。其中 **user-svc / product-svc / order-svc / sourcing-svc 四个 REST 服务一律采用 REST 与 gRPC 同端口双协议**——同一 `:PORT` 上按 HTTP/2 + `Content-Type: application/grpc` 前缀分流（h2c），**不另开 gRPC 端口**；**payment-svc / ca-svc 为纯 gRPC 服务**，gRPC 独占 8085 / 8086，并另起 `METRICS_PORT` 暴露 `/metrics`（§13.1）；**user-svc 的混合端口不承载指标**，其 `/metrics` 亦走独立 `METRICS_PORT` :9081。**gateway 与 notify-svc 无 gRPC server**，只作 gRPC 调用方，不承担被调流量。分流实现、健康检查注册与放行规则见需求文档 GC1 / 各服务节 / DP1。

### 2.3 服务间通信关系图

```
外部（客户 Web / 管理后台 Web / 供应商 Web / 浏览器直传对象存储）
   │ HTTPS
   ▼
Ingress（TLS 终止）
   ├── /              → gateway:8080
   ├── /ws/chat       → notify-svc:8089（WebSocket）
   └── s3.<domain>/   → rustfs:9000（预签名直传 / 公开读）
   │
   ▼
gateway（唯一业务 HTTP 入口：JWT 验签 + 限流 + SSR 渲染 + 路由转发 + Dashboard 聚合 + 审计代理）
   │
   │ REST 反向代理（SSR 页面数据 / API 透传）
   ▼
┌──────┐ ┌──────┐ ┌──────┐ ┌──────┐ ┌──────┐
│ user │ │ prod │ │ order│ │ src  │ │notif │   REST 服务 5 个（product-svc 内含优惠券模块）
│ svc  │ │ svc  │ │ svc  │ │ svc  │ │ svc  │
└──────┘ └──────┘ └──────┘ └──────┘ └──────┘

纯 gRPC 服务 2 个（无 REST 端点，不面对客户端）：
                  ┌──────────┐   ┌──────────┐
                  │ payment  │   │    ca    │   ca-svc 内含 CA 模块 + 合同模块
                  │   svc    │   │   svc    │
                  └──────────┘   └──────────┘

同步 gRPC 调用（阻塞，实时返回；调用方白名单见 §13.17）：

  order-svc    ────►  payment-svc     创建支付单 / 查单 / 关单 / 退款（付款结果异步通知）
  order-svc    ────►  ca-svc          合同渲染 / 签章提交 / 验签 / 合同作废
  order-svc    ────►  product-svc     查询产品信息与实时价格；优惠券核验 / 核销 / 回滚（CouponService 与 ProductService 同进程）
  order-svc    ────►  user-svc        下单只读校验阶段查客户绑定 sales_id（GetUser，§3.2）
  user-svc     ────►  ca-svc          证书签发 / 吊销
  gateway      ────►  order/user/product/payment/sourcing-svc   Dashboard 聚合（errgroup 并行 + 部分降级）
  notify-svc   ────►  user-svc        查 sales_id（WebSocket 建连时）、按角色解析 target_roles、批量取邮箱/姓名/语言（ListUsersByIDs，邮件投递与 inbox 渲染）
  product-svc  ────►  user-svc        销售定向发券归属校验（GetUser）与全量发券客户清单（ListUserIDsByRole，均只读；B2B 客户量级为数百，需求 PR15 / PR14③）

异步 Kafka — 服务间事件流（各服务自行消费，不经 notify-svc 中转）：

  order-svc    ════►  sourcing-svc    order.confirmed → 自动生成寻源单
  order-svc    ════►  sourcing-svc    order.cancelled → 中止竞价
  order-svc    ════►  product-svc     order.completed → 行为发券
  sourcing-svc ════►  order-svc       sourcing.review.started / sourcing.supplier.selected → 推进订单状态
  payment-svc  ════►  order-svc       payment.succeeded / payment.closed → 推进订单状态
  user-svc     ════►  sourcing-svc    user.supplier.changed / user.supplier_tag.changed → 供应商副本同步
  user-svc     ════►  （无消费方）     user.name.changed → 审计账（订单快照不回写，SE5）
  user-svc     ════►  notify-svc      user.supplier_registration.submitted / user.supplier_review.completed → #31 / #32

异步 Kafka — 通知事件流（notify-svc 消费后推送给用户）：

  order-svc    ════►  notify-svc      订单里程碑事件（#4 / #6 / #13 / #19 等）
  sourcing-svc ════►  notify-svc      寻源与竞价事件（#7 / #8 / #10 / #22 / #33）
  product-svc  ════►  notify-svc      优惠券事件（#25 / #26，coupon-events）
  user-svc     ════►  notify-svc      供应商注册审核事件（#31 / #32，user-events）

WebSocket 连接由 notify-svc 独立管理（经 Ingress `/ws/chat`，不经 gateway）。

可观测性（所有服务）：
  zap ──► Filebeat ──► Elasticsearch
  OpenTelemetry ──► Jaeger
  Prometheus ──► Grafana
```

**一次发布、多 consumer group：** 每个里程碑事件只发布一条 Kafka 消息，多个消费方以不同 consumer group 各自消费（如 `sourcing.supplier.selected` 由 order-svc 推进状态机、notify-svc 推送 #10）。

**Kafka Topic 规划（5 个业务 topic）：** 按事件域聚合，每 topic 单一发布方，通过 `event_type` 字段区分事件类型：

| Topic | 所属服务 | 分区策略 | 保留时间 | 消费方 |
|-------|----------|----------|----------|--------|
| `order-events` | order-svc | 按 `order_id` hash | 7 天 | sourcing-svc、product-svc（行为发券）、notify-svc |
| `sourcing-events` | sourcing-svc | 按 `sourcing_id` hash | 7 天 | order-svc、notify-svc |
| `user-events` | user-svc | `user.supplier*` 按 `supplier_id` hash；`user.name.changed` 按 `user_id` hash | 7 天 | sourcing-svc（供应商副本）、notify-svc（**仅 #31 / #32**） |
| `payment-events` | payment-svc | 按 `order_id` hash | 7 天 | order-svc |
| `coupon-events` | product-svc（优惠券模块） | 按 `customer_id` hash | 7 天 | notify-svc（#25 / #26） |

**Consumer Group 命名：** `{service}-{purpose}`，如 `order-svc-sourcing`、`notify-svc-order`。按业务实体（聚合根）ID 分区保证同一聚合内（订单 / 客户等）的事件有序。

---

## 三、业务流程（按角色视角）

> **REST 端点的完整定义（方法 / 路径 / 角色 / 幂等 / 分页）统一见需求文档「REST 端点总表」，本文流程图中出现的端点仅为步骤标注。**

### 3.1 客户注册 & 销售绑定

```
客户访问客户端 Web
    │
    ├── GET  /api/v1/auth/challenge      → 返回 nonce（公钥持有证明 PoP 用；服务端存 Redis
    │        `user:challenge:{nonce_id}`，TTL 5min、GETDEL 单次使用，§5.1 / 需求 GC17）
    ├── POST /api/v1/auth/otp/send       → 邮箱 OTP，统一返回 204
    │     · OTP：6 位数字，crypto/rand 生成，TTL 5min，校验成功后立即删除（单次使用）
    │     · 同一邮箱只保留最新一条（新发送即覆盖）；验证失败 3 次作废该 OTP
    │     · 发送闸门：**两道独立闸门**——60s 冷却 + 每邮箱每日上限 10 次（滚动窗口与自然日窗口
    │       语义不同，**不可合并为单 key**；键与原子性要求见 §13.15 / GC17 附表 A）
    │     · 已注册邮箱：同样返回 204，但不发注册 OTP，改发"账号已存在"提示邮件（不泄露注册状态）
    │     · 投递路径：user-svc 自身 SMTP 客户端直发，不经 notify-svc
    │     · 验证码仅经邮件送达，在注册请求内以必填 code 字段核验（无独立公开的 OTP 验证端点）
    ├── 选择国家 / 地区（pkg/locale 为区域-国家-语言词汇单一事实源）
    ├── 填销售工号（可选）
    │     ├── 填了 → 直接绑定该销售
    │     └── 没填 → user-svc 自动分配引擎：
    │           ├── 语言匹配（必要条件）：销售语言与客户一致；无匹配回退英语销售；再无 → 不分配，人工后补
    │           └── 综合打分：负载因子（当前绑定客户数，权重最高）+ 业绩因子（近 90 天新绑定客户数，微调权重）
    ├── 浏览器端生成 RSA 密钥对（extractable=false）→ 公钥 + PoP 签名随注册请求提交
    └── 注册成功 → ca-svc 签发证书（§5.1）→ 登录 → 产品浏览
```

**登录失败锁定：** `user:login_fail:{email}` 5 次 / 自然日 → 锁定至次日零点（`EXPIREAT` 自动解锁）；`user:login_fail_ip:{ip}` 20 次 / 小时（计数键 TTL 1h）→ 触顶写独立锁键 `user:login_lock_ip:{ip}`（TTL **900s**）锁定该 IP 全部登录请求，锁定动作审计（锁定时长由锁键承载，不得靠计数键 TTL 1h 兼任）。**"自然日 / 次日零点"统一以 `Asia/Shanghai`（UTC+8）为准**（`EXPIREAT` 按该时区计算的零点时间戳写入，避免 UTC 与本地时区漂移）。


**供应商注册同口径：** 供应商亦为**公开自助注册**，复用本节同一流程（邮箱 OTP + 密钥对 + PoP + 证书签发），差异仅三点：**不做销售绑定**、落**待审核**态（审核通过前不可登录）、**不采集能力标签**（管理员审核后维护）。审核由管理 / 高级管理在管理后台执行（§8.2），通知走 #31 / #32（§七）。

**口令存储：** argon2id，参数见 §13.5。

### 3.2 客户下单流程（含在线询盘 + 合同签章）

所有订单 100% 线上发起，且**一律由客户本人账号发起** on-behalf-of 端点（无 impersonation 机制：下单以 JWT `user_id` 为客户，`sales_id` 取自该客户的绑定关系）。单一路径：客户在线询盘 / 选品加询价车（两步不分先后，均在客户端自由进行，**不产生任何服务端对象**）→ 需让利时销售在会话中手动发券 → 客户在询价车确认订单（**可同时选定质量等级，缺省 SGS**）→ order-svc **一次性创建 `PENDING` 订单**（无草稿态）→ 签章 → 付定金。

```
客户登录 → 浏览产品（自动显示区域价，USD）
    │
    ├── 在线询盘：WebSocket 会话连接绑定销售（售前 / 售后统一入口）
    └── 选品加入询价车（Alpine.js + localStorage，MVP 不持久化；多选 + 数量调整 + 前端实时算总价）
            │
            ▼
   客户与销售在线沟通
    ├── 客户可点「把选品清单发给销售」→ 询价车快照作为一条 IM 卡片消息发进会话
    │     （纯展示数据，服务端不采信价格，不创建任何业务对象）
    ├── 价格满意 → 客户准备下单
    └── 需要让利 → 销售从模板选券定向该客户（无需审批）→ 客户经 #26 收到通知，刷新询价车可用券列表
            │
            ▼  POST /api/v1/orders（Idempotency-Key 随询价车存 localStorage）
   创建订单 = PENDING（单请求内完成；只读校验前置于落库）
   ├── (0) user-svc GetUser 取绑定 sales_id（无绑定 → 阻断创建）
   ├── (1) product-svc 取产品快照（名称 / 规格 / L1 材质）与**按所选质量等级**的服务端实时价
   │        （`SKU base × 区域系数 × 质量系数`，批量 / 并行，整体 deadline 10s），与客户端提交价比对 → 不一致即阻断
   ├── (2) product-svc 核验优惠券（Validate，只读不核销）
   │      ↑ (0)(1)(2) 任一失败 → 直接返回业务错误，**不落库、无垃圾订单**
   ├── (3) 事务内 INSERT orders（status=PENDING、prepared_at=NULL、sales_id、idempotency_key）
   │      + order_items（服务端实时价快照）→ COMMIT（事务内不做任何网络调用）
   ├── (4) ca-svc ContractRender 生成合同 HTML（以 order_id 幂等，不发事件）
   ├── (5) payment-svc CreatePayment（DEPOSIT，以 biz_no 幂等）→ payment_no + pay_token + expire_at
   └── (6) UPDATE prepared_at=NOW() → 返回订单 + 支付凭据
            │  ↑ (4)(5)(6) 任一失败 → 订单停在 PENDING 且 prepared_at IS NULL，
            │     客户以同一 Idempotency-Key 重试即幂等续跑；长期滞留由卡单扫描 48h 阈值自动取消（§11.2）
            ▼
   客户查看合同 → 手势签章（§5.2：独立请求，不构成状态转换）→ 发布 #6
            ▼
   模拟收银台（gateway SSR 渲染，§5.4）：确认付款 → 成功落 SUCCESS + trade_no → 发布 payment.succeeded
            │
            ▼  order-svc 消费 payment.succeeded
   product-svc 核销（Redeem，支付成功后才扣券）→ 推进 CONFIRMED → 发布 #4
   （核销失败即券被并发抢用 → Saga 补偿：退定金 + 作废合同 + 自动取消订单（#30），客户凭询价车重新下单，§11.2）
```

**价格快照的信任边界（全程唯一一道实时价校验）：** 询价车为客户端存储，客户提交的 `snapshot_price` 只用于页面展示，**服务端不采信**；**确认订单时、落库之前**以服务端实时价比对（单价 = `skus.base_price × 区域系数 × 质量系数`，口径同 §12.2），不一致即**阻断创建**（尚未落库，无订单行）并返回最新价要求客户重新确认，通过则 `original_price` 与 `order_items` 直接以服务端实时价写入；**落库即价格冻结，合同渲染前不二次校验**。**质量等级的切换必然触发一次该比对失败**（客户端快照价是按旧质量取的）——这**不是异常**，而是"改质量 → 看新价 → 确认"的正常一步：失败响应不落库、不消耗幂等键，前端展示新旧价对比（并标注质量等级变化）后以同一 `Idempotency-Key` 重试即成功（需求 CL26）。

**质量等级同时是价格因子与寻源准入门槛（但不进入竞价评分公式）：** 展示价 / 成交价的单价 = `skus.base_price × 区域系数 × 质量系数`，质量系数与供应商质量枚举 6 值一一对应：0→0.95、1→**1.00**、2→1.05、3→1.10、4→1.15、5→1.20（即 `0.95 + 0.05 × 等级`，单调递增，**SGS 为基准 1.00**——故默认质量下展示价与"基础价 × 区域系数"完全一致）。系数由 product-svc 持有（需求 PR23），**前端不持有系数表、不自行计算**（同区域系数口径）；`original_price` 一旦落库即为含质量系数的锚点，后续链路（优惠券、合同、支付）一律基于它，不再回看质量等级。禁止静默沿用客户端价、禁止静默覆盖；校验失败记 WARN + 审计 `action=readonly_reject result=price_mismatch`（`action` 取值唯一登记处为需求 L18）。

**销售让利（统一走优惠券）：** 销售经 product-svc 优惠券 REST 从模板选券、定向发给绑定客户，**无需审批、不能自定义折扣率与规则**；下单时只读核验，**定金支付成功后才核销**；`total_amount = Σ(original_price × qty) − coupon_amount`，`original_price` 全程不变，价格链只有"快照 + 减券"两个动作，无改价分支（币种与定金比例见 §5.4）；取消沿用 Saga 回滚（§11.2）。

### 3.3 采购寻源竞价流程

order-svc 与 sourcing-svc 之间纯 Kafka 异步通信，不阻塞订单主流程。

```
order-svc: CONFIRMED
    ├── 发布 order.confirmed（payload 含 order_id / sales_id / categories（订单 L1 材质集合）/
    │        quality_standard（**取自 `orders.quality_standard`，订单级质量要求**）/ currency_code /
    │        total_amount / items[]（明细快照：product_name / spec / qty，供应商报价所需））
    └── 自身推进至 SOURCING（不等 sourcing-svc 返回）

sourcing-svc:
    ├── 消费 order.confirmed → 按订单粒度生成**单个**采购需求单（覆盖订单全部材质）
    ├── 匹配供应商（本地供应商副本）→ 推送采购需求（#7）→ 供应商报价（价格 + 交货期）
    ├── 报价截止（leader 定时器）→ 按有效报价数二分
    │     ├── ≥ 3 家 → 评分排序 → 转 UNDER_REVIEW + 发布 sourcing.review.started
    │     │     （payload 含 quote_count / top3）→ order-svc 消费 → SOURCING_REVIEW；notify-svc → #22
    │     │     → **高级管理只能从 Top 3 内指定**（selection_source=top3）
    │     ├── < 3 家（含 0 家）→ **不排序**，直接转 UNDER_REVIEW + 发布同一事件
    │     │     （quote_count < 3、top3=[]；报价照常展示供参考）
    │     │     → **高级管理从供应商名录指定**（selection_source=manual）
    │     └── 计算异常（DB / 序列化错误）→ 保持 OPEN，由下一次定时器重试；sourcing_ranking_failed_total 递增
    ├── 高级管理选定供应商（RequireRole(senior_admin)）
    │     → 发布 sourcing.supplier.selected（含 selected_at）→ order-svc 消费 → 正常推进 SUPPLIER_SELECTED；若订单已 CANCELLED，仅补写选定历史、不改变取消状态
    │     → notify-svc → #10（中标 / 未中标供应商 + 绑定销售，inbox + WS）
    └── 产出正式生产单数据，sourcing-svc 生命周期结束（后续 IN_PRODUCTION 由 order-svc 管理）
```

**选定口径（两种情况，无第三种）：** 有效报价 **≥ 3 家** → 排序出 Top 3，高级管理**只能从 Top 3 内指定**（`selection_source=top3`）；有效报价 **< 3 家**（含 0 家）→ **不排序**，高级管理**直接从供应商名录指定**（`selection_source=manual`）。两种情况都无销售审阅、无审批环节，也都不要求高级管理解释理由——不足 3 家时排序本身没有统计意义（1~2 家排序等于人工指定），故统一走名录指定一条路径。

**角色口径：** 排序完成后不经销售审阅与审批，由高级管理直接选定；销售对寻源全流程只有查看权（后续出运登记等动作仍由销售执行）。寻源单**只由 `order.confirmed` 自动生成，无手动发布端点**。

**报价截止时间的设定：** 寻源单生成时写入 `deadline = created_at + SOURCING_QUOTE_WINDOW_HOURS`（默认 72h，可配置）。#8 报价即将截止由 leader 定时器在 `deadline` 前 2h 发布一次（同一寻源单幂等，仅一次）。

**定时器与 leader 选举：** 报价截止判定、自动排序、事件发布、#8 截止提醒均由 sourcing-svc 内 goroutine 定时器驱动，多副本部署下必须选举：Redis `SET lock:cron-leader-sourcing {instance_id} NX PX 30000` + leader 每 10s 续约；续约与释放必须校验 value（释放以 Lua 保证"比对 + 删除"原子，统一口径见需求文档 GC28）。

**报价截止后的窗口约束：** 报价 REST 仅接受 `OPEN` 且未过 `deadline` 的寻源单，`CANCELLED` 等非 `OPEN` 状态一律拒绝；状态用于排除已中止 / 已截止单，`deadline` 用于判定报价窗口。"已过截止时刻但仍为 `OPEN`"（排序失败）不会重开报价窗口。

**竞价单状态机（4 状态）：**

| 状态 | 含义 | 出口 |
|------|------|------|
| `OPEN` | 接受供应商报价 | 报价截止（≥3 家排序 / <3 家不排序）→ `UNDER_REVIEW`；消费 `order.cancelled` → `CANCELLED` |
| `UNDER_REVIEW` | 已截止，等高级管理选定（可选 Top 3 或供应商名录） | 选定 → `SUPPLIER_SELECTED`；消费 `order.cancelled` → `CANCELLED` |
| `SUPPLIER_SELECTED` | 选定完成态，已产出生产单数据 | 消费 `order.cancelled` → `CANCELLED`（释放供应商 + 通知中标方） |
| `CANCELLED` | 取消终态 | — |

取消处理的状态集合：`[OPEN, UNDER_REVIEW, SUPPLIER_SELECTED]`。`IN_PRODUCTION` 起供应商已投产，不再释放（§11.2）。

**单供应商约束：** 一个订单只允许一个供应商承接；采购需求单按**订单**粒度生成（非按明细逐行）。

**品类与匹配口径：** 分类仅 L1 材质单层（固定 5 值：`bone-china` / `porcelain` / `stoneware` / `earthenware` / `glass`，器型不是分类维度）；`products` 为 **SPU 粒度（材质 × 花色系列）**，器型 × 尺寸为其下 `skus` 表选购变体（下单链路以 SKU 为最小单位；套装为 `shape_code='set'` 的 SKU）。供应商标签打在 L1 材质上（业务口径：能做某材质即能做全部器型），寻源单 `category` 取订单明细下单时快照的 L1 code。供应商副本由 sourcing-svc 消费 `user.supplier.changed`（主数据按 `supplier_id` upsert；`full_snapshot=true` 时在同一事务内按 `tags[]` 替换该供应商全部能力标签，不清空其他供应商行）与 `user.supplier_tag.changed`（能力标签单行增量 upsert / 删除）维护，单供应商标签全量替换仅由前者的 `full_snapshot=true` 触发（user-svc 为权威源；变更仅对新寻源生效）。每日全量快照是逐供应商事件集合，不做全表清空、无空快照语义；供应商主数据不物理删除，失效由 `disabled` 状态同步。

**质量要求是订单属性，不是寻源属性（唯一下单入口）：** 质量要求由客户在**确认订单时选择**（询价车 → 确认订单页，6 值枚举，**缺省 `SGS`**），**订单级单值**——简化处理：一个订单的所有明细共享同一质量要求，不做逐行质量。落库为 `orders.quality_standard`，随 `order.confirmed` 原样传给 sourcing-svc 作为寻源单的匹配门槛（方案 §3.2 / §3.3，需求 O1 / CR2 / S1 / S2）。**质量等级不改变供应商可比性**（同一竞价单内所有供应商面对同一质量要求），只作准入筛选，故**不进竞价评分公式**。**注意其业务后果：默认 SGS 意味着未达 SGS（即 NONE）的供应商在默认下单质量下不会进入匹配**——只有客户主动选择"常规品质"才会收到其报价；这是质量门槛的应有语义，不是 bug（需求 S4 ③）。

**匹配结果必须在寻源单生成时落库为邀约快照（不可事后重算）：** 供应商副本逐供应商覆盖，历史标签一经替换即不可追溯；若"谁被邀约"靠查询时重算，则 ① "变更仅对新寻源生效、进行中竞价使用快照"无从实现，② #8 的收件人「未报价供应商」（= 邀约集 − 已报价集）无从计算，③ 供应商 Portal「待报价列表」与受邀者寻源详情的可见范围没有过滤依据。故寻源单生成时须把匹配出的供应商集合写入邀约快照（表与列见需求 S1 / S2），后续邀约相关判定一律以该快照为准；manual 非受邀中标者另按当前 `sourcing_requests.supplier_id` 获得列表与详情只读权限，不回写邀约快照。

供应商须**同时**满足下列 ①②③：

| 条件 | 口径 |
|------|------|
| ① 材质全量覆盖 | 订单材质集合 **⊆** 供应商标签材质集合（订单涉及的每一种 L1 材质都必须有标签行，缺一种即不匹配） |
| ② 账号有效 | 供应商本地副本 `status='active'`（待审核 / 已禁用不参与匹配，与 manual 名录指定同一门槛） |
| ③ 质量等级覆盖 | 供应商在**订单涉及材质行上的最低** `quality_standard` ≥ 寻源单质量要求（订单级单值，来源见上）。0 NONE < 1 SGS < 2 ISO9001 < 3 CE < 4 FDA < 5 LFGB；**数值序即能力序**，故"最低"用数值比较。无该材质标签行即不匹配（① 已覆盖） |

**竞价评分公式：** 价格 **65%** + 交货期 **35%**（**不设历史质量维度**——`on_time_rate` / `quality_pass_rate` 在本项目无任何写入来源，设了恒为 `NULL` 的权重只会引入"回退归一化"这类无收益的分支）。

```
price_score     = min_quote_price / quote_price
lead_time_score = min_lead_days   / quote_lead_days
score           = 0.65 × price_score + 0.35 × lead_time_score
```

- 报价价格 ≤ 0 或交期 ≤ 0 → 视为无效报价剔除。
- 排序：`score` 降序；同分按 `quote_price` 升序，再按最近一次提交时间 `COALESCE(updated_at, created_at)` 升序，最后按 `supplier_id ASC` 决胜（稳定排序）；取前 3 为 Top 3。
- 全部报价价格相同时 `price_score` 恒为 1，无除零路径。

### 3.4 生产 & 质检流程

```
IN_PRODUCTION（驻场监造追踪进度）
    │
驻场监造定期更新系统进度（POST /api/v1/orders/{id}/progress → #12）
    │
    ▼
生产完成 → 驻场监造录入质检结果（POST /api/v1/orders/{id}/qc，发起即录入，无独立"质检中"状态）
    ├── 通过 → QC_PASSED + 质检报告（意味着货物备齐可出运）
    └── 不通过 → 留在 IN_PRODUCTION 返工（记录返工原因，可多次质检）
```

**质检通知：** 通过与不通过共用一条 #13 质检结果（`order.qc.recorded`），payload 携 `result=passed|failed` 与 `rework_reason`（不通过时必填）；多次返工则多次录入、各发一条，销售在消息中心按时间序看到完整质检历史。

驻场监造由管理 / 高级管理经 `PUT /api/v1/orders/{id}/assignment`（`RequireRole(admin, senior_admin)`）指派，写入 `orders.inspector_id`。指派窗口为订单 `CONFIRMED` / `SOURCING` / `SOURCING_REVIEW` / `SUPPLIER_SELECTED` / `IN_PRODUCTION` 五态，可在寻源期间预派，最迟须在驻场监造确认生产开始前完成；`PENDING`、`QC_PASSED` 及之后状态、`CANCELLED` 均不可指派。指派本身不构成订单状态迁移。

### 3.5 出货流程（产地装箱，工厂直发）

```
QC_PASSED（货物备齐可出运）
    │
线下环节（系统不建模）：销售/物流联系货代订舱 → 工厂装柜（驻场监造监装）→ 报关 → 送港 → 装船
    │
    ▼
【销售一次操作】出运登记：POST /api/v1/orders/{id}/shipment
    ├── 提交船名 / 航次 / 柜号 / ETD → 写入 shipping 表
    ├── order-svc 据 shipping + 订单明细组装提单数据并返回
    ├── 浏览器端渲染 PDF（jsPDF / window.print()）
    │      → 向 order-svc 申请预签名 PUT（服务端生成 object key）→ 直传 order-media（私有 bucket）
    │      → 提交 object_key；order-svc HeadObject 复核大小与 MIME 后落库（§13.6）
    └── object_key 落库成功 → 同事务推进 QC_PASSED → SHIPPED
    │
    ▼
状态 → SHIPPED
    └──【同批发布】#16 客户邮件（含电子提单附件）+ #17 订单已出运（客户 / 销售 / 供应商 / 驻场监造）
```

推进 `SHIPPED` 的前置条件是**提单 PDF 已成功落库**（`object_key` 写入）；落库失败则状态不变、可重试。

### 3.6 收货 & 完结

```
SHIPPED
    │
线下环节（系统不建模）：货物到港 → 客户清关提货
    │
    ▼
客户在订单详情页确认验收
    │
    ▼
order-svc 调 payment-svc CreatePayment(BALANCE)（同步受理）→ 返回收银台凭据
    │
    ▼
模拟收银台付款（ConfirmPay，异步）→ 发布 payment.succeeded
    │
    ▼
order-svc 消费 payment.succeeded → COMPLETED ✅ → 发布 #19 订单完成（客户 / 销售 / 供应商）
    │
    └── 发布 order.completed（消费方：product-svc 行为发券、notify-svc #19）
```

### 3.7 优惠券流程

**模板口径（只有一种券）：** 本项目优惠券**只有单价折扣券一种**——以 product-svc **L1 材质品类**为适用基础，可叠加限定**花色 / 最小订单数量 / 客户 / 区域**，核销时**直接在行单价（= `skus.base_price × 区域系数 × 质量系数`，即 `original_price`）上按折扣率打折**（`discount_rate`，如 `0.05` = 95 折）。**无满减券、无固定额立减券、无叠加规则**；折扣率与规则由模板给定，销售只能从模板选取，不能自定义。

```
后台配置模板（折扣率 / 品类 / 花色 / 最小数量 / 客户 / 区域 / 有效期 / 配额）
    │
    ├── 定时发放（节日 / 黑五）：product-svc 优惠券模块内 goroutine cron，Redis SETNX leader 选举仅 leader 执行
    ├── 行为触发：消费 order.completed（SE7），按规则匹配发放
    └── 手动发放：
        ├── 管理后台（管理 / 高级管理，可批量、可定向）
        └── 销售定向发放（从模板选取一张发给绑定客户，无需审批）
    │
    ▼
用户端可见可用优惠券（#26）
    │
下单时选择 → product-svc 核验（品类 / 花色 / 最小数量 / 客户 / 区域 / 有效期）
    │
定金支付成功 → 核销 → 订单金额扣减（不发通知：客户自己用券下单，收银台与订单页已展示优惠金额）
```

**折扣计算：** 命中行按 `ROUND(行单价 × discount_rate, 2) × qty` 逐行累计为 `coupon_amount`（行单价 = `original_price`，已含区域系数与质量系数），`total_amount = Σ(original_price × qty) − coupon_amount`；四舍五入到分，`original_price` 为整条金额链锚点、落库后不变（币种与定金比例见 §5.4）。

---

## 四、订单状态机（按系统视角）

订单状态共 **10 个**（`PENDING` 为入口状态，**无草稿态**）。转换类型标注：`[同步]` = order-svc 调外部服务 gRPC 成功后推进；`[异步]` = 消费 Kafka 事件后推进；`[内部]` = 仅本地状态变更（可含同事务写 outbox 发布事件，发布不构成推进依赖）；`[直传]` = 浏览器直传对象存储后回流落库。

```
   确认订单：POST /api/v1/orders（Idempotency-Key 幂等，§3.2）
   只读校验前置（价格复核 + 券核验）→ 通过才落库；不通过直接返回错误，**无订单行产生**
                         │
                         ▼
                    ┌──────────┐
                    │ PENDING  │  入口状态 = 已就绪待签章待付款
                    │          │  （含服务端实时价快照与 sales_id）
                    └────┬─────┘
                         │ prepared_at IS NULL     → 合同 / 定金支付单尚未就绪，客户以同一
                         │                           Idempotency-Key 重试即幂等补齐剩余步骤
                         │ prepared_at NOT NULL    → 等客户签章（§5.2，独立请求 + 用户手势）
                         │                           并在收银台付定金
                         │ 条件：收到定金 payment.succeeded + 合同已签 + 券核销成功
                         │ [异步] 消费 payment.succeeded + [本地] orders.contract_signed_at NOT NULL
                         │ + product-svc 核销；支付成功但合同未签 → 保持 PENDING 待签章（48h 兜底）
                         ▼
                    ┌──────────┐
                    │CONFIRMED │  已确认（合同已签 + 定金已付 + 券已核销）
                    └────┬─────┘
                         │ 条件：系统自动推进（不等寻源完成）
                         │ [内部] 同事务写 outbox 发布 order.confirmed
                         ▼
                    ┌──────────┐        sourcing-svc 内部生命周期
                    │SOURCING  │  寻源中  ├── 生成采购需求 → 匹配供应商 → #7
                    └────┬─────┘         ├── 供应商报价（数小时 ~ 数天）
                         │               └── 报价截止 → 评分排序（≥3 家；<3 家不排序，同一次定时器执行内完成）
                         │ 条件：报价截止（有效报价 ≥ 3 已排序 / < 3 不排序）
                         │ [异步] 消费 sourcing.review.started
                         ▼
                    ┌──────────┐        sourcing-svc 内部生命周期
                    │SOURCING  │  待选定  ├── 有效报价 ≥ 3：已出 Top 3，只能从 Top 3 内指定
                    │_REVIEW   │         └── 有效报价 < 3：不排序，从供应商名录指定
                    │          │
                    └────┬─────┘
                         │ 条件：高级管理选定供应商
                         │ [异步] 消费 sourcing.supplier.selected（同事务写 supplier_id）
                         ▼
                    ┌──────────┐
                    │SUPPLIER  │  已选定供应商（sourcing-svc 生命周期结束）
                    │_SELECTED │
                    └────┬─────┘
                         │ 条件：已指派驻场监造且本人确认生产开始（发布 #11）
                         │ [内部]
                         ▼
                    ┌─────────────┐
                    │IN_PRODUCTION│ 生产中（进度更新 #12；质检在本状态内录入，可多次返工，每次录入发 #13）
                    └────┬────────┘
                         │ 条件：质检录入通过
                         │ [内部]
                         ▼
                    ┌──────────┐
                    │QC_PASSED │  质检通过（货物备齐可出运，#13 `result=passed`）
                    └────┬─────┘
                         │ 条件：销售出运登记 + 提单 PDF object_key 落库成功（§3.5）
                         │ [内部] + [直传]
                         ▼
                    ┌──────────┐
                    │ SHIPPED  │  已出运（#16 邮件含提单附件 + #17）
                    └────┬─────┘
                         │ 条件：客户确认验收 → CreatePayment(BALANCE) 受理 → 尾款支付成功
                         │ [异步] 消费 payment.succeeded（尾款）
                         ▼
                    ┌──────────┐
                    │COMPLETED │  已完成（#19，发布 order.completed）
                    └──────────┘

SHIPPED 之前的任一环节可进入 ──►  CANCELLED（已取消）
```

**取消规则：**

| 状态区间 | 是否可取消 | 动作 |
|---|---|---|
| PENDING | 可 | **不以 `prepared_at` 推断支付单不存在；凡有 `DEPOSIT` 台账即逐行 `QueryPayment`**（不只最大 seq）：任一 `SUCCESS` → `Refund` 全额退款；未终态最大 seq 行 `INIT` / `FAILED` → `ClosePayment`（**CAS**，见下）；`IN_PROGRESS`（`ConfirmPay` 处理中）→ **拒绝取消**（`FailedPrecondition` + “支付处理中，请稍后重试”，见下）；`CLOSED` / `REFUNDED` → 继续取消；完全无台账才跳过支付清理。**仅 `coupon_id` 非空时幂等 `RollbackCoupon`**（未核销即空操作——覆盖核销成功但推进未完成的窗口）；**合同存在（`generated` 或 `signed`）时追加幂等 `VoidContract`**（无合同记录即空操作）。发布 `order.cancelled` + #30 |
| CONFIRMED ~ SUPPLIER_SELECTED | 可 | `Refund`（退定金）+ product-svc 券回滚 + ca-svc `VoidContract`；发布 `order.cancelled` → sourcing-svc 中止竞价（#30 + #33） |
| IN_PRODUCTION ~ QC_PASSED | 可 | ca-svc `VoidContract`；**不退定金、不回滚券**；不发布 `order.cancelled`（sourcing 已结束、供应商已投产）；#30 仅通知客户 + 销售 + 供应商 |
| SHIPPED 及之后 | 不可 | 无自动取消出口；`SHIPPED` 长期滞留（客户不验收 / 不付尾款）由卡单扫描 30d 阈值上报 `order_stuck_count{status="SHIPPED"}` + 告警，转管理后台"待人工处理"人工催收 / 标记完结（§11.2 / §13.18），系统不做自动状态推进 |

**#30 的投递口径（单一路径，禁止两路并存）：** order-svc 在**全部**取消区间（含 IN_PRODUCTION ~ QC_PASSED 这种"不发 `order.cancelled`"的区间）一律以**独立通知事件 `order.cancelled.notified`**（Outbox，`order-events`，payload 已解析 `target_user_ids`）发布 #30，notify-svc 只从该事件推 #30。服务间事件 `order.cancelled`（SE8）的消费方**只有 sourcing-svc**（无对应寻源单 → 幂等忽略），notify-svc 不再消费它。反例：若两条路径并存，`event_id` 不同会绕过 inbox `{event_id, target_user_id}` 唯一索引，产生重复站内消息；而只走 `order.cancelled` 则 IN_PRODUCTION ~ QC_PASSED 区间收不到 #30。

**关单一律 CAS（禁止盲写）：** `ClosePayment` 执行 `UPDATE ... SET status='CLOSED' WHERE payment_no=? AND status='INIT'`。affected rows = 0 时**回读当前状态**：`SUCCESS` → 调用方转入退款分支（`Refund`），**不得关单**；`CLOSED` → 幂等成功；`FAILED` / `REFUNDED` → 返回当前状态。取消编排与惰性关单均不得凭一次 `QueryPayment` 的结果硬编码分支——`QueryPayment` 与 `ClosePayment` 之间存在 TOCTOU 窗口（客户可能在此期间 `ConfirmPay` 成功），关单冲突必须回读重决策，否则会形成"钱已扣、单已关、按 `CLOSED` 不退款"的资金丢失。

**取消与异步支付的竞态（窗口真实存在但极小）：** `ConfirmPay` 是同步 gRPC，真正的窗口是"客户已点付款、结果尚未落库 / `payment.succeeded` 尚未到达"时发起取消。三层处理：① 取消编排先 `QueryPayment`；② `INIT` 走 CAS 关单 + affected rows = 0 回读重决策（上一段）；③ **事件后到**——消费 `payment.succeeded` 时若订单已为 `CANCELLED` → 不推进状态，立即全额 `Refund` + 审计 `action=auto_refund_after_cancel` + `payment_succeeded_after_cancel_total` 递增。

**为什么不"支付未返回结果时禁止取消"：** 那要求 order-svc 凭空判断"是否有支付在处理"，只能退化成"凡有未过期支付单就不许取消"，正常用户（开了支付单但没付款，想把订单取消掉）会被一并卡住，反而更糟。改为**复用 payment-svc 已有的处理中占位键** `pay:idem:{biz_no}:CONFIRM`（60s，§11.3）：`QueryPayment` 在该键为 `PENDING` 时返回 `IN_PROGRESS`，取消编排据此**直接拒绝取消**并返回 `FailedPrecondition` + 提示"支付处理中，请稍后重试"。零新增组件（键与语义已存在）、只在真的有 `ConfirmPay` 在飞时阻塞，比"一律禁止"精确；三层兜底仍保留，二者不冲突。**两条退款路径（取消编排的 `QueryPayment → SUCCESS → Refund` 与本条自动退款）共用确定性 `refund_no = {biz_no}-REFUND-CANCEL`**（§5.4 / §11.3），并以"退款前按 `biz_no` 查 `refunds`、存在已受理 / 成功退款即跳过"为第二道防线——两道防线缺一不可：仅靠 `refund_no` 中的 `seq` 递增会让两条路径生成不同退款单号，绕过 `refunds.refund_no` UNIQUE 造成双重退款。

### 转换类型汇总

| 转换 | 类型 | 外部依赖 |
|------|------|----------|
| （创建）→ PENDING | 同步 | **非状态机转换**：由 `POST /api/v1/orders` 幂等创建直接写入。落库前 user-svc `GetUser`（取绑定 `sales_id`）+ product-svc `GetSku`（按 `sku_id` 取名称 / 规格 / L1 材质快照与 `moq`）+ `GetProductPrice`（**按订单所选质量等级**的实时价复核）+ `ValidateCoupon`（后三者同服务三次 gRPC，均只读）；落库后 ca-svc `ContractRender` + payment-svc `CreatePayment`，成功则写 `prepared_at`（§3.2 / §5.2） |
| PENDING → CONFIRMED | 异步 + 本地 | 消费 `payment.succeeded`（定金）+ 本地判据 `orders.contract_signed_at NOT NULL`（§5.2，无跨服务调用）+ product-svc 核销；合同未签 → 不推进（保持 PENDING 待签章，48h 卡单兜底） |
| CONFIRMED → SOURCING | 内部 | 同事务写 outbox 发布 `order.confirmed` |
| SOURCING → SOURCING_REVIEW | 异步 | 消费 `sourcing.review.started` |
| SOURCING_REVIEW → SUPPLIER_SELECTED | 异步 | 消费 `sourcing.supplier.selected` |
| SUPPLIER_SELECTED → IN_PRODUCTION | 内部 | 已指派的驻场监造本人确认生产开始（发布 #11）；指派可早在 CONFIRMED 完成，不是本转换的一部分 |
| IN_PRODUCTION → QC_PASSED | 内部 | 质检录入通过 |
| QC_PASSED → SHIPPED | 内部 + 直传 | 出运登记落库 + 提单 PDF `object_key` 落库成功 |
| SHIPPED → COMPLETED | 异步 | 消费 `payment.succeeded`（尾款）；受理动作为同步 `CreatePayment(BALANCE)` |
| PENDING → CANCELLED | 同步 | 凡有 DEPOSIT 台账即 `QueryPayment` → `Refund` / `ClosePayment`（CAS，冲突回读重决策），不得以未就绪为由跳过；仅 `coupon_id` 非空时幂等 `RollbackCoupon`；合同为 `generated` / `signed` 时幂等 `VoidContract`。**卡单扫描 48h 阈值走同一路径自动取消**（§11.2） |
| CONFIRMED ~ SUPPLIER_SELECTED → CANCELLED | 同步 + 异步 | `Refund` + 券回滚 + `VoidContract`；发布 `order.cancelled` |
| IN_PRODUCTION ~ QC_PASSED → CANCELLED | 同步 | `VoidContract`（不退款、不回滚券、不发 `order.cancelled`） |

### 支付状态叠加

| 订单状态 | 支付状态 |
|----------|----------|
| PENDING（无 `DEPOSIT SUCCESS`） | 等待定金 |
| PENDING（已有 `DEPOSIT SUCCESS`、合同未签） | **定金已付、待签章**（先付款后签章的倒序中间态） |
| CONFIRMED ~ SHIPPED | 定金已付 |
| COMPLETED | 全款已付（定金 + 尾款） |
| CANCELLED | 按取消规则退款 |

订单状态与支付状态为两个独立维度，**支付展示不得只凭订单状态推导，须结合当前有效支付单的 `QueryPayment.status`**。仅 PENDING → CONFIRMED（定金）与 SHIPPED → COMPLETED（尾款）两处需等待支付结果，均为异步等待（消费 `payment.succeeded`）。

**状态机实现：** 代码内 `map[Status][]Status` 表达转换规则（非数据库驱动）。`PENDING` 为入口状态，由创建请求直接写入，状态机 `map` 中无以它为目标的常规转换（定金已付但核销失败时订单先保持 `PENDING`，随即由补偿取消并退款，见 §11.2 补偿表）。`[同步]` 转换先调外部成功再推进（失败则状态不变）；`[异步]` 转换由 Kafka consumer 消费事件后调用推进；非法迁移统一返回 `FailedPrecondition`（HTTP 409，§13.2）。

**`prepared_at` 不是状态：** 它是 `orders` 上的 nullable 时间戳，标记「合同已渲染 + 定金支付单已创建」的就绪点，承接下单前置准备的可重试职责。不进转换合法性校验、不进状态机测试矩阵、不计入 Dashboard「各状态数量」——判据只有两种（`IS NULL` 未就绪 / `NOT NULL` 已就绪）。未就绪订单由卡单扫描 48h 阈值自动取消（§11.2）。

---

## 五、在线签章 & 模拟 CA 流程 & 模拟支付流程

### 5.1 密钥生成与证书签发

浏览器端使用 **Web Crypto API** 生成密钥对，私钥永不出浏览器。**客户与供应商注册同口径**（两角色注册均即时签发证书；供应商持证但不参与合同签章，§5.2）：

```
注册（客户 / 供应商同一流程）
    │
    ▼
GET /api/v1/auth/challenge → nonce
    │
    ▼
浏览器端：crypto.subtle.generateKey(RSASSA-PKCS1-v1_5 + SHA-256, modulusLength=2048, extractable=false, ["sign"])
    ├── CryptoKey（不可导出）存 IndexedDB
    └── 导出公钥 SPKI PEM + 计算 PoP 签名：
          pop_signature = sign(SHA-256(email || public_key_pem || nonce))
          （PoP 消息**不含 user_id**——user_id 由 user-svc 在注册事务前预生成，
            浏览器在注册请求发出前不可能持有；email + 公钥 + nonce 已足以证明
            "私钥持有 + 该邮箱与公钥绑定 + 请求新鲜"）
    │
    ▼
公钥 + pop_signature 随注册请求发给 user-svc
    │
    ▼
user-svc：校验公钥（算法 RSA、模长 ≥ 2048、PEM 为合法 PKIX）→ 验 PoP（GETDEL 单次消耗
    │        challenge nonce + 用公钥验签，防重放）→ gRPC 调 ca-svc IssueCertificate
    │        （入参 user_id / email / public_key_pem）
    ▼
ca-svc（CA 模块）：用模拟 CA 根证书签发用户证书 → 写入 MySQL（PoP 已由编排方 user-svc 校验）
    │        （cert_id / user_id / email / public_key_pem / certificate_pem / serial_number / status / 时间戳）
    ▼
Response: { cert_id, certificate } → user-svc 创建用户记录（存 cert_id + cert_status='active' + cert_issued_at）
    │        └── 失败 → Saga 补偿：调 ca-svc RevokeCertificate（§11.2）
    ▼
返回 cert_id 给浏览器（存 localStorage，无需下载 .crt 文件）
```

**证书有效期：** 用户证书 365 天、CA 根证书 10 年（`not_before` / `not_after`，超期返回 `cert_expired`）。到期或换发：客户在账号设置页重新生成密钥对 → 签发新证 + 旧证置 `revoked(reason=superseded)`。

**换发（补发）与注册同口径，强制 PoP：** 换发同样先 `GET /api/v1/auth/challenge` 取 nonce，提交 `pop_signature = sign(SHA-256(email ‖ new_public_key_pem ‖ nonce))`，由 **user-svc**（非 ca-svc，CA2）GETDEL 单次消耗后验签（U21 ③）。理由：换发会吊销旧证并覆盖签名身份，若不校验私钥持有，会话被盗即可把受害者的签署身份**永久**替换为攻击者密钥；这比会话盗用本身（access 15min / refresh 7d + 复用吊销）危害更大，故换发不得弱于注册。

**ca-svc 存储口径：** 证书权威数据全在 ca-svc MySQL，**MySQL-first、不设证书缓存**（每进程生命周期仅读一次 `ca_root`，缓存无收益）；Redis 仅承载 `ca:crl` 吊销集合。CA 根证书私钥 AES-256-GCM 加密持久化，仅驻留进程内存。列清单与启动加载规则见需求文档 **CA1 / CA7**。

**业务实体 ID 口径（两类）：**

- **内部 ID（跨服务引用）：** `user_id` / `order_id` / `sourcing_id` 等一律应用层生成 UUIDv4，**禁止数据库自增主键作为对外业务 ID**——"先签发后落库"编排、Kafka 事件关联、幂等键构造都依赖 ID 在落库前已存在。
- **面向用户的业务单号：** `order_no`（如 `ORD-20260901-0001`）、`cert_id`（`CERT-` + UUID）等印在单据上的编号可带稳定前缀，与内部 ID 一一映射；`order_no` 的日序号生成器（时区、原子序号、降级路径）见需求文档 **OR18**。
- 表内可另设自增代理主键供 JOIN 使用，对外暴露与跨服务引用一律为内部 UUID。

**注册与签发的原子性：** 先签发证书再写 user 记录；user 记录写入失败则 Saga 补偿吊销证书。若 user-svc 在签发成功后、写记录前崩溃，ca-svc MySQL 中留下孤儿证书——无对应 user 记录即永不被验签路径引用，作为已接受风险残留（§13.17）。

### 5.2 签章流程

```
order-svc → gRPC → ca-svc（合同模块）ContractRender（Go 模板渲染合同 HTML）
    │      无状态渲染器：入参携带 customer_id / order_id + 全部渲染数据，不回查其他服务
    ▼
ca-svc 计算 canonical_text（模板输出的 UTF-8 原文字节，不含 signed_at / IP / 签名等签署时才产生的字段）
    ├── document_hash = SHA-256(canonical_text)（32 字节）
    └── 落库合同（status=generated）——**不发事件**（客户当场签章，无需异步通知）
    ▼
客户端经 order-svc REST：GET /api/v1/orders/{id}/contract
    → 返回 { contract_html, signing_payload（= document_hash，32 字节，hex 编码字符串，需求 CT3 签约数据契约）, document_hash }
    ▼
客户查看合同 → 点击"签章"（必须用户手势触发；弹确认框显示订单号与 document_hash 前 8 字节）
    ├── 浏览器端：crypto.subtle.sign("RSASSA-PKCS1-v1_5", privateKey, signing_payload)
    │      禁止客户端对 HTML / DOM 自行求哈希；签名对象语义见 §5.3 / 需求文档 CA3 ④
    └── POST /api/v1/orders/{id}/contract/signatures { cert_id, document_hash, signature }
              → gateway → order-svc → gRPC → ca-svc（合同模块）
    ▼
ca-svc（合同模块）：
    ├── 重算 SHA-256 与提交的 document_hash 比对 → 不等则拒绝
    │     （InvalidArgument + WARN + 审计 action=sign_contract result=hash_mismatch；不落库、不验签）
    ├── 校验证书归属：cert.user_id == 合同 customer_id
    │     → 不一致则拒绝（PermissionDenied + 审计 action=sign_contract result=cert_owner_mismatch）
    ├── 本地调用 CA 模块 VerifySignature（同进程，§5.3 判定顺序）
    ├── 存储签名数据（服务端计算的 document_hash + 时间戳 + IP）→ 合同 status=signed，内容冻结
    └── 返回 order-svc → 发布 #6（合同已签章，通知绑定销售）
    ▼
浏览器端：jsPDF / window.print() 渲染合同 PDF + 签名可视化叠加（PDF 生成与叠加均在浏览器端完成）
```

**提交链路：** 客户端 → gateway → **order-svc（REST）** → **ca-svc（gRPC）**。ca-svc 不暴露 REST，浏览器不直接调用 ca-svc。

**签章不在下单请求内：** 签章必须用户手势触发且要先看到合同，而 `GET /contract` 又需订单已存在。`PENDING` 语义相应为「**已就绪待签章待付款**」；签章是 `PENDING` 内部的独立请求，**不构成状态转换**（ca-svc 侧合同 `generated` → `signed`，订单状态不变），完成后发布 #6。核销在定金支付成功后由 order-svc 调起。

**合同已签的判据在 order-svc 本地（不在消费热路径上查 ca-svc）：** `POST /orders/{id}/contract/signatures` 成功返回后，order-svc **在同一请求内**写 `orders.contract_signed_at = NOW()`；推进 `CONFIRMED` 的判据即该列 `NOT NULL`，为**本地读，无跨服务 gRPC**（§四）。

- **崩溃自愈：** ca-svc 已签而 order-svc 未落列（进程崩溃）时，客户端以 `order_id` 幂等重试签章端点即可补写——ca-svc 对已签合同返回已签状态、不重复验签，order-svc 收到成功响应即写列。
- **权威源仍为 ca-svc：** `contract_signed_at` 是 order-svc 的本地副本，二者不一致时以 ca-svc 合同 `status` 为准（管理后台可查）；`VoidContract` 成功后 order-svc 同步置空该列。

**幂等口径：** 订单创建以 `Idempotency-Key`（客户端 UUID，随询价车存 localStorage）幂等，**权威判据为 `orders.idempotency_key` UNIQUE**（不引入 Redis 键）；签章以 `order_id` 幂等；支付以 `biz_no` 幂等（§5.4）；核销以 `{order_id}` 幂等。六步编排与幂等重放的实现约束见需求文档 CR1–CR8 / OR16。

**`ContractRenderRequest` 必须携带 `customer_id` 与 `order_id`：** 两者用于合同与订单 / 客户的归属关联（审计与按客户查询合同），**不用于通知路由**——渲染数据里的客户名是展示用字符串，不是可路由的用户 ID。ca-svc 不发布事件，无需解析 `target_user_ids`。

### 5.3 证书吊销与验签判定

吊销仅对未来生效（阻止新签名），历史已签章合同状态不变。

**`VerifySignature` 四段判定顺序（MySQL-first → CRL 纵深防御 → MySQL status 权威 → 有效期与验签）的逐段口径以需求文档 CA3 为权威源。** 三条设计原则保留在此：

- **fail-closed：** MySQL 不可用返回 `Unavailable`，**绝不伪装成 `valid=false`**——基础设施故障与业务否定是两类错误，混在一起会让"库挂了"被当成"签名无效"写进审计。
- **"记录不存在"是业务拒绝而非可用性信号：** 返回 `FailedPrecondition`、不计入熔断、不触发重试——伪造 `cert_id` 连续请求不得据此打开 ca-svc 熔断。
- **Redis CRL 只是纵深防御、永不作为放行依据：** 放行判定永远以 MySQL `status` 为准（第 3 段），Redis 集合为空 / 未重建 / 被篡改均不影响正确性。

**历史签章重验（as-of）：** 管理后台调试验签与纠纷取证按**签约时刻**判定（`verify_at` = 合同 `signed_at`；跳过 CRL 段、`revoked_at ≤ verify_at` 才拒绝）——Redis CRL 无时间维度，"当前已吊销"不代表"签约时已吊销"。段修正与 `revoked_at` 列见需求文档 **CA9**。

**吊销写入：** 先 MySQL `UPDATE status='revoked'`，同事务提交后 `SADD ca:crl`；Redis 写入失败不回滚 MySQL（下一次验签由第 3 段兜底）。审计 `action=revoke_cert`。

**CA 证书操作入口（ca-svc 纯 gRPC）：** 签发与吊销由 user-svc 编排，验签由合同模块本地调用；管理后台的手动操作经 user-svc REST 间接完成。**证书补发不是管理后台功能**——公钥只能来自用户浏览器，补发为**持证用户自助**（客户与供应商两角色均可，端点同口径；客户端入口见 §8.1，供应商 Portal 的 MVP 不提供入口），ca-svc 无 reissue 原语（补发 = 吊销旧证 + 签发新证）。

**签发 / 吊销超时判定：** ca-svc 提供 `GetCertificate`（按 `cert_id` 单证查询，只读）原语，供吊销超时后判定“超时但成功 / 超时但失败”；**签发超时无查询原语**（`cert_id` 尚未产生）——注册失败由客户端重试，可能残留孤儿证书（已接受风险，§5.1）。ca-svc 不提供列表类 RPC（证书列表由 user-svc 冗余字段支撑，§8.2 证书管理）。

### 5.4 模拟支付网关

**调用路径：** 客户端 REST → gateway → order-svc → payment-svc（gRPC）。payment-svc 不直接面对客户端；收银台页面由 gateway SSR 渲染（扮演第三方网关页面）。

**收银台页取数契约（方案级，端点定义见需求 OR19）：** gateway 渲染 `GET /api/v1/cashier/{payment_no}` 时，先经 order-svc REST `GET /api/v1/payments/{payment_no}`（order-svc 内部转 payment-svc `QueryPayment`，按 `payment_no` 查询）取 `amount` / `currency_code` / `expire_at` / `status` / `pay_token` 后注入模板；`pay_token` 由服务端下发用于 `ConfirmPay`（HMAC 挡"绕过收银台直调 ConfirmPay"），**客户端不得自行构造、不得本地缓存为长期凭据**。收银台页本身由 gateway 提供（`webrender`），不落在 order-svc。

**gRPC 接口与支付宝模板的对应**（入参 / 返回 / 逐条约束见需求文档 PAY2–PAY12）：

| gRPC | 对应支付宝 | 要点 |
|------|-----------|------|
| `CreatePayment` | `alipay.trade.page.pay` | 受理下单，返回 `pay_token`（HMAC 验签，挡"绕过收银台直调 `ConfirmPay`"） |
| `ConfirmPay` | 收银台付款 | 模拟 90% 成功 / 10% 失败；成功发布 `payment.succeeded` |
| `QueryPayment` | `alipay.trade.query` | 查单；**惰性关单在此触发**（不设专用定时器） |
| `ClosePayment` | `alipay.trade.close` | **CAS 关单**，`SUCCESS` 不得被覆盖（§四） |
| `Refund` | `alipay.trade.refund` | 同步返回；取消类退款用确定性 `refund_no`（PAY7） |

**支付单状态机（5 态）：** `INIT` → `SUCCESS` / `FAILED`（非终态，可重试）/ `CLOSED` / `REFUNDED`；重开规则（`seq+1`、同单上限 5 张）、幂等键作用域与五段处理顺序见需求文档 **PAY16 / PAY17 / PAY5**。

**幂等与重开的分工（不可混为一谈）：** `biz_no = {order_id}-{payment_type}-{seq}` 是**调用方幂等键**——同一 `biz_no` 无论重放多少次都只对应一张支付单，payment-svc 命中历史即返回原结果、**绝不派生第二张单**；"重开"是**换一个新 `biz_no`**（`seq+1`）的新请求，由 **order-svc** 依据本地支付单台账（§七）递增 `seq` 后发起，payment-svc 只负责校验上一张单确已终结（`FAILED` / `CLOSED` / `REFUNDED`）与累计上限。**唯一有效单约束：重开落新单后，旧 `INIT` / `FAILED` 单即失去扣款资格——`ConfirmPay` 仅对同 (`order_id`, `payment_type`) 最大 `seq` 的单执行扣款，旧单返回 `FailedPrecondition`**；order-svc 的查单 / 取消编排须遍历该类型全部台账行，任一 `SUCCESS` 行都须纳入退款判定，不得只看最大 seq。若把"同一 `biz_no` 重放"也解释为重开，幂等键即失效（一次网络重试就会多出一张支付单）。

**金额与币种：** MVP 单币种 USD（`currency_code` 落库透传、不做汇率转换）；`DECIMAL(12,2)` 四舍五入到分；定金 30%、尾款 = 总额 − 定金（减法消除舍入差额）。金额链锚点与逐项公式见 **GC26 / PAY18 / PR20**。

**事件是加速器，查单是裁决：** `payment.succeeded` 直接发布（payment-svc 不入 Outbox），丢失或延迟由 order-svc 在查单路径上幂等补推（乐观锁拒绝重复推进）——与支付宝"异步通知可能丢、商户以查单 / 对账为准"同构。前端收银台与订单页轮询查单拿终态（**PAY11 ②**）。


---

## 六、在线询盘（客户 - 销售 WebSocket 通信）

### 6.1 连接认证

WebSocket 升级请求在 HTTP 握手阶段携带 JWT access token 作为查询参数：

```
GET /ws/chat?token=eyJhbG... HTTP/1.1
Upgrade: websocket
```

notify-svc 在握手阶段用与 gateway 相同的 `pkg/jwtx` 验签，提取 `user_id` 与 `role`，拒绝无效 token 的连接；同时校验 `user:revoked_at:{user_id}`（`token.iat <= revoked_at`，含同一秒、fail-closed 从严，与 M4 / GC37 同口径 → 拒绝，§13.5）。客户端 JS 从**内存**取 access token 拼接 URL（页面刷新后内存为空，须先以 refresh token 续期再建连，见**前端需求文档** FW6 / FW8）。

**URL scheme：** 生产（Ingress 终止 TLS）`wss://<host>/ws/chat?token=...`；本地开发 `ws://localhost:8089/ws/chat?token=...`（notify-svc 直连 8089，不经 gateway）。Ingress 必须单列 `/ws/chat` 路由指向 `notify-svc:8089`。

**Token 入 URL 的强制缓解措施：**

1. notify-svc 的 HTTP 访问日志必须脱敏——记录升级请求时剥离 `token` 查询参数，只记 `user_id` 与连接结果；
2. Filebeat 采集规则对 `/ws/chat*` 路径剥离 query string，ES 中不出现原始 URL；
3. Ingress 访问日志同样关闭 query string 记录；
4. access token 有效期 15min（§13.5）；
5. **浏览器历史与 Referer**：客户端不得把带 `token` 的 URL 写入 `history` / 本地持久化（建连后即以 `history.replaceState` 清掉查询参数，或干脆用 `fetch` + 内存变量拼装、不落 URL 栈）；页面侧由 `Referrer-Policy: strict-origin-when-cross-origin`（§13.16）限制 Referer 外泄。

**共享对称密钥的强制对冲措施：**

1. 密钥仅经 Secret / `.env` 注入，禁止硬编码、禁止进仓库（§13.9）；
2. 内部 gRPC 调用方**声明**（非密码学认证，见 §13.17 的命名口径）：各 gRPC server 配置 `grpcx.ServiceAuthInterceptor` 调用方白名单（ca-svc 仅放行 `order-svc`（合同）与 `user-svc`（证书）；payment-svc 仅放行 `order-svc` 与 `gateway`（Dashboard））；
3. **业务服务端使用 `pkg/jwtx` 自行验签 JWT 取 `user_id` / `role`，作为面向终端用户端点 `RequireRole` 鉴权的唯一依据**（内部调用的 JWT 透传 / 豁免边界见 §13.17）；gateway 注入的 `X-User-Id` / `X-User-Role` 仅用于日志与链路标注，不参与鉴权。

### 6.2 消息路由

```
客户点击"联系销售"
    ▼
notify-svc 建立 WebSocket 连接（JWT 已认证）
    ├── 握手时 gRPC 调 user-svc 取客户绑定的 sales_id，缓存到连接上下文（不做持续同步）
    ├── 会话元数据（参与者 / 最后消息 / 各方已读位点）落 MongoDB，销售端在会话列表与会话未读数中即时可见
    │     （**不单设「会话建立」WS 帧**——客户建连后必然紧随首条消息，#1 已经 WS 直达销售，独立帧无信息增量）
    └── 建立一对一询盘会话（售前询盘与售后共用同一会话）
    ▼
双向实时通信
├── 客户发消息 → 先落 MongoDB 聊天记录（服务端分配 seq）→ 经 Redis Pub/Sub 广播 → 销售端
├── 销售回复 → 同上反向
└── 客户点「把选品清单发给销售」→ 客户端将询价车快照作为**一条普通 IM 消息**（`kind=product_list`）发出
      → 同样落库 + 广播，即 #1
      （不是 order-svc 发布的系统卡片，订单侧无任何业务对象；
        payload = 品类 / 数量 / 前端计算总价，**纯展示数据**，
        服务端不采信其中价格，也不可据此下单——下单走询价车 → `POST /api/v1/orders`）
```

### 6.3 多副本路由

多副本部署时客户与销售可能连接不同 notify-svc 实例，采用 **Redis Pub/Sub** 作为消息底板：每个实例订阅全局频道，收到消息后检查目标用户是否在本实例连接表中，命中则本地推送。

```
实例 A（客户连接）──→ Redis Pub/Sub ──→ 实例 B（销售连接）
```

| 机制 | 说明 |
|------|------|
| 心跳 | 服务端每 30s 发 ping 帧，客户端 pong 响应；60s 无响应断开 |
| 断线重连 | 客户端指数退避（1s/2s/4s/8s…上限 30s） |
| 连接上限 | 单实例最大连接数由配置限制，超限返回 503 |
| 多设备登录 | 同一用户允许多设备登录，所有活跃连接均收到推送 |
| 供应商连接 | 使用相同 JWT 认证机制（`/ws/chat?token=...`），按 `role=supplier` 区分路由；竞价类事件（#8 / #10 / #33）按 `target_user_ids` 过滤，notify-svc 不反向查询 |

### 6.4 持久层：先落库再推送与离线补投

**先落库再推送（不可颠倒）：** 聊天消息一律先写 MongoDB 再经 Redis Pub/Sub 广播；站内通知一律先写 inbox 再推 WS / 发邮件。推送失败（目标用户离线、实例崩溃、邮件退信）**不影响消息可达性**——对方重连时经补投取得，或下次打开消息中心看到全量历史。

**离线补投（WS 重连）：** 客户端重连时携带 `last_seq`（本地已收到的最大会话序号），notify-svc 按 `conversation_id` + `seq > last_seq` 从 MongoDB 补投增量，**补投完成后才开始转发实时消息**（避免乱序）。`seq` 由服务端落库时按会话单调递增分配，客户端不得自行编号。单次上限与原子分配的实现约束见需求文档 N24 / N27。

**会话元数据（第三类集合，与聊天记录 / inbox 并列）：** 会话本体（参与者 `customer_id` + `sales_id`、最后消息摘要与时间、`last_seq`、**各参与者的已读位点 `last_read_seq`**）独立成集合，支撑会话列表排序与**会话维度未读数**（`seq > last_read_seq`）。会话未读数与 inbox 未读数是两套计数、两个端点，不得合并；已读位点须有显式上报入口（否则会话红点无法清零）。字段与端点见需求文档 N42 / N36。

**活连接也要能自愈（订阅断连场景）：** Redis Pub/Sub 无持久化——实例与 Redis 的订阅连接闪断期间发布的消息不会补发，而该实例上的客户端 WS 仍健康、不会触发重连，"重连补投"永不发生，消息对活连接用户静默丢失。故补投不能只挂在"WS 重连"上：客户端每收到一条消息即校验 `seq` 连续性，发现跳号就主动补拉增量（补拉期间缓存实时消息，补完按序回放）。消息已先落 MongoDB，任意时刻都能补。后续可评估改用 Redis Streams（消费者组 + 至少一次投递）替代 Pub/Sub。

**聊天记录集合（与会话元数据、inbox 为三套独立集合）：**

| 字段 | 口径 |
|------|------|
| `conversation_id` | 客户 ↔ 绑定销售一对一会话（售前询盘与售后共用） |
| `seq` | 会话内单调递增，服务端 `findAndModify` 原子分配，**客户端不得自行编号** |
| `kind` | `text`（默认）/ `product_list`（选品清单卡片）。**仅影响客户端渲染，服务端不做业务解析** |
| `payload` | `kind=text` 为正文；`kind=product_list` 为 `{items:[{product_id, name, spec, qty, snapshot_price}], total, currency_code, sent_at}`——**纯展示数据**，服务端不采信其中价格、不校验 `product_id` 存在性、**不创建任何业务对象**（下单仍走询价车 → `POST /api/v1/orders`，§3.2） |
| 幂等 | 客户端为每条消息携 `client_msg_id`，`{conversation_id, client_msg_id}` 唯一索引，WS 重发不产生重复消息 |

选品清单卡片**不经 Kafka、不经 order-svc**：它就是一条普通 IM 消息，走与客户手打消息完全相同的落库 + Pub/Sub 广播路径（§6.2）。它是销售端「客户想买什么、多少钱」的唯一询盘锚点，但**不建任何服务端对象**。

**IM 输出的 XSS 硬约束（入库保留原文 + 渲染端转义；notify-svc 的例外登记见需求 GC38）：** ① notify-svc 的输出（**Pub/Sub 广播帧**、**历史消息接口（`GET /conversations/{id}/messages`）**与 inbox 接口）**不做服务端出库过滤**——聊天记录入库保留原文、出库原样下发（与既有口径不同：这些输出是 JSON 而非 HTML，不存在可复用的「SSR 过滤器」，对纯文本做 HTML 转义或标签剥离反而会改写用户原文；2026-11-24 裁决，需求 GC38 登记例外），防线落在渲染端——SSR 页面经 `html/template` 自动转义，手写 JS 一律 `textContent`（见 ③）；② `kind=product_list` 卡片字段（`name` / `spec` 等由客户端组包）服务端做**长度上限 + 字符白名单校验**（此为安全校验，与"不采信价格、不校验 `product_id` 存在性"的业务口径不冲突）；③ 客户端渲染聊天内容一律用 `textContent`，**禁止 `innerHTML` 拼接**（手写原生 JS，不在 HTMX / Alpine.js 自动转义范围内，具体实现约束下沉前端需求文档）。

**站内消息 inbox（与聊天记录、会话元数据为三套独立集合）：**

| 项 | 口径 |
|------|------|
| 写入 | notify-svc 消费 Kafka 事件后，按接收方逐人写一行（写扩散），再按矩阵推 WS / 发邮件 |
| 幂等 | `{event_id, target_user_id}` 唯一索引，Kafka 重复消费不产生重复站内消息 |
| 已读 | 支持单条已读与全部已读；未读数 = `read=false` 计数 |
| 索引 | `{user_id, read, created_at}` 复合索引，支撑未读数与列表分页 |
| 分页 | 游标分页（`created_at` + `_id`），**不使用 `skip`** |
| 保留 | TTL 180 天（聊天记录同 180 天），由 MongoDB TTL 索引自动清理 |

> notify-svc 的 REST 端点定义见需求文档「REST 端点总表」，本节不重复。

---

## 七、关键事件 & 通知矩阵

**事件 Payload 目标字段（双轨制，二选一，由发布方在发布前填好）：**

| 字段 | 用途 | 适用通知 | 解析方 |
|------|------|----------|--------|
| `target_user_ids` | 具体用户 ID 列表 | 能确定到个人的通知（客户本人、绑定销售、中标供应商、驻场监造、供应商本人；**发布方自身即用户数据权威源时的角色组亦走本轨**——如 #31 由 user-svc 本地解析全部 admin / senior_admin） | 发布方（从自身订单 / 业务记录 / 本地用户表取得） |
| `target_roles` | 角色名列表 | 目标是角色组、且发布方无用户数据的通知（仅 #22） | **notify-svc**（经 user-svc gRPC `ListUserIDsByRole` 解析为 user_id 列表） |

`target_roles` 解析边界：**禁止**查询业务实体关联，**允许**查询静态角色成员目录。服务间字段同步事件的消息体由发布方携带最新字段值，消费方直接更新本地副本、不做回查（例外：订单冗余名称为下单时快照，不回写，见 SE5）。

**订单人员字段（`target_user_ids` 轨的前提）：** 目标为绑定销售的有 #1/#4/#6/#10/#12/#13/#17/#19/#30（#10 由 sourcing-svc 经 `order.confirmed` 携带的 `sales_id` 解析）；目标为驻场监造的有 #11/#17；目标为选定供应商的有 #10/#11/#17/#19/#30。orders 表必须含：

| 字段 | 说明 | 赋值时机 |
|------|------|----------|
| `sales_id` | 绑定销售 | **确认订单（创建 `PENDING`）时**写入，数据源为 user-svc 的客户绑定关系（创建请求只读校验阶段经 gRPC `GetUser` 获取，§3.2） |
| `supplier_id` | 选定供应商 | 消费 `sourcing.supplier.selected` 正常推进至 SUPPLIER_SELECTED 时写入；订单已 CANCELLED 时仅补写选定历史、不改变取消状态 |
| `inspector_id` | 驻场监造 | `CONFIRMED` / `SOURCING` / `SOURCING_REVIEW` / `SUPPLIER_SELECTED` / `IN_PRODUCTION` 五态可由管理 / 高级管理指派，可为空；生产开始前必须已指派 |

`supplier_id` / `inspector_id` 为订单的"当前负责人"引用（人员更换时可更新）；`sales_id` 是下单时的销售路由快照，**不随客户换绑（U17）回写**，与 `customer_name` / `sales_name` 的一次性快照同口径。`inspector_id` 未指派则不推送该类通知；`supplier_id` 同时是供应商 Portal 过滤订单数据的依据。

**`orders` 表三个专用列：** `idempotency_key`（VARCHAR(36) **UNIQUE**，客户端 `Idempotency-Key`，§11.3）、`prepared_at`（DATETIME **NULL**，合同与定金支付单就绪时间戳，§四）、`contract_signed_at`（DATETIME **NULL**，合同签章时间戳，§5.2）。三列共同承接下单前置准备的可重试职责，**不为此新增任何表**。

**下单一次性快照列：** `customer_name` / `sales_name` / **`delivery_address`**（合同抬头与收货地址，下单请求提交、随订单落库，合同渲染的唯一数据源，§5.2 CT2）——快照口径与人员引用相反，改名 / 改址均不回写历史订单。

**供应商交期（`supplier_lead_days`）：** 中标报价的交期随 `sourcing.supplier.selected` 过河、与 `supplier_id` 同事务写入 orders——供应商侧"交期"（采购单详情、订单视图）与销售 / 管理的出运参考都读本地列，**不为此回查 sourcing-svc**（跨服务查询策略：能冗余就别调）。

**支付单引用：** order-svc 须本地留存每张支付单的 `payment_type` / `seq` / `biz_no` / `payment_no`（台账列或子表，见需求 O1）——查单兜底推进（§5.4「查单是裁决」）与失败重开（`seq+1`）都要求 order-svc 能定位"该订单该类型的最新支付单"，而 payment-svc 只提供按 `biz_no` / `payment_no` 的查询原语。**`seq` 由 order-svc 递增并写入 `biz_no`**，payment-svc 只按 `biz_no` 幂等（同一 `biz_no` 永不新建第二张单，重开必须是新 `biz_no`）。

通知事件的 Kafka `event_type` 采用 dot.case（如 `order.confirmed`、`sourcing.supplier.selected`、`order.qc.recorded`）。

### 通知矩阵（19 条）

通道列口径：**inbox** = 站内消息（MongoDB，全量通知的事实源）；**WS** = WebSocket 实时推送；**邮件** = SMTP。三者非互斥，`✓` 表示该通道参与。

| # | 事件 | 业务触发方 | 发布服务 | 通知对象 | inbox | WS | 邮件 |
|---|------|-----------|----------|----------|:---:|:--:|:---:|
| 1 | 在线询盘消息（售前询盘与售后统一入口，含客户发送的选品清单卡片） | 客户 / 销售 | notify-svc（WS 直传 + 聊天记录落库）；**订单侧不参与**（无对应 Kafka 事件） | 对方（客户 ↔ 绑定销售） | —（聊天记录） | ✓ | — |
| 4 | 定金支付成功 | 客户 | order-svc | 绑定销售 | ✓ | — | — |
| 6 | 合同已签章 | 客户 | order-svc | 绑定销售 | ✓ | — | — |
| 7 | 采购需求已发布 | 系统 | sourcing-svc | 匹配供应商 | ✓ | — | ✓ |
| 8 | 报价即将截止 | 系统（leader 定时器） | sourcing-svc | 未报价供应商 | ✓ | ✓ | — |
| 10 | 供应商已选定 | 高级管理（选定动作） | sourcing-svc | 中标者 +（邀约快照全集 − 中标者，含受邀未报价者）+ 非空绑定销售；manual 未受邀中标者也必入接收集，完整公式见 S16 | ✓ | ✓ | — |
| 11 | 生产单已下发 | 驻场监造（生产开始确认） | order-svc | 供应商 + 驻场监造 | ✓ | — | — |
| 12 | 生产进度更新 | 驻场监造 | order-svc | 绑定销售 | ✓ | — | — |
| 13 | 质检结果（通过 / 不通过，payload 携 `result`） | 驻场监造 | order-svc | 绑定销售 | ✓ | — | — |
| 16 | 提单已生成（电子提单） | 销售（出运登记） | order-svc | 客户 | ✓ | — | ✓（含提单附件） |
| 17 | 订单已出运 | 系统 | order-svc | 客户 + 绑定销售 + 供应商 + 驻场监造 | ✓ | — | ✓ |
| 19 | 订单完成（尾款支付成功即完结） | 系统 | order-svc | 客户 + 绑定销售 + 供应商 | ✓ | — | — |
| 22 | 待选定供应商 | 系统（报价截止 + 排序完成 / 不足 3 家不排序） | sourcing-svc | 高级管理（`target_roles=["senior_admin"]`） | ✓ | ✓ | — |
| 25 | 优惠券到期提醒 | 系统 | product-svc（优惠券模块） | 客户 | ✓ | — | ✓ |
| 26 | 新优惠券发放 | 系统 / 管理 / 销售（定向） | product-svc（优惠券模块） | 客户 | ✓ | — | ✓ |
| 30 | 订单已取消 | 系统 / 客户 | order-svc | 客户 + 绑定销售 +（`supplier_id` 非空时）选定供应商 | ✓ | — | ✓ |
| 31 | 供应商注册待审核（`user.supplier_registration.submitted`） | 供应商（自助注册） | user-svc | 全部管理 + 高级管理（`target_user_ids`，发布方本地解析） | ✓ | — | — |
| 32 | 供应商审核结果（`user.supplier_review.completed`，payload 携 `result=approved\|rejected`） | 管理 / 高级管理（审核动作） | user-svc | 供应商本人 | ✓ | — | — |
| 33 | 竞价中止 | 系统（消费 `order.cancelled`） | sourcing-svc | OPEN / UNDER_REVIEW 段 = 全部已报价供应商去重；SUPPLIER_SELECTED 段 = 原中标者（含无报价 manual 中标者）；两段均不含绑定销售，完整公式见 S17 | ✓ | ✓ | — |

**矩阵说明 — 通道分层：**

- **inbox 先行，推送后置：** 除 #1 外的全部 18 条通知**必须先写 MongoDB inbox 再推 WS / 发邮件**。推送失败、用户离线、邮件退信均不影响可达性。WS 只是「让红点亮得更快」的加速器，不是投递保障。
- **WS 收窄判据：** 仅当「接收方需立即行动或立即停止行动」时才走 WS。据此保留 5 条——#1（双向 IM）、#8（供应商须在 deadline 前提交）、#10（中标方安排生产 / 未中标方停止投入）、#22（高级管理执行选定）、#33（已报价供应商停止报价）。其余低频，inbox + 邮件 + 轮询足够，不再维护 WS 帧类型。
- **未读数轮询不可移除：** 客户端每 30–60s 轮询未读数（轻量 count）；WS 在线时可由服务端推 count 增量降低频率，但轮询是断连期间的兜底。
- **离线补投：** WS 重连时客户端携带 `last_seq`，notify-svc 从 MongoDB 补投增量（§6.4）。这是 inbox / 聊天记录与 WS 的连接点，也是两者不能二选一的原因。

**各条目口径（只列易错点，其余见对应流程章节）：**

- **#4 定金支付成功：** 仅通知后台角色，不推送付款客户本人（客户在收银台 / 订单页轮询 `QueryPayment` 获得即时确认）；`payment-events` 由 order-svc 消费以推进状态，notify-svc 不消费该 topic，#4 由 order-svc 转发布。
- **#19 订单完成：** 尾款支付成功与订单完成是**同一时刻**（SE10），故合并为一条、接收方取并集；客户收到的是「订单完成」里程碑语义，不是「支付成功」回执。
- **#16 提单已生成：** payload 携 `bl_object_key` 与 `bl_download_url`（`S3_PUBLIC_ENDPOINT` 签发的 **24h** 预签名 GET，另携 `url_expires_at` 供 notify-svc 判超时——时效放宽以覆盖消费延迟与邮件重试窗口，需求 FF8 / N20），notify-svc 直接下载作邮件附件、不持有 S3 凭据；邮件与 inbox **均附「到订单详情页重新获取下载链接」指引**（URL 24h 过期，inbox 长期留存，不得当持久可用链接）。（其余消费方亦会收到该 URL，属持票人凭证的内网暴露面，已登记为接受风险，见 §13.17）
- **ca-svc 不发布任何事件：** 合同生成是确认订单请求内的一环，客户当场签章，无需异步通知；ca-svc 不接 Kafka，签章后由 order-svc 发布 #6 通知绑定销售。
- **#31 / #32 供应商注册审核：** 两条均**仅 inbox**（不新增 WS 帧、不发邮件）——管理侧另有"待审核列表"入口，供应商侧下次登录即见 inbox；接收方均由 **user-svc 作为发布方**在本地解析（#31 = 全部 admin / senior_admin，#32 = 供应商本人），**不占用 `target_roles` 轨**（避免 notify-svc 为审核链路反向查用户）。审核结果亦是"被拒供应商后续由管理员启用"时的告知通道（`result=approved`）。

**编号约定：** 服务间事件编号采用 **SE 前缀**（避免与需求文档 sourcing 章节的 S 编号混淆）；矩阵与服务间事件的编号均**非连续**，未列出的编号不使用。

### 服务间事件（非通知类）

| # | 事件 | Topic | 发布方 | 消费方 | 用途 |
|---|------|-------|--------|--------|------|
| SE1 | `order.confirmed` | order-events | order-svc | sourcing-svc | 自动生成采购寻源单 |
| SE2 | `sourcing.review.started` | sourcing-events | sourcing-svc | order-svc（+ notify-svc 以独立 consumer group 推 #22） | 推进订单至 SOURCING_REVIEW |
| SE3 | `sourcing.supplier.selected` | sourcing-events | sourcing-svc | order-svc（+ notify-svc 推 #10） | 携 `selected_at`；正常推进订单至 SUPPLIER_SELECTED，订单已 CANCELLED 时仅补选定历史、不改变取消状态 |
| SE5 | `user.name.changed` | user-events | user-svc | —（不消费） | 用户改名审计账；订单冗余 `customer_name` / `sales_name` 为下单快照，不回写 |
| SE6 | `user.supplier_tag.changed` | user-events | user-svc | sourcing-svc | 供应商能力标签副本单行增量同步（单供应商标签全量替换由 SE9 的 `full_snapshot=true` 触发；变更仅对新寻源生效） |
| SE7 | `order.completed` | order-events | order-svc | product-svc（行为发券，+ notify-svc 推 #19） | 行为优惠券发放；与 #19 为同一事件、两个 consumer group |
| SE8 | `order.cancelled` | order-events | order-svc | sourcing-svc（中止竞价 → #33；**无对应寻源单（如 PENDING 取消）→ 幂等忽略**） | 中止进行中的竞价流程（#30 走 SE13，不消费本事件） |
| SE13 | `order.cancelled.notified` | order-events | order-svc | notify-svc（#30） | 订单已取消通知；全取消区间统一路径（§四 #30 投递口径） |
| SE9 | `user.supplier.changed` | user-events | user-svc | sourcing-svc | 逐供应商同步主数据；`full_snapshot=true` 时在同事务替换该供应商全部能力标签，不影响其他供应商（`{supplier_id, name, status, tags[], full_snapshot}`） |
| SE10 | `payment.succeeded` | payment-events | payment-svc | order-svc | 推进 PENDING → CONFIRMED / SHIPPED → COMPLETED |
| SE11 | `payment.closed` | payment-events | payment-svc | order-svc | 关单结果；**订单状态不变（定金单保持 PENDING、尾款单保持 SHIPPED）**，可重开支付单 |
| SE12 | `payment.refunded` | payment-events | payment-svc | order-svc | 退款结果（审计与对账，无状态推进） |

**副本一致性兜底：** user-svc 每日 00:00（Redis leader 选举）发布一轮逐供应商 `full_snapshot=true` 的 `user.supplier.changed`，每个供应商一条；sourcing-svc 主数据按 `supplier_id` upsert，并在同一事务内以该事件 `tags[]` 替换对应供应商全部能力标签（含无标签供应商），不清空其他供应商，修正 SE6 / SE9 丢失导致的不一致。sourcing-svc 的 manual 指定只从本地副本中 `status=active` 的供应商选择，保持无同步 gRPC 依赖。

---

## 八、前端页面规划

三个 Web 端均为 Go 模板 SSR：HTMX 负责局部交互，Alpine.js 负责客户端 UI 状态，Tailwind CSS 统一样式，vendor 脚本自托管（§1.3）。页面间不刷新（`hx-boost`）。

> **Flutter 备注（二期，非 MVP 交付项）：** 管理后台与供应商 Portal 后期可迁移 Flutter（iOS / Android / Windows，可扩展鸿蒙；Web 版保留备用）。三端共用同一套 REST API（`/api/v1/`），gateway 按 `Accept` / `HX-Request` 分流——Web 返回 HTML、Flutter 返回 JSON（§13.16），**服务层零改动**；迁移代价只在前端：`web/admin/` 与 `web/supplier/` 由 Flutter 工程替代，`web/client/` 保留。若 Flutter 接入或 web 模板文件 > 50 个，可将 SSR 渲染从 gateway 解耦为独立 **web-svc**，gateway 回归纯网关（§9 目录树已按此隔离 `webrender` 内部代码）。

### 8.1 客户 Web（完整产品形态）

| 页面 | 功能 | 调用的微服务 |
|------|------|-------------|
| 首页 | 产品推荐、优惠券展示、公告 | product-svc（产品 + 优惠券模块） |
| 产品列表 | 分类筛选、搜索、区域价格 | product-svc |
| 产品详情 | 图文 + 直接下单入口 | product-svc |
| 在线询盘 | WebSocket 实时聊天（嵌入各页面；售前询盘与售后统一入口，含客户发送的选品清单卡片消息与历史漫游） | notify-svc（WebSocket + 聊天记录） |
| 询价车 | 选品管理、数量调整、**前端实时计算总价**、优惠券选择、「把选品清单发给销售」、确认订单入口；**Alpine.js + `localStorage` 客户端存储，不落服务端** | product-svc（区域价格 + 优惠券模块）、notify-svc（选品清单卡片走 WS）、order-svc（确认订单） |
| 下单 / 确认 | 询价车勾选商品与数量 + **选择质量等级（6 值，缺省 SGS；切换后价格按新等级重算，比对失败即展示新旧价对比）** → 确认订单：一次性幂等创建 `PENDING` 订单（携 `Idempotency-Key`）→ 跳转签章与收银台 | order-svc |
| 合同签章 | 查看合同 HTML、Web Crypto API 签章、浏览器端 PDF 渲染 | order-svc（内部转 ca-svc gRPC） |
| **收银台** | gateway SSR 渲染的模拟第三方支付页：展示金额与到期时间、确认付款、轮询查单、超时 / 失败提示与重试 | order-svc（转 payment-svc gRPC） |
| **订单验收与尾款支付** | 确认验收 → 创建尾款支付单 → 跳转收银台 | order-svc（转 payment-svc gRPC） |
| 我的订单 | 订单列表、状态时间线、支付状态 | order-svc |
| 订单详情 | 完整状态追踪、物流节点、提单下载（按需重签预签名 URL）、取消订单 | order-svc |
| 消息中心 | 站内消息 inbox 列表（游标分页）、单条 / 全部已读、未读数红点（30–60s 轮询） | notify-svc |
| 账号设置 | 改密、姓名修改（仅本人）、**证书补发与密钥对重新生成**（§5.1） | user-svc（转 ca-svc gRPC） |

### 8.2 管理后台 Web（功能优先）

| 页面 | 功能 | 使用角色 |
|------|------|----------|
| Dashboard | 订单统计、销售额、各状态数量（gateway gRPC 聚合） | 全部（按权限） |
| 询盘会话 | 会话列表（按客户 / 最后消息时间排序）、在线询盘、发放优惠券；**无独立询盘单列表**（订单侧无询盘对象） | 销售 |
| 订单管理 | 列表 / 详情、状态推进、**指派驻场监造**、**出运登记（船名 / 航次 / 柜号 / ETD + 生成提单 PDF）** | 销售 / 驻场监造 / 管理 / 高级管理 |
| 进度更新 | 更新生产进度、上报工序完成情况 | 驻场监造 |
| 质检录入 | 录入质检结果、上传质检报告 | 驻场监造 |
| 采购寻源 | 查看寻源进度与报价 / Top 3、**选定供应商**（有效报价 ≥ 3 家从 Top 3 内指定；< 3 家从供应商名录指定）。寻源单由 `order.confirmed` 自动生成，**无手动发布入口** | 销售（**只读**）/ 高级管理（选定）/ 管理（查看） |
| 产品管理 | CRUD、区域定价、媒体管理 | 管理 |
| 客户管理 | 客户列表、详情、订单历史（销售仅见本人名下）、销售绑定（仅管理） | 销售 / 管理 |
| 供应商管理 | **注册审核（待审核列表 → 详情 → 通过 / 拒绝〔原因必填〕，无账号创建入口）**、基础信息编辑、禁用 / 启用、能力标签维护（审核通过后）：品类下拉取自 product-svc 材质列表（**固定 5 值，分类仅 L1 单层**）+ 质量标准 6 值枚举下拉（§3.3） | 管理 / 高级管理 |
| 优惠券管理 | 模板创建（折扣率 / 品类 / 花色 / 最小数量 / 客户 / 区域）/ 发放 / 统计（折扣率上限与配额即治理边界） | 管理 / 高级管理 |
| 用户管理 | 员工账号管理、角色分配 | 高级管理 |
| 审计日志 | 关键操作日志查询（gateway 代理 Elasticsearch，参数白名单，§13.12） | 高级管理 |
| **待人工处理** | Saga 补偿失败列表、支付重开超限列表、Outbox 死信重放、`SHIPPED` 长期滞留订单（人工催收 / 标记完结）（§11.2 / §11.5 / §5.4） | 高级管理 |
| 证书管理 | 证书列表（数据源为 user-svc users 表冗余字段；客户与供应商均持证）、吊销、调试验签；**无补发按钮**（公钥只能来自用户浏览器，补发为持证用户自助，见 §8.1 账号设置） | 管理 / 高级管理 |
| 通知中心 | Header 未读角标（30–60s 轮询）+ 通知列表（游标分页）；WS 实时仅 #8 / #10 / #22 / #33 | 全部内部角色 |

### 8.3 供应商 Web Portal（功能优先）

| 页面 | 功能 |
|------|------|
| **注册 / 待审核提示** | 公开自助注册（复用客户注册表单与流程，角色固定供应商）→ 成功页提示「已提交，待管理员审核」；**不进登录态、无首登强制改密**（自设密码） |
| 登录 / 改密 | 审核通过后方可登录（待审核态登录返「审核中」提示，不判为密码错）；供应商可改密码 / 姓名（仅本人） |
| Dashboard | 待报价数、中标数、进行中订单数（gateway SSR 渲染时 errgroup 并行调 sourcing-svc / order-svc **REST**，按当前供应商 ID 过滤；单服务失败显示"—"不阻塞页面） |
| 竞价单 | 待报价列表 + 填写报价 / 交期 |
| 竞价记录 | 历史报价记录（含中标 / 未中标） |
| 采购单 | 已中标的采购单列表 + 详情 |
| 消息 | 接收竞价 / 排产 / 出货 / 审核结果通知（只读） |

Portal 不含能力标签维护页面（标签由管理员在 §8.2 审核通过后维护，注册不采集），亦不含证书补发入口（供应商不参与合同签章，§5.2；后端端点对两角色同口径）。

---

## 九、项目结构（Monorepo）

单仓库多模块，Go workspace（`go.work`：`use ./services/* ./pkg`）统一编排。**完整目录树与布局约束见需求文档 §八（ST1–ST7）。**

| 顶层目录 | 模块边界 |
|----------|----------|
| `services/` | 8 个微服务，各自独立 `go.mod`；标准布局 `cmd/` + `internal/` + `migrations/` + `Dockerfile`（gateway 无 `migrations/`）。`internal/` 不得跨服务引用，共用代码一律下沉 `pkg/` |
| `web/` | 三个 Web 端的 Go 模板（`client/` 完整形态、`admin/` 与 `supplier/` 功能优先）+ `vendor/` 自托管脚本，由 gateway embed |
| `proto/` | 集中式 Protobuf 定义，buf 管理 lint 与 breaking change；`gen/go/` 产出不入库 |
| `pkg/` | 公共 Go module（独立 `go.mod`，经 `go.work` 引用），12 个子包，职责见需求文档 §三 |
| `configs/` `scripts/` | 基础设施配置与初始化脚本（数据库 / Kafka topic / MongoDB / RustFS） |
| `helm/` | 单 Chart，环境区分 values（dev / staging / prod） |
| `docs/` | gRPC 文档产出、需求与实施计划 |

**合并模块以子目录承载，不新建服务目录：** `ca-svc/internal/{certificate,contract}/` 共用 `:8086` 与 `ca_db`；`product-svc/internal/coupon/` 与产品共用 `:8082` 与 `product_db`。`gateway/internal/webrender/` 内部代码隔离，便于后续拆为独立 web-svc（§八 Flutter 备注）。

---


## 十一、分布式事务与最终一致性

### 11.1 策略概述

跨服务操作（下单 → 券核验 → 签章 → 支付受理 →（异步）核销）采用 **Kafka 事件驱动 + 补偿** 实现最终一致性，不使用分布式事务（2PC）。

### 11.2 核心模式

**Outbox 模式：** order-svc / user-svc / sourcing-svc 三个服务在本地事务中同写业务数据与待发布事件，独立 worker 投递 Kafka；多副本并发用 `claimTTL=5min` 的**原子条件 UPDATE 认领**，**不依赖 leader 选举**。同一 `aggregate_id` 只允许 `(created_at,id)` 最早的未发布行被认领；前序行在退避、认领 TTL 或重试期间后续行不得越过，前序发布或移入死信删除后才放行，从而与聚合根分区键共同保证正常发布顺序。表列、聚合顺序护栏、重试退避、死信、链路传播与已发布行清理见需求文档 **OB1–OB10 / GC15**。

**卡单扫描（order-svc）：** 定时扫描未推进订单并上报 `order_stuck_count`，四档阈值为 `PENDING` 48h / `SOURCING` = 报价窗口 + 24h / `SOURCING_REVIEW` 24h / `SHIPPED` 30d；leader 选举与触发条件见需求文档 **EV8 / EV9**。两条阈值理由保留在此：

- **`SOURCING` 阈值必须严格大于报价窗口（默认 72h + 24h）**——同值会让"报价刚截止、排序定时器尚未执行"的正常订单恰好踩线告警，产生常态化误报。
- **`SHIPPED` 无自动出口**（不可取消、依赖客户验收 + 尾款）——只上报 + 告警 + 转人工，系统不做自动状态推进。

**Saga 补偿模式：** 订单取消时 order-svc 通过 gRPC 同步编排下游补偿；sourcing-svc 的供应商释放由其消费 `order.cancelled`（SE8）触发；CA 证书吊销补偿由 user-svc 编排。

| 正向操作 | 补偿操作 | 所属服务 | 触发方式 |
|----------|----------|----------|----------|
| 优惠券核销（支付成功后） | 优惠券回滚（恢复未使用） | product-svc（优惠券模块） | 同步 gRPC（order-svc → product-svc） |
| 支付扣款 | 退款（原路返回，全额） | payment-svc | 同步 gRPC（order-svc → payment-svc） |
| 定金已付但核销失败（券被并发抢用） | 退定金 + ca-svc `VoidContract` + 取消订单（PENDING 取消路径）→ 发布 #30，提示客户凭询价车重新下单（新 `Idempotency-Key`；**本单未核销该券，能否复用由券实例状态决定——并发被他人核销的 `ALREADY_USED` 或已过期券不可复用**，OR4 / PR17） | payment-svc / ca-svc | order-svc 消费 `payment.succeeded` 核销失败时编排 |
| 合同签章 | `VoidContract` 标记合同作废 | ca-svc（合同模块） | 同步 gRPC（order-svc → ca-svc） |
| 供应商选定 | 释放供应商、通知中标方（#33） | sourcing-svc | Kafka（order-svc 发布 `order.cancelled`，sourcing-svc 消费） |
| CA 证书签发 | 吊销证书 | ca-svc | 同步 gRPC（user-svc → ca-svc） |

补偿持久化：补偿动作失败时写入 order-svc 本地 `saga_compensations` 表，由 worker 指数退避重试（1s → 30s，最多 10 次）。worker 按 action 分派：取消类每次重入 OR7／OR8 的幂等取消编排，已完成动作空操作跳过；全部下游步骤成功后仍须执行订单终态 CAS，并在同一 DB 事务写取消 Outbox，提交后才将补偿行置 `SUCCEEDED`。仅完成下游补偿而未提交订单终态不得视为成功。`refund_after_cancel` / `refund_after_completed` 只对对应 `payment_biz_no` 幂等退款并回写台账，成功后置 `SUCCEEDED`，不得改订单状态或重入取消编排。耗尽置 `status=FAILED` + `order_saga_compensation_failure_total` 递增 + 管理后台"待人工处理"可见；每条补偿执行结果写审计。

### 11.3 幂等性（订单创建与支付）

**订单创建幂等（Stripe 式 `Idempotency-Key`）：** 权威判据为 `orders.idempotency_key` **UNIQUE（MySQL），不引入 Redis 键**——创建是低频操作，无需加速层，少一个组件依赖。命中语义、键生命周期与续跑规则见需求文档 **OR16**。

**支付幂等：** 权威判据同样是 MySQL（`transactions.biz_no` / `refunds.refund_no` UNIQUE），Redis `pay:idem:{biz_no}:{op}` 仅加速层。payment-svc 侧五段处理顺序（占位 → 查历史 → 执行落库 → 写缓存 → 返回）与各键作用域见需求文档 **PAY5 / PAY17**。

**退款双路径防线：** 取消编排退款与 `auto_refund_after_cancel` 共用确定性 `refund_no = {biz_no}-REFUND-CANCEL` + "按 `biz_no` 查 `refunds` 存在即跳过"第二道防线（**PAY7**），两道缺一不可；**人工完结后的竞态新付款另用 `auto_refund_after_completed` + `{biz_no}-REFUND-COMPLETED`，与取消语义分域（FF9 / OR20）**。product-svc 核销幂等同此规则（`coupon_usages.idempotency_key` UNIQUE 为权威，**PR18**）。

### 11.4 gRPC 调用弹性

order-svc 作为编排服务同步调用 4 个下游（user-svc〔下单取绑定销售〕/ payment-svc / ca-svc / product-svc〔价格与优惠券〕）；product-svc 另有一条只读出向调用 user-svc（`GetUser` 销售定向发券归属校验 / `ListUserIDsByRole` 全量发券客户清单，需求 PR15 / PR14③）；sourcing-svc **无同步 gRPC 下游**，与 order-svc 纯 Kafka；唯一同步入站例外是 gateway 为 Dashboard 调用 `GetSourcingStats`。

**熔断取舍（原则层）：**

| 下游 | 熔断 | 取合理由 |
|------|------|------|
| ca-svc（合同路径） | 独立实例 | 独立故障域：ca-svc 熔断后**下单阻断**（创建编排含 `ContractRender`），且**已付定金的订单也无法推进**（推进判据为 order-svc 本地 `contract_signed_at`，该列同样由签章链路写入——ca-svc 故障期间签章与推进均失败，订单滞留至 48h 卡单自动取消退款）；**payment-svc 自身的创建 / 查单 / 退款通道不受影响**，产品查询不受影响 |
| **payment-svc** | **不设** | `QueryPayment` 必须始终可用——它承担超时判定、前端轮询拿终态、惰性关单与兜底推进四个职责，是支付链路的唯一裁决通道（熔断会切断兜底，与 §5.4「查单是裁决」直接冲突） |
| **product-svc** | **不设** | 只读价格查询与券核验是下单必经路径，熔断提前阻断会导致所有订单创建失败 |
| **user-svc** | **不设** | 下单只读必经路径（取绑定销售），熔断提前阻断会导致所有订单创建失败 |

**三条统一原则：**

1. **超时 3s 默认，关键路径（支付 / 签章）放宽到 5s**；嵌套调用经 `context.Deadline()` 传播剩余预算，最深链路为 gateway → order-svc → ca-svc 两跳（签章验签为 ca-svc 进程内本地调用）。
2. **重试最多 2 次，且仅对可安全重放的调用开放**——只读查询，以及以业务键幂等且无资金 / 核销副作用的写（`ContractRender` / `SubmitSignature` / `VoidContract`，以 `order_id` 幂等）。**支付 / 券核销 / 证书签发类写（`CreatePayment` / `ConfirmPay` / `Refund` / `RedeemCoupon` / `RollbackCoupon` / `IssueCertificate` / `RevokeCertificate`）即使带业务幂等键也永不盲重试**——超时后一律改走幂等键查询（`QueryPayment` / 核销记录查询 / `GetCertificate`）区分"超时但成功"与"超时但失败"。
3. **熔断连续失败 5 次 → 打开 30s**，每个下游独立实例；仅计入瞬态错误（`Unavailable` / `DeadlineExceeded` / `ResourceExhausted` / `Aborted`），`InvalidArgument` / `NotFound` / `PermissionDenied` / `FailedPrecondition` 不计入——业务拒绝不是可用性信号，客户端可控输入不得据此打开熔断（如 §5.3 第 1 段"证书记录不存在"返回 `FailedPrecondition`，伪造 `cert_id` 连续请求不计入 ca-svc 熔断）。

拦截器由 `pkg/grpcx/` 实现，洋葱模型：Timeout（最外层）→ Retry（中间）→ CircuitBreaker（最内层），连续计数（非滑动窗口）。**逐路径的超时 / 重试 / 熔断配置与拦截器链装配为需求文档职责**，见需求文档 §一「gRPC 弹性策略汇总」与 §4.7。

### 11.5 Kafka 消费端错误处理与幂等

`event_id` 去重（先查后处理）→ 应用层指数退避重试（不提交 offset）→ 重试耗尽写**库表死信** `consumer_dead_letter`（非 Kafka topic）+ WARN + `kafka_dlq_total` → 处理成功后**手动提交 offset**。表结构与 notify-svc 的 MongoDB 等效实现见需求文档 **GC16 / OB7**。

一条理由保留在此：**死信必须是库表而非 Kafka DLQ topic**——死信行要能在管理后台"待人工处理"里被看到并重放，Kafka topic 无法与后台列表、审计和人工重放入口对齐。

---

## 十二、跨服务数据查询策略

### 12.1 原则

**能冗余就别调，能并行就别串行，能不同步就别同步。**

### 12.2 按场景选择

| 场景 | 方式 |
|------|------|
| 订单需要产品名 / 客户名 | 下单时一次性快照（改名不回写历史订单，真实外键为 ID，需最新名称时读时解析） |
| 订单需要实时价格 | 落库前 **gRPC 取一次**服务端实时价（批量 / 并行 + 请求整体 deadline，见 CR2 与 §一 弹性表）；**单价 = `skus.base_price × 区域系数 × 质量系数`**（区域系数与质量系数均由 product-svc 持有，前端不持有系数表） |
| 管理后台 Dashboard | gRPC 并行 + 部分降级（单服务失败显示错误卡片，不是整体 500） |
| 供应商 Portal Dashboard | gateway SSR 时 REST 并行（按供应商 ID 过滤，单服务失败显示"—"） |
| 跨服务列表查询 | 按主要归属方查，对方只提供 ID 列表 |
| 供应商名录（sourcing-svc） | 本地副本（消费 SE6 单行增量 + SE9 逐供应商快照替换 + 每日快照兜底），不走同步 gRPC |

> 价格查询**禁止串行逐行**：20 行 × (3s 超时 × 最多 2 次重试) 在下游"慢而不死"时会让 `POST /api/v1/orders` 挂数分钟，必须批量接口或 errgroup 并行 + 整体 deadline。

### 12.3 冗余字段同步口径

改名事件 `user.name.changed` 在 user-svc 本地事务内与业务更新同写 Outbox，但**订单侧不消费**——`customer_name` / `sales_name` 为下单快照不回写，事件仅作审计账（SE5）。"变更仅对新业务生效、进行中流程用快照"的现行同步示例是 SE6 / SE9 → sourcing-svc（SE6 单行增量，SE9 逐供应商主数据 upsert + 单供应商标签全量替换）。Outbox 表内 `event_type` 用 PascalCase、Kafka 用 dot.case，Worker 内映射（**OB** 系列）。

本项目无库存概念（下单后排产），不需要 product-svc 与 order-svc 之间的实时数量同步；无 `product-events` topic，产品改名不经事件传播。

---

## 十三、补充设计规范

### 13.1 健康检查

REST 服务暴露 `GET /health`（liveness）+ `GET /ready`（readiness，检查自身依赖）；纯 gRPC 服务不启业务 HTTP server，走 gRPC Health Checking Protocol。实现口径（探针类型、`/metrics` 端口、Outbox 服务 Kafka 不纳入 ready 的例外）见需求文档 **GC1**。

### 13.2 统一错误响应格式

REST 一律返回 `{"code":N,"message":"...","trace_id":"..."}`；gRPC → HTTP 映射表与 `pkg/apperr` 实现见需求文档 **GC2 / E4 / E7**。订单与竞价状态机的非法迁移统一 `FailedPrecondition`（409）。

### 13.3 测试策略

分层（单元 / 集成 / 契约 / E2E）与**必测场景清单**见需求文档 **GC32 + §一 附表**。清单以并发竞态与自愈类场景为核心（支付与取消、关单与付款、退款双路径、CRL 降级、签章自愈），这类场景在代码评审中看不出来，只能靠测试固定。

### 13.4 API 版本管理

REST 路径版本化 `/api/v1/`；gRPC 用 Protobuf package + 目录版本化。废弃接口 `Deprecation` + `Sunset` 响应头、旧版本保留 30 天（**GC5 / P9**）。

### 13.5 口令与 JWT

argon2id 参数、JWT claims、双密钥轮换、refresh 存储与复用判定的**全部数值与结构见需求文档**——口令策略 **user-svc U25**、access token 契约与双密钥轮换 **pkg/jwtx J12**、refresh 密文封装 **J13**、refresh 存储与复用吊销 **user-svc U24**、吊销校验侧 **pkg/middleware M4**（需求 GC33–GC37 为指向这些条目的指针，本文不重复）。三条设计理由保留在此：

- **refresh token 做成不透明随机串而非 JWT：** 密钥轮换时 prev 只需保留 ≥15min（覆盖 access 寿命）；若做成 7d 的 JWT，prev 必须保留 ≥7d，否则每次轮换等于全量强制重新登录。
- **复用检测"首次判定即吊销"，但有 60s 重试窗口：** 旧 token 出现一次就足以证明凭据泄露（正常客户端不会持有失效 token 还去用），故不做"累计 N 次才吊销"的宽限。**唯一例外**是 `used_at` 起 60s 内的复用——视为同一设备的网络重试 / 并发刷新，此时**返回上次 rotation 已签发的同一条 token（不新发）**，使窃取者与受害者共用同一谱系，任何一方超窗复用即触发全量吊销；若窗口内改为新发一条独立 token，复用检测将永不触发（数值与字段见需求 GC35 / GC36 / J9）。
- **吊销靠 `user:revoked_at` 兜底 access token 的无状态窗口：** 最坏 15min 权限残留，已列入 §13.17 风险清单。

### 13.6 输入校验与上传安全

校验规则、XSS 过滤与上传口径见需求文档 **GC38 / GC39 / GC6 / GC29**。一条理由保留在此：**XSS 过滤放在出库而非入库**（「出库」= 渲染端输出为 HTML 之前——全项目只有 gateway 的 `webrender` 产出 HTML，数据属主服务的 REST 出口原样下发，需求 GC38 / GW9a）——入库前过滤不可逆，规则升级后无法对历史数据回溯重放（notify-svc 的 JSON 输出例外——不做服务端出库过滤，见 §6.4 与需求 GC38）。

### 13.7 Go Workspace

单仓库多模块：`go.work` 编排 `pkg/` + 8 个服务各自的独立 `go.mod`。目录树与布局约束见需求文档 **§八（ST1–ST7）**。

### 13.8 基础设施部署策略

组件部署形态（本地 Docker / K8s）、版本基线（MySQL 8.4 LTS、`utf8mb4` 统一排序规则）、Ingress 三条路由、NetworkPolicy 放行矩阵、基础设施认证基线、备份策略**全部见需求文档 GC40–GC42 与 DP1**，本文不重复。

一条口径保留在此：**网络层隔离是集群内唯一防线**——MVP 不启用 mTLS，gRPC 调用方白名单（`x-caller-service`）只是声明、无密码学保证，故 NetworkPolicy 放行矩阵必须与 §2.3 调用图严格一致，否则白名单形同虚设。

### 13.9 配置与环境变量

本地 `.env` + `.env.example`（提交，不含真实值），K8s 每服务一个 Secret（不共享 `envFrom`）。**变量全表见需求文档 GC43 附表**；Kafka 可靠性参数（`acks=all` + 幂等生产端 / 手动 commit / ISR 配置）见 **GC44**。

### 13.10 数据库迁移编排

6 个 MySQL 库 + 1 个 MongoDB 索引初始化，分三批按业务引用顺序执行；**强制 expand-contract**（同一发布内只允许加表 / 加列 / 加索引，删除类变更隔一个发布周期）。批次、就绪门与执行载体见需求文档 **DP3 / CI1 / GC24**。

### 13.11 API 文档

REST 用 swaggo（`/api/docs` Swagger UI）、gRPC 用 `protoc-gen-doc`（`docs/grpc/`）；**`/api/docs` 仅在 `API_DOCS_ENABLED=true` 时注册**（原判据 `ENV=prod` 随 `ENV` 变量作废，需求 GC43 R540-3 / GC45）。见需求文档 **GC45 / P7 / P8**。

### 13.12 全局审计日志规范

格式 `[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]`；`resource` = `{type}:{id}`（`id` 为业务 ID，带稳定前缀的单号按其自身口径，如 `cert_id` = `CERT-` + UUID）。

**索引留存、脱敏字段清单、ES 查询代理约束等实现约束见需求文档 GC46 / GW5 / L14–L17；审计动作清单的权威源为需求文档 L18（本节表仅供对照，与 L18 冲突一律以 L18 为准）。**

| 服务 | 审计动作 |
|------|----------|
| gateway | 鉴权失败（401 / 403）、限流触发（429）、路由转发异常（502 / 504）、审计日志查询本身 |
| user-svc | 注册、登录、OTP 发送、登录失败锁定、**改密**、**改名**、角色变更、权限变更、销售分配、**员工账号管理（创建 / 编辑 / 禁用 / 管理员重置口令）**、**供应商注册提交 / 审核通过 / 审核拒绝（含原因）**、供应商主数据与能力标签变更、证书补发 |
| product-svc | 产品创建 / 修改 / 删除、媒体上传回流校验结果、优惠券模板创建 / 修改、发放（定时 / 行为 / 手动）、核验、核销、回滚 |
| order-svc | 订单创建（含 `Idempotency-Key` 幂等重放与续跑）、价格复核失败（`result=price_mismatch`）、状态推进、指派驻场监造、出运登记与提单 `object_key` 落库、订单取消与补偿执行、卡单自动取消（`action=auto_cancel_stuck`）、退款受理 |
| sourcing-svc | 寻源单生成、报价接收、排序结果、供应商选定（含 `selection_source`）、竞价中止 |
| payment-svc | 支付单创建 / 成功 / 失败 / 关单 / 退款、重开超限、**幂等重放命中** |
| ca-svc | 合同生成、签章验证（含 `hash_mismatch` / `cert_owner_mismatch`）、合同作废、证书签发 / 吊销（**无补发**：补发 = 吊销 + 签发，由 user-svc 编排并计入 user-svc 的"证书补发"） |
| notify-svc | WebSocket 连接 / 断开、消息投递成功 / 失败、邮件发送、**`target_roles` 解析失败** |

**SSR 页面访问不是审计事件：** 高频低价值，只进 `logs-app-*`（7 天），不得带 `action` 进入 365 天的 `logs-audit-*`——否则长留存索引被访问噪声主导，关键操作的可检索性反而下降。其余（索引 ILM、脱敏字段、代理参数白名单）见 **GC46 / GW5**。

### 13.13 媒体存储策略

统一经 S3 兼容接口操作 RustFS，业务侧只持久化 `object_key`，更换存储实现不改业务代码。bucket 权限分级见 **GC29**，SDK / 部署 / 双端点 / 上传与下载流程见 **GC47**。

两条口径保留在此：**① 双端点是硬性约束**——SigV4 把 Host 纳入签名，SDK 用 `S3_ENDPOINT`、预签名必须用 `S3_PUBLIC_ENDPOINT`，混用会导致浏览器直传与公开读校验失败；**② `order-media` 私有**（质检报告与提单属敏感贸易单据，且提单会随 #16 邮件外发），读取一律后端签发 1h 预签名 GET + 资源归属校验。

### 13.14 数据库访问层

6 个 MySQL 服务统一 `database/sql` + `pkg/db`，手写 SQL、不引入 ORM；notify-svc 用 MongoDB 官方 driver；SQL 正确性由 `testcontainers-go` 起真实 MySQL 验证。连接池、`Paginate` / `InsertRow` / `WithTx` / `UpdateWithVersion` 等封装见需求文档 **D1–D9 / GC7**。

### 13.15 Redis 使用规范

**Key 全清单（前缀 / 类型 / 用途 / TTL）与实例配置 / ACL 以需求文档 GC17 及其附表 A / B 为权威源**；实例配置（`maxmemory` / `noeviction`）、ACL 分账号、数据丢失后果见 **GC48**；leader 锁的抢锁 / 续约 / Lua 原子释放见 **GC28**。

一条理由保留在此：**必须用 `noeviction`**——幂等键、CRL、leader 锁、refresh token 都不允许被驱逐，写满宁可报错也不能静默丢关键键（驱逐的后果是双重扣款、双 leader、验签放行，全部是资损或安全事故）。

### 13.16 CORS 与 CSP

MVP 三端 SSR 同源，浏览器不触发 CORS（仅 RustFS 直传 / Flutter / web-svc 拆分后需要）。**`CORS_ORIGINS` 配置与完整 CSP 头见需求文档 gateway 章节 GW15**（GC49 为指向该条的指针）。

一条理由保留在此：**`'unsafe-inline'` 与"refresh token 存 localStorage"必须组合评估**——内联脚本可执行即意味着能读到 7 天期 refresh token，二者不能各自孤立地当作可接受项（已单列于 §13.17 风险清单）。

### 13.17 安全基线

身份来源（服务端自行验签）、gateway 头剥离、gRPC 调用方声明、内部调用鉴权的透传与豁免、逐端点 `RequireRole` + 归属校验、限流与依赖安全等**实现约束见需求文档 GC50 / M4 / M5**。

一条口径保留在此：**gRPC 调用方白名单不是认证**——`x-caller-service` 只是 metadata 声明、无签名无 mTLS，任何可触达端口的来源都能伪造，安全性 100% 依赖 NetworkPolicy；因此命名不得写成"认证"，以免实现者误以为有密码学保证。

**已接受风险清单（MVP）：**

| 风险 | 缓解 |
|------|------|
| access token 无状态，吊销后最坏 15min 权限残留 | `user:revoked_at` 校验；Redis 不可用时降级放行 + 计数告警 |
| Redis 单实例承载多职责、无副本、不持久化 | `noeviction` + 启动重建 CRL + MySQL 权威兜底 |
| RustFS 单节点无副本冗余 | PVC + Velero 快照 |
| RustFS 项目成熟度（社区规模与生产验证有限，故障时缺乏外部参考案例） | 单节点 + "S3 兼容子集"自限（仅用 `GetObject` / `PutObject` / `DeleteObject` / 预签名，不依赖版本化 / 生命周期等高级特性）；业务侧仅持久化 `object_key`（§13.13 / §7 #16），保留迁移到其他 S3 实现的余地 |
| 集群内服务间明文通信（无 mTLS） | NetworkPolicy + gRPC 调用方白名单 |
| CSP 需 `'unsafe-inline'` | vendor 自托管、无外部脚本域、`html/template` 自动转义 |
| 模拟支付 10% 失败率 | 同单重试 + `seq+1` 重开（5 张上限）+ 转人工 |
| ca-svc 孤儿证书（签发后写 user 记录前崩溃） | 注册 Saga 补偿吊销；残留证书无对应 user 记录，永不被验签路径引用 |
| #16 提单预签名 GET URL 经 `order-events` 对无关消费方（sourcing-svc / product-svc）暴露 | URL 等价持票人凭证，但仅集群内可达、24h 过期（时效放宽以覆盖邮件重试窗口，需求 FF8 / N20）、消费方均可信（NetworkPolicy 限定 §13.8），notify-svc 为唯一需要方。评估为可接受的内网低危暴露（§7 #16）；如需消除可改为 payload 只携 `bl_object_key` + notify-svc 按需向 order-svc 换取 1h URL，代价是通知链路引入对 order-svc 的同步依赖，MVP 不做 |
| **8 个服务共享同一 HS256 `JWT_SECRET`** | 任一服务的密钥泄露 = 可伪造任意用户任意角色的 token，横向影响全系统。缓解：每服务独立 Secret 注入（§13.9）、禁止硬编码与入仓、双密钥轮换（§13.5）、无 mTLS 下靠 NetworkPolicy 收敛 blast radius；根治需按服务拆分密钥或改用非对称验签（MVP 不做） |
| **CSP `'unsafe-inline'` + refresh token 存 localStorage 的组合** | 二者单独已列为接受项，但组合意味着"任意注入的内联脚本可直接读取 7 天期 refresh token"。缓解：refresh rotation + 60s 复用检测 + 首次判定即 `RevokeAll`（§13.5，攻击者先使用会触发吊销）、`html/template` 自动转义与出库 XSS 过滤（§13.6）、`connect-src 'self'` 限制外传；后续可给 refresh token 增加 UA / IP 绑定因子 |
| **邮箱维度登录锁定可被武器化为受害者锁定 DoS** | 攻击者故意对受害者邮箱输错 5 次即锁定其账号至次日零点（§3.1）。**无自助解锁通道**，缓解只剩"等至次日零点"与 IP 维度限流（挡住单来源批量锁定），属可用性与安全的经典权衡，仅记录知悉 |

### 13.18 指标与告警

指标清单（既有 + 新增）、标签与告警阈值、8 个抓取目标**见需求文档 GC52 附表**。

一条理由保留在此：**K8s 必须用 `kubernetes_sd_configs`，禁止静态抓取 ClusterIP Service**——微服务是多副本 Deployment，静态 target 每次随机命中一个 Pod，计数器在 Pod 间跳变会被 Prometheus 判为 reset，`rate()` / `increase()` 全错。不引入 prometheus-operator（原生 Prometheus Deployment 并不提供 ServiceMonitor CRD）。

---

### 13.19 优雅停机与 HTTP 服务器硬化

SIGTERM 后的停机顺序（摘流量 → 排空 → Kafka commit → Outbox 批次 → WS 关闭帧 → 释放 leader 锁 → 超时强退）、`SHUTDOWN_GRACE`、K8s `terminationGracePeriodSeconds` 与 HTTP 超时参数（`ReadHeaderTimeout` 5s / `Read` `Write` 30s / `Idle` 120s / 请求体 1MB）**见需求文档 GC53**。

一条理由保留在此：**Kafka 消费者必须"处理完已拉取批次并 commit 之后"才退出**——未 commit 即退出会重复消费，已 commit 未处理完则丢消息，两个方向都不能接受。

---

*文档结束。*
