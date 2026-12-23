# E2E-DEF-002　must_change_password 强制改密拦截仅 user-svc 生效，跨服务口径差

- **测试批次 / 日期**：阶段 7（核心业务 Journey，批次 s7）／ 2026-12-21
- **编号**：E2E-DEF-002
- **发现来源**：阶段 7 `E2E-IDN-003`（员工首登强制改密）真实栈实施。首版以 `GET /api/v1/orders`（order-svc）作为「首登受限端点」断言 409，实测返回 200；改以 user-svc 端点断言后通过。排查确认拦截只在 user-svc 路由装配。
- **被测构建**：本地 Compose，8 业务容器镜像 revision `0e483b7`（与 HEAD `50328ed` 无 `services/`/`pkg/`/`proto/` 代码漂移）。
- **状态**：`已裁决`（2026-12-23 按方案 C 裁定：U6 措辞已澄清为 user-svc 域内；其他服务不强制作为已知残留风险登记，后期迭代升级时再改进）。
- **分级**：**S3**（已裁决例外，不阻断准出）。原 S2 候选的「核心安全控制不完整」定性在需求负责人裁定后改判：U6 的强制范围本就受 GC20（禁跨库）与「一律读权威 users 行」约束，只能在持 `user_db` 的 user-svc 实现，跨服务强制属后续迭代；作为练习项目暴露面可控。

## 现象

`must_change_password=1` 的员工（本轮新建 sales，首登未改密）持有效 access token：

| 端点 | 所属服务 | 实测 | U6 字面预期 |
|---|---|---|---|
| `GET /api/v1/users/me` | user-svc（白名单） | 200 | 200（放行） |
| `PUT /api/v1/users/me/name` | user-svc（非白名单） | **409 `40900` "please change your initial password first"** | 409（符合） |
| `GET /api/v1/orders` | order-svc | **200**（`{"items":[],"page":1,"page_size":20,"total":0}`） | 字面「任何 REST 端点」应为 409 |

即：强制改密拦截在 user-svc 内正确，但员工仍可在未改初始口令时调用 order-svc 等其他服务的受保护端点。

## 配置事实 / 根因（已读源码）

- 拦截实现仅在 user-svc：`services/user-svc/internal/handler/router.go`
  - `mustChangeWhitelist`（放行 `change-password` / `logout` / `users/me`）；
  - `mustChangePasswordGuard(deps.Store)`：读**权威 users 行**判 `MustChangePassword`，命中回 `errMustChangePassword`（E10⑨）；读行失败按 U6 fail-open 放行 + WARN；
  - 装配于 `self := r.Group("/api/v1", guard...)` 与 `admin := r.Group("/api/v1/admin", guard...)`，guard = `JWTAuthWithRevocation` + `mustChangePasswordGuard`。
- 全仓检索（非测试）`please change your initial password` / `mustChangePasswordGuard` 仅命中 `services/user-svc/internal/handler/{response,router}.go`；gateway、order/product/sourcing/payment/notify 及 `pkg/middleware` 均无该拦截。
- 架构约束：U6 明令「本拦截一律读权威 users 行（不得取 token claims）」，而 GC20 禁止跨库——只有 user-svc 持 `user_db`，其他服务无法直接读权威行，当前实现未提供跨服务强制路径（gateway 层亦未做）。

## 证据（只读 / 运行回执）

- 首版失败回执：`tmp/e2e/s7-idn-early.log`，RunID `s7idae9c5e`，`TestJourney_IDN003` `HTTP status = 200, want 409 (body={"items":[],...})`（`GET /api/v1/orders`）。
- 修正后（user-svc `PUT /users/me/name` 断言 E10⑨）：`tmp/e2e/s7-idn-b.log` 起 IDN-003 通过。
- 代码定位：`services/user-svc/internal/handler/router.go`（`mustChangePasswordGuard` / `mustChangeWhitelist` / `self`、`admin` 组装配）。
- 复用源集成 `TestIntegration_StaffCreate_FirstLoginMustChangePassword`（`services/user-svc/internal/integration/service_test.go`）仅断言创建/首登的 `must_change_password` 标记与改密后清除，**未断言跨端点 409 拦截**，故该口径差未被既有集成覆盖。

## 影响

- U6 的立法理由正是「仅靠前端跳转可被直接构造 API 调用绕过，员工得以长期沿用创建者带外交付的初始口令」。当前实现下，must-change 员工（sales/inspector/admin/SA）在改密前可调用非 user-svc 受保护端点（如下单、管理操作），构成对该强制控制的绕过。
- 影响阶段 7 IDN-003 的断言选点（现以 user-svc 端点断言 E10⑨）；若认定需全局强制，IDN-003 应改回任意端点并在修复后回归。

## 不影响的

- user-svc 内拦截正确（白名单放行、非白名单 409 E10⑨、读行 fail-open）——IDN-003 已验证。
- `must_change_password` 标记本身的置位（U18 创建）与清除（U6 改密）正确。
- 其余身份域用例（IDN-001/002/004/005/006/007/008）不受此口径差影响。

## 修复方向（供裁决，不在 e2e/ 内改产品）

> 2026-12-21 与需求方讨论补充：核心目标是「拿得到正式 token 的账号一定已改密」。下列 A/B 均能闭环，
> 且**都不需要逐业务服务改造**；C 为范围澄清。由需求负责人裁定，裁定前保持 `待裁决`。

- **方案 A（受限 token + 共享鉴权层强制）**：登录在 `must_change=1` 时仍签发 token，但该 token 带「受限」标记
  （claim 或独立 token 类型）；把强制点下沉到**共享 `pkg/middleware.JWTAuth`**（已核实 5 个 REST 服务均挂同一
  JWTAuth，且该层目前无 must_change 检查），对非白名单端点一律 409 E10⑨。初始口令 token 在任何服务都只能
  改密/logout/me；改密 `RevokeAll` 后重登拿无限制正式 token。
  - 张力：U6 明令「读权威 users 行、不得取 token claims」。claim 方案需放宽此条——但在「must_change 每次变更
    都 `RevokeAll`、token 随之失效」前提下 claim 不会过期失真，是安全的。若不想动 U6，可改在 **gateway 层**对
    全部 `/api/v1/**` 统一强制（读 Redis 标记或经 user-svc 只读校验）。
- **方案 B（拒登录 + 改密去登录态）**：登录 service 对 `must_change=1` 账号**直接拒绝、不签发任何 token**；
  改密端点去掉登录态守护，用「邮箱 + 旧口令 + 新口令」直接改密，改完 `must_change=0` + `RevokeAll` 再正常登录。
  初始口令账号**根本拿不到 token**，洞从构造上消失，无需动其他服务/共享层。**两个必须前提**：
  1. **must_change 校验放在密码校验之后**（不是之前）：未验密码就回「须改密」会向任意探测者泄露账号存在与状态，
     破坏防枚举；应同 disabled/pending_review 一样先验密码、密码对了再按状态拒绝（U5），且不计入输错锁定。
  2. **改密去登录态 = 新增公开凭据端点**，须补登录级防护：邮箱 5 次/日 + IP 锁（现仅 `user:pwd_fail:{userID}`
     一道，不够）、防枚举统一文案；且属契约破坏性变更（U6/§9.1 定义 change-password 为登录态，前端 AD1 流程改变）。
     **更稳妥变体**：保留正常 change-password 的登录态，另加一个**公开「初始口令设置」端点**（邮箱 + 初始口令 + 新口令，
     仅对 must_change 账号生效、带登录级限流），避免削弱正常用户改密。
- **方案 C（范围澄清）**：若 U6 本意即 user-svc 端点（白名单三端点均属 user-svc），修订 U6 措辞为「user-svc 的任何
  REST 端点」并登记其他服务不强制的理由；E2E 按澄清后口径断言。

**A/B 对比**：

| | A：受限 token + 共享鉴权层 | B：拒登录 + 改密去登录态 |
|---|---|---|
| 堵洞方式 | token 全局只放行改密 | must_change 不发 token |
| 改动面 | 共享 middleware + U6「不得取 claims」需放宽 | 登录 service + 改密端点契约/限流 |
| 其他业务服务 | 不用动（共享层生效） | 不用动（无 token） |
| 主要风险 | claim 过期语义需 RevokeAll 兜底 | 改密成公开凭据端点，须补登录级防护 |

## 裁定（2026-12-23，方案 C：范围澄清 + 风险接受）

- **需求侧已改**：`docs/superpowers/requirements/4.1-user-svc.md` U6「服务端强制（必须实现）」句改为「`must_change_password=1` 的用户调用 **user-svc 的**除 `change-password` / `logout` / `users/me` 之外的任何 REST 端点一律返回 `FailedPrecondition`」，并补「**范围澄清（2026-12-23 裁定，E2E-DEF-002 方案 C）**」与「**风险接受**」两段（登记为已知残留风险，项目后期迭代升级时再改进，届时按方案 A/B 落地）。
- **本条改判为 S3 已裁决例外**（不阻断准出）：原 S2 候选的定性建立在「U6 覆盖全系统端点」的前提上，裁定后该前提不成立——U6 的立法理由（一律读权威 users 行、不得取 token claims）与 GC20 禁止跨库共同决定只有持 `user_db` 的 user-svc 能实现该拦截。
- **E2E 侧**：IDN-003 维持以 user-svc 端点（`PUT /api/v1/users/me/name`）断言 E10⑨，不改回任意端点；不改产品代码。

## 回归方式

- 若走 A：修复后以 must-change 员工调非 user-svc 端点（如 `GET /api/v1/orders`）应 409 E10⑨；IDN-003 改回任意端点断言并重跑。
- 若走 B：修复后 must-change 员工登录被拒（无 token）、改密后重登成功；IDN-003 按新登录/改密契约重写断言并重跑。
- 若走 C：U6 措辞修订 + doclint 通过；IDN-003 维持 user-svc 端点断言。**已执行（2026-12-23）**：`doclint` exit 0；阶段 7 整轮 `TestJourney_IDN003` PASS。

## 未确认项

- 其他服务是否被期望以某种跨服务机制强制（当前无实现）——已按方案 C 裁定为「不强制」，后续迭代升级时再评估。
- ~~U6「任何 REST 端点」是否意指全系统端点~~ —— **已裁定（2026-12-23）**：指 user-svc 域内端点。
- ~~分级（S2 候选）待需求负责人确认~~ —— **已裁定为 S3 已裁决例外**。