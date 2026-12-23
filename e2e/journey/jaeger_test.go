package journey

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 完成判据 2：核心全链路 Jaeger 覆盖 gateway/user/order/payment/ca/product/sourcing/notify
// 全部 8 服务的 span——按链路各入站请求的 trace ID 并集检索（注册/登录与下单/付款是不同入站请求）。
// 口径：断言的是「8 个服务各在本轮至少出现一条 span」，本测试不据此宣称「异步消费链路有 span」。
// 2026-12-22 实测（RunID s7fyc187cc，Jaeger 查询）：trace 头经 Outbox/Kafka 延续——notify-svc 消费侧的
// RPC span（如 ListUsersByIDs）出现在触发它的入站请求 trace 下（晚 1–5s）；但消费 handler 自身不开 span，
// sourcing-svc 消费侧又没有 RPC，故 sourcing-svc 只能靠补发的同步入站 GET /sourcing/{id} 覆盖。
// E2E-DEF-001（OTLP scheme）修复回归。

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

// TestJourney_JaegerCoverage 跑一条真实全链路并按 trace ID 并集断言 Jaeger 8 服务 span 覆盖。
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
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未到 SOURCING: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#4", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#4 通知: %v", err)
	}
	// 寻源纯异步生成（Kafka 消费独立 trace），补一个真实管理端入站请求 GET /sourcing/{id}
	// （gateway→sourcing-svc），使 trace 并集覆盖 sourcing 服务。寻源行经 order.confirmed→Kafka 异步落库，
	// 订单到 SOURCING 后须有界等待寻源行存在。
	var sr *testkit.SourcingRequestRow
	if err := kit.Eventually(ctx, "寻源单生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		row, found, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		if found {
			sr = row
		}
		return found, "", nil
	}); err != nil {
		t.Fatalf("寻源单未生成: %v", err)
	}
	srcResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/sourcing/" + sr.ID, BusinessID: sr.ID})
	if err != nil {
		t.Fatalf("寻源详情: %v", err)
	}
	testkit.ExpectStatus(t, srcResp, http.StatusOK)

	traceIDs := readTraceIDs(t, kit.RequestsEvidencePath())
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
