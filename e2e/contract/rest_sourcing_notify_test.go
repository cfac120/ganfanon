package contract

import (
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §9.4 sourcing-svc 与 §9.5 notify-svc 的 PR 可达 operation 真实功能用例。
// 截止后视图（UNDER_REVIEW / SUPPLIER_SELECTED / bids[] / top3 / win=true）与选定端点标 BLOCKED。

func restSourcingNotifyOps(t *testing.T, s *contractSetup) {
	s.ensureSourcing(t)
	fx := s.fx
	sid := s.res.sourcingID

	t.Run("sourcing_read", func(t *testing.T) {
		// 列表：A/SA/S 视角（不含 items 明细与 top3）；SUP 视角白名单另由 authz 断言。
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		s.bind(t, "E2E-CT-REST-SRC", http.MethodGet, "/api/v1/sourcing")

		// 详情：A/SA/S 视角 = 列表项字段集 + items + bids[] + top3。
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/"+sid, nil, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		if _, ok := m["bids"].([]any); !ok {
			t.Fatalf("管理端寻源详情应含 bids[]: %v", m)
		}
		if _, ok := m["items"].([]any); !ok {
			t.Fatalf("管理端寻源详情应含 items 明细快照: %v", m)
		}
		s.bind(t, "E2E-CT-REST-SRC", http.MethodGet, "/api/v1/sourcing/{id}")

		// 供应商历史报价（本人）。
		resp = s.do(t, fx.SupplierA, http.MethodGet, "/api/v1/sourcing/bids?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		found := false
		for _, it := range itemsOf(t, resp) {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, "sourcing_id", "status", "quote_amount", "quote_lead_days",
				"created_at", "updated_at", "win")
			testkit.ExpectUTCFields(t, row, "created_at", "updated_at")
			if row["sourcing_id"] == sid {
				found = true
			}
		}
		if !found {
			t.Fatal("本轮报价应在供应商历史报价列表（按本轮 ID 定位）")
		}
		s.bind(t, "E2E-CT-REST-SRC", http.MethodGet, "/api/v1/sourcing/bids")

		// 供应商主数据副本列表（SA）。
		resp = s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/sourcing/suppliers?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		supRows := itemsOf(t, resp)
		if len(supRows) == 0 {
			t.Fatal("本轮已有供应商副本，列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range supRows {
			testkit.ExpectExactKeys(t, it.(map[string]any), "supplier_id", "supplier_name", "status")
		}
		s.bind(t, "E2E-CT-REST-SRC", http.MethodGet, "/api/v1/sourcing/suppliers")

		// 供应商统计（全量，不分页）；wins>0 分支须截止后选定 → BLOCKED。
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/suppliers/stats", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		statRows := itemsOf(t, resp)
		if len(statRows) == 0 {
			t.Fatal("本轮已有供应商报价，统计列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range statRows {
			testkit.ExpectExactKeys(t, it.(map[string]any),
				"supplier_id", "supplier_name", "total_bids", "wins", "win_rate")
		}
		s.bind(t, "E2E-CT-REST-SRC", http.MethodGet, "/api/v1/sourcing/suppliers/stats")
	})

	t.Run("sourcing_bid_upsert", func(t *testing.T) {
		// 同供应商重复提交为 upsert（更新本行、不追加）；同值不刷新 updated_at（S6）。
		body := map[string]any{"quote_amount": "88.00", "quote_lead_days": 12}
		resp := s.do(t, fx.SupplierA, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "sourcing_id", "quote_amount", "quote_lead_days", "created_at", "updated_at")
		testkit.ExpectUTCFields(t, m, "created_at", "updated_at")
		testkit.ExpectDecimalEqual(t, m["quote_amount"].(string), "88.00")
		firstUpdated := m["updated_at"]

		// 同值重提交：updated_at 不变。
		resp = s.do(t, fx.SupplierA, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m2 := mapOf(t, resp)
		if m2["updated_at"] != firstUpdated {
			t.Fatalf("同值重提交不应刷新 updated_at: %v → %v", firstUpdated, m2["updated_at"])
		}
		s.bind(t, "E2E-CT-REST-SRC", http.MethodPost, "/api/v1/sourcing/{id}/bids")
	})

	t.Run("notify_inbox", func(t *testing.T) {
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		expectCursorPage(t, resp)
		s.bind(t, "E2E-CT-REST-NTF", http.MethodGet, "/api/v1/notifications")

		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications/unread-count", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "unread_count")
		s.bind(t, "E2E-CT-REST-NTF", http.MethodGet, "/api/v1/notifications/unread-count")
	})

	t.Run("notify_conversations", func(t *testing.T) {
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/conversations?limit=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		expectCursorPage(t, resp)
		convRows := itemsOf(t, resp)
		if len(convRows) == 0 {
			t.Fatal("本轮 CustomerA 已建会话，会话列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range convRows {
			testkit.ExpectExactKeys(t, it.(map[string]any), "conversation_id", "peer_user_id", "peer_name",
				"peer_role", "last_message", "last_message_at", "unread_count")
		}
		s.bind(t, "E2E-CT-REST-NTF", http.MethodGet, "/api/v1/conversations")

		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/conversations/unread-count", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectExactKeys(t, mapOf(t, resp), "unread_count")
		s.bind(t, "E2E-CT-REST-NTF", http.MethodGet, "/api/v1/conversations/unread-count")

		cid := s.res.convID
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/conversations/"+cid+"/messages?limit=20", nil, cid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		expectCursorPage(t, resp)
		s.bind(t, "E2E-CT-REST-NTF", http.MethodGet, "/api/v1/conversations/{id}/messages")
	})

	t.Run("dead_letters_envelope", func(t *testing.T) {
		// 五服务死信列表：PR 线只验分页信封（命中行与重放须注入，已标 BLOCKED）。
		// §9.1–§9.4 遵守 GC23 offset；§9.5 notify-svc 为游标口径（N37）。
		for _, svc := range deadLetterServices {
			path := "/api/v1/admin/ops/" + svc + "/dead-letters"
			if svc == "notify-svc" {
				resp := s.do(t, fx.SeniorAdmin, http.MethodGet, path+"?limit=20", nil, "")
				testkit.ExpectStatus(t, resp, http.StatusOK)
				expectCursorPage(t, resp)
			} else {
				resp := s.do(t, fx.SeniorAdmin, http.MethodGet, path+"?page=1&page_size=20", nil, "")
				testkit.ExpectStatus(t, resp, http.StatusOK)
				m := mapOf(t, resp)
				testkit.ExpectExactKeys(t, m, "items", "total", "page", "page_size")
			}
			s.bind(t, "E2E-CT-REST-DL", http.MethodGet, path)
		}
		// 非法 {service} → 400（§九⑥）。
		resp := s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/ops/payment-svc/dead-letters?page=1&page_size=20", nil, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		resp = s.do(t, fx.SeniorAdmin, http.MethodPost,
			"/api/v1/admin/ops/ca-svc/dead-letters/00000000-0000-4000-8000-000000000000/replay", nil, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	})
}
