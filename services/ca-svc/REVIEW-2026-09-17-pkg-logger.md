# ca-svc 审计日志审查记忆（pkg/logger 审查轮 · 2026-09-17）

> 来源：pkg/logger 组件审查（C101）。**本轮未修**——待本服务按需求文档大修时一并处理。
> 权威源：`docs/superpowers/requirements.md` L18（:424）/ L19（:425）/ L20（:426）。

## C101（不符合需求｜返工代价：中）审计取值与 L18/L19/L20 登记表不符

| 位置 | 原文 | 问题 |
|---|---|---|
| `internal/certificate/service.go:151` | `logger.AuditFailure(log, "", "verify_sign", "cert:"+req.CertId, "unavailable")` | action 应为 `verify_cert`（L18 ca-svc 组）；`unavailable` 不在 L19 |
| `internal/certificate/service.go:165` | `logger.Audit(log, "", "verify_sign", "cert:"+req.CertId, "not_found")` | 同上；`not_found` 不在 L19；失败场景误用 `Audit`（Info）而非 `AuditFailure`（Warn） |
| `internal/certificate/service.go:137` | `logger.Audit(log, req.UserId, "issue_cert", "cert:"+certid, "issued")` | L19 成功类无 `issued`（默认应为 `success`） |
| `internal/certificate/service.go:103` | `logger.AuditFailure(log, req.UserId, "issue_cert", "cert:N/A", "failed")` | L20 ① id 应为业务 ID；无实体时按 L20 ② 取占位 `-`，`cert:N/A` 为自由占位 |

**影响：** 审计事件无法按登记口径检索（GW5 `action` 类型级检索、`resource` 精确匹配，L20 ③）；`cert:N/A` 使 resource 精确查询失效。
**改法（修订时）：** `verify_sign`→`verify_cert`；结果值对齐 L19（成功默认 `success`，校验未通过用 `failed`/`revoked` 等登记值）；失败路径改 `AuditFailure`；`cert:N/A`→`-` 或真实 cert_id。
