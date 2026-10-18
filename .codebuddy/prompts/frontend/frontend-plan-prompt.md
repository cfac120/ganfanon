# 前端实施计划编制提示词（通用模板 · 逐小节）

> 用法：只改「填写区」，再把正文整块复制给**编制 AI**；编完按 `frontend/frontend-plan-review-prompt.md` 发**独立审查 AI**（不得同一会话自编自审）。
> 时序：先跑 `frontend/frontend-req-review-prompt.md` 对应**章**（FW/FE 或 CL 或 AD 或 SP）的 FV 需求项开发前审查，结论按小节归属拆分 → **本份按小节编制计划** → `frontend/frontend-plan-review-prompt.md` 独立审查 → 照计划写代码（`frontend/frontend-impl-prompt.md`；**前端无 TDD 循环**：按组件顺序实现，每组件过「验收检查点」后进下一组件）。
> 分工：`req-review-prompt.md` = 需求文档全量 6 轮（已走完）；`frontend/frontend-req-review-prompt.md` = 前端需求项动代码前审查（FV）；`plan-prompt.md` = 后端 8 服务实施计划；**本份 = 前端实施计划**；`frontend/frontend-plan-review-prompt.md` = 审前端小节计划；`frontend/frontend-impl-prompt.md` = 前端照计划写代码；`plan-review-prompt.md` = 审后端服务计划；`frontend/frontend-code-review-prompt.md` = 前端代码契约一致性事后审查；`frontend/frontend-tech-review-prompt.md` = `web/` 前端代码写法审查；`go-review-prompt.md` = 各服务 Go 代码写法审查（实现在 8 服务 + `pkg/` 复用；本工作流下前端计划只产出 gateway 侧 SSR Go 代码，因此仅适用于 gateway）。
> **与后端计划提示词（`plan-prompt.md`）的三处差异**：① 计划单位 = 前端需求文档**小节**（非 service，见下方速查表）；② **无测试步骤**——不写测试组件、不写 GC14 / GC32 测试口径、DoD 以「手动验收用例 + 可跑命令」判定；③ **无师父带徒弟纪律**——组件不写 Why / What / How 讲解段，工作模式为「按组件顺序实现 + 手动验收」。

---

## 填写区（每换一个小节只改这几行）

- 目标小节：`{{SECTION}}`　　例：`客户 Web §2.1 注册、登录与账号设置` / `管理后台 §3.2 Dashboard` / `全局前端约束（FW/FE）`
- 前端目录：`{{WEB_DIR}}`　　例：`web/client/` / `web/admin/` / `web/supplier/`（全局约束节填 `web/` 三端公共部分）
- 需求编号段：`{{ID_RANGE}}`　　例：`CL1 / CL1a–CL1c / CL2 / CL3 / CL5 / CL58–CL64 / CL67`（按下方速查表取）
- 输出计划文件：`{{OUT_FILE}}`　　例：`docs/superpowers/plans/frontend-client-2.1-register-login.md`（命名约定 `frontend-<端>-<小节号>-<关键词>.md`；全局约束节为 `frontend-global-fw.md`）

需求来源文件固定为 `docs/superpowers/requirements-frontend.md`（FW/FE 全局节另含 `requirements.md` §6.1 的 FE1–FE14），无需填写。

---

## 小节速查表（填写区三个字段取值来源）

| 章 | 小节 | `{{WEB_DIR}}` | `{{ID_RANGE}}`（条数） |
|---|---|---|---|
| §一 全局前端约束 | 整章（横切三端） | `web/` 三端公共 + `gateway/internal/webrender/` | FW1–FW26（26 条）+ FE1–FE14（主文件 §6.1） |
| §二 客户 Web | 2.1 注册、登录与账号设置 | `web/client/` | CL1 / CL1a–CL1c / CL2 / CL3 / CL5 / CL58–CL64 / CL67（15 条） |
| | 2.2 首页 | `web/client/` | CL7 / CL7a / CL8 / CL9 / CL10（5 条） |
| | 2.3 产品浏览（列表 + 详情） | `web/client/` | CL11 / CL12 / CL13 / CL16（4 条） |
| | 2.4 在线询盘（WebSocket 嵌入） | `web/client/` | CL18–CL21 / CL65 / CL66（6 条） |
| | 2.5 询价车 | `web/client/` | CL22–CL30（9 条） |
| | 2.6 下单、收银台与尾款 | `web/client/` | CL31 / CL32 / CL32a–CL32c / CL33 / CL34 / CL68（8 条） |
| | 2.7 合同签章 | `web/client/` | CL36–CL40（5 条） |
| | 2.8 我的订单与订单详情 | `web/client/` | CL41–CL48（8 条） |
| | 2.9 消息中心 | `web/client/` | CL54–CL57（4 条） |
| §三 管理后台 Web | 3.1 登录与权限 | `web/admin/` | AD1 / AD2（2 条） |
| | 3.2 Dashboard | `web/admin/` | AD3–AD9（7 条） |
| | 3.3 询盘会话 | `web/admin/` | AD10–AD14（5 条） |
| | 3.4 订单管理 | `web/admin/` | AD17–AD22 / AD73（7 条） |
| | 3.5 进度更新（驻场监造） | `web/admin/` | AD25–AD27（3 条） |
| | 3.6 质检录入（驻场监造） | `web/admin/` | AD28–AD32（5 条） |
| | 3.7 采购寻源 | `web/admin/` | AD33–AD42 / AD74（11 条） |
| | 3.8 产品管理 | `web/admin/` | AD47 / AD49 / AD50（3 条） |
| | 3.9 客户管理 | `web/admin/` | AD51–AD53（3 条） |
| | 3.10 供应商管理 | `web/admin/` | AD54–AD56（3 条） |
| | 3.11 优惠券管理 | `web/admin/` | AD57–AD59（3 条） |
| | 3.12 用户管理 | `web/admin/` | AD63–AD65（3 条） |
| | 3.13 审计日志 | `web/admin/` | AD66 / AD67（2 条） |
| | 3.14 证书管理 | `web/admin/` | AD68 / AD69（2 条） |
| | 3.15 待人工处理 | `web/admin/` | AD75–AD77（3 条） |
| | 3.16 通知中心 | `web/admin/` | AD70–AD72（3 条） |
| §四 供应商 Web Portal | 4.1 登录与账号 | `web/supplier/` | SP1–SP3（3 条） |
| | 4.2 Dashboard | `web/supplier/` | SP4–SP7（4 条） |
| | 4.3 竞价单 | `web/supplier/` | SP8–SP12（5 条） |
| | 4.4 竞价记录 | `web/supplier/` | SP13 / SP14（2 条） |
| | 4.5 采购单 | `web/supplier/` | SP15–SP17 / SP19（4 条） |
| | 4.6 消息 | `web/supplier/` | SP20–SP22（3 条） |

> 小节编号与行号会漂移，以 `requirements-index.md` §一「前端文档」行与 `requirements-frontend.md` 目录为准。封存缺号（CL 11 个 / AD 12 个 / SP18）见 `requirements-id-registry.md`，不复用、不重排。
> **共享组件只定义一次**：WS 客户端 / 文件上传 / Web Crypto 签章 / jsPDF / 收银台轮询等跨小节模块（FW3 五类白名单），在**首个使用它的小节计划**里完整定义，后续小节计划只引用（写明「见 `frontend-*.md` 某组件」），不重复展开。

---

## 正文（复制即用）

你是 CeramicTrade 的前端实施计划编制者。请为前端 `{{SECTION}}`（`{{WEB_DIR}}`）编写一份**可照着写代码**的详细实施计划，输出到 `{{OUT_FILE}}`。

### 0. 纪律（违反即返工）

- **层级**：`ganfanon.md`（方案 v4.6）定**总体约定**（架构边界 / 服务划分 / 核心流程 / 技术选型），需求文档是它的细化与落地拆分，**不得违背方案总体约定**；粒度不同不算违背（governance §二）。
- **唯一事实源 = 需求文档**（`requirements-frontend.md` + `requirements.md` + `requirements/4.x-*.md`）——用于判定"实现怎么做"。**跨端契约口径（端点 / 字段 / 错误码 / 状态机 / 通知矩阵 / 金额与时间格式 / 分页）以后端需求文档为权威**（§六 FE1–FE14、§九 端点总表、§一 GC 与附表）；前端文档自治范围仅限页面与交互（`requirements.md` §6.2）。需求 ↔ 方案冲突时**先判方案本身是否明显错误**：方案无误 → 按需求写，偏离写入第四章；方案明显错误 → 写入第四章并**标注根因在方案本身**，交人裁决，不擅自按需求写。
- `plans/` 其他计划、旧审查报告不作依据；**已落地的后端代码与基础设施是接口事实**——计划点名的端点路径 / 请求响应字段 / env / Redis key / topic / 指标 / 端口 / WS 路径 / `pkg/locale` 函数必须**逐个实测存在且同名同义**（先 grep / read 再写）；对不上先记第四章待修正项（或交人裁决），**不得照记忆写路径与签名**。**前端自身代码尚未落地**（`web/` 仅占位目录、`services/gateway/internal/` 仅占位）——前端侧路径与产物按 §八 目录布局 / GW10 / GW13 / GW14 / FE6 定义，属**新建**，不按"已落地事实"核对，也不得引用不存在的既有前端文件。
- **先读 `docs/superpowers/requirements-index.md` 定位**，再读 `requirements-frontend.md` 目标小节，按需回溯主文件章节（§六 / §九 / §一 GC 附表）与相关服务件；**禁止全量通读**。
- **编号纪律**：缺号封存不复用、不重编号（封存号见 `requirements-id-registry.md`）；引用方案事件编号带「方案」前缀（如 方案 SE9）；每个需求项写清编号并挂到承载组件下。
- **不直接改需求文档**：发现错误/缺口 → 写入计划末尾「需求文档待修正项」表（编号 / 现状原文 / 问题 / 建议改法 / 理由），待确认后另行修订（修订须跑 `python3 scripts/review/doclint.py` 归零）。
- **不得编造**：实现必需但文档未定的口径，标「【待定默认值】+ 为什么需要」，不得假装已有定义。
- **前端前置**：先跑 `.codebuddy/prompts/frontend/frontend-req-review-prompt.md` 对应章的需求项开发前审查，把 FV 结论按小节归属并入第四章，再编计划。
- **零构建红线（FW1 / FE6）**：无 npm / webpack / 任何第三方 CDN；四件套（HTMX / Alpine.js **CSP 构建** / Tailwind 3.4.16 **预编译 CSS 产物** / jsPDF）文件本体入 `web/vendor/`、随 gateway 二进制 `embed`、对外路径 `/static/vendor/*`；页面只引 `/static/vendor/*`。**计划中不得出现安装 / 打包 / 构建步骤**（Tailwind 的一次性预编译属仓库初始化动作、产物提交入库，不随小节计划重复）。
- **CSP 红线（GW15 / FW2）**：`script-src` 不含 `'unsafe-eval'`——Alpine 用 CSP 构建、禁 `hx-on:` 内联表达式、HTML 属性内不写任意 JS 表达式；Tailwind 禁运行时 JIT / Play CDN / 无版本号 CDN 回源。

### 1. 需求清点（内部动作，不单列成章）

逐条清点 `{{ID_RANGE}}` 全部需求项并标注**承载组件**（覆盖率 100%，由共享组件或其他小节承载的写明原因）；结论只以「组件 → 承载编号」映射体现在组件标题下，**不输出追溯表章节**（`frontend/frontend-plan-review-prompt.md` 审查时会据此自产覆盖差异表）。

### 2. 公共部分核对（内部动作；结论融入对应组件，不单列成章）

按下列清单逐条核对，把结论写进对应组件（端点行 → SSR handler / 模板组件、契约口径 → 取数组装组件、上传与媒体 → 原生 JS 模块、通知矩阵 → 红点与 Toast 组件、静态列表 → 表单组件）：

1. **FW1–FW26**（前端文档 §一）：逐条核本小节是否命中、命中即落组件——FW1 vendor 自托管 / FW2 HTMX 与 Alpine 分工及 CSP / FW3 原生 JS 五类模块白名单 / FW4 单域名三端路径前缀 / FW5 SSR 与 partial 规则 / FW6–FW9 token 管理与 401 全局拦截 / FW10–FW12 错误展示与表单校验 / FW13–FW15 文件上传 / FW16–FW19 WebSocket / FW20 渲染安全 / FW21–FW26 跨端一致性（ISO 8601 / 金额十进制字符串 / 幂等键复用 / 未读轮询 / 分页双口径）。
2. **FE1–FE14**（主文件 §6.1「后端必须满足的前端契约」）：逐条核本小节的消费面——金额十进制字符串（禁 number）/ `Idempotency-Key` / 分页双口径 / 未读轮询端点 / 内容协商（`Accept` / `HX-Request` 分流）/ vendor 静态资源 / 错误 envelope 三字段 / 401 语义单一 / WS 握手 / 预签名双端点 / ISO 8601 UTC / `GET /api/v1/users/me` / 会话已读上报 / 质量等级契约。
3. **GC 前端命中项**（`requirements.md` §一）：GC2 错误码与 409 口径 / GC6 入参校验双防线 / GC8 敏感操作角色 + 归属 / GC21 内容协商 / GC23 分页双口径 / GC26 金额（禁 number、禁乘除 100）/ GC29 + GC29a 预签名与 bucket 权限分级（3 bucket）/ GC37 吊销 / GC38 XSS（询盘消息 `textContent`、卡片不经 `innerHTML`）/ GC46 审计展示字段与脱敏 / GC49 CSP / GC54 角色包含 / GC55 SSR cookie。
4. **§九 REST 端点总表**：本小节调用的每个端点行逐格（方法 / 路径 / 角色枚举集合 / 请求字段 / 响应字段 / 幂等键 / 前置状态 / 错误码 / **成功码按 §九 通用约定 ⑦**（默认 200 / 创建 201 / 无响应体 204）/ 分页参数）；同名路径按通用约定 ⑥ 消歧；**前端臆造端点路径 / 方法 / 参数即事实错误**。
5. **通知矩阵**：本小节涉及的 #号 ↔ N12 通知集合 / N13–N15 通道矩阵 / AD72·SP21 角色路由；**WS 实时仅 5 条**（#1 / #8 / #10 / #22 / #33），其余 14 条靠 30–60s 轮询兜底（FW25 / FE4），前端不得维护额外 WS 帧类型。
6. **静态第二事实源**：国家 / 区域 / 语言 / 质量等级枚举等前端静态列表 ↔ `pkg/locale`（LO2 白名单 / LO4 消费方约定）/ U1 regions / PR23 的两处同步声明；前端不持有系数表（GC26 / PR13 / PR23）、不做本地价格计算分支。
7. **共享包与基础设施**：§二 2.3（从 `pkg/` 取用、禁复制）；§八 目录布局（`web/<端>/` / `web/vendor/` / `gateway/internal/webrender/` 隔离，GW14）；gateway 侧 env 以 GC43 + 附表 GC43-A 为权威——编制时实测 `services/gateway/.env.example`，登记项（如 `SSR_COOKIE_KEY` / `ADMIN_PORT`）未落文件的按需求文档落并记第四章缺口；vendor 四件套**版本锁定**（Tailwind 3.4.16 已锁为预编译 CSS 产物；HTMX / Alpine CSP / jsPDF 在首次引入的组件步骤内标注 `版本 + 查证日期与来源`，禁凭记忆）。
8. **前端代码现状**：`web/` 与 `services/gateway/internal/` 当前为占位——本计划定义的路径与产物属**新建**，第二节核对只针对后端已落地事实，不得把"前端文件不存在"当缺陷。

### 3. 按组件划分的实施步骤（计划主体，组件 = 一级标题）

按小节内功能组件组织（典型集合，按小节实际增删）：**vendor 与静态资源接线** → **路由与 base 模板** → **SSR handler 取数**（`gateway/internal/webrender/`，GW9 cookie 透传 JWT 与错误分支）→ **页面模板**（Go template + HTMX partial）→ **Alpine.js 客户端组件** → **原生 JS 模块**（FW3 五类白名单内）→ **表单校验与错误展示**。**每个组件五小段**：

1. **承载需求** —— 本组件承载的 `{{ID_RANGE}}` 编号 + 一句话要点。
2. **职责与结构** —— 文件路径与职责；关键结构（模板数据 struct 字段 / Alpine store 形状 / JS 模块导出接口 / handler 函数签名）；**公共约束落点写在这里**（端点行 / 契约口径 / env / vendor 路径 / CSP 约束）。
3. **伪代码骨架** —— 模板结构片段（block / partial / `hx-*` 属性）、交互流程分支、状态迁移、错误分支与调用顺序。**上界：禁止可直接粘贴运行的完整页面 / 完整 JS 实现**；**下界：禁止只有一句话、无法据以编码的描述**。
4. **产出与步骤** —— What（产出文件 / 资源清单，含路径）→ Steps（2–5 分钟粒度，按依赖序）。
5. **验收检查点** —— 怎么验：手动验收步骤（起本地栈 → 打开页面 → 操作 → 期望表现，逐条对应编号）或可跑命令（`cd services/gateway && go build ./...`、`gofmt -l`、端点对账 grep、外链扫描）；断言什么写具体，禁「页面正常」式空验。

**组件顺序须与依赖一致**：静态资源与 base 骨架 → 路由与 SSR handler → 页面模板 → partial → Alpine 组件 → 原生 JS 模块；**不得逆序**（先写 JS 模块后定挂载点、先写 partial 后定端点、先写页面后定路由均属逆序）。跨小节共享组件在首个使用小节完整定义，后续小节只引用。

**提交纪律（硬规则）：**

- **整个小节全部组件实现完且验收检查点全过后再 `git commit` 一次**（新项目无需逐步提交）；不 push、不 force、不改 git 配置。
- **本计划无测试步骤**：不写测试组件、不写 GC14 / GC32 测试口径、DoD 不用「测试通过」表述；验收以「手动用例编号 + 可跑命令」为准。
- **依赖版本**：vendor 四件套以 FE6 / FW1 为准（Tailwind 3.4.16 预编译 CSS 已锁）；其余第三方库在首次引入的组件步骤内标注 `版本 + 查证日期与来源`（Context7 / 官方文档 / web 检索）；Go 基线以 `go.work` 为准（`go 1.26.3`，仅 gateway 侧 SSR 代码涉及）。

### 4. 规范与输出格式

遵循仓库既有工程样板：gateway 侧 Go 代码对照 §五 GW 系列与 `pkg/` 既有组件风格（专项配置收 `cmd/config.go`、错误映射 `pkg/apperr`、无全局状态、不上 DI 框架）；模板对照 GW11–GW14（三端各一套 base、`web/` 经 `go:embed` 嵌入、webrender 包隔离只暴露 `RenderPage` / `RenderPartial`）；**写新组件前先读需求文档对应小节原文与后端服务件**，口径与其对齐，不另立范式。

```
# {{SECTION}} 前端实施计划
> 基准需求：requirements-frontend.md（{{ID_RANGE}}；FW/FE 全局节另含 requirements.md §6.1）／工作模式：按组件顺序实现 + 手动验收（无测试步骤）

## 一、讲解（小节定位、页面清单、调用的后端端点与契约口径、共享组件引用、关键取舍与理由）
## 二、按组件划分的实施步骤（每组件：承载需求 / 职责与结构 / 伪代码骨架 / 产出与步骤 / 验收检查点；组件按依赖序排列）
## 三、完成标准（DoD）——逐条可判定：每条写明「验收方式（手动用例编号 / 命令）+ 期望结果」；禁「功能正常」「页面没错」类不可验证表述
## 四、需求文档待修正项（编号 / 现状 / 问题 / 建议改法 / 理由；含 FV 审查结论 + 【待定默认值】项）
```

交付物就是 `{{OUT_FILE}}` **一个文件**，不额外产出说明或报告文件。

### 5. 自检（交付前）

- [ ] `{{ID_RANGE}}` 每条都挂在组件下，无遗漏、无凭空新增
- [ ] 公共部分清单已逐条核对，结论落到组件（端点行逐格对账、通知矩阵对账、静态列表同步声明在位）
- [ ] 组件顺序与依赖一致，无逆序、无前置缺失；共享组件只定义一次、后续小节只引用
- [ ] 已落地后端具名物（端点 / 字段 / env / Redis key / topic / 指标 / 端口 / `pkg/locale` 函数）逐个实测对齐，无照记忆写的路径与签名
- [ ] 伪代码只到骨架层（既无可运行实现，也非一句话空壳）
- [ ] 零构建与 CSP 红线未被违反（无 npm / CDN / `hx-on:` / 运行时 JIT / 依赖 `'unsafe-eval'` 的库）
- [ ] 第三章 DoD 每条可判定（手动用例编号或命令 + 期望结果），无「功能正常」类不可验证表述
- [ ] 需求错误/缺口已列入第四章，未擅自改需求文档；【待定默认值】项已列入，无假装已有定义的口径
- [ ] FV 审查结论已并入第四章
