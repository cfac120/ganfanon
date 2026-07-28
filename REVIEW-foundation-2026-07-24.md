# 基础设施最终审查报告

> **审查日期：** 2026-07-24
> **审查范围：** 业务服务开发前的全部基础工作 —— `pkg/` 全部 33 个源文件、11 个 proto 文件、docker-compose（infra + 全栈）、helm chart 全部模板、CI/CD workflows、Makefile、scripts/、configs/、.env.example
> **审查基准：** `ganfanon.md` v3.0、`docs/superpowers/requirements.md`、`docs/adr/001` & `002`、`CLAUDE.md`
> **验证手段：** 全文阅读 + 实际运行验证（`go build` / `go vet` / `go test -race` / `buf lint` / `buf build` / `helm template` / `helm lint` / `docker compose config` / `gofmt -l`）

---

## 总体结论

`pkg/` 与 `proto/` 的代码质量是好的：需求覆盖完整、语义正确、测试全绿、依赖版本新。**但交付链（本地起环境 → CI → 镜像构建 → K8s 部署）存在 5 个已验证的硬阻断**，目前 `docker compose up` 起不来、`helm install` 渲染失败、CI 在 Phase 2 必红。建议先修 P0/P1 再开始业务开发。

---

## P0 — 阻断级（已用工具实测确认）

### 1. Helm chart 完全无法渲染

`helm template` 和 `helm lint` 均报错：

```
Error: parse error at (ceramic-trade/templates/migration-hook.yaml:68): undefined variable "$weight"
```

`$weight` 在 batch2 range 内使用（68 行）并在循环末尾自增（131 行），但从未用 `:=` 初始化。即使 `--set migration.enabled=false` 也失败（parse 阶段错误），**整个 chart 不可用**。

**修复：** range 前加 `{{- $weight := 10 }}`。

- 位置：`helm/ceramic-trade/templates/migration-hook.yaml:68,131`

### 2. docker-compose.infra.yml 的 MySQL volumes 为空（语法+功能双重坏）

```yaml
    volumes:
    
    healthcheck:
```

- `docker compose config` 直接报 `services.mysql.volumes must be a array`，**基础设施栈起不来**；
- `mysql_data` 卷在文件底部声明了却从未挂载 → 数据不持久化；
- `scripts/init-databases.sql`（已存在，内容正确）未挂载到 `/docker-entrypoint-initdb.d/` → 8 个业务库永远不会创建，后续所有服务连不上库。

- 位置：`docker-compose.infra.yml:18-19`

### 3. .env.example 第 52 行导致 compose 无法解析 .env

```
RATELIMIT_ROLE_RPS_<ROLE>                    # 按角色名限流，如 RATELIMIT_ROLE_RPS_ADMIN=30
```

实测 `docker compose` 报错 `unexpected character "<"`。**`cp .env.example .env` 之后 `make dev-up` 必挂**。应改为注释行（`# RATELIMIT_ROLE_RPS_<ROLE>=10`）。

- 位置：`.env.example:52`

### 4. 全部 11 个 Dockerfile 构建不出镜像（现在和 Phase 2 都不行）

- **未 `COPY proto/`**：服务必将 `import github.com/cfac120/ganfanon/proto/gen/go/...`，构建上下文中不存在；
- **go.work 列出 13 个模块，镜像里只 COPY 了 `pkg/` 和当前服务**：workspace 模式下 `go build` 会因其余 11 个 `use` 目录缺失直接报错；
- 当前 `cmd/` 只有 `.gitkeep`，`go build ./cmd/...` 本身就是 `matched no packages`。

**修复方向（二选一）：** COPY 全部模块的 go.mod + `proto/`（推荐，利用 layer 缓存）；或服务 go.mod 加 `replace` 并 `GOWORK=off`。另需补 `.dockerignore`。

- 位置：`services/*/Dockerfile`

### 5. CI 缺少 proto 代码生成步骤，Phase 2 全红

`proto/gen/` 被 .gitignore（有意设计），但 `ci.yml` 的 unit-test / integration-test / docker-build 都没有 `buf generate` 步骤。一旦服务 import proto 包，CI 编译必败。另外现状下 e2e job（PR→main 触发）必然失败：`go test ./e2e/...` 目录不存在、`make docker-build`（问题 4）、`make migrate-up`（问题 15）都跑不通——等于门禁已生效但永远过不了。

**修复（最终采纳方案，2026-07-24 更新）：** 维持"生成物不入库"设计，在 CI 的 unit-test / integration-test / docker-build 三个 job 中加入 `buf generate` 步骤（含 buf、protoc-gen-go、protoc-gen-go-grpc 安装，版本固定）；docker-build 在 build-push 之前生成，保证构建上下文包含 `proto/gen`。e2e 与 docker-build 增加"无代码跳过"守卫，保证 Phase 2 前 CI 全绿。

- 位置：`.github/workflows/ci.yml`

---

## P1 — 严重（部署语义/安全正确性）

### 6. migration-hook batch2 全新安装死锁

batch2 Job 的 initContainer 轮询 `http://ceramic-user-svc:8081/ready` 等上游服务（migration-hook.yaml:82-94）。但 pre-install 阶段**上游 Deployment 根本还没创建**，Job 永远等不到 → `helm install` 超时挂死。且需求 DP3 原文是"等待所依赖服务**迁移完成**后串行"，不是等服务 /ready。

**正确做法：** 靠 hook-weight 串行 + 等 batch1 的 Job 完成（或轮询 Job 状态）。

- 位置：`helm/ceramic-trade/templates/migration-hook.yaml:75-96`

### 7. migration Job 引用不存在的 ConfigMap

migration-hook.yaml:48/129 挂载 `{{ .Release.Name }}-migrations-{{ $svc }}`，但 templates 里没有任何模板生成这些 ConfigMap，服务的 `migrations/` SQL 没有进入集群的机制。Job 会因挂不上卷而失败。

### 8. K8s 探针配置与 GC1 正好相反，且镜像缺探针二进制

GC1 明确：**只有 payment-svc/ca-svc 用 gRPC 健康检查**，其余必须 HTTP `/health` `/ready`。当前 values.yaml 把 9 个服务标为 `grpc: true`，模板按此给它们全部配 `exec grpc_health_probe`（deployments.yaml）——而 Dockerfile（alpine + 单二进制）**根本没有安装 `grpc_health_probe`**，这些 Pod 会永远 NotReady。

**修复（最终采纳方案，2026-07-24 更新）：** 探针选择的正确判据是"该服务有没有 HTTP server"，而不是"有没有 gRPC server"——`grpc: true` 保留"服务暴露 gRPC server"的真实语义（仅用于 Service 端口命名），values 中为 payment-svc/ca-svc 新增独立字段 `pureGrpc: true`，`deployments.yaml` 改为按 `pureGrpc` 选择探针；payment/ca 的探针**采用 K8s 原生 gRPC 探针**（`grpc: { port: ... }`，1.24 beta、1.27 GA，k3s 必然满足），**无需在任何镜像中安装 `grpc_health_probe`**；其余 9 个服务走 HTTP `/health` `/ready`（pkg/health 已提供）。

- 位置：`helm/ceramic-trade/values.yaml`（services 段）、`helm/ceramic-trade/templates/deployments.yaml`、`helm/ceramic-trade/templates/_helpers.tpl`

### 9. K8s 集群内 MySQL 同样没有建库机制

infra-statefulsets.yaml 的 MySQL 无 initdb 挂载，8 个业务库不存在，migration Job 连 `user_db` 等库必失败（问题 2 的集群版）。

- 位置：`helm/ceramic-trade/templates/infra-statefulsets.yaml`（mysql 段）

### 10. 明文密码写入 Deployment spec + 主机名自相矛盾

`ceramic.mysqlDSN`（_helpers.tpl）把密码拼进 `MYSQL_DSN` 以明文 env 写进 Deployment 清单，绕过了 secrets.yaml 的 Secret 机制。且该 helper 硬编码 `{{ .Release.Name }}-mysql:3306`，而 configmap 的 `MYSQL_HOST` 取自 `global.mysql.host`（默认 `mysql:3306`）——**同一个 Pod 里 MYSQL_DSN 和 MYSQL_HOST 指向两个不同的主机名**，集群内 `mysql` 无法解析。

**建议：** env 只注入 MYSQL_HOST/USER/PASSWORD（secretKeyRef），DSN 由应用启动时拼装。

- 位置：`helm/ceramic-trade/templates/_helpers.tpl`、`helm/ceramic-trade/templates/configmap.yaml`

### 11. values 默认主机名在集群内全部不可解析

`global.mysql.host=mysql:3306`、`kafka=kafka:9092`、`otel.endpoint=jaeger:4317` 等，而集群内 Service 名是 `<release>-mysql` / `<release>-jaeger`。values-dev.yaml 没有覆盖任何一项——dev 环境部署后服务连不上任何基础设施。OTLP 端点同理失效。

- 位置：`helm/ceramic-trade/values.yaml`（global 段）、`values-dev.yaml`

### 12. K8s 日志/指标采集链路断裂

- Filebeat DaemonSet 读节点 hostPath `/var/log/ceramic`，但 deployments.yaml **没有给业务容器挂载该 hostPath**（日志写在容器临时层），Filebeat 读到的是空目录；且 Filebeat 自身没有挂载 filebeat.yml（无 input/output 配置）。
- Prometheus 容器 `args` 引用 `/etc/prometheus/prometheus.yml` 但无配置挂载（`configs/prometheus.yml` 是 compose 静态 target 版，不适用于 K8s）。
- 结论：K8s 下 DP6 的日志与指标采集目前都不工作。

- 位置：`helm/ceramic-trade/templates/deployments.yaml`、`helm/ceramic-trade/templates/infra-observability.yaml`

### 13. jwtx：Redis 故障会误伤正常用户并污染安全指标

rotation.go 中 `IsTokenUsed` 出错时 fail-closed（`used=true`）是对的，但随后仍然 `RecordExpiredAttempt(userID)` 且 `RefreshTokenReuseTotal.Inc()`：

```go
		used = true
		storeDegraded = true
	}
	if used {
		if detector != nil && detector.RecordExpiredAttempt(oldclaims.UserID) {
```

后果：Redis 故障期间，正常用户 5 分钟内刷新 4 次就触发 `RevokeAll` 吊销全部 refresh token；`refresh_token_reuse_total` 被非攻击事件污染——与代码自身注释"避免运维将 Redis 故障误判为攻击"矛盾。store 降级路径应跳过 detector 和该指标（或计入单独的 `token_store_errors_total`）。

- 位置：`pkg/jwtx/rotation.go:58-91`

### 14. jwtx：rotation 存在 TOCTOU 竞态，J8 可被绕过

`IsTokenUsed` 与 `MarkUsed` 是两次独立调用（rotation.go:48/95）。两个并发请求持同一 refresh token 可同时通过检查、各自签出新 token 对——"旧 token 立即失效"在竞态下不成立。多标签页/多端场景现实中会发生。

**建议：** 接口改为原子语义 `MarkUsedIfAbsent(tokenID) (newly bool, err error)`（Redis `SET NX`），以 MarkUsed 的返回值判定复用。

- 位置：`pkg/jwtx/rotation.go:48,95`

---

## P2 — 中等

| # | 问题 | 位置 |
|---|------|------|
| 15 | **Makefile migrate-up/down 变量展开错误**：`"$$MIGRATE_DSN_$$(echo $$svc \| tr a-z- A-Z_)"` 中 `$MIGRATE_DSN_` 展开为空串，最终 DSN 是字面量 `"USER_SVC"`，migrate 必失败；需 eval/间接展开，且 make 不读 .env | `Makefile:65,71,78` |
| 16 | **apperr.HTTPStatus(42900) 返回 500**：switch 缺 429 分支；另包级函数 `HTTPStatus` 与 `AppError.HTTPStatus` 字段同名易混淆 | `pkg/apperr/errors.go:98-105` |
| 17 | **9 个文件 gofmt 未过**（含 `logger.go`/`ratelimit.go`/`outbox/config.go` 3 个源文件）；golangci-lint 默认不含 gofmt，CI 拦不住，违反 CLAUDE.md 纪律 | `pkg/` 多处 |
| 18 | **Outbox poll 无 `FOR UPDATE SKIP LOCKED`**：prod values 中 order-svc×3 等多副本场景会常态化重复投递（正确性靠 at-least-once + 消费端幂等兜底，可接受，但建议 SKIP LOCKED 或单实例 leader 减少噪音） | `pkg/outbox/worker.go:141-151` |
| 19 | **Kafka 故障时批内串行阻塞**：BatchSize=100 × Producer.Timeout 5s（含 sarama 内部重试），一批最坏 ~10 分钟级，优雅关闭只能等超时。建议连续失败 N 条即放弃本批 | `pkg/outbox/worker.go:97-111` |
| 20 | **payment.proto RefundRequest 注释与 schema 矛盾**：注释称"幂等键由服务端自动生成 `{order_id}-{payment_type}-REFUND`"，但 schema 要求调用方必填 idempotency_key 且无 payment_type 字段；按 PAY8 应由 order-svc 生成。会误导实现，建议改注释 | `proto/payment/v1/payment.proto` |
| 21 | **MinIO 缺 `promotion-media` bucket**：init-minio.sh 只建 3 个，需求 §13.13 列了 4 个 | `scripts/init-minio.sh` |
| 22 | **jwt 中间件 401 响应无 trace_id**，40101/40102 是魔法数字，与 §13.2 统一错误格式不一致；建议在 apperr 定义常量 | `pkg/jwtx/middleware.go:18-48` |
| 23 | **进程内限流 vs GC17**：GC17 定义了 `ratelimit:{type}:{id}` Redis key（暗示 Redis 计数），实现是进程内令牌桶。多副本 gateway（prod 3 副本）实际限额 = 配置 × 副本数。MVP 可接受，但应在文档显式标注与 GC17 的偏差 | `pkg/middleware/ratelimit.go` |
| 24 | 无 `.dockerignore`（构建上下文含 .git/logs/docs）；镜像以 root 运行，建议加非 root 用户 | 根目录 / `services/*/Dockerfile` |
| 25 | CI：`golangci-lint-action@v6` + `version: latest` 不确定（v2 配置格式差异，建议固定 v2.x）；docker 镜像只推 `:<sha>` tag，values-dev 的 `tag: latest` 永远没有对应镜像，CD 首装拉不到 | `.github/workflows/ci.yml` |
| 26 | `config.Load` 把 .env **语法错误**也降级为 WARN 继续启动（静默用错配置的风险），建议文件存在但解析失败时返回 error | `pkg/config/config.go:49-53` |
| 27 | `Paginate` 注释称"page≤0 时设为 1"，代码对 page<0 返回错误——注释与实现矛盾 | `pkg/db/helper.go:22-36` |
| 28 | 时区一致性依赖隐式约定：outbox `next_retry_at` 用应用侧 `time.Now()` 写入、poll 用 DB 侧 `NOW()` 比较。当前因 driver 默认 UTC + MySQL 容器 UTC 恰好一致，但 DSN 未显式 `loc`/`time_zone`，建议显式 `loc=UTC` 并文档化 | `pkg/outbox` / helm DSN |
| 29 | 迁移顺序与需求 §13.10 编号不一致（需求 sourcing=6 在 order=7 前；Makefile/helm 相反，helm 注释还称"sourcing 依赖 order"）。实际两者只依赖 batch1，无功能影响，但文档自相矛盾 | `Makefile` / `values.yaml` |

---

## 确认无问题的方面（逐项回应审查关注点）

**1. 功能覆盖**：对照 requirements.md 逐条核对了 L1-17、C1-7、E1-8、H1-6、J0-11、G1-12、D1-9、M1-3、P1-9、OB1-8、GC1/5/15/16/19/23/24——除上文列出的偏差外**全部实质性落地**。特别确认过几个容易漏的点：

- Outbox event_type 双轨制（`DefaultSerializer.eventTypeMap` + `EventTypeMapper`，Kafka header 用 dot.case、指标标签同步映射）✓
- W3C traceparent 经 outbox 表 → Kafka header → 消费端还原的完整链路 ✓
- 熔断只计瞬态错误、ErrCircuitOpen 不被重试 ✓
- `UpdateWithVersion` 乐观锁语义 ✓
- 消费端 1s/2s/4s…30s 上限、5 次、`RetryExhaustedError` 区分 ctx 取消 ✓

**2. 约定纪律**：端口表、topic 名（8 个）、Kafka 版本（4.2.0 三处一致）、镜像版本（compose 与 helm 完全对齐）、模块 go 版本（13 个 go.mod 全部 1.26.3）、错误码段位、gRPC package 命名均一致。例外：gofmt（问题 17）、migration 顺序注释（问题 29）。

**3. 阻塞性 bug/安全**：即 P0/P1 全部；未发现 SQL 注入面（表名/列名均正则白名单，查询全参数化）、未发现硬编码密钥（除 init-mongo.js 的 dev 口令 `notify-dev`，可接受但建议注释标注仅限本地）。

**4. 性能/过剩设计**：无明显性能问题（PendingCount 每 10 轮 COUNT、健康检查 2s 超时、限流器过期清理均为合理设计）；**没有过剩设计**——dbtest.VerifyColumns、grpcx 三指标、outbox 双 DDL 都有明确用途，没有看到为"将来可能"而建的东西。

**5. Go 惯例 / 1.26 特性 / 依赖**：

- 接口小、functional options 一致、错误包裹规范、`go vet` 干净。
- 1.26 特性有实质使用：`errors.AsType`（consumer.go:159）、`reflect` 的 `Fields()` 迭代器（scan.go）、range-over-int、内建 `min/max`、`math/rand/v2`。
- 依赖全部为较新稳定版：sarama 1.50.3 / gin 1.12.0 / viper 1.21.0 / zap 1.28.0 / grpc 1.82.1 / protobuf 1.36.11 / client_golang 1.23.2 / go-sql-driver 1.10.0。
- 未引入 sqlx/ORM，与 ADR-002 一致（`pkg/db` 自研薄封装覆盖 sqlx 常用面）。

**6. 测试**：`go test ./... -race` 全绿（10 个包），grpcx 熔断/退避、outbox 用 sqlmock+miniredis 的覆盖面与关键路径匹配。

---

## 建议的修复顺序

1. **先修 5 个 P0**（chart `$weight`、compose volumes、.env.example、Dockerfile、CI buf generate）——都是小改动，但每一个都直接卡死一条链路；
2. **再修 P1 的部署语义**（migration hook 策略、探针、initdb、主机名/DSN、日志指标挂载）——建议修完后用 `helm template` + `docker compose config` 做一次冒烟，有条件的话 kind/k3d 实跑一次 `helm install`；
3. **jwtx 两处（13/14）在 user-svc 开发前修**，因为 TokenStore 接口签名会变，晚改成本高；
4. P2 可随 Phase 2 顺带修。

---

## 修复记录（2026-07-24）

以下问题已按报告建议全部修复，修复后验证：`go build/vet/test -race`（pkg 10 包全绿）、`buf lint/build`、`helm lint` + `helm template`（dev/prod values 均渲染成功，payment/ca 为原生 gRPC 探针、其余 HTTP 探针）、`docker compose config`（infra 与全栈）、`gofmt -l`（无输出）。

| # | 修复内容 | 主要变更文件 |
|---|---------|-------------|
| 1 | `$weight` 初始化；hook 改 `post-install,pre-upgrade`（pre-install 阶段 MySQL 尚未创建，必然失败）；服务 /ready 轮询改为 wait-for-mysql initContainer；增加 `activeDeadlineSeconds` | `helm/.../migration-hook.yaml` |
| 2 | MySQL 挂载 `mysql_data` + `init-databases.sql` 到 `/docker-entrypoint-initdb.d/` | `docker-compose.infra.yml` |
| 3 | `<ROLE>` 占位行改为注释示例 | `.env.example` |
| 4 | Dockerfile 复制 `proto/` 与全部模块（workspace 完整性）；非 root 运行；新增 `.dockerignore`；修正 contract/review 端口（8090/8088，与端口表一致） | `services/*/Dockerfile`、`.dockerignore` |
| 5 | CI 三个 job 增加 buf generate（版本固定 BUF v1.71.0 / protoc-gen-go v1.36.11 / protoc-gen-go-grpc v1.5.1）；docker-build/e2e 增加无代码跳过守卫；golangci-lint 固定 v2.1.6；镜像加推 `:latest` | `.github/workflows/ci.yml` |
| 6 | 见 #1（hook 策略重写） | 同上 |
| 7 | 新增 `migrations-configmaps.yaml`（chart 内 `migrations/<svc>/` 经 `.Files.Glob` 生成 ConfigMap）+ `make helm-sync-migrations` 同步目标 | `helm/.../migrations-configmaps.yaml`、`Makefile` |
| 8 | values 新增 `pureGrpc: true`（仅 payment/ca），探针按 `pureGrpc` 选择；`_helpers.tpl` 改 K8s 原生 gRPC 探针；`grpc: true` 保留"暴露 gRPC server"语义 | `values.yaml`、`deployments.yaml`、`_helpers.tpl` |
| 9 | 新增 `infra-initdb-configmaps.yaml`（MySQL 建库 SQL + Mongo 初始化 JS 内嵌副本，与 scripts/ 保持同步注释）；StatefulSet 挂载 initdb | `helm/.../infra-initdb-configmaps.yaml`、`infra-statefulsets.yaml` |
| 10 | 删除 `ceramic.mysqlDSN`/`ceramic.mongoURI` helper 与 Deployment 明文 DSN env；新增 `db.MySQLDSN()`（含 `loc=UTC`）由应用启动时拼装；infra 凭证改 secretKeyRef（secrets 增加 `MYSQL_ROOT_PASSWORD`） | `_helpers.tpl`、`deployments.yaml`、`secrets.yaml`、`infra-statefulsets.yaml`、`pkg/db/mysql.go` |
| 11 | values 全局主机名改为 `{{ .Release.Name }}-*` 模板，configmap 经 `tpl` 渲染，dev/prod 均可解析 | `values.yaml`、`configmap.yaml` |
| 12 | 服务 Deployment 挂载日志 hostPath（`/var/log/ceramic`）；Prometheus/Filebeat 增加 K8s 版配置 ConfigMap 并挂载 | `deployments.yaml`、`infra-observability.yaml` |
| 13 | jwtx store 降级路径不再喂异常检测器、不再递增 `refresh_token_reuse_total`，fail-closed 返回原始错误；新增恢复后可正常 rotation 的测试 | `pkg/jwtx/rotation.go`、`rotation_test.go` |
| 14 | `TokenStore` 接口改原子 `MarkUsedIfAbsent(tokenID) (bool, error)`（Redis `SET NX EX` 语义），消除 TOCTOU | `pkg/jwtx/rotation.go` |
| 15 | Makefile DSN 间接展开修复（eval + source .env 文件守卫，dash 兼容）；空 DSN 自动跳过 | `Makefile` |
| 16 | `HTTPStatus` 补 429 分支 | `pkg/apperr/errors.go` |
| 17 | `gofmt -w pkg/` 全量格式化 | `pkg/` |
| 18 | outbox Worker 增加原子 `claim()`（UPDATE 抢占式认领，claimTTL 5min），替代多实例重复投递 | `pkg/outbox/worker.go` |
| 19 | 批内连续失败 3 次即熔断放弃本批，避免 Kafka 故障拖垮优雅关闭 | `pkg/outbox/worker.go` |
| 20 | RefundRequest 注释改为"调用方按 `{order_id}-{payment_type}-REFUND` 生成"（PAY8） | `proto/payment/v1/payment.proto` |
| 21 | 补建 `promotion-media` bucket | `scripts/init-minio.sh` |
| 22 | jwt 中间件 401 统一走 `apperr.NewErrorResponse`（code/message/trace_id，40100） | `pkg/jwtx/middleware.go` |
| 23 | ratelimit 包文档显式标注与 GC17 的偏差（进程内限流，多副本限额放大） | `pkg/middleware/ratelimit.go` |
| 24 | 见 #4（`.dockerignore` + 非 root） | 同上 |
| 25 | 见 #5（lint 版本固定 + latest tag） | 同上 |
| 26 | `config.Load` 区分文件缺失（WARN 容忍）与解析失败（fail-fast 返回 error）；新增解析失败测试 | `pkg/config/config.go`、`config_test.go` |
| 27 | `Paginate` 注释与实现对齐 | `pkg/db/helper.go` |
| 28 | `db.MySQLDSN()` 显式 `loc=UTC` 并文档化时区约定 | `pkg/db/mysql.go` |
| 29 | Makefile/helm values 的 batch2 顺序与注释对齐需求 §13.10（sourcing→order→contract→review→notify） | `Makefile`、`values.yaml` |

### 修复后仍需各服务实现阶段注意的事项

1. **gateway 需实现限流 env 解析**：`pkg/middleware` 不读 env，`RATELIMIT_IP_RPS` / `RATELIMIT_ROLE_RPS_<ROLE>` 需 gateway main 解析后通过 `WithIPLimit` / `WithRoleLimit` 传入；
2. **TokenStore 生产实现**：user-svc 需用 Redis `SET token:{jti} 1 NX EX 7d` 实现 `MarkUsedIfAbsent`（原子性是 J8 的前提）；
3. **payment/ca 服务端须注册 gRPC Health Checking**（`pkg/health.RegisterGRPCHealth`），否则原生 gRPC 探针失败；
4. **payment/ca 的 /metrics HTTP 端点**端口待规划（当前 prometheus 静态 target 不含二者，ConfigMap 中已留注释位置）；
5. **`make helm-sync-migrations` 需在每次修改 migrations 后、提交前执行**（CI 可加 diff 校验防止漂移）；
6. **K8s 日志方案依赖 hostPath**：多节点集群下各节点 Filebeat 仅采集本节点日志（已按设计）；生产建议改 stdout + CRI 日志采集。

---

*报告结束。*
