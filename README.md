# CeramicTrade

陶瓷餐具外贸管理系统 — 全链路数字化平台

## 技术栈

- **后端：** Go 1.26 + Gin + gRPC + Kafka + MySQL + Redis + MongoDB
- **前端：** Go 模板 SSR + HTMX + Alpine.js + Tailwind CSS
- **基础设施：** Docker + Kubernetes + Helm + ArgoCD
- **监控：** Prometheus + Grafana + Jaeger + Elasticsearch + Filebeat

## 项目结构

```
ceramic-trade/
├── services/        # 8 个微服务（gateway / user / product / order / sourcing / payment / ca / notify）
├── web/             # 前端（client / admin / supplier / vendor，Go 模板 SSR + HTMX + Alpine + Tailwind）
├── proto/           # 共享 Protobuf 定义（buf 管理，proto/gen/go 为生成产物）
├── pkg/             # 公共 Go 模块（独立 go.mod，经 go.work 引用）
├── configs/         # 基础设施配置（Prometheus / Filebeat / Grafana）
├── scripts/         # 开发与部署辅助脚本（init-databases.sql / migrate.sh 等）
├── docs/            # 项目文档（adr / grpc / superpowers 需求与实施计划）
└── helm/            # Helm Chart（8 服务 + 基础设施）
```

## 快速开始

```bash
# 复制环境变量
cp .env.example .env

# 启动基础设施
docker compose -f docker-compose.infra.yml up -d

# 启动全栈（基础设施 + 微服务）
docker compose up -d

# 运行测试
make test

# 代码检查
make lint
```

## 开发命令

| 命令 | 说明 |
|------|------|
| `make test` | 运行单元测试 |
| `make lint` | golangci-lint 代码检查 |
| `make proto` | buf generate 生成 gRPC 代码 |
| `make migrate-up` | 执行数据库迁移 |
| `make mongo-init` | 幂等重放 MongoDB 索引初始化脚本（notify-svc；需先 `make dev-up`） |

## 微服务

| 服务 | 数据库 | 说明 |
|------|--------|------|
| gateway | — | API 网关（JWT 鉴权 / 路由转发 / 限流 / SSR 渲染） |
| user-svc | user_db | 用户与权限（注册登录 / RBAC / 销售分配 / 供应商能力标签 / 证书管理入口） |
| product-svc | product_db | 产品服务（产品 / 分类 / 区域定价 / 媒体 / 搜索 + 优惠券模块） |
| order-svc | order_db | 订单编排（order / fulfillment / event） |
| sourcing-svc | sourcing_db | 采购寻源竞价（询价 / 供应商匹配 / 报价排序 / 选定） |
| payment-svc | payment_db | 模拟第三方支付网关（纯 gRPC，收银台由 gateway 渲染） |
| ca-svc | ca_db | 签名域（CA 证书 + 合同签章，纯 gRPC） |
| notify-svc | MongoDB | 通知与实时通信（在线询盘 WS / inbox / 邮件） |

## 文档

- [需求文档](docs/superpowers/requirements.md)（唯一事实源）+ [前端需求](docs/superpowers/requirements-frontend.md)
- [实施计划](docs/superpowers/plans/)（历史产物，不作依据）
