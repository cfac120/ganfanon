package observability

import (
	"bufio"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestObservability_L18Reconciliation 是阶段 10 完成判据「L17–L20 覆盖表每行有实际检索结果，
// 或登记依据充分的 N/A」的 action 级机械对账（L18 登记 86 项 (service,action)，唯一源 =
// requirements.md §3.1 L18）。每项处置五类之一：
//   - here：本轮 observability 用例真实触发并经 ES 检索断言（l18_retrieval 状态记录为证）；
//   - covered_by：本轮 journey/contract/resilience 的点名用例触发并已检索 ES；
//     引用须为真实声明的顶层用例，且该用例的状态文件须含对应 l18_retrieval 记录；
//   - integration：普通黑盒无法稳定构造的精确竞态，由同 commit 直接证据逐轮承接；
//   - na：依据充分的 N/A（perm_changed——L18 原文：单角色模型 U7 下无独立权限入口，不单独产出）；
//   - blocked：截止后或 disruptive 专属，写落位 profile 与解锁条件（阶段 12 回填）。
//
// 本用例自身触发并检索 gateway auth_failed / audit_query（其余 here 项读 sibling 用例的状态记录）。
// zz_ 前缀保证在包内最后运行。covered_by 同时读取本轮其他三个套件的状态记录；
// 缺少实际检索记录的引用一律失败，不以测试名存在或阶段 14 的未来对账代替当前证据。
const orderIntegrationEvidenceCmd = "cd services/order-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=12m -run '^(TestRedeemTransient_QueryAndRetry|TestCancel_PaymentRace|TestCancelRefund_DoublePathConcurrent)$' ./internal/integration"

// l18GroupHeader 定位需求 L18 行的服务分组标题（`**svc（承载条目）**：`）。
var l18GroupHeader = regexp.MustCompile(`\*\*([a-z-]+)（[^）]*）\*\*：`)

// l18ActionToken 匹配 L18 行内反引号包裹的 action 形态记号。
var l18ActionToken = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// l18ProseTokens 是 L18 行说明文字里引用、但不是本组 action 的记号（2027-01-01 逐组核对）：
// `service` / `dead_letter`（同名先例与「按行内 service 区分」的说明）、`operator_id`（附加字段）、
// `resource`（L20 口径引用）、`category_list` / `user_directory_fallback`（跨组「同款」引用）。
// 新增说明引用须显式登记于此；新增真实 action 则须同步本用例登记表。
var l18ProseTokens = map[string]bool{
	"service": true, "dead_letter": true, "operator_id": true,
	"resource": true, "category_list": true, "user_directory_fallback": true,
}

// assertL18MatchesRequirements 按服务分组双向对账需求 L18 行与本用例登记表（唯一源 = 需求文档）：
// 登记表每项须出现在需求 L18 的该服务分组中（需求删 / 改名 / 移组即失败）；需求该分组出现的
// action 形态记号须在登记表内或属 l18ProseTokens（需求新增 action 即失败，强制同步本表）。
func assertL18MatchesRequirements(t *testing.T, repoRoot string, table map[string]map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "docs", "superpowers", "requirements.md"))
	if err != nil {
		t.Fatalf("读需求文档: %v", err)
	}
	var line string
	for _, l := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(l, "| L18 |") {
			continue
		}
		if line != "" {
			t.Fatalf("需求文档 L18 行不唯一")
		}
		line = l
	}
	if line == "" {
		t.Fatalf("需求文档缺 L18 行（唯一源不可读）")
	}
	locs := l18GroupHeader.FindAllStringSubmatchIndex(line, -1)
	if len(locs) != len(table) {
		t.Fatalf("需求 L18 应有 %d 个服务分组, got %d", len(table), len(locs))
	}
	groups := map[string]string{}
	for i, loc := range locs {
		svc := line[loc[2]:loc[3]]
		end := len(line)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		if _, dup := groups[svc]; dup {
			t.Fatalf("需求 L18 分组重复: %s", svc)
		}
		groups[svc] = line[loc[1]:end]
	}
	for svc, want := range table {
		body, ok := groups[svc]
		if !ok {
			t.Fatalf("需求 L18 缺 %s 分组", svc)
		}
		got := map[string]bool{}
		for _, m := range l18ActionToken.FindAllStringSubmatch(body, -1) {
			got[m[1]] = true
		}
		for action := range want {
			if !got[action] {
				t.Fatalf("L18 %s/%s 在需求 L18 该服务分组中不存在（需求已删除 / 改名 / 移组，须同步登记表）", svc, action)
			}
		}
		for token := range got {
			if want[token] || l18ProseTokens[token] {
				continue
			}
			t.Fatalf("需求 L18 的 %s 组出现未登记的 action 记号 %q（新增 action 须同步本表；说明文字引用须加入 l18ProseTokens）", svc, token)
		}
	}
}

func TestObservability_L18Reconciliation(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()

	type entry struct {
		service, action string
		disposition     string // here | covered_by | integration | na | blocked
		ref             string // covered_by: 顶层用例名；integration: 直接证据组|用例|原因；na: 依据；blocked: profile|依赖
	}
	entries := []entry{
		// user-svc（U11，23 项）
		{"user-svc", "register", "here", ""},
		{"user-svc", "login", "here", ""},
		{"user-svc", "otp_send", "here", ""},
		{"user-svc", "login_locked", "blocked", "./disruptive|login_locked 只在同一 IP 凭证错误累计 ≥20 后触发（E10⑬），会锁死共享 IP 900s，普通套件不得构造；解锁：排全部套件末尾触发 IP 锁并检索 quota_exceeded 审计"},
		{"user-svc", "refresh", "covered_by", "TestJourney_IDN006"},
		{"user-svc", "change_password", "here", ""},
		{"user-svc", "role_changed", "covered_by", "TestJourney_IDN007"},
		{"user-svc", "perm_changed", "na", "L18：单角色模型 U7 下无独立权限入口，等价于 role_changed、不单独产出（2026-10-25 登记）"},
		{"user-svc", "sales_assign", "here", ""},
		{"user-svc", "staff_manage", "here", ""},
		{"user-svc", "supplier_master_changed", "covered_by", "TestContract_RESTContract"},
		{"user-svc", "supplier_tag_changed", "covered_by", "TestContract_RESTContract"},
		{"user-svc", "user_name_changed", "covered_by", "TestContract_RESTContract"},
		{"user-svc", "supplier_registration_submitted", "covered_by", "TestJourney_IDN002"},
		{"user-svc", "supplier_review_approved", "covered_by", "TestContract_HorizontalAuditL19"},
		{"user-svc", "supplier_review_rejected", "covered_by", "TestJourney_IDN007"},
		{"user-svc", "supplier_enabled", "covered_by", "TestJourney_IDN007"},
		{"user-svc", "employee_password_reset", "covered_by", "TestContract_HorizontalAuditL19"},
		{"user-svc", "password_reset", "covered_by", "TestJourney_IDN004"},
		{"user-svc", "reissue_cert", "covered_by", "TestJourney_IDN005"},
		{"user-svc", "ops_replay", "blocked", "./disruptive|user-svc 死信须注入消费失败（阶段 12）；解锁：真实死信后 ops replay 并检索 dead_letter:{id} 审计"},
		{"user-svc", "revoke_cert", "covered_by", "TestJourney_IDN005"},
		{"user-svc", "verify_cert", "covered_by", "TestContract_RESTContract"},
		// product-svc（PR11，13 项）
		{"product-svc", "product_create", "here", ""},
		{"product-svc", "product_update", "covered_by", "TestJourney_ProductCRUD"},
		{"product-svc", "product_delete", "covered_by", "TestJourney_ProductDelete"},
		{"product-svc", "media_upload", "here", ""},
		{"product-svc", "coupon_template_create", "covered_by", "TestContract_HorizontalAudit"},
		{"product-svc", "coupon_template_update", "covered_by", "TestContract_RESTContract"},
		{"product-svc", "issue_coupon", "covered_by", "TestContract_HorizontalAuditL19"},
		{"product-svc", "validate_coupon", "covered_by", "TestJourney_CouponIssueUseRedeem"},
		{"product-svc", "redeem_coupon", "covered_by", "TestJourney_CouponIssueUseRedeem"},
		{"product-svc", "rollback_coupon", "covered_by", "TestContract_RESTContract"},
		{"product-svc", "presign", "here", ""},
		{"product-svc", "category_list", "blocked", "./disruptive|PR3 分类语言取数出站兜底审计仅在 ListUsersByIDs 失败时落（E11 fellBack=true）；解锁：停 user-svc 构造目录失败后检索 resource=- / result=failed 审计（阶段 12）"},
		{"product-svc", "ops_replay", "blocked", "./disruptive|product-svc 消费死信须注入（阶段 12）；解锁：真实死信后 ops replay 并检索审计"},
		// ca-svc（CA6/CT7，6 项）
		{"ca-svc", "issue_cert", "here", ""},
		{"ca-svc", "verify_cert", "here", ""},
		{"ca-svc", "revoke_cert", "covered_by", "TestContract_RESTContract"},
		{"ca-svc", "contract_render", "here", ""},
		{"ca-svc", "sign_contract", "here", ""},
		{"ca-svc", "void_contract", "covered_by", "TestContract_RESTContract"},
		// payment-svc（PAY14，6 项）
		{"payment-svc", "create_payment", "covered_by", "TestContract_RESTContract"},
		{"payment-svc", "confirm_payment", "covered_by", "TestContract_RESTContract"},
		{"payment-svc", "close_payment", "covered_by", "TestContract_RESTContract"},
		{"payment-svc", "refund_payment", "covered_by", "TestContract_RESTContract"},
		{"payment-svc", "reopen_exhausted", "covered_by", "TestContract_RESTContract"},
		{"payment-svc", "idem_replay_hit", "covered_by", "TestResilience_ConfirmIdempotency"},
		// sourcing-svc（S19，7 项）
		{"sourcing-svc", "create_sourcing", "covered_by", "TestJourney_SourcingOpenQuotes"},
		{"sourcing-svc", "submit_bid", "covered_by", "TestContract_RESTContract"},
		{"sourcing-svc", "update_bid", "covered_by", "TestContract_RESTContract"},
		{"sourcing-svc", "close_bidding", "blocked", "./timetravel|截止判定须回拨 deadline（阶段 12）；解锁：截止转评审后检索 close_bidding 审计"},
		{"sourcing-svc", "select_supplier", "blocked", "./timetravel|选定须截止后 UNDER_REVIEW（阶段 12）；解锁：选定后检索 select_supplier 审计"},
		{"sourcing-svc", "cancel_sourcing", "covered_by", "TestJourney_NotifySourcingCancelled33"},
		{"sourcing-svc", "ops_replay", "blocked", "./disruptive|sourcing-svc 死信须注入（阶段 12）；解锁：真实死信后 ops replay 并检索审计"},
		// order-svc（CR8/OR12/FF11/EV10，20 项）
		{"order-svc", "create_order", "here", ""},
		{"order-svc", "create_payment", "here", ""},
		{"order-svc", "readonly_reject", "here", ""},
		{"order-svc", "submit_signature", "here", ""},
		{"order-svc", "advance_order", "covered_by", "TestJourney_ORD001"},
		{"order-svc", "cancel_order", "covered_by", "TestJourney_PAY002"},
		{"order-svc", "saga_compensate", "blocked", "./disruptive|补偿失败须注入（阶段 12）；解锁：Saga 补偿失败后检索 saga_compensate 审计"},
		{"order-svc", "start_production", "blocked", "./timetravel|须 SUPPLIER_SELECTED 后指派监造（阶段 12）；解锁：生产开始后检索 start_production 审计"},
		{"order-svc", "record_qc", "blocked", "./timetravel|须 IN_PRODUCTION（阶段 12）；解锁：质检录入后检索 record_qc 审计"},
		{"order-svc", "record_shipping", "blocked", "./timetravel|须 QC_PASSED（阶段 12）；解锁：出运后检索 record_shipping 审计"},
		{"order-svc", "order_staff_assigned", "covered_by", "TestResilience_IdempotencyBehavior"},
		{"order-svc", "auto_cancel_stuck", "blocked", "./timetravel|EV8 卡单须回拨 created_at 等（阶段 12）；解锁：自动取消后检索 auto_cancel_stuck 审计"},
		{"order-svc", "auto_refund_after_cancel", "integration", "order-integration|TestCancelRefund_DoublePathConcurrent|支付成功与订单取消的精确竞态无法由普通黑盒稳定构造；同 commit 集成断言 auto_refund_after_cancel 审计恰 1"},
		{"order-svc", "auto_refund_after_completed", "blocked", "./timetravel|人工完结竞态新付款须回拨 shipped_at >30d（阶段 12）；解锁：完结后迟到付款自动退款并检索审计"},
		{"order-svc", "manual_finish", "blocked", "./timetravel|须回拨 shipped_at >30d（阶段 12）；解锁：人工完结后检索 manual_finish 审计"},
		{"order-svc", "ops_replay", "blocked", "./disruptive|order-svc 死信/saga replay 须注入（阶段 12）；解锁：真实重放后检索 ops_replay 审计"},
		{"order-svc", "event_consumed", "covered_by", "TestJourney_ORD001"},
		{"order-svc", "dead_letter", "blocked", "./disruptive|消费重试耗尽须注入（阶段 12）；解锁：真实死信落盘后检索 dead_letter 审计"},
		{"order-svc", "presign", "blocked", "./timetravel|订单媒体预签名成功分支须 IN_PRODUCTION/QC_PASSED（阶段 12）；解锁： qc_report/bl 预签名后检索 presign 审计"},
		{"order-svc", "media_upload", "blocked", "./timetravel|订单媒体回流须 IN_PRODUCTION/QC_PASSED（阶段 12）；解锁：回流后检索 media_upload 审计"},
		// notify-svc（N38，6 项）
		{"notify-svc", "notify_deliver", "here", ""},
		{"notify-svc", "email_attachment_failed", "blocked", "./timetravel|#16 附件下载失败须截止后提单链路（阶段 12）；解锁：附件失败后检索 url_expired/download_failed 审计"},
		{"notify-svc", "target_roles_resolve_failed", "blocked", "./disruptive|#22 目录解析失败须停 user-svc（阶段 12）；解锁：目录失败后检索 target_roles_resolve_failed 审计"},
		{"notify-svc", "dead_letter", "blocked", "./disruptive|notify 消费死信须注入（阶段 12）；解锁：真实死信后检索 dead_letter 审计"},
		{"notify-svc", "ops_replay", "blocked", "./disruptive|notify 死信人工重放须注入（阶段 12）；解锁：重放后检索 ops_replay 审计"},
		{"notify-svc", "user_directory_fallback", "blocked", "./disruptive|握手/会话列表目录兜底须停 user-svc（阶段 12）；解锁：目录失败后检索 resource=- / result=failed 审计"},
		// gateway（GW16，5 项）
		{"gateway", "auth_failed", "here", ""},
		{"gateway", "ratelimit_exceeded", "covered_by", "TestContract_RateLimitContract"},
		{"gateway", "proxy_upstream_error", "blocked", "./disruptive|须真实上游故障（阶段 12）；解锁：停下游后检索 proxy_upstream_error 审计"},
		{"gateway", "audit_query", "here", ""},
		{"gateway", "stats_fallback", "blocked", "./disruptive|须注入未登记 gRPC code（阶段 12）；解锁：Stats 出站命中未登记 code 后检索 stats_fallback 审计"},
	}

	// 登记表机械校验：86 项、(service,action) 唯一、处置合法。
	if len(entries) != 86 {
		t.Fatalf("L18 登记表须 86 项（requirements L18 合计）, got %d", len(entries))
	}
	seen := map[string]bool{}
	for _, e := range entries {
		key := e.service + "/" + e.action
		if seen[key] {
			t.Fatalf("L18 登记表重复: %s", key)
		}
		seen[key] = true
		switch e.disposition {
		case "here", "covered_by", "integration", "na", "blocked":
		default:
			t.Fatalf("%s 处置非法: %q", key, e.disposition)
		}
		if (e.disposition == "covered_by" || e.disposition == "integration" || e.disposition == "na") && e.ref == "" {
			t.Fatalf("%s %s 缺用例引用或依据", key, e.disposition)
		}
		if e.disposition == "blocked" && !strings.Contains(e.ref, "|") {
			t.Fatalf("%s blocked 须写 profile|依赖", key)
		}
	}

	// 需求源漂移门：登记表须与 requirements.md §3.1 L18 行逐组双向一致（唯一源 = 需求文档）。
	tableByService := map[string]map[string]bool{}
	for _, e := range entries {
		if tableByService[e.service] == nil {
			tableByService[e.service] = map[string]bool{}
		}
		tableByService[e.service][e.action] = true
	}
	assertL18MatchesRequirements(t, kit.Cfg.RepoRoot, tableByService)

	// 本用例自身触发并检索 gateway auth_failed / audit_query（here 项凭证在登记后统一读取）。
	bootstrap, err := testkit.BootstrapAdmin(kit)
	if err != nil {
		t.Fatalf("引导管理员: %v", err)
	}
	since := time.Now().Add(-10 * time.Minute)
	anonResp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/dashboard",
		Header: http.Header{"Accept": []string{"application/json"}},
	})
	if err != nil {
		t.Fatalf("匿名 dashboard: %v", err)
	}
	testkit.ExpectStatus(t, anonResp, http.StatusUnauthorized)
	authDocs, err := kit.WaitAuditLog(ctx, "gateway auth_failed", anonResp.RequestTraceID, map[string]string{
		"trace_id": anonResp.RequestTraceID, "service": "gateway", "action": "auth_failed",
	}, since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("auth_failed 检索: %v", err)
	}
	expectAuditField(t, authDocs[0], "result", "rejected")
	expectAuditField(t, authDocs[0], "resource", "-")
	mustSave(t, kit, "gateway", "auth_failed", map[string]string{"trace_id": anonResp.RequestTraceID}, "rejected")
	queryResp, err := bootstrap.Do(ctx, testkit.RequestSpec{
		Method: http.MethodGet, Path: "/api/v1/admin/audit-logs?page=1&page_size=20",
	})
	if err != nil {
		t.Fatalf("审计查询: %v", err)
	}
	testkit.ExpectStatus(t, queryResp, http.StatusOK)
	queryDocs, err := kit.WaitAuditLog(ctx, "gateway audit_query", queryResp.RequestTraceID, map[string]string{
		"trace_id": queryResp.RequestTraceID, "service": "gateway", "action": "audit_query",
	}, since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("audit_query 检索: %v", err)
	}
	expectAuditField(t, queryDocs[0], "result", "success")
	expectAuditField(t, queryDocs[0], "resource", "-")
	mustSave(t, kit, "gateway", "audit_query", map[string]string{"trace_id": queryResp.RequestTraceID}, "success")
	// here 项凭证：本轮 observability 用例（含本用例）的 l18_retrieval 状态记录（真实 ES 检索后登记）。
	retrieved := readL18Retrievals(t, kit.Cfg.EvidenceDir)

	// covered_by 引用须为真实声明的顶层用例（journey/contract/resilience）。
	declared := declaredTopLevelTests(t, kit.Cfg.RepoRoot, []string{"journey", "contract", "resilience"})
	integrationLog, integrationPass, err := kit.VerifyDirectEvidenceGroup("order-integration", orderIntegrationEvidenceCmd, "TestCancelRefund_DoublePathConcurrent")
	if err != nil {
		t.Fatalf("auto_refund_after_cancel 同 commit 集成证据: %v", err)
	}
	if err := kit.SaveState(testkit.StateCurrent, "l18_integration", "order-svc/auto_refund_after_cancel", map[string]any{
		"evidence_level": "INTEGRATION", "group": "order-integration", "test": "TestCancelRefund_DoublePathConcurrent",
		"evidence": integrationLog, "top_level_pass": integrationPass,
		"reason": "支付成功与订单取消的精确竞态无法由普通黑盒稳定构造；集成断言 auto_refund_after_cancel 审计恰 1",
	}); err != nil {
		t.Fatalf("登记 auto_refund_after_cancel 集成证据: %v", err)
	}

	counts := map[string]int{}
	for _, e := range entries {
		key := e.service + "/" + e.action
		counts[e.disposition]++
		switch e.disposition {
		case "here":
			if !hasL18Retrieval(retrieved[key], "TestObservability_") {
				t.Fatalf("L18 %s 标 here 但本轮 observability 无 l18_retrieval 检索记录", key)
			}
		case "covered_by":
			if !declared[e.ref] {
				t.Fatalf("L18 %s covered_by 引用 %s 不是真实声明的顶层用例", key, e.ref)
			}
			if !hasL18Retrieval(retrieved[key], e.ref) {
				t.Fatalf("L18 %s covered_by 引用 %s 但本轮该用例无实际 ES 检索记录", key, e.ref)
			}
		case "integration":
			if !strings.Contains(e.ref, "order-integration|TestCancelRefund_DoublePathConcurrent|") {
				t.Fatalf("L18 %s integration 未绑定本轮已核验的直接证据", key)
			}
		}
	}
	if err := kit.SaveState(testkit.StateCurrent, "l18_reconciliation", "L18", map[string]any{
		"total": len(entries), "here": counts["here"], "covered_by": counts["covered_by"], "integration": counts["integration"],
		"na": counts["na"], "blocked": counts["blocked"],
		"na_items":       []string{"user-svc/perm_changed"},
		"backfill_stage": "blocked 项阶段 12 回填；covered_by 均已核验本轮实际 ES 检索记录",
	}); err != nil {
		t.Fatalf("写对账证据: %v", err)
	}
	t.Logf("L18 对账通过：86 项 = here %d + covered_by %d + integration %d + na %d + blocked %d",
		counts["here"], counts["covered_by"], counts["integration"], counts["na"], counts["blocked"])
}

type l18Retrieval struct {
	testName string
	result   string
}

// readL18Retrievals 返回 service/action 到本轮实际检索记录（含顶层用例名与 result）的映射。
func readL18Retrievals(t *testing.T, evidenceDir string) map[string][]l18Retrieval {
	t.Helper()
	out := map[string][]l18Retrieval{}
	for _, prefix := range []string{"TestJourney_", "TestContract_", "TestResilience_", "TestObservability_"} {
		files, err := filepath.Glob(filepath.Join(evidenceDir, prefix+"*.state.jsonl"))
		if err != nil {
			t.Fatalf("glob 状态证据: %v", err)
		}
		for _, path := range files {
			testName := strings.TrimSuffix(filepath.Base(path), ".state.jsonl")
			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("打开状态证据: %v", err)
			}
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1024*1024), 1024*1024)
			for sc.Scan() {
				var rec struct {
					Name       string          `json:"name"`
					BusinessID string          `json:"business_id"`
					Value      json.RawMessage `json:"value"`
				}
				if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
					_ = f.Close()
					t.Fatalf("解析状态证据 %s: %v", path, err)
				}
				if rec.Name != "l18_retrieval" {
					continue
				}
				var value struct {
					Service string `json:"service"`
					Action  string `json:"action"`
					Result  string `json:"result"`
				}
				if err := json.Unmarshal(rec.Value, &value); err != nil {
					_ = f.Close()
					t.Fatalf("状态证据 %s 的 L18 value 非对象: %v", path, err)
				}
				if rec.BusinessID == "" || value.Service == "" || value.Action == "" || value.Result == "" ||
					rec.BusinessID != value.Service+"/"+value.Action {
					_ = f.Close()
					t.Fatalf("状态证据 %s 含不完整 L18 检索记录", path)
				}
				key := value.Service + "/" + value.Action
				out[key] = append(out[key], l18Retrieval{testName: testName, result: value.Result})
			}
			if err := sc.Err(); err != nil {
				_ = f.Close()
				t.Fatalf("读状态证据: %v", err)
			}
			_ = f.Close()
		}
	}
	return out
}

func hasL18Retrieval(records []l18Retrieval, testName string) bool {
	for _, rec := range records {
		if rec.testName == testName || (strings.HasSuffix(testName, "_") && strings.HasPrefix(rec.testName, testName)) {
			return true
		}
	}
	return false
}

// declaredTopLevelTests 解析指定 e2e 包的 _test.go，返回顶层用例名集合（covered_by 引用校验）。
func declaredTopLevelTests(t *testing.T, repoRoot string, dirs []string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join(repoRoot, "e2e", dir, "*_test.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("找不到 e2e/%s 的测试源文件: %v", dir, err)
		}
		for _, file := range files {
			f, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Fatalf("解析 %s: %v", file, err)
			}
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") || len(fd.Type.Params.List) != 1 {
					continue
				}
				if star, ok := fd.Type.Params.List[0].Type.(*ast.StarExpr); ok {
					if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "T" {
						out[fd.Name.Name] = true
					}
				}
			}
		}
	}
	return out
}
