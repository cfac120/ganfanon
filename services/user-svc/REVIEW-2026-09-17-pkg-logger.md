# user-svc 审计日志审查记忆（pkg/logger 审查轮 · 2026-09-17）

> 来源：pkg/logger 组件审查（C100 / C102 / Q1）。**本轮未修**——待本服务按需求文档大修时一并处理。
> 权威源：`docs/superpowers/requirements.md` L18（:424）/ L19（:425）/ L20（:426）/ GC46（:67）。

## C100（不符合需求｜返工代价：高）审计 action/result 取值与 L18/L19 登记表双向不符

**代码用了登记表外的值（改代码或走「新增取值须登记」流程改文档）：**

| 位置 | 原文 | 登记表（L18）对应值 |
|---|---|---|
| `internal/service/auth.go:27` | `auditActionRefresh = "refresh"` | 未登记 |
| `internal/service/auth.go:28` | `auditActionPasswordChanged = "password_changed"` | `change_password` |
| `internal/service/auth.go:29` | `auditActionLogout = "logout"` | 未登记 |
| `internal/service/customer.go:21` | `auditActionUserNameChanged = "user_name_changed"` | 未登记 |
| `internal/service/assign.go:17` | `const auditActionSalesAssigned = "sales_assigned"` | `sales_assign` |
| `internal/service/staff.go:24-27` | `staff_created` / `staff_updated` / `staff_disabled` / `staff_enabled` | 仅 `staff_manage` |
| `internal/service/certadmin.go:20-22` | `cert_revoked` / `cert_reissued` / `cert_verify` | 仅 `reissue_cert`（revoke/verify 属 ca-svc 组） |
| `internal/service/supplier.go:21-25` | `tag_create` / `tag_update` / `tag_delete` / `supplier_approved` / `supplier_rejected` | `supplier_tag_changed` / `supplier_review_approved` / `supplier_review_rejected` |

**result 值（L19 失败类仅 `failed` 等 12 个登记值）：** `certadmin.go:50` `"compensation_revoke_failed"`、`certadmin.go:136` `"failure"`、`register.go:187` `"resolve_target_failed"`、`register.go:203` `"create_user_failed"`、`auth.go:185` `"failure"`。

**登记表有的值代码 0 处出现（审计链断档）：** `otp_send` / `login_locked` / `change_password` / `staff_manage` / `supplier_registration_submitted` / `employee_password_reset` / `password_reset` / `perm_changed` / `supplier_master_changed`——otp.go 无任何 Audit 调用，登录锁定、改密、供应商注册提交等安全事件无审计落盘。

**影响：** 365 天审计链 action/result 游离于登记表外，GW5 按 `action` 类型级检索、`resource` 精确匹配（L20 ③）查不到这些事件。
**改法（修订时）：** 按 L18/L19 对齐改名并补齐缺失审计调用；确需保留的现值逐项登记（先看 Q1 结论定方向）。

## C102（不符合需求 GC46｜返工代价：中）业务日志裸邮箱未脱敏

GC46：邮箱一律掩为 `a***@b.com`；应用日志需脱敏时由调用方显式调用 `MaskEmail`。全仓调用方使用 `MaskEmail` 为 0 处，裸邮箱 PII 落 `logs-app-*`（7 天）与本地 ndjson：

- `internal/service/register.go:206` `l.Error("register: create user failed", zap.String("email", req.Email), zap.Error(err))`
- `internal/service/otp.go:110` `logger.L().Warn("otp: smtp send failed", zap.String("email", to), zap.Error(err))`（同文件 :89/:97/:117/:124/:149/:161/:166 同类）
- `internal/service/staff.go:215` `l.Error("staff: create failed", zap.String("email", req.Email), zap.Error(err))`

**改法（修订时）：** 日志字段值以 `logger.MaskEmail(...)` 包裹，或 service 层构造 email 字段时统一预脱敏。

## Q1（需求疑点｜需人工确认）L18「既有 18 个取值保留不改名」与代码现值不符

代码值先入库（2c8acb6），登记表后冻结（901e372）。若登记表意在「冻结既有值」，则冻结值与代码现值多处不一致（`sales_assign`/`sales_assigned`、`change_password`/`password_changed`、`supplier_review_approved`/`supplier_approved`、`reissue_cert`/`cert_reissued`、`supplier_tag_changed`/`tag_*`、`staff_manage`/`staff_created`），仅 `role_changed` 等少数一致，疑转录时被改写。doclint 无取值↔代码一致性校验。**修订前先人工确认转录准确性：若转录有误，C100 改法倾向「按代码现值重新登记 L18/L19」（改文档）而非改代码。**
