# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project overview

CeramicTrade — 陶瓷餐具外贸管理系统。Go monorepo，11 个微服务，gRPC 服务间通信，Kafka 事件驱动，K8s 部署。Go workspace 管理多模块。

完整方案见 `ganfanon.md`。架构决策记录见 `docs/adr/`。

**三份文档的关系：** `ganfanon.md` 是方案主文档（业务架构+技术选型+设计规范，反映最终决定）。`CLAUDE.md` 是本文件（AI 工作上下文摘要，精简关键信息快速加载）。`docs/adr/` 是决策记录（每项决定的原因、替代方案及否决理由，决策过程的永久档案）。

## Architecture

```
外部 HTTPS/WSS 请求
    │
    ▼
Ingress Controller (TLS 终止 + 域名路由 + 静态资源)
    │
    ▼
gateway (JWT + 路由 + 限流)
    │ REST
    ├── user-svc       (用户/员工/角色/销售分配)
    ├── product-svc    (产品/分类/区域定价/媒体)
    ├── order-svc      (询盘/报价/调价审批/下单/状态机/提单/进度追踪)
    ├── contract-svc   (合同模板/PDF生成/签章协调/签名叠加)
    ├── sourcing-svc   (采购寻源/供应商匹配/报价排序/竞价选定)
    ├── payment-svc    (模拟支付 定金+尾款)
    ├── ca-svc         (模拟CA证书 签发/验证/吊销)
    ├── coupon-svc     (优惠券 CRUD/发放/核销)
    ├── review-svc     (评价/审核/问答)
    └── notify-svc     (WebSocket连接管理/邮件/站内消息) ← Kafka消费所有事件

order-svc → gRPC → payment-svc, contract-svc, coupon-svc, sourcing-svc, review-svc
contract-svc → gRPC → ca-svc
sourcing-svc → Kafka → notify-svc
order-svc → Kafka → notify-svc
coupon-svc → Kafka → notify-svc
```

关键架构决策：
- **TLS 终止在 Ingress Controller**，gateway 只处理 HTTP（不管理证书）。K8s 用 ingress-nginx + cert-manager（Let's Encrypt 自动续签），本地开发直接暴露 HTTP 端口
- **notify-svc 独立管理 WebSocket 连接**，不经过 gateway。WebSocket 升级请求在 Ingress 层配置独立路由
- **无库存概念**（下单后排产），不需要实时库存同步
- **跨服务查询**：冗余字段 + Kafka 事件同步为主，Dashboard 聚合用 gRPC 并行调用
- **分布式事务**：Outbox 模式 + Saga 补偿，支付接口必须支持幂等键
- **公共代码**在 `pkg/` 目录，各服务独立 import 编译进二进制

## Service boundaries quick reference

| 服务 | 独立 DB | 对外 | 对内 |
|------|---------|------|------|
| gateway | 无 | REST (唯一HTTP入口) | — |
| user-svc | 有 | REST | gRPC 被调 |
| product-svc | 有 | REST | gRPC 被调 |
| order-svc | 有 | REST | gRPC 主调 + Kafka 发布 |
| contract-svc | 有 | REST | gRPC 被调 + gRPC 主调(ca-svc) |
| sourcing-svc | 有 | REST | gRPC 被调 + Kafka 发布 |
| payment-svc | 有 | REST | gRPC 被调 |
| ca-svc | 有 | REST | gRPC 被调 |
| coupon-svc | 有 | REST | gRPC 被调 + Kafka 消费+发布 |
| review-svc | 有 | REST | gRPC 被调 |
| notify-svc | 无(可选MongoDB) | REST + WebSocket | Kafka 消费 |

## Project structure

```
ceramic-trade/
├── services/           # 11 个微服务，每个独立 go.mod
│   ├── gateway/
│   ├── user-svc/
│   ├── product-svc/
│   ├── order-svc/
│   ├── contract-svc/
│   ├── sourcing-svc/
│   ├── payment-svc/
│   ├── ca-svc/
│   ├── coupon-svc/
│   ├── review-svc/
│   └── notify-svc/
├── web/                # 前端（纯 HTML+CSS+JS）
│   ├── client/         # 客户 Web（完整产品形态）
│   ├── admin/          # 管理后台（功能优先）
│   └── supplier/       # 供应商 Web（极简风格）
├── proto/              # 共享 Protobuf 定义（集中式，buf 管理，gen/go/ 为产出）
├── pkg/                # 公共模块（JWT中间件、gRPC拦截器含超时/熔断/重试、zap/viper初始化、错误码、健康检查）
├── docs/
│   └── adr/            # 架构决策记录
├── k8s/                # K8s 清单 (base + overlays)
├── helm/               # Helm Chart
├── docker-compose.yml           # 本地开发
├── docker-compose.infra.yml     # 基础设施 (MySQL/Redis/Kafka/ES)
├── Makefile
└── .github/workflows/  # CI (lint→test→build→push) + CD
```

## Development workflow

```bash
# 启动基础设施
docker compose -f docker-compose.infra.yml up -d

# 启动全部服务
docker compose up -d

# 单一服务开发
cd services/order-svc && go run ./cmd/

# 测试
go test ./...                    # 全部
go test -run TestXxx ./internal/ # 单个

# Proto 生成
buf generate proto/

# REST API 文档生成
cd services/gateway && swag init -g cmd/main.go

# 数据库迁移
cd services/order-svc && migrate -path migrations -database "$DSN" up
```

## Tech stack conventions

- **Go** + **Gin** (HTTP) + **gRPC/Protobuf** (服务间)
- **MySQL** 每服务独立 Database，**golang-migrate** 做迁移
- **Redis** 缓存 + 幂等键存储
- **Kafka** 事件驱动，Outbox 模式保证原子性
- **zap** 结构化日志 → Filebeat → Elasticsearch
- **OpenTelemetry** → Jaeger 链路追踪
- **Prometheus + Grafana** 监控
- **Docker Compose** 本地开发，**k3s + Helm** 云部署
- **swaggo/swag** REST API 文档（Gin 注解 → OpenAPI 3.0 → Swagger UI `/api/docs`）
- **protoc-gen-doc** gRPC API 文档（proto → Markdown/HTML）
- **GitHub Actions** CI → **ArgoCD** GitOps 部署

每个服务内部结构：
```
cmd/          # main.go 入口
internal/     # 业务逻辑（不对外暴露）
migrations/   # SQL 迁移文件
Dockerfile
go.mod
```

Proto 定义集中在根目录 `proto/`，用 buf 管理。各服务通过 go.mod `replace` 引用 `proto/gen/go`。

## Go workspace

项目使用 Go workspace 管理多模块：`go.work` 在仓库根目录，`use(./services/* ./pkg)`。`pkg/` 有独立的 `go.mod`，各服务通过 workspace 自动解析本地依赖。新增服务时在 `go.work` 中追加即可。

## Key design rules

- 每个服务必须暴露 `GET /health` (liveness) 和 `GET /ready` (readiness，检查 DB/Redis/Kafka)
- REST 统一错误格式：`{"code": 40001, "message": "...", "trace_id": "..."}`
- API 版本化：URL 路径 `/api/v1/`，gRPC 用 package 版本
- 所有服务通过 zap 记录关键操作审计日志，格式：`[timestamp] [service] [trace_id] [user_id] [action] [resource] [result]`
- 支付必须支持幂等键 (`idempotency_key`)
- REST API 通过 swaggo 注解生成 OpenAPI 文档；gRPC 通过 protoc-gen-doc 生成文档
