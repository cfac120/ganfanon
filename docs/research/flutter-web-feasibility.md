# Flutter Web 替代 HTMX+Alpine.js+Tailwind 三端可行性评估

*Generated: 2026-11-23 | 证据源：本仓库需求/方案文档 + 28 条外部来源 | Confidence: 功能覆盖 High / 平台能力 High / 业务影响推断 Medium*

> 评估问题：MVP 三个 Web 端（客户 Web / 管理后台 / 供应商 Portal）若不采用 HTMX+Alpine.js+Tailwind CSS，直接采用 Flutter Web，能否满足全部功能需求？不计编码工程量，实现难度多大？
>
> 权威源口径：以 `docs/superpowers/requirements.md` + `requirements-frontend.md` 为准（CLAUDE.md 纪律）；`ganfanon.md` v4.6 仅作方案背景。本报告不修改任何需求编号，仅做分析。

---

## Executive Summary

1. **功能性需求：全部可满足。** 逐条核对 CL/AD/SP 三端页面行为与数据流，没有任何一条是 Flutter Web 在平台能力上做不到的——RSA 密钥生成/PoP/签章、浏览器 PDF、WebSocket 双路补投、预签名直传、localStorage 询价车与幂等键、十进制金额估算、游标分页、轮询红点，均有成熟 Dart 生态或浏览器 API interop 路径。
2. **但"满足需求文档"须分两类看。** FW1–FW9、GC55/GW9、GC49/GW15、FE5/FE6 等约 20+ 条把 HTMX/SSR/Alpine/jsPDF **写成了规范本身**。换 Flutter 不是"实现难度"问题，而是**必须先修订这些口径**，否则字面上即违规。这是一次跨主文件 + 前端文档 + 方案文档的治理修订（须过 doclint 与编号纪律）。
3. **后端改动面近零——架构本来就为 Flutter 预留了。** GC21/FE5/FW21 明文"gateway 对 Web 返回 HTML、对 Flutter 返回 JSON，服务层零适配"；方案 §八 已规划二期 Flutter（admin+supplier）。唯一实质补口：`/api/v1/dashboard` 需补 JSON 形态（gRPC 聚合编排复用）。收银台、供应商 Dashboard 的数据端点已齐全。
4. **实现难度（不计工程量）：总体中等，难点不在写界面。** 真正的难度集中在：① 浏览器原生能力退化（SEO/密码管理器自动填充/Ctrl+F/文本选择/无障碍）——客户 Web 的实质产品代价；② 首屏体积（CanvasKit WASM ~1.5MB 起，整站实测 4MB 级传输）；③ 安全/CSP 口径变更（新增 `'wasm-unsafe-eval'` 登记项 + CanvasKit 与 Noto 字体两处自托管）；④ 私钥模型必须走 Web Crypto interop 保持 `extractable=false`（不可用纯 Dart 密码库替代）。
5. **分端结论：管理后台 + 供应商 Portal 难度低–中、非常合适；客户 Web 难度中–高，代价集中在 SEO/首屏/浏览器集成。** 这与方案 §八 原设计（Flutter 先做 admin+supplier、客户 Web 保留 SSR）一致。

---

## 1. 评估基准：三端需求盘点

| 端 | 页面族 | 形态定位 | 关键浏览器交互 |
|---|---|---|---|
| 客户 Web（`web/client/`） | 注册/登录/账号安全、首页、产品列表/详情、在线询盘、询价车、确认订单、合同签章、收银台、我的订单/详情、消息中心（CL1–CL68） | **完整产品形态**，含匿名浏览（CL12 默认区域价） | Web Crypto RSA-2048 + PoP + IndexedDB 私钥（CL2/CL58）、签章（CL37）、jsPDF 合同 PDF（CL39）、WS 聊天 + 双路补投（FW16–19/CL21）、询价车 localStorage + 幂等键（CL22/FW24/CL30）、收银台轮询（CL34） |
| 管理后台（`web/admin/`） | Dashboard、询盘会话+发券、订单管理、进度/质检、采购寻源、产品 CRUD+媒体、客户/供应商管理、优惠券、用户管理、审计日志、证书管理、待人工处理、通知中心（AD1–AD77） | **功能优先**，全登录态、6 角色 RBAC | 提单 jsPDF 生成 + 预签名直传（AD21）、质检报告多文件上传（AD30）、Dashboard gRPC 聚合（GW6/AD8）、审计 ES 代理（GW5） |
| 供应商 Portal（`web/supplier/`） | 注册/待审核、登录/改密/姓名、Dashboard、竞价单、竞价记录、采购单、消息（SP1–SP22） | **功能优先**，登录态、金额裁剪（OR11） | WS 通知 #8/#10/#33（SP20/SP21）、报价表单、提单下载（SP19，只下载不生成） |

**需求的两类性质（本报告的核心区分）：**

- **功能性需求**（CL/AD/SP 的页面行为、数据流、错误分支、幂等/补投逻辑）：与渲染技术无关，Flutter 可逐条实现。
- **栈绑定架构约束**（FW/GC/GW/FE 中把 HTMX/SSR/Alpine/vendor 四件套写成规范的条目）：换栈即须修订，属治理成本而非技术难度。

---

## 2. 功能覆盖逐项核对

| 能力 | 需求编号 | 现栈实现 | Flutter Web 实现路径 | 平台阻碍 | 难度 |
|---|---|---|---|---|---|
| RSA-2048 密钥对 + PoP + 私钥永不出浏览器 | CL2/CL58/GC50 | Web Crypto + IndexedDB（`extractable=false`） | `package:web` 的 `SubtleCrypto` js interop：`generateKey(extractable:false)` → `CryptoKey` 经结构化克隆直接存 IndexedDB（无需导出） | 无（模型完整保持） | 中低 |
| 合同签章 RSASSA-PKCS1-v1_5 + SHA-256 | CL37/CT3 | `crypto.subtle.sign` | 同上 `SubtleCrypto.sign`，签名输入 = 服务端 `document_hash` | 无 | 低 |
| 浏览器端 PDF（合同 / 提单） | CL39/AD21/CT11 | jsPDF | `pdf`（纯 Dart 生成）+ `printing`；下载经 blob anchor interop；提单 `Uint8List` → http PUT 预签名 | 无（jsPDF 可完全替代） | 低–中 |
| WS 聊天 + 心跳 + 重连补投 + seq 跳号自愈 | FW16–19/CL21/CL65/N24 | 手写 JS | `web_socket_channel`（浏览器 WebSocket）；补投/缓存/按序回放全部 Dart 状态机 | 无（逻辑复杂但平台无阻碍） | 中 |
| 预签名直传 + 并发≤5 排队 + HeadObject 复核错误 | FW14/GC29/GC29a/AD30 | 手写 JS + FileReader | `http`/`dio` PUT + `file_picker`；RustFS CORS 本就要配（FW4）；缩略图 `image` 包 | 无 | 低 |
| 询价车 localStorage + 幂等键生命周期 | CL22/CL30/FW24 | Alpine store + localStorage | `shared_preferences`（web 即 localStorage）或 interop；UUID 复用逻辑 Dart | 无 | 低 |
| 金额十进制字符串 + 客户端估算 | FW23/GC26/CL23/CL24 | JS 字符串格式化 | **必须用 `decimal` 包**（Dart `double` 是 IEEE 浮点，违反 GC26）；禁乘除 100 | 无 | 低 |
| 内容协商 JSON 分支 | GC21/FE5/FW21 | gateway 按 Accept/HX-Request 分流 | **后端已预留 Flutter JSON 通道** | 无 | 零 |
| 管理 Dashboard 聚合 | GW6/AD8/§9.6 | gateway SSR + gRPC errgroup | `/api/v1/dashboard` 补 JSON 形态（5 个 `Get*Stats` 是 gRPC，前端不可直调，聚合必须留在 gateway）；部分降级前端 `Future.wait` 逐卡处理 | 需补端点 JSON 输出 | 低 |
| 收银台 | CL32c/CL34/OR19 | gateway SSR 扮演第三方支付页 | Flutter 直接调 order-svc `GET /api/v1/payments/{payment_no}`（JSON 含 `pay_token`/`order_id`/`expire_at`）+ confirm/cancel REST + Dart Timer 轮询 | 数据端点齐全，仅渲染位置变更 | 低 |
| 供应商 Dashboard | GW7/SP4–SP7 | gateway SSR errgroup REST | SP4/5/6 已写明各自 REST 查询，Flutter 前端并行调即可（SSR 聚合只是优化） | 无 | 零 |
| 富文本产品描述 / 纯文本聊天 / 选品卡片 | FW20/GC38 | bluemonday 服务端过滤 + textContent | 服务端过滤不变；`flutter_html` 渲染已消毒 HTML；canvas 渲染**天然不执行注入脚本**，XSS 面反而更小；卡片 = widget 模板 | 无 | 低 |
| 静态国家/区域/语言表（第二事实源） | CL1a/CL63/LO1 | 前端静态列表 | Dart 常量副本，与 `pkg/locale` 同步纪律不变 | 无 | 低 |
| 13 语言（含 ar RTL / bn / hi） | CL1a | HTML lang | Flutter RTL 支持成熟；`intl` ARB；**字体回退需自托管**（见 §5F） | 字体 CDN 默认依赖 | 低–中 |
| 错误 envelope / 401 refresh / 429 文案原样展示 | FW10/FW8/CL64/SP1/FE7 | HTMX 全局拦截 | Dio interceptor + 统一错误 widget | 无 | 低 |
| 游标分页 / 未读红点轮询 | FW25/FW26/FE3/FE4 | HTMX 加载更多 | 不透明 cursor 原样回传 + Dart Timer 30–60s | 无 | 低 |
| 审计日志查询 / 死信重放 / 证书管理 | AD66/AD77/AD68 | gateway ES 代理 REST | JSON 端点已存在，纯表格/表单 UI | 无 | 低 |
| URL 路由 / 单域名路径前缀 | FW4 | hx-boost | `go_router` + `<base href="/admin/">`；三 app 或单 app 分路由 | 无 | 低 |

**结论：功能性需求 100% 可覆盖，无平台级阻断。**

---

## 3. 后端改动面：近零（设计已预留）

- **GC21/FE5/FW21** 明文：三端共用 `/api/v1/`，gateway 对 Web 返回 HTML、对 Flutter 返回 JSON，**服务层零适配**；方案 §八 Flutter 备注承诺"后期 Flutter 客户端（管理后台+供应商端）零后端改动"。换 Flutter 不是推翻架构，而是**把二期提前并扩大到客户 Web + 用 Flutter Web 取代 SSR**。
- **唯一实质补口**：`GET /api/v1/dashboard`（§9.6，现 SSR + gRPC 聚合）需补 JSON 输出形态。GW6 的 errgroup 编排、5 个 `Get*Stats` 透传验签、部分降级逻辑全部复用，改动仅在响应序列化层。
- **收银台**：`GET /api/v1/cashier/{payment_no}` 是 gateway SSR 页，但其数据源 `GET /api/v1/payments/{payment_no}`（OR19，§9.3）本就是 JSON REST，confirm/cancel 亦在 order-svc REST——Flutter 绕开 SSR 页直接取数即可，**无需新端点**。
- **供应商 Dashboard**：GW7 的 SSR errgroup 只是首屏优化，SP4/SP5/SP6 已登记各自 REST 查询，前端并行调即可。
- **GC55 SSR 凭据通道整体废弃**：该 cookie 机制（gateway 拦截登录/刷新补发 HttpOnly cookie，供 SSR 首屏取数）存在的唯一理由是"硬刷新时浏览器不携带 Authorization、refresh token 又在 localStorage"（FE12）。Flutter SPA 无 SSR 首屏，所有请求从内存取 access token 带 `Authorization`（与 FW7 HTMX partial 请求同款），**GC55/GW9 补偿流/FW6 的 SSR 重建分支全部失去存在前提**。`/users/me`（FE12）仍需要（claims 不含姓名/邮箱/must_change_password）。
- **安全模型无回归**：access 内存 + refresh localStorage 本就是 HTMX 请求的模型（FW6/FW7）；Flutter 同款。私钥 `extractable=false` 经 interop 保持（§5C）。

---

## 4. 必须修订的架构口径（治理成本清单）

换 Flutter 须先修订以下条目（否则 doclint 与验收基线冲突）：

| 范围 | 条目 | 修订方向 |
|---|---|---|
| 前端技术栈边界 | FW1（vendor 四件套/零构建/无 npm/禁 CDN）、FW2（HTMX/Alpine 分工）、FW3（手写 JS 五类）、FW5（SSR 首屏 + hx-boost） | 改为 Flutter 产物清单 + 构建链口径；手写 JS 五类 → Dart + interop（实际上 Flutter 可消除手写 JS） |
| 认证与 Token | FW6（SSR cookie 补偿流）、FW7（hx-headers）、FW8（HTMX 401 拦截） | 保留 access 内存/refresh localStorage 核心；删除 SSR 重建分支；拦截器改 Dio |
| 跨端一致性 | FW21（Flutter 二期备注）、GC21、FE5（内容协商 HTML 分支） | Flutter 提前为 MVP；HTML 分支失去消费方（保留备用或封存） |
| SSR 凭据通道 | **GC55 + GW9 + FE12 的 SSR 理由子句** | 整条废弃（编号封存留号）；/users/me 保留 |
| Gateway 渲染体系 | GW10–GW14（embed 模板/base 布局/HX-Request partial/三端模板/webrender 隔离） | 改为 embed Flutter build 产物或独立静态服务；GC40 Ingress 3 条不变（仍经 gateway serving） |
| CSP | **GC49/GW15**：`script-src 'self' 'unsafe-inline'`、禁 `'unsafe-eval'` | **新增登记接受项 `'wasm-unsafe-eval'`**（WASM 编译必需，Chrome 强制）；须与 localStorage refresh token 组合评估（GW15 纪律）；CanvasKit 与 Noto 字体自托管（两处禁 CDN 冲突，§5C/F） |
| 静态资源 | FE6（vendor 四件套 embed） | 改 Flutter 产物（main.dart.js / canvaskit/ / assets/ / 字体） |
| 页面级 SSR 字样 | CL7/CL8/CL13/CL31/CL32c/CL36/CL41/CL43/CL54、AD18/AD21（jsPDF）、SP7 等 ~30+ 处 | "SSR 渲染"→"客户端渲染（JSON 取数）"；jsPDF → pdf 包 |
| 方案文档 | ganfanon.md §1.3 前端策略、§八 Flutter 备注、§13.16 | 同步（粒度差异不动方案，但技术栈选型属口径变更须同步） |

**编号纪律**：缺号封存不复用、删除留号标注原因、doclint 退出码 0、H 段交叉不变量——这是一次正式治理修订，不是随手改字。

---

## 5. 真正的技术难点分级（不计编码工程量）

### A. 浏览器原生能力退化 —— 客户 Web 的实质代价（难度：高，属产品/体验层面）

Flutter Web 用 canvas 渲染而非语义 DOM，以下能力退化是**平台模型决定的，不是编码能解决的**：

- **SEO**：canvas 内容对爬虫不可见（[leancode](https://leancode.co/glossary/flutter-and-seo)、[suica.dev](https://suica.dev/en/blogs/flutter-web-is-a-bad-idea)）。**需求文档无 SEO 条目**（已全文核查），但客户 Web 存在匿名浏览（CL12 未登录按 DEFAULT_REGION_ID 计价），公开商品目录的搜索引擎获客是外贸 B2B 常见渠道——**这是业务决策，不是技术阻断**。若 SEO 重要，客户 Web 不应换 Flutter（或另做 SSR 营销页）。
- **密码管理器 / 自动填充**：Flutter Web 上是**开放缺陷**——[flutter#174773](https://github.com/flutter/flutter/issues/174773)（password manager autofill does not work on web）、[flutter#185327](https://github.com/flutter/flutter/issues/185327)、[1Password 社区确认扩展无法填充](https://www.1password.community/1password-at-home-31/browser-extension-not-filling-into-flutter-web-app-13223)。`AutofillGroup`+`autofillHints` 在 web 上仍不可靠。三端都有登录/注册/改密页，体验受损。
- **Ctrl+F 页内查找**：canvas 渲染无原生支持；管理端密集表格/审计日志/死信列表是高频查找场景。
- **文本选择与复制**：`SelectionArea` 可补但非原生体验；跨 widget 选择、右键菜单、浏览器缩放习惯均有差异。
- **无障碍**：走 Flutter semantics 树而非真 DOM，屏幕阅读器体验弱于语义 HTML。

> 这些对**内部/B2B 登录态端**（admin/supplier）是可接受的摩擦；对**公开客户 Web** 是实质性产品代价。

### B. 首屏体积与弱网体验（难度：中）

- **HTML renderer 已删除**：`--web-renderer` flag 在 3.29 移除、代码在 3.32 删除（[flutter#145954](https://github.com/flutter/flutter/issues/145954)），只剩 CanvasKit/Skwasm，**没有轻量 DOM 渲染选项**。
- CanvasKit WASM ~1.5MB 起（[官方加载优化博客](https://flutter.dev/blog/best-practices-for-optimizing-flutter-web-loading-speed)）；实测整站加载传输量 4MB 级（[zenn 基准](https://zenn.dev/amam96/articles/flutter-web-canvaskit-vs-skwasm)、[2026 渲染器对比](https://sagnikbhattacharya.com/blog/flutter-web-skwasm-vs-canvaskit)）。
- gzip/brotli + 自托管 + 延迟加载可缓解，但首次访问秒级等待不可避免。内部端可接受；客户 Web 转化敏感。

### C. 安全模型保持与 CSP 口径变更（难度：中低——技术简单，治理严肃）

- **CSP 必须新增 `'wasm-unsafe-eval'`**：CanvasKit/Skwasm 均依赖 WASM，Chrome 在存在 script-src CSP 时强制该 directive（[MDN](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Content-Security-Policy/script-src)、[flutter#86553](https://github.com/flutter/flutter/issues/86553)、[flutter#127658](https://github.com/flutter/flutter/issues/127658)、[jxstxn 实践](https://jxstxn.dev/elevate-your-flutter-web-hosting-with-dartfrog)）。它比 `'unsafe-eval'` 窄（只放行 WASM 编译、不放行 JS eval），但仍是 GW15 口径基线变更，须与 localStorage refresh token 组合评估。`--csp` 构建 flag 可消除 dart2js 动态代码生成，但不消除 WASM 需求。个别历史版本曾需 `'unsafe-eval'`（#127658），以实际构建验证为准。
- **两处禁 CDN 冲突（FW1）**：
  1. CanvasKit 默认从 gstatic 拉取 → 必须 `--dart-define=FLUTTER_WEB_CANVASKIT_URL=/static/canvaskit/` 自托管（[hey.com 实践](https://world.hey.com/kuan/flutter-web-to-not-download-stuff-from-external-host-897fcd20)）。
  2. **字体回退默认从 fonts.gstatic.com 下载 Noto**（[flutter#123601](https://github.com/flutter/flutter/issues/123601)、[flutter#143074](https://github.com/flutter/flutter/issues/143074)）→ 必须设 `fontFallbackBaseUrl` 指向自托管目录（[官方 initialization 文档](https://docs.flutter.dev/platform-integration/web/initialization)）。13 语言含 zh/ja/ar/bn/hi，Noto 子集体积可观（[flutter#163823](https://github.com/flutter/flutter/issues/163823) 提到 NotoSansSC 单文件 6.3MB），需按语言子集化。
- **私钥模型必须走 Web Crypto interop**：`package:web` 的 [`SubtleCrypto.sign`](https://api.flutter.dev/flutter/package-web_web/SubtleCrypto/sign.html) + `generateKey(extractable:false)`，`CryptoKey` 经[结构化克隆直接存 IndexedDB](https://gist.github.com/saulshanabrook/b74984677bccd08b028b30d9968623f5)（[MDN sign 支持 RSASSA-PKCS1-v1_5](https://developer.mozilla.org/en-US/docs/Web/API/SubtleCrypto/sign)）。**禁止用 pointycastle 等纯 Dart 密码库替代**——那会把私钥变成可导出字节，违反 GC50 `extractable=false`，是安全降级。

### D. 复杂客户端状态机（难度：中——逻辑本身复杂，平台无阻碍）

FW18 双路补投（重连 catchup + 活连接 seq 跳号自愈，补完前不渲染实时消息）、CL30 幂等键生命周期（200 且 prepared_at 非空才清理）、CL26 六类只读校验失败分支、CL34 轮询+超时重开（seq+1，5 张上限）——这些是现有需求里最复杂的客户端逻辑。**Dart 强类型 + widget 测试反而比 Alpine + 手写 JS 更易做对**；难度在逻辑表达，不在 Flutter 平台。

### E. 工程链与部署（难度：低，但注意本网络环境）

- "零构建无 npm"被打破：CI 需 Flutter SDK。本地开发机网络受限（记忆：GitHub 直连超时），SDK 安装走 flutter-io.cn 镜像；CI 在 GitHub Actions 侧不受本地网络影响。
- 产物仍可 gateway embed（GW10 同款），Ingress 3 条拓扑不变（GC40），CSP 头仍 gateway 下发（GW15）。
- **E2E 测试工具换轨**：Playwright 对 canvas 无能为力，需 `integration_test`/patrol + semantics 标签。GC32 必测场景（并发竞态/自愈）多在后端，不受影响。

### F. 多语言字体（难度：低–中）

13 语言（zh/en/es/de/ru/hi/fr/id/pt/ja/it/bn/ar）的 Noto 回退字体须自托管子集（§5C），否则违反禁 CDN；按语言子集化控制体积。Flutter RTL（ar）支持成熟。

---

## 6. 分端难度评级与建议

| 端 | 功能可满足 | 实现难度（不计工程量） | 主要代价 |
|---|---|---|---|
| 管理后台 | 全部 | **低–中** | Ctrl+F/复制/自动填充退化；dashboard 补 JSON；提单 PDF 生成（pdf 包可替代） |
| 供应商 Portal | 全部 | **低–中** | 同上；无签章、无 PDF 生成（提单只下载），最轻 |
| 客户 Web | 全部 | **中–高** | SEO 缺失、首屏体积、密码管理器/选择复制退化；签章/PDF/WS/询价车全套浏览器交互集中于此 |

**建议（决策导向）：**

1. **若目标是三端全换 Flutter Web**：功能上可行，但客户 Web 的 SEO/首屏代价须业务侧拍板；需求文档须先做一轮口径修订（§4 清单），否则 doclint 与验收基线全冲突。
2. **更稳的路径与既有方案一致**：管理后台 + 供应商 Portal 先 Flutter（本就在二期规划内、"功能优先"、登录态、无 SEO 诉求），客户 Web 保留 SSR——这正是 FW21/方案 §八 的原设计，也是记忆中登记的"Flutter 是附加渠道不是替代"决策。本次问题等价于把二期提前并扩大范围。
3. **若坚持客户 Web 也 Flutter**：可考虑混合形态（公开目录/首页保留 SSR 做 SEO 与首屏，登录后交易链路用 Flutter），但这引入两套前端栈，违背简化初衷，须权衡。
4. **无论哪条路，四条硬约束**：① 私钥必须 Web Crypto interop（保 `extractable=false`，禁纯 Dart 密码库）；② CanvasKit + Noto 字体自托管（禁 CDN）；③ CSP 登记 `'wasm-unsafe-eval'` 并组合评估；④ 金额用 `decimal` 包（禁浮点/禁乘除 100）。

---

## 7. 混合方案专项评估（2026-11-23 追加）

> 用户修订思路：客户 Web 保留现有 HTMX+Alpine+Tailwind SSR（**终态**，海外客户不装 app）；管理后台 + 供应商 Portal 的 MVP Web 端改用 **Flutter Web**（**过渡态**，最终靠移动 app 操作）。即"三套 Web 页面，客户端不变，admin/supplier 直接 Flutter"。

### 7.1 战略自洽性

- 这正是方案 §八 Flutter 备注的原设计（"管理后台与供应商 Portal 后期可迁移 Flutter……`web/client/` 保留"）与 FW21（"后期 Flutter 客户端（管理后台+供应商端）零后端改动"）。本方案 = **把二期提前到 MVP + 用 Flutter Web 作过渡载体**。
- 业务前提成立：客户在海外（不装 app → Web 终态）；供应商为国内工厂、内部员工在国内（移动 app 可推行 → 移动终态）。Flutter 一套代码 Web→iOS/Android/Windows（方案 §八 可扩展鸿蒙）正是"Web 过渡→移动终态"的价值主张。
- 修订了记忆中"Flutter 仅附加渠道、不替代 Web"的旧决策：admin/supplier 的 Web 由 Flutter Web **过渡替代**，客户 Web 保留。与方案 §八 一致，非推翻架构。

### 7.2 为什么比"三端全换"容易得多

| 上一版的高代价点 | 混合方案下的归属 | 结果 |
|---|---|---|
| SEO / 首屏体积 / 公开目录转化 | 客户 Web（保留 SSR） | **消失**——最高代价端不动 |
| 合同签章 Web Crypto + jsPDF | 客户 Web（CL37/CL39） | 留在 SSR，不动 |
| 收银台 SSR + 轮询 + 重开 | 客户 Web（CL32c/CL34） | 留在 SSR，不动 |
| 询价车 localStorage + 幂等键生命周期 | 客户 Web（CL22/CL30） | 留在 SSR，不动 |
| 客户 WS 聊天双路补投 | 客户 Web（CL21） | 留在 SSR，不动 |
| 密码管理器/Ctrl+F/选择复制退化 | 仅内部登录态端 | 可接受摩擦（见 7.5） |

**最难的浏览器交互（签章/合同 PDF/收银台/询价车幂等）全部留在现有 SSR 栈**，Flutter 端只承接内部工具型 UI。

### 7.3 两个 Flutter 端各自要做什么（与客户端的差异）

**供应商 Portal（最轻）：**
- **注册 Web Crypto PoP（CL2 同款，必须 interop）**：CL1b 明文两角色注册同款 RSA-2048 + PoP + IndexedDB 私钥。这是供应商 Flutter 端**唯一的私钥点**，走 `package:web` SubtleCrypto interop（§5C 已验证路径）。
- **无签章、无合同 PDF 生成、无证书补发入口**（SP2：供应商不参与签章，MVP 无补发）——比客户端轻一大截。
- WS 通知 #8/#10/#33（SP20/SP21）+ inbox 轮询；报价表单（SP10）+ 截止倒计时（SP11）；提单**只下载不生成**（SP19）；金额裁剪展示（OR11）。

**管理后台：**
- **Dashboard 补 JSON**（唯一后端补口，§3）；销售 WS 聊天（AD10–12，含双路补投状态机）+ Header WS（AD70，sales/senior_admin）。
- **提单 PDF 生成**（AD21，jsPDF → `pdf` 包）+ 预签名直传；质检报告多文件上传（AD30）；产品媒体上传 + detail 图 2:5 校验（AD49/PR7）。
- **产品描述富文本编辑**（AD47 + FW20 富文本仅限产品描述）→ 富文本编辑器 widget（如 `flutter_quill`），服务端 bluemonday 过滤不变。
- RBAC 6 角色 UI 门禁（AD2）；审计/死信/证书管理纯 REST 表格（AD66/AD77/AD68，无客户端密码学）；寻源 Top3/manual 选定（AD38–40）。

### 7.4 后端改动面与口径修订（比全换小）

- **后端近零**：GC21/FE5 内容协商**本就为此场景设计**（Web=HTML 给客户、Flutter=JSON 给 admin/supplier）。唯一补口 `/api/v1/dashboard` JSON 形态。
- **GC55/GW9/FE12 保留**（客户 Web 仍 SSR，SSR 凭据通道继续服务客户端），仅 scope 收窄到客户 Web——**不是整条废弃**。
- **CSP 按路由分发**（GW15 细化）：客户 Web 路由保持现 CSP（`script-src 'self' 'unsafe-inline'`，无需 wasm-unsafe-eval）；`/admin`、`/supplier` Flutter 路由加 `'wasm-unsafe-eval'` + CanvasKit/Noto 自托管。gateway 按路径下发不同 CSP，中间件细化即可。
- **口径修订范围**：FW1–FW9 scope 到客户 Web + 新增 Flutter 端约束条目；FW21 时间提前；GW13 三端模板组织 → 客户模板 + Flutter 产物；FE6 vendor 清单分端；AD/SP 系列 "SSR/HTMX/jsPDF" 字样（~15 处，远少于全换的 30+）；**CL 系列基本不动**（客户端最大系列保留）。方案 §1.3/§八 时间更新。编号纪律 + doclint 照走。

### 7.5 难度分级（混合方案，不计工程量）

| 维度 | 难度 | 说明 |
|---|---|---|
| 平台功能覆盖 | **无阻断** | admin/supplier 全部需求可实现（§2 矩阵复用） |
| 内部端浏览器退化 | **低** | Ctrl+F → 应用内搜索替代（AD50/AD51/AD66/AD68 本就要求服务端搜索/筛选）；复制 → SelectionArea；自动填充 → 登录页摩擦，内部可接受 |
| 首屏 ~4MB | **低** | 内部用户可接受，首次后缓存；无公开转化压力 |
| CSP 路由化 + 自托管 | **中低** | wasm-unsafe-eval 登记 + CanvasKit/Noto 自托管，按路由分发 |
| 供应商注册私钥 interop | **中低** | 唯一私钥点，WebCrypto 路径已验证；禁纯 Dart 密码库 |
| 销售 WS 聊天补投状态机 | **中** | 逻辑复杂但 Dart 可表达，平台无阻碍 |
| 工程链 / 两套栈并存 | **低** | Flutter SDK（本地走镜像）/ E2E 换轨；两套栈本就是方案 §八 计划的终态 |

**综合：中低。显著低于"三端全换"（中–高）。**

### 7.6 移动过渡的前瞻设计（避免二期返工的关键）

"Web 过渡→移动终态"能否平滑，取决于 MVP 阶段是否把平台差异藏在接口后：

1. **加密层抽象（最重要）**：注册 PoP 的密钥生成/签名，Web 走 WebCrypto interop（IndexedDB `extractable=false`），移动走平台硬件密钥（Android Keystore / iOS Keychain，`flutter_secure_storage` 或 platform channel）。**把 crypto 层定义为接口，Web/移动各一实现**；PoP 协议（challenge nonce + 双重哈希）与服务端验签**平台无关、零改动**。切勿在共享 Dart 代码硬编码 Web-only 假设（IndexedDB / `dart:html`）。
2. **存储抽象**：refresh token / cert_id 的持久化，Web 用 localStorage、移动用 secure storage——同一接口两实现。admin/supplier 无询价车，存储面比客户端小。
3. **通知通道**：MVP 为 WS + inbox + email；移动二期需 push（FCM/APNs），notify-svc 后续扩通道。**属二期，不阻塞 MVP**，但通知目标解析（GC18 双轨制）应预留 push token 维度。
4. **路由/深链**：`go_router` Web/移动通用；URL 路径前缀（FW4）Web 用 `<base href>`，移动用深链 scheme。

> 这些是设计前瞻（建议），非 MVP 验收项；MVP 把接口留好，二期移动近乎零重写——这正是选 Flutter 的核心收益。

### 7.7 混合方案结论

- **可行性：高。** 功能无阻断、后端近零改动、战略与方案 §八 自洽、最高代价的客户 Web 不动。
- **难度：中低。** 纯技术/架构难度集中在三点：① 供应商注册私钥 WebCrypto interop；② CSP 路由化 + CanvasKit/Noto 自托管；③ 移动过渡的加密/存储抽象前瞻。其余为内部工具型 UI，平台无阻碍。
- **主要工作量**在 Flutter UI 实现与两套栈并存维护（用户已声明不计工程量）；团队需具备 Flutter/Dart 能力 alongside Go/HTMX。
- **唯一需业务确认的摩擦**：内部端登录页密码管理器自动填充不可靠、密集表格无原生 Ctrl+F（应用内搜索可替代）——对内部/B2B 登录态工具属可接受取舍。

---

## Key Takeaways

- **能不能满足全部功能需求？能。** 无平台级阻断；后端 JSON 契约本就为 Flutter 预留（GC21/FE5/FW21），数据面近零改动。
- **"满足需求文档"的字面前提是先修订 ~20+ 条栈绑定口径**（FW/GC/GW/FE + SSR 字样），这是治理成本，不是编码难度。
- **实现难度总体中等**，难点不在写界面，而在：浏览器原生能力退化（客户 Web 的产品代价）、首屏体积、CSP/安全口径变更、私钥模型保持。
- **管理后台 + 供应商 Portal 是 Flutter Web 的甜区**（低–中难度）；**客户 Web 是代价集中点**（中–高，SEO/首屏/浏览器集成）。
- 与方案 §八 原设计一致的最稳路径：admin+supplier 先 Flutter，客户 Web 保留 SSR。

---

## Sources

### 内部权威源
- `docs/superpowers/requirements.md`：GC21/GC26/GC38/GC49/GC50/GC55、GW6/GW9/GW15、FE5/FE12、§9.6（dashboard/cashier 端点）
- `docs/superpowers/requirements-frontend.md`：FW1–FW26、CL2/CL22/CL26/CL30/CL32c/CL34/CL37/CL39/CL58、AD8/AD21/AD30、SP4–SP7/SP19/SP20
- `ganfanon.md` v4.6：§1.3 前端策略、§5.1/§5.2 签章流程、§八 Flutter 备注、§13.16/§13.17 CSP 与风险清单

### 外部来源
1. [Flutter web 官方文档](https://docs.flutter.dev/platform-integration/web) — 渲染器与 web 支持现状
2. [Flutter web Wasm 文档](https://docs.flutter.dev/platform-integration/web/wasm) — Skwasm/WasmGC 构建
3. [Flutter web app initialization](https://docs.flutter.dev/platform-integration/web/initialization) — `fontFallbackBaseUrl` / CanvasKit 自托管配置
4. [Best practices for optimizing Flutter web loading speed](https://flutter.dev/blog/best-practices-for-optimizing-flutter-web-loading-speed) — CanvasKit ~1.5MB、加载优化
5. [flutter#145954 — HTML renderer 弃用与移除](https://github.com/flutter/flutter/issues/145954) — 3.29 去 flag / 3.32 去代码
6. [flutter#86553 — Flutter web requires unsafe CSP](https://github.com/flutter/flutter/issues/86553) — CSP 兼容性问题
7. [flutter#127658 — canvaskit uses unsafe-eval](https://github.com/flutter/flutter/issues/127658) — WASM/eval CSP 历史问题
8. [MDN script-src](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Content-Security-Policy/script-src) — `'wasm-unsafe-eval'` directive 语义
9. [Flutter web to not download stuff from external host](https://world.hey.com/kuan/flutter-web-to-not-download-stuff-from-external-host-897fcd20) — CanvasKit 自托管实践
10. [Elevate Your Flutter Web Hosting with Dart_Frog](https://jxstxn.dev/elevate-your-flutter-web-hosting-with-dartfrog) — `script-src 'wasm-unsafe-eval'` 落地
11. [Benchmarking CanvasKit vs skwasm](https://zenn.dev/amam96/articles/flutter-web-canvaskit-vs-skwasm) — 整站传输量/加载时延实测
12. [Flutter Web in 2026: skwasm vs CanvasKit vs Wasm](https://sagnikbhattacharya.com/blog/flutter-web-skwasm-vs-canvaskit) — 渲染器对比
13. [flutter#174773 — Password manager autofill does not work on web](https://github.com/flutter/flutter/issues/174773)
14. [flutter#185327 — mobile Chrome autofill](https://github.com/flutter/flutter/issues/185327)
15. [1Password community — extension not filling into Flutter web](https://www.1password.community/1password-at-home-31/browser-extension-not-filling-into-flutter-web-app-13223)
16. [Flutter and SEO — leancode](https://leancode.co/glossary/flutter-and-seo) — canvas 渲染对爬虫不友好
17. [Flutter Web Is a Bad Idea — suica.dev](https://suica.dev/en/blogs/flutter-web-is-a-bad-idea) — 非 DOM 渲染的局限
18. [SubtleCrypto.sign — package:web Dart API](https://api.flutter.dev/flutter/package-web_web/SubtleCrypto/sign.html) — js interop 签名绑定
19. [Saving Web Crypto Keys using IndexedDB](https://gist.github.com/saulshanabrook/b74984677bccd08b028b30d9968623f5) — CryptoKey 结构化克隆存储
20. [MDN SubtleCrypto.sign](https://developer.mozilla.org/en-US/docs/Web/API/SubtleCrypto/sign) — RSASSA-PKCS1-v1_5 支持
21. [pdf | Dart package](https://pub.dev/packages/pdf) — 纯 Dart PDF 生成（web 支持）
22. [printing | Flutter package](https://pub.dev/packages/printing) — web 打印/分享
23. [flutter#143074 — customizing font fallback source](https://github.com/flutter/flutter/issues/143074) — GDPR/自托管字体
24. [flutter#163823 — NotoSansSC 6.3MB download](https://github.com/flutter/flutter/issues/163823) — 字体体积
25. [flutter#123601 — fonts/CanvasKit forced CDN downloads](https://github.com/flutter/flutter/issues/123601)
26. [web_socket_channel](https://pub.dev/packages/web_socket_channel) — 浏览器 WebSocket
27. [decimal](https://pub.dev/packages/decimal) — 十进制运算（GC26 合规）
28. [go_router](https://pub.dev/packages/go_router) — URL 路由/深链

---

## Methodology

- 先查 `requirements-index.md` 定位（遵守"禁止全量通读"纪律），精读 `requirements-frontend.md` 全文（503 行）、`requirements.md` §五/§六/相关 GC 条目/§9.6、`ganfanon.md` §1.3/§5.1–5.2/§八/§13.16–13.17。
- 全文核查 SEO/首屏关键词：需求文档**无 SEO 条目**。
- 外部检索 5 组子问题（CSP/渲染器与体积/SEO 与无障碍与自动填充/Web Crypto interop/PDF 生态/字体 CDN），WebSearch 可用、WebFetch 受网络限制；平台能力结论以官方 docs + GitHub issues + MDN 多源交叉验证。
- 子问题：① 三端功能清单与平台依赖 ② Flutter Web 能力边界 ③ 后端改动面 ④ 栈绑定口径修订范围 ⑤ 安全模型保持 ⑥ 分端难度与业务取舍。
- 局限：外部来源为检索摘要（WebFetch 被网络阻断），未逐页全文抓取；体积数字为第三方实测口径，随 Flutter 版本变化；SEO 业务影响属推断（需求无 SEO 条目），已标注。
