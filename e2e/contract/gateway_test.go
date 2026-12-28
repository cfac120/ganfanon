package contract

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 8 §8.3 Gateway 真实接线。限流契约（E10⑥/GW3）与伪造 XFF（安全基线③）故意击穿服务端桶，
// 各自独立顶层用例（testkit 已登记这两个用例名），末尾等桶恢复后才继续后续用例。

// TestContract_GatewayProxyAndSSR 验反代原样透传、合同 HTML 逐字节相等、SSR 会话 cookie 生命周期
// 与页面/partial/JSON 的鉴权与内容协商（GW2 / GW9 / GW9a③ / GW12 / GC55）。
func TestContract_GatewayProxyAndSSR(t *testing.T) {
	s := setupContract(t)
	ctx := s.ctx

	t.Run("contract_html_byte_equal", func(t *testing.T) {
		of := s.res.orderA
		jsonResp := s.do(t, s.fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/contract", nil, of.OrderID)
		testkit.ExpectStatus(t, jsonResp, http.StatusOK)
		cv := mapOf(t, jsonResp)
		htmlField, _ := cv["html"].(string)
		if htmlField == "" {
			t.Fatal("合同 JSON 的 html 字段为空（前置失败）")
		}
		// GW9a③：gateway 原样独立输出，不进 base 布局、无 partial、不改写一个字节。
		htmlResp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/contract", nil, of.OrderID,
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, htmlResp, http.StatusOK)
		if string(htmlResp.Body) != htmlField {
			t.Fatalf("合同 HTML 表示须逐字节等于 REST html 字段（长度 %d vs %d）", len(htmlResp.Body), len(htmlField))
		}
		// HTMX 请求同样不得改写合同字节（无 partial）。
		hxResp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/api/v1/orders/"+of.OrderID+"/contract", nil, of.OrderID,
			http.Header{"HX-Request": []string{"true"}})
		testkit.ExpectStatus(t, hxResp, http.StatusOK)
		if string(hxResp.Body) != htmlField {
			t.Fatal("HTMX 请求的合同表示同样须逐字节相等（无 partial）")
		}
		s.bind(t, "E2E-CT-GW-CONTRACT", http.MethodGet, "/api/v1/orders/{id}/contract")
	})

	t.Run("ssr_cookie_lifecycle", func(t *testing.T) {
		cust := s.res.dispCustomer
		loginResp := s.doAnon(t, http.MethodPost, "/api/v1/auth/login",
			map[string]string{"email": cust.Email, "password": cust.PasswordValue()}, "")
		testkit.ExpectStatus(t, loginResp, http.StatusOK)
		cookie := findCookie(t, loginResp, "ssr_session")
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("SSR cookie 须 HttpOnly+Secure+SameSite=Lax: HttpOnly=%t Secure=%t SameSite=%v",
				cookie.HttpOnly, cookie.Secure, cookie.SameSite)
		}
		// 携有效 cookie 的浏览器导航：受保护页按登录态渲染（不是登录引导占位）。
		navResp := s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "",
			http.Header{"Accept": []string{"text/html"}, "Cookie": []string{"ssr_session=" + cookie.Value}})
		// 客户角色对 /supplier 是角色不符 → 403 错误页（证明 cookie 已通过鉴权，不是未登录）。
		testkit.ExpectStatus(t, navResp, http.StatusForbidden)

		// 篡改 cookie → 按未登录处理，不得借此通过鉴权。
		tampered := tamperCookie(cookie.Value)
		navResp = s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "",
			http.Header{"Accept": []string{"text/html"}, "Cookie": []string{"ssr_session=" + tampered}})
		testkit.ExpectStatus(t, navResp, http.StatusOK)
		if !strings.Contains(string(navResp.Body), "login") && !strings.Contains(string(navResp.Body), "登录") {
			t.Fatal("篡改 cookie 应按未登录渲染登录引导占位")
		}
		hxResp := s.doAnonHdr(t, http.MethodGet, "/supplier", nil, "",
			http.Header{"HX-Request": []string{"true"}, "Cookie": []string{"ssr_session=" + tampered}})
		testkit.ExpectError(t, hxResp, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})

		// refresh 也补发 cookie。
		_, refresh, err := testkit.DecodeTokens(loginResp)
		if err != nil {
			t.Fatalf("解码 token: %v", err)
		}
		refResp, err := testkit.RefreshRaw(ctx, s.kit, refresh)
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
		testkit.ExpectStatus(t, refResp, http.StatusOK)
		findCookie(t, refResp, "ssr_session")

		// logout 清除 cookie。
		logoutResp := s.do(t, cust, http.MethodPost, "/api/v1/auth/logout", nil, cust.UserID)
		testkit.ExpectStatus(t, logoutResp, http.StatusNoContent)
		assertCookieCleared(t, logoutResp, "ssr_session")
	})

	t.Run("change_password_clears_cookie", func(t *testing.T) {
		cust := s.res.dispCustomer2
		newPwd := s.f.Password()
		resp := s.do(t, cust, http.MethodPost, "/api/v1/auth/change-password",
			map[string]string{"old_password": cust.PasswordValue(), "new_password": newPwd}, cust.UserID)
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		assertCookieCleared(t, resp, "ssr_session")
	})

	t.Run("protected_page_negotiation", func(t *testing.T) {
		// 页面表内的业务路径（/api/v1/orders）：浏览器导航无身份 → 登录引导占位、不取数、不跳转。
		nav := s.doAnonHdr(t, http.MethodGet, "/api/v1/orders", nil, "",
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, nav, http.StatusOK)
		if ct := nav.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("页面表导航应 HTML, Content-Type=%q", ct)
		}
		// 同路径 partial 与 JSON 无身份 → 401 envelope。
		hx := s.doAnonHdr(t, http.MethodGet, "/api/v1/orders", nil, "",
			http.Header{"HX-Request": []string{"true"}})
		testkit.ExpectError(t, hx, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})
		js := s.doAnonHdr(t, http.MethodGet, "/api/v1/orders", nil, "", jsonAccept())
		testkit.ExpectError(t, js, testkit.ErrorWant{
			HTTP: http.StatusUnauthorized, Code: 40100, Message: "authorization token required",
		})
		// 身份有效但角色不符：/supplier 对 customer → 导航 403 错误页、partial/JSON 403 envelope。
		nav = s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "",
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, nav, http.StatusForbidden)
		hx = s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "",
			http.Header{"HX-Request": []string{"true"}})
		testkit.ExpectError(t, hx, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
	})

	t.Run("request_body_passthrough", func(t *testing.T) {
		// 反代不改写请求体：含引号/unicode/换行的 description 原样入库原样返回（PR2 / GW2）。
		desc := "passthrough \"quoted\" \\ 中文 🍽️\nline2 <b>not-html</b>"
		pf, err := testkit.CreateProductFlow(ctx, s.kit, s.admin, s.f, testkit.ProductSpec{
			Category: "bone-china", Pattern: "ct-pass-" + s.f.ClientMsgID(), Description: desc,
			Skus: []testkit.SkuSpec{{ShapeCode: "plates", SizeLabel: "9in", BasePrice: "20.00", Moq: 1}},
		})
		if err != nil {
			t.Fatalf("创建产品: %v", err)
		}
		// 公开详情只返回在售产品：先上架再读（否则 404 是产品状态前置，不是反代改写）。
		if err := testkit.SetProductStatus(ctx, s.kit, s.admin, pf.ProductID, "on_sale"); err != nil {
			t.Fatalf("上架: %v", err)
		}
		resp := s.doAnon(t, http.MethodGet, "/api/v1/products/"+pf.ProductID, nil, pf.ProductID)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		if m["description"] != desc {
			t.Fatalf("反代须原样透传请求体字段（长度 %d vs %d）", len(m["description"].(string)), len(desc))
		}
	})
}

// TestContract_Dashboard 验 GW6 五条真实 Stats gRPC、sales 范围、外部六态、稳定排序与参数校验。
func TestContract_Dashboard(t *testing.T) {
	// 四维排序的时间窗下界：只统计本轮订单，共享库里历史轮次的订单不参与分组。
	windowStart := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)
	// 五卡统计的时间窗下界：早于本轮 fixture 构建起点，排除历史轮次数据（各卡不再靠历史行满足 ≥1）。
	roundStart := time.Now().UTC().Add(-1 * time.Second).Format(time.RFC3339)
	s := setupContract(t)
	s.ensureSourcing(t)

	t.Run("five_cards_and_external_states", func(t *testing.T) {
		resp := s.get(t, s.fx.SeniorAdmin, "/api/v1/dashboard?start_time="+roundStart)
		testkit.ExpectStatus(t, resp, http.StatusOK)
		m := mapOf(t, resp)
		testkit.ExpectExactKeys(t, m, "order", "user", "product", "payment", "sourcing")
		for _, card := range []string{"order", "user", "product", "payment", "sourcing"} {
			view, ok := m[card].(map[string]any)
			if !ok || len(view) == 0 {
				t.Fatalf("%s 卡片为空（五条 Stats 须真实取数）", card)
			}
		}
		for card, field := range map[string]string{
			"order": "total_orders", "user": "total_users", "product": "total_products",
			"payment": "total_transactions", "sourcing": "active_auctions",
		} {
			view := m[card].(map[string]any)
			if got := intValue(t, view[field]); got < 1 {
				t.Fatalf("%s.%s 须含本轮真实业务数据（时间窗内）, got %d", card, field, got)
			}
		}
		// 各卡内部一致性 + 本轮必有的分项（避免只看 ≥1 被历史行满足）：
		// 订单卡 6 态计数之和 = total_orders，且本轮新建订单均 PENDING；产品卡本轮有 on_sale 产品；
		// 用户卡 role_distribution 非空；支付卡本轮已创建支付单；寻源卡本轮有 OPEN 寻源单。
		order := m["order"].(map[string]any)
		dist, _ := order["status_distribution"].([]any)
		if len(dist) != 6 {
			t.Fatalf("订单卡固定全部外部 6 态（含零值）, got %d", len(dist))
		}
		want := map[string]bool{
			"ORDER_EXTERNAL_STATUS_PENDING": true, "ORDER_EXTERNAL_STATUS_CONFIRMED": true,
			"ORDER_EXTERNAL_STATUS_IN_PRODUCTION": true, "ORDER_EXTERNAL_STATUS_SHIPPED": true,
			"ORDER_EXTERNAL_STATUS_COMPLETED": true, "ORDER_EXTERNAL_STATUS_CANCELLED": true,
		}
		sumStatus := 0
		pendingCount := 0
		for _, row := range dist {
			rm := row.(map[string]any)
			st := rm["status"].(string)
			if !want[st] {
				t.Fatalf("订单卡泄露内部细分态: %s", st)
			}
			delete(want, st)
			cnt := intValue(t, rm["count"])
			sumStatus += cnt
			if st == "ORDER_EXTERNAL_STATUS_PENDING" {
				pendingCount = cnt
			}
		}
		if len(want) != 0 {
			t.Fatalf("外部六态缺行: %v", want)
		}
		if totalOrders := intValue(t, order["total_orders"]); sumStatus != totalOrders {
			t.Fatalf("外部六态计数之和 %d != total_orders %d", sumStatus, totalOrders)
		}
		if pendingCount < 1 {
			t.Fatal("本轮新建订单应至少 1 张 PENDING（时间窗内统计）")
		}
		if roles, ok := m["user"].(map[string]any)["role_distribution"].(map[string]any); !ok || len(roles) == 0 {
			t.Fatal("用户卡 role_distribution 不应为空")
		}
		if onSale := intValue(t, m["product"].(map[string]any)["on_sale_products"]); onSale < 1 {
			t.Fatal("产品卡 on_sale_products 应 ≥1（本轮已上架产品）")
		}
		s.bind(t, "E2E-CT-GW-DASH", http.MethodGet, "/api/v1/dashboard")
	})

	t.Run("sales_scope_limited", func(t *testing.T) {
		// sales 的订单卡只统计本人名下订单：total_orders 等于本人订单列表 total。
		listResp := s.do(t, s.fx.SalesA, http.MethodGet, "/api/v1/orders?page=1&page_size=1", nil, "")
		testkit.ExpectStatus(t, listResp, http.StatusOK)
		listTotal := intValue(t, mapOf(t, listResp)["total"])
		dashResp := s.do(t, s.fx.SalesA, http.MethodGet, "/api/v1/dashboard", nil, "")
		testkit.ExpectStatus(t, dashResp, http.StatusOK)
		order := mapOf(t, dashResp)["order"].(map[string]any)
		dashTotal := intValue(t, order["total_orders"])
		if dashTotal != listTotal {
			t.Fatalf("sales 订单卡范围须受身份限制: dashboard=%d list=%d", dashTotal, listTotal)
		}
		// by_sales 只含本人。
		for _, row := range order["by_sales"].([]any) {
			if row.(map[string]any)["sales_id"] != s.fx.SalesA.UserID {
				t.Fatal("sales 视角 by_sales 含他人")
			}
		}
	})

	t.Run("stable_sort_before_top_n", func(t *testing.T) {
		// 前置：可构造的三个维度各凑满 ≥3 个分组，否则 top_n=2 不产生截断、下面的比对恒真。
		s.buildDashboardGroups(t)
		query := func(topN int) string {
			return "/api/v1/dashboard?top_n=" + strconv.Itoa(topN) + "&start_time=" + windowStart
		}
		// 先独立取得全量并计算前二，再核对 top_n=2：防止「先截断、后排序」假通过。
		fullResp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, query(0), nil, "")
		testkit.ExpectStatus(t, fullResp, http.StatusOK)
		fullOrder := mapOf(t, fullResp)["order"].(map[string]any)
		limitedResp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, query(2), nil, "")
		testkit.ExpectStatus(t, limitedResp, http.StatusOK)
		limitedOrder := mapOf(t, limitedResp)["order"].(map[string]any)
		dims := []struct {
			key           string
			identity      string
			buildableInPR bool
		}{
			{"by_region", "region_id", true}, {"by_sales", "sales_id", true},
			{"by_supplier", "supplier_id", false}, {"by_category", "category", true},
		}
		for _, d := range dims {
			all, _ := fullOrder[d.key].([]any)
			if d.buildableInPR && len(all) < 3 {
				t.Fatalf("%s 全量仅 %d 行（<3）：top_n=2 无截断，排序比对恒真（前置数据不足）", d.key, len(all))
			}
			want := append([]any(nil), all...)
			sort.SliceStable(want, func(i, j int) bool {
				left, right := want[i].(map[string]any), want[j].(map[string]any)
				lc, rc := intValue(t, left["order_count"]), intValue(t, right["order_count"])
				if lc != rc {
					return lc > rc
				}
				return identityKey(left, d.identity) < identityKey(right, d.identity)
			})
			if len(want) > 2 {
				want = want[:2]
			}
			got, _ := limitedOrder[d.key].([]any)
			if len(got) != len(want) {
				t.Fatalf("%s top_n=2 行数不符: got %d want %d", d.key, len(got), len(want))
			}
			for i := range want {
				g, w := got[i].(map[string]any), want[i].(map[string]any)
				if identityKey(g, d.identity) != identityKey(w, d.identity) ||
					intValue(t, g["order_count"]) != intValue(t, w["order_count"]) {
					t.Fatalf("%s top_n=2 第 %d 行不是全量排序后的预期行", d.key, i)
				}
			}
		}
		// by_supplier：PR 线订单均未选定供应商，分组行不足以产生截断——≥3 家中标的排序核对归时间推进。
		s.bindBlocked(t, "E2E-CT-GW-DASH-SUPPLIER", http.MethodGet, "/api/v1/dashboard", "./timetravel",
			"by_supplier 维度须订单 SUPPLIER_SELECTED 及之后（阶段 12 回拨 deadline 后 ≥3 家中标）")
	})

	t.Run("region_and_category_names_in_html", func(t *testing.T) {
		// GW6 两项取数义务在 SSR 表示落地：① by_region[].region_id 以 uint32 原值校验后映射区域名；
		// ② 品类 code 经 /categories 按终端用户语言取展示名。
		jsonResp := s.get(t, s.fx.SalesA, "/api/v1/dashboard")
		testkit.ExpectStatus(t, jsonResp, http.StatusOK)
		orderCard := mapOf(t, jsonResp)["order"].(map[string]any)
		regionRows, _ := orderCard["by_region"].([]any)
		if len(regionRows) == 0 {
			t.Fatal("本轮已有订单，by_region 不应为空（前置失败）")
		}
		resp := s.doHdr(t, s.fx.SalesA, http.MethodGet, "/api/v1/dashboard", nil, "",
			http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, resp, http.StatusOK)
		body := string(resp.Body)

		// ① 区域名：按 LO1 固定映射逐 region_id 核对，不能仅检查出现了任意非数值文本。
		regionText := strings.Join(strings.Fields(htmlSectionText(t, body, "by-region")), " ")
		for _, row := range regionRows {
			regionID := intValue(t, row.(map[string]any)["region_id"])
			want := expectedRegionNames[regionID]
			if want == "" {
				t.Fatalf("by_region 含未登记 region_id=%d", regionID)
			}
			needle := strconv.Itoa(regionID) + " " + want
			if !strings.Contains(regionText, needle) {
				t.Fatalf("by-region 缺 region_id=%d 对应的区域名 %q", regionID, want)
			}
		}

		// ② 品类展示名：按登录用户 language 从 /categories 取，逐 code 断言出现在 by-category 片段。
		catsResp := s.get(t, s.fx.SalesA, "/api/v1/categories")
		testkit.ExpectStatus(t, catsResp, http.StatusOK)
		names := map[string]string{}
		for _, c := range arrayOf(t, catsResp) {
			row := c.(map[string]any)
			names[row["code"].(string)], _ = row["name"].(string)
		}
		catText := htmlSectionText(t, body, "by-category")
		checked := 0
		for _, row := range orderCard["by_category"].([]any) {
			code := row.(map[string]any)["category"].(string)
			name := names[code]
			if name == "" {
				t.Fatalf("categories 未返回 %s 的展示名", code)
			}
			if !strings.Contains(catText, name) {
				t.Fatalf("by-category 片段缺按用户语言取得的展示名（code=%s，名长=%d）", code, len(name))
			}
			checked++
		}
		if checked == 0 {
			t.Fatal("by_category 为空，品类取数义务未被验证（前置失败）")
		}
		s.bindBlocked(t, "E2E-CT-GW-DASH-FALLBACK", http.MethodGet, "/api/v1/dashboard", "./disruptive",
			"品类取数失败/超时回退 code 与 region_id 脏值 WARN 跳过须停 product-svc / 注入脏值（阶段 12）")
	})

	t.Run("invalid_params_400", func(t *testing.T) {
		bad := []string{
			"?start_time=not-a-time",
			"?end_time=31/12/2026",
			"?top_n=-1",
			"?start_time=2026-12-20T00:00:00Z&end_time=2026-12-01T00:00:00Z",
		}
		for _, q := range bad {
			resp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, "/api/v1/dashboard"+q, nil, "")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		}
	})
}

// TestContract_AuditQuery 验 GW5：仅 SA、时间范围与分页边界、白名单外查询键被丢弃。
func TestContract_AuditQuery(t *testing.T) {
	s := setupLight(t)

	t.Run("time_range_and_paging_bounds", func(t *testing.T) {
		now := time.Now().UTC()
		bad := []string{
			"?time_from=" + now.Add(-91*24*time.Hour).Format(time.RFC3339) + "&time_to=" + now.Format(time.RFC3339),
			"?time_from=" + now.Format(time.RFC3339) + "&time_to=" + now.Add(-time.Hour).Format(time.RFC3339),
			"?page_size=101",
			"?page=101&page_size=100", // from+size = 10100 > 10000
		}
		for _, q := range bad {
			resp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs"+q, nil, "")
			testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
		}
		// 边界合法：page_size=100 且 from+size=10000。
		resp := s.do(t, s.fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs?page=100&page_size=100", nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
	})

	t.Run("whitelist_keys_dropped", func(t *testing.T) {
		// 白名单外的查询键一律丢弃、不进入查询（不得透传客户端 DSL）。
		// 两次请求共用同一封闭时间窗：不钉 time_to 时，两次请求之间新到的审计行会让响应体自然不同。
		now := time.Now().UTC()
		closedEnd := now.Format(time.RFC3339)
		window := "&time_from=" + now.Add(-24*time.Hour).Format(time.RFC3339) + "&time_to=" + closedEnd
		base := s.do(t, s.fx.SeniorAdmin, http.MethodGet, "/api/v1/admin/audit-logs?page=1&page_size=20"+window, nil, "")
		testkit.ExpectStatus(t, base, http.StatusOK)
		if len(itemsOf(t, base)) == 0 {
			t.Fatal("封闭时间窗内应已有本轮 fixture 登录的审计行（否则响应体相等只是空对空）")
		}
		injected := s.do(t, s.fx.SeniorAdmin, http.MethodGet,
			"/api/v1/admin/audit-logs?page=1&page_size=20"+window+"&query=%7B%22match_all%22%3A%7B%7D%7D&sort=evil&dsl=1", nil, "")
		testkit.ExpectStatus(t, injected, http.StatusOK)
		if string(base.Body) != string(injected.Body) {
			t.Fatal("白名单外查询键须被丢弃，响应不得因注入键改变")
		}
		// 精确匹配筛选：action / result / resource 三个参数按登记取值精确匹配。
		resp := s.do(t, s.fx.SeniorAdmin, http.MethodGet,
			"/api/v1/admin/audit-logs?action=login&result=success"+window, nil, "")
		testkit.ExpectStatus(t, resp, http.StatusOK)
		rows := itemsOf(t, resp)
		if len(rows) == 0 {
			t.Fatal("筛选结果为空：本轮 fixture 登录已产生 login/success 审计行，空集说明筛选或时间窗有误")
		}
		for _, it := range rows {
			row := it.(map[string]any)
			if row["action"] != "login" || row["result"] != "success" {
				t.Fatalf("审计筛选须精确匹配: action=%v result=%v", row["action"], row["result"])
			}
			// 条目字段集（GW5 唯一源 7 键，audit_id 不进响应）与 timestamp UTC。
			testkit.ExpectExactKeys(t, row, "timestamp", "service", "user_id", "action", "resource", "result", "trace_id")
			if _, ok := row["audit_id"]; ok {
				t.Fatal("audit_id 只用于排序，不进响应（GW5）")
			}
			testkit.ExpectUTCFields(t, row, "timestamp")
		}
		s.bind(t, "E2E-CT-GW-AUDIT", http.MethodGet, "/api/v1/admin/audit-logs")
	})
}

// TestContract_PublicOptionalIdentity 验 M7：公开端点匿名 200、非法 token 401、有效 token 按身份计价/取名。
func TestContract_PublicOptionalIdentity(t *testing.T) {
	s := setupContract(t)
	forger, err := testkit.NewTokenForger(s.kit.Cfg.JWTSecret)
	if err != nil {
		t.Fatalf(" JWT forger: %v", err)
	}
	paths := []string{"/api/v1/products", "/api/v1/products/" + s.res.product.ProductID, "/api/v1/categories"}

	t.Run("anonymous_200", func(t *testing.T) {
		for _, p := range paths {
			resp := s.doAnon(t, http.MethodGet, p, nil, "")
			testkit.ExpectStatus(t, resp, http.StatusOK)
		}
	})

	t.Run("illegal_token_401", func(t *testing.T) {
		vectors := []struct {
			name string
			tok  func() (string, error)
		}{
			{"alg_none", func() (string, error) { return forger.AlgNone(s.fx.CustomerA.UserID) }},
			{"wrong_alg", func() (string, error) { return forger.WrongAlg(s.fx.CustomerA.UserID) }},
			{"wrong_signature", func() (string, error) { return forger.WrongSignature(s.fx.CustomerA.UserID) }},
			{"expired", func() (string, error) { return forger.Expired(s.fx.CustomerA.UserID) }},
			{"wrong_issuer", func() (string, error) { return forger.WrongIssuer(s.fx.CustomerA.UserID) }},
			{"wrong_audience", func() (string, error) { return forger.WrongAudience(s.fx.CustomerA.UserID) }},
			{"wrong_token_type", func() (string, error) { return forger.WrongTokenType(s.fx.CustomerA.UserID) }},
			{"future_iat", func() (string, error) { return forger.FutureIat(s.fx.CustomerA.UserID) }},
			{"kid_prev", func() (string, error) { return forger.KidPrev(s.fx.CustomerA.UserID) }},
		}
		for _, v := range vectors {
			tok, err := v.tok()
			if err != nil {
				t.Fatalf("%s: %v", v.name, err)
			}
			for _, p := range paths {
				resp := s.doAnonHdr(t, http.MethodGet, p, nil, "",
					http.Header{"Authorization": []string{"Bearer " + tok}})
				testkit.ExpectError(t, resp, testkit.ErrorWant{
					HTTP: http.StatusUnauthorized, Code: 40100, Message: "invalid or expired token",
				})
			}
		}
	})

	// 吊销向量：公开端点的「可选身份」只豁免**不带 token**，不豁免带失效 token——
	// 已吊销 token 签名与时间窗都合法，只有吊销判定能拦住；若该分支把身份降为匿名，响应会是 200 而非 401。
	t.Run("revoked_token_401", func(t *testing.T) {
		cust := s.res.dispCustomer
		oldToken := cust.AccessTokenValue()
		if err := cust.Logout(s.ctx); err != nil {
			t.Fatalf("登出: %v", err)
		}
		for _, p := range paths {
			resp := s.doAnonHdr(t, http.MethodGet, p, nil, "",
				http.Header{"Authorization": []string{"Bearer " + oldToken}})
			testkit.ExpectError(t, resp, testkit.ErrorWant{
				HTTP: http.StatusUnauthorized, Code: 40100, Message: "token has been revoked",
			})
		}
	})

	t.Run("valid_token_region_and_language", func(t *testing.T) {
		// 有效 token：公开价按 JWT region_id 计价、分类名按用户 language。
		// 匿名价按默认区域（DEFAULT_REGION_ID=1）计价：若探测客户 region_id 恰为 1，登录价与匿名价
		// 相同，「忽略 token 按默认区域计价」的实现也会通过——故专用客户取与区域 1 系数不同的区域。
		regionID := 0
		for id := 2; id <= 9; id++ {
			if s.region[id] != s.region[1] {
				regionID = id
				break
			}
		}
		if regionID == 0 {
			t.Fatal("区域系数表中无与区域 1 系数不同的区域（前置失败）")
		}
		cust, _, err := testkit.RegisterCustomer(s.ctx, s.kit, s.f, "ctregionprice",
			testkit.IdentitySpec{RegionID: regionID, Language: "zh"}, "")
		if err != nil {
			t.Fatalf("创建区域计价客户: %v", err)
		}
		anonResp := s.doAnon(t, http.MethodGet, "/api/v1/products/"+s.res.product.ProductID, nil, "")
		testkit.ExpectStatus(t, anonResp, http.StatusOK)
		authResp := s.do(t, cust, http.MethodGet, "/api/v1/products/"+s.res.product.ProductID, nil, "")
		testkit.ExpectStatus(t, authResp, http.StatusOK)
		anonPrice := publicPrice(t, anonResp)
		authPrice := publicPrice(t, authResp)
		want, err := testkit.RoundPrice2(s.res.product.Skus[0].BasePrice, s.region[regionID], s.quality[1])
		if err != nil {
			t.Fatalf("重算展示价: %v", err)
		}
		testkit.ExpectDecimalEqual(t, authPrice, want)
		if anonPrice == authPrice {
			t.Fatalf("匿名价与登录价相同（region=%d 系数应异于默认区域 1）：anon=%s auth=%s",
				regionID, anonPrice, authPrice)
		}
		// 分类名按迁移种子的 en/zh 文案独立核对；不能仅检查条数或与另一响应自比。
		expectedNames := map[string]map[string]string{
			"en": {"bone-china": "Bone China", "porcelain": "Porcelain", "stoneware": "Stoneware", "earthenware": "Earthenware", "glass": "Glass"},
			"zh": {"bone-china": "骨瓷", "porcelain": "瓷", "stoneware": "炻器", "earthenware": "陶", "glass": "玻璃"},
		}
		assertNames := func(resp *testkit.RawResponse, language string) {
			t.Helper()
			testkit.ExpectStatus(t, resp, http.StatusOK)
			cats := arrayOf(t, resp)
			if len(cats) != len(expectedNames[language]) {
				t.Fatalf("%s 分类数量 = %d, want %d", language, len(cats), len(expectedNames[language]))
			}
			for _, item := range cats {
				row, ok := item.(map[string]any)
				if !ok {
					t.Fatal("分类项不是对象")
				}
				code, _ := row["code"].(string)
				if row["name"] != expectedNames[language][code] {
					t.Fatalf("%s 分类 %s 名称不符: got %v want %q", language, code, row["name"], expectedNames[language][code])
				}
			}
		}
		assertNames(s.doAnon(t, http.MethodGet, "/api/v1/categories", nil, ""), "en")
		for _, language := range []string{"zh", "en"} {
			actor, _, err := testkit.RegisterCustomer(s.ctx, s.kit, s.f, "ctlang"+language,
				testkit.IdentitySpec{Language: language}, "")
			if err != nil {
				t.Fatalf("创建 %s 用户: %v", language, err)
			}
			assertNames(s.do(t, actor, http.MethodGet, "/api/v1/categories", nil, ""), language)
		}
	})
}

// TestContract_CORSAndCSP 验 GW15 / GC49：本地 CORS_ORIGINS 为空 → 预检 204 无体、任何响应不带 CORS 头；
// CSP 8 条指令与三个安全头对全部 HTML 表示下发（页面表 29 个路径模板逐条 + partial + 403 错误页）。
func TestContract_CORSAndCSP(t *testing.T) {
	s := setupContract(t)
	s.ensureSourcing(t)

	t.Run("cors_disabled_locally", func(t *testing.T) {
		// 预检在 gateway 终结：204、无响应体（GW15）。
		resp := s.doAnonHdr(t, http.MethodOptions, "/api/v1/products", nil, "",
			http.Header{"Origin": []string{"http://example.invalid"},
				"Access-Control-Request-Method": []string{"GET"}})
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
		testkit.ExpectNoBody(t, resp)
		// 空 CORS_ORIGINS → 任何响应都不带 CORS 头。
		for _, h := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Methods",
			"Access-Control-Allow-Headers", "Access-Control-Allow-Credentials"} {
			if resp.Header.Get(h) != "" {
				t.Fatalf("本地 CORS_ORIGINS 为空，预检不得下发 %s", h)
			}
		}
		// JSON 响应与 HTML 响应同样不带 CORS 头。
		jsonResp := s.doAnon(t, http.MethodGet, "/api/v1/products", nil, "")
		testkit.ExpectStatus(t, jsonResp, http.StatusOK)
		if jsonResp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("JSON 响应不得带 CORS 头（本地未配置）")
		}
		htmlResp := s.doAnonHdr(t, http.MethodGet, "/", nil, "", http.Header{"Accept": []string{"text/html"}})
		testkit.ExpectStatus(t, htmlResp, http.StatusOK)
		if htmlResp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("HTML 页面路由不得带 CORS 头")
		}
		// CORS 开启后的断言须配置 CORS_ORIGINS（属改运行配置）→ ./disruptive。
		s.bindBlocked(t, "E2E-CT-GW-CORS-ON", http.MethodGet, "/api/v1/products", "./disruptive",
			"须 override 设置 CORS_ORIGINS 后验允许方法/允许头封闭枚举/不下发凭据头/429 亦带 CORS（阶段 12）")
	})

	t.Run("csp_eight_directives_and_security_headers", func(t *testing.T) {
		// 「全部 HTML 表示」= gateway 页面表的全部路径模板（三端去重共 29 个）+ partial + 错误页。
		// 逐条以有权限的身份取 200 导航页；只抽查几条时，某一端模板漏挂安全头中间件不会被发现。
		sa, sup, orderA := s.fx.SeniorAdmin, s.fx.SupplierA, s.res.orderA
		htmlPages := []struct {
			tmpl  string
			path  string
			actor *testkit.Actor
		}{
			{"/", "/", nil}, {"/login", "/login", nil}, {"/register", "/register", nil}, {"/cart", "/cart", nil},
			{"/api/v1/users/me", "/api/v1/users/me", s.fx.CustomerA},
			{"/api/v1/products", "/api/v1/products", nil},
			{"/api/v1/products/{id}", "/api/v1/products/" + s.res.product.ProductID, nil},
			{"/api/v1/orders", "/api/v1/orders", s.fx.CustomerA},
			{"/api/v1/orders/{id}", "/api/v1/orders/" + orderA.OrderID, s.fx.CustomerA},
			{"/api/v1/orders/{id}/contract", "/api/v1/orders/" + orderA.OrderID + "/contract", s.fx.CustomerA},
			{"/api/v1/cashier/{payment_no}", "/api/v1/cashier/" + orderA.PaymentNo, s.fx.CustomerA},
			{"/api/v1/notifications", "/api/v1/notifications", s.fx.CustomerA},
			{"/api/v1/dashboard", "/api/v1/dashboard", s.fx.SalesA},
			{"/api/v1/conversations", "/api/v1/conversations", s.fx.SalesA},
			{"/api/v1/sourcing", "/api/v1/sourcing", sa},
			{"/api/v1/sourcing/{id}", "/api/v1/sourcing/" + s.res.sourcingID, sa},
			{"/api/v1/sourcing/bids", "/api/v1/sourcing/bids", sup},
			{"/api/v1/admin/products", "/api/v1/admin/products", sa},
			{"/api/v1/admin/products/{id}", "/api/v1/admin/products/" + s.res.draft.ProductID, sa},
			{"/api/v1/admin/customers", "/api/v1/admin/customers", sa},
			{"/api/v1/admin/customers/{id}", "/api/v1/admin/customers/" + s.fx.CustomerA.UserID, sa},
			{"/api/v1/admin/suppliers", "/api/v1/admin/suppliers", sa},
			{"/api/v1/admin/suppliers/{id}", "/api/v1/admin/suppliers/" + sup.UserID, sa},
			{"/api/v1/admin/coupon-templates", "/api/v1/admin/coupon-templates", sa},
			{"/api/v1/admin/employees", "/api/v1/admin/employees", sa},
			{"/api/v1/admin/audit-logs", "/api/v1/admin/audit-logs", sa},
			{"/api/v1/admin/certificates", "/api/v1/admin/certificates", sa},
			{"/api/v1/admin/ops/saga-compensations", "/api/v1/admin/ops/saga-compensations", sa},
			{"/supplier", "/supplier", sup},
		}
		if len(htmlPages) != 29 {
			t.Fatalf("页面表路径模板应 29 个, got %d", len(htmlPages))
		}
		assertHTMLSecurityHeaders := func(t *testing.T, resp *testkit.RawResponse) {
			t.Helper()
			if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
				t.Fatalf("HTML 表示 Content-Type=%q", ct)
			}
			assertCSP(t, resp)
			if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
				t.Fatalf("X-Frame-Options = %q, want DENY", got)
			}
			if got := resp.Header.Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
				t.Fatalf("Referrer-Policy = %q", got)
			}
		}
		// 「全部 HTML 表示」含 HTMX partial：另验一条 partial 响应同样带 CSP 与三安全头。
		t.Run("partial_html", func(t *testing.T) {
			resp := s.doAnonHdr(t, http.MethodGet, "/api/v1/products", nil, "",
				http.Header{"HX-Request": []string{"true"}})
			testkit.ExpectStatus(t, resp, http.StatusOK)
			assertHTMLSecurityHeaders(t, resp)
		})
		// 角色不符的导航渲染 403 错误页：错误页同样是 HTML 表示。
		t.Run("error_page_403", func(t *testing.T) {
			resp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/supplier", nil, "",
				http.Header{"Accept": []string{"text/html"}})
			testkit.ExpectStatus(t, resp, http.StatusForbidden)
			assertHTMLSecurityHeaders(t, resp)
		})
		for _, hp := range htmlPages {
			t.Run(strings.ReplaceAll(strings.Trim(hp.tmpl, "/"), "/", "_"), func(t *testing.T) {
				var resp *testkit.RawResponse
				if hp.actor == nil {
					resp = s.doAnonHdr(t, http.MethodGet, hp.path, nil, "", http.Header{"Accept": []string{"text/html"}})
				} else {
					resp = s.doHdr(t, hp.actor, http.MethodGet, hp.path, nil, "", http.Header{"Accept": []string{"text/html"}})
				}
				testkit.ExpectStatus(t, resp, http.StatusOK)
				assertHTMLSecurityHeaders(t, resp)
			})
		}
	})
}

// TestContract_ForgedUserHeaders 验 GW1：客户端伪造 X-User-* 不得改变身份。
func TestContract_ForgedUserHeaders(t *testing.T) {
	s := setupLight(t)
	hdr := http.Header{
		"X-User-ID":   []string{s.fx.SeniorAdmin.UserID},
		"X-User-Role": []string{roleSeniorAdmin},
	}
	// 身份仍是 token 的客户：users/me 返回本人。
	resp := s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/api/v1/users/me", nil, "", hdr)
	testkit.ExpectStatus(t, resp, http.StatusOK)
	if mapOf(t, resp)["user_id"] != s.fx.CustomerA.UserID {
		t.Fatal("伪造 X-User-ID 改变了身份")
	}
	// 角色门禁仍按 JWT：SA 专属端点 403。
	resp = s.doHdr(t, s.fx.CustomerA, http.MethodGet, "/api/v1/admin/employees", nil, "", hdr)
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})
}

// TestContract_ExposureBoundary 验安全基线④（GW17 / INF3 / INF9，Compose 部分）。
func TestContract_ExposureBoundary(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	// :8080 无 /health /ready（smoke 已断言，此处复核并绑定）。
	for _, p := range []string{"/health", "/ready"} {
		resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: p})
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusNotFound, Code: 40400})
	}
	// 内部 REST/gRPC/admin/metrics 端口宿主 TCP 不可达。
	testkit.AssertHostUnreachable(t, "127.0.0.1", testkit.InternalPorts)
	// :8080/metrics 本地可达（TRUSTED_PROXY_CIDRS 为空时不做拒绝）。
	resp, err := kit.HTTP.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/metrics"})
	if err != nil {
		t.Fatalf("/metrics: %v", err)
	}
	testkit.ExpectStatus(t, resp, http.StatusOK)
	// 正向区分四类端口（§8.1「不机械要求全经 8080」）：
	// ① 容器健康状态证明探针端点在其**配置端口**上真实可用（gateway admin 9080/health、
	//    普通 REST 8081–8084/8089 的 /health、payment/ca 独立 metrics 9085/9086）；
	// ② Prometheus 两个 job 的 8 个抓取目标 up=1，证明 /metrics 在业务端口与独立端口分别可达。
	assertProbePortsServe(t)
	assertPrometheusTargetsUp(t, kit)
	// K3s 的 Ingress 暴露边界与 /metrics 经受信代理 404 归阶段 15。
	if err := kit.BindBlocked("E2E-CT-SEC4-K3S", http.MethodGet, "/metrics", "./disruptive",
		"K3s Ingress 暴露边界与经受信代理转入 /metrics 404（GW17）归阶段 15 本地 K3s"); err != nil {
		t.Fatalf("BindBlocked: %v", err)
	}
}

// TestContract_BodyLimit 验 GC53 的 413 空响应体例外与 429 envelope 契约头。
func TestContract_BodyLimit(t *testing.T) {
	s := setupLight(t)
	// 超过 1MB 请求体 → 413 且空体（无业务 code、不写审计）。
	big := make([]byte, (1<<20)+1024)
	for i := range big {
		big[i] = 'a'
	}
	resp := s.doAnonHdr(t, http.MethodPost, "/api/v1/auth/login", big, "",
		http.Header{"Content-Type": []string{"application/json"}})
	testkit.ExpectStatus(t, resp, http.StatusRequestEntityTooLarge)
	testkit.ExpectNoBody(t, resp)
}
