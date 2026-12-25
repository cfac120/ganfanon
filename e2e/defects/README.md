# E2E 缺陷登记

E2E 实施与审查中暴露的**产品 / 基础设施缺陷**的登记处（总述 §4.3 纪律 6）：登记 → 由单独修复流程处理 → 修复后回归对应用例。

本目录只登记，不放修复。产品代码、`docker-compose*.yml`、`scripts/` 等不在 E2E 计划的改动范围（纪律 8），不得在 `e2e/` 内改产品代码或配置来消红。测试代码自身的缺陷不登记在此，直接修。

## 登记口径

- 每条含：编号、发现来源、被测构建、现象、配置事实、根因（已读源码或已实测的写明位置，未确认的列入未确认项）、证据（只读命令与观测值）、影响、不影响的、分级、状态、修复方向、回归方式、未确认项。
- 分级沿用总述 §1.2：S1 数据损坏·重复支付退款·越权·核心流程不可用·消息丢失；S2 核心功能错误·关键故障不自愈·主要观测链路缺失；S3 有规避方式的局部问题或低风险体验问题。S1/S2 须清零，S3 须有处理决定；分级由需求负责人确认。
- 状态：`未修复` / `修复中` / `待回归` / `已回归` / `已裁决`（仅 S3）。
- 证据只写指针与观测值摘要，不复制口令、OTP、token、DSN、私钥等 GC46 禁入值；运行证据本体留在仓库根 `tmp/e2e/`（不入库）。

## 索引

| 编号 | 标题 | 分级 | 状态 | 影响的阶段 |
|---|---|---|---|---|
| E2E-DEF-001 | OTLP 端点缺 scheme，8 个业务服务 trace 导出全部失败 | S2（待需求负责人确认） | 已回归 | 7、9、10、12 |
| E2E-DEF-002 | must_change_password 强制改密拦截仅 user-svc 生效，跨服务口径差（[详情](E2E-DEF-002-must-change-password-guard-scope-s7-20261221.md)，批次 s7／2026-12-21） | S3（已裁决例外） | 已裁决 | 7 |
| E2E-DEF-003 | 支付同单重试连续两次失败时误返 409（FAILED→FAILED 的 affected rows 语义，[详情](E2E-DEF-003-payment-retry-failed-cas-409-s7-20261222.md)，批次 s7／2026-12-22） | S3 候选（待需求负责人确认） | 已回归 | 7 |
| E2E-DEF-004 | 供应商审核事务与 Outbox 写入出现 1213 死锁并返回 503（[详情](E2E-DEF-004-supplier-review-outbox-deadlock-s7-20261223.md)，批次 s7／2026-12-23） | S3 候选（待需求负责人确认） | 已回归 | 7 |
| E2E-DEF-005 | sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见（[详情](E2E-DEF-005-sourcing-consumer-no-span-s7-20261224.md)，批次 s7／2026-12-24） | S2 候选（待需求负责人确认） | 已回归 | 7、10、12 |
| E2E-DEF-006 | 定时 / leader 任务自身不开 span，后台业务段缺少任务边界（[详情](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)，2026-12-25 由 DEF-005 拆分） | S3 候选（待需求负责人确认） | 待阶段12取得证据后再修复 | 10、12 |

## E2E-DEF-001　OTLP 端点缺 scheme，8 个业务服务 trace 导出全部失败

- **发现来源**：2026-12-19 阶段 6 审查，排查 `TestSmoke_ForgedTokenIs401` 一次 401 的拒因时在容器日志中发现。非阶段 6 改动引入：`docker-compose.yml` 最后改动为 `0d43911`（2026-12-13）。
- **被测构建**：本地 Compose，8 个业务容器镜像 revision `0e483b7`。
- **现象**：8 个业务容器持续输出 `traces export: Post "https:///v1/traces": http: no Host in request URL`。2026-12-19 约 11:31–11:36Z 的 5 分钟窗口内各服务命中次数：gateway 9、user-svc 33、product-svc 42、order-svc 41、sourcing-svc 40、payment-svc 4、ca-svc 4、notify-svc 41。Jaeger `GET /api/traces?lookback=3600000&limit=20` 返回 0 条 trace。
- **配置事实**：`docker-compose.yml` 对 8 个服务均设 `OTEL_EXPORTER_OTLP_ENDPOINT: jaeger:4318`（第 45、124、185、247、320、373、423、476 行），未带 scheme；根 `.env.example` 为 `localhost:4318`，同样未带 scheme；服务级 `services/*/.env.example` 不含该键。**K8s 侧同样缺 scheme**：`helm/ceramic-trade/values.yaml:115` 为 `endpoint: "{{ .Release.Name }}-jaeger:4318"`，经 `templates/configmap.yaml:34` 的 `tpl` 渲染后注入全部 8 个业务 Pod；`values-staging.yaml:55` 与 `values-prod.yaml:68` 均注明「otel 不覆盖」，故 dev / staging / prod 三个环境全部继承该无 scheme 值。仓库配置未设置 `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`、`OTEL_EXPORTER_OTLP_INSECURE` 或 `OTEL_SDK_DISABLED`，容器内生效的只有上述一个变量。服务侧 `pkg/otelx/otelx.go:146-148` 以 `otlptracehttp.New(ctx)`（不传 option）装配，版本由 `pkg/go.mod` 锁定为 v1.44.0。
- **根因**（`otlptracehttp v1.44.0` 源码）：
  1. `internal/envconfig/envconfig.go:93-103`：`OTEL_EXPORTER_OTLP_ENDPOINT` 的取值直接 `url.Parse`。
  2. `internal/otlpconfig/envconfig.go:51-61`：端点取 `u.Host`（第 54 行），路径取 `path.Join(u.Path, "/v1/traces")`（第 58 行）；第 104-110 行仅当 scheme 为 `http` / `unix` 才走明文，否则走 `https`。
  3. `client.go:287` 以 `scheme + Host + Path` 拼出请求 URL，`client.go:442-447` 决定 scheme。
  4. `jaeger:4318`、`localhost:4318` 不含 `//`，`url.Parse` 得到 `Scheme="jaeger"` / `"localhost"`、`Opaque="4318"`、`Host=""`，请求 URL 即 `https:///v1/traces`，被 `net/http` 以 `no Host in request URL` 拒绝。只有取值为空时才用内置默认值（`GetEnvValue` 以 `TrimSpace` 后非空为命中），非空但无 scheme 时不会回退。`pkg/otelx/otelx.go:143` 的注释「对非法 env 自行回退默认值」只在 `url.Parse` **报错**时成立（`envconfig.go:97-100` 记 `global.Error` 后跳过该 option，等效回退）；「parse 成功但无 scheme」这一情形不回退、不报错，静默产出空 Host 的坏 URL（产品代码，本登记未改）。
- **证据（只读命令）**：
  - `docker exec ceramic-gateway printenv OTEL_EXPORTER_OTLP_ENDPOINT`
  - `docker logs --since 5m ceramic-order-svc 2>&1 | grep -c 'no Host in request URL'`
  - `curl -s 'http://127.0.0.1:16686/api/traces?lookback=3600000&limit=20'`
- **实测复现**（2026-12-19，宿主机）：与 `otelx` 同款装配的最小程序——`otlptracehttp.New(ctx)` 不传 option、`sdktrace.WithBatcher`，依赖版本取自 `pkg/go.mod`；接收端为 `127.0.0.1` 上的临时 HTTP 服务，未往共享 Jaeger 写数据。

  | `OTEL_EXPORTER_OTLP_*` 取值 | `url.Parse` 的 `Host` | 结果 |
  |---|---|---|
  | `ENDPOINT=localhost:4318`（根 `.env.example` 值） | `""` | 失败：`traces export: Post "https:///v1/traces": http: no Host in request URL` |
  | `ENDPOINT=jaeger:4318`（Compose / 容器值） | `""` | 失败，同上，与容器日志逐字一致 |
  | `ENDPOINT=localhost:4318` 且 `INSECURE=true` | `""` | 失败：`traces export: Post "http:///v1/traces": http: no Host in request URL` |
  | 均未设置 | — | 失败：内置默认 `https://localhost:4318/v1/traces`，`http: server gave HTTP response to HTTPS client` |
  | `ENDPOINT=http://127.0.0.1:<port>` | `127.0.0.1:<port>` | 成功，接收端收到 `POST /v1/traces` |
  | `ENDPOINT=http://localhost:<port>` | `localhost:<port>` | 成功 |
  | `TRACES_ENDPOINT=http://127.0.0.1:<port>/v1/traces` | — | 成功 |

  `ForceFlush`（`sdk@v1.44.0` `trace/batch_span_processor.go:201`，错误返回调用方）与后台周期导出（同文件第 321 行起，经 `otel.Handle` 报告，即容器内 `traces export: …` 日志的来源）两条路径结论一致。
- **不经 Compose 直跑**：同样失败。服务经 `config.MustLoad(".env")` 读服务目录下的 `.env`，要么取到无 scheme 的 `localhost:4318`（上表第 1 行），要么未设置而落到走 `https` 的内置默认值（第 4 行）。未在宿主机上启动完整业务服务来验证：那会与容器实例争抢 Kafka 消费组与 cron leader，gateway 另与已映射的 8080 端口冲突。
- **影响**：span 不进 Jaeger。阶段 7 完成判据「核心全链路 Jaeger 覆盖全部 8 个服务的 span」、阶段 9 并发套件「取 Jaeger 中该批请求 span 的时间区间相交作重叠证据，取不到即不得记为竞态覆盖」、阶段 10 的 OBS-001 trace 覆盖、阶段 12 disruptive「停 Jaeger 后恢复、新请求 trace 可查」在本缺陷修复前均无法成立。**不降级 noop**：`otlptracehttp.New` 在此情形不返回 error（`client.Start` 仅在 `Insecure && TLSCfg != nil` 时报错），故不触发 `otelx` 的降级路径——span 仍 recording、trace_id 仍随日志与响应传播，只有导出环节断。
- **不影响**：阶段 6。`TestSmoke_ObservabilityConnectivity` 只断言 Jaeger / Prometheus / ES 的只读接口可达且返回合法 JSON，当前通过。
- **分级**：S2（主要观测链路缺失），待需求负责人确认。
- **状态**：`已回归`（2026-12-23 回归通过：8 处 compose 端点均带 `http://`、helm `values.yaml:116` 已带 scheme、8 个业务容器近 6h `no Host in request URL` 计数全 0、阶段 7 `TestJourney_JaegerCoverage` 断言 8 服务 span 覆盖 PASS）。
- **修复方向**（由修复方确认）：实测可行的是补上 scheme（`http://jaeger:4318`），或改用 `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://jaeger:4318/v1/traces`；只设 `OTEL_EXPORTER_OTLP_INSECURE=true` 不行。属产品 / 配置侧改动，走单独修复流程。
- **修复实施**（2026-12-19，采用补 scheme 方案；属产品 / 配置侧改动，经计划所有者授权后实施，不在 `e2e/` 内）：
  - `docker-compose.yml` 8 处（第 45、124、185、247、320、373、423、476 行）改为 `http://jaeger:4318`。
  - 根 `.env.example` 改为 `http://localhost:4318`，注释补「scheme 不可省」。
  - `helm/ceramic-trade/values.yaml` 改为 `http://{{ .Release.Name }}-jaeger:4318`；`values-staging.yaml` / `values-prod.yaml` 与 `templates/configmap.yaml` 的注释同步。
  - `docs/superpowers/requirements.md` GC43 主表该键默认值改 `http://localhost:4318` 并标注 scheme 不可省，OT1 同步。
  - `pkg/otelx/otelx.go:143` 的注释不属本缺陷的导出失败成因，本轮未改。
- **回归**：修复后 8 个服务导出错误归零；经 gateway 触发请求后 Jaeger `/api/traces` 有数据且覆盖 8 个服务；阶段 7、9、10、12 的 trace 相关用例实现后以其为准。
- **未确认**：CI 的 e2e job 用同一份 `docker-compose.yml`（`ci.yml` 的 `make compose-up-wait FILE=docker-compose.yml`），按配置同样受影响，但未在 CI 上直接观测；K8s 侧三个环境按 `values*.yaml` 同受影响，未在集群内实测。

## 回归登记（2026-12-23，三项一并回归）

**批次**：阶段 7 整轮共 3 轮——`s7fc1fe74`（2026-12-22）、`s7f8170d4`（2026-12-23 09:43–10:07）、`s7f6ff795`（2026-12-23 10:32–10:57），证据 `tmp/e2e/s7-<RunID>.json`。被测构建 commit `50328ed`（`workspace_dirty: true`；`payment-svc` 镜像 `sha256:8af04155d907…`、revision 标签 `50328ed697ca…`，其余 7 个容器 revision `0e483b7…`，与工作区生产代码无漂移）。

**整轮结果**：3 轮均为 39 个顶层用例 **39 PASS / 0 FAIL / 0 SKIP**；`check_go_test.py` OK；`scan_evidence.py --self-test` OK（17 脏样本全命中 / 13 干净样本 0 命中）；脱敏扫描 0 命中（canary 8 值；文件/行数分别为 119/6365、119/6215、119/6255）。

| 编号 | 本次动作 | 回归证据 | 状态 |
|---|---|---|---|
| E2E-DEF-001 | 核查修复现状（无需再改） | 8 处 compose 端点均带 `http://`；helm `values.yaml:116` 已带 scheme；8 个业务容器导出错误 `no Host in request URL` 计数 **全 0**；`TestJourney_JaegerCoverage` PASS（27.0s）；Jaeger `/api/services` 返回全部 8 个业务服务（`ca-svc` / `gateway` / `notify-svc` / `order-svc` / `payment-svc` / `product-svc` / `sourcing-svc` / `user-svc`） | `已回归` |
| E2E-DEF-002 | 按**方案 C** 改 U6 措辞（`requirements/4.1-user-svc.md`：强制范围澄清为 user-svc 域内 + 风险接受段，登记为已知残留风险、后期迭代再改进）；本条改判 **S3 已裁决例外** | `doclint` exit 0；`TestJourney_IDN003` PASS（0.5s，维持 user-svc 端点断言，不改产品代码） | `已裁决` |
| E2E-DEF-003 | 需求侧核实（`requirements.md:1081` 明确 200 + `{payment_no, status: FAILED}` 且 FAILED 可同单重试 → **确认为产品缺陷**，原「若需求确为 409 则改判文档澄清」分支不成立）；`payment-svc` 全仓 4 条 `UPDATE` 逐条核查，**无其他「列值未变化」风险**；分级保持 **S3** 不动 | 三轮 E2E 未覆盖原分支的复审发现后，已用真实 MySQL 隔离库完成 `TestIntegration_ConfirmFailedRetryIsIdempotent`（决策序列 FAILED→FAILED→SUCCESS、两次 `result=failed` 审计、无 `rejected`、第三次 SUCCESS 且一次成功事件），退出码 0 | `已回归` |

> **2026-12-23 复审与回归记录**：三轮 E2E 的 `pay_deposit_attempts` 均无 `attempts≥3`，不能证明覆盖原分支，故当时曾回退为待回归；随后新增真实 DB 用例 `services/payment-svc/internal/integration/confirm_retry_integration_test.go` 并执行通过。回执：`tmp/e2e/payment-retry-integration.log`，RunID `payment-retry-20261223T090428Z`，commit `11c2c59cde5ec3dc5809e2cb42a3b47c4cff760e`（工作区 dirty，证据头部已记录），`pipeline_exit=0`。

## 回归登记（2026-12-24，阶段 7 复审 R2 复核轮）

**被测构建**：按 CI 口径 `make proto`、`make swag` 后顺序重建 8 个业务镜像并打 `org.opencontainers.image.revision`，`make compose-up-wait` 重启。各轮写下的全部证据头部（完整轮各 53 个，中断轮 23 个）均为 `workspace_dirty: false`、`image_revision_known: true`、`image_matches_workspace: true`（`openapi.json` sha256 `7e53dab7…`、`proto/gen` 树 sha256 `4d883bfb…`）。

**数据前置**：B1（推荐排序用例）的复核需要「历史 featured 占满首页窗口」的条件；清理后的 product 库在补数前只有 1 个在售 featured。经公开 API 补 25 个在售 featured 产品（计划所有者批准，RunID `s7seed97faae`，在售 featured 1 → 26）。

| RunID | commit | 结果 | 说明 |
|---|---|---|---|
| `s7r20d78e35` | `0d78e35` | **无结论** | internal / smoke 通过后，journey 跑到第 7 个用例时随会话中断被一并终止（06:19Z）。证据保留；脱敏扫描 71 个文件 2254 行 0 命中 |
| `s7r2b0d78e35` | `0d78e35` | **全绿**，`EXIT=0` | `internal/testkit` ok 20.5s、`smoke` ok 7.2s、`journey` ok 1711.1s（`-timeout=30m` 的 95.1%）。14 个 smoke 与 39 个 journey 用例全部执行，0 FAIL、0 SKIP；脱敏扫描 161 个文件 8052 行 0 命中（canary 8 值，自检 20 脏 / 15 干净） |
| `s7r2c71c718d` | `71c718d` | **FAIL**，`EXIT=2` | journey 39 个用例中 20 个在 fixture 构建处 BLOCKED（见下 N2），其余 19 个通过；`journey` 887.6s。首发证据保留；脱敏扫描 165 个文件 5554 行 0 命中。与被测产品代码、与复审修复项均无关 |
| `s7r2cc2e3490` | `c2e3490` | **FAIL**，`EXIT=2` | 解锁并上调 `-timeout=40m` 后在分支尖端重跑：journey 39 个用例中 38 个通过、1 个失败（`TestJourney_NotifyInboxOnlyNoFrame`，见下 N3）；`journey` 1668.4s（上限的 69%）。证据保留；脱敏扫描 164 个文件 7906 行 0 命中 |
| `s7r2f3588a0` | `f3588a0` | **全绿**，`EXIT=0` | N3 裁定后清空数据卷、重建一次性可丢弃环境，在分支尖端重跑（环境与前置见下节）：`internal/testkit` ok 19.9s、`smoke` ok 7.5s、`journey` ok 1452.5s（`-timeout=40m` 的 60.5%）。14 个 smoke 与 39 个 journey 用例全部执行，0 FAIL、0 SKIP；53 个证据头部均 `workspace_dirty: false`、`image_matches_workspace: true`；证据内 0 个 5xx 响应；脱敏扫描 161 个文件 6792 行 0 命中（canary 8 值，自检 20 脏 / 15 干净） |

| 编号 | 本次动作 | 回归证据 | 状态 |
|---|---|---|---|
| E2E-DEF-003 | 读复核轮 `s7r2b0d78e35` 的 `pay_deposit_attempts`：8 条为 {1 次: 6、2 次: 2}，无 ≥3——未命中「连续两次 FAILED」的原缺陷分支，E2E 仍不构成该缺陷的回归证据；回归依据仍为真实 MySQL 集成用例 | `tmp/e2e/s7r2b0d78e35/*.state.jsonl` | `已回归`（不变） |
| E2E-DEF-004 | `s7r2b0d78e35` 整轮通过，被测镜像含本修复且 revision 标签与 commit 一致；本缺陷未复现 | `tmp/e2e/s7r2b0d78e35`、`tmp/e2e/s7r2b0d78e35.make-e2e.log` | `已回归` |

**测试代码侧的新发现**（不属产品缺陷，按登记口径直接修，此处只留线索）：

- **N1　区域缺省发券逐张回查**（`TestJourney_CouponIssueUseRedeem`，`91a1765` 引入）：区域缺省发放覆盖该区域全部在册客户（纪律 3 不删历史，2026-12-24 实测单次 321–332 张），用例此前对发放回执中的每个 `coupon_id` 各发一次 `GET /coupons/available` 直到命中目标客户，耗时随历史客户数线性增长：`s7f6ff795` 2 次 / 23.0s → `s7def005` 226 次 / 79.5s → `s7r2b0d78e35` 304 次 / 101.1s。已修（commit `71c718d`）：有界轮询读取一次目标客户的可用券、按 `template_id` 判定并核对该券在发放回执内。验证：定向 `s7fix71c718d` PASS 26.7s（`available` 3 次）；变异 `s7mut1c914e` 转红；整轮 `s7r2c71c718d` 中 25.9s。
- **N2　空闲语言位被历史轮次占满**：fixture 构造无绑定客户 D 要求「存在未被 active 销售占用的非 en 语言」（自动分配按语言两级匹配）。`TestJourney_IDN005` 创建的 `idn5emp` 是在岗销售且语言随机，用例结束后不收尾；只读核查（2026-12-24）：12 种非 en 语言全部被占用，冷门语言的在岗销售**全部**来自 `idn5emp`（21 个，全部在岗）。`s7r2c71c718d` 中该用例抽到最后一种空闲语言 `bn`，其后 20 个依赖完整 fixture 的用例全部 BLOCKED。已修（commit `f8a1599`）：按 IDN008 对 `idn8sales` 的既有做法在 `t.Cleanup` 经 `/status` 禁用。验证：定向 `s7fixf8a1599` PASS 16.1s，只读核查该轮 `idn5emp` 结束后 `status=disabled`；整轮 `s7r2cc2e3490` 中 39 个用例的 fixture 均可构造。

**N3　通知扇出随历史累积，notify-svc 饱和使异步收敛超出预算**（2026-12-24，`s7r2cc2e3490` 首发失败；**基础设施 / 计划口径问题，2026-12-24 已裁定**）：

- **现象**：`TestJourney_NotifyInboxOnlyNoFrame` 等待供应商的 #32（approve + 启用各一条）45s 内未到（`matched=0 want>=2`）。两条 #32 均投递成功，只是迟到：approve 08:44:50.699Z → `notify_deliver success` 08:45:47.867Z（57.2s）；启用 08:44:50.863Z → 08:45:49.369Z（58.5s）；`AsyncConvergeBudget` 45s 于 08:45:36 到期。
- **根因**：notify-svc 在同一窗口被扇出通知占满——08:44:30–08:45:40 约 70s 内写入 **#31 inbox 约 17,265 条**、#7 inbox / email 各 2,775 条。#31（供应商注册待审）发给全部在岗 admin/SA，只读核查该类账号已累积到 **1,964** 个（今日 +319，每个完整轮 +87）；该用例内注册 8 个供应商即触发约 1.57 万条。#32 事件排在同一消费队列之后。
- **性质**：投递全部成功、无丢失，不是产品功能缺陷；与 2026-12-22 追记的 #7 扇出同族——纪律 3 不删历史，而 #31 / #7 / #26 都是按全库目标扇出的通知。区别是当时只影响断言通道，现在已把别的通知挤出收敛预算。测试从首次注册到 #32 等待结束共 89s，#32 在第 100s 送达；admin/SA 每轮 +87，每轮再慢约 6s——第一轮（少约 180 个）恰好挤进预算，之后在该环境上会稳定失败。
- **未做**：未重跑，未改 `AsyncConvergeBudget`，未改用例结构。处置需要裁定：给扇出目标设上界（一次性清理累积的在岗 admin/SA、供应商、客户，并让 fixture 在用例结束时禁用本轮身份），或改用一次性可丢弃环境（总述 §4.2 profile 表对 journey 的原设定），或产品侧提高扇出吞吐（不在 `e2e/` 范围）。
- **处置（2026-12-24）**：计划所有者裁定改用一次性可丢弃环境，并确认直接清空数据卷、不备份。重建后在分支尖端跑的完整轮 `s7r2f3588a0` 全绿，该用例 PASS 42.4s，#32 自 approve / 启用到入箱各 4.3s（见下节）。成因未变——扇出规模仍随历史累积，只是历史被清零后重新开始计数。

> **环境现状（2026-12-24 第三轮后，待计划所有者裁定）**：N2 的解锁已按计划所有者裁定执行——经管理端 `/status` 禁用 21 个历史 `idn5emp`（RunID `s7unlock`，可逆），只读复核空闲的非 en 语言恢复为 10 种。当前的新阻塞是 N3：在岗 admin/SA 1,964、供应商 3,466、客户 3,487，通知扇出规模已使 `TestJourney_NotifyInboxOnlyNoFrame` 的 #32 等待稳定超出 45s 预算。在该共享环境上，分支尖端目前只有 38/39 的整轮结果；最近一次全绿的完整轮是 `s7r2b0d78e35`（commit `0d78e35`，不含 N1 / N2 修复）。**2026-12-24 第四轮后更新**：该共享环境的数据卷已按裁定清空，现状见文末「环境现状（2026-12-24 第四轮后）」。

## 环境重建与第四轮（2026-12-24，一次性可丢弃环境）

**裁定**：N3 的处置由计划所有者选定为「改用一次性可丢弃环境」，并确认**直接清空、不备份**。上一节「环境现状」描述的共享数据（在岗 admin/SA 1,964、供应商 3,466、客户 3,487）连同 RunID `s7unlock` 的 21 个 `idn5emp` 解锁一起随数据卷删除，该解锁不再有可逆的对象；此前各轮的证据目录仍在 `tmp/e2e/`，未受影响。

**重建（按 CI 的全新环境顺序）**：

- 清空前先把 8 个业务镜像按 CI 口径重打到分支尖端 `f3588a0` 并核对标签；随后 `docker compose -f docker-compose.yml down -v`（09:18Z）删除 11 个命名卷、23 个容器、1 个网络，`ceramic-mysql-dev` 未动。
- `make dev-up` → `make migrate-up`（`MIGRATE_REQUIRE_DSN=1`；user 4 / product 3 / payment 1 / ca 5 / sourcing 4 / order 4）→ `make mongo-init` → `make compose-up-wait FILE=docker-compose.yml TIMEOUT=300`：8 个业务容器全部 healthy，revision 标签均为 `f3588a0`，清空之后代码未再改动。
- `user-svc-seedadmin` 重建引导管理员，沿用原邮箱与口令；`e2e-bootstrap`（`E2E_ALLOW_DB_BOOTSTRAP=true`、`E2E_ENV_DISPOSABLE=true`，属本次裁定授权的范围）重建 6 个 `e2e_ro_*` 只读账号，口令重新随机生成，只更新本地忽略目录的状态文件与本地环境脚本，未回显。
- 轮前只读普查（`tmp/e2e/census-fresh-before.txt`）：`users=1`（引导管理员）；产品、订单、寻源、支付的业务表全部 0 行。
- 数据前置：B1 的复核条件（历史 featured 占满首页窗口）在新环境里不存在，按上一节同一做法经公开 API 补 25 个在售 featured 产品（RunID `s7seed692f5c`，在售 featured 0 → 25）。补数用临时测试文件，用后已删除；该次证据头部 `workspace_dirty: true` 由临时文件所致，只作补数留痕，不作复核证据。引导管理员首登 `must_change_password: true`、轮末配置口令登录 200。脱敏扫描 4 个文件 109 行 0 命中。
- 本地预算台账（`tmp/e2e/budget.json`）跨轮累计、不随数据卷清空：轮前核对负向登录窗口为空、引导管理员邮箱当日无登录失败记录，未改动台账。

**逐项核对**（证据 `tmp/e2e/s7r2f3588a0`、`tmp/e2e/s7r2f3588a0.make-e2e.log`）：

- **B1**：`TestJourney_ProductPromotion` PASS 4.5s。在 25 个补数的在售 featured 产品存在的前提下，按本轮关键字过滤的列表恰为本轮 3 件，次序为 featured → 新普通产品 → 旧普通产品，`limit=1` 首件是 featured。
- **N1**：`TestJourney_CouponIssueUseRedeem` 19.4s，`/coupons/available` 3 次。新环境下区域缺省发放只覆盖 1 个客户（`issued_count: 1`），**N1 的大 N 条件在新环境不存在**；N1 修复的验证依据仍是此前的定向运行、变异与共享环境上的 `s7r2c71c718d`。
- **N2**：`TestJourney_IDN005` PASS 12.9s，收尾的 `/status` 禁用调用 200；轮后只读核查在岗销售只占 `fr`（27）与 `zh`（34）两种语言，即 fixture 固定使用的两种，其余 10 种非 en 语言空闲。
- **N3**：`TestJourney_NotifyInboxOnlyNoFrame` PASS 42.4s。用例窗口（09:37:43–09:38:26Z）内 notify-svc 共 506 条投递审计（#31 inbox 344、#7 inbox 与 email 各 71、#32 inbox 8；共享环境上同一窗口约 2.3 万条）。被测供应商 approve 09:38:20.752Z → #32 入箱 09:38:25.094Z（4.3s），启用 09:38:20.835Z → 09:38:25.119Z（4.3s），在 45s 预算内（共享环境上为 57.2s / 58.5s）。
- **E2E-DEF-003**：`pay_deposit_attempts` 8 条全部 `attempts=1`，本轮未抽到 FAILED，未命中原缺陷分支；payment-svc 的 2 条 `confirm_payment result=rejected` 来自 `TestJourney_PAY001` 的两个预期负向（错误 `pay_token` → 400、关单后 confirm → 409）。回归依据仍为真实 MySQL 集成用例，状态不变。
- **E2E-DEF-004**：166 次供应商 approve 全部 204，证据内 0 个 5xx，8 个业务服务日志在轮次窗口内均无 1213 / Deadlock。未复现，状态不变。

**一次完整轮的累积量**（轮后只读普查，`tmp/e2e/census-fresh-after-r4.txt`）：`users` 535（admin 33、senior_admin 55、customer 157、inspector 29、sales 92 其中在岗 61、supplier 169 其中在岗 167）；`products` 54（在售 featured 26 = 补数 25 + 本轮 1）；`orders` 22、`sourcing_requests` 8、`sourcing_invitations` 619、支付流水 22、证书 327。

**遗留**：

- 历史累积从零重新开始。N3 的时延随在岗 admin/SA 与在岗供应商的数量增长，本轮是重建后的第一轮；环境要保持可用，需要一个固定的重置节奏（每轮或每若干轮重建），由计划所有者确定。本轮没有在同一环境上跑第二轮，增长速度在新环境上未实测。
- **产品侧观察（未定级，待裁定是否登记）**：`disableSupplier` 的审计 action 复用了 `supplier_master_changed`（`services/user-svc/internal/service/supplier.go:396`；`Edit` 也写这个 action），启用则有独立的 `supplier_enabled`。U19 未规定禁用的审计 action 名，user-svc 单测也未对禁用的审计 action 作断言。后果是审计流水里分不清「禁用供应商」与「编辑供应商主数据」。本轮核对 #32 时点时发现，不影响任何断言。

> **环境现状（2026-12-24 第四轮后）**：本地是 2026-12-24 重建的一次性可丢弃环境，已跑过一个完整轮（`s7r2f3588a0`）；在岗 admin/SA 88 个、在岗供应商 167 个、在册客户 157 个。分支尖端在该环境上有 39/39 的整轮结果。

## E2E-DEF-005　sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见

- **登记日期**：2026-12-24（阶段 7 复审 R3）；[详情](E2E-DEF-005-sourcing-consumer-no-span-s7-20261224.md)
- **状态**：`已回归`（2026-12-25，RunID `s7def005`）；**分级**：S2 候选（待需求负责人确认）。
- **现象**：`TestJourney_JaegerCoverage` 的 trace 并集覆盖 8 服务，但 `sourcing-svc` 的 span 来自用例补发的同步入站 `GET /api/v1/sourcing/{id}`，而非 `order.confirmed` → 寻源单生成这一异步消费段；计划判据 2 写的「异步段沿 Outbox/Kafka trace 头延续」对 sourcing-svc 不成立。
- **根因（已读源码）**：`services/sourcing-svc/internal/` 全目录无 otel/tracer 引用（tracer provider 仅在 `cmd/main.go:60` 初始化），消费路径不创建 span 且不调用 gRPC（无客户端 span）；同步入站由 `internal/handler/router.go:45` 的 `otelgin.Middleware` 产生 span。
- **实测依据**：2026-12-22 Jaeger 查询（RunID `s7fyc187cc`）与 `e2e/journey/jaeger_test.go` 文件头自述；2026-12-24 只读复核最近整轮 `s7r2f3588a0` 的 trace（confirm / 下单 / 签章三条 trace 均无 sourcing-svc，唯一含它的是补发的 `GET /sourcing/{id}`）。
- **修复回归**：2026-12-25 已按方案 A 实施公共消费 span 与 notify 死信兼容，E2E 改为锁定 cashier confirm trace 的定向断言并删除同步 GET 兜底；RunID `s7def005` 完整 Journey 39/39 通过。
- **范围**：Kafka 消费侧（4 个服务、6 个链路头恢复点）；定时 / leader 同族事项已拆至 [E2E-DEF-006](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)。`pkg/outbox` worker 自身不建 span 属既有设计，不列为缺口。
- **处置**：已按方案 A 完成消费 span 与 notify 死信兼容并回归；分级仍待需求负责人确认。

## E2E-DEF-006　定时 / leader 任务自身不开 span，后台业务段缺少任务边界

- **登记日期**：2026-12-25（由 E2E-DEF-005 同族范围拆出）；[详情](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)
- **状态**：`待阶段12取得证据后再修复`；**分级**：S3 候选（待需求负责人确认）。
- **现象**：任务自身无根 span；有仪表化下游的分支形成孤儿根 trace，纯 DB 且无业务副作用的路径不可见，不能凭 DB / ES 业务结果宣称任务 trace 已覆盖。
- **范围**：sourcing `DeadlineCron`、product 券 `Cron` 任务 A/B/C、order `LeaderWorker`、user `SupplierSnapshotCron`，以及 order / product / sourcing 三侧 `processed_events` 清理循环。
- **处置**：按阶段 12.3 先取得并归档未修复基线，再裁定任务粒度、OB9 豁免与全量采样成本，随后实施修复并重跑同场景取得对照 trace；基线证据未归档前不改产品代码。
