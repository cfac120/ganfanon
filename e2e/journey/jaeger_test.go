package journey

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 完成判据 2：核心全链路 Jaeger 覆盖 gateway/user/order/payment/ca/product/sourcing/notify
// 全部 8 服务的 span——按链路各入站请求的 trace ID 并集检索（注册/登录与下单/付款是不同入站请求）。
// 除服务并集外，单独锁定触发 order.confirmed 的收银台 confirm trace，要求 sourcing-svc 的
// consumer span，避免同步请求或供应商副本消费掩盖寻源异步段缺口（E2E-DEF-005）。

// readTraceIDs 从请求证据文件收集本轮注入的 trace_id（去重）。
func readTraceIDs(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("打开请求证据: %v", err)
	}
	defer func() { _ = f.Close() }()
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		var rec struct {
			TraceID string `json:"trace_id"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			continue
		}
		if rec.TraceID != "" && !seen[rec.TraceID] {
			seen[rec.TraceID] = true
			out = append(out, rec.TraceID)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("读请求证据: %v", err)
	}
	return out
}

// TestJourney_JaegerCoverage 跑一条真实全链路，按 trace ID 并集断言 Jaeger 8 服务 span 覆盖，
// 并定向断言 order.confirmed 的 sourcing-svc consumer span。
func TestJourney_JaegerCoverage(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	// 等供应商副本同步（寻源匹配前置）。
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("副本同步: %v", err)
		}
	}
	// 链路：注册（fixture，user/ca/gateway/notify）→ 产品（product）→ 下单/签章/定金（order/payment/ca/product/user）
	// → 寻源（sourcing）→ 通知（notify）。
	pf := s.newProduct(t, "100.00", 1)
	cust := fx.CustomerA
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("合同: %v", err)
	}
	if _, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash); err != nil {
		t.Fatalf("签章: %v", err)
	}
	payRes, err := of.PayDepositUntilSuccess(ctx, 20)
	if err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未到 SOURCING: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#4", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#4 通知: %v", err)
	}
	// 寻源行经 order.confirmed→Kafka 异步落库，订单到 SOURCING 后须有界等待寻源行存在。
	if err := kit.Eventually(ctx, "寻源单生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		_, found, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		return found, "", nil
	}); err != nil {
		t.Fatalf("寻源单未生成: %v", err)
	}

	traceIDs := readTraceIDs(t, kit.RequestsEvidencePath())
	if payRes.TraceID == "" {
		t.Fatal("收银台 confirm 成功响应缺请求 trace_id")
	}
	// 定向断言寻源异步段：不得由其他 trace 的同步入站或供应商副本消费 span 满足。
	if err := kit.Eventually(ctx, "order.confirmed sourcing consumer span", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		spans, err := kit.JaegerTraceSpans(ctx, payRes.TraceID)
		if err != nil {
			return false, "", err
		}
		for _, span := range spans {
			if span.ServiceName == "sourcing-svc" && span.Kind == "consumer" &&
				span.Tags["messaging.operation.type"] == "process" &&
				span.Tags["messaging.consumer.group.name"] == "sourcing-svc-order" &&
				span.Tags["messaging.event.type"] == "order.confirmed" {
				return true, "sourcing-svc order.confirmed consumer", nil
			}
		}
		return false, fmt.Sprintf("trace=%s spans=%d，未命中 sourcing consumer", payRes.TraceID, len(spans)), nil
	}); err != nil {
		t.Fatalf("order.confirmed 异步寻源 consumer span 未出现: %v", err)
	}
	if len(traceIDs) == 0 {
		t.Fatalf("未收集到请求 trace_id")
	}
	want := []string{"gateway", "user-svc", "order-svc", "payment-svc", "ca-svc", "product-svc", "sourcing-svc", "notify-svc"}
	// Jaeger 导出有延迟，有界轮询至并集覆盖 8 服务。
	if err := kit.Eventually(ctx, "Jaeger 8 服务 span 覆盖", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		services := map[string]bool{}
		for _, tid := range traceIDs {
			svcs, err := kit.JaegerTraceServices(ctx, tid)
			if err != nil {
				return false, "", err
			}
			for s := range svcs {
				services[s] = true
			}
		}
		missing := []string{}
		for _, w := range want {
			if !services[w] {
				missing = append(missing, w)
			}
		}
		if len(missing) == 0 {
			return true, "all 8 services", nil
		}
		return false, "missing=" + joinStrings(missing), nil
	}); err != nil {
		t.Fatalf("Jaeger 未覆盖全部 8 服务: %v", err)
	}
}

func joinStrings(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}
