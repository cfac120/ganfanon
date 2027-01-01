# E2E-DEF-007　upload_rejected_total{mime_mismatch} 分支黑盒不可构造，指标增量无任何测试断言

- **编号**：E2E-DEF-007｜**状态**：`未修复`（待后续优化项目处理）｜**分级**：S3 候选（待需求负责人确认）
- **发现来源**：2026-12-31 阶段 10 可观测性 E2E 实施（OBS-002 / GC32-36 媒体拒绝指标用例）
- **被测构建**：commit `273e856`（8 业务镜像 revision `1e9d077`，services 代码自该 commit 未变）

## 原始问题

GC52 登记 `upload_rejected_total{reason}` 六个 reason 值（product-svc `metrics.go`：size_exceeded / mime_mismatch / head_missing / decode_failed / aspect_ratio / width_insufficient），告警阈值 >10/5min。阶段 10 计划（03 OBS-002）要求黑盒构造「大小超限」与「MIME 不符」两类直传回流拒绝，按对应 reason 断言指标增量各 +1。实施发现：**「MIME 不符」资产（B.1 mime-mismatch.jpg）实际落 reason=decode_failed，而 reason=mime_mismatch 的触发分支在黑盒边界内不可构造，且该分支的指标增量在现有任何测试（E2E / 集成 / 单元）中均无断言**。

## 现象

1. 以 mime-mismatch.jpg（扩展名 .jpg、内容非图片字节）经正常预签名（声明 `image/jpeg`）→ 直传 → 回流：HTTP 400 `media upload rejected`，但 `upload_rejected_total` 递增的是 **`decode_failed`**，`mime_mismatch` 序列保持 0。
2. `mime_mismatch` 的触发条件是对象存储侧 Content-Type 不在 jpeg/png/webp 白名单（`mimeAllowed(HeadObject.contentType)` 为 false）。但：
   - 预签名端点只放行三类图片 MIME（`contentTypeExt` 白名单校验，非图片声明在签发时即 400）；
   - 预签名 URL 签名绑定 Content-Type（SDK `PresignPutObject` 携带 ContentType），换类型直传 → 403 SignatureDoesNotMatch。
   因此经「预签名 → 直传 → 回流」这一真实外部入口无法让对象带上白名单外的 Content-Type。
3. 集成测试 `TestMedia_MIMEMismatchRejected` 的注释明文记载该分支的注入点：「正常预签名（登记行）→ **SDK 直写 text/plain 对象覆盖** → 回流 HeadObject 复核拦截」——SDK 持凭据直写不是黑盒外部入口（E2E 纪律禁止用根凭据造数）。

## 涉及的生产代码

- `services/product-svc/internal/product/service.go`
  - `deriveMedia`（~818–882 行）：HeadObject 复核顺序 = 存在性 → 大小（`RejectSizeExceeded`）→ **`mimeAllowed(contentType)`（~836 行，`RejectMIMEMismatch`）** → GetObject → 派生图解码（gallery `generateCardWebP` 失败 → `RejectDecodeFailed`，~859 行）。声明 MIME 在白名单内但内容非图片时，走解码失败分支而非 MIME 分支。
  - `submitReject`（~949–981 行）：DeleteObject → CAS 写失败判定行 → DECR pend → `IncUploadRejected(reason)`（~979 行）→ `media_upload/rejected` 审计 → 400。
  - `imageFormats` / `mimeAllowed` / `contentTypeExt`（~1238–1255 行）：预签名扩展名、回流白名单、解码格式三处同源白名单。
  - `PresignMedia`（~710 行）：`contentTypeExt` 校验，非白名单声明 400。
- `services/product-svc/internal/product/media.go`
  - `PresignPut`（204–214 行）：`PresignPutObject` 携带 `ContentType` → 签名绑定 Content-Type。
- `services/product-svc/internal/product/metrics.go`
  - reason 常量与 `uploadRejectReasons` 全集；`init()` 预初始化全序列为 0（**序列恒存在，缺增量不会以「序列缺失」形式暴露**）。

## 测试证据

- **集成（拒绝行为已覆盖，指标未断言）**：`services/product-svc/internal/integration/media_test.go:125–158` `TestMedia_MIMEMismatchRejected`——SDK 直写 text/plain 覆盖 → 回流 400 + usable=0 + HeadObject 失败（对象已删）。**不断言 `upload_rejected_total`**。同 commit 本地运行 PASS（2026-12-31，commit `273e856`，命令 `GOPROXY=off go test -tags=integration -count=1 -timeout=8m -run '^TestMedia_MIMEMismatchRejected$' ./internal/integration`，18.12s，证据 `tmp/e2e/s10-mime-integration-evidence.log`；一次性本地 go test 运行无 E2E RunID，以 commit + 命令 + 日志时间 2026-12-31 17:04 定位）。
- **E2E（两类黑盒可构造分支已断言）**：`e2e/observability/obs002_test.go` `media_upload_rejected_metrics`——size_exceeded +1 与 decode_failed +1（各验 DeleteObject 匿名 GET 404 + 拒绝入库行 + 审计）。完整轮 RunID `26123117fea3` PASS（证据 `tmp/e2e/26123117fea3/TestObservability_OBS002Business4xx.state.jsonl` `obs002_upload_rejected`）。
- **首轮定向暴露**：RunID `261231e365aa` 曾按 reason=mime_mismatch 断言 mime-mismatch.jpg 构造，45s 预算内 delta=0 失败（`tmp/e2e/s10-observability-targeted.log`）——即本登记的直接观测来源。

## 会产生的后果

- **观测验证盲区**：若未来回归破坏 mime_mismatch 分支的指标递增（reason 标签错写、`IncUploadRejected` 调用遗漏、判定顺序变更使该分支不可达），现有任何测试都不会发现；预初始化序列恒为 0 掩盖「从未递增」。
- **告警静默失效风险**：GC52 对 `upload_rejected_total` 的 >10/5min 告警按 reason 分组，mime_mismatch 分组在真实发生白名单外 MIME 回流时可能不计数 → 告警不触发（GC52 指标表注释明示「实发值不在预置值域会在告警分组里静默消失」的同族风险）。
- **功能风险低**：拒绝行为本身（400 + DeleteObject + 失败判定行）正确且已由集成测试覆盖；缺口仅在「指标递增」这一观测面的验证。

## 不影响的

- 大小超限（size_exceeded）与内容非图片（decode_failed）两类拒绝的指标增量已有 E2E 断言（本轮 PASS）。
- mime_mismatch 分支的拒绝行为正确性（集成测试覆盖）。
- 其余 reason（head_missing / aspect_ratio / width_insufficient）不在本登记范围（阶段 10 计划只要求两类；其覆盖归属另行核对）。

## 已经采取的处理办法

1. **计划所有者裁决（2026-12-31）**：黑盒「MIME 不符」类按实现实际落盘的 reason=decode_failed 承接断言（与 size_exceeded 并列两类各 +1）；不坚持 mime_mismatch 字面、不以 SDK 直写绕过黑盒边界。
2. **同 commit 集成证据承接**：本地运行 `TestMedia_MIMEMismatchRejected` 取拒绝行为证据并登记（见上）。
3. **台账如实登记**：覆盖台账 E 段 GC32-36 行回填两类 E2E 增量证据 + mime_mismatch 分支黑盒不可构造、集成承接、**指标增量无测试断言**备注；03 阶段 10 追记同口径登记。不伪造证据、不宣称该分支指标已验证。
4. **本登记**：交后续优化项目处理（E2E 计划纪律 8：不在 `e2e/` 内改产品代码 / 既有集成测试）。

## 修复方向（供后续优化项目裁定，不在本计划实施）

- **推荐**：经独立测试补齐流程在 `TestMedia_MIMEMismatchRejected`（或新增同族集成用例）补 `upload_rejected_total{reason="mime_mismatch"}` 增量断言（经 /metrics 或 registry  gathering 前后差值），使该分支指标有同 commit 可重取证据；E2E 侧按纪律 9 接收。
- 备选：评估是否在产品侧提供黑盒可构造的白名单外 MIME 回流路径（涉及契约变更，须需求侧裁定，不推荐为测试便利改契约）。

## 回归方式

修复后：同 commit 运行补断言的集成用例（指标增量 +1）+ 重跑 `e2e/observability` OBS-002（两类黑盒增量不受影响）；覆盖台账 GC32-36 行与本登记状态随轮更新。

## 未确认项

- 分级 S3 候选待需求负责人确认（观测验证盲区、有集成承接拒绝行为、低风险）。
- head_missing / aspect_ratio / width_insufficient 三个 reason 的指标增量是否同样无断言，未在本轮核对（超出阶段 10 两类范围），后续优化项目可一并排查。