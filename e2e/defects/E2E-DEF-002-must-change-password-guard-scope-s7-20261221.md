# E2E-DEF-002　must_change_password 强制改密拦截仅 user-svc 生效，跨服务口径差

- **编号**：E2E-DEF-002｜**状态**：`已裁决`（S3 已裁决例外，不阻断准出）｜**批次**：阶段 7／2026-12-21

> 已裁决条目，按登记口径缩减为五字段；原完整登记与运行证据已按计划所有者决定清理（2026-12-29）。

- **问题**：`must_change_password=1` 的员工持有效 access token，强制改密拦截仅在 user-svc 生效（非白名单端点 409 E10⑨），但仍可调用 order-svc 等其他服务的受保护端点（实测 `GET /api/v1/orders` 返回 200，U6 字面「任何 REST 端点」应为 409），构成对强制改密控制的绕过。
- **来源**：阶段 7 `E2E-IDN-003`（员工首登强制改密）真实栈实施。首版以 `GET /api/v1/orders` 断言 409 实测 200，改以 user-svc 端点（`PUT /users/me/name`）断言后通过；排查确认拦截只在 user-svc 路由装配。
- **根因**：拦截实现仅在 `services/user-svc/internal/handler/router.go`（`mustChangePasswordGuard` 读权威 users 行判 `MustChangePassword`，装配于 `self`/`admin` 组）。U6 明令「一律读权威 users 行、不得取 token claims」，而 GC20 禁止跨库——只有持 `user_db` 的 user-svc 能实现该拦截，其他服务与 gateway 均无强制路径。
- **处理办法**：方案 C 范围澄清（2026-12-23 裁定）。`requirements/4.1-user-svc.md` U6 措辞改为「`must_change_password=1` 的用户调用 **user-svc 的**除 `change-password`/`logout`/`users/me` 之外的任何 REST 端点一律返回 `FailedPrecondition`」，补「范围澄清」与「风险接受」两段（登记为已知残留风险，项目后期迭代升级时再按方案 A/B 落地）。E2E IDN-003 维持 user-svc 端点断言，不改产品代码。
- **处理结果**：`已裁决`，改判 S3 已裁决例外（原 S2 候选定性建立在「U6 覆盖全系统端点」前提上，裁定后该前提不成立）。`doclint` exit 0；阶段 7 整轮 `TestJourney_IDN003` PASS。
