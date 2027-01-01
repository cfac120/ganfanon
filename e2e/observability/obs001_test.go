package observability

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// TestObservability_OBS001SuccessChain 是 03 阶段 10 OBS-001：选一个触发 Outbox/Kafka 的订单动作
// （合同签章 → contract.signed → notify 消费 → #6 inbox），按 ①–⑥ 全链验证观测接线。
// 拓扑判据以动作的真实调用拓扑为准（OT4：消费端恢复 parent 并建 <topic> process consumer span；
// 计划括注已按现行 OT4 更正，consumer span 与其后续 gRPC span 均纳入父子关系断言）。
func TestObservability_OBS001SuccessChain(t *testing.T) {
	s := newSetup(t)
	ctx, kit, obs := s.ctx, s.kit, s.obs

	// 备数：下单（PENDING）→ 取合同。签章是唯一触发动作，其入站 trace 贯穿同步与异步段。
	items := s.itemsFor(t, s.product, s.customer.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, s.customer, items, nil, nil, "e2e obs order "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}

	// ① testkit 生成合法 W3C traceparent 随请求头发送；记录 32 位小写 hex trace ID 与业务 ID。
	// 成功响应体不保证含 trace_id——trace ID 取自注入的 traceparent，不从响应取。
	tp := testkit.GenerateTraceparent()
	if !testkit.ValidateTraceparent(tp) {
		t.Fatalf("生成的 traceparent 非法")
	}
	traceID := testkit.TraceIDFromTraceparent(tp)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(traceID) {
		t.Fatalf("trace ID 须 32 位小写 hex, got 长度 %d", len(traceID))
	}

	// ⑤ 动作前指标基线（order-svc 的签章路由模板 200 系列）。
	const sigPath = "/api/v1/orders/:id/contract/signatures"
	sigQuery := httpCountQuery("order-svc:8083", http.MethodPost, sigPath, "200")
	before, err := promSeriesValue(ctx, kit, sigQuery)
	if err != nil {
		t.Fatalf("读签章指标基线: %v", err)
	}

	// 签章（真实客户私钥双层哈希签名，显式 traceparent 注入）。
	sig, err := testkit.ContractSign(s.customer.RSAKey, cv.DocumentHash)
	if err != nil {
		t.Fatalf("合同签名: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"cert_id": s.customer.CertID, "document_hash": cv.DocumentHash, "signature": sig})
	signResp, err := s.customer.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/contract/signatures",
		Body: body, Header: http.Header{"Content-Type": []string{"application/json"}},
		BusinessID: of.OrderID, Traceparent: tp,
	})
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	var sv struct {
		Verified bool `json:"verified"`
	}
	testkit.DecodeJSON(t, signResp, &sv)
	if !sv.Verified {
		t.Fatalf("签章应 verified=true")
	}
	if signResp.RequestTraceID != traceID {
		t.Fatalf("请求注入的 trace ID 与记录不符")
	}

	// 异步段业务 marker：#6（contract.signed）inbox 到达绑定销售（Outbox→Kafka→notify 真实投递）。
	if _, err := testkit.WaitInbox(ctx, kit, s.sales, "#6", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 inbox 未到达（异步段业务 marker）: %v", err)
	}

	// ② Jaeger 按 trace ID 有界轮询，断言父子关系与服务集合符合签章动作的真实调用拓扑：
	// gateway server → order server → order client(SubmitSignature) → ca server；
	// outbox 投递注入请求 trace 头 → notify consumer span（order-events process，父=order server）
	// → notify client(ListUsersByIDs) → user server。span 未导出在预算内重试；到齐后父子不符即确定性失败。
	topo := waitSignatureTopology(t, s, traceID, of.OrderID)
	if err := kit.SaveState(testkit.StateCurrent, "obs001_topology", of.OrderID, topo); err != nil {
		t.Fatalf("写拓扑证据: %v", err)
	}

	// ③ ES logs-app-*,logs-audit-* 按同一 trace ID 检索。审计命中为判据（≥1）；
	// 成功请求无逐请求应用日志（系统无 access-log 义务，GC46 只登记分流判据），app 命中数如实记录；
	// app 索引按 trace 检索的阳性对照由 GC46 用例的 WS 握手日志承担（notify 建连日志带 trace_id）。
	auditDocs, err := kit.WaitAuditLog(ctx, "签章链路审计", of.OrderID, map[string]string{
		"trace_id": traceID,
	}, s.since, 1, testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("ES 审计按 trace 检索: %v", err)
	}
	appDocs, err := kit.ESAppSearch(ctx, map[string]string{"trace_id": traceID}, s.since, 100)
	if err != nil {
		t.Fatalf("ES 应用日志按 trace 检索: %v", err)
	}
	if err := kit.SaveState(testkit.StateCurrent, "obs001_es_trace_search", of.OrderID, map[string]any{
		"trace_id": traceID, "audit_hits": len(auditDocs), "app_hits": len(appDocs),
		"app_note": "成功请求无逐请求应用日志；app 索引 trace 检索阳性对照见 GC46 用例 WS 握手",
	}); err != nil {
		t.Fatalf("写 ES 检索证据: %v", err)
	}

	// ④ 按 L17–L20 验审计：四字段齐备（WaitAuditLog 内 CheckAuditL17）、action 为 L18 登记值、
	// resource 取值口径（L20）、result 为 L19 登记值。负向 result 的登记值断言在 OBS-002。
	l17l20 := []struct {
		service, action string
		locator         map[string]string
		resource        string // 精确期望；空则只验前缀
		resourcePrefix  string
		result          string
		userID          string // 精确期望；空则不验
	}{
		{service: "order-svc", action: "submit_signature",
			locator:  map[string]string{"trace_id": traceID},
			resource: "order:" + of.OrderNo, result: "signed", userID: s.customer.UserID},
		{service: "ca-svc", action: "sign_contract",
			locator:  map[string]string{"trace_id": traceID},
			resource: "order:" + of.OrderID, result: "signed"},
		{service: "ca-svc", action: "verify_cert",
			locator:        map[string]string{"trace_id": traceID},
			resourcePrefix: "cert:", result: "success"},
		{service: "notify-svc", action: "notify_deliver",
			locator:        map[string]string{"trace_id": traceID, "type.keyword": "#6", "channel": "inbox", "target_user_id.keyword": s.sales.UserID},
			resourcePrefix: "notify:", result: "success", userID: "-"},
		{service: "order-svc", action: "create_order",
			locator:  map[string]string{"resource": "order:" + of.OrderNo},
			resource: "order:" + of.OrderNo, result: "success", userID: s.customer.UserID},
		{service: "order-svc", action: "create_payment",
			locator:  map[string]string{"resource": "payment:" + of.PaymentNo},
			resource: "payment:" + of.PaymentNo, result: "success"},
		{service: "ca-svc", action: "contract_render",
			locator:        map[string]string{"user_id": s.customer.UserID},
			resourcePrefix: "contract:", result: "success"},
	}
	for _, want := range l17l20 {
		must := map[string]string{"service": want.service, "action": want.action}
		maps.Copy(must, want.locator)
		docs, err := kit.WaitAuditLog(ctx, want.service+"/"+want.action, of.OrderID, must, s.since, 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatalf("L18 审计检索 %s/%s: %v", want.service, want.action, err)
		}
		d := docs[0]
		if err := testkit.CheckAuditL17(docs); err != nil {
			t.Fatal(err)
		}
		resource, _ := d["resource"].(string)
		if want.resource != "" {
			expectAuditField(t, d, "resource", want.resource)
		} else if !strings.HasPrefix(resource, want.resourcePrefix) || !strings.Contains(resource, ":") {
			t.Fatalf("L20 resource 须为 %s{id} 形态, got 长度 %d", want.resourcePrefix, len(resource))
		}
		expectAuditField(t, d, "result", want.result)
		if want.userID != "" {
			expectAuditField(t, d, "user_id", want.userID)
		}
		if err := saveL18Retrieval(kit, want.service, want.action, must, want.result); err != nil {
			t.Fatalf("登记 L18 检索: %v", err)
		}
	}

	// ⑤ Prometheus 两个 job 的 8 个目标全部 up=1；签章动作的 method+路由模板 path+status
	// 的 http_request_duration_seconds_count 前后差值 ≥1（Histogram _count 序列）。
	observedTargets := assertPromTargetsUp(t, kit)
	if err := kit.SaveState(testkit.StateCurrent, "obs001_prom_targets", "prometheus", map[string]any{
		"targets": observedTargets, "expected_job": promTargets, "count": len(observedTargets),
	}); err != nil {
		t.Fatalf("写抓取目标证据: %v", err)
	}
	delta := s.waitPromDelta(t, "签章 200 计数", sigQuery, before, 1)
	if err := kit.SaveState(testkit.StateCurrent, "obs001_metric_delta", of.OrderID, map[string]any{
		"query": sigQuery, "before": before, "delta": delta,
	}); err != nil {
		t.Fatalf("写指标证据: %v", err)
	}

	// ⑥ ILM 策略与索引模板存在性（logs-app-policy 7 天 / logs-audit-policy 365 天，scripts/init-es.sh）。
	// 365 天保留无法在测试时长内验证，只做配置检查（覆盖台账 D 段「审计 365 天保留」同口径）。
	assertILMAndTemplates(t, s)

	// 订单仍 PENDING（签章不推进未付款订单）——本轮动作未引入额外状态，副作用核对。
	row, found, err := obs.OrderByID(ctx, of.OrderID)
	if err != nil || !found {
		t.Fatalf("回读订单: found=%v err=%v", found, err)
	}
	if row.Status != "PENDING" {
		t.Fatalf("未付款签章后订单应仍 PENDING, got %s", row.Status)
	}
}

// signatureTopology 是签章动作的链路拓扑证据（随状态证据落盘）。
type signatureTopology struct {
	TraceID          string            `json:"trace_id"`
	Action           string            `json:"action"`
	Services         []string          `json:"services"`
	GatewaySpan      string            `json:"gateway_span"`
	OrderServerSpan  string            `json:"order_server_span"`
	OrderClientSpan  string            `json:"order_client_span"`
	CAServerSpan     string            `json:"ca_server_span"`
	ConsumerSpan     string            `json:"consumer_span"`
	NotifyClientSpan string            `json:"notify_client_span"`
	UserServerSpan   string            `json:"user_server_span"`
	ConsumerTags     map[string]any    `json:"consumer_tags"`
	ParentLinks      map[string]string `json:"parent_links"` // child span → parent span（已验证）
}

func waitSignatureTopology(t *testing.T, s *obSetup, traceID, orderID string) *signatureTopology {
	t.Helper()
	const (
		sigOp     = "POST /api/v1/orders/:id/contract/signatures"
		submitOp  = "ceramic_trade.ca.v1.ContractService/SubmitSignature"
		listOp    = "ceramic_trade.user.v1.UserService/ListUsersByIDs"
		consumeOp = "order-events process"
	)
	var topo *signatureTopology
	err := s.kit.Eventually(s.ctx, "签章链路 Jaeger 拓扑", orderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		spans, err := s.kit.JaegerTraceSpans(s.ctx, traceID)
		if err != nil {
			return false, "", err
		}
		find := func(service, kind, op string, parent string) (testkit.JaegerSpan, bool) {
			for _, sp := range spans {
				if sp.ServiceName == service && sp.Kind == kind && sp.OperationName == op &&
					(parent == "" || sp.ParentSpanID == parent) {
					return sp, true
				}
			}
			return testkit.JaegerSpan{}, false
		}
		gw, ok1 := find("gateway", "server", sigOp, "")
		ordSrv, ok2 := find("order-svc", "server", sigOp, gw.SpanID)
		ordCli, ok3 := find("order-svc", "client", submitOp, ordSrv.SpanID)
		caSrv, ok4 := find("ca-svc", "server", submitOp, ordCli.SpanID)
		// consumer span：OT4 属性齐全，父=写 outbox 行的请求 span（order server）。
		var consumer testkit.JaegerSpan
		ok5 := false
		for _, sp := range spans {
			if sp.ServiceName == "notify-svc" && sp.Kind == "consumer" && sp.OperationName == consumeOp &&
				sp.ParentSpanID == ordSrv.SpanID &&
				sp.Tags["messaging.system"] == "kafka" &&
				sp.Tags["messaging.destination.name"] == "order-events" &&
				sp.Tags["messaging.consumer.group.name"] == "notify-svc-order" &&
				sp.Tags["messaging.operation.type"] == "process" &&
				sp.Tags["messaging.event.type"] == "contract.signed" {
				consumer, ok5 = sp, true
				break
			}
		}
		ntfCli, ok6 := find("notify-svc", "client", listOp, consumer.SpanID)
		userSrv, ok7 := find("user-svc", "server", listOp, ntfCli.SpanID)
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
			return false, fmt.Sprintf("spans=%d 拓扑未到齐（gw=%v ord=%v/%v ca=%v consumer=%v ntf=%v user=%v）",
				len(spans), ok1, ok2, ok3, ok4, ok5, ok6, ok7), nil
		}
		// gateway 是 trace 内根：其父是客户端注入的远端 span，不在本 trace 导出集合内。
		ids := map[string]bool{}
		services := map[string]bool{}
		for _, sp := range spans {
			ids[sp.SpanID] = true
			services[sp.ServiceName] = true
		}
		if gw.ParentSpanID != "" && ids[gw.ParentSpanID] {
			return false, "", fmt.Errorf("gateway server span 的父不应在 trace 内（客户端 span 不导出）")
		}
		for _, want := range []string{"gateway", "order-svc", "ca-svc", "notify-svc", "user-svc"} {
			if !services[want] {
				return false, "", fmt.Errorf("服务集合缺 %s", want)
			}
		}
		svcList := make([]string, 0, len(services))
		for svc := range services {
			svcList = append(svcList, svc)
		}
		sort.Strings(svcList)
		topo = &signatureTopology{
			TraceID: traceID, Action: sigOp, Services: svcList,
			GatewaySpan: gw.SpanID, OrderServerSpan: ordSrv.SpanID, OrderClientSpan: ordCli.SpanID,
			CAServerSpan: caSrv.SpanID, ConsumerSpan: consumer.SpanID,
			NotifyClientSpan: ntfCli.SpanID, UserServerSpan: userSrv.SpanID,
			ConsumerTags: consumer.Tags,
			ParentLinks: map[string]string{
				ordSrv.SpanID: gw.SpanID, ordCli.SpanID: ordSrv.SpanID, caSrv.SpanID: ordCli.SpanID,
				consumer.SpanID: ordSrv.SpanID, ntfCli.SpanID: consumer.SpanID, userSrv.SpanID: ntfCli.SpanID,
			},
		}
		return true, strings.Join(svcList, ","), nil
	})
	if err != nil {
		t.Fatalf("签章链路拓扑断言: %v", err)
	}
	return topo
}

// assertILMAndTemplates 校验 ILM 保留策略与索引模板存在且绑定正确（OBS-001 ⑥，只读配置检查）。
func assertILMAndTemplates(t *testing.T, s *obSetup) {
	t.Helper()
	c, err := s.kit.ProbeClient(s.kit.Cfg.ESURL)
	if err != nil {
		t.Fatalf("ES 探针: %v", err)
	}
	get := func(path string) map[string]any {
		resp, err := c.Do(s.ctx, testkit.RequestSpec{Method: http.MethodGet, Path: path})
		if err != nil {
			t.Fatalf("ES GET %s: %v", path, err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
		var m map[string]any
		testkit.DecodeJSON(t, resp, &m)
		return m
	}
	// ILM 策略：delete 阶段 min_age 与 scripts/init-es.sh 一致。
	// GET /_ilm/policy/{name} 响应以策略名为顶层键（{name: {policy: {phases: …}}}）。
	for _, want := range []struct{ policy, minAge string }{
		{"logs-app-policy", "7d"}, {"logs-audit-policy", "365d"},
	} {
		m := get("/_ilm/policy/" + want.policy)
		entry, _ := m[want.policy].(map[string]any)
		policy, _ := entry["policy"].(map[string]any)
		phases, _ := policy["phases"].(map[string]any)
		del, _ := phases["delete"].(map[string]any)
		if del == nil {
			t.Fatalf("ILM %s 缺 delete 阶段", want.policy)
		}
		if del["min_age"] != want.minAge {
			t.Fatalf("ILM %s delete.min_age = %v, want %s", want.policy, del["min_age"], want.minAge)
		}
		if _, ok := del["actions"].(map[string]any)["delete"]; !ok {
			t.Fatalf("ILM %s delete 阶段缺 delete 动作", want.policy)
		}
	}
	// 索引模板：patterns 与 lifecycle 绑定。
	for _, want := range []struct{ template, pattern, policy string }{
		{"logs-app", "logs-app-*", "logs-app-policy"},
		{"logs-audit", "logs-audit-*", "logs-audit-policy"},
	} {
		m := get("/_index_template/" + want.template)
		templates, _ := m["index_templates"].([]any)
		if len(templates) != 1 {
			t.Fatalf("索引模板 %s 应恰 1 条, got %d", want.template, len(templates))
		}
		entry, _ := templates[0].(map[string]any)
		tpl, _ := entry["index_template"].(map[string]any)
		patterns, _ := tpl["index_patterns"].([]any)
		foundPattern := false
		for _, p := range patterns {
			if p == want.pattern {
				foundPattern = true
			}
		}
		if !foundPattern {
			t.Fatalf("索引模板 %s 缺 pattern %s", want.template, want.pattern)
		}
		tplBody, _ := tpl["template"].(map[string]any)
		settings, _ := tplBody["settings"].(map[string]any)
		// GET 响应里 settings 为嵌套形态（index.lifecycle.name），兼容扁平键。
		lifecycleName := settings["index.lifecycle.name"]
		if idx, ok := settings["index"].(map[string]any); ok {
			if lc, ok := idx["lifecycle"].(map[string]any); ok {
				lifecycleName = lc["name"]
			}
		}
		if lifecycleName != want.policy {
			t.Fatalf("索引模板 %s lifecycle 绑定 = %v, want %s", want.template, lifecycleName, want.policy)
		}
	}
	if err := s.kit.SaveState(testkit.StateCurrent, "obs001_ilm_templates", "ES", map[string]any{
		"ilm":       []string{"logs-app-policy=7d", "logs-audit-policy=365d"},
		"templates": []string{"logs-app→logs-app-policy", "logs-audit→logs-audit-policy"},
		"note":      "365 天保留无法在测试时长内验证，只做配置检查（覆盖台账 D 段同口径）",
	}); err != nil {
		t.Fatalf("写 ILM 证据: %v", err)
	}
}
