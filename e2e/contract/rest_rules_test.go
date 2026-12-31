package contract

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// §8.1 契约级判据：封闭清单字段集精确断言 / §九② 分页 / §九④ 内容协商 /
// §九⑧ 三 GET no-store 与幂等映射 / 8 个 SSR/static 路径 / GET /ws/chat 握手。

// restClosedFieldLists 对需求以封闭清单登记响应字段的 operation 做精确键集合断言（缺键/多键均 FAIL）。
// user-svc 侧（§9.1 注册/登录/刷新、U9/U16–U19/U21②/U23）由 ./journey IDN-008 承担，此处不重复。
func restClosedFieldLists(t *testing.T, s *contractSetup) {
	s.ensureSourcing(t)
	fx := s.fx

	t.Run("coupons_available", func(t *testing.T) {
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/coupons/available", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		rows := arrayOf(t, resp)
		if len(rows) == 0 {
			t.Fatal("本轮 CustomerA 已获发券，可用券列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range rows {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row,
				"coupon_id", "template_id", "name", "discount_rate", "category_scope", "pattern",
				"min_order_qty", "region_scope", "valid_from", "valid_to")
			testkit.ExpectUTCFields(t, row, "valid_from", "valid_to")
			// 登记为可为 null 的键必须存在（pattern / min_order_qty / region_scope）。
			for _, nullable := range []string{"pattern", "min_order_qty", "region_scope"} {
				if _, ok := row[nullable]; !ok {
					t.Fatalf("可为 null 的键 %s 必须存在", nullable)
				}
			}
		}
	})

	t.Run("promotions", func(t *testing.T) {
		resp := s.doAnon(t, http.MethodGet, "/api/v1/promotions", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		items := itemsOf(t, resp)
		// buildResources / admin_media 已上传宣传位图，列表至少一行。
		if len(items) == 0 {
			t.Fatal("本轮已上传宣传位图，promotions 不应为空（否则精确键集合断言空转）")
		}
		for _, it := range items {
			testkit.ExpectExactKeys(t, it.(map[string]any), "object_key", "public_url")
		}
	})

	t.Run("order_create_and_detail", func(t *testing.T) {
		// OR16：{order, payment_no, pay_token, expire_at}。
		raw, err := testkit.CreateOrderRaw(s.ctx, fx.CustomerA, s.itemsFor(t, s.res.product, fx.CustomerA.RegionID),
			nil, nil, "e2e closed "+s.kit.RunID, s.f.IdempotencyKey())
		if err != nil {
			t.Fatalf("下单: %v", err)
		}
		testkit.ExpectStatus(t, raw, http.StatusOK)
		m := mapOf(t, raw)
		testkit.ExpectExactKeys(t, m, "order", "payment_no", "pay_token", "expire_at")
		testkit.ExpectUTCFields(t, m, "expire_at")
		orderMap, _ := m["order"].(map[string]any)
		assertOrderDetailKeys(t, orderMap)
		orderID, _ := orderMap["order_id"].(string)
		if orderID == "" {
			t.Fatal("下单响应 order 缺 order_id")
		}

		// OR11 详情字段集（含状态时间戳组）。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+orderID, nil, orderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		assertOrderDetailKeys(t, mapOf(t, resp))

		// OR11 列表项字段集（不含明细）。
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders?page=1&page_size=100", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		orderRows := itemsOf(t, resp)
		if len(orderRows) == 0 {
			t.Fatal("本轮 CustomerA 已下多单，订单列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range orderRows {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, "order_id", "order_no", "status", "quality_standard",
				"customer_id", "customer_name", "sales_id", "supplier_id", "supplier_lead_days",
				"created_at", "total_amount", "coupon_amount")
			testkit.ExpectUTCFields(t, row, "created_at")
		}
	})

	t.Run("payment_views", func(t *testing.T) {
		of := s.res.orderA
		// OR19 / PAY11：收银台取数字段集（含 pay_token）。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/payments/"+of.PaymentNo, nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "payment_no", "amount", "currency_code",
			"expire_at", "status", "payment_type", "pay_token", "order_id")
		testkit.ExpectUTCFields(t, m, "expire_at")

		// payments/latest：明确不含 pay_token。
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/payments/latest", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m = mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "payment_no", "payment_type", "order_id",
			"status", "amount", "currency_code", "expire_at")
		testkit.ExpectUTCFields(t, m, "expire_at")
	})

	t.Run("sourcing_views", func(t *testing.T) {
		listKeys := []string{"id", "order_id", "status", "deadline", "quote_deadline_notified_at",
			"sales_id", "categories", "quality_standard", "supplier_id", "selection_source",
			"quote_count", "selected_at", "cancelled_at", "created_at", "updated_at"}
		utcCols := []string{"deadline", "quote_deadline_notified_at", "selected_at", "cancelled_at", "created_at", "updated_at"}
		resp := s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing?page=1&page_size=100", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		srcRows := itemsOf(t, resp)
		if len(srcRows) == 0 {
			t.Fatal("本轮已有寻源单，管理端寻源列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range srcRows {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, listKeys...)
			testkit.ExpectUTCFields(t, row, utcCols...)
		}
		// 详情 = 列表项字段集 + items + bids[] + top3。
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/"+s.res.sourcingID, nil, s.res.sourcingID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		detailKeys := append(append([]string(nil), listKeys...), "items", "bids", "top3")
		testkit.ExpectExactKeys(t, m, detailKeys...)
		testkit.ExpectUTCFields(t, m, utcCols...)
		if bids, ok := m["bids"].([]any); ok {
			for _, it := range bids {
				testkit.ExpectUTCFields(t, it.(map[string]any), "created_at", "updated_at")
			}
		}
	})

	t.Run("notify_views", func(t *testing.T) {
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=100", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		notifRows := itemsOf(t, resp)
		if len(notifRows) == 0 {
			t.Fatal("本轮 CustomerA 已有通知，inbox 不应为空（否则精确键集合断言空转）")
		}
		for _, it := range notifRows {
			row := it.(map[string]any)
			// N32 字段清单出库面：email_status 是内部投递状态，明确不出 REST 响应。
			testkit.ExpectExactKeys(t, row, "id", "type", "title", "body", "read", "ref_type", "ref_id", "created_at")
			testkit.ExpectUTCFields(t, row, "created_at")
			if _, ok := row["email_status"]; ok {
				t.Fatal("email_status 不得出 REST 响应（N32）")
			}
		}
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/conversations/"+s.res.convID+"/messages?limit=100", nil, s.res.convID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		msgRows := itemsOf(t, resp)
		if len(msgRows) == 0 {
			t.Fatal("本轮会话已有消息，消息列表不应为空（否则精确键集合断言空转）")
		}
		for _, it := range msgRows {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, "conversation_id", "seq", "kind",
				"payload", "client_msg_id", "sender_id", "sent_at")
			testkit.ExpectUTCFields(t, row, "sent_at")
		}
	})

	t.Run("gateway_views", func(t *testing.T) {
		// GW12：Dashboard 五个卡片键。
		resp := s.do(t, fx.SalesA, http.MethodGet, "/api/v1/dashboard", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectExactKeys(t, mapOf(t, resp), "order", "user", "product", "payment", "sourcing")
		// GW5：审计查询信封 + 条目字段集（7 字段，§审计日志汇总唯一源；audit_id 不进响应）。
		now := time.Now().UTC()
		window := "&time_from=" + now.Add(-24*time.Hour).Format(time.RFC3339) + "&time_to=" + now.Format(time.RFC3339)
		resp = s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20"+window, nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "total", "page", "page_size", "items")
		auditRows := itemsOf(t, resp)
		if len(auditRows) == 0 {
			t.Fatal("封闭时间窗内应已有本轮审计行（否则条目字段集断言空转）")
		}
		for _, it := range auditRows {
			row := it.(map[string]any)
			testkit.ExpectExactKeys(t, row, "timestamp", "service", "user_id", "action", "resource", "result", "trace_id")
			if _, ok := row["audit_id"]; ok {
				t.Fatal("audit_id 只用于排序，不进响应（GW5）")
			}
			testkit.ExpectUTCFields(t, row, "timestamp")
		}
	})

	// 可选（?）键按有值时存在、可为 null 的键必须存在（§8.1 硬判据的键存在性分支）。
	t.Run("optional_and_nullable_keys", func(t *testing.T) {
		of := s.res.orderA
		// 合同：未签时 signed_at/voided_at 必须存在（可为 null）；签章后 signed_at 有值且 UTC。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/contract", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "html", "signing_payload", "document_hash", "status", "signed_at", "voided_at")
		cv, err := of.GetContract(s.ctx)
		if err != nil {
			t.Fatalf("取合同: %v", err)
		}
		signResp, err := of.SignContract(s.ctx, fx.CustomerA.CertID, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签章: %v", err)
		}
		testkit.ExpectStatus(t, signResp, http.StatusOK)
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/contract", nil, of.OrderID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m = mapOf(t, resp)
		signedAt, ok := m["signed_at"].(string)
		if !ok || signedAt == "" {
			t.Fatalf("签章后 signed_at 须有值: %v", m["signed_at"])
		}
		testkit.ExpectUTCFields(t, m, "signed_at", "voided_at")
		if _, present := m["voided_at"]; !present {
			t.Fatal("voided_at 可为 null 但键必须存在")
		}

		// 报价 updated_at：buildSourcingOrder 已由 SupplierB 报过价（85.00/15），本处是值变化更新，
		// updated_at 必为有值且 UTC；「首次报价为 null」的键存在分支由「键存在」断言覆盖
		// （不另建未报价供应商，避免破坏 #33 的「受邀未报价者收不到通知」负向前置）。
		s.ensureSourcing(t)
		sid := s.res.sourcingID
		body := map[string]any{"quote_amount": "77.00", "quote_lead_days": 9}
		resp = s.do(t, fx.SupplierB, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		bm := mapOf(t, resp)
		if _, present := bm["updated_at"]; !present {
			t.Fatal("报价 updated_at 键必须存在（首次可为 null）")
		}
		testkit.ExpectUTCFields(t, bm, "created_at", "updated_at")
		body["quote_amount"] = "78.00"
		resp = s.do(t, fx.SupplierB, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		bm = mapOf(t, resp)
		upd, ok := bm["updated_at"].(string)
		if !ok || upd == "" {
			t.Fatalf("值变化后 updated_at 须有值: %v", bm["updated_at"])
		}
		testkit.ExpectISO8601UTC(t, upd)
		if err := s.kit.VerifyL18Audit(s.ctx, "供应商报价更新审计", sid, map[string]string{
			"trace_id": resp.RequestTraceID, "service": "sourcing-svc", "action": "update_bid", "result": "success",
		}, time.Now().Add(-5*time.Minute), "success"); err != nil {
			t.Fatalf("update_bid 审计未命中: %v", err)
		}

		// 调试验签可选键：valid=true 仅 {valid}；valid=false 时 reason_code/message 有值且存在。
		sig, err := testkit.ContractSign(fx.CustomerA.RSAKey, cv.DocumentHash)
		if err != nil {
			t.Fatalf("签名: %v", err)
		}
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/certificates/verify",
			map[string]string{"cert_id": fx.CustomerA.CertID, "document_hash": cv.DocumentHash, "signature": sig},
			fx.CustomerA.CertID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectExactKeys(t, mapOf(t, resp), "valid")
		// 签名须是合法 base64（否则先被入参校验拦为 400，到不了验签）：用本人密钥对**另一个** hash 签名。
		badSig, err := testkit.ContractSign(fx.CustomerA.RSAKey,
			"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee")
		if err != nil {
			t.Fatalf("构造错误签名: %v", err)
		}
		resp = s.do(t, s.admin, http.MethodPost, "/api/v1/admin/certificates/verify",
			map[string]string{"cert_id": fx.CustomerA.CertID, "document_hash": cv.DocumentHash, "signature": badSig},
			fx.CustomerA.CertID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		vm := mapOf(t, resp)
		testkit.ExpectExactKeys(t, vm, "valid", "reason_code", "message")
		if vm["valid"] != false {
			t.Fatalf("错误签名应 valid=false: %v", vm["valid"])
		}
	})

	t.Run("order_media_presign", func(t *testing.T) {
		// 成功分支须 IN_PRODUCTION/QC_PASSED（BLOCKED）；此处以产品预签名同构契约核对
		// order-media 的响应字段集登记（{object_key, upload_url, expires_at}）由 timetravel 回填。
		s.bindBlocked(t, "E2E-CT-REST-FIELDS", http.MethodPost, "/api/v1/orders/{id}/media/presign",
			"./timetravel", "响应字段集 {object_key,upload_url,expires_at} 的成功分支须 IN_PRODUCTION/QC_PASSED")
		s.bindBlocked(t, "E2E-CT-REST-FIELDS", http.MethodGet, "/api/v1/orders/{id}/media/download",
			"./timetravel", "响应字段集 {download_url,expires_at} 的成功分支须登记行 usable=1（截止后）")
	})
}

// orderDetailUTCCols 是 OR11 详情字段集里的全部时间列：created_at、9 个状态时间戳与 prepared_at
// （后十者可为 null——对应事件未发生时跳过值核对，但键必须存在）。
var orderDetailUTCCols = []string{
	"created_at", "confirmed_at", "sourcing_at", "sourcing_review_at", "supplier_selected_at",
	"production_at", "qc_passed_at", "shipped_at", "completed_at", "cancelled_at", "prepared_at",
}

// assertOrderDetailKeys 断言 OR11 详情字段集（含 9 个状态时间戳列与 prepared_at），
// 并逐列核对全部时间列为 ISO 8601 UTC（纪律 4）。
func assertOrderDetailKeys(t *testing.T, m map[string]any) {
	t.Helper()
	testkit.ExpectExactKeys(t, m,
		"order_id", "order_no", "status", "quality_standard", "customer_id", "customer_name",
		"sales_id", "supplier_id", "supplier_lead_days", "created_at", "total_amount", "coupon_amount",
		"order_items", "confirmed_at", "sourcing_at", "sourcing_review_at", "supplier_selected_at",
		"production_at", "qc_passed_at", "shipped_at", "completed_at", "cancelled_at",
		"payment_no", "payment_status", "shipping", "fulfillment_progress", "qc_reports", "prepared_at")
	testkit.ExpectUTCFields(t, m, orderDetailUTCCols...)
}

// itemsFor 按客户区域独立重算 snapshot_price 构造下单行。
func (s *contractSetup) itemsFor(t *testing.T, pf *testkit.ProductFlow, region int) []testkit.OrderItemInput {
	t.Helper()
	items := make([]testkit.OrderItemInput, 0, len(pf.Skus))
	for _, sk := range pf.Skus {
		price, err := testkit.RoundPrice2(sk.BasePrice, s.region[region], s.quality[1])
		if err != nil {
			t.Fatalf("重算 snapshot_price: %v", err)
		}
		items = append(items, testkit.OrderItemInput{SkuID: sk.SKUID, Qty: 1, SnapshotPrice: price})
	}
	return items
}

// restPagination 逐列表验 §九② / GC23：offset 默认 20 / 上限 100 / 超限 400；
// 游标 limit 默认 20 / 上限 100 / 超限 400 + next_cursor 缺省=无更多；两个全量例外不分页。
func restPagination(t *testing.T, s *contractSetup) {
	fx := s.fx
	offsetLists := []struct {
		path  string
		actor *testkit.Actor
	}{
		{"/api/v1/admin/certificates", s.admin},
		{"/api/v1/admin/customers", fx.SalesA},
		{"/api/v1/admin/employees", fx.SeniorAdmin},
		{"/api/v1/admin/suppliers", s.admin},
		{"/api/v1/admin/products", s.admin},
		{"/api/v1/admin/coupon-templates", s.admin},
		{"/api/v1/admin/coupons/stats", s.admin},
		{"/api/v1/admin/coupons/usages", s.admin},
		{"/api/v1/sales/coupon-templates", fx.SalesA},
		{"/api/v1/orders", fx.CustomerA},
		{"/api/v1/sourcing", s.admin},
		{"/api/v1/sourcing/bids", fx.SupplierA},
		{"/api/v1/sourcing/suppliers", fx.SeniorAdmin},
		{"/api/v1/admin/ops/payment-reopen-exhausted", fx.SeniorAdmin},
		{"/api/v1/admin/ops/saga-compensations", fx.SeniorAdmin},
		{"/api/v1/admin/ops/stuck-orders", fx.SeniorAdmin},
		{"/api/v1/admin/audit-logs", fx.SeniorAdmin},
		// §9.1–§9.4 死信列表遵守 GC23 offset 分页（只有 §9.5 notify-svc 为游标口径）。
		{"/api/v1/admin/ops/order-svc/dead-letters", fx.SeniorAdmin},
		{"/api/v1/admin/ops/user-svc/dead-letters", fx.SeniorAdmin},
		{"/api/v1/admin/ops/sourcing-svc/dead-letters", fx.SeniorAdmin},
		{"/api/v1/admin/ops/product-svc/dead-letters", fx.SeniorAdmin},
		// 公开产品列表匿名可达，与 §九② 同一套 offset 分页契约（PR22：响应同 GC23 结构）。
		{"/api/v1/products", nil},
	}
	for _, l := range offsetLists {
		t.Run("offset_"+strings.ReplaceAll(l.path, "/", "_"), func(t *testing.T) {
			get := func(path string) *testkit.RawResponse {
				t.Helper()
				if l.actor == nil {
					return s.doAnon(t, http.MethodGet, path, nil, "")
				}
				return s.do(t, l.actor, http.MethodGet, path, nil, "")
			}
			// 默认页：page=1 / page_size=20；返回条数不得超过页大小。
			resp := get(l.path)
			testkit.ExpectStatus(t, resp, http.StatusOK)
			m := mapOf(t, resp)
			if err := testkit.CheckOffsetPage(m, intValue(t, m["total"]), 1, 20); err != nil {
				t.Fatal(err)
			}
			if n := len(itemsOf(t, resp)); n > 20 {
				t.Fatalf("默认页 items 条数 = %d, 不得超过 page_size=20", n)
			}
			// 边界：page_size=100 合法，回显 page/page_size 且条数 ≤100。
			resp = get(l.path + "?page=1&page_size=100")
			testkit.ExpectStatus(t, resp, http.StatusOK)
			m100 := mapOf(t, resp)
			if err := testkit.CheckOffsetPage(m100, intValue(t, m100["total"]), 1, 100); err != nil {
				t.Fatal(err)
			}
			if n := len(itemsOf(t, resp)); n > 100 {
				t.Fatalf("page_size=100 时 items 条数 = %d, 不得超过 100", n)
			}
			// 超限：page_size=101 → 400。
			resp = get(l.path + "?page=1&page_size=101")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		})
	}

	// PR22：首页取数用的独立 limit 上限 20（不与分页参数同传时生效）。
	t.Run("offset_products_limit_bound", func(t *testing.T) {
		resp := s.doAnon(t, http.MethodGet, "/api/v1/products?limit=2", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if got := len(itemsOf(t, resp)); got > 2 {
			t.Fatalf("limit=2 应至多 2 行, got %d", got)
		}
		resp = s.doAnon(t, http.MethodGet, "/api/v1/products?limit=21", nil, "")
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	})

	cursorLists := []struct {
		path  string
		actor *testkit.Actor
	}{
		{"/api/v1/notifications", fx.CustomerA},
		{"/api/v1/conversations", fx.CustomerA},
		{"/api/v1/conversations/" + s.res.convID + "/messages", fx.CustomerA},
	}
	// §9.5 notify-svc 死信为游标口径（N37：MongoDB 不用 skip）。
	cursorLists = append(cursorLists, struct {
		path  string
		actor *testkit.Actor
	}{"/api/v1/admin/ops/notify-svc/dead-letters", fx.SeniorAdmin})
	for _, l := range cursorLists {
		t.Run("cursor_"+strings.ReplaceAll(l.path, "/", "_"), func(t *testing.T) {
			resp := s.do(t, l.actor, http.MethodGet, l.path, nil, "")
			testkit.ExpectStatus(t, resp, http.StatusOK)
			expectCursorPage(t, resp)
			resp = s.do(t, l.actor, http.MethodGet, l.path+"?limit=100", nil, "")
			testkit.ExpectStatus(t, resp, http.StatusOK)
			expectCursorPage(t, resp)
			resp = s.do(t, l.actor, http.MethodGet, l.path+"?limit=101", nil, "")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		})
	}

	// 游标翻页：next_cursor 存在时须能取到下一页且不重复首页行；缺省=无更多。
	t.Run("cursor_next_page", func(t *testing.T) {
		// 「缺省=无更多」：本轮 CustomerA 已有本轮通知但总数远小于页大小 100，
		// 取 limit=100 时不得再返回非空 next_cursor（有更多才给游标）。
		all := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=100", nil, "")
		testkit.ExpectStatus(t, all, http.StatusOK)
		allItems := itemsOf(t, all)
		if len(allItems) == 0 {
			t.Fatal("本轮 CustomerA 已有通知（#26 等），inbox 不应为空（前置失败）")
		}
		if len(allItems) < 100 {
			if c, ok := mapOf(t, all)["next_cursor"].(string); ok && c != "" {
				t.Fatalf("items=%d < limit=100 仍返回 next_cursor（缺省应=无更多）", len(allItems))
			}
		}
		// 翻页：limit=1 时 CustomerA 有 ≥2 条本轮通知（#26 与 #30），next_cursor 必须存在并指向不同行。
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=1", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		first := itemsOf(t, resp)
		if len(first) != 1 {
			t.Fatalf("limit=1 应返回 1 行, got %d", len(first))
		}
		cursor, _ := m["next_cursor"].(string)
		if cursor == "" {
			t.Fatal("CustomerA 本轮已有 #26/#30 两条以上通知，limit=1 时 next_cursor 不得缺省")
		}
		resp = s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=1&cursor="+cursor, nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		next := itemsOf(t, resp)
		if len(next) == 0 {
			t.Fatal("next_cursor 存在却取不到下一页")
		}
		if next[0].(map[string]any)["id"] == first[0].(map[string]any)["id"] {
			t.Fatal("游标下一页不得重复首页行")
		}
	})

	// 全量例外：不分页，page_size 参数不影响返回集合。
	t.Run("full_list_exceptions", func(t *testing.T) {
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/coupons/available", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		// 全量扁平数组：无分页信封。
		base := couponIDSet(t, arrayOf(t, resp))
		// 带分页参数仍应返回同一全集（本轮身份自身集合，不用全局计数）。
		paged := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/coupons/available?page=1&page_size=1", nil, "")
		testkit.ExpectStatus(t, paged, http.StatusOK)
		got := couponIDSet(t, arrayOf(t, paged))
		if !sameStringSlice(base, got) {
			t.Fatalf("coupons/available 不分页：page_size=1 改变了返回集合（%d vs %d 行）", len(base), len(got))
		}
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/suppliers/stats", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if _, ok := mapOf(t, resp)["page"]; ok {
			t.Fatal("sourcing/suppliers/stats 为全量例外，不应有分页字段")
		}
		paged = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/suppliers/stats?page=1&page_size=1", nil, "")
		testkit.ExpectStatus(t, paged, http.StatusOK)
		if string(paged.Body) != string(resp.Body) {
			t.Fatal("sourcing/suppliers/stats 不分页：page_size=1 改变了返回内容")
		}
	})
}

// couponIDSet 取可用券列表的 coupon_id 集合（排序后用于两次请求的集合相等比较）。
func couponIDSet(t *testing.T, rows []any) []string {
	t.Helper()
	out := make([]string, 0, len(rows))
	for _, it := range rows {
		id, _ := it.(map[string]any)["coupon_id"].(string)
		if id == "" {
			t.Fatal("可用券行缺 coupon_id")
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// intValue 读计数字段：REST 分页 total/page/page_size 为 JSON 数值，
// Dashboard 卡片来自 protojson（int64 序列化为字符串），两种形态都须精确读为整数。
func intValue(t *testing.T, v any) int {
	t.Helper()
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, err := strconv.Atoi(n)
		if err != nil {
			t.Fatalf("计数字段非整数串: %q", n)
		}
		return i
	}
	t.Fatalf("计数字段非数值: %T", v)
	return 0
}

// restContentNegotiation 验 §九④ / GW12：非 GET 带 HX-Request 仍 JSON；页面表 GET 的 partial；
// 页面表外 GET 无 HTML 表示。
func restContentNegotiation(t *testing.T, s *contractSetup) {
	t.Run("non_get_with_hx_is_json", func(t *testing.T) {
		resp := s.doHdr(t, s.fx.CustomerA, http.MethodPut, "/api/v1/users/me/name",
			map[string]string{"name": "E2E Neg " + s.kit.RunID}, s.fx.CustomerA.UserID,
			http.Header{"HX-Request": []string{"true"}, "Content-Type": []string{"application/json"}})
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("非 GET 带 HX-Request 仍须 JSON, Content-Type=%q", ct)
		}
	})

	t.Run("page_table_partial_html", func(t *testing.T) {
		resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/products", nil, "",
			http.Header{"HX-Request": []string{"true"}})
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("页面表 GET + HX-Request 应渲染 partial HTML, Content-Type=%q", ct)
		}
	})

	t.Run("outside_page_table_no_html", func(t *testing.T) {
		for _, path := range []string{"/api/v1/categories", "/api/v1/promotions"} {
			resp := s.doAnonHdr(t, http.MethodGet, path, nil, "",
				http.Header{"Accept": []string{"text/html"}})
			testkit.ExpectStatus(t, resp, http.StatusOK)
			if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
				t.Fatalf("页面表外 GET 不得有 HTML 表示: %s Content-Type=%q", path, ct)
			}
		}
		// 受保护的页面表外路径同样无 HTML 表示（带身份）。
		resp := s.doHdr(t, s.admin, http.MethodGet, "/api/v1/admin/employees/options?role=inspector", nil, "",
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
			t.Fatalf("页面表外 GET 不得有 HTML 表示: Content-Type=%q", ct)
		}
	})
}

// restNoStoreAndIdempotency 验 §九⑧ 三 GET 例外 no-store，并逐端点登记幂等三类 + 例外映射。
func restNoStoreAndIdempotency(t *testing.T, s *contractSetup) {
	t.Run("three_get_no_store", func(t *testing.T) {
		of := s.res.orderA
		paths := []string{
			"/api/v1/payments/" + of.PaymentNo,
			"/api/v1/orders/" + of.OrderID + "/payments/latest",
			"/api/v1/orders/" + of.OrderID,
		}
		for _, p := range paths {
			resp := s.do(t, s.fx.CustomerA, http.MethodGet, p, nil, of.OrderID)
			testkit.ExpectStatus(t, resp, http.StatusOK)
			testkit.ExpectNoStore(t, resp)
			// 重复调用幂等、无副作用：两次响应体一致。
			resp2 := s.do(t, s.fx.CustomerA, http.MethodGet, p, nil, of.OrderID)
			testkit.ExpectStatus(t, resp2, http.StatusOK)
			testkit.ExpectNoStore(t, resp2)
			if string(resp.Body) != string(resp2.Body) {
				t.Fatalf("三 GET 例外重复调用应幂等: %s", p)
			}
		}
	})

	t.Run("idempotency_mapping", func(t *testing.T) {
		// 逐端点映射：先与阶段 0 清单、§九⑧ 已声明例外清单机械对账（缺一条即本用例失败），映射落证据。
		rows := checkIdempotencyMapping(t)
		if err := s.kit.SaveState(testkit.StateCurrent, "idempotency_mapping", "§九⑧", rows); err != nil {
			t.Fatalf("写幂等映射证据: %v", err)
		}
		t.Logf("§九⑧ 逐端点映射 %d 个写端点: %s", len(rows), idempotencyClassCounts(rows))

		// ① 唯一约束兜底：同 Idempotency-Key 同体重复下单返回同订单（OR16）。
		key := s.f.IdempotencyKey()
		items := s.itemsFor(t, s.res.product, s.fx.CustomerA.RegionID)
		r1, err := testkit.CreateOrderRaw(s.ctx, s.fx.CustomerA, items, nil, nil, "e2e idem "+s.kit.RunID, key)
		if err != nil {
			t.Fatalf("首次下单: %v", err)
		}
		testkit.ExpectStatus(t, r1, http.StatusOK)
		o1 := mapOf(t, r1)["order"].(map[string]any)["order_id"]
		r2, err := testkit.CreateOrderRaw(s.ctx, s.fx.CustomerA, items, nil, nil, "e2e idem "+s.kit.RunID, key)
		if err != nil {
			t.Fatalf("重放下单: %v", err)
		}
		testkit.ExpectStatus(t, r2, http.StatusOK)
		o2 := mapOf(t, r2)["order"].(map[string]any)["order_id"]
		if o1 != o2 {
			t.Fatalf("同键同体应返回同订单: %s vs %s", o1, o2)
		}
		// 同键不同体 → 400，绝不返回旧订单。
		r3, err := testkit.CreateOrderRaw(s.ctx, s.fx.CustomerA, items, nil, nil, "e2e idem DIFFERENT "+s.kit.RunID, key)
		if err != nil {
			t.Fatalf("同键异体: %v", err)
		}
		testkit.ExpectError(t, r3, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})

		// ② 覆盖语义：/status 与 /tags 同值重复提交均 200，读回状态不变。
		// 「同值不写审计」与重放/并发下的终态是行为结论，归阶段 9（见本子用例末尾的逐端点落位）。
		pid := s.res.draft.ProductID
		for i := 0; i < 2; i++ {
			resp := s.do(t, s.admin, http.MethodPost, "/api/v1/admin/products/"+pid+"/status",
				map[string]string{"status": "off_shelf"}, pid)
			testkit.ExpectStatus(t, resp, http.StatusOK)
		}
		got, err := testkit.GetAdminProduct(s.ctx, s.kit, s.admin, pid)
		if err != nil {
			t.Fatalf("同值 /status 重放后读回: %v", err)
		}
		if got.Status != "off_shelf" {
			t.Fatalf("同值 /status 重放后状态应不变, got %q", got.Status)
		}
		supID := s.res.dispSupplier.UserID
		glass := testkit.Tag{Category: "glass", QualityStandard: 2}
		for i := 0; i < 2; i++ {
			resp := s.do(t, s.admin, http.MethodPut, "/api/v1/admin/suppliers/"+supID+"/tags",
				map[string]any{"category": glass.Category, "quality_standard": glass.QualityStandard}, supID)
			testkit.ExpectStatus(t, resp, http.StatusOK)
		}
		if n := countSupplierTag(s.readBackSupplier(t, supID).Tags, glass); n != 1 {
			t.Fatalf("同值 /tags upsert 重放不得产生重复标签, got %d", n)
		}
		// 还原本轮一次性供应商的标签，后续子用例沿用建号态。
		resp := s.do(t, s.admin, http.MethodDelete, "/api/v1/admin/suppliers/"+supID+"/tags/"+glass.Category, nil, supID)
		testkit.ExpectStatus(t, resp, http.StatusOK)

		// ③ 状态机兜底：重复取消已取消订单 → 409（自建一次性订单，不依赖其他子用例的执行顺序）。
		of := s.newOrder(t, s.fx.CustomerA, s.res.product)
		firstCancel := s.do(t, s.fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/cancel", nil, of.OrderID)
		testkit.ExpectStatus(t, firstCancel, http.StatusOK)
		resp = s.do(t, s.fx.CustomerA, http.MethodPost, "/api/v1/orders/"+of.OrderID+"/cancel", nil, of.OrderID)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})

		// 行为结论（重放/并发终态、② 同值不写审计、例外按声明行为）逐端点归阶段 9 第 11 类：
		// PR 可达端点以 BindBehavior 指向 resilience 子用例（结论由覆盖报告对账 go test 结果派生）；
		// 截止后/故障注入端点保留 BLOCKED 并写明落位 profile 与解锁依赖（阶段 12 回填）。
		for _, r := range rows {
			key := r.Method + " " + r.Path
			switch {
			case idemBehaviorBlocked[key].profile != "":
				blk := idemBehaviorBlocked[key]
				s.bindBlocked(t, "E2E-CT-H-IDEM", r.Method, r.Path, blk.profile, "阶段 9 第 11 类："+blk.dependency)
			case idemBehaviorSubtest[key] != "":
				if err := s.kit.BindBehavior("E2E-CT-H-IDEM", r.Method, r.Path,
					[]string{"TestResilience_IdempotencyBehavior/" + idemBehaviorSubtest[key]},
					"阶段 9 第 11 类 §九⑧ "+r.Class+"（"+r.Ref+"）"); err != nil {
					t.Fatalf("coverage.BindBehavior %s: %v", key, err)
				}
			default:
				t.Fatalf("写端点未登记行为结论落位（PR subtest 或 BLOCKED）: %s", key)
			}
		}
	})
}

// restSSRStaticPaths 单独登记并验证 openapi_diff 排除的 8 个 SSR/static 路径。
func restSSRStaticPaths(t *testing.T, s *contractSetup) {
	for _, op := range ssrStaticOps {
		t.Run(strings.ReplaceAll(op.tmpl, "/", "_"), func(t *testing.T) {
			path := staticSample(op.tmpl)
			switch op.tmpl {
			case "/admin":
				resp := s.doAnonNoFollow(t, http.MethodGet, path, jsonAccept())
				testkit.ExpectStatus(t, resp, http.StatusFound)
			case "/supplier":
				// 受保护页：供应商身份导航 200 HTML；未登录按 GW9 渲染（authz 已断言）。
				resp := s.doHdr(t, s.fx.SupplierA, http.MethodGet, path, nil, "",
					http.Header{"Accept": []string{"text/html"}})
				testkit.ExpectStatus(t, resp, http.StatusOK)
				if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
					t.Fatalf("供应商 Portal 应 HTML, Content-Type=%q", ct)
				}
			case "/static/vendor/*", "/static/app/*":
				resp := s.doAnon(t, http.MethodGet, path, nil, "")
				testkit.ExpectStatus(t, resp, http.StatusOK)
				if len(resp.Body) == 0 {
					t.Fatal("静态资源不应为空体")
				}
				// 不得列出目录：请求目录前缀本身不得返回 HTML 目录索引。
				dir := op.tmpl[:strings.LastIndex(op.tmpl, "/")+1]
				dirResp := s.doAnon(t, http.MethodGet, dir, nil, "")
				if dirResp.Status == http.StatusOK && strings.Contains(dirResp.Header.Get("Content-Type"), "text/html") {
					t.Fatalf("静态路径不得列出目录: %s", dir)
				}
			default:
				resp := s.doAnonHdr(t, http.MethodGet, path, nil, "",
					http.Header{"Accept": []string{"text/html"}})
				testkit.ExpectStatus(t, resp, http.StatusOK)
				if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
					t.Fatalf("外壳页应 HTML, Content-Type=%q", ct)
				}
				// 外壳页没有 JSON 表示（GW12③）：非 HTML 协商 → 404 envelope。
				jsonResp := s.doAnonHdr(t, http.MethodGet, path, nil, "", jsonAccept())
				testkit.ExpectError(t, jsonResp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
			}
			s.bind(t, "E2E-CT-REST-SSR", http.MethodGet, op.tmpl)
		})
	}
}

// restWSHandshake 单独计 GET /ws/chat 握手（直连 notify :8089，不经 gateway）。
func restWSHandshake(t *testing.T, s *contractSetup) {
	ws, err := s.fx.CustomerA.DialWS(t, s.ctx, s.kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("WS 握手: %v", err)
	}
	defer func() { _ = ws.Close() }()
	// 握手成功且连接可用：发一条消息取 send_ack。
	msgID := s.f.ClientMsgID()
	if err := ws.Send(s.ctx, "send_message", map[string]any{
		"client_msg_id": msgID, "kind": "text", "payload": "handshake probe " + s.kit.RunID,
	}); err != nil {
		t.Fatalf("发消息: %v", err)
	}
	var ack testkit.SendAckFrame
	if err := ws.ReadType(s.ctx, "send_ack", &ack); err != nil {
		t.Fatalf("send_ack: %v", err)
	}
	if ack.ClientMsgID != msgID || ack.Seq == 0 {
		t.Fatalf("send_ack 不符: %+v", ack)
	}
	s.bind(t, "E2E-CT-REST-WS", http.MethodGet, "/ws/chat")
}
