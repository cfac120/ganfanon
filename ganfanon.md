# 陶瓷餐具外贸管理系统 — 初步方案

> **项目代号：** CeramicTrade  
> **文档版本：** v2.4  
> **日期：** 2026-05-16  
> **定位：** 贴近生产实际的微服务全栈练习项目  

> **关联文档：** `CLAUDE.md`（AI 工作上下文摘要），`docs/adr/001-architecture-decisions.md`（架构决策记录），`docs/adr/002-technical-decisions.md`（技术决策记录）。本方案反映最终决定，ADR 记录决策理由和否决过的替代方案。  

---


## 一、项目概述

### 1.1 项目背景

本项目是一个面向陶瓷餐具外贸企业的综合业务管理系统。企业采用内部驱动的产品设计模式，设计团队根据市场分析和各地区饮食文化审美定期提交设计稿，经内部评审后打样入库。所有产品由外部供应商生产——不同于指定供应商，每个订单需向多家供应商询价竞价，择优选定。公司派驻场监造人员负责进度跟踪和质量检查。

### 1.2 项目目标

作为 Golang 后端程序员的综合练习项目，核心目标是练习以下技术栈：

| 目标技术 | 说明 |
|----------|------|
| 微服务拆分 + gRPC/Protobuf | 11 个独立微服务，服务间 gRPC 通信 |
| 结构化日志 | zap 全服务覆盖 |
| Metrics + Tracing | Prometheus + Grafana + OpenTelemetry |
| 配置管理 | viper |
| DB Migration | golang-migrate |
| 消息队列 | Kafka（事件驱动） |
| 实时通信 | WebSocket 双向通信 |
| 弹性模式 | 熔断/限流/重试/超时 |
| K8s + Helm 部署 | k3s + Helm Charts |
| CI/CD Pipeline | GitHub Actions + ArgoCD |
| 模拟支付 | 在线支付接口（定金 + 尾款） |
| 数字证书 | 模拟 CA 证书签发/验证/吊销 |

### 1.3 主要技术栈

| 层级 | 技术选型 |
|------|----------|
| 后端语言 | Go |
| Web 框架 | Gin |
| 服务间通信 | gRPC + Protobuf |
| 消息队列 | Kafka |
| 主数据库 | MySQL（每服务独立 Database） |
| 缓存 | Redis |
| 日志存储 | Elasticsearch（可选 MongoDB） |
| 日志框架 | zap |
| 配置管理 | viper |
| DB 迁移 | golang-migrate |
| 监控 | Prometheus + Grafana |
| 链路追踪 | OpenTelemetry + Jaeger |
| 容器化 | Docker + Docker Compose（本地） |
| 编排 | k3s + Helm（云部署） |
| CI/CD | GitHub Actions |
| GitOps | ArgoCD |
| API 网关 | Gin 自建 Gateway（JWT 鉴权 + 路由 + 限流 + Dashboard 聚合） |
| 前端 MVP — 客户 Web | HTML + CSS + JS（轻量框架，完整产品形态） |
| 前端 MVP — 管理后台 | HTML + CSS + JS（功能优先，简洁清晰） |
| 前端 MVP — 供应商 Web | HTML + CSS + JS（功能优先，极简风格） |
| 前端后期 | Flutter（管理后台 + 供应商端：移动端 iOS/Android + Windows 桌面端，未来可扩展鸿蒙，作为 HTML 版本的增量客户端） |

### 1.4 开发 & 部署流程

```
Windows 物理机
└── WSL2 (Ubuntu) + VS Code Remote-WSL
     ├── 本地开发 → Docker Compose 联调
     ├── git push → GitHub 私有仓库（Monorepo）
     │
     ▼
GitHub Actions CI
     ├── Lint → 单元测试 → 集成测试
     ├── 构建 Docker 镜像 → 推送 GitHub Container Registry
     │
     ▼
ArgoCD / kubectl
     └── 部署到云服务器 k3s 集群
```

### 1.5 前端策略

| 端 | MVP（第一阶段） | 后期目标 |
|---|---------------|---------|
| **客户 Web** | **完整产品形态**（功能 + 视觉 + 美观），HTML + CSS + JS | **保持 HTML**，国际通用，国外客户不会安装 App |
| **管理后台 Web** | **功能优先，简洁清晰**，极少美化 | 后期新增 Flutter → iOS + Android + Windows 桌面（可能扩鸿蒙），HTML 版保留可用 |
| **供应商 Web** | **功能优先，极简风格**，只满足竞价/查看 | 后期新增 Flutter → iOS + Android + Windows 桌面（可能扩鸿蒙），HTML 版保留可用 |
| 监造端 | 暂不单独开发 | Flutter 移动端 |

> Flutter 作为 HTML 版本的增量客户端，一码三端：iOS + Android + Windows 桌面，未来可扩展鸿蒙。后端 API 不变，所有客户端共享同一套 REST/gRPC 接口。

---

## 二、业务架构

### 2.1 核心业务角色

| 角色 | 说明 | 系统权限 |
|------|------|----------|
| 客户 | 海外买家，注册时绑定销售，浏览产品、下单、支付、签章、评价 | 查看产品、管理自己订单、在线客服、评价 |
| 销售 | 对接客户，处理询盘、在线客服、报价、有限调价 | 订单管理、有限调价（≤10%）、与绑定客户在线聊天 |
| 跟单员 | 订单确认后全程协调，采购寻源、选定供应商 | 订单状态推进、采购竞价管理、提单录入 |
| 驻场监造 | 在供应商工厂跟踪进度、质检 | 进度更新、质检报告、发货申请 |
| 高级管理 | 公司管理层 | 全部权限、调价审批、竞价审批、Dashboard |
| 供应商 | 外部生产工厂，参与竞价抢单 | 接收采购需求、报价、查看通知/记录 |

### 2.2 销售分配机制

```
客户注册
    │
    ├── 线下/熟人 → 手动填销售工号 → 直接绑定
    │
    └── 自行注册 → 不填销售
            │
            ▼
        自动分配引擎（user-svc）：
        ├── 负载因子：当前绑定客户数（权重最高）
        ├── 语言因子：销售外语能力 vs 客户国家语言
        └── 业绩因子：历史成交率（微调权重）
            │
            ▼
        自动绑定 sales_id → 后续在线客服直达该销售
```

### 2.3 微服务划分（11 个）

```
┌──────────────────────────────────────────────────────────────────┐
│                         微服务架构总览                              │
├──────────────────────────────────────────────────────────────────┤
│                                                                   │
│  ┌─────────┐  ┌─────────┐  ┌─────────┐  ┌─────────┐              │
│  │ gateway │  │user-svc │  │product  │  │order-svc│              │
│  │         │  │         │  │ -svc    │  │         │              │
│  │JWT鉴权  │  │客户/员工 │  │产品CRUD │  │询盘/报价 │              │
│  │路由转发  │  │销售分配 │  │区域定价 │  │调价/审批 │              │
│  │限流     │  │角色权限 │  │图片视频 │  │下单/状态机│              │
│  └─────────┘  │供应商标签│  │搜索     │  │提单/出入库│              │
│               └─────────┘  └─────────┘  └────┬─────┘              │
│                                              │                    │
│  ┌─────────┐  ┌─────────┐  ┌─────────┐       │                    │
│  │contract │  │payment  │  │ca-svc   │       │                    │
│  │ -svc 🆕 │  │ -svc    │  │         │       │                    │
│  │         │  │         │  │证书签发 │       │                    │
│  │合同生成 │  │模拟支付 │  │签名验证 │       │gRPC                │
│  │签章协调 │  │定金/尾款 │  │证书吊销 │       │                    │
│  │PDF/叠加│  │交易记录 │  │         │       │                    │
│  └─────────┘  └─────────┘  └─────────┘       │                    │
│                                              │                    │
│  ┌─────────┐  ┌─────────┐  ┌─────────┐       │                    │
│  │coupon   │  │review   │  │sourcing │       │                    │
│  │ -svc    │  │ -svc    │  │ -svc    │       │                    │
│  │         │  │         │  │         │       │                    │
│  │优惠券CRUD│  │评价CRUD │  │寻源发布 │       │                    │
│  │定时发放 │  │审核     │  │供应商匹配│       │                    │
│  │行为触发 │  │问答     │  │报价排序 │       │                    │
│  │核销验证 │  │         │  │竞价选定 │       │                    │
│  └─────────┘  └─────────┘  └─────────┘       │                    │
│                                              │                    │
│                                    Kafka     │                    │
│  ┌─────────┐                      ◄──────────┘                    │
│  │notify   │◄── Kafka                                             │
│  │ -svc    │                                                      │
│  │         │                                                      │
│  │WebSocket│  ← 双向实时通信（独立管理连接）                        │
│  │邮件(提单)│                                                      │
│  │站内消息 │                                                      │
│  └─────────┘                                                      │
│                                                                   │
└──────────────────────────────────────────────────────────────────┘
```

### 2.4 各服务职责明细

| 服务 | 职责 | 对外 API | 内部通信 |
|------|------|----------|----------|
| **gateway** | JWT 鉴权、路由转发、限流、**Dashboard 聚合**（errgroup 并行 gRPC 调用） | REST（唯一 HTTP 入口） | — |
| **user-svc** | 用户/员工 CRUD、登录注册、区域管理、RBAC 角色权限、**销售自动分配引擎**、**供应商能力标签** | REST | gRPC（供其他服务查用户） |
| **product-svc** | 产品 CRUD、分类管理、区域定价、图片视频媒体、搜索 | REST | gRPC（供 order-svc 查产品/价格） |
| **order-svc** | 询盘/报价（含调价+审批）、下单、12 状态订单状态机、进度追踪、提单录入（内部 package 划分：inquiry/approval/order/fulfillment/event） | REST | gRPC（调 payment/contract/coupon/sourcing，含超时+熔断）、Kafka（事件发布） |
| **contract-svc** 🆕 | 合同模板渲染、PDF 生成、签章协调（调 ca-svc 验签）、签名图片叠加、合同状态管理 | REST | gRPC（供 order-svc 调用，调 ca-svc） |
| **sourcing-svc** 🆕 | 采购寻源发布、供应商匹配、报价收集与排序、竞价审批、供应商选定 | REST | gRPC（供 order-svc 调用）、Kafka（竞价事件发布） |
| **payment-svc** | 模拟支付（定金 + 尾款）、交易记录、退款 | REST | gRPC（供 order-svc 调用） |
| **ca-svc** | 模拟 CA 证书签发、签名验证、证书吊销 | REST | gRPC（供 order-svc 签章验证） |
| **coupon-svc** | 优惠券 CRUD、定时发放（节日/黑五）、行为触发发放（消费 Kafka 用户行为事件）、下单核销验证 | REST | gRPC（供 order-svc 验证）、Kafka（消费用户行为事件 + 发布核销事件） |
| **review-svc** | 评价 CRUD（图文+评分）、后台审核、问答 | REST | gRPC（供 order-svc 验证购买资格） |
| **notify-svc** | WebSocket 双向实时推送（独立管理连接）、邮件发送（含提单附件）、站内消息 | REST + WebSocket | Kafka（消费所有事件） |

### 2.5 服务间通信关系图

```
外部请求（客户 Web / 管理后台 Web / 供应商 Web）
        │
        ▼
┌─────────────────────┐
│       gateway       │  HTTP（唯一入口）
└──┬──┬──┬──┬──┬──┬──┬──┘
   │  │  │  │  │  │  │  │
   ▼  ▼  ▼  ▼  ▼  ▼  ▼  ▼
┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐┌────┐
│user││prod││ordr││contr││src ││pay ││ca  ││cpn │  ← REST
└────┘└────┘└──┬─┘└──┬──┘└──┬─┘└────┘└────┘└────┘
               │     │      │
    ┌──────────┼─────┼──────┼──────┬──────────┐
    │ gRPC     │     │      │      │ gRPC     │ gRPC
    ▼          ▼     ▼      ▼      ▼          ▼
┌────────┐┌───────┐┌───────┐┌───────┐┌────────┐┌────────┐
│payment ││contract││sourcing││ca-svc││coupon  ││review  │
│ -svc   ││ -svc  ││ -svc   ││      ││ -svc   ││ -svc   │
└────────┘└───┬───┘└───────┘└───────┘└───┬────┘└────────┘
              │                          │
              │                    Kafka │  ← order-svc / sourcing-svc /
              │                          │    coupon-svc 发布业务事件
              ▼                          ▼
       ┌──────────┐
       │notify-svc│  WebSocket + 邮件 + 站内消息
       └──────────┘

WebSocket 连接由 notify-svc 独立管理，不经过 gateway

所有服务 ──zap──► 日志文件 ──► Filebeat ──► ES
所有服务 ──OpenTelemetry──► Jaeger（链路追踪）
所有服务 ──Prometheus──► Grafana（监控面板）
```

---

## 三、完整业务流程

### 3.1 产品生命周期（内部驱动）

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

> **注：** MVP 阶段产品数据手动维护，设计→评审→打样流程放在二期实现。

---

### 3.2 客户注册 & 销售绑定

```
客户访问客户端 Web
    │
    ├── 注册（邮箱 + 手机双因子验证）
    │   ├── 选择国家/地区
    │   ├── 填销售工号（可选）
    │   │   ├── 填了 → 直接绑定该销售
    │   │   └── 没填 → 自动分配（负载 + 语言 + 业绩）
    │   └── 调用 ca-svc 签发数字证书 → 下载私钥
    │
    └── 登录 → 进入产品浏览
```

---

### 3.3 客户下单流程（含在线询盘 + 合同签章）

所有订单 100% 线上发起（含展会现场销售代客下单）。

```
客户登录
    │
    ▼
浏览产品（自动显示区域价格）
├── 查看产品详情（图文 + 视频 + 评价 + 问答）
├── 可用优惠券提示
├── 在线客服按钮 → WebSocket 连接绑定销售（实时聊天）
└── 选品加入询价车
        │
   ┌────┴────┐
   ▼         ▼
路径A：      路径B：
直接下单     提交询盘
   │           │
   │      销售收到通知（WebSocket）
   │      销售生成报价
   │      ├── 基于原始报价累计调价 ≤10%：直接生效
   │      └── 累计调价 >10%：提交主管审批
   │           │
   │      客户确认报价
   │           │
   └─────┬─────┘
         │
    选优惠券（coupon-svc 验证）
         │
         ▼
   系统自动生成合同 PDF（contract-svc 模板渲染）
         │
   客户在线签章（浏览器端 Web Crypto API 本地签名 → contract-svc 调 ca-svc 验签 → 签名图片叠加 → 时间戳+IP）
         │
         ▼
   合同生效 ✅
         │
    模拟支付定金（payment-svc，含幂等键）
         │
         ▼
   订单状态：CONFIRMED（合同已签 + 定金已付）
```

---

### 3.4 采购寻源竞价流程（🆕 核心新增）

```
CONFIRMED + 合同生效
    │
    ▼
SOURCING（寻源中）
    │
    ├── 系统自动生成采购需求单
    │   └── 产品规格 + 数量 + 价格上限 + 最晚交期
    │
    ├── 根据产品品类/质量标准匹配供应商
    │
    ├── 推送采购需求给匹配供应商（Kafka → notify-svc → WebSocket）
    │
    ├── 供应商在 Web Portal 报价（填写价格 + 交货期）
    │
    ├── 报价截止（超时自动截止）
    │
    └── 系统自动排序（价格权重 60% + 交期权重 40%）
        │
        ▼
SOURCING_REVIEW（报价审批）
    │
    ├── 跟单审阅 Top 3 报价
    ├── 提交管理层审批
    └── 选定一家供应商
        │
        ▼
SUPPLIER_SELECTED（已选定供应商）
    │
    ├── 通知中标供应商（WebSocket）
    ├── 通知未中标供应商
    └── 跟单下发正式生产单
        │
        ▼
IN_PRODUCTION（驻场监造追踪进度）
```

---

### 3.5 生产 & 质检流程

```
IN_PRODUCTION（驻场监造追踪进度）
    │
驻场监造定期更新系统进度
    │
    ▼
生产完成 → 驻场质检
    │
    ├── 通过 → QC_PASSED + 质检报告 + 发货申请
    └── 不通过 → 返工（回到 IN_PRODUCTION）
```

---

### 3.6 出货流程（产地装箱，工厂直发）

```
QC_PASSED + 发货申请
    │
跟单/物流联系货代订舱
    │
订舱确认 → 通知驻场监造 + 供应商（拖车时间/柜号）
    │
工厂装柜（驻场监造监装）→ 报关 → 送港 → 装船
    │
    ▼
状态 → SHIPPED
    │
提单签发 → 跟单员录入系统
    │
    ▼
【系统自动】发送邮件给客户，附带电子提单
```

---

### 3.7 收货 & 完结

```
SHIPPED
    │
货物到港 → 客户清关提货 → 验收
    │
    ▼
验收通过 → 模拟支付尾款（payment-svc）
    │
    ▼
COMPLETED ✅
    │
    ▼
客户可对已购产品图文评价（review-svc）
```

---

### 3.8 优惠券流程

```
后台配置优惠券规则
    │
    ├── 定时发放（节日/黑五 → Cron Job）
    ├── 行为触发（用户第 N 次下单 → Kafka 事件）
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

## 四、订单全生命周期（12 状态）

```
                    ┌──────────┐
                    │  DRAFT   │  询盘草稿
                    └────┬─────┘
                         │ 销售发送报价单
                         ▼
                    ┌──────────┐
                    │ PENDING  │  待确认（等客户签回 + 付定金）
                    └────┬─────┘
                         │ 支付定金成功
                         ▼
                    ┌──────────┐
                    │CONFIRMED │  已确认 → 自动生成合同 → 客户签章
                    └────┬─────┘
                         │ 合同生效
                         ▼
                    ┌──────────┐
                    │SOURCING  │  寻源中（发布采购需求 → 供应商报价）🆕
                    └────┬─────┘
                         │ 报价截止 → 排序
                         ▼
                    ┌──────────┐
                    │SOURCING  │  报价审批（跟单审阅 Top 3 → 管理层选定）🆕
                    │_REVIEW   │
                    └────┬─────┘
                         │ 管理层审批通过
                         ▼
                    ┌──────────┐
                    │SUPPLIER  │  已选定供应商 → 下发生产单 🆕
                    │_SELECTED │
                    └────┬─────┘
                         │ 生产开始
                         ▼
                    ┌──────────┐
                    │IN_PRODUCTION│ 生产中（驻场监造追踪）
                    └────┬─────┘
                         │ 生产完成 → 驻场质检
                         ▼
                    ┌──────────┐
                    │QC_CHECK  │  质检中
                    └───┬──┬──┘
                 通过   │  │  不通过
                        │  └──────► 返工（回到 IN_PRODUCTION）
                        ▼
                    ┌──────────┐
                    │QC_PASSED │  质检通过
                    └────┬─────┘
                         │ 订舱 → 装柜 → 装船 → 提单录入
                         ▼
                    ┌──────────┐
                    │ SHIPPED  │  已出运（自动发邮件+提单）
                    └────┬─────┘
                         │ 客户提货验收 → 付尾款
                         ▼
                    ┌──────────┐
                    │COMPLETED │  已完成 ✅
                    └──────────┘

任一环节可进入 ──►  CANCELLED（已取消）

取消规则：
├── DRAFT ~ PENDING：无条件取消，全额退款（如有已付款项）
├── CONFIRMED ~ SUPPLIER_SELECTED（排产前）：取消退定金
├── IN_PRODUCTION 及之后（已排产）：取消不退定金
└── SHIPPED 及之后：不可取消
```

### 支付状态叠加

| 订单状态 | 支付状态 |
|----------|----------|
| DRAFT | 未支付 |
| PENDING | 等待定金 |
| CONFIRMED ~ SHIPPED | 定金已付 |
| COMPLETED | 全款已付（定金 + 尾款） |

> 注：订单状态和支付状态为两个独立维度。订单追踪业务流程，支付追踪资金流。

**状态机实现**：代码内 `map[Status][]Status` 表达转换规则（非数据库驱动）。涉及外部服务的转换（如 CONFIRMED → SOURCING）先调外部成功再推进状态。详见 `docs/adr/002-technical-decisions.md`。

---

## 五、在线签章 & 模拟 CA 流程

### 5.1 密钥生成与证书签发（客户注册时）

采用 **Web Crypto API** 在浏览器端生成密钥对，私钥永不出浏览器：

```
客户注册
    │
    ▼
浏览器端：Web Crypto API 生成 RSA/ECDSA 密钥对
    │
    ├── 私钥存储在 IndexedDB（可加密存储）
    └── 公钥发送给 ca-svc
            │
            ▼
       POST /api/v1/ca/issue
       {
         "user_id": "cust-42",
         "email": "buyer@example.com",
         "public_key": "-----BEGIN PUBLIC KEY-----\n...\n-----END PUBLIC KEY-----"
       }
            │
            ▼
       ca-svc 用模拟 CA 根证书签发用户证书
            │
            ▼
       Response: { "cert_id": "CERT-20260513-a1b2", "certificate": "..." }
            │
            ▼
       证书存储在 ca-svc（客户无需下载）
```

### 5.2 合同签章（下单后）

```
POST /api/v1/contract/sign
{
  "order_id": "ORD-20260513-001",
  "cert_id": "CERT-20260513-a1b2",
  "document_hash": "sha256:abc123...",
  "signature": "base64encoded..."
}

Response:
{
  "valid": true,
  "signed_at": "2026-05-13T10:30:00Z",
  "signed_contract_url": "/contracts/ORD-001-signed.pdf"
}
```

> contract-svc 接收签名后调用 ca-svc 验证，验证通过后叠加签名图片到合同 PDF。

### 5.3 签章流程

```
客户确认报价
    │
    ▼
order-svc → gRPC → contract-svc 生成合同 PDF
    │
    ▼
客户查看合同 → 点击"签章"
    ├── 浏览器端：Web Crypto API 用本地私钥对合同哈希签名（私钥不出浏览器）
    ├── 发送 {cert_id, document_hash, signature} 给 contract-svc
    ├── contract-svc → gRPC → ca-svc 验证签名
    ├── contract-svc 将签名图片叠加到合同 PDF（含时间戳 + IP）
    └── 合同状态 → 已签章 ✅
    │
    ▼
order-svc → gRPC → payment-svc 支付定金
```

> **模拟逻辑：** ca-svc 使用 Go 标准库 `crypto/rsa` + `crypto/x509` 实现，模拟 CA 根证书。contract-svc 负责合同模板渲染、PDF 生成、签章协调和签名叠加。未来替换真实 CA 只需更换 ca-svc 内部实现。

---

## 六、在线询盘（客户 ↔ 销售 WebSocket 通信）

```
客户点击"联系销售"按钮
    │
    ▼
notify-svc 建立 WebSocket 连接
    │
    ├── 根据客户绑定的 sales_id 路由
    ├── 销售端收到通知（WebSocket push）
    └── 建立一对一聊天通道
    │
    ▼
双向实时通信
├── 客户发消息 → notify-svc 广播 → 销售端
├── 销售回复 → notify-svc 广播 → 客户端
└── 消息持久化（可选，存储到 MongoDB）
```

---

## 七、关键事件 & 通知矩阵

| # | 事件 | 触发方 | 通知对象 | 通知方式 |
|---|------|--------|----------|----------|
| 1 | 新询盘 | 客户 | 绑定销售 | WebSocket + 站内消息 |
| 2 | 在线客服消息 | 客户/销售 | 对方 | WebSocket |
| 3 | 报价单已发送 | 销售 | 客户 | WebSocket + 邮件 |
| 4 | 定金支付成功 | payment-svc | 跟单员 + 销售 | WebSocket + 站内消息 |
| 5 | 合同已生成 | contract-svc | 客户 | WebSocket + 邮件（含合同 PDF） |
| 6 | 合同已签章 | contract-svc | 跟单员 + 销售 | WebSocket + 站内消息 |
| 7 | **采购需求已发布** | sourcing-svc | 匹配供应商 | WebSocket + 站内消息 🆕 |
| 8 | **报价即将截止** | sourcing-svc | 未报价供应商 | WebSocket（提醒）🆕 |
| 9 | **报价已截止** | sourcing-svc | 跟单员 | WebSocket + 站内消息 🆕 |
| 10 | **供应商已选定** | sourcing-svc | 中标/未中标供应商 + 驻场监造 | WebSocket + 站内消息 🆕 |
| 11 | 生产单已下发 | 跟单员 | 供应商 + 驻场监造 | WebSocket + 站内消息 |
| 12 | 生产进度更新 | 驻场监造 | 跟单员 + 销售 | WebSocket + 站内消息 |
| 13 | 质检通过 | 驻场监造 | 跟单员 | WebSocket + 站内消息 |
| 14 | 质检不通过 | 驻场监造 | 跟单员 | WebSocket + 站内消息 |
| 15 | 提单已录入 | 跟单员 | **客户（自动邮件+电子提单）** | 邮件 |
| 16 | 订单已出运 | 系统 | 客户 + 销售 + 跟单 + 供应商 | WebSocket + 站内消息 |
| 17 | 尾款支付成功 | payment-svc | 销售 + 跟单 + 管理 | WebSocket + 站内消息 |
| 18 | 订单完成 | 系统 | 全员 | WebSocket + 站内消息 |
| 19 | 调价审批请求 | 销售 | 高级管理 | WebSocket + 站内消息 |
| 20 | 调价审批结果 | 高级管理 | 销售 | WebSocket + 站内消息 |
| 21 | 竞价审批请求 | 跟单员 | 高级管理 | WebSocket + 站内消息 🆕 |
| 22 | 竞价审批结果 | 高级管理 | 跟单员 | WebSocket + 站内消息 🆕 |
| 23 | 评价待审核 | 客户 | 管理员 | WebSocket + 站内消息 |
| 24 | 优惠券到期提醒 | coupon-svc | 客户 | 邮件 + 站内消息 |
| 25 | 新优惠券发放 | 系统/管理员 | 客户 | 邮件 + 站内消息 |

---

## 八、前端页面规划

### 8.1 客户端 Web（客户用）— 完整产品形态

> 功能齐全、视觉美观，按最终产品标准开发。

| 页面 | 功能 | 调用的微服务 |
|------|------|-------------|
| 首页 | 产品推荐、优惠券展示、公告 | product-svc, coupon-svc |
| 产品列表 | 分类筛选、搜索、区域价格 | product-svc |
| 产品详情 | 图文+视频+评价+问答+直接下单入口 | product-svc, review-svc |
| 在线客服 | WebSocket 实时聊天（嵌入各页面） | notify-svc（WebSocket） |
| 询价车 | 选品管理、数量调整、优惠券选择 | product-svc, coupon-svc |
| 下单/支付 | 确认订单、支付定金 | order-svc, payment-svc |
| 合同签章 | 查看合同 PDF、在线签章 | order-svc, contract-svc, ca-svc |
| 我的订单 | 订单列表、状态时间线、支付状态 | order-svc, payment-svc |
| 订单详情 | 完整状态追踪、物流节点 | order-svc |
| 评价 | 图文评价+评分（已购产品） | review-svc |
| 消息中心 | 站内消息列表 | notify-svc |

### 8.2 管理后台 Web（内部用）— 功能优先，简洁清晰

> 以满足功能为主，清晰简洁，尽量少有美化。

| 页面 | 功能 | 使用角色 |
|------|------|----------|
| Dashboard | 订单统计、销售额、各状态数量 | 全部（按权限） |
| 询盘管理 | 列表、在线客服、生成报价 | 销售 |
| 订单管理 | 列表/详情、状态推进、调价、提单录入 | 销售/跟单/管理 |
| **采购寻源** | 发布采购需求、查看报价排序、选择 Top 3 | 跟单 🆕 |
| 审批中心 | 调价审批 + **竞价审批** | 高级管理 |
| 产品管理 | CRUD、区域定价、媒体管理 | 管理 |
| 客户管理 | 客户列表、详情、订单历史、销售绑定 | 销售/管理 |
| 供应商管理 | 基础信息、能力标签 | 管理 |
| 优惠券管理 | 创建/发放/统计 | 管理 |
| 评价审核 | 待审评价列表、通过/驳回 | 管理 |
| 用户管理 | 员工账号管理、角色分配 | 高级管理 |
| 审计日志 | 关键操作日志查询 | 高级管理 |

### 8.3 供应商 Web Portal（供应商用）— 功能优先，极简风格 🆕

> 极简风格，仅满足必需功能。后期迁移 Flutter。

| 页面 | 功能 |
|------|------|
| 登录/改密 | 管理员统一注册，供应商改密码 |
| Dashboard | 待报价数、中标数、进行中订单数 |
| 竞价单 | 待报价列表 + 填写报价/交期 |
| 竞价记录 | 历史报价记录（含中标/未中标） |
| 采购单 | 已中标的采购单列表 + 详情 |
| 消息 | 接收排产通知、出货通知（只读） |

---

## 九、模拟接口设计

### 9.1 模拟支付

```
POST /api/v1/payment/pay
{
  "order_id": "ORD-20260513-001",
  "amount": 1500.00,
  "currency": "USD",
  "payment_type": "DEPOSIT",      // DEPOSIT | BALANCE
  "payment_method": "PAYPAL"      // PAYPAL | ALIPAY | T_T
}

Response:
{
  "transaction_id": "TXN-20260513-a1b2c3d4",
  "status": "SUCCESS",            // SUCCESS | FAILED (90%/10%)
  "paid_at": "2026-05-13T10:30:00Z",
  "amount": 1500.00,
  "currency": "USD"
}
```

### 9.2 模拟 CA 证书

```
签发：POST   /api/v1/ca/issue       → cert_id + certificate（公钥由浏览器 Web Crypto API 生成后上传）
验证：POST   /api/v1/ca/verify      → valid: true/false
吊销：POST   /api/v1/ca/revoke      → revoked: true
```

---

## 十、项目结构（Monorepo）

```
ceramic-trade/
├── services/
│   ├── gateway/
│   │   ├── cmd/          # 入口
│   │   ├── internal/     # 鉴权/限流/路由/WebSocket
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── user-svc/
│   │   ├── cmd/
│   │   ├── internal/     # 销售分配引擎、供应商能力标签
│   │   ├── migrations/   # golang-migrate
│   │   ├── Dockerfile
│   │   └── go.mod
│   ├── product-svc/      # 同上结构
│   ├── order-svc/
│   │   ├── cmd/
│   │   ├── internal/     # 询盘/报价/审批/状态机/提单/进度追踪
│   │   ├── migrations/
│   │   └── ...
│   ├── contract-svc/     # 合同与签章服务 🆕
│   │   ├── cmd/
│   │   ├── internal/     # 合同模板渲染、PDF生成、签章协调、签名叠加
│   │   ├── migrations/
│   │   └── ...
│   ├── sourcing-svc/     # 采购寻源竞价 🆕
│   │   ├── cmd/
│   │   ├── internal/     # 寻源发布、供应商匹配、报价排序、竞价审批
│   │   ├── migrations/
│   │   └── ...
│   ├── payment-svc/
│   ├── ca-svc/           # 模拟 CA 证书服务 🆕
│   │   ├── cmd/
│   │   ├── internal/     # crypto/rsa + x509
│   │   └── ...
│   ├── coupon-svc/
│   ├── review-svc/
│   └── notify-svc/       # WebSocket + 邮件 + 站内消息
├── web/
│   ├── client/           # 客户 Web（完整产品形态）
│   ├── admin/            # 管理后台 Web（功能优先）
│   └── supplier/         # 供应商 Web（极简风格）🆕
├── proto/                # 共享 Protobuf 定义（集中式，buf 管理）
│   ├── buf.yaml
│   ├── order/v1/         # 各服务 gRPC 定义
│   ├── payment/v1/
│   └── gen/go/           # buf generate 产出（.gitignore）
├── pkg/                  # 公共模块（JWT 中间件、gRPC 拦截器含超时/熔断/重试、zap/viper 初始化、错误码、健康检查）
├── docs/
│   └── adr/              # 架构决策记录
├── k8s/
│   ├── base/             # 基础 K8s 清单
│   └── overlays/         # 环境覆盖
├── helm/
│   └── ceramic-trade/    # Helm Chart
├── docker-compose.yml    # 本地开发
├── docker-compose.infra.yml  # 基础设施（MySQL/Redis/Kafka 等）
├── .github/
│   └── workflows/
│       ├── ci.yml        # CI 流水线
│       └── cd.yml        # CD 流水线
├── Makefile
└── README.md
```

---

## 十一、MVP 范围 & 后续规划

### MVP（第一期）

| 模块 | 包含 | 不包含 |
|------|------|--------|
| 用户系统 | 登录注册、RBAC 角色权限、区域管理、**双因子验证**、**销售自动分配** | — |
| 产品管理 | CRUD、分类、区域定价、图片视频 | 设计评审工作流 |
| 订单系统 | 询盘→报价→调价审批→下单→**采购竞价**→状态机→提单→完成 | 供应商协同 Portal（完整版） |
| **合同签章** 🆕 | 合同模板渲染、PDF 生成、在线签章、签名叠加 | 高级 PDF 特性（表单域） |
| **CA 证书** 🆕 | 模拟签发、签名验证、吊销 | 真实 CA 机构对接 |
| **在线询盘** 🆕 | 客户↔销售 WebSocket 实时聊天 | — |
| **采购竞价** 🆕 | 寻源发布→供应商报价→排序→审批→选定 | — |
| 支付系统 | 模拟支付（定金+尾款）、交易记录 | 真实支付网关对接 |
| 优惠券 | CRUD、定时发放、行为触发、核销 | 复杂叠加规则 |
| 评价系统 | 图文评价+评分、审核、问答 | — |
| 通知系统 | **WebSocket** 推送、邮件（提单）、站内消息 | SMS 短信 |
| 日志审计 | zap 结构化日志、关键操作审计 | — |
| 审批 | 调价审批 + **竞价审批** | — |
| 前端 | 客户 Web（完整形态）+ 管理后台（简洁）+ **供应商 Web（极简）** | — |

### 二期（后续扩展）

- 设计→评审→打样→入库完整工作流
- 供应商完整协同 Portal（主动操作：确认排产、上报进度等）
- 排产智能分配
- 质检报告模板
- 销售绩效统计 & 可视化大屏
- **Flutter 移动/桌面端（管理后台 + 供应商端：iOS/Android/Windows/鸿蒙）**
- 多语言国际化
- 真实 PayPal/Stripe 支付对接
- 真实 CA 机构对接（e签宝/法大大）
- 供应商竞价增强（加急/保证金/二次竞价）

---

## 十二、全局审计日志规范

所有微服务必须记录以下关键操作：

```
格式：[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]

示例：
2026-05-13T10:30:00.000Z order-svc trace-abc123 user-42 
  action=sign_contract resource=order:ORD-001 result=signed
2026-05-13T10:45:00.000Z sourcing-svc trace-def456 user-88
  action=supplier_selected resource=order:ORD-001 
  supplier=SUP-003 bid_price=850.00 result=approved
```

| 服务 | 需审计的操作 |
|------|------------|
| user-svc | 登录、注册、角色变更、权限变更、销售分配 |
| product-svc | 产品创建/修改/删除、区域定价变更 |
| order-svc | 调价、状态推进、审批、提单录入 |
| contract-svc | 合同生成、签章验证、签章叠加 |
| sourcing-svc | 寻源发布、报价排序、竞价选定、竞价审批 |
| payment-svc | 支付成功/失败、退款 |
| ca-svc | 证书签发、验证、吊销 |
| coupon-svc | 优惠券创建/发放/核销 |
| review-svc | 评价审核（通过/驳回） |

---

## 十三、分布式事务与最终一致性

### 13.1 策略概述

跨服务操作（下单→扣优惠券→支付→签章验证）采用 **Kafka 事件驱动 + 补偿** 实现最终一致性，不使用分布式事务（2PC）。

### 13.2 核心模式

**Outbox 模式**：每个服务在本地事务中同时写入业务数据和待发布事件到 outbox 表，由独立 worker 读取 outbox 并投递到 Kafka，保证业务操作和事件发布原子性。

```
业务操作 ──► 本地事务（业务 INSERT + outbox INSERT）
                              │
                              ▼
                     Worker 定时轮询 outbox
                              │
                              ▼
                     投递 Kafka Topic
                              │
                              ▼
                     标记 outbox 记录为已发送
```

**Saga 补偿模式**：任一环节失败，消费 Failure 事件并执行补偿操作。

| 正向操作 | 补偿操作 |
|----------|----------|
| 优惠券核销 | 优惠券回滚（恢复未使用） |
| 支付扣款 | 退款 |
| 合同签章 | 标记合同作废 |

### 13.3 支付幂等性

支付接口必须支持幂等键（idempotency_key）：

```
POST /api/v1/payment/pay
{
  "idempotency_key": "IDEM-ORD-001-DEPOSIT",
  "order_id": "ORD-001",
  "amount": 1500.00,
  ...
}
```

payment-svc 收到请求后：
1. 以 idempotency_key 检查 Redis，若已存在则直接返回原结果
2. 若不存在，执行支付逻辑，结果写入 Redis（TTL 24h）

### 13.4 gRPC 调用弹性

order-svc 作为编排服务调用 5 个下游服务，每个 gRPC 调用必须配置：

| 机制 | 配置 | 说明 |
|------|------|------|
| **超时** | 3s（默认） | 支付/签章等关键操作可适当放宽到 5s |
| **熔断** | 连续失败 5 次 → 熔断 30s | 防止下游服务不可用时拖垮调用方 |
| **重试** | 最多 2 次，仅幂等操作 | 支付/核销等非幂等操作不重试，由上游感知失败后补偿 |

> 熔断状态通过 gRPC 拦截器实现，熔断期间直接返回错误，不发起网络请求。

---

## 十四、跨服务数据查询策略

### 14.1 原则

**能冗余就别调，能并行就别串行，能不同步就别同步。**

### 14.2 按场景选择

| 场景 | 方式 | 示例 |
|------|------|------|
| 订单需要产品名/客户名 | 冗余字段 + Kafka 事件同步 | order 表存 product_name，product-svc 变更时发事件同步 |
| 订单需要实时价格 | gRPC 单次调用 | 下单前调 product-svc 验证当前价格 |
| 管理后台 Dashboard 聚合统计 | gRPC 并行调用 + 聚合 | `errgroup` 同时拉各服务统计值，前端渲染 |
| 跨服务列表查询 | 按归属方查询 | 按主要归属方查，对方只提供 ID 列表 |

### 14.3 冗余字段同步示例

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
order-svc 消费：UPDATE orders SET product_name='新名称' WHERE product_id=xxx
```

> 本项目无库存概念（下单后排产），因此不需要 product-svc 和 order-svc 之间做实时数量同步，冗余方案完全够用。

---

## 十五、补充设计规范

### 15.1 健康检查

每个服务必须暴露两个端点：

| 端点 | 用途 | 行为 |
|------|------|------|
| `GET /health` | K8s livenessProbe | 返回 200 即存活 |
| `GET /ready` | K8s readinessProbe | 检查 DB/Redis/Kafka 连通性，全部就绪返回 200 |

### 15.2 统一错误响应格式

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

### 15.3 测试策略

| 层级 | 范围 | 工具 | CI 阶段 |
|------|------|------|---------|
| 单元测试 | 服务内部逻辑 | `go test` | 每次 commit |
| 集成测试 | 单服务 + 真实 DB | `testcontainers-go` | PR |
| 契约测试 | gRPC/HTTP 接口 | 自定义 + Protobuf lint | PR |
| E2E | 核心业务流程 | Docker Compose + 脚本 | 合并到 main 前 |

### 15.4 API 版本管理

- URL 路径版本化：`/api/v1/`、`/api/v2/`
- gRPC 通过 Protobuf package 版本化：`com.ceramic-trade.order.v1`
- 旧版本至少保留一个版本周期（新版本上线后 30 天）
- 废弃接口通过响应头 `Deprecation: true` 和 `Sunset: <date>` 通知调用方

### 15.5 JWT Token 管理

- **access token**：短期有效（15 分钟），用于 API 鉴权
- **refresh token**：长期有效（7 天），存储在 Redis，用于续期 access token
- 刷新端点：`POST /api/v1/auth/refresh`
- refresh token 泄露时可通过吊销接口作废

### 15.6 输入校验与安全

- 所有 REST 输入通过 Gin binding 校验（`binding:"required,min=1,max=200"`）
- **禁止拼接 SQL**，统一使用参数化查询或 ORM
- 文件上传限制：最大 10MB，白名单 MIME 类型（image/jpeg, image/png, image/webp, video/mp4）
- 用户输入的富文本（评价、问答、产品描述）渲染前做 XSS 过滤
- 敏感操作（支付、签章、审批）必须校验用户权限 + 资源归属

### 15.7 Go Workspace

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

### 15.8 竞价评分公式

供应商报价排序采用加权评分：

| 维度 | 权重 | 说明 |
|------|------|------|
| 报价价格 | 60% | 价格越低分数越高 |
| 交货期 | 30% | 交期越短分数越高 |
| 历史质量 | 10% | 基于该供应商历史订单的准时率 + 质检通过率（MVP 阶段默认满分，二期实现） |

> MVP 阶段历史质量暂不生效，评分以价格+交期为主。

### 15.9 调价累计控制

销售调价基于订单原始报价累计计算，防止分次调价绕过 10% 限制：

```
累计调价幅度 = (最终报价 - 原始报价) / 原始报价 × 100%

├── 累计调价 ≤ 10%：销售直接生效
└── 累计调价 > 10%：提交主管审批
```

每次报价变更都记录 `original_price`（首次报价）和 `current_price`，计算基于 `original_price`。

### 15.10 API 文档

| 接口类型 | 工具 | 说明 |
|----------|------|------|
| REST | [swaggo/swag](https://github.com/swaggo/swag) | Gin handler 加注解（`@Summary`, `@Param`, `@Success`），`swag init` 生成 OpenAPI 3.0 spec，`/api/docs` 暴露 Swagger UI |
| gRPC | [protoc-gen-doc](https://github.com/pseudomuto/protoc-gen-doc) | 从 proto 文件生成 Markdown/HTML，CI 自动产出，随 PR 查看 |

> CI 流程：每次 PR 自动生成 API 文档，diff 作为 PR 评审的一部分。

---

*文档结束。*
