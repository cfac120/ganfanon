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
├── services/        # 11 个微服务
├── web/             # 前端（Phase 5）
├── proto/           # 共享 Protobuf 定义（buf 管理）
├── pkg/             # 公共 Go 模块
├── configs/         # 基础设施配置
├── scripts/         # 开发与部署辅助脚本
├── docs/            # 项目文档
├── k8s/             # K8s 清单
├── helm/            # Helm Chart
└── ...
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

## 微服务

| 服务 | 数据库 | 说明 |
|------|--------|------|
| gateway | — | API 网关（JWT 鉴权 / 路由 / 限流） |
| user-svc | user_db | 用户与权限管理 |
| product-svc | product_db | 产品管理 |
| order-svc | order_db | 订单编排 |
| contract-svc | contract_db | 合同与签章 |
| sourcing-svc | sourcing_db | 采购寻源竞价 |
| payment-svc | payment_db | 模拟支付 |
| ca-svc | ca_db | CA 证书服务 |
| coupon-svc | coupon_db | 优惠券 |
| review-svc | review_db | 评价系统 |
| notify-svc | MongoDB | 通知与实时通信 |

## 文档

- [架构决策记录](docs/adr/)
- [实施计划](docs/superpowers/plans/)
- [需求文档](docs/superpowers/requirements.md)
