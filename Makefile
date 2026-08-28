# Makefile — 本地开发工作流入口：proto 生成、lint、测试、基础设施启停、数据库迁移、镜像构建
# 核心目标：proto / lint / test / build / dev-up / dev-down / migrate-up / docker-build / docker-push

.PHONY: help proto proto-breaking proto-docs lint test build clean setup dev-up dev-down migrate-up migrate-down docker-build docker-push helm-sync-migrations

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

test: ## 运行所有测试（各服务在自身模块上下文执行；无 Go 代码的服务自动跳过）
	@set -e; \
	for svc in services/*/; do \
		if ! find $$svc/cmd -name '*.go' -print -quit 2>/dev/null | grep -q .; then \
			echo "Skipping $$svc (no Go code yet)"; continue; \
		fi; \
		echo "Testing $$svc..."; \
		(cd $$svc && go test ./... -count=1 -short -race) || exit 1; \
	done
	@echo "Testing pkg/..."
	go test ./pkg/... -count=1 -short -race

# 本地 Go 编译（生成 services/<svc>/<svc> 可执行文件，供本地 `go run`/调试）
# 注意：与 docker-build 不同 —— `build` 不产出 Docker 镜像，仅生成二进制；
#  CI 构建请用 docker-build（产出 ghcr.io/ceramic-trade/<svc> 镜像供 K8s 部署）。
build: ## 构建所有服务（本地 Go 编译；cmd/ 尚无 Go 代码的服务自动跳过）
	@for svc in services/*/; do \
		if ! find $$svc/cmd -name '*.go' -print -quit 2>/dev/null | grep -q .; then \
			echo "Skipping $$svc (no Go code in cmd/ yet)"; continue; \
		fi; \
		echo "Building $$svc..."; \
		(cd $$svc && go build ./cmd/...) || exit 1; \
	done

clean: ## 清理构建产物
	@find services -name '*.exe' -delete
	@find services -name '*.test' -delete
	@find services -type f -executable -not -name '*.sh' -not -name '*.js' -path '*/cmd/*' -delete 2>/dev/null || true

setup: ## 初始化本地开发环境（cp .env.example → .env，不覆盖已有文件）
	@if [ ! -f .env ]; then cp .env.example .env && echo "Created .env"; else echo ".env already exists, skipping"; fi
	@for svc in services/*/.env.example; do \
		dir=$$(dirname $$svc); \
		if [ ! -f "$$dir/.env" ]; then cp "$$svc" "$$dir/.env" && echo "Created $$dir/.env"; \
		else echo "$$dir/.env already exists, skipping"; fi; \
	done
	@echo "Setup complete. Edit .env files for secrets before running docker compose up."

# === 基础设施（docker-compose.infra.yml） ===

dev-up: ## 启动基础设施栈（MySQL/Redis/Kafka/MongoDB/MinIO/ES/Filebeat/Jaeger/Prometheus/Grafana）
	docker compose -f docker-compose.infra.yml up -d

dev-down: ## 停止基础设施栈
	docker compose -f docker-compose.infra.yml down

# === 数据库迁移（CI1：本地分批执行，K8s 走 Helm hook Job） ===

# 批量 1：无上游依赖的服务，schema 不引用其他服务表，可并行执行
# user-svc 是基础（其他服务记录 created_by），但它不依赖别人所以放在 batch1
MIGRATE_BATCH1 := user-svc product-svc coupon-svc payment-svc ca-svc
# 批量 2：依赖 batch1 迁移完成后的 schema，必须串行（需求 §13.10 顺序：
# sourcing(6) → order(7) → contract(8) → review(9) → notify(10)）
MIGRATE_BATCH2 := sourcing-svc order-svc contract-svc review-svc notify-svc

# DSN 从 .env 读取（MIGRATE_DSN_<SERVICE>，见 .env.example），shell 间接展开取值；
# 未设置对应 DSN 的服务自动跳过（骨架期 migrations/ 为空属正常）
migrate-up: ## 本地分批执行数据库迁移（batch 1 并行 → batch 2 串行）
	@set -a; [ -f ./.env ] && . ./.env; set +a; \
	echo "=== Batch 1: $(MIGRATE_BATCH1) (并行) ==="; \
	for svc in $(MIGRATE_BATCH1); do \
		var="MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)"; \
		dsn=$$(eval echo \"\$$$$var\"); \
		if [ -z "$$dsn" ]; then echo "Skipping $$svc ($$var not set)"; continue; fi; \
		echo "Migrating $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$dsn" up) & \
	done; \
	wait; \
	echo "=== Batch 2: $(MIGRATE_BATCH2) (串行) ==="; \
	for svc in $(MIGRATE_BATCH2); do \
		var="MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)"; \
		dsn=$$(eval echo \"\$$$$var\"); \
		if [ -z "$$dsn" ]; then echo "Skipping $$svc ($$var not set)"; continue; fi; \
		echo "Migrating $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$dsn" up) || exit 1; \
	done; \
	echo "All migrations completed."

migrate-down: ## 回滚最后一次迁移（仅当前服务；批量回滚需逐服务手动执行）
	@set -a; [ -f ./.env ] && . ./.env; set +a; \
	for svc in $(MIGRATE_BATCH1) $(MIGRATE_BATCH2); do \
		var="MIGRATE_DSN_$$(echo $$svc | tr a-z- A-Z_)"; \
		dsn=$$(eval echo \"\$$$$var\"); \
		if [ -z "$$dsn" ]; then echo "Skipping $$svc ($$var not set)"; continue; fi; \
		echo "Rolling back $$svc..."; \
		(cd services/$$svc && migrate -path migrations -database "$$dsn" down 1) || exit 1; \
	done

# === 镜像构建与推送（CI1：GHCR） ===

# 构建前必须先生成 proto 代码（Dockerfile COPY proto/，proto/gen 不提交 git）
docker-build: proto ## 构建所有服务镜像（ghcr.io/ceramic-trade/<service>；cmd/ 无代码的服务自动跳过）
	@for svc in services/*/; do \
		name=$$(basename $$svc); \
		if ! find $$svc/cmd -name '*.go' -print -quit 2>/dev/null | grep -q .; then \
			echo "Skipping $$name (no Go code in cmd/ yet)"; continue; \
		fi; \
		echo "Building $$name..."; \
		docker build -t ghcr.io/ceramic-trade/$$name:latest -f $$svc/Dockerfile . || exit 1; \
	done

# Helm chart 的 migrations ConfigMap 数据源在 chart 内（Helm .Files 无法读 chart 外文件），
# 提交 helm 部署前需先执行本目标同步各服务迁移 SQL
helm-sync-migrations: ## 同步 services/<svc>/migrations/*.sql 到 helm/ceramic-trade/migrations/
	@for svc in $(MIGRATE_BATCH1) $(MIGRATE_BATCH2); do \
		[ "$$svc" = "notify-svc" ] && continue; \
		mkdir -p helm/ceramic-trade/migrations/$$svc; \
		rm -f helm/ceramic-trade/migrations/$$svc/*.sql; \
		cp services/$$svc/migrations/*.sql helm/ceramic-trade/migrations/$$svc/ 2>/dev/null || true; \
	done
	@echo "Migrations synced to helm/ceramic-trade/migrations/"

docker-push: ## 推送所有服务镜像到 GHCR
	@for svc in services/*/; do \
		name=$$(basename $$svc); \
		echo "Pushing $$name..."; \
		docker push ghcr.io/ceramic-trade/$$name:latest || exit 1; \
	done
