# CeramicTrade 前端需求详述

> **定位：** [requirements.md](requirements.md) 的前端配套文档。requirements.md 定义后端服务与网关的任务分解，本文档定义三端前端页面的详细需求。
> **更新规则：** 后端需求变更 → 先更新 requirements.md → 再同步本文档关联的后端需求引用。
> **方案版本：** ganfanon.md v4.6（2026-09-10）
> **口径基线：** **6 角色**（customer / sales / inspector / admin / senior_admin / supplier）、**10 订单状态**（无草稿态）、**19 条通知**（WS 仅 5 条）、**议价唯一路径为优惠券**（无改价 / 无审批链路）、**无评价域**、**供应商公开自助注册 + 管理审核**（注册流程与客户一致，审核通过后才可登录）、**身份来源为业务服务端各自验签 JWT**（Gateway 注入的 `X-User-*` 头仅用于日志与链路标注，不参与鉴权）。
> **编号约定：** 已删除模块的 CL / AD / SP / FW 编号**封存不复用**（各系列存在缺号，不重排——两份需求文档间交叉引用密集）；迁移进来的新内容在各系列末尾追加新号。
> **代码现状：** 已实现代码（`pkg/`、user-svc、ca-svc）为方案数版前的产物，凡与本文冲突一律以本文（即方案 v4.6）为准。

---

## 目录

- [一、全局前端约束](#一全局前端约束)
- [二、客户 Web — 完整产品形态](#二客户-web--完整产品形态)
  - [2.1 注册、登录与账号设置](#21-注册登录与账号设置)
  - [2.2 首页](#22-首页)
  - [2.3 产品浏览](#23-产品浏览列表--详情)
  - [2.4 在线询盘](#24-在线询盘websocket-嵌入)
  - [2.5 询价车](#25-询价车)
  - [2.6 下单、收银台与尾款](#26-下单收银台与尾款)
  - [2.7 合同签章](#27-合同签章)
  - [2.8 我的订单与订单详情](#28-我的订单与订单详情)
  - [2.9 消息中心](#29-消息中心)
- [三、管理后台 Web — 功能优先](#三管理后台-web--功能优先)
  - [3.1 登录与权限](#31-登录与权限)
  - [3.2 Dashboard](#32-dashboard)
  - [3.3 询盘会话](#33-询盘会话)
  - [3.4 订单管理](#34-订单管理)
  - [3.5 进度更新](#35-进度更新驻场监造)
  - [3.6 质检录入](#36-质检录入驻场监造)
  - [3.7 采购寻源](#37-采购寻源)
  - [3.8 产品管理](#38-产品管理管理)
  - [3.9 客户管理](#39-客户管理销售管理)
  - [3.10 供应商管理](#310-供应商管理管理高级管理)
  - [3.11 优惠券管理](#311-优惠券管理管理高级管理)
  - [3.12 用户管理](#312-用户管理高级管理)
  - [3.13 审计日志](#313-审计日志高级管理)
  - [3.14 证书管理](#314-证书管理管理高级管理)
  - [3.15 待人工处理](#315-待人工处理高级管理)
  - [3.16 通知中心](#316-通知中心全部内部角色)
- [四、供应商 Web Portal — 功能优先](#四供应商-web-portal--功能优先)
  - [4.1 登录与账号](#41-登录与账号)
  - [4.2 Dashboard](#42-dashboard)
  - [4.3 竞价单](#43-竞价单)
  - [4.4 竞价记录](#44-竞价记录)
  - [4.5 采购单](#45-采购单)
  - [4.6 消息](#46-消息)

---

## 一、全局前端约束

以下约束适用于全部三个前端（二/三/四章）：

**技术栈边界**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW1 | **vendor 脚本自托管，零构建步骤，无 npm/webpack，无任何第三方 CDN 依赖** | 四个库（HTMX、Alpine.js **CSP 构建**、Tailwind 3.4.16 **预编译 CSS 产物**、jsPDF）的**文件本体存放于 `web/vendor/`**，随 gateway 二进制 `embed`，对外路径 `/static/vendor/*`；页面只引 `/static/vendor/*`，**不引任何外部域**（方案 §1.3；CSP `script-src` **不引入任何外部源**——仅 `'self'` + 已登记接受项 `'unsafe-inline'`，方案 §13.16 / GC49）。**Tailwind 锁 3.4.16**：**采用 Tailwind CLI 一次性预编译产出 `web/vendor/tailwind.css` 并提交**（禁止运行时 JIT / Play CDN），禁止无版本号的 `cdn.tailwindcss.com`，**亦禁止任何形式的 CDN 回源**。**API 文档专用补充：** Swagger UI 5.18.2 的三个运行文件与许可证同样自托管，文件名与初始化方式以 FE6 / P8 为准，不计入上述四个业务库 | — |
| FW2 | HTMX 处理服务器交互（表单提交、分页、筛选、状态更新），Alpine.js 处理纯客户端 UI 状态（弹窗开关、下拉菜单、Tab 切换） | **写请求编码（2026-11-29 登记）：** REST API 请求体恒为 JSON（GC6），htmx 默认的 `application/x-www-form-urlencoded` 不能直接提交——**扁平表单**由 API 调用集成层（FW3）序列化为 JSON（number 输入 → number、checkbox → boolean、同名多值 → 数组、其余 string；控件 `name` = JSON 字段名；官方 `json-enc` 扩展只发字符串、带类型值依赖 `js:` 前缀〔需 `'unsafe-eval'`〕，本项目不采用）；**嵌套体与依赖浏览器状态的写请求不走 HTMX**，由手写 JS `fetch` 提交 JSON（下单 `items[]`、商品 `skus[]`、发券 `coupon_ids[]` / `customer_ids[]`、质检 `report_object_keys[]`、PoP 签名、文件上传、收银台确认）；写请求的响应仍是 JSON envelope：`hx-swap="none"`，由集成层处理（2xx 按页面跳转或局部刷新；401 按 FW8；其余按 FW10 展示 `message`）；**SSR 的 HTML 只用于 GET 页面与 partial**（GW12）。HTMX 属性不触发 Alpine 逻辑，Alpine 状态不通过 HTMX 请求传递；**Alpine 用 CSP 构建、`x-data` 内声明方法调用，HTML 属性内不写任意 JS 表达式；禁用 `hx-on:` 内联表达式**（CSP 无 `'unsafe-eval'`，GW15） | — |
| FW3 | 手写原生 JS 仅限六类模块：WebSocket 客户端 / Web Crypto 签章 / 文件上传（预签名直传、本地缩略图）/ PDF 生成（jsPDF）/ 收银台轮询 / **API 调用集成层**（2026-11-29 新增：HTMX 集成引导——注入 `Authorization`〔FW7〕、扁平表单写请求的 JSON 序列化〔FW2〕、401 续期重试〔FW8〕、`message` 展示〔FW10〕；并提供 `apiFetch` 供 HTMX 无法表达的嵌套体 / 浏览器状态写请求使用〔FW2〕；CSP 安全，不用 `eval` / `Function`） | 各模块为独立 JS 文件，存放于 `web/static/`（对外路径 `/static/app/*`，§9.6 / GW13），不混入 HTMX/Alpine 逻辑 | N1-N11, CA1-CA4, FW14-FW15, CL34, CL39, FW2, FW7-FW10 |
| FW4 | 所有前端页面通过 gateway 统一访问后端 REST API；当前 SSR 同源不触发 CORS；媒体上传依赖 RustFS CORS 配置 | **三端入口为单域名（不拆子域）：客户 Web 入口 `/`、管理后台入口 `/admin`（302 → `/api/v1/dashboard`）、供应商 Portal 入口 `/supplier`（即供应商 Dashboard 页）；页面路径 = 该页面的数据源 GET 端点路径（同一路径两种表述，FE5 / GC21；三端模板由 JWT 角色选定，GW12），无数据源端点的页面用 gateway 自有路径（§9.6）；各页面的路径见三章「页面总览」的「页面路径」列（2026-11-29 登记）**。gateway 自有外壳页不承诺 JSON 表示，非 HTML 协商按 GW12 返回 404 envelope；`/admin` 跳转、静态资源与 API 文档按各自契约处理 | — |
| FW5 | Go 模板 SSR 渲染规则：首次页面加载走 SSR（完整 HTML），HTMX 触发的局部刷新返回 HTML partial（由 GW12 根据 `HX-Request` 头判断）。页面间导航使用 `hx-boost` 无刷新跳转 | 完整页与 partial 使用同一页面模板；默认 partial = 该页主内容区，§9.6「SSR partial 例外表」登记的路径使用对应专属片段。合同独立文档及无 HTML 表示的路径不适用；请求头只决定完整页 / partial，不用于选择未登记模板 | GW9, GW12 |

**认证与 Token 管理**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW6 | JWT access token 存内存（JS 变量），refresh token 存 localStorage。access token 过期时前端自动续期，刷新失败清除存储并跳转登录页 | access token 不持久化，refresh token 需 rotation+复用检测；**登录 / 刷新时服务端另下发 HttpOnly SSR 会话 cookie 供 gateway 首屏取数（GC55）**；**SSR 首屏按未登录渲染后（GC55 cookie 过期场景，GW9），前端立即以 refresh token 调 `POST /api/v1/auth/refresh`，成功则对认证区块（Header 用户名 / 可用优惠券 / inbox 未读）做一次 HTMX 局部刷新重建、不整页 reload，失败才跳转登录页** | J1-J11, U5-U6, GC55, GW9 |
| FW7 | 所有 HTMX 请求自动携带 JWT：由 API 调用集成层（FW3）在 `htmx:configRequest` 事件里写入 `Authorization: Bearer <token>`（或由脚本更新 `<body>` 上静态 JSON 形态的 `hx-headers`）——**不得使用 `hx-headers` 的 `js:` / `javascript:` 前缀**（动态求值需 `'unsafe-eval'`，与 GW15 的 CSP 冲突，htmx 文档亦明示其 XSS 风险；2026-11-29 登记）。原生 JS 手动从内存取 token | — | GW1 |
| FW8 | 401 响应全局拦截：HTMX 请求收到 401 → 尝试 refresh token 续期 → 续期失败跳转登录页。WebSocket 握手 401 → 断开连接；连接被服务端以关闭码 `4401` 关闭（握手 token 到期，notify-svc N2）→ 先续期 access token 再立即重连（不做退避），重连后按 FW18 补投 | — | GW1, J5-J6 |
| FW9 | 前端不自行构造 `X-User-ID` / `X-User-Role` 头——这些 header 由 Gateway 鉴权后注入（GW1），**且仅供下游日志与链路标注，不参与鉴权**；业务服务端一律用 `Authorization: Bearer` 中的 JWT 自行验签（M4 / 方案 §13.17）。前端仅传 JWT | — | GW1, M4 |

**错误处理与 UI 反馈**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW10 | 统一错误展示：REST API 返回 `{"code": N, "message": "...", "trace_id": "..."}`。前端解析 `message` 展示用户可读提示，`trace_id` 展示在错误详情中 | 所有前端页面统一错误提示样式（Toast / inline error） | GC2 |
| FW11 | 网络异常降级：请求超时/网关 502 显示"服务暂时不可用"提示 + 重试按钮（**502 = 反代上游不可达、`code=50200`；504 网关超时同属可重试类，502 / 504 与业务错误码分列展示**）。不静默失败 | HTMX `hx-target-error` 或全局 error handler | GW2 |
| FW12 | 表单校验：必填项/格式校验优先浏览器端完成（Alpine.js / HTML5 validation），服务端校验作为最终防线 | — | GC6 |

**文件上传**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW13 | **见 GC29（上传大小与 MIME 的唯一权威源）/ PR6，本条不复制数值**。前端文件选择时校验尺寸和类型，不合格即时拦截。**无视频上传、无 mp4 分支** | — | PR6, GC29 |
| FW14 | RustFS 直传流程：前端请求后端获取预签名 PUT URL（5min 过期）→ 浏览器直传 RustFS → 上传成功后将 object_key 提交后端。**注意 bucket 权限分级（共 3 个）**：`product-media` / `promotion-media` 为公开读，上传回流后由 product-svc 返回完整公开 URL，前端直接使用、不得读取 env 或自行拼接；**`order-media` 为私有**，质检报告 / 提单的查看与下载必须由后端另签预签名 GET URL（**客户端下载 1h 过期**；唯一例外是 #16 邮件附件所用的 24h 内部 URL，**不下发给前端**，FF8 / GC29），前端**不得**为其拼接公开直链。**预签名 PUT 的响应回带服务端生成的 `object_key`**（§9.3），上传成功后随提交请求回填；下载须**逐对象**申请（`GET /api/v1/orders/{id}/media/download?object_key=...`），前端不做类名批量约定；**该端点成功返回 200 JSON `{download_url, expires_at}`，前端读取 `download_url` 访问私有对象，不按 302 或文件流处理；只有复核通过的 `usable=1` 对象可取得 URL，未通过复核按 404 处理**。订单预签名请求须同时携 `purpose` 与 `content_type`：`qc_report` 可声明 JPEG / PNG / WebP / PDF，`bl` 固定 `application/pdf`。**object_key 落库前服务端会 `HeadObject` 复核存在性与大小**，不合规则删除对象 + 拒绝入库，前端需展示该错误而非静默成功。**本条为订单媒体直传 / 下载流程的权威源**：支持多文件（一次质检可上传多份；**并发预签名上限 5（GC29a），超限 429 由客户端排队串行化上传，不得无限并发重试**）；越权访问分口径：登记行缺失 / 非本订单 → 404、用途不符 → 403（§9.3）；AD30 / CL46 / SP19 与本条冲突时以本条为准 | — | PR5, GC29, FF4 |
| FW15 | 图片预览：文件选择后前端生成本地缩略图（FileReader），上传回流成功后替换为 product-svc 返回的完整公开 URL（不读取 `S3_PUBLIC_ENDPOINT`、不自行拼接） | — | PR7 |

**WebSocket 通用约束**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW16 | WebSocket 连接 URL：`wss://<host>/ws/chat?token=<JWT>`。notify-svc 握手验签，失败返回 401 | — | N1-N2 |
| FW17 | 心跳保活：客户端响应服务端 30s ping，发送 pong。**客户端侧 60s 未收到任何帧（含服务端 30s ping）即主动判死并重连**（服务端判据为 60s 无 pong，N8；两侧判据差异为有意设计） | — | N7-N8 |
| FW18 | 断线重连：指数退避 1s/2s/4s/8s…上限 30s。UI 显示连接状态指示器。**两条补投路径都要实现（N24 / 方案 §6.4）：** ① **重连**时以 `catchup_request` 帧携带 `last_seq`（本地已收到的最大会话序号，N44）触发离线补投，单次上限 200 条，超出则分页续拉，**补投完成前不得渲染新实时消息**；② **活连接 `seq` 跳号自愈**——连接未断但收到的 `seq` ≠ 本地 `last_seq + 1`（Redis Pub/Sub 订阅闪断丢帧）时，立即按当前 `last_seq` 主动补拉，**补拉期间缓存实时消息、补完按 `seq` 序回放**。**缺口等待上限：**缺口序号在补拉后仍未出现时最多等待 30s（期间到达即按序回放），超时判为永久空洞——跳过该序号、把 `last_seq` 推进到已收到的最大序号并回放缓存消息，不得无限补拉（`seq` 单调递增、允许空洞，notify-svc N24 / N27）。只做 ① 会让"WS 健康但订阅闪断"的消息静默丢失 | — | N9, N24 |
| FW19 | 多 Tab 共享连接：MVP 阶段允许多连接（N11），**不做 SharedWorker** | — | N11 |

**富文本与渲染安全**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW20 | **富文本仅限产品描述**（**由 gateway 渲染端在输出为 HTML 之前经 bluemonday 白名单过滤，GW9a / GC38**——浏览器信任的是 gateway 净化后的输出，API 返回的原文不得由前端直接当 HTML 渲染；后期 Flutter / 独立 web-svc 作为新的渲染端须自带同款过滤；2026-11-29 登记）；**询盘会话消息为纯文本，客户端一律 `textContent` 渲染**（notify-svc 的输出不做服务端出库过滤、原样下发，渲染端转义是唯一防线，GC38 登记例外；同款约束覆盖 `notification` 帧的 Toast、`unread_count` 与 inbox 列表的手写 JS 渲染——一律 `textContent`）；**`kind=product_list` 卡片由客户端模板渲染，payload 不得经 `innerHTML`** | — | N29-N30, GC38 |

**跨端一致性**

| # | 约束 | 说明 | 关联后端需求 |
|---|------|------|---------------|
| FW21 | 三端共用同一套 REST API（`/api/v1/`），Gateway 对 Web 返回 HTML、对 Flutter 返回 JSON。服务层零适配 | **后期 Flutter 客户端（管理后台 + 供应商端）零后端改动**（方案 §八 Flutter 备注，非 MVP 交付项） | GC21 |
| FW22 | 日期/时间统一 ISO 8601 格式（`2026-06-10T14:30:00Z`），前端按用户时区本地化显示 | — | — |
| FW23 | **金额口径：`DECIMAL(12,2)`，四舍五入到分，不用浮点、不转换为「分」的 int64**（方案 §5.4）。JSON 一律以十进制字符串传递（GC26 已择定，禁止 number），前端仅做展示格式化与货币符号（`currency_code`）拼接，**禁止乘除 100**；**订单列表 / 详情及 `POST /orders` 内嵌订单快照不下发 `currency_code`，其金额在 MVP 单币种契约下固定按 USD 拼接 `$`，不得为订单卡片另造币种字段或回查收银台**。**询价车预估金额与券抵扣估算（CL23 / CL24）为展示用途的唯一例外**：允许客户端做十进制估算，精度以服务端复核为准（CL26），仍禁止乘除 100 与持久化估算结果 | — | GC26, CL23-CL24 |
| FW24 | **询价车 `Idempotency-Key`：** 客户端生成 UUID 随询价车存 `localStorage`，「确认订单」请求头携带。**超时 / 网络异常 / 用户重复点击时必须复用同一键**，不得每次重生；服务端以 `orders.idempotency_key` UNIQUE 为权威判据 | — | OR16, CR1-CR2 |
| FW25 | **未读数轮询（不可移除）：** 客户端每 30–60s 调 `GET /api/v1/notifications/unread-count`（轻量 count）刷新红点。WS 在线时可由服务端主动推 count 增量以降低轮询频率，但**轮询是 WS 断连期间的兜底** | — | N25, GW3c, FE4 |
| FW26 | **分页口径：** REST 列表用 `page` + `page_size`（默认 20，最大 100，超限 400）；**消息中心 inbox 与会话历史用游标分页**（`created_at` + `_id` / `seq`），HTMX 以「加载更多」而非页码呈现；****游标参数 `cursor`（不透明串，前端原样回传、不得自行拼接）；响应 `next_cursor`（缺省 = 无更多）**（§9.5 / N34）** | — | GC23, N34, N36 |

---

## 二、客户 Web — 完整产品形态

`web/client/` + `gateway/internal/webrender/`

### 页面总览

| 页面 | 页面路径（GW12 / §9.6 页面表） | 核心调用服务 | 关联后端需求 |
|------|-------------------|------------|-------------------|
| 注册 | `/register` | user-svc（内部调 ca-svc gRPC） | U1-U5, CA1-CA4 |
| 登录 | `/login` | user-svc | U5-U6, J1-J11 |
| 账号安全（当前用户信息 / 改密 / 姓名 / 补发证书） | `/api/v1/users/me` | user-svc（内部调 ca-svc gRPC） | U6, U16, U21, U23, CA2 |
| 首页 | `/` | product-svc | PR1-PR4, PR12-PR15, PR22-PR23 |
| 产品列表 | `/api/v1/products` | product-svc | PR2, PR4, PR8, PR13 |
| 产品详情 | `/api/v1/products/{id}` | product-svc | PR1, PR3-PR9, PR12-PR13, PR16, PR23 |
| 在线询盘 | （嵌入各页面的组件，无独立页面路径） | notify-svc | N1-N6, N24, N26-N31 |
| 询价车 | `/cart` | product-svc（优惠券模块）、notify-svc（选品清单卡片） | PR4, PR15-PR16, PR20, N30, CR1 |
| 确认订单 | `/cart`（询价车页内的确认视图） | order-svc（内部编排 payment / ca / product） | CR1-CR4, OR16 |
| 合同签章 | `/api/v1/orders/{id}/contract` | order-svc、ca-svc（合同模块） | CR5, CT2-CT5, CT8 |
| 收银台 | `/api/v1/cashier/{payment_no}` | gateway SSR（扮演第三方支付页；经 order-svc REST 取数，收银台确认 / 取消亦在 order-svc） | GW12, CR6, OR19, PAY2-PAY4, PAY11 |
| 订单验收与尾款支付 | `/api/v1/orders/{id}`（订单详情页内动作） | SHIPPED 后确认验收 → 创建尾款支付单 → 跳转收银台（CL48） | FF9, PAY2-PAY3 |
| 我的订单 / 订单详情 | `/api/v1/orders`、`/api/v1/orders/{id}` | order-svc | OR1-OR3, OR8, OR11, FF7-FF9 |
| 消息中心 | `/api/v1/notifications` | notify-svc | N12-N25, N32-N36 |

---

### 2.1 注册、登录与账号设置

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL1 | 注册表单（客户 / 供应商两角色同一套表单）：表单字段见 CL1a，角色选择与注册结果差异见 CL1b，邮箱 OTP 验证码机制见 CL1c | U1-U4 |
| CL1a | 注册表单字段（两角色同款）：邮箱 + 密码（**长度 10–128 且含字母+数字**，客户端即时反馈，FW12 服务端兜底；上界 2026-11-03 新增，同 U25）+ **姓名（必填，≤128）** + 国家/区域选择（国家 ISO 3166-1 alpha-2 列表与固定 9 区域列表均为前端静态渲染，无后端列表接口；区域定义权威源在 user-svc（U1 regions 表）；选定国家后区域自动填入，见 CL63；**前端静态列表（国家 / 区域 / 语言）为第二事实源，词汇变更须与 user-svc / `pkg/locale` 同步两处**）+ 语言选择（**必填**；**选项为固定 13 种主要语言**（zh/en/es/de/ru/hi/fr/id/pt/ja/it/bn/ar）前端静态渲染，与服务端 model 层白名单一致）+ 销售工号（可选） | U1-U2 |
| CL1b | **注册页提供角色选择（客户 / 供应商）**——公开注册接受 `customer` 与 `supplier`（U2 `role` 白名单 `customer\|supplier`，缺省 customer）；**两角色表单与流程完全一致**（邮箱 OTP / 密码 / 姓名 / 国家区域 / 语言 / RSA 密钥对 + PoP，CL2 同款），差异仅在结果：客户注册后即时生效可登录；**供应商注册后进入「待管理员审核」态**——成功页提示「已提交，待审核，审核通过后即可登录」，**不跳登录态、无首登强制改密**（`must_change_password` 仅适用管理员创建的员工，AD1 / U2 / U20）。**能力标签不随注册采集**，仍由管理员维护（AD55） | U2, U20 |
| CL1c | 邮箱 OTP 验证码校验：先调 `POST /api/v1/auth/otp/send` 发送，**成功返回 204 不返码**（user-svc 直发 SMTP）；**无独立验证端点**——验证码输入框值随注册请求的必填 `code` 字段提交；连续 3 次验证失败该码作废，提示用户重新发送；发送按钮交互见 CL59。**注册失败重试的 PoP 流（必须实现）：** 注册请求因 `code` 错误等任何原因失败时（challenge nonce 已被 GETDEL 单次消耗，U2），重试前须**重新** `GET /api/v1/auth/challenge` 取新 nonce（**并随重试请求提交新 `nonce_id`**）并重算 `pop_signature`（CL2 同款，无需重新生成密钥对）再重提注册；OTP 剩余尝试次数以服务端响应为准，达 3 次上限后引导重新发送验证码 | U2, CL2 |
| CL2 | Web Crypto API 生成 RSA 2048 密钥对，私钥存 IndexedDB（永不出浏览器），公钥随注册请求提交。**注册时的 PoP（公钥持有证明）：** 先调 `GET /api/v1/auth/challenge` 取 `nonce`（响应 `{nonce_id, nonce}`），生成密钥对后计算 `digest = SHA-256(email ‖ public_key_pem ‖ nonce)`（32 字节）并对 digest 执行 `pop_signature = crypto.subtle.sign({name:"RSASSA-PKCS1-v1_5", hash:"SHA-256"}, privateKey, digest)`（**不含 `user_id`**，方案 §5.1 / 需求 U2、U21；**`hash` 为 WebCrypto 必填参数，省略即 TypeError；服务端验签 digest 为双重哈希 `SHA256(SHA256(email ‖ public_key_pem ‖ nonce))`，同 U2 口径**），公钥 SPKI PEM、**`nonce_id`** 与 `pop_signature` 随注册请求提交（`nonce_id` 必填，U2 / §9.1）。**签章时签名算法固定 RSASSA-PKCS#1 v1.5 + SHA-256**（`crypto.subtle.sign({name:"RSASSA-PKCS1-v1_5", hash:"SHA-256"}, privateKey, digest)`）。签章契约（`document_hash` / `signing_payload` 下发口径与签名输入）见 CL37 / CT3，本条不复制 | CA1, CA3, CT3 |
| CL3 | user-svc 收到注册请求后内部调 ca-svc gRPC 签发证书，返回 cert_id。前端将 cert_id 存入 localStorage（无需下载 .crt 文件） | CA4 |
| CL5 | 登录：邮箱+密码 → 获取 JWT access token（15min）+ refresh token（7d）。token 存储策略见 J1-J11；输错锁定提示见 CL64。登出：前端调 `POST /api/v1/auth/logout`（全角色可用）后清除本地 access/refresh token 并跳转登录页 | U6, J1-J11 |
| CL58 | 证书补发（用户自助，**客户可用；供应商后端端点同口径但 MVP 不提供入口，证书到期后不续期**——两角色注册时均签发 CA 证书，U2 / U4 / U21 ③）：私钥丢失/换设备/证书被吊销后，用户在账号安全页点"补发证书"——Web Crypto API 重新生成 RSA 密钥对（新私钥替换 IndexedDB 旧私钥，CL2 同款"私钥永不出浏览器"模型；**管理员不可代办**）→ **提交前先 `GET /api/v1/auth/challenge` 取 nonce，计算 `pop_signature = sign(SHA-256(email ‖ new_public_key_pem ‖ nonce))`** → 与新公钥一并提交 `POST /api/v1/users/me/certificate/reissue`（**补发与注册同口径强制 PoP**，由 user-svc 验签，U21 ③ / 方案 §5.1）→ 成功后更新 localStorage 的 cert_id（同 CL3） | U21, CA2 |
| CL59 | 注册表单"获取验证码"按钮：点击后进入 60s 倒计时且期间禁用，倒计时结束后可再次点击。**失败处理一律以服务端响应为准，前端不做本地推断**：① 网络错误 / 5xx → 立即恢复按钮可点并展示错误；② **429 → 原样展示服务端 `message`**（FW10）并保持/进入 60s 倒计时——每日上限场景下倒计时结束后再点仍为 429，由 `message`（"daily send limit reached"，U2）告知真实原因；③ 204 → 进入 60s 倒计时。**不为两种 429 增设错误码**：E2 的 `ErrRateLimitExceeded`(42900) 统一覆盖冷却与配额，语义差异由 `message` 承载。**CL1c 的"重新取 challenge"不计入本倒计时**（倒计时只约束 OTP 发送） | U2, FW10 |
| CL60 | 修改密码：账号安全页提供改密入口（登录态），旧密码 + 新密码（强度同 CL1）调 `POST /api/v1/auth/change-password`；成功后服务端已吊销全部会话（U6 改密机制），前端清除本地 access/refresh token 并跳转登录页重新登录（与 SP2 同口径）；输错锁定提示见 CL64 | U6 |
| CL61 | 姓名修改（客户/供应商通用，供应商侧入口见 SP2）：账号安全页提供姓名编辑（登录态、**仅本人**；**全 6 角色均可自助改名（含员工，U16）——客户/供应商管理员不可代办；员工除自助改名外，管理员另可经 U18 编辑，两路径并存**），调 `PUT /api/v1/users/me/name`（body name，≤128 非空），成功后就地更新展示（200 返回新 name）；注册时姓名必填（见 CL1） | U16 |
| CL62 | 注册销售绑定回退提示：注册可选填的销售工号无效（不存在/非销售/已禁用）时后端不报错，自动回退分配其他销售（U3/U8），注册正常成功。注册 201 响应含 `sales_bind_fallback` 标志：为 true 时前端须在注册成功后向用户提示——`sales_id` 非空 → “您填写的销售工号未能绑定，系统已为您自动分配销售”；`sales_id` 为空 → “暂无匹配销售，将由人工后续为您分配”。**只要响应中 `sales_id` 为空，一律提示"暂无匹配销售，将由人工后续为您分配"**（不再以 `sales_bind_fallback` 为唯一判据） | U3, U4, U8 |
| CL63 | 注册区域自动填充：用户选定国家（ISO 3166-1 alpha-2）后，按前端静态维护的国家→区域映射表自动填入区域下拉（固定 9 大区，与 U1 regions 表一致），用户可手动改选；映射表与国家列表同款前端静态渲染（无后端映射接口；**与 U1 regions 表 / `pkg/locale` 为第二副本关系，变更须同步两处**），提交前 region_id 必填校验同 CL1 | U1, U2 |
| CL64 | 登录与改密输错锁定提示（适用全角色——客户/供应商/员工共用同一登录与改密端点）：密码错误每自然日达 5 次后当日锁定（次日零点自动解锁，见 U5/U6）。锁定期间后端返 429 + 消息 "too many incorrect password attempts today, please try again tomorrow"，前端展示该文案并禁用表单提交（登录页与改密页同规则）；成功登录/改密后计数清零；客户端不做本地计数（以服务端 429 为准） | U5, U6 |
| CL67 | **忘记密码（客户 / 供应商自助重置）**：登录页提供"忘记密码"入口 → 输入邮箱调 `POST /api/v1/auth/password-reset/otp/send`（60s 倒计时与失败处理同 CL59）→ 填 OTP + 新密码（强度同 CL1）调 `POST /api/v1/auth/password-reset` → 成功后跳转登录页重新登录（服务端已 `RevokeAll`）。**已注册邮箱才发信，未注册邮箱同样返回 204**（防枚举，U6），前端不做本地推断 | U6, U25 |

### 2.2 首页

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL7 | SSR 渲染产品推荐列表，数据来源 product-svc REST（`GET /api/v1/products?sort=newest&limit=N`，取在售产品前 N 条，可选人工置顶）。**不做"热销榜"**——本项目无库存 / 销量维度，热销无数据来源（PR22），前端只展示"新品" | PR1-PR2, PR22 |
| CL7a | **首页宣传位**（promotion-media 的展示消费方）：SSR 渲染宣传图，数据源 `GET /api/v1/promotions` 返回的 `items[]{object_key, public_url}`，模板直接使用 `public_url`（**指向 card 派生图**，gateway 不拼接 URL——仅按 GW15 取 `S3_PUBLIC_ENDPOINT` 的 origin 写入 CSP）；无图时不渲染本区块 | PR22 |
| CL8 | SSR 渲染可用优惠券展示，数据源 `GET /api/v1/coupons/available`（CL24 同口径）；未登录访客不渲染本区块（GW9） | PR14, PR15 |
| CL9 | 站内公告/通知摘要展示（inbox 最新若干条 + 未读红点，FW25 轮询） | N32-N33, N36 |
| CL10 | 嵌入在线询盘悬浮按钮（WebSocket 连接，见 2.4） | N1-N3 |

### 2.3 产品浏览（列表 + 详情）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL11 | 产品列表：**材质分类筛选（L1 单层，固定 5 值；器型不是分类维度，在详情页内选择，CL13）** + 关键字搜索 + 分页（HTMX `hx-get` partial 刷新）；**列表项 = 花色系列（SPU），同页不做器型级筛选** | PR2, PR8 |
| CL12 | 列表项展示：card 缩略图（直接取响应 `thumbnail_url`，不拼接 env）、系列名称（含花色）、**价格起点 `price_from`（该 SPU 全部 SKU 展示价最小值）**——**由服务端计算后下发**（SKU 展示价 = `ROUND(skus.base_price × 区域系数 × 质量系数, 2)`，PR13 / PR23）；未显式选择质量等级的浏览态**默认按 SGS（系数 1.00）**，故此时数值与"SKU 基础价 × 区域系数"一致；确认订单页切换质量等级时按 FE14 的显式入参取价。前端**不持有系数表**（区域系数、质量系数均不持有）、不自行计算，也不定义"默认价格"兜底分支（9 区域系数为全局表，质量系数见 PR23）；**未登录 / 无区域访客的价格由服务端按 `DEFAULT_REGION_ID`（默认 1）计算下发**（PR4），前端同样不做本地兜底 | PR4, PR7, PR13, PR23 |
| CL13 | 产品详情页 SSR 渲染：顶部轮播使用 `gallery_images[]` 的 `thumbnail_url`，正文只渲染一张 `detail_image_url` 长图（固定 1200×3000、2:5）；无轮播图 / 无长图时各自不渲染对应区块。页面另含图文描述 + **器型 × 尺寸选购矩阵（SKU 列表：器型 / 尺寸 / 结构化规格 `specs` / 起订量 `moq` / 区域价——价格随详情响应一次性下发，Alpine.js 纯前端切换选择，不发额外请求）**；**套装作为 `shape_code='set'` 的 SKU 与单品同列选购**（组成描述取 `specs.composition`，PR1）。**登录 customer 且详情响应 `available_coupon_count` > 0 时渲染「N 张券可用」提示（数据源 = 详情响应该字段，点击跳询价车 CL24 选券；匿名 / 非 customer 不渲染该区块）**。**无视频播放区**（无视频上传） | PR1, PR5-PR7 |
| CL16 | 产品详情页提供"加入询价车"按钮：**先选定 SKU（器型 + 尺寸，或某套装）**，数量输入 + 快照该 SKU 当前区域价 → Alpine.js 客户端选品列表（见 2.5）；**询价车条目粒度 = SKU** | PR4, CR1 |

### 2.4 在线询盘（WebSocket 嵌入）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL18 | 各页面底部/侧边栏嵌入 WebSocket 询盘组件。连接认证与 URL 格式见 FW16。**售前询盘与售后共用同一条会话**——无独立"新询盘"入口、无询盘单对象，客户与绑定销售一条会话走到底。**客户无绑定销售时：** `/api/v1/users/me` 的 `sales_id` 为空（U23）→ 禁用输入框并展示"暂无专属销售，请等待分配"提示（对应 U8 `sales_assign result=unassigned` 待分配清单）；服务端按 N5 拒绝建连（不创建会话、不接收消息），前端不得绕过 | N1-N3, N5, U8, U23, FW16 |
| CL19 | 前端从**内存**取 access token 拼接 WebSocket URL；页面刷新后内存为空，须先以 refresh token 调 `POST /api/v1/auth/refresh` 续期（FW8）再建连，**不得退化为从 localStorage 读 access token**。连接建立后服务端根据 sales_id 路由到绑定销售 | N3, N5, FW6, FW8 |
| CL20 | 聊天 UI：消息列表 + 输入框 + 发送按钮。历史消息从 MongoDB 加载（客户端经 `GET /api/v1/conversations/{id}/messages` 以 JSON 加载，「加载更多」走同一端点的 HTMX **游标分页**，FW26），按 `seq` 升序以 `textContent` 渲染（FW20）；**不走 SSR 首屏**——询盘为嵌入各页面的组件、无独立页面路径，该端点不在页面表，按 GW12 无 HTML 表示（2026-11-30 校正，原「SSR 初始渲染」与 GW12 冲突） | N26-N27, N36, GW12, FW20 |
| CL21 | 断线自动重连与心跳保活见 FW17/FW18，UI 显示连接状态指示器；**重连携 `last_seq` 触发离线补投、活连接 `seq` 跳号主动补拉，两条路径补齐前均不渲染后续实时消息**（缺口 30s 内未补齐按永久空洞跳过，FW18） | N9, N24, FW17-FW18 |
| CL65 | 消息发送幂等：客户端为每条消息生成 `client_msg_id`，WS 重发不产生重复消息；发送失败本地标记"未送达"并支持手动重发。**消息先落库再推送**，对方离线时由其重连补投取得，前端无需做本地队列。客户端以 `send_message` 帧发送，以 `send_ack`（携 `seq`）判定送达、以 `error` 帧判定失败（notify-svc N44）；手动重发复用同一 `client_msg_id`，服务端按幂等回执返回既有 `seq`（N28） | N28, N31 |
| CL66 | 会话未读数与 inbox 未读数**分列**：询盘会话消息不进 inbox，两类红点各自独立计数、不得合并展示；分别取自 `GET /api/v1/conversations/unread-count`（N40）与 `GET /api/v1/notifications/unread-count`（N25），**两个独立端点各自轮询**。**会话未读数的清零**：打开会话 / 滚动到底时调 `POST /api/v1/conversations/{id}/read`（body `last_read_seq`（须为整数且 `0 ≤ 提交值 ≤ 当前 last_seq`，越界返回 400 且不写位点），单调推进，N42 / FE13），成功后重新拉 `conversations/unread-count` 刷新红点——**没有该上报动作会话红点不会消失**；**发送方不回读自己的消息**（落库时服务端已将其 `last_read_seq` 推进，N42） | N25, N26, N33, N40, N42 |

### 2.5 询价车

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL22 | 选品列表 Alpine.js 全局 store + `localStorage`（**sku_id** / product_id / name / spec / **category** / **pattern** / quantity / snapshot_price / currency_code——`category` 与 `pattern` 从产品详情响应快照，供 CL24 本地估算券匹配；**条目粒度 = SKU**（CL16），下单请求行以 `sku_id` 标识，PR9），**切换页面与刷新均不丢失**（`Idempotency-Key` 同存于此，FW24 / CL30）。MVP 不同步到服务端，**订单侧无任何业务对象** | CR1 |
| CL23 | 支持加/删/改数量，**前端实时计算预估总金额** `Σ(snapshot_price × qty)`；仅为展示估算，最终以服务端实时价复核结果为准（CL26） | CR1-CR2, PR20 |
| CL24 | 优惠券选择：列表展示可用优惠券（含折扣率/适用品类/最小数量/有效期/区域限制），选择后按 CL22 已保存的 `category` / `pattern` 与数量在本地估算命中行及抵扣后金额（仅展示估算，最终以 PR16 服务端核验为准，不依赖 `matched_item_indexes` 下传）；**无可用券时展示"联系销售获取优惠"引导** | PR15-PR16, PR12 |
| CL25 | **「确认订单」**：勾选要下单的商品与数量 + **选择质量等级**（见 CL31）→ 点击确认订单 → `POST /api/v1/orders`（头携 `Idempotency-Key`（FW24）；body = `items[]` + `coupon_id`（可选）+ `quality_standard` + **`delivery_address`（必填，CR2 请求体中唯一的客户端提交快照字段——`customer_name` / `sales_name` 一律由服务端经 CR2 ① 的 `GetUser` 生成，客户端不得提交）**）→ **单请求一次性创建 `PENDING` 订单**（无草稿态、无"生成询盘单"环节）→ 成功后跳转订单详情（签章入口 + 收银台入口）。**质量等级随请求提交，服务端按该等级复核单价**（FE14 / CR2）。**单次提交 `items[]` 最多 100 行，超出时前端先提示客户拆成多个订单；服务端同样在调用下游前以 400 拒绝，不拆分券核验后合并结果（CR2 / PR16）** | CR1, CR3-CR4, OR16 |
| CL26 | **只读校验失败提示（六类，均不产生订单、不消耗幂等键，客户修正后用同一键重试，不得静默沿用客户端价）：** ① 服务端实时价与客户端 `snapshot_price` 不一致（`result=price_mismatch`）（明细取响应 `details[]`，**仅价格不一致的行**：`sku_id` / `server_price`，CR2 ② / E5）→ 展示"价格已更新"对比表（快照价 vs 服务端实时价）+ 一键以新价刷新询价车；② 券不可用（`result=coupon_invalid`）→ 提示换券或原价下单；③ **数量低于起订量（`result=moq_not_met`，CR2 ②；明细取响应 `details[]`，**仅不满足的行**：`sku_id` / `server_price` / `moq`）→ 逐行展示"起订量差异"明细（`details[].moq` vs 当前 `qty`），修正数量后重提**；④ **产品已下架（`FailedPrecondition`"product is not on sale"，PR9）→ 提示该商品已下架、引导从询价车移除（加入询价车后被下架的场景，CL16）**；⑤ **无绑定销售（`result=sales_unbound`，CR2 ① / CR8）→ 阻断下单，展示与 CL18 同款文案“暂无专属销售，请等待分配”，并提示可先联系销售或等待分配后重试**。⑥ **订单明细超过 100 行（`ErrInvalidParam` / 400，`message` = "order items cannot exceed 100"）→ 提示拆成多个订单，原 `Idempotency-Key` 不消耗，缩减后重提**。**因切换质量等级导致的比价不一致属正常流程、不是错误**——对比表须标注质量等级变化（如"SGS → ISO9001"）与单价差异，用户确认后以同一 `Idempotency-Key` 重提即成单（方案 §3.2 / FE14）。**②④⑤⑥ 四类失败的响应不带 `details`（CR2 / E5）——前端不得假定明细存在，`details` 缺失时须正常渲染文案提示** | CR2, PR9, OR16, FW24, PR23 |
| CL27 | **「把选品清单发给销售」**：将询价车快照作为一条 `kind=product_list` IM 卡片消息发进询盘会话，**不经 Kafka、不经 order-svc、不创建任何业务对象**；卡片由客户端模板渲染（FW20，payload 不经 `innerHTML`）。下单仍走 CL25 | N29-N30, FW20 |
| CL28 | **议价与让利的唯一路径是优惠券**：客户在询盘中与销售商讨优惠幅度，销售定向发券（PR15，无需审批），客户在询价车选券下单。**前端无任何"改价 / 调价申请 / 审批中"UI** | CR7, PR15, PR20 |
| CL29 | 询价车与在线询盘两步**不分先后、均在客户端自由进行**：客户可先选品再询盘，也可先询盘再选品，二者无状态依赖 | CR1 |
| CL30 | 询价车条目与幂等键生命周期：仅在 `POST /orders` 返回 **200 且 `prepared_at` 非空**的就绪成功后清空已下单条目；编排失败的非 200 响应必须保留原请求体、条目与旧键供续跑；`Idempotency-Key` 随询价车存 `localStorage`，**超时 / 网络异常 / 重复点击均复用同一键**，客户放弃询价车则键自然失效；**成单后或重新勾选新询价车时生成新 UUID**（仅同一次提交的重试复用原键，OR16） | OR16, FW24 |

### 2.6 下单、收银台与尾款

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL31 | 订单确认页渲染（**非纯 SSR——询价车条目在 `localStorage`（CL22），服务端首屏取不到，故本页由客户端 Alpine 读 `localStorage` 组装明细、再经 HTMX/REST 逐行取服务端实时价（切换质量等级同）**）：产品明细（名称/规格/数量/单价，**均为服务端实时价快照**）、**质量等级选择器**、配送地址、优惠券减免、最终金额、支付条款（定金 30%；尾款 = 订单总额 − 定金，PAY18 减法口径）。**质量等级选择器**：6 值下拉（NONE 常规品质 / SGS / ISO9001 / CE / FDA / LFGB，**默认 SGS**），**订单级单值、作用于全部明细**；切换后按新等级重取明细价（`GET /api/v1/products/{id}?quality_standard=N` 按 SKU 刷新快照价——详情响应即 SKU 矩阵（§9.2），按 `sku_id` 匹配本页明细行；或直接提交后按 CL26 的对比表刷新），页内同步展示质量等级对价格的影响（PR23 / FE14） | CR2-CR3, PAY18, PR23 |
| CL32 | 支付方式展示、定金支付单创建时机与本页动作、收银台页渲染口径见子条目 CL32a / CL32b / CL32c | PAY2-PAY4, CR4, CR6, OR16 |
| CL32a | 支付方式展示（PAYPAL / ALIPAY / T_T，**仅作展示、不影响支付流程**——三者走同一套模拟流程，PAY4）：UI 一律作"展示项"呈现，**不得渲染成可提交的选择控件** | PAY4 |
| CL32b | **定金支付单创建时机：** `POST /api/v1/orders` 落库后由服务端在编排内以默认 `payment_method=ALIPAY` 创建并写 `prepared_at`（CR4）——**本页不触发"创建支付单"、无改选途径**，成功后**跳转订单详情**；`payment_no` / `pay_token` / `expire_at` 由订单详情页的收银台入口使用，**不在下单响应后自动跳转收银台**（先签章后付款，OR4）；**三者不要求且不鼓励持久化到 localStorage**——页面刷新 / 稍后进入订单详情页时一律从订单详情响应重新取 `payment_no`（OR11），收银台取数仍走 §9.3 的 `GET /api/v1/payments/{payment_no}`（CL32c）；若编排④⑤⑥失败，服务端返回非 200，客户端保留原请求体、购物车条目与同一 `Idempotency-Key` 重试确认订单接口补齐；只有重试取得 200 且 `prepared_at` 非空后才按 CL30 清理提交上下文（OR16） | CR4, OR16 |
| CL32c | **收银台页 `GET /api/v1/cashier/{payment_no}` 由 gateway SSR 渲染**（GW12 / 方案 §5.4）：页内金额与倒计时由服务端经 `GET /api/v1/payments/{payment_no}`（OR19）取数（响应含 `order_id`，供超时后重开支付单 CL34 用）；`pay_token` 由服务端下发，前端不得自行构造 | CR6, OR19, PAY2-PAY4 |
| CL68 | **配送地址录入（订单确认页 CL31 的地址项，随 `POST /api/v1/orders` 提交——CR2 请求体中唯一的客户端提交快照字段）：** ① **国家下拉**——复用 CL63 已有的国家静态列表（ISO 3166-1 alpha-2，前端第二副本，与 `pkg/locale` LO2 白名单同源同步，LO4）；② **州 / 省、县市自填**（全项目无行政区划词表、无后端列表接口，不做下拉）；③ **详细地址自填**；④ 国家、州 / 省、县市与详细地址在提交时拼为**单行** `delivery_address`，**最终整串按字符数 ≤255**（与 CR2 `VARCHAR(255)` 及 REST binding 同值）；前端提交前校验整串，详细地址输入框的实际上限须扣除其余部分与分隔符长度，超限即拦——不做结构化拆分，proto 侧不设 Address 消息（P3） | CR2-CR3, CL25, CL31, LO2, LO4 |
| CL33 | 支付状态独立展示：**不得只凭 10 态订单状态推导，须结合订单详情的 `payment_status`**——`PENDING` 且无 `DEPOSIT SUCCESS` 显示「等待定金」；**`PENDING` 且已有 `DEPOSIT SUCCESS`、合同未签显示「定金已付、待签章」**（先付款后签章的倒序中间态）；CONFIRMED~SHIPPED 显示「定金已付」；COMPLETED 显示「全款已付」；CANCELLED 按取消规则退款 | OR1-OR2, OR11 |
| CL34 | **模拟收银台页**：gateway SSR 渲染（扮演第三方支付页），展示支付单号/金额/倒计时（`expire_at`）+"确认付款"/"取消"按钮。点击确认付款后**轮询查单**（约 3s，页面停留期内；**数据源为 `GET /api/v1/orders/{id}/payments/latest`**（**轮询与重开一律携带取数端点 `GET /api/v1/payments/{payment_no}` 下发的 `payment_type`，不依赖 latest 的 DEPOSIT 缺省**；§9.3，同时承担 OR4 的兜底推进副作用））：成功 → 结果页并跳订单详情；失败（模拟 10% 失败率）→ 收银台内提示重试（同一支付单可重试）；超时关单 → 提示"支付已超时"并引导重新发起（`POST /api/v1/orders/{id}/payments`，`payment_type` = `DEPOSIT` / `BALANCE`，`seq+1` 重开，累计上限 5 张）；**「确认付款」调 `POST /api/v1/cashier/{payment_no}/confirm`（body 必填 `pay_token`——由取数端点 `GET /api/v1/payments/{payment_no}` 原样回传、不得前端构造，§9.3 / PAY6 / OR19 / CL32c）**，成功后按上述口径轮询查单；**收银台「取消」调 `POST /api/v1/cashier/{payment_no}/cancel` 只关闭支付单，不等于取消订单**（不退款、不作废合同、不回滚券） | PAY6, PAY11, PAY16-PAY17, CR6, OR19 |

### 2.7 合同签章

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL36 | 查看合同 HTML：`GET /api/v1/orders/{id}/contract` → order-svc REST 以 `html` 字段返回 ca-svc `ContractRenderResponse.html_content` 原值，gateway 按 GW9a ③ 原样独立渲染完整合同页面（含完整合同条款/产品明细/金额），同时取得 `signing_payload` 与 `document_hash` | CR5, CT2 |
| CL37 | 签章按钮：**必须由用户手势触发**，点击后弹确认框展示订单号与 `document_hash` 前 8 字节 → Web Crypto API 从 IndexedDB 取私钥签名，**签名输入为服务端下发的 `document_hash`（32 字节）本身——即 `signing_payload`，二者为同一值（CT3 签约数据契约）；不得对 `canonical_text` / 页面 HTML / DOM 签名**。**`document_hash` 由服务端下发，禁止客户端对 HTML / DOM 自行求哈希** | CR5, CT3 |
| CL38 | 提交签名 `{cert_id, document_hash, signature}`（`document_hash` 为 64 字符小写 hex，`signature` 为标准 base64（带 padding）；order-svc 解码后调 gRPC）→ order-svc REST → ca-svc（合同模块）`SubmitSignature`（服务端先重算哈希比对、再本地调验签）→ 成功后展示"已签章"，由 order-svc 发布 #6 通知绑定销售；**失败分支（必须实现）：`verified=false`（验签不通过 / 证书超期）→ 展示「签名验证未通过」并按 `reason_code` 展示原因（该值由 order-svc 将 ca-svc `SubmitSignatureResponse.reason` 经 U21 ② 映射产出，CT3；仅供展示、不按它做分支，AD69），引导重新签名；409（合同已作废 / 订单非 `PENDING` 且非幂等重放）→ 按 FE7 统一错误提示并刷新合同状态（CL40）** | CR5, CT3, CT9 |
| CL39 | 签名后浏览器端 PDF 渲染（jsPDF / window.print()），含签名可视化叠加。合同模块不做 PDF 生成 | CT11 |
| CL40 | 签章状态展示：`generated`（已渲染）→ `signed`（已签章、内容冻结）→ `voided`（作废）。签名后展示签名时间戳。**签章不构成订单状态转换**，订单保持 `PENDING` | CT4-CT5, CT8 |

### 2.8 我的订单与订单详情

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL41 | 订单列表：SSR 渲染订单卡片列表（订单号/状态/金额/时间），HTMX 分页+筛选（按状态、时间范围）；**默认按 `created_at DESC, id ASC` 稳定排序** | OR11, GC23 |
| CL42 | 客户视角状态映射：SOURCING / SOURCING_REVIEW / SUPPLIER_SELECTED → 统一显示"寻源排产中"。映射仅在 handler 层，不变更状态机和 DB | OR3 |
| CL43 | 订单详情页 SSR 渲染：完整状态时间线（**9 节点主链** PENDING→…→COMPLETED，高亮当前状态；**CANCELLED 为分支终态，在时间线外单独展示取消节点与 `cancelled_at`；MVP 不展示取消原因，与 AD42 的无原因列取舍一致**；数据源为 O1 状态时间戳列）+ 支付状态（CL33）+ 产品明细 + **质量等级（`quality_standard`，展示为等级名称）** + **合同签章入口与收银台入口（`PENDING` 阶段）** + **提单下载（按需重签预签名 URL，1h）**。`prepared_at` **不作为状态节点展示** | OR1-OR2, OR11, OR17, FF8 |
| CL44 | 取消订单（按 OR8 四段规则控制按钮与警示文案）：**PENDING** 可取消（**券回滚为幂等动作**——OR7 仅对 `coupon_id` 非空的订单调 `RollbackCoupon`、无券跳过，覆盖"核销成功但推进未完成"的窗口；通常尚未核销，故对话框**不必**把"回滚优惠券"列为必然动作，但也不得声明"不会回滚券"）；**CONFIRMED ~ SUPPLIER_SELECTED** 可取消，确认对话框须列明将执行的动作（退定金 + 作废合同 + 中止竞价 + 回滚优惠券）；**IN_PRODUCTION ~ QC_PASSED** 可取消但**不退定金、已核销优惠券不予退回**（须明确警示）；**SHIPPED 及之后**按钮不可用 | OR7-OR8 |
| CL45 | 生产进度查看：IN_PRODUCTION 及之后展示 fulfillment_progress 记录（工序完成情况、百分比、更新时间，按更新时间倒序） | FF2 |
| CL46 | 质检结果查看：IN_PRODUCTION 及之后展示质检结果（**通过与不通过事件层共用 #13、此处展示最新一条记录（多次录入按时间倒序可折叠查看全部，数据源为 OR11 详情的 `qc_reports[]`，与 FF6「每次录入各一条 #13」对齐），携 `result=passed\|failed` 与 `rework_reason`**，**无独立「质检中」状态**（质检结果在 `IN_PRODUCTION` 内录入，FF3 / FF6）；质检通过后订单推进 `QC_PASSED` 并展示该节点（OR1 / FF5））+ 质检报告链接（**`order-media` 私有 bucket，下载需后端签发预签名 GET URL，1h 过期，FW14**；**逐份报告按 `?object_key=` 各自申请（object_key 取自订单详情响应 OR11 的 `report_object_keys`）**（§9.3），可见范围为驻场监造 / 绑定销售 / 管理 / 高级管理 / 客户本人，**供应商不可下载**（`purpose=qc_report`，AD30）） | FF4-FF6, FW14, GC29 |
| CL47 | 物流信息查看：SHIPPED 及之后展示船名/航次/柜号/ETD + 电子提单下载链接（同 CL46 私有 bucket 口径，**逐对象按需重签 1h，object_key 取自订单详情响应 OR11 的 `bl_object_key`**，§9.3）。**inbox 通知与邮件一律不下发任何下载链接**，#16 的邮件与 inbox 正文只附「到订单详情页重新获取」的引导文案（适用范围以 notify-svc N43 为唯一口径）；#16 邮件中的提单是**附件**而非链接（其内部 24h URL 仅经 Kafka 传给 notify-svc，不下发给前端，FF8 / GC29），因此不存在「邮件里的链接过期」这一场景 | FF7-FF8, N14, N19 |
| CL48 | 确认验收：SHIPPED 状态展示"确认验收"按钮 → 创建尾款支付单并跳转模拟收银台（CL34）→ 支付成功 SHIPPED → COMPLETED。**尾款支付成功与订单完成是同一时刻，合并为一条 #19**（FF9 / PAY13） | FF9 |

### 2.9 消息中心

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| CL54 | 站内消息 inbox 列表：SSR 渲染（标题/内容摘要/时间/已读状态），**游标分页**（`created_at` + `_id`）+ HTMX「加载更多」（FW26，**不用页码、不用 `skip`**） | N32, N34, N36 |
| CL55 | 消息详情：点击展开完整内容，单条置已读；另提供"全部已读"批量操作。**业务回链：`ref_type=coupon_instance` 时跳转 CL8 / CL24 可用券区域并定位该券；券已使用、已过期或已不在可用列表时留在消息详情并显示对应状态，不跳空白页；其他 `ref_type` 按既有业务详情路由处理，缺路由时仅展开详情、不伪造链接** | N33, N36 |
| CL56 | 未读红点：**30–60s 轮询 `GET /api/v1/notifications/unread-count`**（FW25，不可移除；WS 在线时可由服务端 `unread_count` 帧推送同值以降低轮询频率，notify-svc N25 / N44）。**WS 在线时的 Toast / 角标（文案一律 `textContent` 渲染，服务端不做出库过滤，FW20）适用于收到 WS 帧的角色：销售 #10、高级管理 #22、供应商 #8 / #10 / #33（N13 / SP12 / SP21）；客户侧 inbox 无 WS 通道（#1 经询盘组件呈现），一律靠 30–60s 轮询。**全矩阵仅 5 条走 WS（#1 在线询盘 / #8 报价即将截止 / #10 供应商已选定 / #22 待选定供应商 / #33 竞价中止；**客户端仅涉及 #1**），其余 14 条**不走 WS**（前端不得为其维护 WS 帧类型），其中 6 条另有邮件通道、8 条仅 inbox；均靠 30–60s 轮询兜底送达 | N13-N15, N22-N23, N25 |
| CL57 | 消息类型区分：**inbox 通知**（全矩阵口径 18 条事件——除 #1 外全部写 inbox，N22；TTL 180 天；**各角色实际 inbox 子集见 AD72**）与**询盘会话消息**（独立集合、独立未读计数，见 2.4）分列展示，不混排；询盘入口在会话页，inbox 仅展示通知 | N16, N26, N35 |

---

## 三、管理后台 Web — 功能优先

`web/admin/` + `gateway/internal/webrender/`。**6 角色 RBAC** 控制页面可见性和操作权限；**后期可迁移 Flutter**（方案 §八 Flutter 备注，非 MVP 交付项，FW21 零后端改动）。

### 页面总览

| 页面 | 页面路径（GW12 / §9.6 页面表） | 使用角色 | 核心调用服务 | 关联后端需求 |
|------|-------------------|----------|------------|-------------------|
| 登录 | `/login` | 全部内部角色 | user-svc | U5-U6, J1-J11 |
| 账号安全（改密 / 姓名） | `/api/v1/users/me` | 全部内部角色 | user-svc | U6, U16, U23 |
| Dashboard | `/api/v1/dashboard`（入口 `/admin` 302 跳入） | 全部（按权限） | gateway → 5 服务 gRPC | OR10, PAY15, U14, PR9, S20 |
| 询盘会话 | `/api/v1/conversations` | 销售 | notify-svc、product-svc（优惠券模块） | N3, N26-N31, PR15 |
| 订单管理 | `/api/v1/orders`、`/api/v1/orders/{id}`（详情） | 销售 / 驻场监造 / 管理 / 高级管理 | order-svc | OR1-OR12, OR15, FF1-FF11 |
| 进度更新 | `/api/v1/orders/{id}`（订单详情页内表单） | 驻场监造 | order-svc | FF1-FF2 |
| 质检录入 | `/api/v1/orders/{id}`（订单详情页内表单） | 驻场监造 | order-svc | FF3-FF6, FF11 |
| 采购寻源 | `/api/v1/sourcing`（列表）、`/api/v1/sourcing/{id}`（详情） | 销售（**只读**）/ 管理（查看）/ 高级管理（**选定**） | sourcing-svc | S1-S21 |
| 产品管理 | `/api/v1/admin/products`（列表）、`/api/v1/admin/products/{id}`（编辑表单） | 管理 | product-svc | PR1-PR9, PR13 |
| 客户管理 | `/api/v1/admin/customers`（列表）、`/api/v1/admin/customers/{id}`（详情） | 销售 / 管理 | user-svc、order-svc | U16-U17, U14 |
| 供应商管理 | `/api/v1/admin/suppliers`（列表）、`/api/v1/admin/suppliers/{id}`（详情） | 管理 / 高级管理 | user-svc、sourcing-svc | U9, U15, U19-U20, U22, S21 |
| 优惠券管理 | `/api/v1/admin/coupon-templates` | 管理 / 高级管理 | product-svc（优惠券模块） | PR12, PR14, PR21 |
| 用户管理 | `/api/v1/admin/employees` | 高级管理 | user-svc | U1, U7-U8, U18 |
| 审计日志 | `/api/v1/admin/audit-logs` | 高级管理 | gateway → ES | GW5, 方案 §13.12 |
| 证书管理 | `/api/v1/admin/certificates` | 管理 / 高级管理 | user-svc（内部调 ca-svc gRPC；补发为用户自助，见 CL58） | U13, U21, CA2-CA5 |
| 待人工处理 | `/api/v1/admin/ops/saga-compensations`（同页加载其余三类列表） | 高级管理 | order-svc（+ user-svc / sourcing-svc / product-svc / notify-svc 死信端点） | OR13, OR20, EV7-EV8, PAY17, N37 |
| 通知中心 | `/api/v1/notifications` | 全部内部角色 | notify-svc | N12-N25, N32-N36 |

**无审批类页面：** 销售发券无需审批（AD13），竞价选定由高级管理直接执行（AD38）。

---

### 3.1 登录与权限

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD1 | 员工邮箱+密码登录，JWT claims 含 `role`。登录后根据角色 RBAC 控制页面/操作可见性；登录响应 `must_change_password=true`（**仅管理员创建的员工账号**——初始密码由创建者指定并带外交付；供应商改为公开自助注册、自设密码，无该标记，U2 / U20）时**强制跳转改密页，改密完成前不得访问其他页面**（改密成功置 0，见 U6） | U6-U8, U20 |
| AD2 | **6 角色权限矩阵**：客户 customer / 销售 sales / 驻场监造 inspector / 管理 admin / 高级管理 senior_admin / 供应商 supplier（**内部员工角色为 4 个**：sales / inspector / admin / senior_admin）。每个页面/按钮渲染前检查角色 | U7 |

### 3.2 Dashboard

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD3 | 订单统计卡片（**六组内容，数据源一律为 gateway gRPC `GetOrderStats`**）：**① 各状态订单数——外部 6 态 `PENDING` / `CONFIRMED` / `IN_PRODUCTION` / `SHIPPED` / `COMPLETED` / `CANCELLED`**（`GetOrderStats` 只暴露外部态：内部 10 态中 `SOURCING` / `SOURCING_REVIEW` / `SUPPLIER_SELECTED` 一律归入 `CONFIRMED`、`QC_PASSED` 归入 `IN_PRODUCTION`，**内部细分态不外泄**，OR10 为该映射的唯一源；本卡片与 OR11 列表的 10 态 `status`、CL43 详情时间线并存，**同一订单在不同页面状态名不同属预期**，卡片须注明「已合并寻源 / 质检等中间态」以免与列表对不上数）；**② 订单总数与总销售额**（`total_orders` / `total_revenue`——后者已扣 `coupon_amount`，与 ③–⑥ 各维度的行原价口径**不要求相等、禁止互相校验**，OR10 / PR20）；**③ 区域维度**（`by_region`：订单数 + 销售额；`GetOrderStats` 只回 `region_id`（1–9），**区域名由 gateway 按 `pkg/locale`（LO1）映射**，DB 不存区域表；脏 `region_id` WARN 跳过、不致整卡失败，U14 同款口径）；**④ 销售维度**（`by_sales`：`sales_name` 为下单一次性快照、改名不回写，**以 `sales_id` 为准、名称仅辅助展示**，允许与 user-svc 当前姓名不一致，OR10 / CR3 / EV3）；**⑤ 供应商维度**（`by_supplier`：**只有 `supplier_id`、无供应商名称**——`orders` 无 `supplier_name` 冗余列且 order-svc 无供应商副本（`user.supplier.changed` 仅 sourcing-svc 消费），卡片按 ID 展示或链至供应商详情，**不得为此让 order-svc 跨服务查询**，OR10）；**⑥ 品类维度**（`by_category`：L1 材质 code → 订单数 + 销售额，取自 `order_items.category` 下单快照；展示名经 PR3 的品类查询 REST（`categories.name_i18n`）取，前端不自行翻译）。**③–⑥ 由服务端先按 `order_count DESC`、各自身份键 `ASC` 稳定排序，再由 `top_n` 控制条数（0 = 不限，MVP 默认），前端按「TOP N」渲染并注明口径；① `status_distribution` 固定返回全部 6 行，缺失状态 `count=0`；`time_range` 为可选筛选交互（按 `orders.created_at`，缺省全量，OR10）；无数据时各金额一律为 `"0"`（USD）、不得渲染空值**。**`prepared_at` 不计入状态维度**（OR17）— gateway gRPC GetOrderStats | OR1, OR10, OR17, OR11, PR3, PR13, PR20, CR3, EV3, U14, CL43 |
| AD4 | 支付统计卡片：总支付额/定金/尾款/成功率/退款金额（**`deposit_amount` / `balance_amount` 由 `GetPaymentStatsResponse` 下发，PAY15**）— gateway gRPC GetPaymentStats | PAY15 |
| AD5 | 用户统计卡片：注册总数 / 活跃客户数 / 供应商总数 / 角色分布（**6 角色**）/ 区域分布（区域名→人数，支持可选时间范围筛选）/ **待分配客户数（`unassigned_customers`，无绑定销售客户，可点击跳 AD51 的 `sales_id=unassigned` 清单）** — gateway gRPC 调 user-svc | U14, U8 |
| AD6 | 产品统计卡片：产品总数/分类分布 — gateway gRPC 调 product-svc | PR9 |
| AD7 | 寻源统计卡片（gateway gRPC `GetSourcingStats`）：① 竞价状态概览（`active_auctions` / `awaiting_selection` / `completed_auctions` / `total_auctions`）；② 有效报价数 `active_bids` 与供应商参与率 `avg_bid_rate`；③ **寻源单中标率（寻源单级）** `selection_rate`，与 AD54 的供应商个体竞标成功率（供应商级）显式区分；④ **当前 active 供应商 L1 材质分布** `supplier_distribution`。①—③ 受 `time_range`（按 `sourcing_requests.created_at`）筛选，④为当前副本快照、不受有效时间窗影响；逆序区间整卡全零且④为空。④按 `count DESC, category ASC` 排序并受 `options.top_n` 限制，0 = 不限 | S20 |
| AD8 | errgroup 并行 gRPC 调用 5 服务（order / payment / user / product / sourcing），单服务失败渲染独立错误卡片（"—"），不拖垮整页 | GW6, 方案 §12.2 |
| AD9 | 按角色过滤数据：销售只看自己客户的订单统计，驻场监造/管理/高级管理看全部 | U7-U8 |

### 3.3 询盘会话

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD10 | **会话列表**：数据源 `GET /api/v1/conversations`（N39，游标分页，按最后消息时间倒序），展示对方摘要、**会话维度未读数**（`GET /api/v1/conversations/unread-count`，N40，与 inbox 未读数**分列展示**）与最后消息摘要，HTMX「加载更多」。打开会话后调 `POST /api/v1/conversations/{id}/read` 上报已读位点（N42）。**无独立询盘单列表** | N26, N34, N36, N39, N40, N42 |
| AD11 | 会话详情：与客户一对一沟通（**售前询盘与售后共用同一条会话**），历史消息按 `seq` 升序、游标分页加载；会话未读与 inbox 未读分列 | N3, N5, N26-N27 |
| AD12 | 在线询盘入口：嵌入 WebSocket 聊天组件，连接与补投口径同 FW16/FW18 | N1-N3, N24 |
| AD13 | **发放优惠券**（销售让利唯一路径）：从既有模板中选取（**模板列表数据源 `GET /api/v1/sales/coupon-templates`（只读、无 CRUD）**）一张定向发给**本人绑定客户**（`RequireRole(sales)`；服务端经 user-svc `GetUser` 校验目标客户绑定关系，非本人名下客户 → 403，配额超限 → 409，前端原样展示服务端稳定文案），**无需管理审批**；折扣率与规则由模板给定，销售不能自定义；发券成功后客户刷新询价车即可见（#26） | PR15, PR12 |
| AD14 | 接收客户发来的**选品清单卡片**（`kind=product_list`）：只读展示商品 / 规格 / 数量 / 快照价与合计 | N29-N30, FW20 |

### 3.4 订单管理

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD17 | 订单列表多角色视图：销售看自己客户订单，驻场监造看指派给自己的订单（`inspector_id`=自身），管理/高级管理看全部（OR11 权威口径）。HTMX 分页+按状态筛选（**10 状态**） | OR1, OR11 |
| AD18 | 订单详情 SSR 渲染：完整状态时间线 + 支付状态 + 产品明细 + 操作历史（非高级管理角色由 O1 状态时间戳列呈现，高级管理附加 GW5 审计日志明细）+ **客户所选质量等级**（`quality_standard`，只读展示——质量等级只有客户在下单时可选定，后台不可改，OR11 / O1）+ **`prepared_at` 就绪标记**（展示为"合同/定金支付单已就绪"，**不作为状态节点**） | OR1-OR2, OR11, OR17 |
| AD19 | 状态推进操作（按角色+当前状态判断可用操作）：生产开始（驻场监造 FF1）、质检录入（驻场监造 FF3-FF6）、**出运登记（销售 FF7-FF8：录入船名/航次/柜号/ETD + 生成提单，一次操作；A / SA 可代为操作并豁免 `sales_id` 本人校验，§9.3）**、**指派驻场监造（管理/高级管理 OR15）** | FF1-FF8, OR15 |
| AD20 | **出运登记表单（销售；A / SA 可代为操作，§9.3）**：船名/航次/柜号/ETD/备注，提交写入 shipping 表（与 AD21 提单生成为一次操作，无中间"确认"点击）；**唯一 409 处理例外：仅当响应 `message="order already shipped"` 时刷新订单详情并提示「订单已出运」，不得宣称本次写入成功，也不得把其他 409 当成功** | FF7 |
| AD21 | 提单生成（销售，紧接 AD20）：系统根据 shipping 表数据 + 订单产品明细组装提单 → 浏览器端 **jsPDF 生成 PDF Blob**（`window.print()` 仅用于本地打印、不参与上传链路）→ 预签名 PUT 直传 `order-media`（**私有** bucket；**上传前须先经 `POST /api/v1/orders/{id}/media/presign`（body `{"purpose":"bl","content_type":"application/pdf"}`）取 `object_key` + PUT URL**，§9.3）→ 提交 `object_key` 由后端落库（同笔登记 `purpose=bl`）→ **落库成功即推进 QC_PASSED → SHIPPED**（上传失败则状态不变、可重试） | FF8, FW14 |
| AD22 | 取消订单操作：按取消时所处阶段执行不同 Saga 补偿（OR7-OR8），展示确认对话框列出将执行的操作（退定金 / 合同作废 / 中止竞价 / 券回滚）；**IN_PRODUCTION ~ QC_PASSED 区间须明确警示"不退定金、已核销优惠券不予退回"**。**取消入口仅对管理 / 高级管理可见**（客户侧取消走 CL44）；销售与驻场监造不渲染该按钮——`POST /api/v1/orders/{id}/cancel` 角色为 C / A / SA（§9.3），销售 / 驻场监造点击必 403 | OR7-OR8 |
| AD73 | **指派驻场监造**：**assignment 的 200 响应仍严格使用 OR11 详情字段集，不含 `inspector_id`；前端在 200 后保留并展示本次已选中的监造值，不得要求服务端另扩字段或从快照读取该值。**`PUT /api/v1/orders/{id}/assignment`（`RequireRole(admin, senior_admin)`），从 `inspector` 角色用户下拉选定（**数据源 `GET /api/v1/admin/employees/options?role=inspector`**，A/SA 可见——员工全量列表为 SA 独占，无本端点则 admin 视角无数据可填）。**仅 CONFIRMED 至 IN_PRODUCTION（含两端）五态可用**，入参需校验目标用户确为 `inspector` 角色；**无自动分配规则**（MVP 仅后台人工指派） | OR15, U7 |

### 3.5 进度更新（驻场监造）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD25 | SUPPLIER_SELECTED 状态订单 → "确认生产开始"按钮 → 触发 IN_PRODUCTION。**前置条件：`orders.inspector_id` 已指派**（FF1 / OR15）——未指派时按钮禁用并提示"请先由管理 / 高级管理指派驻场监造"；服务端校验失败返回 `FailedPrecondition`（409），前端展示该提示而非泛化错误 | FF1, OR15 |
| AD26 | 生产进度表单：工序名称/完成百分比/备注，写入 fulfillment_progress 表。支持多次更新 | FF2 |
| AD27 | 进度历史时间线展示（按更新时间倒序）。每次更新后刷新时间线 | FF2 |

### 3.6 质检录入（驻场监造）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD28 | 生产完成 → 驻场监造"录入质检结果"（**无独立质检状态**：通过 → QC_PASSED；不通过 → 记录返工、**留在 IN_PRODUCTION 不回退**、可再次录入） | FF3-FF6 |
| AD29 | 质检结果表单：通过/不通过 + 文字说明（**不通过时 `rework_reason` 必填**） | FF4-FF5 |
| AD30 | 质检报告上传：RustFS 预签名直传（`order-media` bucket，**私有**），支持多文件。上传限制与流程见 FW13/FW14；**上传前先调 `POST /api/v1/orders/{id}/media/presign`（body 必填 `purpose:"qc_report"` 与实际文件的 `content_type`）取 `object_key` + PUT URL；每次质检提交至少一份报告（响应回带二者，§9.3）；查看/下载须由后端签发预签名 GET URL（1h 过期），逐份按 `GET /api/v1/orders/{id}/media/download?object_key=...` 重签**。**可见范围（§9.3 `purpose` 二次校验）：质检报告（`purpose=qc_report`）仅驻场监造 / 绑定销售 / 管理 / 高级管理 / 客户本人可下载，供应商不可见** | FF4, FW13-FW14 |
| AD31 | 质检录入完成 → **发布一条 #13（质检结果，携 `result=passed\|failed`）通知绑定销售**；通过时推进 QC_PASSED（即货物备齐可出运）。通过与不通过共用这一条通知 | FF5 |
| AD32 | 质检不通过 → 留在 IN_PRODUCTION 返工（**不回退状态**），驻场监造继续跟踪，**可多次录入、每次各产生一条 #13**。展示返工状态标记与 `rework_reason` | FF6 |

### 3.7 采购寻源

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD33 | 采购需求列表：Kafka `order.confirmed` → sourcing-svc **自动生成** sourcing_requests（订单与寻源单 1:1），HTMX 分页。**无手动发布入口** | S1-S2 |
| AD34 | 需求详情：产品明细 / **目标材质集合（`categories`，L1 材质 code 数组、去重）** / 数量 / **质量要求（`quality_standard`，**取自客户下单所选**，O1 / S2；展示为等级名称如"SGS"而非数字）** | S1, S2, O1 |
| AD35 | 报价收集查看：各供应商报价列表（价格/交货期/报价时间），由 sourcing-svc 在详情 `bids[]` 中按 `quote_amount` **数值升序**、并列按 `supplier_id ASC` 返回；金额字符串不得按字典序排序，SSR 不另设第二套排序口径 | S6 |
| AD36 | 报价截止倒计时展示。截止后**在同一次 leader 定时执行内**完成截止判定 + 评分排序 + 转 `UNDER_REVIEW`（**不留 `CLOSED` 中间态**），界面自动刷新；排序失败则保持 `OPEN` 由下次执行重试 | S7 |
| AD37 | 加权评分排序结果展示：**价格 65% + 交货期 35%**（无历史质量维度），含评分明细；**仅在有效报价 ≥ 3 家时展示排序与 Top 3** | S8 |
| AD38 | **Top 3 选定界面（高级管理，有效报价 ≥ 3 家）**：展示前三名供应商详情（报价 / 交期 / 评分）→ **直接选定**（`POST /api/v1/sourcing/{id}/select`，`RequireRole(senior_admin)`，`selection_source=top3`）。**Top 3 之外的供应商不可选、无"跳过 Top 3"入口**；**无审阅提交、无审批环节** | S11, S12 |
| AD39 | **有效报价 < 3 家（含 0 家）**：**不排序、无 Top 3**，界面展示已有报价供参考 + "从供应商名录指定"入口 → 名录数据源固定为 `GET /api/v1/sourcing/suppliers`（§9.4，SA；sourcing 本地副本、服务端强制 `status='active'`、分页返回 `supplier_id/supplier_name/status`），选定请求携 `selection_source=manual` → 直接生效；不得以 user-svc 名录或无状态的 stats 响应替代 | S9, S11, S12 |
| AD40 | 两种选定路径的界面由 `quote_count` 驱动互斥：≥3 家只渲染 Top 3 选择器，<3 家只渲染名录选择器；**均无审批、均直接生效** | S11, S12 |
| AD41 | 竞价状态跟踪（**4 状态**）：**进行中**（`OPEN`，接受报价）/ **待选定**（`UNDER_REVIEW`，**已截止**即进入——有效报价 <3 家时不排序也转入本状态，S9 / S13；等高级管理选定）/ **已选定**（`SUPPLIER_SELECTED`）/ **已中止**（`CANCELLED`）。采购需求单状态实时更新 | S14 |
| AD42 | 已中止竞价列表（`order.cancelled` 触发 S17），展示中止时间（`sourcing_requests.cancelled_at`，S1 / S17）、竞价单号（即 `sourcing_requests.id`，UUID 整串展示，不另设人类可读单号列，S1）与已报价供应商（**数据源登记：「已报价供应商」列逐行取详情端点 `GET /api/v1/sourcing/{id}` A/SA/S 视角 `bids[]` 的 `supplier_id` 去重集合（§9.4 详情行）；列表行本身只提供 `supplier_id` / `selected_at` 供阶段与中标方判定**）。**#33 标注按中止前阶段区分（阶段判定：列表行 `selected_at` 非 NULL = `SUPPLIER_SELECTED` 段，NULL = `OPEN` / `UNDER_REVIEW` 段）：`OPEN` / `UNDER_REVIEW` 段已报价供应商均为接收方；`SUPPLIER_SELECTED` 段仅原中标方接收（**原中标方 = S17 释放后留存的 `supplier_id`**，S14 / S17），其他已报价供应商不得标注“#33 已通知”，无报价 manual 中标者不属于本列表的“已报价供应商”列**（S17）。**MVP 不展示「中止原因」——sourcing 侧与订单侧均无取消原因列，S17 亦不记录原因** | S17 |
| AD74 | **角色分权**：销售与管理对寻源全流程**只有查看权**（无选定按钮、无发布入口）；仅高级管理见"选定供应商"操作（AD38-AD40）。选定后 sourcing-svc 经 Outbox 发布 `sourcing.supplier.selected` → order-svc 推进 SUPPLIER_SELECTED。**跨文档引用一律用事件名或需求编号（S16），不用方案 §七的事件编号（SE#）**（两套编号空间并存：方案 SE3 = 该事件，需求 S3 = 发布通知 #7） | S11, S16, U7 |

### 3.8 产品管理（管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD47 | 产品 CRUD（**SPU 粒度 = 材质 + 花色系列**）：名称 / 描述 / **分类（L1 材质单层下拉，固定 5 值）** / **花色 `pattern`** / **可选置顶 `featured`（首页推荐置顶，PR22）** + **SKU 行 inline 编辑（器型下拉 `plates` / `bowls` / `cups-mugs` / `serving` / `set`、尺寸 `size_label`、结构化规格 `specs`、参考价 `base_price`（必须 > 0）、起订量 `moq`；套装即 `set` 行，组成描述写 `specs.composition`，PR1）——`skus[]` 随创建 / 编辑请求全量覆盖（PR2），无独立 SKU 端点**。HTMX 表单提交 + partial 刷新列表。**编辑表单数据源为 `GET /api/v1/admin/products/{id}`（全状态，含草稿/下架，§9.2），列表为 `GET /api/v1/admin/products`** | PR1-PR3 |
| AD49 | 媒体管理：**仅图片上传**（RustFS 预签名直传 `product-media` / `promotion-media` bucket，两者均**公开读**，前端直接使用 product-svc 返回的完整公开 URL，不读取 env、不自行拼接）。上传限制见 FW13（图片 ≤10MB，jpeg/png/webp，**无视频 / 无 mp4 分支**），多文件拖拽上传 + 预览；`product-media` 分 `gallery` 与 `detail`：gallery 可多张、回流后只生成 card 图；detail 每 SPU 仅一张，源图须为 **2:5 且宽度 ≥1200**，回流后固定输出 **1200×3000 WebP**，比例不符或宽度不足即拒绝、不裁剪不补边；`promotion-media` 仅 gallery card。列表展示 card，详情编辑区单独展示并预览该唯一 detail 长图 | PR5-PR7, FW13-FW14 |
| AD50 | 产品搜索（管理端）：全文搜索 + 分类筛选（**L1 材质单层**），用于快速定位编辑目标（**数据源 `GET /api/v1/admin/products`，含草稿/在售/下架全状态，§9.2**） | PR8 |

### 3.9 客户管理（销售/管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD51 | 客户列表：搜索 + 筛选（**含待分配筛选 `sales_id=unassigned`——返回无绑定销售客户清单**，U8），HTMX 分页（`page` + `page_size`，默认 20 / 上限 100） | U16, U8, GC23 |
| AD52 | 客户详情：**仅基础信息**（sales_id / region / 注册时间等，来自 user-svc）+ 订单历史与订单状态统计（**由 gateway SSR 层聚合或前端按 `customer_id` 二次请求 `GET /api/v1/orders?customer_id=...`**——该参数口径见 OR11，仅 `sales` / `admin` / `senior_admin` 可用；`sales` 传非本人名下客户返回 403；**订单状态分布由 SSR 层对该客户逐状态调 `GET /api/v1/orders?customer_id={id}&status={S}&page_size=1` 读 `total` 聚合，分页 `total` 只是行数、给不了按状态分布，故须逐状态取数**） | U16, OR11, 方案 §2.1 |
| AD53 | 销售绑定/变更：**仅管理/高级管理**可为客户分配/更换销售（更新 user-svc 中的 sales_id；销售无权换绑，含本人名下客户，U17） | U17 |

### 3.10 供应商管理（管理/高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD54 | 供应商列表 + 编辑 + 禁用/启用（`RequireRole(admin, senior_admin)`；**无创建**——供应商公开自助注册，U2 / U20）：搜索 + 筛选（**含 `status=pending_review` 待审核筛选**），展示基础信息 + 能力标签 + **个体竞标成功率（供应商级）**（取自 `GET /api/v1/sourcing/suppliers/stats` 的 `items[]`，按 `supplier_id` 归并；`total_bids / wins` 只统计同一有效报价集合，无报价 manual 选定不计入；`pending_review` 不在 sourcing 副本；**stats 请求成功时，user-svc 列表中的任何供应商只要按 `supplier_id` 找不到 stats 行（含审核拒绝后、每日快照前及正常同步延迟），均按 `total_bids=0,wins=0,win_rate=0` 展示，不作为加载失败；只有 stats 请求本身失败才显示加载失败**）。**编辑表单可改字段白名单：姓名 / 国家 / 区域 / 语言**（邮箱、角色、口令、证书字段不可改，见 U19）；**禁用/启用按钮仅对 `active` / `disabled` 可用**——`pending_review` 行只显示"审核"操作（走 AD56），点击启用会得到 409 | U19, S21 |
| AD55 | 能力标签编辑（**管理员维护**，供应商不自助维护、创建时不采集）：品类下拉——数据源为 product-svc 材质列表（**仅 L1**，固定 5 值：骨瓷/瓷/炻器/陶/玻璃，分类已无 L2 层（PR3）；前端调 product-svc REST 拉取）；质量标准下拉——**固定 6 值可比较枚举**：NONE 常规品质(0) < SGS 第三方检验(1) < ISO9001(2) < CE 欧盟合规(3) < FDA 美国食品接触(4) < LFGB 德国食品接触(5)，必选。交互：同品类重复提交=更新（upsert 语义，`PUT /api/v1/admin/suppliers/{id}/tags`），删除按品类（`DELETE /api/v1/admin/suppliers/{id}/tags/{category}`），响应返回更新后全量标签列表直接重渲染 | U9, U15, S4-S5, PR3 |
| AD56 | **供应商注册审核（管理审核）**：待审核列表 `GET /api/v1/admin/suppliers?status=pending_review`（AD54 同页签）→ 详情（基础信息；**注册未采集能力标签**，标签在审核后由 AD55 维护）→ 通过 `POST /api/v1/admin/suppliers/{id}/approve`（204）/ 拒绝 `POST /api/v1/admin/suppliers/{id}/reject`（**`reason` 必填**，204）；非 `pending_review` 提交 → 409。**无创建表单**。**#31（新供应商待审核）进管理 / 高级管理 inbox，#32（审核结果）进供应商 inbox**（AD72 / N41）。**被拒供应商的恢复：** 拒绝后为 `disabled`，其邮箱不可再次自助注册；如需恢复，管理员在 AD54 列表对其点"启用"（`disabled → active`，U19）——此路径**不再经审核端点**，供应商会收到 #32（`result=approved`）得知可登录 | U19-U20, U22, N41 |

### 3.11 优惠券管理（管理/高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD57 | 优惠券模板 CRUD（`RequireRole(admin, senior_admin)`，由 **product-svc 优惠券模块**提供）：**只有单价折扣券一种**——名称 / 折扣率 / 适用品类（**L1 材质**）/ 限定条件（花色、最小订单数量、客户、区域）/ 有效期 / 配额 / **定时与行为触发规则字段（`schedule_type` / `schedule_at` / `trigger_type` / `target_scope` / `enabled`，AD58「规则查看」的编辑入口，PR12）**。**无满减券、无叠加规则**；**删除为软删**（`enabled=0`，已发放实例仍可核验核销，PR12）。HTMX 表单 + 列表 | PR12, PR20 |
| AD58 | 发放管理（**三种模式**）：① **定时**（节日 / 黑五，优惠券模块内 cron + Redis leader 选举；规则落模板扩展字段 `schedule_type` / `schedule_at` / `target_scope` / `enabled`（PR12），在 AD57 模板表单内编辑）② **行为触发**（消费 `order.completed` 按规则发放；规则落模板扩展字段 `trigger_type` / `target_scope` / `enabled`（PR14 ②），同在模板表单编辑）③ **手动**（本页：选择模板 → 选择目标客户/全量 → 生成 coupon_instances，可批量可定向；**"全量"由服务端调 user-svc `ListUserIDsByRole("customer")` 取 active 客户清单（PR14 ③），前端无需也不得本地枚举客户**）。①② 为后端自动，本页提供**规则查看**（= 模板列表中 `enabled=true` 且 `schedule_type!=none` 或 `trigger_type!=none` 的子集）与手动发放入口；发券成功发布 #26 | PR12, PR14, PR10 |
| AD59 | 发放统计：已发放/已使用/已过期数量（**已过期按 `status='expired'` 计数，PR10**；数据源 `GET /api/v1/admin/coupons/stats`）+ 核销记录（数据源 `GET /api/v1/admin/coupons/usages`，核销以 `coupon_usages.idempotency_key` UNIQUE 为权威判据；**核销列表只含当前有效核销，回滚删除的核销行由 PR11 审计留痕；统计查询参数与响应字段见 §9.2**） | PR11, PR14, PR18 |

### 3.12 用户管理（高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD63 | 员工账号管理（**全部端点——列表/详情/创建/编辑/禁用启用/重置口令——均 `RequireRole(senior_admin)` 门禁**）：创建时填写姓名（**必填**，≤128）、工号（employee_no，全局唯一，重复工号 409）、区域/国家（同注册页静态列表）、语言（**必填**）并分配角色（**4 个内部角色**：销售/驻场监造/管理/高级管理）；初始密码由创建者指定（**强度校验同 CL1：长度 10–128 且含字母+数字**），员工首登强制改密（见 AD1）；**重置口令入口**：调 `POST /api/v1/admin/employees/{id}/reset-password`（U18 / GC33），**页面不展示口令明文**（仅提示"已发送至该员工邮箱"），成功后该员工全部会话被吊销、需重新登录并改密 | U18, GC33, U7-U8 |
| AD64 | **供应商管理无账号创建入口**（供应商公开自助注册，U2 / U20）；**待审核列表 + 通过 / 拒绝操作见 AD56**。审核通过后由管理员在 AD55 维护能力标签（无标签供应商不进入寻源匹配，S4） | U19-U20, U9 |
| AD65 | 角色分配/变更：下拉仅 **4 个内部角色**（销售/驻场监造/管理/高级管理；客户与供应商**均由公开注册产生**（U2，供应商注册后待审核 U20），均不可在员工管理里分配），变更后立即生效——后端先吊销该员工全部会话再落库，强制重新登录 | U7 |

### 3.13 审计日志（高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD66 | 关键操作日志查询：gateway 代理 Elasticsearch 查询（仅 `logs-audit-*`），按时间范围/服务/用户/操作/资源筛选。**查询约束：参数白名单、时间范围（各自缺省不限、均缺省取最近 24h、跨度 > 90d 或 `time_from > time_to` 均返 400）、分页遵守 GC23（`page` / `page_size`，默认 20、上限 100，换算后 `from + size ≤ 10000`）、响应信封 `{total, page, page_size, items[]}`——唯一口径在 GW5**，前端需将超限及逆序区间参数拦在提交前（**`action` / `result` / `resource` 为精确匹配，取值见 L18 / L19 / L20**；2026-11-29 同步：原「`size ≤ 200`」与 GC23 冲突，已按 GW5 改正） | GW5, 方案 §13.12 |
| AD67 | 审计日志只读展示（不提供修改/删除），HTMX 分页；**响应条目字段以 `requirements.md` §一「审计日志汇总（实现约束）」为唯一源（`timestamp` / `service` / `user_id` / `action` / `resource` / `result` / `trace_id`，与 L12 / L17 / L18 / L19 / L20 / L26 同源）——本条只声明前端展示口径**：gateway 代理只透传这些字段，`resource` 原样展示、不解析（格式与占位口径见 L20），列表按 GC23 分页 | GW5 |

### 3.14 证书管理（管理/高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD68 | 证书列表：按用户查询，展示 cert_id / 用户邮箱 / 状态（active/revoked，前端将 active 映射为"有效"展示）/ 签发时间；吊销时间 MVP 不展示（U1 冗余字段不含，ca-svc RevokeCertificate 响应亦不返回）。HTMX 分页 + 搜索（搜索为后端 `q` 参数模糊匹配用户邮箱/姓名后重发请求，U21①；列表服务端分页、前端无全量数据，不做本地过滤）。**无补发按钮**——补发为用户自助操作（见 CL58）；管理员对问题证书的处置是吊销（AD69），用户见 cert_status=revoked 后自行补发。**列表数据源为 user-svc users 表冗余字段**；客户与供应商均有证书（两角色注册即签发，U2 / U4），4 个员工角色 cert 三字段为 NULL | U13, U21, CA2 |
| AD69 | 吊销证书 + 调试验签：管理员可吊销指定证书（附原因，仅对未来生效，历史已签章合同不受影响）；提供调试验签入口，输入 cert_id + document_hash + signature（可选 `verify_at`，历史签章 as-of 重验，CA9；缺省实时判定）调 ca-svc `VerifySignature` 验证（**四段递进判定**，MySQL 不可用时返回 `Unavailable` 而非 `valid=false`，前端需区分展示"服务不可用"与"验签不通过"） | U13, CA3-CA5 |

### 3.15 待人工处理（高级管理）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD75 | **Saga 补偿失败列表**：`saga_compensations.status=FAILED`（指数退避 1s→30s、最多 10 次耗尽）的条目，展示订单号 / 补偿动作 / 失败原因 / 重试次数，支持人工重放；`refund_after_cancel` / `refund_after_completed` 行另展示 `payment_biz_no` 以便定位支付单。端点：`GET /api/v1/admin/ops/saga-compensations` + `POST /api/v1/admin/ops/saga-compensations/{id}/replay` | OR13, OR20 |
| AD76 | **支付重开超限列表**：同一 `{order_id}-{payment_type}` 已受理（`payment_no` 非空）支付单累计达 **5** 张（`FailedPrecondition` + `payment_reopen_exhausted_total` 递增）的订单，须人工介入处理。端点：`GET /api/v1/admin/ops/payment-reopen-exhausted` | PAY17, OR20 |
| AD77 | **死信重放（两类）**：发布侧 `outbox_dead_letter` 表条目（`delivery_attempts` 达 10，**库表死信、非 Kafka DLQ topic**）+ 发布侧指标 `outbox_dead_letter_total{topic,event_type}`；消费侧 `consumer_dead_letter`（GC16 / OB7；notify-svc 为 MongoDB 集合，N37）+ 消费侧指标 `kafka_dlq_total{consumer_group,topic}`（**该指标不表示 Kafka DLQ topic 投递**——本项目无 DLQ topic、死信一律落库表 OB5 / OB7；按 GC52 原义计「消费端重试耗尽、写入 `consumer_dead_letter`」的次数，MySQL 侧由 `pkg/outbox` 的 `Process` 在 `consumer_dead_letter` 落盘成功后递增；notify-svc 的 MongoDB 等效实现复用 `pkg/outbox.NewConsumerMetrics`、在消费死信集合落盘成功后同款递增（GC52）、**应设告警**）——展示事件类型 / payload / 失败原因，支持人工重放。端点：`GET /api/v1/admin/ops/{service}/dead-letters` + `POST /api/v1/admin/ops/{service}/dead-letters/{id}/replay`（**order-svc / user-svc / sourcing-svc / product-svc / notify-svc 五个服务各一份**，页面按服务维度分别拉取；**`{service}` 取所选服务名，白名单与非法值口径见 §九 通用约定 ⑥**）；**`replayable=true` 的 #16 过期附件重放按 N20 降级为无附件邮件，响应 `degraded=true` 时前端提示「已无附件重放」而非报错**；`SHIPPED` 滞留订单列表与"标记完结"另用 `GET /api/v1/admin/ops/stuck-orders` + `POST /api/v1/admin/ops/stuck-orders/{id}/finish`；**端点响应字段清单见 OR20 ①（saga）/ ②（支付重开超限）/ ③（卡单滞留）/ ④（死信列表与重放，MySQL 两类 + notify-svc MongoDB 集合的归一字段名）** | EV7, EV8, OR20 |

### 3.16 通知中心（全部内部角色）

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| AD70 | Header 铃铛图标 + 未读数量角标（**30–60s 轮询 `unread-count`**，FW25），点击展开通知下拉列表（最近 20 条，§9.5 `limit` 参数）。SSR 初始渲染 + **WS 实时推送仅 5 条**（内部角色涉及 #1（销售，经询盘组件）/ #10（销售）/ #22（高级管理）；**Header 组件为 sales / senior_admin 建立 WS 连接**（`/ws/chat`，FW16 / N5 / N44）以接收通知帧） | N13-N15, N22-N25 |
| AD71 | 通知列表页：全部通知**游标分页**展示（标题/内容/时间/已读状态），HTMX「加载更多」（FW26，不用页码、不用 `skip`）。单条 / 全部标记已读，支持按类型/时间筛选（§9.5 `type` / `created_from` / `created_to` 参数）。**TTL 180 天**，超期消息由 MongoDB 自动清理，前端不做归档 | N32-N36 |
| AD72 | **通知角色路由**（与方案 §七 19 条矩阵一致）：**销售** #1/#4/#6/#10/#12/#13/#17/#19/#30；**驻场监造** #11/#17（`inspector_id` 未指派则不推送该类）；**高级管理** #22（角色组 `target_roles=["senior_admin"]`，N21 解析）；**管理 / 高级管理** #31（供应商注册待审核，inbox；`target_user_ids` = 解析后的**全部 admin + senior_admin**，N41 / U20）；**供应商** #7/#8/#10/#11/#17/#19/#30/#32/#33；**客户** #1/#16/#17/#19/#25/#26/#30。**通道分层：WS 实时仅 #1/#8/#10/#22/#33（#31 / #32 为仅 inbox，不新增 WS 帧类型，N23）；邮件仅 #7/#16/#17/#25/#26/#30（#16 含提单附件）；其余 8 条仅 inbox（含 #31 / #32）**，均靠 30–60s 轮询送达 | N13-N15, N19, N21, N23 |

---

## 四、供应商 Web Portal — 功能优先

`web/supplier/` + `gateway/internal/webrender/`。供应商账号为**公开自助注册**（与客户同一注册流程：邮箱 OTP / 密码 / 姓名 / 国家区域 / 语言 / RSA 密钥对，U2 / CL1），**注册后进入待审核态，审核通过后方可登录**（U20 / AD56），与客户共用同一套登录 / 改密流程。**注册即签发 CA 证书**（流程一致，U4），但**供应商不参与合同签章**（方案 §5.2），Portal 无补发入口、**无能力标签维护页面**（标签由管理员在 §3.10 维护）。仅查看与自己相关的数据（`supplier_id` 过滤）。**后期可迁移 Flutter**（方案 §八 Flutter 备注，FW21 零后端改动）。

### 页面总览

| 页面 | 页面路径（GW12 / §9.6 页面表） | 核心调用服务 | 关联后端需求 |
|------|-------------------|------------|-------------------|
| 登录 / 改密 / 姓名 | `/login`（登录）；`/api/v1/users/me`（改密 / 姓名） | user-svc | U5-U6, U16, U20, U23 |
| Dashboard | `/supplier` | sourcing-svc, order-svc | S6, S16, FF1-FF9, GW7 |
| 竞价单 | `/api/v1/sourcing`（供应商视角列表）、`/api/v1/sourcing/{id}`（详情） | sourcing-svc | S3-S4, S6-S7 |
| 竞价记录 | `/api/v1/sourcing/bids` | sourcing-svc | S6, S14-S16 |
| 采购单 | `/api/v1/orders`（供应商视角列表）、`/api/v1/orders/{id}`（详情） | order-svc | FF1-FF2, FF7-FF8, OR11 |
| 消息 | `/api/v1/notifications` | notify-svc | N6, N12-N15, N23, N32-N36 |

**注册相关页面：** 注册入口、待审核提示页与「审核中」403 登录处理见 SP1（角色固定为供应商）；注册与注册成功 / 待审核提示为同一页面路径 `/register` 的两个视图。

---

### 4.1 登录与账号

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP1 | **登录（公开自助注册 + 待审核）**：供应商账号由供应商本人在 Portal 注册页**自助注册**（复用 CL1 同一套注册流程与表单、角色固定 supplier，U2 / U20），注册成功页展示「已提交，待管理员审核，审核通过后即可登录」提示，**不进登录态**。邮箱+密码登录 → JWT（`role=supplier`）；**凭证正确但 `status=pending_review` → 后端 403 "supplier account is under review, please wait for admin approval before signing in"，前端原样展示**，不判为密码错误、不触发 CL64 输错锁定提示（U20）；`status='disabled'`（审核拒绝终态）按 U5 状态拒绝口径展示。**无首登强制改密**——自助注册即自设密码，`must_change_password` 仅适用管理员创建的员工账号（U2 / U20 / AD1） | U2, U5, U20 |
| SP2 | 自主改密（无首登强制改密——自助注册即自设密码，见 SP1）。改密成功后后端吊销全部会话（含当前会话），前端跳转登录页重新登录；同页提供**姓名修改入口**（仅本人，CL61 同款，调 `PUT /api/v1/users/me/name`）。**无证书补发入口**——供应商不参与合同签章（方案 §5.2），MVP 不提供补发（后端端点对 customer / supplier 同口径，U21 ③）；审核结果以 inbox #32 告知（AD72） | U6, U16, U20, N41 |
| SP3 | JWT 含 `role=supplier`（claims 全集见方案 §13.5：`sub` / `role` / `region_id` / `token_type` / `iat` / `exp` / `iss` / `aud`（**无 `jti` / `nbf`**，GC34 / J12））；supplier_id ≡ 供应商账号自身的 user_id，**JWT 不加 supplier_id 字段**，后端按用户 ID 过滤所有数据查询（身份取自服务端验签后的 claims，非 `X-User-*` 头，M4） | U6-U7, GW1, M4 |

### 4.2 Dashboard

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP4 | 待报价数：sourcing-svc REST 查询（`GET /api/v1/sourcing?status=OPEN&bid_submitted=false` 的 `total`，服务端按邀约快照过滤，§9.4） | S6, S14 |
| SP5 | 中标数：sourcing-svc REST 查询 `GET /api/v1/sourcing?status=SUPPLIER_SELECTED&win=true` 的 `total`（§9.4 列表行；以 `sourcing_requests.supplier_id=本人` 判定，**含无报价 manual 中标**）。`win=true` 必须携带，不得只按 `status=SUPPLIER_SELECTED` 计数，否则会把他人中标的受邀竞价计入；历史报价端点 `GET /api/v1/sourcing/bids` 不再作为中标数来源（S23） | S11, S16, S23 |
| SP6 | 进行中订单数：order-svc REST 查询（按 `supplier_id` 过滤，IN_PRODUCTION~SHIPPED——**有意只统计进入生产后**；OR11 供应商可见范围为 `SUPPLIER_SELECTED` 及之后，两者口径不同、非缺陷） | FF1-FF9, EV2 |
| SP7 | Gateway SSR 渲染时 errgroup 并行调 sourcing-svc + order-svc（**REST**），两组调用共享 GW9 / GC43 的 `UPSTREAM_TIMEOUT` 页面整体预算并传播入口取消；单服务连接失败或超时按 GW8 显示“—”，不阻塞另一服务卡片或拖垮页面 | GW7 |

### 4.3 竞价单

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP8 | 待报价采购需求列表（**数据源为 `GET /api/v1/sourcing?status=OPEN&bid_submitted=false`，服务端按 `sourcing_invitations` 邀约快照过滤出与本供应商相关的寻源单**，S1 / §9.4；不在邀约快照内的寻源单不可见）。**#7（采购需求已发布）走 inbox + 邮件、不走 WS**（通道矩阵见 SP21），HTMX 分页 | S3-S4, N14 |
| SP9 | 采购需求详情（数据源：`GET /api/v1/sourcing/{id}` 的供应商视角，§9.4 按 `role=supplier` 裁剪响应）：**目标材质（`categories`，L1 材质 code 数组，可多个）** / **数量与规格（取自 `items[]` 明细快照：逐条 `product_name` / `spec` / `qty`，S1 / S2）** / 质量要求（`quality_standard` 6 值枚举，**取自客户下单所选**（O1 / S2）；**它是"能否收到本需求"的准入门槛**——供应商在相关材质行上的最低质量等级须 ≥ 本值，S4 ③） / 报价截止时间（`deadline`）。**无「交货期要求」字段**；自身报价固定包装为 `bid`（无报价时 `bid=null`，对象字段 = S6 的 `sourcing_id/quote_amount/quote_lead_days/created_at/updated_at`），供 SP11 修改表单回显 | S1, S2, S4, S6 |
| SP10 | 报价表单：价格 + 交货期（天数），提交后 sourcing-svc 记录 bid。**金额口径同 FW23** | S6, FW23 |
| SP11 | 仅 `OPEN` 且未过 `deadline` 时可提交或修改报价（覆盖之前报价）；`CANCELLED` / `UNDER_REVIEW` / `SUPPLIER_SELECTED` 或已过截止均不可修改，UI 显示截止倒计时并对非 `OPEN` 单禁用表单。**排序失败时竞价停在 `OPEN`，但 `deadline` 已过仍不重开窗口**（S6 / S7） | S6-S7, S14 |
| SP12 | **报价即将截止提醒（#8，WS 实时推送）**：待报价列表按 notification 帧的 `type="#8"` + `ref_id`（N44，值即 `sourcing_id`）定位并高亮该条目，不解析自由文案 `body`，也不以最新 inbox 猜测目标。**无"报价已截止"通知** | S7, N13, N23, N44 |

### 4.4 竞价记录

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP13 | 历史报价列表（参与的所有竞价），HTMX 分页（**端点 `GET /api/v1/sourcing/bids`；分页 / 排序 / 字段口径见 S23**）。展示**竞价 4 状态**（进行中 `OPEN` / 待选定 `UNDER_REVIEW` / 已选定 `SUPPLIER_SELECTED` / 已中止 `CANCELLED`）+ 是否中标（`win`；**最近修改在前**） | S6, S14-S16, **S23** |
| SP14 | 竞价结果记录（数据源 `GET /api/v1/sourcing?status=SUPPLIER_SELECTED`，§9.4）：中标记录显示选定时间 `selected_at` + 采购单入口（SP15）；未中标的受邀记录仅显示选定时间与「未中标」标记。**manual 非受邀中标者按当前 `supplier_id=本人` 获得列表与详情只读权限，#10 回链不得再因不在邀约快照而 403；#10 走 WS 实时**（S11 / S16 / N13） | S11, S16, N13 |

### 4.5 采购单

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP15 | 已中标采购单列表（按 supplier_id 过滤，order-svc REST），HTMX 分页；**供应商视角金额一律不展示（商业边界，OR11）：`role=supplier` 查询订单列表 / 订单详情 / `GET /api/v1/orders/{id}/payments/latest` 的响应已由后端剔除 `original_price` / `coupon_amount` / `total_amount` 与支付单金额（定金 / 尾款）及客户身份字段（`customer_id` / `customer_name`）与 `sales_id`（OR11），页面不设金额占位、不显示「实付 / 订单金额」字样**；供应商可见的是产品名 / 规格 / 数量 / 交期（`supplier_lead_days`，SP16）与订单状态 | FF1, OR11 |
| SP16 | 采购单详情：产品明细（名称 / 规格 / 数量）/ **交期（`orders.supplier_lead_days`，中标报价交期；manual 指定且无报价时显示"—"）** / 排产要求（取自生产进度记录（FF2 工序备注），无独立字段——orders 无备注列，O1） | FF1, EV2 |
| SP17 | 生产进度查看（驻场监造更新的 fulfillment_progress 记录，**只读**） | FF2 |
| SP19 | **出运信息 + 提单/出货通知查看**（船名/航次/柜号/ETD + 电子提单下载链接，**#17（订单已出运）走 inbox + 邮件**）。**`order-media` 为私有 bucket，下载链接为 1h 预签名 GET，过期须回本页重签**（按对象申请：`GET /api/v1/orders/{id}/media/download?object_key=...`，§9.3）；**下载权限：供应商仅可下载提单（`purpose=bl`），质检报告（`purpose=qc_report`）对其不可见（§9.3 按登记的 `purpose` 二次校验），越权返回 404（登记行缺失 / 非本订单）或 403（用途不符，§9.3）** | FF7-FF8, FW14, GC29, N19 |

### 4.6 消息

| # | 需求 | 关联后端需求 |
|---|------|-------------|
| SP20 | WebSocket 连接（JWT 含 role=supplier，`/ws/chat?token=...`），notify-svc 按 `role=supplier` 区分路由；竞价类事件（#8 / #10 / #33）按 `target_user_ids` 过滤，**notify-svc 不反向查询** | N6, N18 |
| SP21 | 接收通知（**9 条**，与 AD72 供应商行一致）：**#7**（采购需求已发布）/ **#8**（报价即将截止）/ **#10**（供应商已选定）/ **#11**（生产单已下发）/ **#17**（订单已出运）/ **#19**（订单完成）/ **#30**（订单已取消）/ **#32（审核结果，SP2 / AD72）** / **#33**（竞价中止）。**通道分层：WS 实时仅 #8/#10/#33**，**邮件仅 #7/#17/#30**（**#16 提单邮件只发客户**，供应商从 SP19 下载），**其余 3 条（#11 / #19 / #32）仅 inbox + 30–60s 轮询**（FW25） | N12-N15, N23, N25, N41 |
| SP22 | 消息列表：inbox 按时间倒序、**游标分页**（FW26），已读/未读状态 + 单条 / 全部已读。**只读展示，不发送回复**。**TTL 180 天** | N32-N36, N26 |

---

*文档结束。*
