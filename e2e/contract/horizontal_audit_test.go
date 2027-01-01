package contract

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.4 C.6 审计行（L17–L20）与 gateway 自身审计 GW16①–⑤。
// GC46 禁入日志与脱敏一行属阶段 10（observability），本文件不实现。

func TestContract_HorizontalAudit(t *testing.T) {
	s := setupContract(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	since := time.Now().Add(-10 * time.Minute)

	// L17/L18/L20：写操作在 ES logs-audit-* 查到 action+service+resource+result，四字段齐备。
	t.Run("l17_l18_l20_write_audit", func(t *testing.T) {
		name := "audit-tpl-" + s.f.ClientMsgID()
		resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/coupon-templates", map[string]any{
			"name": name, "discount_rate": "0.10", "category_scope": []string{"bone-china"},
			"valid_from":   time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
			"valid_to":     time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
			"target_scope": "all_customer",
		}, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		tplID := mapOf(t, resp)["id"].(string)
		docs, err := kit.WaitAuditLog(ctx, "券模板创建审计", tplID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "product-svc", "action": "coupon_template_create",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("券模板创建审计: %v", err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		d := docs[0]
		if d["result"] != "success" {
			t.Fatalf("L19 result = %v, want success", d["result"])
		}
		resource, _ := d["resource"].(string)
		if !strings.Contains(resource, ":") || !strings.Contains(resource, tplID) {
			t.Fatalf("L20 resource 须为 {type}:{id} 且含业务 ID: %q", resource)
		}
		if d["user_id"] != s.admin.UserID {
			t.Fatalf("审计 user_id 须为发起人: %v", d["user_id"])
		}
		if err := kit.RecordL18Retrieval(docs, "product-svc", "coupon_template_create", "success", map[string]string{
			"trace_id": resp.RequestTraceID, "service": "product-svc", "action": "coupon_template_create", "result": "success",
		}); err != nil {
			t.Fatalf("登记 coupon_template_create: %v", err)
		}
	})

	// L19 负向 result：价格复核失败须落 price_mismatch（不只断言 HTTP）。
	t.Run("l19_negative_result", func(t *testing.T) {
		items := s.itemsFor(t, s.res.product, fx.CustomerA.RegionID)
		items[0].SnapshotPrice = "0.01"
		resp, err := testkit.CreateOrderRaw(ctx, fx.CustomerA, items, nil, nil,
			"e2e audit neg "+kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40002})
		docs, err := kit.WaitAuditLog(ctx, "价格复核失败审计", resp.RequestTraceID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "order-svc", "result": "price_mismatch",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("L19 price_mismatch 审计: %v", err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
	})

	// GW16①：gateway 自身产生的 401/403 → auth_failed / result=rejected / resource=- / 附 http_status。
	t.Run("gw16_auth_failed", func(t *testing.T) {
		// 401：gateway 自有受保护端点无 token。
		resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/dashboard", nil, "", jsonAccept())
		testkit.ExpectStatus(t, resp, http.StatusUnauthorized)
		docs, err := kit.WaitAuditLog(ctx, "gateway auth_failed 401", resp.RequestTraceID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "gateway", "action": "auth_failed",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("GW16① 401 审计: %v", err)
		}
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		if docs[0]["result"] != "rejected" || docs[0]["resource"] != "-" {
			t.Fatalf("GW16① result/resource 不符: %v / %v", docs[0]["result"], docs[0]["resource"])
		}
		if hs, _ := docs[0]["http_status"].(string); hs != "401" {
			if hsf, _ := docs[0]["http_status"].(float64); hsf != 401 {
				t.Fatalf("GW16① 须附 http_status=401, got %v", docs[0]["http_status"])
			}
		}
		// 403：gateway 页面路由角色不符（/supplier 对 customer）。
		resp = s.doHdr(t, fx.CustomerA, http.MethodGet, "/supplier", nil, "", jsonAccept())
		testkit.ExpectStatus(t, resp, http.StatusForbidden)
		docs, err = kit.WaitAuditLog(ctx, "gateway auth_failed 403", resp.RequestTraceID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "gateway", "action": "auth_failed",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("GW16① 403 审计: %v", err)
		}
		if docs[0]["result"] != "rejected" {
			t.Fatalf("GW16① 403 result = %v, want rejected", docs[0]["result"])
		}
	})

	// GW16① 负向：经反代得到的下游 401/403 不产生 gateway 的 auth_failed 行。
	// 正向对照 = 上一条 gateway 自有路由 403 确已落 auth_failed。
	t.Run("gw16_proxied_rejection_not_gateway_audit", func(t *testing.T) {
		// 须选**非页面表**的受保护路由：页面表路由由 gateway 自己的 M5 门禁拒绝（属 GW16① 正向），
		// 只有非页面路由的角色拒绝才由下游产生。POST /admin/coupon-templates 在路由表 Page=false。
		resp := s.doHdr(t, fx.CustomerA, http.MethodPost, "/api/v1/admin/coupon-templates",
			map[string]any{"name": "should-be-denied-" + s.f.ClientMsgID()}, "", jsonAccept())
		testkit.ExpectStatus(t, resp, http.StatusForbidden)
		// 正向对照：同一批内 gateway 自有路由的角色拒绝确已落 auth_failed（证明采集链路通、
		// 不是「ES 还没收到」造成的假负向）。
		own := s.doHdr(t, fx.CustomerA, http.MethodGet, "/supplier", nil, "", jsonAccept())
		testkit.ExpectStatus(t, own, http.StatusForbidden)
		if _, err := kit.WaitAuditLog(ctx, "gateway 自有路由 403 正向对照", own.RequestTraceID, map[string]string{
			"trace_id": own.RequestTraceID, "service": "gateway", "action": "auth_failed",
		}, since, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("正向对照未成立，负向断言无意义: %v", err)
		}
		docs, err := kit.ESAuditSearch(ctx, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "gateway", "action": "auth_failed",
		}, since, 50)
		if err != nil {
			t.Fatalf("ES 检索: %v", err)
		}
		if len(docs) != 0 {
			t.Fatalf("反代下游 403 不得产生 gateway auth_failed 行, got %d", len(docs))
		}
	})

	// GW16④：审计查询本身 → action=audit_query / resource=- / result=success。
	t.Run("gw16_audit_query", func(t *testing.T) {
		resp := s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		docs, err := kit.WaitAuditLog(ctx, "审计查询自身留痕", resp.RequestTraceID, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "gateway", "action": "audit_query",
		}, since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("GW16④ 审计: %v", err)
		}
		if docs[0]["resource"] != "-" || docs[0]["result"] != "success" {
			t.Fatalf("GW16④ resource/result 不符: %v / %v", docs[0]["resource"], docs[0]["result"])
		}
	})

	// GW16②（ratelimit_exceeded）由限流契约用例触发并在该用例内检索；
	// GW16③（proxy_upstream_error）与⑤（stats_fallback）须真实上游故障 → ./disruptive。
	t.Run("gw16_disruptive_blocked", func(t *testing.T) {
		if err := kit.BindBlocked("E2E-CT-H-GW16-3", http.MethodGet, "/api/v1/dashboard", "./disruptive",
			"GW16③ proxy_upstream_error 与⑤ stats_fallback 须停下游/注入未登记 gRPC code（阶段 12）"); err != nil {
			t.Fatalf("BindBlocked: %v", err)
		}
	})
}
