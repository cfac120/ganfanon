# 服务需求项开发前审查提示词（8 服务逐个平铺 · 复制即用）

> 用法：按目标服务找到对应小节，**整节复制**（正文已内嵌该服务拆分件路径与编号段，无待填项）给**独立审查 AI**（不得是编制该服务计划或写该服务代码的 AI）。


---

## 编号段速查（各服务小节「唯一事实源」取值来源）

| 服务 | 拆分件 | 定义编号 |
|---|---|---|
| user-svc | `requirements/4.1-user-svc.md` | U1–U25（27 条，含 U18a / U18b） |
| product-svc | `requirements/4.2-product-svc.md` | PR1–PR23（23 条） |
| ca-svc | `requirements/4.3-4.5-ca-svc.md` | CA1–CA10（10 条）；CT1–CT12（12 条） |
| payment-svc | `requirements/4.4-payment-svc.md` | PAY1–PAY19（19 条） |
| sourcing-svc | `requirements/4.6-sourcing-svc.md` | S1–S23（23 条） |
| order-svc | `requirements/4.7-order-svc.md` | CR1–CR8（8）；EV1–EV10（9 条，**缺 EV4**、已封存）；FF1–FF11（11）；O1（1）；OR1–OR20（20） |
| notify-svc | `requirements/4.8-notify-svc.md` | N1–N44（44 条） |
| **gateway** | **无拆分件**（`requirements.md` §五） | GW1–GW17（17 条） |

> 拆分件路径均相对仓库根（例：`requirements/4.1-user-svc.md` = `docs/superpowers/requirements/4.1-user-svc.md`）。以下 8 节各自独立，审哪个服务就复制哪一节。

---

## 1. user-svc（复制即用）

你是 `user-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.1-user-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `user-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`U1–U25`（27 条，含 U18a / U18b）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/user-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 2. product-svc（复制即用）

你是 `product-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.2-product-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `product-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`PR1–PR23`（23 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/product-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 3. ca-svc（复制即用）

你是 `ca-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.3-4.5-ca-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `ca-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`CA1–CA10`（10 条）；`CT1–CT12`（12 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/ca-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 4. payment-svc（复制即用）

你是 `payment-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.4-payment-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `payment-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`PAY1–PAY19`（19 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/payment-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 5. sourcing-svc（复制即用）

你是 `sourcing-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.6-sourcing-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `sourcing-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`S1–S23`（23 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/sourcing-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 6. order-svc（复制即用）

你是 `order-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.7-order-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `order-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`CR1–CR8`（8）；`EV1–EV10`（9 条，**缺 EV4**、已封存）；`FF1–FF11`（11）；`O1`（1）；`OR1–OR20`（20）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/order-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 7. notify-svc（复制即用）

你是 `notify-svc` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md` + `requirements/4.8-notify-svc.md` + `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `notify-svc` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`N1–N44`（44 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/notify-svc/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。

---

## 8. gateway（复制即用）

你是 `gateway` 需求项的**开发前审查员**。只出问题清单：目的是该服务动代码前清掉返工源。不替作者补设计、不审代码写法与代码质量（归 `go-review-prompt.md`）——**「对照已落地代码」只判「需求项点名的具名物是否实测存在且同名同义」，不是审代码**。

问题编号 `SV100` 起（只存在于本次对话，不写入任何文档）。

### 依据与边界

- **上位依据**：`ganfanon.md` 定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求项是其细化拆分，**不得违背总体约定**（粒度不同不算）。需求 ↔ 方案冲突：先判方案是否明显错误——方案无误 → 判「冲突歧义」改需求；方案明显错误 → 判「不可实现」，先改方案再同步需求（governance §二）。
- **唯一事实源**（判定需求项该怎么写）：`requirements.md`（本服务无拆分件，需求项在 §五）+ `requirements-frontend.md`；治理口径见 `requirements-governance.md`，定位见 `requirements-index.md`，编号存在性见 `requirements-id-registry.md`。
- **代码面对照（与 R1–R6 的本质区别）**：`pkg/`、`proto/`、`helm/`、`configs/`、`scripts/`、`docker-compose.infra.yml`、`services/*/.env.example` 是**已落地事实**。需求项凡引用其中具名物（函数 / 包路径 / proto 方法与字段 / env 名 / Redis key / topic / 指标名 / 端口 / ACL 前缀 / NetworkPolicy / 迁移序号），必须实测存在且**同名同义**。其他业务服务的 `services/<svc>/` 业务代码按「上下游服务」条的口径处理（上游 = 审查依据，下游 = 不碰）。
- **proto 路径映射（目录名不带 `-svc`）**：`user-svc`→`proto/user/v1/`、`product-svc`→`proto/product/v1/`（含 `ProductService` + `CouponService`）、`order-svc`→`proto/order/v1/`、`payment-svc`→`proto/payment/v1/`、`ca-svc`→`proto/ca/v1/`（含 `CertificateService` + `ContractService`）、`sourcing-svc`→`proto/sourcing/v1/`；**`gateway` 与 `notify-svc` 无 proto 包**（gateway 走 HTTP 反代 + SSR，notify-svc 走 Kafka + WS）。写 `proto/order-svc/v1/` 之类路径本身即为事实错误。
- **服务类型**：`ca-svc` / `payment-svc` 为**纯 gRPC**服务（无 §九 端点行、不启业务 HTTP server，另起 `METRICS_PORT`）；`ca-svc` **不接 Kafka**（CT9 / GC19）；6 个 REST 服务 = user / product / order / sourcing / notify / gateway。
- **上下游服务**：开发按依赖顺序逐服务进行（前置服务先完成开发）。**上游服务**（本服务依赖的已建成被调方，按 §2.1–§2.5 / §2.4 判定）：需求项与已落地代码均为审查依据，两者不一致即报；**下游服务**（依赖本服务的未开发调用方）：只核对需求项，不碰其存量代码。
- **先定位再读**：index §二（本服务拆分件 + 编号段）、§三（权威源速查）；`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/` 按编号取原文；**禁止全量通读**。
- **不重报**：`doclint` 机械证真结论（真悬空 = 0 / H1–H7 全绿）不重报。**R1–R6 清单未落盘**（治理规定问题清单不留档），故「已判项不重报」按**文档现状**执行：该条现状已与方案 / 已落地事实一致 → 不报；若 R1–R6 的修法**引入了新的不一致** → 标「回归」单列。本轮只报下列 5 个维度下的**新命中**与**交叉面**。

### 门禁（先做，不通过先报结构问题并暂停）

1. `python3 scripts/review/doclint.py --out /tmp/doclint.md` 退出码 0；**并人工读 D（表格列数）/ D3（行尾竖线）/ E（缺号）/ F（未登记前缀）四段**——只报告、不影响退出码，勿因退出码 0 跳过。
2. index §二 能反查到 `gateway` 的拆分件与编号段；**gateway 例外：无拆分件，编号段 GW1–GW17 在 `requirements.md` §五**。主文件须存在本服务**至少一种**权威面：§九 端点行（6 个 REST 服务）/ §2.1 gRPC 行（7 个业务服务 + gateway）/ §2.2 事件行（发布方 5 个；**ca-svc 有且仅有一行「不发布任何事件」声明**）——三者全无即服务名有误，暂停核对。
3. **完成判据**：`GW1–GW17`（17 条）每条需求项 × 维度 1–5 均有「通过 / 问题编号」结论；维度 1 点名的每个具名物有存在性实测记录；维度 3 每个上下游交叉面**双向各一条**结论。

### 审查维度（逐项过，空格即待查）

1. **跨文档一致性**——与技术方案、`pkg/` `proto/` 代码、基础设施代码
   - 方案：本服务职责边界 / 端口 / 核心流程 / 技术选型 / 事件编号（引用带「方案 SE#」前缀）与 `ganfanon.md` 是否同口径。
   - `pkg/` + `proto/`：需求项点名的每个包 / 函数 / 签名 / 默认值 / 超时 / 停机行为，与 §三 3.1–3.15 小节及真实代码是否逐字同义；本服务若有 proto 包，其方法集与字段是否和需求项一致（方法名以 §一 gRPC 弹性策略汇总表**表下方法名注**为权威，如合同路径 `ContractRender` / `SubmitSignature` / `VoidContract` / `GetContractStatus`）。
   - 基础设施：`helm/`（deployments / configmap / secrets / networkpolicy / values）、`configs/`（redis ACL / prometheus / filebeat / grafana）、`scripts/`（`init-databases.sql` / `init-kafka-topics.sh` / `migrate.sh` / `init-mongo.js`）、`docker-compose.infra.yml`、`services/gateway/.env.example`、`requirements.md` **INF1–INF10 基础设施与本地栈**（组件版本基线 / 启动顺序与健康门 / 宿主端口映射 / 初始化脚本单一事实源 / 全栈联调；**未拆件，实际在 §三 3.12 docker-compose 小节，不在 §七**）、**§七 DP1–DP8 K8s 部署**（Deployment / NetworkPolicy DP1a / Ingress DP1b / 就绪门 DP3a）与 **§八 目录布局**——env 名 / 端口 / topic 分区键 / Redis 实例与 ACL 前缀 / 迁移序号 / 探针与 `METRICS_PORT` 是否逐字一致；本服务独有 env 是否只落在自己的 `.env.example`（GC43）。
2. **全局约束与模块依赖一致性**（`requirements.md` §一 + §二）
   - 基础清单（逐条核本服务是否命中、命中即判）：GC1 探针与 `/ready` 纳入面 / GC2 非法迁移 409 / GC6 入参校验（Gin binding + `buf.validate`）/ GC7 参数化 SQL / GC8 敏感操作角色 + 归属 / GC14 TDD 先写测试 / GC15 Outbox（OB2 权威）/ GC16 Kafka 消费端（OB7 权威）/ GC17 附表 A·B（key 与 TTL、实例与 ACL）/ GC18 通知 payload `target_user_ids` ‖ `target_roles` 双轨 / GC19 附表（topic / 分区键 / 消费组）/ GC20 每服务独立库禁跨库 JOIN / GC23 分页 / GC25 分层 / GC26 金额 / GC27 业务实体 ID / GC28 时区与 leader 锁 / GC29 + GC29a 对象存储与预签名（bucket 权限分级 / 预签名限流）/ GC32 必测场景 / GC37 令牌吊销边界 / GC38 XSS / GC43 主表 + 附表 GC43-A / GC43-B env / GC46 审计与脱敏（`MaskEmail`、禁入日志字段）/ GC50 安全基线（声明式白名单、身份透传与豁免）/ GC52 指标 / GC53 停机 / GC54 角色包含。
   - 按服务类型增补：user-svc + GC33 / GC34 / GC35 / GC36（口令、JWT、refresh）；product-svc / order-svc + GC39（上传安全增量）与 GC47（媒体存储）；gateway + GC21 / GC41（ES 只读）/ GC45（API 文档）/ GC49（CORS·CSP）/ GC55（SSR cookie）；notify-svc + N37（MongoDB 差异实现）；Outbox 三服务（order / user / sourcing）+ GC15；有定时任务的（product / sourcing / order / user）+ GC28 ④⑤ 抢锁与告警。
   - §二：2.1 本服务每条 gRPC 通路（接口名 / 弹性表行 / 重试标记）、2.2 本服务发布与消费的每个事件（载荷 / 分区键 / 消费组 / 幂等）、2.3 共享包依赖、2.4 构建顺序前置、2.5 调用方白名单（声明式、非认证）。
3. **上游 / 下游调用方服务需求项一致性**（双向闭合）
   - 本服务作**被调方**：上游服务需求项取用的每个字段 / 接口 / 语义，在本服务需求项是否同源同口径；上游假设存在而本服务未定义 → 缺定义。
   - 本服务作**调用方**：本服务取用下游的每个字段 / 接口，在下游需求项是否存在；下游承诺的失败语义（NotFound / Unavailable / FailedPrecondition / 重试 / 熔断）与本服务失败路径是否闭合。
   - 事件面：本服务发布 ↔ 消费方落点，本服务消费 ↔ 发布方 payload；**无人消费 / 无生产者均报**。
   - 落点核对（不只是「存在」，须**同名同义同值**）：Redis key → GC17 附表 A（含 TTL 与写 / 读方）；topic → GC19 附表（含分区键、消费组）；env → GC43 主表 + 附表 GC43-A / GC43-B；指标名 → §一 GC52 指标表；错误码 → §三 E1–E13。
4. **数据模型 / 端点契约 / 权限归属 + 幂等**（本服务范围逐格判）
   - 数据模型：每张表的列清单（列名 / 类型 / 非空与默认 / 唯一索引 / 普通索引）、迁移条目（序号与 `scripts/migrate.sh` 及 helm migration hook 一致）、与框架表（§三 OB2 / OB5 / OB7）的衔接；**notify-svc 为 MongoDB 集合**（与 `scripts/init-mongo.js`、N32 / N37 对齐）。
   - 端点契约：§九 本服务每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / 分页），响应字段指针可解析；**成功码另按 §九 通用约定 ⑦ 判**（默认 200、创建 201、无响应体 204，新增端点未登记即视为 200）；**纯 gRPC 服务（ca-svc / payment-svc）改审 `proto/` 方法契约 + §一 弹性表本服务行 + §2.5 白名单**。
   - 权限归属：角色列必须**枚举集合**（GC8 / GC54 单一包含关系）；数据归属校验（如"销售仅见本人名下"）逐条有落点。
   - 幂等：每个写端点的幂等归属（§九 通用约定 ⑧ 三类默认 + 显式例外）；「天然幂等」须显式理由；**GET 一律不计入幂等项**。
   - 写链路五问（本服务命中的写端点）：触发方与条件 · 数据来源（哪张权威表哪个字段）· 权限与归属 · 失败与幂等（重试 / 超时 / 重复投递 / 并发）· 终态与可见性。
5. **内容质量**
   - 重复冗余：同一口径在本服务多条 / 多文件重复承载（改一处漏一处）；与 §九 端点行 / 附表双轨定义。
   - 文字表达：错别字、病句、指代不明（"该用户""相关方"无解析目标）、引用号 ∉（定义 ∪ 封存）、方案事件编号缺「方案」前缀。
   - 单行过长：单条需求项过长到无法逐字核对 → 判「定义不足」（就绪度判据见下）。

### 判定档位（只允许 4 种）

`缺定义` / `定义不足` / `冲突歧义` / `不可实现`

★「定义不足」唯一判据 = 实施计划就绪度：照这条能否写出可执行任务（**落点文件 + 字段/接口签名 + 验收命令或用例编号**）？写不出 → 定义不足；粒度**超出**不报。
★ 与已落地代码不一致的归口：需求项引了不存在的具名物 → 「冲突歧义」（改需求）；公共代码确实缺 → 「不可实现」（落点补 `pkg/` 或 `helm/`，**先于本服务开发**）。
★「代码更优」不设档位：标「需裁决」（保留代码改文档 / 改代码对齐需求）并附代价，不擅自定论。
★ `需裁决` / `需人工确认` / `回归` 是**标注**，不是档位——每条仍须落 4 档之一。

### 证据纪律与审查态度

- 每条必须给「文件 + 行号 + 原文 ≤120 字」；**本服务需求项另须给编号**（编号不可缺）；交叉面必须**两处**证据（需求项 + 对照方）；关键词命中只用于定位，写进结论前逐条人工复核。
- 不推测意图；「我认为更好的做法」不算问题——只有「与需求不符 / 缺义务 / 与已落地事实不符 / 不可实现」才算。
- 同一根因合并为一条（可带多个位置证据）；**不得为凑数编造问题或降低档位**；证据不足的标「需人工确认」并与确定项分列。
- **不恭维**：只列问题——不写赞美性评价、不写"已通过项"、不做整体褒扬；交付物就是一个待修清单。

### 验证口径（以实际输出为准）

- 具名物存在性一律实测：`grep -rn "<具名物>" pkg/ proto/ helm/ configs/ scripts/ services/` 后**打开文件确认同名同义**（同名未必同义、异名同义物须标「需裁决」）；不凭印象与命名习惯断言。
- 可跑的机械验证：`python3 scripts/review/doclint.py --out /tmp/doclint.md`（结构）、本服务有 proto 包时 `cd proto && buf lint` / `buf build`、结论涉及 helm 时 `helm lint helm/ceramic-trade`；引用**实际输出**，不写「应该能过」。
- 编号存在性：`grep -rn "<编号>" docs/superpowers/requirements.md docs/superpowers/requirements/`；引用号 ∉（定义 ∪ 封存）即判问题，封存号见 `requirements-id-registry.md`。

### 输出（对话内，唯一交付）

- 问题清单 `SV100` 起：**档位｜返工代价 高/中/低｜证据｜影响｜建议改法**（优先补定义，并写明改哪边：需求文档 / `pkg/` / `helm/` / 计划）。排序：**先按返工代价降序，同代价按维度序**——维度 3 上下游交叉面 ＞ 维度 4 数据模型与端点契约 ＞ 维度 1 落地代码与基础设施 ＞ 维度 2 全局约束 ＞ 维度 5 内容质量。**每轮 ≤25 条**；超出按返工代价截断，末尾注「剩余 N 条待下轮」。
- 「需求疑点」单独一节：编号 / 原文 / 疑点 / 复核结论（成立·不成立 + 理由）——怀疑需求文档本身写错走这里，**不直接改文档**。
- **不写覆盖声明、不写"已通过项"、不生成报告文件**。

### 分批（条目多时，不减格子）

① 维度 1 + 2（方案 / 落地代码 / GC）　② 维度 3（上下游双向）　③ 维度 4（数据模型 + 端点 + 权限幂等）　④ 维度 5（内容质量）。跨次编号**连续**（`SV100` 起不断号），每格仍须有「通过 / 问题编号」结论。

### 修正

我说「修」后按清单逐条修正：服务细节改 `requirements/4.x-*.md`，跨服务口径改 `requirements.md`，跨文档口径同步 `requirements-frontend.md` 与 `requirements-index.md`；涉及编号增删同步 `requirements-id-registry.md`；根因在方案 → 先改 `ganfanon.md` 再同步需求并标注「（与既有实现不同：原因）」（governance §七.5）；根因在 `pkg/` / `helm/` → 改对应清单，**且 `pkg/` 为 8 服务共用，须在改动摘要里点名其他服务的受影响面**；**SV 结论须并入该服务实施计划第四章「需求文档待修正项」**（`plan-review-prompt.md` 维度 8 会回查）。改完跑 `python3 scripts/review/doclint.py` 确认退出码 0。删条目按 governance §三.3「留号 + 标注原因」，不得物理删行。修完只回一句改动摘要，不产出报告。
