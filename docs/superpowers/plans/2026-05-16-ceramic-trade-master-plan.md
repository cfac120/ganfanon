# CeramicTrade 完整实现计划

> **角色定位：** 师父带徒弟。每阶段遵循：讲解目标与原理 → 给出详细步骤 → 你实现 → 我审查 → 你修改 → 确认通过。

**关联文档：** `ganfanon.md`（方案）、`docs/adr/`（架构/技术决策记录）

---

## 总体路线图

```
Phase 0: 项目骨架 (2-3 天)
  └── Go workspace, 11 个 go.mod, Makefile, 目录规范

Phase 1: pkg/ 公共模块 (3-4 天)
  └── zap 日志, viper 配置, 错误码, 健康检查端点

Phase 2: 基础设施搭建 (1-2 天)
  └── Docker Compose (MySQL/Redis/Kafka), 数据库初始化脚本

Phase 3: Proto 定义 (2-3 天)
  └── 11 个服务的 gRPC proto, buf 配置, 代码生成

Phase 4: ca-svc — 第一个微服务 (3-4 天)
  └── 模拟 CA 证书签发/验证/吊销, REST + gRPC 双协议

Phase 5: payment-svc (2-3 天)
  └── 模拟支付, 幂等键, 交易记录

Phase 6: user-svc (4-5 天)
  └── 用户/员工 CRUD, JWT 签发, RBAC, 销售分配引擎

Phase 7: gateway (3-4 天)
  └── JWT 鉴权中间件, 路由转发, 限流, Dashboard 聚合

Phase 8: product-svc (2-3 天)
  └── 产品 CRUD, 分类, 区域定价, 媒体管理

Phase 9: coupon-svc (2-3 天)
  └── 优惠券 CRUD, 定时发放, 行为触发, 核销验证

Phase 10: review-svc (2-3 天)
  └── 评价 CRUD, 审核, 问答

Phase 11: contract-svc (3-4 天)
  └── 合同模板渲染, PDF 生成, 签章协调, 签名叠加

Phase 12: sourcing-svc (3-4 天)
  └── 寻源发布, 供应商匹配, 报价排序, 竞价选定

Phase 13: order-svc — 核心服务 (5-7 天)
  └── 询盘/报价/调价审批/下单/状态机/提单, Outbox, Saga

Phase 14: notify-svc (3-4 天)
  └── WebSocket 连接管理, Kafka 消费, 邮件, 站内消息

Phase 15: 前端 — 客户 Web (4-5 天)
  └── 产品浏览, 下单, 支付, 签章, 评价

Phase 16: 前端 — 管理后台 (3-4 天)
  └── Dashboard, 订单管理, 审批, 产品管理

Phase 17: 前端 — 供应商 Web (2-3 天)
  └── 竞价报价, 订单查看, 消息

Phase 18: 联调 & E2E 测试 (3-4 天)
  └── 全链路业务流程测试, 边界场景

Phase 19: CI/CD + K8s 部署 (3-4 天)
  └── GitHub Actions, Dockerfile, Helm Chart, k3s 部署
```

---

## 工作模式

每个 Phase 开始前，我会先讲：

1. **Why** — 为什么这一步在这个位置，对整个项目的作用
2. **What** — 具体要做什么，产出什么
3. **How** — 涉及的知识点讲解（Go 语法、框架用法、设计模式等）
4. **Steps** — 详细步骤，按 2-5 分钟/步的粒度

你做每一步，做完告诉我。我会审查代码，指出问题，你修改后再审，直到通过。

**原则：**
- 先写测试，再写实现（TDD）。测试帮你先想清楚"这段代码应该怎么用"
- 每通过一个功能点就 `git commit`，小步提交
- 遇到报错不要慌——分析错误信息是程序员最重要的能力之一

---

## Phase 0: 项目骨架

### 为什么要先做这个

代码还没写一行，但项目的"骨架"要先搭好。Go workspace 决定了 11 个服务如何共享 `pkg/`，`go.mod` 决定了依赖管理，Makefile 是你的操作入口。

### 知识点

- **Go workspace** (`go.work`)：Go 1.18+ 的多模块管理方案。根目录一个 `go.work`，`use` 指令列出所有模块路径，`go` 命令自动解析本地依赖
- **go.mod**：Go 模块定义文件，`module` 声明模块路径，`require` 声明依赖
- **Makefile**：把常用命令变成 `make xxx`，不用每次都敲长命令

### 详细步骤

#### Step 0.1: 创建 go.work

创建 `/home/cfac120/ganfanon/go.work`：

```
go 1.26.3

use (
    ./pkg
    ./services/ca-svc
    ./services/contract-svc
    ./services/coupon-svc
    ./services/gateway
    ./services/notify-svc
    ./services/order-svc
    ./services/payment-svc
    ./services/product-svc
    ./services/review-svc
    ./services/sourcing-svc
    ./services/user-svc
)
```

验证：`cd /home/cfac120/ganfanon && go work sync`

> **讲解**：`go work sync` 会把 workspace 中所有模块的依赖同步到各自的 `go.mod`。现在还没 `go.mod`，这条命令会报错——正常，下一步创建 `go.mod` 后就正常了。

#### Step 0.2: 创建 pkg/go.mod

创建 `/home/cfac120/ganfanon/pkg/go.mod`：

```
module github.com/cfac120/ganfanon/pkg

go 1.26.3
```

> **讲解**：Go module 的命名惯例是 `<托管域名>/<用户>/<仓库>/<子路径>`。练习项目用假的域名就行。

#### Step 0.3: 创建 11 个服务的 go.mod

每个服务（除 gateway 外）的 module 路径格式：`github.com/cfac120/ganfanon/services/<svc-name>`

gateway 的 module 路径：`github.com/cfac120/ganfanon/services/gateway`

以 order-svc 为例，创建 `/home/cfac120/ganfanon/services/order-svc/go.mod`：

```
module github.com/cfac120/ganfanon/services/order-svc

go 1.26.3
```

为所有 11 个服务创建 `go.mod`：gateway, user-svc, product-svc, order-svc, contract-svc, sourcing-svc, payment-svc, ca-svc, coupon-svc, review-svc, notify-svc。

> **讲解**：注意 module 路径包含 `services/` 前缀。这是为了避免和 `pkg/` 的 module 路径冲突。

创建完后运行：`cd /home/cfac120/ganfanon && go work sync`

#### Step 0.4: 创建 Makefile

创建 `/home/cfac120/ganfanon/Makefile`：

```makefile
.PHONY: help proto lint test build clean

help: ## 显示帮助
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

proto: ## 生成 Proto 代码
	buf generate proto/

lint: ## 运行 lint
	golangci-lint run ./...

test: ## 运行所有测试
	go test ./... -count=1 -short

build: ## 构建所有服务
	@for svc in services/*/; do \
		echo "Building $$svc..."; \
		(cd $$svc && go build ./cmd/) || exit 1; \
	done

clean: ## 清理构建产物
	@find services -name '*.exe' -delete
	@find services -name '*.test' -delete
```

#### Step 0.5: 创建 .env.example

创建 `/home/cfac120/ganfanon/.env.example`：

```
# MySQL
MYSQL_ROOT_PASSWORD=root123
MYSQL_HOST=localhost
MYSQL_PORT=3306

# Redis
REDIS_HOST=localhost
REDIS_PORT=6379

# Kafka
KAFKA_BROKERS=localhost:9092

# JWT
JWT_SECRET=change-me-in-production
```

> **讲解**：`.env` 存实际密码（不提交 git），`.env.example` 存模板（提交 git）。`.gitignore` 已经忽略了 `.env`。

#### Step 0.6: 验证骨架

运行以下命令确认一切正常：

```bash
cd /home/cfac120/ganfanon
go work sync      # 应无错误
make help         # 应显示帮助菜单
```

---

Phase 0 结束后，所有 git 变更提交一次。

---

## Phase 1: pkg/ 公共模块

### 为什么

微服务的核心痛点是重复代码。10 个服务都需要日志、配置读取、错误格式、健康检查——各自实现一遍不仅浪费时间，还会导致行为不一致。`pkg/` 是"写一次，所有服务引用"的共享库。

### 本 Phase 学到的 Go 技能

- `context` 包的使用
- 接口设计（`Logger` interface）
- `net/http` handler 写法
- JSON 序列化
- 单元测试 + 表驱动测试
- 测试覆盖率

### 详细步骤（将在 Phase 1 开始时展开）

1. pkg/logger — zap 封装
2. pkg/config — viper 封装
3. pkg/errors — 统一错误码
4. pkg/health — 健康检查 HTTP handler
5. pkg/grpcx — gRPC 拦截器（超时/熔断/重试）

---

## Phase 2: 基础设施搭建

### 为什么

没有 MySQL/Redis/Kafka，服务跑不起来。Docker Compose 一键启动所有基础设施，本地开发不用手动安装。

### 详细步骤（届时展开）

1. 完善 `docker-compose.infra.yml`
2. 数据库初始化脚本（每个服务独立 Database）
3. Kafka topic 创建脚本
4. 验证：启动基础设施 → 连接测试

---

## 后续 Phase

Phase 3 ~ 19 的详细计划将在到达对应阶段时编写，避免过早设计导致返工。每个 Phase 展开时遵循相同格式：Why → What → How → Steps。

---

## 审查 Checklist

每次审查你的代码时，我会关注：

| 类别 | 检查点 |
|------|--------|
| 正确性 | 功能是否按方案实现？边界条件是否处理？ |
| Go 惯用法 | 命名是否规范？error 是否正确处理？defer 是否用在正确位置？ |
| 测试 | 是否覆盖了正常路径和关键错误路径？ |
| 安全 | 输入校验？SQL 参数化？ |
| 结构 | 是否符合 `cmd/` / `internal/` 的边界约定？ |

---

*Phase 0 是起点。准备好了告诉我，我们开始第一步。*
