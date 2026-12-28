package contract

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §9.6 gateway 自有端点的 PR 可达 operation：API 文档、探针分端口、metrics、收银台 JSON 表示。
// Dashboard / 审计查询 / 收银台 SSR 的真实接线在 gateway_test.go（§8.3）断言并绑定。

func restGatewayOps(t *testing.T, s *contractSetup) {
	t.Run("api_docs", func(t *testing.T) {
		want := http.StatusOK
		if !s.kit.Cfg.APIDocsEnabled {
			want = http.StatusNotFound
		}
		for _, path := range []string{"/api/docs", "/api/docs/openapi.json"} {
			resp := s.doAnon(t, http.MethodGet, path, nil, "")
			testkit.ExpectStatus(t, resp, want)
			if want == http.StatusOK && path == "/api/docs/openapi.json" {
				m := mapOf(t, resp)
				if _, ok := m["paths"].(map[string]any); !ok {
					t.Fatal("聚合 OpenAPI 应含 paths 对象")
				}
			}
			s.bind(t, "E2E-CT-REST-DOCS", http.MethodGet, path)
		}
	})

	t.Run("probe_port_split", func(t *testing.T) {
		// GW17：对外 :8080 不注册 /health /ready（Ingress 以 path:/ Prefix 转任意路径）。
		for _, path := range []string{"/health", "/ready"} {
			resp := s.doAnon(t, http.MethodGet, path, nil, "")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			s.bind(t, "E2E-CT-REST-PROBE", http.MethodGet, path)
		}
		// /metrics 仍在业务端口 :8080；本地 TRUSTED_PROXY_CIDRS 为空 → 不做受信代理拒绝。
		resp := s.doAnon(t, http.MethodGet, "/metrics", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if ct := resp.Header.Get("Content-Type"); ct == "" {
			t.Fatal("/metrics 应返回 Prometheus 文本格式 Content-Type")
		}
		s.bind(t, "E2E-CT-REST-PROBE", http.MethodGet, "/metrics")
	})

	t.Run("cashier_json_representation", func(t *testing.T) {
		// GW12：收银台页的 JSON 表示 = OR19 取数端点原样透传（不包 HTML）。
		pn := s.res.orderA.PaymentNo
		resp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/api/v1/cashier/"+pn, nil, pn, jsonAccept())
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectNoStore(t, resp)
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("收银台 JSON 表示 Content-Type=%q，应不包 HTML", ct)
		}
		m := mapOf(t, resp)
		// OR19 / PAY11 取数字段集（封闭清单）：缺键、多键均 FAIL。
		testkit.ExpectExactKeys(t, m, "payment_no", "amount", "currency_code", "expire_at",
			"status", "payment_type", "pay_token", "order_id")
		testkit.ExpectUTCFields(t, m, "expire_at")
		if m["payment_no"] != pn {
			// 失败只打印 payment_no：整张 map 含 pay_token（GC46 禁入日志字段）。
			t.Fatalf("收银台 JSON 表示 payment_no = %v, want %s", m["payment_no"], pn)
		}
		s.bind(t, "E2E-CT-REST-CASHIER", http.MethodGet, "/api/v1/cashier/{payment_no}")
	})
}
