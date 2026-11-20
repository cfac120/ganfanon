# 需求文档治理原则与验收门槛

> 本文件记录"需求文档如何被审查、修订、判定合格"的规则，供后续会话与本仓库协作者直接引用。
> 确立日期：2026-09-13。**变更规则**：结论性条款（§一–§九）**直接改写为现行事实，不保留作废文本**（旧口径只在本文件外留痕）；§十 审查结论登记等**历史记录条目**才追加不覆盖。

## 一、唯一事实源（2026-09-13 确立）

- **`docs/superpowers/requirements.md` 与 `requirements-frontend.md` 是唯一事实源。**
- **实施计划（`docs/superpowers/plans/`）、已完成代码（`services/`、`pkg/`、`proto/`、`helm/`、`docker-compose*.yml`）、既有审查报告均为历史产物**，不作为实现依据；后续再对照需求文档改代码与实施计划。
- **区分「口径依据」与「接口事实」（追加不覆盖，2026-10-15）：** 本节的"不作实现依据"禁止的是把代码 / 部署配置当**口径依据**（即回答"该怎么实现"）；同一批已落地产物（`pkg/` / `proto/` / `helm/` / `configs/` / `scripts/` / `docker-compose*.yml`）同时是**接口事实**——引用其中具名物（函数 / 签名 / env / Redis key / topic / 指标 / 端口 / 迁移序号）必须**实测存在且同名同义**，不得凭记忆写。两者不冲突：**实测只回答"存不存在、叫什么"，不回答"对不对"**；判"对不对"仍只看需求文档，代码与文档不一致时按下方"文档缺口"处理。（同时消除与 `.codebuddy/prompts/plan-prompt.md` / `impl-prompt.md` / `plan-review-prompt.md` 中"接口事实"条款的长期措辞冲突）
- 推论：**凡只存在于代码 / 部署配置里的结论，按"文档缺口"处理**，不得以"代码里是这么写的"作为依据。审查的第一优先项从"与代码一致"改为"**自足性**"。

## 二、与方案文档（`ganfanon.md`）的关系

- **层级**：技术方案 `ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型）；需求文档是对方案的**细化与落地拆分**，**不得违背方案总体约定**。粒度不同不算违背（方案讲设计与流程，需求讲实现细节）。
- **冲突裁决**：需求 ↔ 方案冲突时，**先判方案本身是否明显错误**——
  - 方案无误 → 判「冲突歧义」，**改需求**对齐方案总体约定；
  - 方案明显错误 → 判「不可实现」，**先改方案、再同步需求**，并在需求文档标注「（与既有实现不同：原因）」（§七.5）。
- **与 §一 的分工**：§一 规定需求文档是**实现依据**的唯一事实源，本条规定需求文档与方案的**层级次序**；两者不冲突——`plans/`、`services/ pkg/ proto/ helm/`、旧审查报告仍不作为实现依据。
- **审查落点**：该裁决已写入 `.codebuddy/prompts/review-prompt.md` 公共章程第 1 条，6 轮审查每轮均适用。

## 三、编号治理

1. **不重新编号**（2026-09-13 决定）。历史引用与审查报告的可追溯性优先于"号连续"。
2. **缺号封存、不复用**（原有约定，继续执行）。
3. **今后删除条目一律"留号 + 标注原因"（不再物理删除整行）**——否则缺号与"笔误漏写"在文本上不可区分，编号存在性无法机械判定。
4. 台账见 `docs/superpowers/requirements-id-registry.md`；校验规则：**任何引用号必须 ∈（已定义号 ∪ 已封存号）**。
5. **跨文档编号空间须显式标注**：`SE1–SE13` 属方案 §七事件编号，本文件不定义；引用时强制带「方案」前缀（依据 `requirements.md` §2.2 口径说明）。

## 四、环境变量归属（2026-09-13 决定）

- 容器内 / 部署注入类变量统一登记进 **GC43**（主表 + 附表 GC43-A），不再散落在 compose / helm 注释里。
- 地址类变量命名口径：`REDIS_ADDR`（禁 `REDIS_HOST`）、`MONGO_URI`（禁 `MONGO_HOST`）、`CA_SVC_GRPC_ADDR`（禁 `CA_ADDRESS`）、其余 `<下游>_SVC_GRPC_ADDR`。
- 部署清单出现别名即视为部署缺陷，对齐阶段按需求文档修正。

## 五、执行状态

- `CLAUDE.md` 的**计数基线已对齐**（2026-10-10 用户指示，解除 2026-09-13"暂不改"）：§一 GC 范围 → **GC1–GC56**、§九 端点 → **111**（2026-10-01 SPU-SKU 重构后由 112 校正）。**§一"历史产物不作依据"条款不因本次对齐而放宽**——`plans/`、旧审查报告仍不作依据。

## 六、"质量足够高"的验收门槛（可判定）

| 门槛 | 判定方式 | 现状 |
|---|---|---|
| **自足**（No Gap） | 交付物清单 × 定义要素矩阵（字段 / 类型 / 约束 / 角色 / 幂等 / 失败处理），逐格有定义 | 待执行（下一步） |
| **无悬空**（No Dangling） | 引用号 100% ∈（定义 ∪ 封存） | 已达标：`doclint` C1 段 = 0 |
| **单值口径**（Single Value） | 同一概念的数字 / 集合 / 命名唯一 | 部分：表格与编号已机械校验；数字口径聚类待建 |
| **可实现**（Buildable） | 每条写链路五问齐备：触发 / 数据源 / 权限归属 / 失败幂等 / 终态可见 | 待执行（语义层） |

## 七、审查与修订流程纪律

1. **冻结窗口**：审查期间不改文档；每轮修订完成后重跑机械检查，防修订引入新错。
2. **一轮只带一个维度**（机械 / 集合 / 自足 / 语义），多维度同看必漏。
3. **可复算**：机械层结论一律来自 `scripts/review/doclint.py`（确定性、可重跑），不依赖人工记忆。
4. **横切改名脚本化**：先导出"编号 → 全部出现位置"映射再批量替换。
5. **与既有实现不同处显式标注**：在需求文档中标注 `（与既有实现不同：原因）`，避免对齐阶段逐条回查"这是刻意新口径还是当初实现更对"。

## 八、基线备份

- 冻结基线：`docs/superpowers/backup/2026-09-13-baseline/`（两份需求文档 + `ganfanon.md`，含 `MANIFEST.sha256`，只读，不参与后续修订）。
- 校验：`cd docs/superpowers/backup/2026-09-13-baseline && sha256sum -c MANIFEST.sha256`。

## 九、工作顺序与进度

| 步骤 | 内容 | 状态 |
|---|---|---|
| 1 | 备份基线 + 原则落盘（本文件） | 完成 |
| 2 | 机械层：`scripts/review/doclint.py` + 报告按需重生成、不留存 | 完成（首轮；**已知机械缺陷已全部修复**，G/D2/D3 归零，退出码 0） |
| 3 | 编号台账 `requirements-id-registry.md` | 完成（首版 + 修复记录） |
| 4 | 自足性审查：交付物清单 × 定义要素矩阵 | **完成**：结论已登记于本文件 §十——10 类交付物全覆盖（端点 / 数据模型 / 状态机 / 事件 / 通知 / 错误码 / 指标 / Redis key / env / RBAC）。结论：核心层均已"已定义"，待改项 8 项（见报告 G 段） |
| 4b | 自足性待改项 ①–⑦ 执行（列清单 / 角色枚举化 / 响应指针 / #30 / topic 分区键 / N43 / E10） | **完成**：23 处替换全部通过（带命中数断言的原子脚本，已删除）；内容见需求文档与 §十登记 |
| 4c | 自足性待改项 ⑧（13 处写端点幂等判定） | **完成**：12 项闭环（4 已定义 / 6 天然幂等 / 2 补定义），余 `POST /admin/coupon-templates` 已按建议 ② 落 `name` UNIQUE 防重；统计见 §十 |
| 5 | 拆分 §四 + 索引（保留 `4.x` 小节号，使既有 `§4.x` 引用零改动） | **完成（2026-09-13）**：`requirements/` 下 7 个服务文件（`4.3-4.5-ca-svc.md` 含证书 + 合同两节），正文**逐字节搬迁**（含保真断言）；主文件 §四 保留索引表；导航索引 `requirements-index.md`。**待办：`CLAUDE.md` 第 6 行的"任务分解"入口需要补一句"§四 细节见 `requirements/`"，待用户解除"CLAUDE.md 暂不改"后执行** |
| 5b | **拆分后全量回归**（历史修复项 → 可判定断言） | **完成**：一次性脚本已删除；**关系型不变量已并入 `doclint` H 段**（通知集合↔N12 / 事件名登记 / topic 规范集 / 端点表结构 / 通道合计 / 状态机与错误码 / 口径基线），当时结果 **86/86 通过** |
| 6 | 语义层：链路 × 五问矩阵 | 待执行 |

## 十、审查结论登记（2026-09-13）

> **规则：审查结论只把「可沉淀部分」写入本文件（≤10 行），一次性审查报告在登记后删除**——避免"报告与文档双轨"造成陈旧信息被误读为当前状态。**本表所有计数随正文修订同步；冲突时以正文为准**（`requirements.md` §九 端点表 / §一 GC 附表 / §三 E 段），仅标注为「历史登记口径、保留不改」的单元格除外。

### 覆盖矩阵（10 类交付物）

| 交付物 | 结论 |
|---|---|
| 端点契约（**111**） | 已定义；角色列 17 处非枚举已枚举化（复核：现行 111 行角色列全部为枚举集合，仅 gateway `*` 通配行为 `—`）；10 个仅总表端点已补响应字段指针 |
| 数据模型（38 对象） | 数据模型 38 对象：完备 11 / 部分 12 / 无列清单 15 → **缺口已按 10 处单点补定义修复**（OB2、OB5、OB7、CT1、CA1、CA7、U1、S6、PR1、PR3，共 10 项） |
| 状态机（6 个） | 全部单点权威（OR1 / PAY16 / CT5 / S14 / G4 / GC36） |
| 事件（26）/ 通知（19）/ topic（5） | 已定义；通道矩阵 1+4+6+8 = 19；topic 分区键见 GC19 附表 |
| 错误码（**E1–E13**）| 已定义；**13 个码值**（条目编号 E1–E13，E11 / E12 / E13 为 2026-09-20 新增的 `pkg/apperr` 实现面条款、**不新增码值**；码值以 §三 E2 / E3 段为准）；`message` 为对外契约（E10）|
| 指标 / Redis key（**26**）/ 环境变量（GC43+GC43-A） | 已定义，正文引用全覆盖 |
| 写端点幂等（**60 个写端点全覆盖**） | 现行口径 = `requirements.md` §九 通用约定 ⑧：三类默认口径（① 唯一约束兜底 / ② 覆盖语义 / ③ 状态机兜底）+ **19 个显式例外**（含 `POST /orders/{id}/progress` 追加式天然非幂等、`POST /orders/{id}/payments` / `POST /orders/{id}/acceptance` 台账判据、`POST /orders/{id}/qc` 同内容去重、`POST /admin/ops/stuck-orders/{id}/finish` 先 CAS 后写事件；**逐项清单以 `requirements.md` §九 通用约定 ⑧ 为准，本行不复述**）（发券两处无幂等键、创建 SPU 与两处预签名天然非幂等、reset-password 以最后一次为准、assignment 走 OR15、`POST /orders` 走 OR16、shipment 两处重放返 409、reissue 走 `nonce_id`、password-reset 走 OTP 单次消费、bids upsert、conversations read 单调推进）。本行「13 项 / 4 已定义 / 6 天然幂等 / 2 补定义 / 1 防重」为 **2026-09-13 历史登记口径，保留不改** |
| RBAC | 见端点行 |
| 部署与观测 | 已定义（GC1 / GC52 / DP 系列） |

### 未执行（唯一，属补强非补漏）
- 语义层「链路 × 五问」矩阵（触发 / 数据源 / 权限归属 / 失败幂等 / 终态可见）。

### 机械回执（可再生，不留文件）
- 最近全绿：**2026-09-13**。`doclint`：定义 592 / 真悬空 0 / 撞号 0 / 表格异常 0 / **H 段关系型不变量全部成立** / 退出码 0（同日历史修复项回归 86/86，断言清单已化为 H 段）
- 运行：`python3 scripts/review/doclint.py`（stdout；需要留存时 `--out <路径>`）——**唯一常驻工具**，只读、幂等

### 存量代码审查登记（2026-09-22 · `pkg/jwtx` + user-svc 契约面）

| 项 | 结论 |
|---|---|
| 判定统计 | 本轮 11 项：不符合需求 5 / 基础设施不一致 2 / 代码缺陷 4；「代码更优」3 条裁决为**保留代码 + 改文档**；需求疑点 5 条按建议落文档，另新增 2 条（refresh 定位键缺失、U24 fail-open 与 J3 结构性冲突） |
| 代码落地 | jwtx：J3 / J4 / J13 原语（不透明串 / SHA-256 hex / HKDF-SHA256 + AES-256-GCM）、删 `jti` 与 rotation 编排（§3.5「API 归属」）、`iat` 必需 + `region_id` 双向校验；user-svc：U24 存储（Hash + 反查键 + idx + 900s 吊销时间戳 + 原子 rotation 脚本）与 Refresh 全流程（60s 窗口 / `replaced_by` 链回溯 / 首次即吊销） |
| 文档登记 | GC17 附表 A 新增 `user:refresh_lookup:{token_hash}`；J3 / J4 定位口径；J12 补 `kid` 语义；M4 + U24 登记 store 预算 2s；L18 `refresh` / L19 `reuse_detected`；U24 补分工句、账号权威与 status 闸门、登录 fail-closed |
| 未执行 | `services/*` 其余历史偏差（契约 message 中文化等）；user-svc 7 个测试函数期待未脱敏邮箱（GC46 / L21 `MaskEmail`）待按 `x***@domain` 批量修订 |
| 机械回执 | 2026-09-22：`doclint` 定义 621 / 真悬空 0 / 表格异常 0 / 退出码 0（悬空 13 = 既有方案事件）；`cd pkg && go build ./...` / `go vet ./...` / `go test -race ./jwtx/...` / `golangci-lint run ./jwtx/...` 全绿；user-svc `go build ./...` + `go vet -tags integration ./...` 通过 |

### 文档修订登记（2026-09-24 · M4 合并 J6 / J7 + 身份中间件迁 `pkg/middleware`）

| 项 | 结论 |
|---|---|
| 需求合并 | §3.7 J6 / J7 并入 §3.8 M4（**留号 + 行内标注合并原因**，不物理删行）；J5 的便捷提取收口至 M6（`CtxUserID` / `CtxUserRole` / 新增 `CtxRegionID` 承接 `region_id` 取用面）；J 系列末尾新增 **J14**（`NewTokenValidator` = J2 验签面热路径入口，不新增 JWT 语义） |
| 归属改写 | M4 实现名：`middleware.JWTAuth` / `middleware.JWTAuthWithRevocation`；§3.5「API 归属」、§2.3 依赖表（jwtx 与 middleware 两行）、J0 例外条款同步指向新归属；`auth_revocation_check_unavailable_total` 指标定义随迁 `pkg/middleware` |
| 代码迁移 | `pkg/jwtx/middleware.go` + `middleware_test.go` + `middleware_internal_test.go` 整体迁入 `pkg/middleware`（`jwt.go` / `jwt_test.go` / `jwt_internal_test.go`）并改名；`UserIDFromToken` / `RoleFromToken` 删除（与 M6 重复）、`RegionIDFromToken` → `CtxRegionID` |
| 调用方 | user-svc：`router.go` 改用 `middleware.JWTAuthWithRevocation` + `middleware.RevocationChecker`；`router_test.go` 全部 `Deps` 构造点补非 nil 吊销来源（M4 的 nil store 装配期 fail-fast 在迁移前同样触发，属既有测试装配缺陷） |
| 机械回执 | 2026-09-24：`doclint` 定义 627 / 真悬空 0 / 撞号 0 / 表格异常 0 / 裸 `SE#` 0 / 退出码 0（J 系列 15 条、无缺号）；`cd pkg && go build ./...` + `go test -race -count=1 ./...` 全绿；user-svc `go build ./...` + `go test ./internal/handler/...` 通过 |

### 存量代码审查登记（2026-09-26 · `pkg/otelx`）

| 项 | 结论 |
|---|---|
| 判定统计 | 本轮 3 项：不符合需求（契约承诺覆盖不全）1（C100）/ 代码缺陷 2（C101 接缝与测试缺口 / C102 弃用 API）；「代码更优」1 条（G1 resource 默认探测器）裁决为**保留代码 + 改文档**；需求疑点 2 条（Q1 OT1 resource 属性集留白、Q2 §2.3 metrics 装配面不精确）按建议落文档 |
| 代码落地 | otelx：两条降级分支同步 `otel.SetTracerProvider(noop)`、`trace.NewNoopTracerProvider` → `trace/noop.NewTracerProvider`、新增 `newResource` 接缝 + resource 失败用例、degrade 用例补全局断言；测试注释旧轮审查编号改引 OT 契约编号 |
| 文档登记 | OT1 补降级同步注册全局与 resource 默认探测器口径两句；§2.3 pkg/otelx 行限定独立 `/metrics` 装配仅 3 服务（与 GC52 对齐） |
| 机械回执 | 2026-09-26：`doclint` 定义 629 / 真悬空 0 / 撞号 0 / 表格异常 0 / 退出码 0（悬空 13 = 既有方案事件）；`cd pkg && GOFLAGS=-mod=readonly go build ./...` / `go vet ./otelx/...` / `go test -race -count=1 ./otelx/...` 全绿 |

### 文档修订登记（2026-10-01 · SPU-SKU 重构后端点计数校正）

| 项 | 结论 |
|---|---|
| 端点计数 | §九 9.1–9.6 实有 **111** 端点（`PUT /api/v1/admin/products/{id}/region-prices` 随 SPU-SKU 重构取消，PR13 / AD48 封存），`requirements-index.md` 已同步；本文件 §十 覆盖矩阵「端点契约（112）」为 2026-09-13 历史登记，保留不改 |

### 文档修订登记（2026-10-15 · E 系列范围 / INF 归属 / CI1 注记 / §一 边界）

| 项 | 结论 |
|---|---|
| E 系列范围 | 正文 §3.3 实测定义行 **13 条**（E1–E13，E11–E13 于 2026-09-20 新增）；已同步本文件 §十 覆盖矩阵、`requirements-index.md` §三与 §一、`CLAUDE.md` 架构指针表（旧写 E1–E10） |
| INF 归属 | INF1–INF10 实测在 `requirements.md` **§3.12**（标题紧随其后），非§四之后也非§七；`requirements-index.md` 两处旧写「§四之后 `:606`–`:615`」已改为按节名定位并删除易漂移行号 |
| 附表漏列 | `requirements-index.md` §一与 §三只列 GC43 / GC43-A，实测主文件另有 **GC43-B（各服务启动必需配置键）**，已补登 |
| CI1 注记过期 | 实测 `Makefile` 已提供 `migrate-up` / `migrate-down`（转调 `scripts/migrate.sh`）/ `docker-build` / `docker-push` / `dev-up` / `proto` / `lint` / `test` / `build` / `helm-sync-migrations`，**仅 `dead-letter-replay` 仍缺**；CI1 已改写为「实有 + 唯一待实现项」并指向 §九 的死信重放端点现有口径 |
| 机械回执 | 2026-10-15：`doclint` 退出码 0（真悬空 0 / 撞号 0）；改动只落上述目标行，未动其它条目 |
