package contract

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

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
		for _, it := range arrayOf(t, resp) {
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
		for _, it := range itemsOf(t, resp) {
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
		for _, it := range itemsOf(t, resp) {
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
		for _, it := range itemsOf(t, resp) {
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
		for _, it := range itemsOf(t, resp) {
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
		for _, it := range itemsOf(t, resp) {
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
		// GW5：审计查询信封。
		resp = s.do(t, fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		testkit.ExpectExactKeys(t, mapOf(t, resp), "total", "page", "page_size", "items")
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

		// 报价 updated_at：首次报价为 null（键存在），值变化后有值且 UTC。
		s.ensureSourcing(t)
		sid := s.res.sourcingID
		body := map[string]any{"quote_amount": "77.00", "quote_lead_days": 9}
		resp = s.do(t, fx.SupplierB, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		bm := mapOf(t, resp)
		if _, present := bm["updated_at"]; !present {
			t.Fatal("报价 updated_at 键必须存在（首次可为 null）")
		}
		body["quote_amount"] = "78.00"
		resp = s.do(t, fx.SupplierB, http.MethodPost, "/api/v1/sourcing/"+sid+"/bids", body, sid)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		bm = mapOf(t, resp)
		upd, ok := bm["updated_at"].(string)
		if !ok || upd == "" {
			t.Fatalf("值变化后 updated_at 须有值: %v", bm["updated_at"])
		}
		testkit.ExpectISO8601UTC(t, upd)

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
			// 默认页：page=1 / page_size=20。
			resp := get(l.path)
			testkit.ExpectStatus(t, resp, http.StatusOK)
			m := mapOf(t, resp)
			if err := testkit.CheckOffsetPage(m, intValue(t, m["total"]), 1, 20); err != nil {
				t.Fatal(err)
			}
			// 边界：page_size=100 合法。
			resp = get(l.path + "?page=1&page_size=100")
			testkit.ExpectStatus(t, resp, http.StatusOK)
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
		resp := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=1", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		first := itemsOf(t, resp)
		if len(first) != 1 {
			t.Fatalf("limit=1 应返回 1 行, got %d", len(first))
		}
		cursor, _ := m["next_cursor"].(string)
		if cursor == "" {
			// 缺省=无更多：以全量拉取正向证伪「还有下一页」——本轮 inbox 恰 1 行才合法。
			all := s.do(t, fx.CustomerA, http.MethodGet, "/api/v1/notifications?limit=100", nil, "")
			testkit.ExpectStatus(t, all, http.StatusOK)
			if got := len(itemsOf(t, all)); got != 1 {
				t.Fatalf("next_cursor 缺省应=无更多，但全量有 %d 行", got)
			}
			return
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
		_ = arrayOf(t, resp)
		resp = s.do(t, s.admin, http.MethodGet, "/api/v1/sourcing/suppliers/stats", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		if _, ok := mapOf(t, resp)["page"]; ok {
			t.Fatal("sourcing/suppliers/stats 为全量例外，不应有分页字段")
		}
	})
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

// restNoStoreAndIdempotency 验 §九⑧ 三 GET 例外 no-store，并逐端点登记幂等三类 + 例外 + 口径出入映射。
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

		// ③ 状态机兜底：重复取消已取消订单 → 409。
		oid := s.res.orderCancel.OrderID
		resp = s.do(t, s.fx.CustomerA, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", nil, oid)
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusConflict, Code: 40900})

		// 行为结论（重放/并发终态、② 同值不写审计、例外按声明行为、口径出入按其登记口径）
		// 逐端点归阶段 9 第 11 类。
		for _, r := range rows {
			s.bindBlocked(t, "E2E-CT-H-IDEM", r.Method, r.Path, "./resilience",
				"阶段 9 第 11 类：§九⑧ "+r.Class+" 类的重放/并发终态结论（"+r.Ref+"）")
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
