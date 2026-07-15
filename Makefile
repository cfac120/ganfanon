# Makefile — 本地开发工作流入口：proto 生成、lint、测试、基础设施启停、数据库迁移、镜像构建
# 核心目标：proto / lint / test / build / dev-up / dev-down / migrate-up / docker-build / docker-push

.PHONY: help proto proto-breaking  proto-docs lint test build clean dev-up dev-down migrate-up migrate-down docker-build docker-push

help: ## 显示帮助
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

proto: ## 生成 Proto 代码
	@echo "Running buf lint..."
	cd proto && buf lint
	@echo "Running buf generate..."
	cd proto && buf generate
	@echo "Proto generation complete."

proto-breaking: ## 对比 main 分支检测 breaking change
	cd proto && buf breaking --against '.git#branch=main'

proto-docs:
	mkdir -p docs/grpc
	cd proto && buf generate --template buf.gen.docs.yaml
	@echo "gRPC docs generated to docs/grpc"

lint: ## 运行 lint
	golangci-lint run ./...

test: ## 运行所有测试
	go test ./... -count=1 -short -race

# 本地 Go 编译（生成 services/<svc>/<svc> 可执行文件，供本地 `go run`/调试）
# 注意：与 docker-build 不同 —— `build` 不产出 Docker 镜像，仅生成二进制；
#  CI 构建请用 docker-build（产出 ghcr.io/ceramic-trade/<svc> 镜像供 K8s 部署）。
build: ## 构建所有服务（本地 Go 编译）
	@for svc in services/*/; do \
		echo "Building $$svc..."; \
		(cd $$svc && go build ./cmd/) || exit 1; \
	done

clean: ## 清理构建产物
	@find services -name '*.exe' -delete
	@find services -name '*.test' -delete
	@find services -type f -executable -not -name '*.sh' -not -name '*.js' -path '*/cmd/*' -delete 2>/dev/null || true

# === 基础设施（docker-compose.infra.yml） ===

dev-up: ## 启动基础设施栈（MySQL/Redis/Kafka/MongoDB/MinIO/ES/Filebeat/Jaeger/Prometheus/Grafana）
	docker compose -f docker-compose.infra.yml up -d

dev-down: ## 停止基础设施栈
	docker compose -f docker-compose.infra.yml down

# === 数据库迁移（CI1：本地分批执行，K8s 走 Helm hook Job） ===

# 批量 1：无上游依赖的服务，schema 不引用其他服务表，可并行执行
# user-svc 是基础（其他服务记录 created_by），但它不依赖别人所以放在 batch1
MIGRATE_BATCH1 := user-svc product-svc coupon-svc payment-svc ca-svc
# 批量 2：依赖上游服务已存在的表（如 order-svc 引用 product-svc 冗余字段），必须串行
# 顺序：order → sourcing → contract → review → notify（越靠后依赖链越长）
MIGRATE_BATCH2 := order-svc sourcing-svc contract-svc review-svc notify-svc

migrate-up: ## 本地分批执行数据库迁移（batch 1 并行 → batch 2 串行）
	@echo "=== Batch 1: $(MIGRATE_BATCH1) (并行) ==="
	@for svc in $(MIGRATE_BATCH1); do \
		echo "Migrating $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)" up) & \
	done; \
	wait
	@echo "=== Batch 2: $(MIGRATE_BATCH2) (串行) ==="
	@for svc in $(MIGRATE_BATCH2); do \
		echo "Migrating $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)" up) || exit 1; \
	done
	@echo "All migrations completed."

migrate-down: ## 回滚最后一次迁移（仅当前服务；批量回滚需逐服务手动执行）
	@for svc in $(MIGRATE_BATCH1) $(MIGRATE_BATCH2); do \
		echo "Rolling back $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)" down 1) || exit 1; \
	done

# === 镜像构建与推送（CI1：GHCR） ===

docker-build: ## 构建所有服务镜像（ghcr.io/ceramic-trade/<service>）
	@for svc in services/*/; do \
		name=$$(basename $$svc); \
		echo "Building $$name..."; \
		docker build -t ghcr.io/ceramic-trade/$$name:latest -f $$svc/Dockerfile . || exit 1; \
	done

docker-push: ## 推送所有服务镜像到 GHCR
	@for svc in services/*/; do \
		name=$$(basename $$svc); \
		echo "Pushing $$name..."; \
		docker push ghcr.io/ceramic-trade/$$name:latest || exit 1; \
	done
