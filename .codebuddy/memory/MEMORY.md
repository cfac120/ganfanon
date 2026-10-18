# 项目记忆（CeramicTrade / ganfanon）

> 2026-09-17 第二次精简：按主题合并，压缩历史过程细节；过程细节见各日 `YYYY-MM-DD.md`。

## 项目与文档
- 陶瓷外贸 B2B：8 个 Go 微服务（gateway/user/product/order/sourcing/payment/ca/notify）+ gateway SSR 前端；方案基线 `ganfanon.md`（v4.6）。
- **唯一事实源 = 需求文档**：`docs/superpowers/requirements.md`（后端）+ `requirements-frontend.md`（前端）；与方案冲突以需求文档为准；实现计划在 `docs/superpowers/plans/`。
- 编号纪律：缺号封存不复用、不重编号；删条目「留号 + 标原因」；引用方案事件须带「方案」前缀（SE4 为封存缺号）。
- 审查口径：只给「问题 + 修改建议」（对话内），不写通过项、不产出报告文件。
- 变量名裁决：`DB_NAME`、`CA_MASTER_KEY` 保留；镜像仓库 `ghcr.io/cfac120/<service>`。

## 架构骨架（§八 ST1–ST11 = 权威源）
- `services/` 恰 8 个；proto 7 包（ST4 同包双 service：`ca/v1`、`product/v1`；gateway/notify 不设 v1）。
- MySQL 6 库 + notify 走 MongoDB。ST8：main 只组装、`cmd/config.go`、禁 wire/fx；ST9 关停顺序：主服务→outbox→metrics；ST11 新服务 checklist。
- **阶段边界（用户定）**：基础设施与文档口径对齐阶段；`pkg/*`、`services/*` 代码修复留编码阶段；例外 = 明确要求的代码修正 + 基础设施配置本身。
- 编译：本机 `GOFLAGS=-mod=mod` 冲突 → 用 `GOFLAGS=-mod=readonly`；`buf generate/lint` 可用。

## 定死口径 A（编码实现依据）
- **鉴权 R580**：身份唯一来源 = `pkg/jwtx` 自行验签 Bearer；`X-User-*` 仅日志标注，禁 header 信任；`JWTAuthMiddlewareWithRevocation`（iat≤revokedAt→401 fail-closed；store 不可用降级+WARN+指标）。`RequireRole` 含 GC54（admin 自动加 senior_admin）。角色 6 个，无 `order_tracker`。测试铁律：签 JWT + 反向断言。
- **限流 R560**：IP→角色双层令牌桶，进程内；多副本限额=配置×副本数（MVP 接受）。429=E5 `42900`+`Retry-After: 1`；审计三元组 `ratelimit_exceeded`/`quota_exceeded`/`-`。
- **jwtx / U24 对齐（2026-09-22 全部落地，详见 `2026-09-22.md`）**：§2.3 jwtx 依赖 = `logger、apperr、locale`；J0 例外登记（`LOG_MODE` + M4 一次性标志）；J1 四参 + `ErrInvalidRegion`；J2 `prevSecret ...string`；J5 +`RegionIDFromToken`；J12 claims 全集 **8 项**（`iat` 必需、**不签发 `jti`/`nbf`**、`region_id` 1–9、**kid 决定密钥**：标 `k0` 只认 prev）；§3.5「API 归属」= jwtx 只出 J3/J4/J13 原语 + J12 验签面（含 `RevocationChecker`），rotation 编排归 user-svc U24；L18 +`refresh` / L19 +`reuse_detected`；M4 与 U24 登记 **store 预算 2s**；**新增 Redis 键 `user:refresh_lookup:{token_hash}`→user_id**（GC17 附表 A：不透明 refresh 只带 token 本身，刷新端点公开，反查是唯一定位入口）。
- **jwtx 代码现状**：`refresh.go` = 不透明串 + SHA-256 hex + HKDF-SHA256(独立 salt/info) AES-256-GCM 密文（`Encrypt/DecryptRefreshPayload`）；access 侧 iat 必需（`WithIssuedAt` + 判空 fail-closed）、region 双向校验、`logSafe` 兜底；**rotation.go / anomaly.go 已删除**（不再导出 TokenStore/RotateRefreshToken/AnomalyDetector）。
- **user-svc U24 现状**：`store.TokenStore`（Issue/Rotate/Reissue/Entry/RevokeAll/RevokedAt/LookupUser）+ 原子 rotation 单 Lua 脚本；`revoked_at` TTL 900s；Refresh = 反查 → 回读权威 role/region/status → 60s 窗口内返回 `replaced_by` 链上 active 的**同一条** token / 链断裂降级新发 / 超窗 WARN+指标+**首次即 RevokeAll**。
- **U24 实现口径（已登记）**：刷新时按反查 `user_id` **回读权威行**——`role`/`region_id` 以此为准（token 不承载 claims），`disabled`/`pending_review` 一律 **401**（FE12/FE8：清 token 后重新登录再走 U5/U20 的 403）；**Redis 故障时 U5 登录 fail-closed（503）**（不透明 refresh 必须先写条目 + 反查键；`user:login_fail`/`user:pwd_fail` 计数仍 fail-open）。
- **已知既有失败（非本轮引入）**：user-svc `internal/service` 7 个测试函数（`TestAssign_*` / `TestLogin_WrongPassword` / `TestLogin_ForbiddenStatus` / `TestLogin_DailyFailLockout` / `TestRegister_FullFlow`）期待未脱敏邮箱，而 GC46/L21 的 `MaskEmail` 已自动脱敏（`b***@example.com`）→ 待按 `x***@domain` 期望值批量修订。
- **审查登记**：`requirements-governance.md` §十 已新增「存量代码审查登记（2026-09-22 · pkg/jwtx + user-svc 契约面）」（判定统计 / 代码落地 / 文档登记 / 未执行 / 机械回执），既有 2026-09-13 条目未动。
- **事件 R240**：通知事件 #N（19 条非连续）+ 服务间 SE1–SE13；WS 5 / 邮件 6 / 仅 inbox 8；Kafka 18 条；inbox 先行。notify 订阅 4 topic（不含 payment）。`event_id`：Outbox 取 id、直发自生成、死信重放复用原值。
- **分页 R300（GC23）**：REST `page`+`page_size`（默认 20/上限 100/超限 400）；唯一例外 = notify inbox 与会话历史用游标（禁 skip）。
- **死信端点 R260**：`/api/v1/admin/ops/{service}/dead-letters`，5 服务，白名单 400。
- **审计 R320/R340**：action=L18 / result=L19 / resource=L20（`{type}:{id}`；gateway 组 4 个固定 `-`）；SSR 页面访问不带 action。
- **错误码 R280**：E2/E3/E4/E5/E7/E9/E10；`ErrUpstreamUnavailable=50200`(502) 仅 gateway；413 由 HTTP 层拦；200/201/204。
- **pkg/apperr 口径（2026-09-20 定）**：`NewErrorResponse(appErr *AppError, traceID)` 收**指针**（nil→ErrInternal）；`ErrorResponse` 有可选 `Details any`（`omitempty`，CR2 逐行最新价经此承载）；便捷包装已由 `FromGRPCError` 更名 **`FromGRPCErrorNoFallback`**（短名诱导丢 fellBack）；`HTTPStatus` 按已登记哨兵精确命中 + 4xxxx→400/其余→500，**不按百位段取**；`codes.Internal` 必须在映射表内（否则误触 E9 兜底）；`Unimplemented` 经 `GRPCCodeToHTTP` 直返 501、`fellBack=false`；`codes.OK` 不纳入映射；trace_id 判据三处统一 `HasTraceID()`；**契约 message 一律英文**（含限流/锁定/待审核/出运重放），前端原样展示。新增 E11（调用方兜底 WARN 审计，禁在无 WithFallback 下用于 gRPC 出站）/ E12（错误体必须经 NewErrorResponse 构造，禁 gin.H 手工拼装）。user-svc 4 处 FromGRPCErrorNoFallback 与 middleware 限流手写体按 E11/E12 留待各服务实现阶段改造（本轮未动调用方语义）。
- **gRPC R400**：§2.5 弹性表 10 行；拦截器链 `CallerService→Timeout→Retry→CircuitBreaker`；helm 10 地址键；REST 地址勿用 `-headless`；Helm 模板勿嵌套 `{{ }}`。

## 定死口径 B（编码实现依据）
- **定时 R480**：4 leader 定时器（选举/续约 10s、任务 60s）+ 1 CronJob；每日 Asia/Shanghai：U22 00:00、PR10 00:30、mysqldump `0 2 * * *`；CronJob 必须显式 `spec.timeZone`；抢锁失败跳过本轮禁无锁执行。
- **探针 R500**：`ceramic.restProbe`/`ceramic.grpcProbe`（后者仅 payment/ca）；grace 40s + preStop sleep 5 + `SHUTDOWN_GRACE=25s`；compose 8 服务全 healthcheck、`service_started`=0。
- **镜像 R520**：8 Dockerfile 同构（golang:1.26-alpine→alpine:3.21、CGO 静态、ca-certificates+tzdata、UID 10001）；`fix-log-dir-owner` initContainer 排 wait-for-migrations 前；CI 只产 `:sha`+`:latest`(dev)，`:staging`/`:stable` 手动 promotion。
- **配置注入 R540**：非敏感可调参数走 `global.config`→configmap（corsOrigins 非 dev 必填硬门、ratelimit、kafkaTopics×5、wsMaxConnections、defaultRegionId、sourcingQuoteWindowHours、outbox 两键）；GC43 登记容器变量；`S3_ENDPOINT`=host:port。
- **备份 R440（GC42）**：Velero 快照 mongodb/rustfs/es/`<release>-mysql-backup`（排除 redis/kafka）；每服务 mysqldump CronJob（专属账号+Secret、保留 7d、PVC 20Gi、Forbid、900s）；RPO≤24h/RTO≤2h/季度演练。
- **NetworkPolicy R420**：共 15 个（业务 8+基建 6+ES 1）；`ingressNamespace` 精确匹配；`kubeletPodCIDR` 默认空；一次性 Job 靠显式标签放行。
- **告警 R360/R380**：Grafana Alerting 经 SMTP；新增指标表 11 行；熔断 open 5min 告警；不引入 Kibana/ES 数据源。
- **日志/ES**：Filebeat hostPath `/var/log/ceramic` → audit 365d / app 7d；ILM+模板 = `scripts/init-es.sh`；集群内 ES 仅 dev；staging/prod 外部托管（fail 硬门）；`ES_API_KEY` 只读 / `ES_WRITER_API_KEY` 只写。
- **pkg/logger 口径（2026-09-17 裁决 + 修复，已登记需求文档）**：GC43 默认 `production`/`info`；env 空串=未设置；level 仅 L5 四档（dpanic/panic/fatal 拒绝）；dev console 彩色；JSON `ts`=**整数毫秒**（对齐 ES `date` 默认 format；zap 自带 `EpochMillisTimeEncoder` 是浮点毫秒，勿用）；**审计不受 `LOG_LEVEL` 过滤**（按 msg 分流到固定 Info 门槛的独立 file core，`LOG_LEVEL=error` 仍落盘，§3.1 收尾段）；GC46 PII 脱敏唯一实现 = `pkg/logger.MaskEmail`（**L21**），`Audit`/`AuditFailure`/`AuditWithFields` 自动脱敏全部字符串字段；轮转取值范围 1–1024 / 0–100 / 0–365（登记 **L6**，GC43 指回 L6）；初始化写权限探针 fail-fast；单例 `atomic.Pointer` + cleanup 关句柄。依赖方（user-svc 等）历史断言待大规模修订时改为 `x***@domain` 期望值。
- **CI/CD R460**：7 job + `cd.yml`；config-check = compose×2 + helm×3 + 硬门反证 + 迁移漂移门 + doclint；CI migrate v4.20.1。
- **本地栈 INF1–INF10**：compose 13 镜像 tag 与 helm 一致；MySQL 6 独立账号；Redis ACL 8 账号（aclfile 不接受注释行）；`scripts/migrate.sh` 分批+重试；观测配置权威源 `configs/`、helm 内嵌为副本。

## 遗留待办
- G1 `make dead-letter-replay` 延后至编码阶段；E4-B 自建 ES TLS 组件；`docs/grpc/grpc-api-docs.md` 旧文案待 `make proto-docs` 重生成。
- 待联网锁 tag：C8 rustfs + **MailPit（2026-09-17 新增，compose-only 组件，暂 latest）**。
- 本地注意：MIGRATE_DSN_USER_SVC 走 3307（宿主 3306 被占，本机特例）；本地 RustFS 旧数据卷若以 rustfsadmin 建，换 ceramic-dev-s3 凭据后须 `down -v` 重建；Jaeger v2 健康端口 = **13133**（14269 为 v1 已废弃端口；v2 镜像 distroless 无 shell/curl，compose 不设 healthcheck、K8s 用 kubelet httpGet）。

## 文档治理
- 需求文档 = 唯一事实源；审查第一优先 = 自足性；工具：`requirements-governance.md`、`requirements-id-registry.md`、`scripts/review/doclint.py`、冻结基线 `docs/superpowers/backup/`；**提示词资产在 `.codebuddy/prompts/`**（五件：review / plan / plan-review / code-review / go-review；`.codebuddy/rules/` 放规则不是提示词）。
- 流程：审查轮只出问题清单 → 用户说「修」后原子脚本修正 + 断言 + doclint 归零。

## 用户偏好
- 审查只留「问题 + 修改建议」，不写通过项、不形成报告文件；实事求是、不恭维、不过度思考编造问题。
- 文档修订：单次原子脚本 + 命中数断言；节奏：「按 1 继续」= 按上轮选项推进。
- 阶段纪律：不越界改业务代码；基础设施配置与文档口径可改。
- **审查验证口径（2026-09-20 用户定）**：`services/*` 是待大改的存量代码，其编译/测试结果**不构成结论，不得纳入验证口径**（跑它只会跑偏 + 浪费时间）；验证只跑 `pkg`，调用方用法只静态读原文。已同步 `code-review-prompt.md` / `go-review-prompt.md`，且**提示词内只保留「cd pkg」命令本身，不写 services 排除语句与原因**（用户要求）；到审服务代码阶段再补 `services/<svc>` 命令。

## 工具经验
- 同文件多处编辑必须串行或单次原子写入（并行 replace 会丢更新）；`write_to_file` 前必先 read。
- **跨轮次基线会变**（用户/其他会话并行编辑）：动手前必须重读原文并核 `mtime`/`git diff`；2026-09-22 曾遇 `requirements.md` 的 J0/J1/J2/§2.3 与 `pkg/jwtx/rotation.go`（`RecordExpiredAttempt`→`RecordReuseAttempt`）在审查期间被改，按旧快照写锚点必错。
- 禁止用截断输出下「口径缺失」结论；关键词未命中 ≠ 缺失，须读每处用法。
- 脚本报错先看原文再定性；glob 会漏 `_*.tpl`/`files/`。
- helm 验证无本机 helm → 临时下载渲染后删；`write_to_file` 与 `execute_command` 同批可能读到 0 字节 → `wc -c` 复核。
- **本机 claude CLI**（nvm node v24 + npm 全局包）：报 "native binary not installed" = 平台可选依赖未落盘（包内 `node_modules/@anthropic-ai/` 空、`bin/claude.exe` 仅 500B stub）。修法：`npm i -g @anthropic-ai/claude-code-linux-x64@<与 wrapper 同版本>` + `node <全局包>/install.cjs`，`claude --version` 验证；不必重装 wrapper 包。
