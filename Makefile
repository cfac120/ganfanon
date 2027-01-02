# Makefile — 本地开发工作流入口：proto 生成、lint、测试、基础设施启停、数据库迁移、镜像构建
# 核心目标：proto / swag / lint / test / build / dev-up / dev-down / migrate-up / docker-build / docker-push

.PHONY: help proto proto-breaking proto-docs swag lint test build clean setup dev-up dev-down migrate-up migrate-down mongo-init docker-build docker-push helm-sync-migrations ensure-golangci-lint ensure-swag compose-up-wait e2e-verify-assets e2e-rpc-evidence e2e-smoke e2e e2e-timetravel e2e-disruptive e2e-daily-quick e2e-longrun e2e-disruptive-longrun

# 镜像 tag（R520-2 / CI4）：CI 产出 `:<sha>` + `:latest`；staging/prod 的 `:staging` / `:stable` 为
# 手动 promotion：`make docker-build TAG=stable && make docker-push TAG=stable`（缺省 latest = dev）
TAG ?= latest

# 工具链 fail-fast：本地 go 低于 go.work/go.mod 的 1.26.3 时立即报错（"requires go >= 1.26.3"），
# 而非 GOTOOLCHAIN=auto 联网下载工具链（synctest 测试依赖 1.25+，曾出现下载超时）。
# docker-build 用容器内工具链（golang:1.26-alpine），不受本变量影响。
export GOTOOLCHAIN := local

help: ## 显示帮助
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

proto: ## 生成 Proto 代码
	@echo "Running buf lint..."
	cd proto && buf lint
	@echo "Running buf generate..."
	cd proto && buf generate
	@echo "Proto generation complete."

proto-breaking: ## 对比 main 分支检测 breaking change（against 写法须与 .github/workflows/ci.yml 的 proto-check 一致）
	cd proto && buf breaking --against '../.git#branch=main,subdir=proto'

proto-docs:
	mkdir -p docs/grpc
	cd proto && buf generate --template buf.gen.docs.yaml
	@echo "gRPC docs generated to docs/grpc"

SWAG_VERSION := v2.0.0-rc6
SWAG_DIRS := services/gateway/internal/proxy,services/user-svc/cmd,services/user-svc/internal/handler,services/product-svc/cmd,services/product-svc/internal/handler,services/order-svc/cmd,services/order-svc/internal/handler,services/sourcing-svc/cmd,services/sourcing-svc/internal/handler,services/notify-svc/cmd,services/notify-svc/internal/handler

ensure-swag:
	@go install github.com/swaggo/swag/v2/cmd/swag@$(SWAG_VERSION)

swag: ensure-swag ## 聚合六个 REST 服务的 OpenAPI 3.1 文档（生成物不入库）
	@mkdir -p docs/api
	@rm -f docs/api/swagger.json docs/api/openapi.json
	swag init -d $(SWAG_DIRS) -g docs.go --parseDependency --parseInternal --v3.1 --outputTypes json -o docs/api
	@test -f docs/api/swagger.json
	@mv docs/api/swagger.json docs/api/openapi.json
	@python3 -c 'import json; d=json.load(open("docs/api/openapi.json")); assert d.get("openapi")=="3.1.0" and d.get("paths"), "invalid OpenAPI output"'
	@echo "OpenAPI 3.1 generated at docs/api/openapi.json"

# golangci-lint 版本 pin：与 .github/workflows/ci.yml lint job 的 GOLANGCI_LINT_VERSION 精确对齐
#（唯一权威源在 ci.yml env 段；升级 CI 版本时须同步本处）。v1 与 v2 的 linter 集合 / 默认值 / 配置
# 格式均不同，混用会导致本地结果与 CI 不一致。
GOLANGCI_LINT_VERSION := v2.12.2

# 本机直连 GitHub releases 下载 golangci-lint 二进制会超时，改用 go install 经 GOPROXY
#（goproxy.cn）安装——与仓库其余工具链（buf / protoc-gen-go / migrate）同一安装路径；
# 已装对版本时 go install 为秒级 no-op，lint 日常调用不受影响。
# 注意 v?：v1 输出 "has version v1.64.8"，v2 输出 "has version 2.12.2"（无 v 前缀），
# 尾随空格防止 v2.12.2 误匹配 v2.12.20 类版本。
ensure-golangci-lint:
	@if ! golangci-lint version 2>/dev/null | grep -q "has version v\?$(patsubst v%,%,$(GOLANGCI_LINT_VERSION)) "; then \
		echo "Installing golangci-lint $(GOLANGCI_LINT_VERSION) via go install (GOPROXY)..."; \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION); \
	fi

lint: ensure-golangci-lint ## 运行 lint（全部 Go module；各服务在自身模块上下文执行）
	@set -e; \
	for svc in services/*/; do \
		echo "Linting $$svc..."; \
		(cd $$svc && golangci-lint run ./...) || exit 1; \
	done
	@echo "Linting pkg/..."
	cd pkg && golangci-lint run ./...
	@echo "Linting proto/..."
	cd proto && golangci-lint run ./...
	@echo "Linting web/..."
	cd web && golangci-lint run ./...
	@echo "Linting e2e/ (独立 module, GOWORK=off)..."
	cd e2e && GOWORK=off golangci-lint run ./...

test: ## 运行全部 Go module 测试（各服务在自身模块上下文执行）
	@set -e; \
	for svc in services/*/; do \
		echo "Testing $$svc..."; \
		(cd $$svc && go test ./... -count=1 -short -race) || exit 1; \
	done
	@echo "Testing pkg/..."
	go test ./pkg/... -count=1 -short -race
	@echo "Testing proto/..."
	go test ./proto/... -count=1 -short -race
	@echo "Testing web/..."
	go test ./web/... -count=1 -short -race

# 本地 Go 编译检查（-o /dev/null，不留可执行文件）。
# 注意：与 docker-build 不同 —— `build` 不产出 Docker 镜像，仅生成二进制；
#  CI 构建请用 docker-build（产出 ghcr.io/cfac120/<svc> 镜像供 K8s 部署）。
build: ## 构建所有服务（本地 Go 编译）
	@set -e; \
	for svc in services/*/; do \
		echo "Building $$svc..."; \
		(cd $$svc && go build -o /dev/null ./cmd/...) || exit 1; \
	done

clean: ## 清理构建产物
	@find services -name '*.exe' -delete
	@find services -name '*.test' -delete
	@find services -type f -executable -not -name '*.sh' -not -name '*.js' -path '*/cmd/*' -delete 2>/dev/null || true

# === E2E 黑盒测试（独立 module，GOWORK=off；不含在 make test 中，须显式运行）===
# 总述 §5.2：显式列包、-p=1 串行；运行前置 = 全栈已按准备链启动。
# 一轮 = 一次 make 调用：请求 e2e* 目标且未显式给 E2E_RUN_ID 时，在此生成一次并导出给各 go test 进程，
# 使 -p=1 下各包共享同一 RunID（证据落单一 tmp/e2e/<RunID>）；工厂按测试进程分配序号偏移，避免跨包重号。
# 仅 e2e* 目标才求值（其它 make 目标不跑 shell）；直接调 go test 没有这层入口，各包进程各生成一个 RunID。
ifneq ($(filter e2e%,$(MAKECMDGOALS)),)
ifeq ($(origin E2E_RUN_ID),undefined)
E2E_RUN_ID := $(shell date -u +%y%m%d$$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n'))
endif
export E2E_RUN_ID
endif

e2e-verify-assets: ## 入库媒体资产规格自检（不启动业务栈；只查规格不查许可）
	python3 e2e/tools/verify_assets.py e2e/testdata/media

# 阶段 8 RPC 双侧证据：每轮按当前 commit 重取，避免本地陈旧文件或跨 commit 拼接。
e2e-rpc-evidence: ## 生成 RPC 直接契约/集成证据（须全栈已启动；仅标准库工具）
	python3 e2e/tools/rpc_evidence.py

# 运行前置（总述 §5.4：必需项缺失即 Fatal、不 Skip）：全栈已按准备链启动并已 seedadmin，且须导出
#   E2E_BOOTSTRAP_ADMIN_EMAIL / E2E_BOOTSTRAP_ADMIN_PASSWORD（引导管理员入口身份）
#   E2E_JWT_SECRET（伪造 token 用例自造 token）：与业务容器验签密钥同一把，取法同 CI 的 e2e job——
#     export E2E_JWT_SECRET="$(grep -m1 '^JWT_SECRET=' services/user-svc/.env | cut -d= -f2-)"
# 密钥与口令只留在环境里，不回显、不落证据（纪律 5）。
e2e-smoke: ## 已启动环境上跑最小冒烟（独立 e2e module，串行）
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=5m ./smoke

# 普通完整套件（总述 §5.2）：显式列包（不用 ./...）、-p=1 串行、-timeout=50m；
# 不含 ./timetravel、./disruptive、./longrun（它们在能力开关关闭时按设计失败、不 Skip）。
# -timeout 按包计（2026-12-24 由 30m 上调到 40m；2026-12-25 阶段 8 加入 contract 后重算为 50m）：
# journey 实测 1521.5–1711.1s（固定等待下界 >510s：长等待批 360s、IDN-006 >60s、WS 时钟 90s）。
# contract 预算推导（阶段 8，串行、无 t.Parallel；2026-12-26 R2 复审后按实际用例数重算）：
# 完整资源 setup 15×~70s + 轻量 setup 7×~40s ≈ 1330s（R2：CSP 逐条覆盖页面表须业务资源、由轻量改完整；
# 伪造 XFF 由裸 Kit 改轻量 setup 以取签章资源）；寻源链路懒建 9×~40s ≈ 360s；
# E10① 每日上限文案须同邮箱当日第 11 次发送、前 10 次每次间隔 60s 的**真实等待下界 600s**
# （03 §8.4 构造口径，不可压缩）；WS 205 条消息 + 补拉 ≈ 60s；限流/伪造 XFF 末尾等桶恢复 ≈ 30s；
# R2 新增断言（写操作回读、页面表 31 次导航、签章对照、Dashboard 分组构造、负向有界等待）≈ 60s
# → 合计 ≈ 2440s（41 分钟），50m 留 ~9 分钟调度与重试余量（上一轮实测 contract 1766.2s）。
# 加时不是为消红：等待下界由需求构造方式决定。
# resilience 预算推导（阶段 9，串行、无 t.Parallel；-timeout 按包计）：11 类并发/重放用例各含身份 fixture
# 与齐射（每类 ~5–15s）≈ 120s；第 11 类 45 个 PR 端点探针共享底座 ≈ 130s + 两处 OTP 60s 冷却真实等待
# （reset-password 一次性口令、password-reset 单次消费）≈ 120s + 寻源链路懒建 ≈ 10s → 基础合计 ≈ 380s。
# ② 类与指派另有 12 组「改值产生正向审计 marker → 还原 → 查重放 trace」步骤，单 组等待上界 45s
#（2026-12-30 起每组另加 2s 审计乱序窗口，合计 +24s），极端串行上界另加 540s，合计按 ≈950s（~16 分钟）预留；
# 实测：定向整包 384s、完整环境轮 s9fix0016 为 352.840s，50m 上限留足余量。
# 第 1 类同键齐射败者续跑的最坏上界未计入上式：每个非 200 响应各一次 45s 有界重试，6 并发下最坏 5×45s=225s。
# 第 10 类自 2026-12-30 起新增「先付款后签章」子用例（CR5 已付款补推进）：一次下单 + 定金支付单收敛
# + 首次签章补推进 + 4 并发签章重放 ≈ 30s；轮末另把本用例创建的在岗销售/供应商置 disabled
# （每用例 ~1–10 次 /status 请求，经两层限速）。
# 截止后/故障注入端点标 BLOCKED（./timetravel、./disruptive，阶段 12 回填），不在本套件构造。
# observability 预算推导（阶段 10，串行、无 t.Parallel；-timeout 按包计）：OBS-001 / OBS-002 / GC46
# 各含轻量身份 setup ~40s；OBS-001 签章链路 + #6 inbox / Jaeger 拓扑 / 指标 scrape 收敛各 ≤45s 有界等待
# ≈ 190s 上界；OBS-002 4xx 批 + 两类媒体拒绝指标收敛（各 ≤45s）≈ 250s 上界；GC46 18 项 canary
# 双层检索 + 两条负向 + app 阳性对照 ≈ 130s；BLOCKED 登记 + L18 对账 ≈ 25s → 合计上界 ≈ 640s（~11 分钟），
# 50m 上限留足余量。Prometheus scrape_interval=15s，指标差值断言的等待下界由抓取间隔决定（非加时消红）。
# 停服务/改配置子用例（OBS-002 disruptive 三支 + OBS-003）只登记 BLOCKED，阶段 12 ./disruptive 回填。
# 依赖 e2e-verify-assets 与 e2e-rpc-evidence（后者逐轮重取 RPC 直接证据，防陈旧引用）。
# 当前已建成的包为 internal / smoke / journey / contract / resilience / observability（阶段 10 追加）。
e2e: e2e-verify-assets e2e-rpc-evidence ## 普通完整套件（独立 e2e module，串行；不含 timetravel/disruptive/longrun）
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=50m ./internal/... ./smoke ./journey ./contract ./resilience ./observability

# 时间推进 profile（总述 §5.2）：仅数据回拨并等真实 leader/cron，须 E2E_ALLOW_TIME_FIXTURES=true、
# E2E_ENV_DISPOSABLE=true、时间写账号 DSN（E2E_TIME_DSN_<SVC>，按阶段 11 授权表清单仅清单内各表 SELECT+UPDATE）。
e2e-timetravel:
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=60m ./timetravel

# disruptive profile（总述 §5.2 / 04 §12.2，仅本地）：停/重启/扩缩服务、删 Redis 键、改配置、双副本双密钥；
# 须 E2E_ALLOW_DISRUPTION=true + 本地一次性可丢弃环境，含回拨的子项另加 E2E_ALLOW_TIME_FIXTURES=true。
# 包尚未建成前按设计失败（不 Skip）；-timeout=2h 覆盖 >1h 长等待尾巴及其余故障场景。
e2e-disruptive:
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=2h ./disruptive

# 每日任务快速路径（04 §12.2 第 9 项）：仅选 TestDisruptive_DailyQuick（PR10/U22/PR14），沿用 disruptive
# 全部开关、Redis 自检与恢复清理；PR10 在上海时间 <00:30 时前置失败而非静默等待。-timeout=15m。
e2e-daily-quick:
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=15m -run '^TestDisruptive_DailyQuick$$' ./disruptive

# 长时运行 profile（总述 §5.2 / 覆盖台账 D.2 的 7 项，P1）：须 E2E_ALLOW_LONG_RUN=true + 本地独占环境
# （E2E_ENV_EXCLUSIVE=true）；关闭即失败、不 Skip，另核 loopback/RunID/证据目录/断点续跑；恢复清理的注册
# 与核验随阶段 12 场景一并落地（阶段 11 只建能力，本包暂无场景用例）。-timeout=60h 覆盖 ≥48h 监控窗口。
# 不解锁其他能力开关。
e2e-longrun:
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=60h ./longrun

# 跨天 disruptive 专项（覆盖台账 D.2 PR10 次日重试 + event_id 复用）：须同时 E2E_ALLOW_DISRUPTION=true
# 与 E2E_ALLOW_LONG_RUN=true，跨天独占，仅执行 TestDisruptive_PR10NextDayRetry，不与其他套件混跑。-timeout=60h。
e2e-disruptive-longrun:
	cd e2e && GOWORK=off go test -p=1 -count=1 -timeout=60h -run '^TestDisruptive_PR10NextDayRetry$$' ./disruptive

setup: ## 初始化本地开发环境（cp .env.example → .env，不覆盖已有文件）
	@if [ ! -f .env ]; then cp .env.example .env && echo "Created .env"; else echo ".env already exists, skipping"; fi
	@# 日志卷挂载锚点：由开发者身份预创建（容器以 ${HOST_UID} 运行，见 docker-compose.yml；INF7）
	@mkdir -p logs && echo "logs/ ready for the shared log volume"
	@for svc in services/*/.env.example; do \
		dir=$$(dirname $$svc); \
		if [ ! -f "$$dir/.env" ]; then cp "$$svc" "$$dir/.env" && echo "Created $$dir/.env"; \
		else echo "$$dir/.env already exists, skipping"; fi; \
	done
	@# GC43-B 必填密钥：ca-svc / payment-svc 的 .env.example 刻意留空（GC43「无默认值」），照 docker-compose.yml
	@# 头部的用法链直接 `docker compose up` 会在这两个服务启动失败（cmd/config.go 空值即 fail-fast）。
	@# 故首次 setup 生成一次性随机值（仅落本地 .env，不入库）；已有非空值则跳过。
	@if [ -f services/ca-svc/.env ] && grep -q '^CA_MASTER_KEY=$$' services/ca-svc/.env; then \
		key=$$(openssl rand -base64 32); \
		sed -i.bak "s|^CA_MASTER_KEY=$$|CA_MASTER_KEY=$$key|" services/ca-svc/.env && rm -f services/ca-svc/.env.bak; \
		echo "Generated one-off CA_MASTER_KEY (base64 32B) in services/ca-svc/.env"; \
	else echo "services/ca-svc/.env: CA_MASTER_KEY 已设置或文件不存在，跳过"; fi
	@if [ -f services/payment-svc/.env ] && grep -q '^PAYMENT_HMAC_KEY=$$' services/payment-svc/.env; then \
		key=$$(openssl rand -hex 32); \
		sed -i.bak "s|^PAYMENT_HMAC_KEY=$$|PAYMENT_HMAC_KEY=$$key|" services/payment-svc/.env && rm -f services/payment-svc/.env.bak; \
		echo "Generated one-off PAYMENT_HMAC_KEY (原始字节 64 ≥32B) in services/payment-svc/.env"; \
	else echo "services/payment-svc/.env: PAYMENT_HMAC_KEY 已设置或文件不存在，跳过"; fi
	@echo "Setup complete. Edit .env files for secrets before running docker compose up."

# === 基础设施（docker-compose.infra.yml） ===

dev-up: ## 启动基础设施并有界等待健康（含一次性初始化容器）
	@$(MAKE) --no-print-directory compose-up-wait FILE=docker-compose.infra.yml TIMEOUT=300

# 通用：启动 compose 项目并自行轮询等待就绪。
# **不用 `docker compose up --wait`**（compose v5.0.2）：`--wait` 在「最后一个
# `depends_on: service_completed_successfully` 的 init 容器退出」事件时**立即评估**，而 filebeat
# 正是等 `es-init` 完成才启动（INF2：Filebeat 等待 ILM 与索引模板预创建），此刻它的 healthcheck
# （`interval: 30s`）尚未首次执行、状态为 `starting` → 被判失败，**且不打印任何原因**（exit 1，
# 而其余 14 个容器全部 healthy / exited 0）。`--wait-timeout` 与 `--scale filebeat=0` 均无法规避。
# 改为自行轮询：长生命周期服务须 `running` +（`healthy` 或无 healthcheck），一次性容器须 `exited 0`；
# 遇 `unhealthy` / 非 0 退出 / `restarting` / `dead` 立即失败，`starting` 继续等，超时报错。
# 用法：make compose-up-wait FILE=docker-compose.infra.yml [ARGS="--build"] [TIMEOUT=300]
FILE ?= docker-compose.infra.yml
ARGS ?=
TIMEOUT ?= 300
compose-up-wait:
	docker compose -f $(FILE) up -d $(ARGS)
	@set -e; \
	deadline=$$(( $$(date +%s) + $(TIMEOUT) )); \
	while :; do \
	  bad=0; pending=0; \
	  for c in $$(docker compose -f $(FILE) ps -aq); do \
	    st=$$(docker inspect -f '{{.State.Status}}' $$c); \
	    hs=$$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' $$c); \
	    ec=$$(docker inspect -f '{{.State.ExitCode}}' $$c); \
	    nm=$$(docker inspect -f '{{.Name}}' $$c | sed 's|^/||'); \
	    if [ "$$st" = "running" ]; then \
	      if [ "$$hs" = "unhealthy" ]; then echo "  $$nm: unhealthy"; bad=1; \
	      elif [ "$$hs" = "starting" ]; then pending=1; fi; \
	    elif [ "$$st" = "exited" ]; then \
	      if [ "$$ec" != "0" ]; then echo "  $$nm: exited $$ec"; bad=1; fi; \
	    elif [ "$$st" = "restarting" ] || [ "$$st" = "dead" ]; then \
	      echo "  $$nm: $$st（崩溃循环 / 已停止，不空等超时）"; bad=1; \
	    else pending=1; fi; \
	  done; \
	  if [ $$bad -eq 1 ]; then \
	    echo "ERROR: 存在失败服务（unhealthy / 非 0 退出 / restarting / dead），逐个打印状态与日志尾部："; \
	    for c in $$(docker compose -f $(FILE) ps -aq); do \
	      st=$$(docker inspect -f '{{.State.Status}}' $$c); \
	      hs=$$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' $$c); \
	      ec=$$(docker inspect -f '{{.State.ExitCode}}' $$c); \
	      nm=$$(docker inspect -f '{{.Name}}' $$c | sed 's|^/||'); \
	      if { [ "$$st" = "running" ] && [ "$$hs" = "unhealthy" ]; } \
	         || { [ "$$st" = "exited" ] && [ "$$ec" != "0" ]; } \
	         || [ "$$st" = "restarting" ] || [ "$$st" = "dead" ]; then \
	        echo "===== $$nm (state=$$st health=$$hs exit=$$ec) ====="; \
	        echo "--- healthcheck 最近几次结果（docker logs 看不到 healthcheck 的输出）---"; \
	        docker inspect -f '{{range .State.Health.Log}}--- exit={{.ExitCode}} ---{{"\n"}}{{.Output}}{{"\n"}}{{end}}' "$$nm" 2>&1 | tail -30 || true; \
	        echo "--- 容器日志尾部 ---"; \
	        docker logs --tail 60 "$$nm" 2>&1 | tail -60 || true; \
	      fi; \
	    done; \
	    exit 1; \
	  fi; \
	  if [ $$pending -eq 0 ]; then echo "  全部服务就绪（$(FILE)）"; exit 0; fi; \
	  if [ $$(date +%s) -ge $$deadline ]; then \
	    echo "ERROR: $(TIMEOUT)s 内未全部就绪，当前状态："; \
	    docker compose -f $(FILE) ps -a; exit 1; \
	  fi; \
	  sleep 3; \
	done

dev-down: ## 停止基础设施栈
	docker compose -f docker-compose.infra.yml down

# === 数据库迁移（CI1：本地分批执行，K8s 走 Helm hook Job） ===

# 分批 / 重试 / 就绪门口径见需求 DP3、DP3a，唯一实现在 scripts/migrate.sh
# （batch1 并行 -> batch2 串行；notify-svc 走 MongoDB 索引初始化，不在 MySQL 批内）。
# 本变量供 helm-sync-migrations 使用，须与 scripts/migrate.sh 的 batch 列表保持一致。
MIGRATE_SERVICES := user-svc product-svc payment-svc ca-svc sourcing-svc order-svc

# DSN 从 .env 读取（MIGRATE_DSN_<SERVICE>，见 .env.example），脚本内按变量名间接取值；
# 未设置对应 DSN 时本地可按需跳过；CI 以 MIGRATE_REQUIRE_DSN=1 禁止有 SQL 却空跑。
migrate-up: ## 本地分批执行数据库迁移（batch1 并行 -> batch2 串行，带重试）
	@scripts/migrate.sh up

migrate-down: ## 回滚最后一次迁移（batch2 逆序 -> batch1，每服务回滚一步）
	@scripts/migrate.sh down

# === MongoDB 索引初始化（notify-svc；需求 CI1 / INF4 / notify-svc N17） ===

# 幂等重放 scripts/init-mongo.js 到本地 mongodb 容器，与 K8s 侧的迁移 hook Job 同款口径
# （应用账号 + MONGO_SKIP_USER_INIT=1，只建索引不建号）。compose 只在空卷首次启动时执行 initdb，
# 改脚本后对既有卷必须经本目标重放，否则本地库缺索引、与 K8s 不一致；migrate.sh 不含本步。
# 脚本内容经 --eval 从宿主机当前文件传入：compose 的单文件 bind mount（/docker-entrypoint-initdb.d/01-users.js）
# 绑定的是 inode，宿主机以「写临时文件 + rename」替换脚本后，长期运行的容器里仍是旧文件，
# 不可让本目标执行容器内挂载路径。MONGO_URI 取自仓库根 .env（容器内 localhost 即 mongod 本机）。
MONGO_URI ?= $(shell sed -n 's/^MONGO_URI=//p' .env 2>/dev/null)

mongo-init: ## 幂等重放 MongoDB 索引初始化脚本（notify-svc；等价 K8s 的迁移 hook Job）
	@if [ -z "$(MONGO_URI)" ]; then echo "MONGO_URI 未设置（仓库根 .env）" >&2; exit 1; fi
	@docker compose -f docker-compose.infra.yml exec -T -e MONGO_SKIP_USER_INIT=1 mongodb \
		mongosh "$(MONGO_URI)" --quiet --eval "$$(cat scripts/init-mongo.js)"

# === 镜像构建与推送（CI1：GHCR） ===
# registry 与 values.yaml global.image.registry / CI push 保持一致（ghcr.io/cfac120）

# 构建前必须先生成 proto 代码与 OpenAPI 文档（生成物均不提交 git）。
docker-build: proto swag ## 构建所有服务镜像（ghcr.io/cfac120/<service>:$(TAG)）
	@set -e; \
	for svc in services/*/; do \
		name=$$(basename $$svc); \
		echo "Building $$name..."; \
		docker build --build-arg GOPROXY=$$(go env GOPROXY) -t ghcr.io/cfac120/$$name:$(TAG) -f $$svc/Dockerfile . || exit 1; \
	done

# Helm chart 的 migrations ConfigMap 数据源在 chart 内（Helm .Files 无法读 chart 外文件），
# 提交 helm 部署前需先执行本目标同步各服务迁移 SQL
helm-sync-migrations: ## 同步 services/<svc>/migrations/*.sql 到 helm/ceramic-trade/migrations/
	@for svc in $(MIGRATE_SERVICES); do \
		mkdir -p helm/ceramic-trade/migrations/$$svc; \
		rm -f helm/ceramic-trade/migrations/$$svc/*.sql; \
		cp services/$$svc/migrations/*.sql helm/ceramic-trade/migrations/$$svc/ 2>/dev/null || true; \
	done
	@echo "Migrations synced to helm/ceramic-trade/migrations/"

docker-push: ## 推送所有服务镜像到 GHCR（ghcr.io/cfac120/<service>:$(TAG)；TAG=stable 即 promotion）
	@set -e; \
	for svc in services/*/; do \
		name=$$(basename $$svc); \
		echo "Pushing $$name..."; \
		docker push ghcr.io/cfac120/$$name:$(TAG) || exit 1; \
	done
