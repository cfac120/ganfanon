# services/user-svc 已完成代码审查报告（model/store/service/client/migrations）

> 日期：2026-08-24。审查范围：handler/grpc/cmd 层实施前的已交付代码，忽略测试文件。
> 审查方式：通读全部 25 个实现文件 + 4 组迁移；逐条对照 requirements.md U1–U21、实施计划 §4.2、proto/user/v1/user.proto、ganfanon.md、CLAUDE.md 设计规则；核实 pkg/db、pkg/jwtx、pkg/apperr、pkg/outbox、pkg/grpcx、pkg/logger 接口语义与 ca-svc RevokeCertificate 实际行为；`go build`/`go vet` 通过。

---

## 总体结论

**需求符合度约 90%，无 CRITICAL。** U1–U21 在已交付层均有实质实现，不是空壳：注册 Saga 五步（CA 先行 + 单事务写 users/outbox + 失败补偿吊销）、OTP 双键限频 + 3 次作废、登录自然日锁定（EXPIREAT 语义、fail-open）、refresh rotation + 复用检测 + 异常吊销（复用 pkg/jwtx，语义经核实与 J8–J10 一致）、改密 fail-closed 先吊销后落 hash、销售分配语言两级匹配 + 双因子打分、标签 upsert + 事件同事务、审核双防线防并发重复、seed-admin 幂等引导——均与需求逐条吻合。migrations 与 model 一致（users 18 列 vs `userCols`/`User` 结构、supplier_tags 6 列）、outbox DDL 与 pkg/outbox 常量逐字一致、regions 9 行种子与 `regionNames` 常量一致、国家白名单恰 249 个无重复、13 语言/7 角色/5 品类/6 质量等级枚举全部对齐。

**但存在 1 个 HIGH 缺陷、若干 MEDIUM 性能与校验缺口，以及一批应清理的重复与矛盾，handler 层实施前建议先处理 HIGH。**

---

## HIGH

**H1. `BindSales` 不校验客户存在性与角色：对不存在的客户静默 200，可把 sales_id 写到非客户行**
- 证据：`internal/service/customer.go:117-146`。整个方法只校验操作者角色和**目标销售**，从未查询 `customerID`；`store.UpdateSalesID`（`user_store.go:248-254`）无 RowsAffected 检查，UPDATE 0 行也返回 nil，事务照常提交，审计照写 `success`。
- 前后矛盾：同一包内 `GetCustomer`（customer.go:98）非客户→404、`requireSupplier`（supplier.go:66）非供应商→404、`getStaffUser`（staff.go:423）非员工→404——唯独换绑路径无此校验；也违反 proto 注释不变量 "sales_id 仅 customer 角色非空"（user.proto:27）。
- 后果：管理员把 supplier/staff/其他销售的 ID 传入 → 非客户行被写入 sales_id，污染 notify-svc `GetUser` 路由数据；客户 ID 手误 → 204 假成功，操作者无从得知。**缺口源于实施计划本身**（U16/U17 GREEN 步只定义了目标销售校验），代码忠实执行了计划——计划与代码需一并修复：service 层补 `GetUserByID(customerID)` + role=customer 校验（404），handler 层薄壳不会也不该补这个。
- 建议：进入 handler 层之前修掉，并回写计划。

---

## MEDIUM

**M1. 注册路径密码强度/姓名校验悬空在未实现的 handler binding 上，与员工路径不一致**
- 证据：`register.go:76-79` 注释明示"密码强度与 name 必填由 binding 承担"；service 只防御性复查 role/region/country/language。而 `staff.go:51-65` 已在 **service 层**实现 `validPassword`（min 8 含字母+数字）、姓名 trim/≤128 校验。同一条需求 U2/U18 的同一校验规则，两条路径落地层级不同。
- 后果：当前交付代码中注册入口对弱密码、空姓名、空公钥零强制；handler 步若遗漏 binding 校验即静默上线。建议在 `Register` 内复用 `validPassword` + 姓名校验，与员工创建对齐（成本约 10 行）。

**M2. `users.cert_id` 无索引，吊销定位用户全表扫描**
- 证据：`migrations/000001_create_users.up.sql` 仅建 `uk_email`/`uk_employee_no`/`idx_sales_id`；`store.GetUserByCertID`（user_store.go:218）是 `certadmin.Revoke`（certadmin.go:139）每次吊销定位 users 行的唯一路径。管理员吊销是 U13 常规操作，users 表增长后每次 O(n)。

**M3. `users.role` 无索引，多个注册热路径全表扫描**
- `ListActiveSales`（user_store.go:508，WHERE role+status）在**每次自动分配的客户注册**时执行；`GetUserIDsByRoles`（role_store.go:22，WHERE role IN）在**每次供应商注册**时执行；另有 ListStaff、GetUserStats 的 role GROUP BY。users 达万级后每次注册都是全表扫。建议补复合索引 `(role, status)` 与 `(role, created_at)`（后者同时服务各列表的 ORDER BY created_at DESC）。

**M4. `ListCertificates` ORDER BY cert_issued_at 无索引**
- user_store.go:390-391：`cert_id IS NOT NULL [AND cert_status=?] ... ORDER BY cert_issued_at DESC LIMIT`，每次翻页 filesort。管理端低频，但索引 `(cert_status, cert_issued_at)` 成本低收益直接。

**M5. 当前 `go test ./...` 非绿（1 个测试失败）**
- `internal/service` 包 `TestLogin_FailCountTTLSetOnce`（auth_test.go:484）失败：断言第二次失败后 TTL 严格小于第一次，实测相等（`"58m23s" is not less than "58m23s"`）——两次调用落在同一秒内，Redis/miniredis TTL 以秒为粒度。审查要求为忽略测试实现，此处仅报告事实：**进入 handler 层前需要让套件恢复绿色**，否则后续每步的"确认 PASS"没有干净基线。

---

## LOW（重复逻辑与矛盾，建议一并清理）

| # | 问题 | 证据 |
|---|------|------|
| L1 | `GetUserByEmail/ByID/ByEmployeeNo/ByCertID` 四个近同构方法（各 ~15 行相同样板），应抽一个 `getUserBy(where, args...)` 私有助手 | user_store.go:162-233 |
| L2 | `CountCustomersBySales` 与 `CountNewCustomersBySalesSince` 近重复（含各自重复定义局部 `row` 类型） | user_store.go:549-595 |
| L3 | OTP 常量双份：`model.OTPTTL/OTPMaxVerifyTries/OTPSendInterval/OTPDailySendLimit` 在 model 中定义但**全代码库无人使用**，service 另定义一套私有常量 | model/user.go:47-52 vs otp.go:38-44（grep 证实 model 常量零引用） |
| L4 | `Store.UpdateUser`（非事务变体）死代码：接口声明 + 实现均存在，无任何调用方（仅 `UpdateUserTx` 被用） | user_store.go:36、266-272 |
| L5 | **前后矛盾（注释级）：** `userNameChangedPayload` 注释称"order-svc 据此同步 sales_name 冗余字段"——与 2026-08-23 快照口径（S5：order-svc 不消费 user.name.changed，事件仅审计账）直接冲突，会误导后续实现 order-svc 的人 | event.go:41-42 |
| L6 | **前后矛盾（注释级）：** `model/errors.go:7` 注释提及 `GetRoleByUserID` 未命中——该方法已在 2026-08-21 单角色模型修订中删除 | errors.go:7 |
| L7 | **文档漂移：** ganfanon.md:354 业绩因子仍写"历史成交率"，U8/实现为"近 90 天新绑定客户数"。实现跟随的是修订后的正确口径，但 CLAUDE.md 声明 ganfanon.md 为权威且冲突以它为准——应回写 ganfanon.md | ganfanon.md:354 |
| L8 | SMTP `PlainAuth` 在服务器不播报 STARTTLS 时仍会明文 AUTH（仅当 STARTTLS 成功才加密通道）。MVP 可接受，建议配置校验或强制要求 STARTTLS | smtpMailer.go:70-78 |
| L9 | `Assign` 的 sales_assigned 审计在用户落库**前**写入（user_id 用客户邮箱占位，代码已注释声明）；且 CA 签发失败时审计已记但用户从未存在——注册失败路径留下噪音审计 | assign.go:173-179 |
| L10 | `SendOTP` 返回验证码明文——handler 层必须只回 204，绝不能把返回值序列化进响应（实施 handler 时的高危接线点） | otp.go:67 |
| L11 | 计划与实现的漂移（不构成 bug，装配步需知）：文件名为 `event.go`（计划 `events.go`）；`Append*` 与事件常量未导出（计划写 `Append*` 导出）；metrics 在 `service/`（计划 `internal/metrics.go`）；`NewAuthService` 签名为 6 参（计划装配步写 3 参，main.go 需按实际签名传 rdb+withTx）；`NewCAConn` 用已过时的 `grpc.WithUnaryInterceptor`（仍可用） | 各文件 |
| L12 | `Revoke` 中若 users 行 `cert_issued_at` 为 NULL（数据异常态），会以 `time.Now()` 伪造签发时间写回——防御分支的取值不妥 | certadmin.go:149-152 |

---

## 已逐项核实无问题的重点（简要，证明审查覆盖面）

- 注册 Saga：CA 先行签发在事务外、补偿用 `context.WithoutCancel`、1062→409 且补偿吊销、供应商同事务 #31 事件（target_user_ids 事务前解析）——与 U4/ganfanon.md §5.1 一致。
- 改密/禁用/角色变更均为先 `RevokeAll` 后落库的 fail-closed 时序；混合状态边界均有注释声明。
- 登录锁定：EXPIREAT 次日零点语义用"TTL=到零点时长"实现，INCR+首次 EXPIRE 走 Lua 原子脚本（防无 TTL 残留键），fail-open 与 rotation 的 fail-closed 区分正确；状态拒绝不计数、防枚举同文案 401。
- `jwtx.RotateRefreshToken` 的实际语义（先 RevokedAt 比对、后 MarkUsedIfAbsent、复用→检测器→RevokeAll）与 auth.go 的错误映射逐分支吻合；`TimeoutInterceptor` 保留更短的上游 deadline，满足 deadline 传播规则。
- ca-svc `RevokeCertificate` 对已吊销返回 `Success=true`（幂等），`compensateRevoke` 对 `ok=false` 的失败处理为纯防御，无实际误判路径。
- Outbox：`InsertRecord` 自动从 ctx 提取 trace_context、event_type 双轨制映射表完整（4 事件）。
- store 层无业务规则、SQL 全参数化、LIKE 通配符转义（escapeLike）、分页统一 `db.Paginate`（默认 20/上限 100/超限 400）、事务变体与 `InsertRow` 零值跳过使用正确（含 quality_standard=0 与 DEFAULT 0 的交互）。
- 分层纪律：model 零依赖、store 纯持久化、事务编排只在 service、client 出站适配——符合 GC25/§4.2。

---

## 进入 handler 层前的建议动作

1. **必修：** H1（BindSales 客户校验 + 计划回写）。
2. **建议修：** M1（注册校验下沉 service）、M5（恢复测试全绿）。
3. **顺手清：** L1–L7 的重复与注释矛盾（半天内工作量，防止 handler 层照抄错误注释）。
4. **可后置：** M2–M4 索引在 000005 迁移中补齐即可，不影响 handler 接线。
5. handler 接线注意点：OTP 响应不回验证码（L10）、`NewAuthService` 按实际 6 参签名装配（L11）、错误响应统一 `apperr.NewErrorResponse`（rbac.go 的 `abortWithAppErr` 已备好）。
