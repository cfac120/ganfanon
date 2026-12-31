# E2E 缺陷登记

E2E 实施与审查中暴露的**产品 / 基础设施缺陷**的登记处（总述 §4.3 纪律 6）：登记 → 由单独修复流程处理 → 修复后回归对应用例。

本目录只登记，不放修复。产品代码、`docker-compose*.yml`、`scripts/` 等不在 E2E 计划的改动范围（纪律 8），不得在 `e2e/` 内改产品代码或配置来消红。测试代码自身的缺陷不登记在此，直接修。

## 登记口径

- **已回归 / 已裁决条目缩减为五字段**：问题 / 来源 / 根因 / 处理办法 / 处理结果（2026-12-29 按计划所有者决定缩减）。未修复条目保留完整登记（编号、发现来源、被测构建、现象、配置事实、根因、证据、影响、不影响的、分级、状态、修复方向、回归方式、未确认项）。
- 分级沿用总述 §1.2：S1 数据损坏·重复支付退款·越权·核心流程不可用·消息丢失；S2 核心功能错误·关键故障不自愈·主要观测链路缺失；S3 有规避方式的局部问题或低风险体验问题。S1/S2 须清零，S3 须有处理决定；分级由需求负责人确认。
- 状态：`未修复` / `修复中` / `待回归` / `已回归` / `已裁决`（仅 S3）。
- 证据只写指针与观测值摘要，不复制口令、OTP、token、DSN、私钥等 GC46 禁入值；运行证据本体留在仓库根 `tmp/e2e/`（不入库）。**已回归 / 已裁决缺陷（DEF-001～005）自 2026-12-29 起按计划所有者决定缩减为五字段结论**；`tmp/e2e/` 下的运行证据本体属本地不入库产物，2026-12-31 按计划所有者决定清理：测试计划追记已登记的轮次与未登记的中间轮一并清理，只保留后续测试的运行依赖与活台账正文仍引用的证据——`tmp/e2e/s7*` 仅余 `s7r2f3588a0` 轮的证据目录与 make 日志（DEF-005 / DEF-006 引用的轮次）；各追记中指向已清理证据的路径不再对应实际文件。未回归缺陷（DEF-006）与活台账绑定的证据仍保留。

## 索引

| 编号 | 标题 | 分级 | 状态 | 影响的阶段 |
|---|---|---|---|---|
| E2E-DEF-001 | OTLP 端点缺 scheme，8 个业务服务 trace 导出全部失败 | S2（待需求负责人确认） | 已回归 | 7、9、10、12 |
| E2E-DEF-002 | must_change_password 强制改密拦截仅 user-svc 生效，跨服务口径差（[详情](E2E-DEF-002-must-change-password-guard-scope-s7-20261221.md)，批次 s7／2026-12-21） | S3（已裁决例外） | 已裁决 | 7 |
| E2E-DEF-003 | 支付同单重试连续两次失败时误返 409（FAILED→FAILED 的 affected rows 语义，[详情](E2E-DEF-003-payment-retry-failed-cas-409-s7-20261222.md)，批次 s7／2026-12-22） | S3 候选（待需求负责人确认） | 已回归 | 7 |
| E2E-DEF-004 | 供应商审核事务与 Outbox 写入出现 1213 死锁并返回 503（[详情](E2E-DEF-004-supplier-review-outbox-deadlock-s7-20261223.md)，批次 s7／2026-12-23） | S3 候选（待需求负责人确认） | 已回归 | 7 |
| E2E-DEF-005 | sourcing-svc 消费侧不开 span，寻源异步段在 Jaeger 不可见（[详情](E2E-DEF-005-sourcing-consumer-no-span-s7-20261224.md)，批次 s7／2026-12-24） | S2 候选（待需求负责人确认） | 已回归 | 7、10、12 |
| E2E-DEF-006 | 定时 / leader 任务自身不开 span，后台业务段缺少任务边界（[详情](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)，2026-12-25 由 DEF-005 拆分） | S3 候选（待需求负责人确认） | 待阶段12取得证据后再修复 | 10、12 |
| E2E-DEF-007 | upload_rejected_total{mime_mismatch} 分支黑盒不可构造，指标增量无任何测试断言（[详情](E2E-DEF-007-mime-mismatch-metric-blackbox-gap-s10-20261231.md)，批次 s10／2026-12-31） | S3 候选（待需求负责人确认） | 未修复（待后续优化项目处理） | 10 |

## E2E-DEF-001　OTLP 端点缺 scheme，8 个业务服务 trace 导出全部失败

- **编号**：E2E-DEF-001｜**状态**：`已回归`（S2，分级待需求负责人确认）｜**发现**：2026-12-19 阶段 6 审查

- **问题**：8 个业务容器持续输出 `traces export: Post "https:///v1/traces": http: no Host in request URL`，span 不进 Jaeger（`GET /api/traces` 返回 0 条）。阶段 7「核心全链路 Jaeger 覆盖 8 服务 span」、阶段 9 并发套件重叠证据、阶段 10 OBS-001 trace 覆盖、阶段 12 disruptive trace 可查在本缺陷修复前均无法成立。**不降级 noop**：span 仍 recording、trace_id 仍随日志与响应传播，只有导出环节断。
- **来源**：2026-12-19 阶段 6 审查，排查 `TestSmoke_ForgedTokenIs401` 一次 401 的拒因时在容器日志中发现。非阶段 6 改动引入（`docker-compose.yml` 最后改动为 `0d43911`／2026-12-13）。
- **根因**：`docker-compose.yml`（8 处）、根 `.env.example`、`helm/ceramic-trade/values.yaml`（经 configmap `tpl` 注入全部 8 Pod，staging/prod 不覆盖）的 `OTEL_EXPORTER_OTLP_ENDPOINT` 取值为 `jaeger:4318` / `localhost:4318`，**未带 scheme**。`otlptracehttp v1.44.0` 对该值 `url.Parse` 得 `Scheme="jaeger"/"localhost"`、`Opaque="4318"`、`Host=""`，拼出请求 URL `https:///v1/traces`，被 `net/http` 以 `no Host in request URL` 拒绝；只有取值为空才用内置默认值，非空但无 scheme 不回退、不报错（`pkg/otelx` 的降级仅在 `url.Parse` **报错**时触发，「parse 成功但无 scheme」静默产出空 Host 坏 URL）。只设 `OTEL_EXPORTER_OTLP_INSECURE=true` 同样失败（`http:///v1/traces`）。
- **处理办法**：补 scheme（2026-12-19，经计划所有者授权，属产品/配置侧改动、不在 `e2e/` 内）。`docker-compose.yml` 8 处改 `http://jaeger:4318`；根 `.env.example` 改 `http://localhost:4318` 并注「scheme 不可省」；`helm/ceramic-trade/values.yaml` 改 `http://{{ .Release.Name }}-jaeger:4318`，values-staging/prod 与 configmap 注释同步；`requirements.md` GC43 主表该键默认值改 `http://localhost:4318` 标注 scheme 不可省、OT1 同步。
- **处理结果**：`已回归`（2026-12-23）。8 处 compose 端点均带 `http://`、helm `values.yaml` 已带 scheme；8 个业务容器近 6h `no Host in request URL` 计数全 0；阶段 7 `TestJourney_JaegerCoverage` 断言 8 服务 span 覆盖 PASS；Jaeger `/api/services` 返回全部 8 个业务服务。CI 与 K8s 三环境按同一配置受影响、未直接观测（归阶段 14）。

## E2E-DEF-006　定时 / leader 任务自身不开 span，后台业务段缺少任务边界

- **登记日期**：2026-12-25（由 E2E-DEF-005 同族范围拆出）；[详情](E2E-DEF-006-cron-leader-no-span-s12-20261225.md)
- **状态**：`待阶段12取得证据后再修复`；**分级**：S3 候选（待需求负责人确认）。
- **现象**：任务自身无根 span；有仪表化下游的分支形成孤儿根 trace，纯 DB 且无业务副作用的路径不可见，不能凭 DB / ES 业务结果宣称任务 trace 已覆盖。
- **范围**：sourcing `DeadlineCron`、product 券 `Cron` 任务 A/B/C、order `LeaderWorker`、user `SupplierSnapshotCron`，以及 order / product / sourcing 三侧 `processed_events` 清理循环。
- **处置**：按阶段 12.3 先取得并归档未修复基线，再裁定任务粒度、OB9 豁免与全量采样成本，随后实施修复并重跑同场景取得对照 trace；基线证据未归档前不改产品代码。
