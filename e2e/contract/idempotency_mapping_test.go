package contract

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §九⑧ 写端点幂等口径的逐端点映射（03 §8.4 横向表 ⑧）。
//
// 阶段 8 在这一行上的目标是**映射**：阶段 0 清单里的每个写端点恰好归入一类（或行内显式声明的口径），
// 并与 §九⑧「例外必须显式声明」的已声明清单机械对账——漏一个、多一个或把已声明例外归进默认类即 GAP。
// 各端点在重放 / 并发下的**行为结论**（约束冲突不新增行不发事件、② 同值不写审计、例外按声明行为）
// 是阶段 9（`./resilience`）第 11 类的目标，本套件只逐端点登记落位，不在此下结论。
//
// 分类依据是需求 §九 各行与通用约定 ⑧ 的默认三类；ref 写明依据条目与口径摘要。
// 行为不落默认三类、又未列入 ⑧ 已声明清单的端点单列为「口径出入」（idemUnlisted），不硬归默认类——
// 否则阶段 9 按类生成探针时会按错误的口径断言。

type idemClass string

const (
	idemUnique    idemClass = "unique_constraint"  // ① 唯一约束兜底：约束冲突即判幂等命中
	idemOverwrite idemClass = "overwrite"          // ② 覆盖语义：PUT 全量 / /status / /tags upsert
	idemState     idemClass = "state_machine"      // ③ 状态机兜底：重复迁移 409 / 40900
	idemDeclared  idemClass = "declared"           // 行内显式声明（例外 / 天然幂等 / 自持口径）
	idemUnlisted  idemClass = "exception_unlisted" // 口径出入：行为自持但未列入 ⑧ 已声明清单
)

type idemRule struct {
	class idemClass
	ref   string
}

// idempotencyRules 的键是阶段 0 清单的「METHOD 路径模板」。未列于 declaredExceptionOps /
// declaredNaturalOps / idempotencyDiscrepancyOps 的写端点按 ⑧ 默认三类归入。
var idempotencyRules = map[string]idemRule{
	// §9.1 user-svc
	"POST /api/v1/admin/certificates/verify":              {idemDeclared, "U21②：只读验签、无业务写入，重复提交结果相同"},
	"POST /api/v1/admin/certificates/{cert_id}/revoke":    {idemDeclared, "CA4：已吊销重复吊销返回成功，revoked_at 仅首次写入"},
	"PUT /api/v1/admin/customers/{id}/sales":              {idemOverwrite, "U17：更换即覆盖；同值重放不写库、不写审计"},
	"POST /api/v1/admin/employees":                        {idemUnique, "U18：users.email / users.employee_no 唯一"},
	"PUT /api/v1/admin/employees/{id}":                    {idemOverwrite, "U18：PUT 全量覆盖（白名单字段）"},
	"POST /api/v1/admin/employees/{id}/reset-password":    {idemDeclared, "⑧ 例外：以最后一次为准（U18）"},
	"POST /api/v1/admin/employees/{id}/status":            {idemOverwrite, "U18：/status 覆盖语义"},
	"PUT /api/v1/admin/suppliers/{id}":                    {idemOverwrite, "U19：PUT 全量覆盖"},
	"POST /api/v1/admin/suppliers/{id}/approve":           {idemState, "U20：审核状态迁移"},
	"POST /api/v1/admin/suppliers/{id}/reject":            {idemState, "U20：审核状态迁移"},
	"POST /api/v1/admin/suppliers/{id}/status":            {idemOverwrite, "U19 / U20：/status 覆盖语义"},
	"PUT /api/v1/admin/suppliers/{id}/tags":               {idemOverwrite, "U9：/tags upsert"},
	"DELETE /api/v1/admin/suppliers/{id}/tags/{category}": {idemOverwrite, "U9：tags 集合变更，与 upsert 同组，默认归 ②"},
	"POST /api/v1/auth/change-password":                   {idemDeclared, "U6：天然幂等——重复提交因旧口令失效返 40001，不写第二份 hash"},
	"POST /api/v1/auth/login":                             {idemDeclared, "U24：刻意非幂等——每次成功登录签发一对新 token"},
	"POST /api/v1/auth/logout":                            {idemDeclared, "U24：天然幂等——RevokeAll 重复执行无副作用"},
	"POST /api/v1/auth/otp/send":                          {idemDeclared, "U2：限流非幂等——60s 冷却 / 每日 10 次闸门拦为 429"},
	"POST /api/v1/auth/password-reset":                    {idemDeclared, "⑧ 例外：OTP 单次消费（U23）"},
	"POST /api/v1/auth/password-reset/otp/send":           {idemDeclared, "U2：限流非幂等——同 otp/send"},
	// ⑧ 显式声明例外（2026-12-29 按原执行口径收口）：60s 内视为客户端重试，沿 replaced_by 链返回
	// 当前 active 的同一条 token（不新发）；超过 60s 判定凭据泄露，401 并首次即 RevokeAll；
	// replaced_by 缺失或链断裂则降级新发并审计 reuse_detected。三种重复都不是 ⑧③ 的 409。
	"POST /api/v1/auth/refresh":                 {idemDeclared, "⑧ 例外：U24 / J9 / J10——≤60s 返回同一条 token、>60s 判泄露 401 并 RevokeAll，链异常降级新发并审计，均非 ③ 的 409"},
	"POST /api/v1/auth/register":                {idemUnique, "U2 / U4：users.email 唯一；code 与 nonce_id 单次消费"},
	"POST /api/v1/users/me/certificate/reissue": {idemDeclared, "⑧ 例外：nonce_id 幂等（U4）"},
	"PUT /api/v1/users/me/name":                 {idemOverwrite, "U16：PUT 覆盖语义"},
	// §9.2 product-svc
	"POST /api/v1/admin/coupon-templates":        {idemUnique, "PR12：name 唯一，重名 409"},
	"PUT /api/v1/admin/coupon-templates/{id}":    {idemOverwrite, "PR12：PUT 全量覆盖（软删恢复即 enabled=1 的编辑）"},
	"DELETE /api/v1/admin/coupon-templates/{id}": {idemState, "PR12：软删；重复删除的返回按状态机核对"},
	"POST /api/v1/admin/coupons/issue":           {idemDeclared, "⑧ 例外：无幂等键、按新发放处理（PR20）"},
	"POST /api/v1/admin/media":                   {idemUnique, "⑧①：media.object_key PK，重复提交不新增行（GC29a）"},
	"POST /api/v1/admin/media/presign":           {idemDeclared, "⑧ 例外：天然非幂等，每次签发新 object_key（PR5）"},
	"POST /api/v1/admin/products":                {idemDeclared, "⑧ 例外：无幂等键、重复提交按新建处理（PR2）"},
	"PUT /api/v1/admin/products/{id}":            {idemOverwrite, "PR2：PUT 全量覆盖（skus[] 全量覆盖）"},
	"DELETE /api/v1/admin/products/{id}":         {idemState, "PR2：删除；重复删除的返回按状态机核对"},
	"POST /api/v1/admin/products/{id}/status":    {idemOverwrite, "PR9：/status 覆盖语义"},
	"POST /api/v1/sales/coupons/issue":           {idemDeclared, "⑧ 例外：无幂等键、按新发放处理（PR20）"},
	// §9.3 order-svc
	"POST /api/v1/admin/ops/saga-compensations/{id}/replay": {idemUnique, "OR20 ①：重复重放同结果幂等（无条件 UPDATE 置 RETRYING，200）；{id} 不存在 404"},
	"POST /api/v1/admin/ops/stuck-orders/{id}/finish":       {idemDeclared, "⑧ 例外：先 CAS 推进，affected=0 返 409 且不写事件（OR20 ③）"},
	"POST /api/v1/cashier/{payment_no}/cancel":              {idemState, "PAY12 / PAY16：已 CLOSED 重复关单 no-op"},
	// ⑧ 显式声明例外（2026-12-29 按原执行口径收口）：无请求级幂等键，并发互斥与幂等由
	// pay:idem:{biz_no}:CONFIRM 占位承担（PAY5 ① / PAY12）；重复 confirm 在 SUCCESS 返回原结果（200）、
	// CLOSED/REFUNDED 409、FAILED 可重试、非最新 seq 409、在飞 Aborted（PAY5 ② / PAY6），不归默认①或③。
	"POST /api/v1/cashier/{payment_no}/confirm":    {idemDeclared, "⑧ 例外：无请求级幂等键，幂等与并发互斥由 pay:idem:{biz_no}:CONFIRM 占位承担（PAY5 ①/②、PAY6）；SUCCESS 返原结果 200 且事件只发一次、CLOSED/REFUNDED 409、FAILED 可重试、非最新 seq 409、在飞 Aborted"},
	"POST /api/v1/orders":                          {idemDeclared, "⑧ 例外登记：Idempotency-Key → orders.idempotency_key（OR16，① 的显式键形态）"},
	"POST /api/v1/orders/{id}/acceptance":          {idemDeclared, "⑧ 例外：以 order_payments 台账为判据、不读 Idempotency-Key（FF9）"},
	"PUT /api/v1/orders/{id}/assignment":           {idemDeclared, "⑧ 例外：同值幂等成功不写审计、改派为显式覆盖并写审计（OR15）"},
	"POST /api/v1/orders/{id}/cancel":              {idemState, "OR7–OR9：取消状态迁移"},
	"POST /api/v1/orders/{id}/contract/signatures": {idemUnique, "⑧①：signatures.order_id 唯一（CT3 / CT8）"},
	"POST /api/v1/orders/{id}/media/presign":       {idemDeclared, "⑧ 例外：天然非幂等，每次签发新 object_key（GC29a）"},
	"POST /api/v1/orders/{id}/payments":            {idemDeclared, "⑧ 例外：以 order_payments 台账为判据，PK (order_id, payment_type, seq) 兜底"},
	"POST /api/v1/orders/{id}/production":          {idemState, "FF1：状态迁移"},
	"POST /api/v1/orders/{id}/progress":            {idemDeclared, "⑧ 例外：追加式、天然非幂等（FF2）"},
	"POST /api/v1/orders/{id}/qc":                  {idemDeclared, "⑧ 例外：追加式 + report_object_keys 同内容去重（FF5）"},
	"POST /api/v1/orders/{id}/shipment":            {idemDeclared, "⑧ 例外：QC_PASSED 下同内容幂等返回、异内容 409；SHIPPED 后重放 409"},
	"POST /api/v1/orders/{id}/shipment/bl":         {idemDeclared, "⑧ 例外：口径同 shipment（FF8）"},
	// §9.4 sourcing-svc
	"POST /api/v1/sourcing/{id}/bids":   {idemDeclared, "⑧ 例外：upsert（S6）"},
	"POST /api/v1/sourcing/{id}/select": {idemState, "S14 / S12：状态机；已 SUPPLIER_SELECTED 同目标重复选定幂等成功"},
	// §9.5 notify-svc（死信重放五服务各一行）
	// 归类 ①（唯一约束/认领键兜底，2026-12 裁决 A1）：发布侧以原 original_id 作 outbox.id 重插，
	// PK 冲突判幂等命中；消费侧以原 event_id 重跑 handler，ClaimProcessed(inbox) 已认领即幂等空操作；
	// 重复重放 200（非 ③ 的 409）；replayable=false 409 是前置拒绝（当前各服务恒 true）。
	"POST /api/v1/admin/ops/notify-svc/dead-letters/{id}/replay":   {idemUnique, "§9 该行：复用原事件 event_id 保证幂等（notify-svc inbox 去重）；重复重放 200，非 ③ 的 409"},
	"POST /api/v1/admin/ops/order-svc/dead-letters/{id}/replay":    {idemUnique, "§9 该行：复用原事件 event_id 保证幂等（发布侧 outbox.id PK 冲突 / 消费侧 ClaimProcessed(event_id) 已认领即幂等命中）；重复重放 200"},
	"POST /api/v1/admin/ops/product-svc/dead-letters/{id}/replay":  {idemUnique, "§9 该行：复用原事件 event_id 保证幂等（消费侧 ClaimProcessed(event_id) 已认领即幂等空操作）；重复重放 200"},
	"POST /api/v1/admin/ops/sourcing-svc/dead-letters/{id}/replay": {idemUnique, "§9 该行：复用原事件 event_id 保证幂等（发布侧 outbox.id PK 冲突 / 消费侧 ClaimProcessed(event_id) 已认领即幂等命中）；重复重放 200"},
	"POST /api/v1/admin/ops/user-svc/dead-letters/{id}/replay":     {idemUnique, "§9 该行：复用原事件 event_id 保证幂等（发布侧 outbox.id PK 冲突即幂等命中）；重复重放 200"},
	"POST /api/v1/conversations/{id}/read":                         {idemDeclared, "⑧ 例外：last_read_seq 单调推进（N36 / N42）"},
	"POST /api/v1/notifications/read-all":                          {idemDeclared, "N33：天然幂等——重复置位无副作用"},
	"POST /api/v1/notifications/{id}/read":                         {idemDeclared, "N33：天然幂等——重复置已读无副作用"},
}

// declaredExceptionOps 是 §九⑧「例外必须显式声明——已声明者」的逐字转写（两处发券、两处预签名已展开）。
// 清单里的端点在映射表中只能是 declared：把已声明例外悄悄归进默认三类即与需求不符。
var declaredExceptionOps = []string{
	"POST /api/v1/admin/coupons/issue",
	"POST /api/v1/sales/coupons/issue",
	"POST /api/v1/admin/products",
	"POST /api/v1/admin/media/presign",
	"POST /api/v1/orders/{id}/media/presign",
	"POST /api/v1/admin/employees/{id}/reset-password",
	"PUT /api/v1/orders/{id}/assignment",
	"POST /api/v1/orders",
	"POST /api/v1/orders/{id}/shipment",
	"POST /api/v1/orders/{id}/shipment/bl",
	"POST /api/v1/users/me/certificate/reissue",
	"POST /api/v1/auth/password-reset",
	"POST /api/v1/auth/refresh",
	"POST /api/v1/sourcing/{id}/bids",
	"POST /api/v1/conversations/{id}/read",
	"POST /api/v1/orders/{id}/qc",
	"POST /api/v1/orders/{id}/progress",
	"POST /api/v1/orders/{id}/payments",
	"POST /api/v1/orders/{id}/acceptance",
	"POST /api/v1/cashier/{payment_no}/confirm",
	"POST /api/v1/admin/ops/stuck-orders/{id}/finish",
}

// declaredNaturalOps 是 §九 各行内以「幂等：天然幂等 / 刻意非幂等 / 限流非幂等」自持声明的端点
// （不在 ⑧ 的例外清单里，但同样属于显式声明，不落默认三类）。
var declaredNaturalOps = []string{
	"POST /api/v1/admin/certificates/verify",
	"POST /api/v1/admin/certificates/{cert_id}/revoke",
	"POST /api/v1/auth/change-password",
	"POST /api/v1/auth/login",
	"POST /api/v1/auth/logout",
	"POST /api/v1/auth/otp/send",
	"POST /api/v1/auth/password-reset/otp/send",
	"POST /api/v1/notifications/read-all",
	"POST /api/v1/notifications/{id}/read",
}

// idempotencyDiscrepancyOps 是行为由需求行自持、却未列入 ⑧「已声明者」清单的端点（口径出入）。
// 当前为空：refresh 与 cashier confirm 已于 2026-12-29 按执行口径补入 ⑧ 并改类为 declared。
// 后续若再发现出入，单列于此以便对账；需求侧补入显式声明后移入上面两份清单并改类为 declared。
var idempotencyDiscrepancyOps []string

type idemRow struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Class  string `json:"class"`
	Ref    string `json:"ref"`
	Action string `json:"action"` // 阶段 8 已做的核对；行为结论一律归阶段 9
}

// checkIdempotencyMapping 把映射表与阶段 0 清单、§九⑧ 已声明清单机械对账，返回按清单顺序的映射行。
func checkIdempotencyMapping(t *testing.T) []idemRow {
	t.Helper()
	var writes []testkit.Operation
	for _, op := range testkit.OperationRegistry() {
		if op.Method != "GET" {
			writes = append(writes, op)
		}
	}
	if len(writes) == 0 {
		t.Fatal("阶段 0 清单没有任何写端点（清单或 Method 取值有误）")
	}
	registered := map[string]bool{}
	for _, op := range writes {
		key := op.Method + " " + op.Path
		registered[key] = true
		rule, ok := idempotencyRules[key]
		if !ok {
			t.Errorf("写端点未归入 §九⑧ 任何一类: %s（§%s）", key, op.Section)
			continue
		}
		if rule.ref == "" {
			t.Errorf("%s 的映射缺依据条目", key)
		}
	}
	for key := range idempotencyRules {
		if !registered[key] {
			t.Errorf("映射表含阶段 0 清单之外的端点: %s", key)
		}
	}
	// 三份清单内的端点必须在册，且归类与清单一致（已声明 → declared，口径出入 → exception_unlisted）。
	for _, group := range []struct {
		name string
		ops  []string
		want idemClass
	}{
		{"§九⑧ 已声明例外", declaredExceptionOps, idemDeclared},
		{"§九 行内幂等声明", declaredNaturalOps, idemDeclared},
		{"口径出入", idempotencyDiscrepancyOps, idemUnlisted},
	} {
		for _, key := range group.ops {
			if !registered[key] {
				t.Errorf("%s清单里的端点不在阶段 0 清单内（路径模板需消歧或转写有误）: %s", group.name, key)
				continue
			}
			if rule := idempotencyRules[key]; rule.class != group.want {
				t.Errorf("%s清单里的端点应归 %s, got %q: %s", group.name, group.want, rule.class, key)
			}
		}
	}
	// 反向：表里的 declared / exception_unlisted 必须出自上述清单之一（不得自行新增「声明」或「出入」）。
	for _, op := range writes {
		key := op.Method + " " + op.Path
		switch class := idempotencyRules[key].class; class {
		case idemDeclared:
			if !slices.Contains(declaredExceptionOps, key) && !slices.Contains(declaredNaturalOps, key) {
				t.Errorf("映射为 declared 但不在 §九⑧ 例外清单或行内声明清单内: %s", key)
			}
		case idemUnlisted:
			if !slices.Contains(idempotencyDiscrepancyOps, key) {
				t.Errorf("映射为 exception_unlisted 但不在口径出入清单内: %s", key)
			}
		}
	}
	// 默认类的形态约束：落默认类的 PUT、/status、/tags 只能是 ②。
	for _, op := range writes {
		key := op.Method + " " + op.Path
		if class := idempotencyRules[key].class; class == idemDeclared || class == idemUnlisted {
			continue
		}
		if op.Method == "PUT" || strings.HasSuffix(op.Path, "/status") || strings.HasSuffix(op.Path, "/tags") {
			if idempotencyRules[key].class != idemOverwrite {
				t.Errorf("%s 属 PUT / 状态设置 / 标签 upsert，未声明时应归 ② 覆盖语义, got %q", key, idempotencyRules[key].class)
			}
		}
	}
	// 行为结论落位机械分区：每个写端点恰在 idemBehaviorSubtest（PR）或 idemBehaviorBlocked（不可达）之一，
	// 不得遗漏、不得重叠、不得引用清单外端点（阶段 9 第 11 类回填对账）。
	for _, op := range writes {
		key := op.Method + " " + op.Path
		_, inPR := idemBehaviorSubtest[key]
		_, inBlk := idemBehaviorBlocked[key]
		if inPR == inBlk {
			t.Errorf("写端点行为落位须恰属 PR/BLOCKED 之一（inPR=%v inBlk=%v）: %s", inPR, inBlk, key)
		}
	}
	for key := range idemBehaviorSubtest {
		if !registered[key] {
			t.Errorf("idemBehaviorSubtest 含阶段 0 清单外端点: %s", key)
		}
	}
	for key := range idemBehaviorBlocked {
		if !registered[key] {
			t.Errorf("idemBehaviorBlocked 含阶段 0 清单外端点: %s", key)
		}
	}
	rows := make([]idemRow, 0, len(writes))
	for _, op := range writes {
		rule := idempotencyRules[op.Method+" "+op.Path]
		rows = append(rows, idemRow{
			Method: op.Method, Path: op.Path, Class: string(rule.class), Ref: rule.ref,
			Action: "PR 线单次重放抽样见 idempotency_mapping；重放/并发终态结论归阶段 9（./resilience）",
		})
	}
	return rows
}

// idempotencyClassCounts 供日志汇总各类端点数。
func idempotencyClassCounts(rows []idemRow) string {
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.Class]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, " ")
}

// idemBehaviorSubtest 把 PR 可达写端点指向承接其重放/并发行为结论的 resilience 子用例
// （TestResilience_IdempotencyBehavior/<slug>，字面量名）。阶段 9 第 11 类回填：rest_rules 据此
// 以 BindBehavior 登记（结论由覆盖报告对账 resilience 子用例 go test 结果派生）。
var idemBehaviorSubtest = map[string]string{
	"POST /api/v1/admin/certificates/verify":              "post_admin_certificates_verify",
	"POST /api/v1/admin/certificates/{cert_id}/revoke":    "post_admin_certificates_cert_id_revoke",
	"PUT /api/v1/admin/customers/{id}/sales":              "put_admin_customers_id_sales",
	"POST /api/v1/admin/employees":                        "post_admin_employees",
	"PUT /api/v1/admin/employees/{id}":                    "put_admin_employees_id",
	"POST /api/v1/admin/employees/{id}/reset-password":    "post_admin_employees_id_reset_password",
	"POST /api/v1/admin/employees/{id}/status":            "post_admin_employees_id_status",
	"PUT /api/v1/admin/suppliers/{id}":                    "put_admin_suppliers_id",
	"POST /api/v1/admin/suppliers/{id}/approve":           "post_admin_suppliers_id_approve",
	"POST /api/v1/admin/suppliers/{id}/reject":            "post_admin_suppliers_id_reject",
	"POST /api/v1/admin/suppliers/{id}/status":            "post_admin_suppliers_id_status",
	"PUT /api/v1/admin/suppliers/{id}/tags":               "put_admin_suppliers_id_tags",
	"DELETE /api/v1/admin/suppliers/{id}/tags/{category}": "delete_admin_suppliers_id_tags_category",
	"POST /api/v1/auth/change-password":                   "post_auth_change_password",
	"POST /api/v1/auth/login":                             "post_auth_login",
	"POST /api/v1/auth/logout":                            "post_auth_logout",
	"POST /api/v1/auth/otp/send":                          "post_auth_otp_send",
	"POST /api/v1/auth/password-reset":                    "post_auth_password_reset",
	"POST /api/v1/auth/password-reset/otp/send":           "post_auth_password_reset_otp_send",
	"POST /api/v1/auth/refresh":                           "post_auth_refresh",
	"POST /api/v1/auth/register":                          "post_auth_register",
	"POST /api/v1/users/me/certificate/reissue":           "post_users_me_certificate_reissue",
	"PUT /api/v1/users/me/name":                           "put_users_me_name",
	"POST /api/v1/admin/coupon-templates":                 "post_admin_coupon_templates",
	"PUT /api/v1/admin/coupon-templates/{id}":             "put_admin_coupon_templates_id",
	"DELETE /api/v1/admin/coupon-templates/{id}":          "delete_admin_coupon_templates_id",
	"POST /api/v1/admin/coupons/issue":                    "post_admin_coupons_issue",
	"POST /api/v1/admin/media":                            "post_admin_media",
	"POST /api/v1/admin/media/presign":                    "post_admin_media_presign",
	"POST /api/v1/admin/products":                         "post_admin_products",
	"PUT /api/v1/admin/products/{id}":                     "put_admin_products_id",
	"DELETE /api/v1/admin/products/{id}":                  "delete_admin_products_id",
	"POST /api/v1/admin/products/{id}/status":             "post_admin_products_id_status",
	"POST /api/v1/sales/coupons/issue":                    "post_sales_coupons_issue",
	"POST /api/v1/cashier/{payment_no}/cancel":            "post_cashier_payment_no_cancel",
	"POST /api/v1/cashier/{payment_no}/confirm":           "post_cashier_payment_no_confirm",
	"POST /api/v1/orders":                                 "post_orders",
	"PUT /api/v1/orders/{id}/assignment":                  "put_orders_id_assignment",
	"POST /api/v1/orders/{id}/cancel":                     "post_orders_id_cancel",
	"POST /api/v1/orders/{id}/contract/signatures":        "post_orders_id_contract_signatures",
	"POST /api/v1/orders/{id}/payments":                   "post_orders_id_payments",
	"POST /api/v1/sourcing/{id}/bids":                     "post_sourcing_id_bids",
	"POST /api/v1/conversations/{id}/read":                "post_conversations_id_read",
	"POST /api/v1/notifications/read-all":                 "post_notifications_read_all",
	"POST /api/v1/notifications/{id}/read":                "post_notifications_id_read",
}

// idemBehaviorBlocked 是行为结论需截止后状态/故障注入的写端点（PR 线不可达）：落位 profile + 解锁依赖。
// 阶段 12 ./timetravel 与 ./disruptive 执行后回填。
var idemBehaviorBlocked = map[string]struct{ profile, dependency string }{
	"POST /api/v1/orders/{id}/production":  {"./timetravel", "需 SUPPLIER_SELECTED 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/progress":    {"./timetravel", "需 IN_PRODUCTION 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/qc":          {"./timetravel", "需 IN_PRODUCTION 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/shipment":    {"./timetravel", "需 QC_PASSED 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/shipment/bl": {"./timetravel", "需 QC_PASSED 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/acceptance":  {"./timetravel", "需 SHIPPED 截止后状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/orders/{id}/media/presign": {"./timetravel", "qc_report 须 IN_PRODUCTION、bl 须 QC_PASSED；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/admin/ops/stuck-orders/{id}/finish": {"./timetravel", "命中行须 shipped_at 回拨 >30d；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/sourcing/{id}/select":               {"./timetravel", "需寻源截止后 UNDER_REVIEW 状态；阶段 12 ./timetravel 执行后回填"},
	"POST /api/v1/admin/ops/saga-compensations/{id}/replay": {"./disruptive", "须注入 Saga 补偿失败死信；阶段 12 ./disruptive 执行后回填"},
	"POST /api/v1/admin/ops/notify-svc/dead-letters/{id}/replay":   {"./disruptive", "须注入真实消费死信；阶段 12 ./disruptive 执行后回填"},
	"POST /api/v1/admin/ops/order-svc/dead-letters/{id}/replay":    {"./disruptive", "须注入真实消费死信；阶段 12 ./disruptive 执行后回填"},
	"POST /api/v1/admin/ops/product-svc/dead-letters/{id}/replay":  {"./disruptive", "须注入真实消费死信；阶段 12 ./disruptive 执行后回填"},
	"POST /api/v1/admin/ops/sourcing-svc/dead-letters/{id}/replay": {"./disruptive", "须注入真实消费死信；阶段 12 ./disruptive 执行后回填"},
	"POST /api/v1/admin/ops/user-svc/dead-letters/{id}/replay":     {"./disruptive", "须注入真实发布死信；阶段 12 ./disruptive 执行后回填"},
}
