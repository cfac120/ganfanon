package journey

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.5 寻源到订单完成（PR 线覆盖到「寻源 OPEN + 三家报价」）。
// 截止/选定/履约/尾款/完成（主链后 6 段）归 ./timetravel（阶段 12 执行后回填），本文件不覆盖。

// TestJourney_SourcingOpenQuotes 定金+签章 → order.confirmed 生成寻源 → 受邀集合/材质覆盖/最低质量/快照 →
// 三供应商不同价格交期报价、第四受邀者不报价、未受邀者报价 403（S1/S2/S4/S6）。
func TestJourney_SourcingOpenQuotes(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	cust := fx.CustomerA
	// 订单取双材质（bone-china + porcelain），才能把匹配判据 ① 材质全量覆盖 与 ③ 质量等级分开验证
	// （单材质订单区分不了「集合全覆盖」与「有交集」，E 的未受邀也无法只归因于质量）：
	//   - G：仅 bone-china quality1——质量达标、只覆盖订单两种材质之一 → 不得受邀（①）；
	//   - E：补 porcelain quality0 后覆盖订单全部材质，但质量 0 < 1 → 不得受邀（③）；
	//   - A/B/C/D/F：5 材质 quality1 → 受邀。
	tagsG := []testkit.Tag{{Category: "bone-china", QualityStandard: 1}}
	supG, err := testkit.SetupSupplier(ctx, kit, s.admin, s.f, "srcg", testkit.IdentitySpec{}, tagsG)
	if err != nil {
		t.Fatalf("注册单材质供应商 G: %v", err)
	}
	fx.SupplierTags[supG.UserID] = tagsG
	tagsE := append(append([]testkit.Tag(nil), fx.SupplierTags[fx.SupplierE.UserID]...),
		testkit.Tag{Category: "porcelain", QualityStandard: 0})
	eTagBody, _ := json.Marshal(map[string]any{"category": "porcelain", "quality_standard": 0})
	eTagResp, err := s.admin.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPut, Path: "/api/v1/admin/suppliers/" + fx.SupplierE.UserID + "/tags", Body: eTagBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: fx.SupplierE.UserID,
	})
	if err != nil {
		t.Fatalf("供应商 E 补 porcelain 标签: %v", err)
	}
	testkit.ExpectStatus(t, eTagResp, http.StatusOK)
	fx.SupplierTags[fx.SupplierE.UserID] = tagsE
	// §5.3：等供应商副本与标签同步到 sourcing 后再触发订单确认，避免把 Kafka 延迟误判为不匹配。
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF, supG} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("供应商 %s 副本/标签同步: %v", sup.UserID, err)
		}
	}
	// 双材质、质量 SGS(1) 订单：bone-china 与 porcelain 各一行。
	pf := s.newProduct(t, "100.00", 1)
	pfPorcelain, err := testkit.CreateProductFlow(ctx, kit, s.admin, s.f, testkit.ProductSpec{
		Category: "porcelain", Pattern: "src-" + s.f.ClientMsgID(),
		Skus: []testkit.SkuSpec{{ShapeCode: "cups-mugs", SizeLabel: "8oz", BasePrice: "60.00", Moq: 1}},
	})
	if err != nil {
		t.Fatalf("创建 porcelain 产品: %v", err)
	}
	if err := testkit.SetProductStatus(ctx, kit, s.admin, pfPorcelain.ProductID, "on_sale"); err != nil {
		t.Fatalf("上架 porcelain 产品: %v", err)
	}
	items := append(s.itemsFor(t, pf, cust.RegionID, 1, 1), s.itemsFor(t, pfPorcelain, cust.RegionID, 1, 1)...)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	cv, err := of.GetContract(ctx)
	if err != nil {
		t.Fatalf("取合同: %v", err)
	}
	signResp, err := of.SignContract(ctx, cust.CertID, cv.DocumentHash)
	if err != nil {
		t.Fatalf("签章: %v", err)
	}
	testkit.ExpectStatus(t, signResp, http.StatusOK)
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitOrderStatus(ctx, kit, obs, of.OrderID, "SOURCING", testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("未到 SOURCING: %v", err)
	}
	// 等真实 order.confirmed 生成寻源单。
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
	if sr.Status != "OPEN" {
		t.Fatalf("寻源单应 OPEN, got %s", sr.Status)
	}
	if err := kit.VerifyL18Audit(ctx, "寻源单生成审计", sr.ID, map[string]string{
		"resource": "sourcing:" + sr.ID, "service": "sourcing-svc", "action": "create_sourcing", "result": "success",
	}, time.Now().Add(-5*time.Minute), "success"); err != nil {
		t.Fatalf("create_sourcing 审计未命中: %v", err)
	}
	// 材质覆盖 / 最低质量等级 / 明细快照：材质集合 = 订单行材质去重（比较时不依赖顺序，纪律 3）。
	gotCats := append([]string(nil), sr.Categories...)
	slices.Sort(gotCats)
	if !slices.Equal(gotCats, []string{"bone-china", "porcelain"}) || sr.QualityStandard != 1 {
		t.Fatalf("寻源材质/质量不符: categories=%v quality=%d", sr.Categories, sr.QualityStandard)
	}
	orderItems, err := obs.OrderItemsByOrderID(ctx, of.OrderID)
	if err != nil || len(orderItems) != len(sr.Items) {
		t.Fatalf("寻源 items 快照数量不符: got=%d want=%d err=%v", len(sr.Items), len(orderItems), err)
	}
	orderItemByKey := map[string]testkit.OrderItemSnapshot{}
	for _, it := range orderItems {
		orderItemByKey[it.ProductName+"\x00"+it.Spec] = it
	}
	for _, it := range sr.Items {
		want, ok := orderItemByKey[it.ProductName+"\x00"+it.Spec]
		if !ok || want.Qty != it.Qty {
			t.Fatalf("寻源明细快照与订单不一致: %+v", it)
		}
	}

	// 受邀集合：A/B/C/D/F 全 5 材质 quality1 ≥ SGS → 受邀；E 单材质 quality0 < 1 → 未受邀。
	invited, err := obs.SourcingInvitedSuppliers(ctx, sr.ID)
	if err != nil {
		t.Fatalf("查邀约快照: %v", err)
	}
	invitedSet := map[string]bool{}
	for _, id := range invited {
		invitedSet[id] = true
	}
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierF} {
		if !invitedSet[sup.UserID] {
			t.Fatalf("供应商 %s 应在邀约快照", sup.UserID)
		}
	}
	if invitedSet[fx.SupplierE.UserID] {
		t.Fatalf("供应商 E（覆盖订单全部材质但 quality0<SGS，判据③）不应受邀")
	}
	if invitedSet[supG.UserID] {
		t.Fatalf("供应商 G（质量达标但只覆盖订单两种材质之一，判据①）不应受邀：材质未全量覆盖不得降为单 category 匹配")
	}

	// 三供应商不同价格/交期报价（A/B/C），D 受邀不报价。
	bid := func(sup *testkit.Actor, amount string, leadDays int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"quote_amount": amount, "quote_lead_days": leadDays})
		resp, err := sup.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/sourcing/" + sr.ID + "/bids", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sr.ID,
		})
		if err != nil {
			t.Fatalf("供应商报价: %v", err)
		}
		testkit.ExpectStatus(t, resp, http.StatusOK)
	}
	bid(fx.SupplierA, "90.00", 10)
	bid(fx.SupplierB, "85.00", 15)
	bid(fx.SupplierC, "95.00", 8)

	// 未受邀供应商 E 报价 → 403。
	eBody, _ := json.Marshal(map[string]any{"quote_amount": "80.00", "quote_lead_days": 5})
	eResp, err := fx.SupplierE.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/sourcing/" + sr.ID + "/bids", Body: eBody,
		Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sr.ID,
	})
	if err != nil {
		t.Fatalf("未受邀报价: %v", err)
	}
	testkit.ExpectError(t, eResp, testkit.ErrorWant{HTTP: http.StatusForbidden, Code: 40300})

	// 报价落库（管理端详情 bids 含 A/B/C，不含 D/E）。
	detailResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/sourcing/" + sr.ID, BusinessID: sr.ID})
	if err != nil {
		t.Fatalf("寻源详情: %v", err)
	}
	testkit.ExpectStatus(t, detailResp, http.StatusOK)
	var detail struct {
		Bids []struct {
			SupplierID    string  `json:"supplier_id"`
			QuoteAmount   string  `json:"quote_amount"`
			QuoteLeadDays int     `json:"quote_lead_days"`
			CreatedAt     string  `json:"created_at"`
			UpdatedAt     *string `json:"updated_at"`
		} `json:"bids"`
	}
	testkit.DecodeJSON(t, detailResp, &detail)
	bidBySup := map[string]string{}
	leadBySup := map[string]int{}
	for _, b := range detail.Bids {
		bidBySup[b.SupplierID] = b.QuoteAmount
		leadBySup[b.SupplierID] = b.QuoteLeadDays
		testkit.ExpectISO8601UTC(t, b.CreatedAt)
		if b.UpdatedAt != nil {
			testkit.ExpectISO8601UTC(t, *b.UpdatedAt)
		}
	}
	if len(bidBySup) != 3 {
		t.Fatalf("应恰 3 家报价, got %d", len(bidBySup))
	}
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierA.UserID], "90.00")
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierB.UserID], "85.00")
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierC.UserID], "95.00")
	if leadBySup[fx.SupplierA.UserID] != 10 || leadBySup[fx.SupplierB.UserID] != 15 || leadBySup[fx.SupplierC.UserID] != 8 {
		t.Fatalf("三家报价交期不符: %v", leadBySup)
	}
	if _, ok := bidBySup[fx.SupplierD.UserID]; ok {
		t.Fatalf("D 受邀未报价，不应有 bid")
	}

	// #7 采购需求发布 → 全部本轮受邀供应商 inbox + email 审计。
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierF} {
		if _, err := testkit.WaitInbox(ctx, kit, sup, "#7", sr.ID, 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#7 未到受邀供应商 %s inbox: %v", sup.UserID, err)
		}
		if _, err := kit.WaitAuditLog(ctx, "#7 邮件通道（notify_deliver email）", sup.UserID, map[string]string{
			"service": "notify-svc", "action": "notify_deliver", "result": "success",
			"type.keyword": "#7", "channel.keyword": "email",
			"target_user_id.keyword": sup.UserID,
		}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("#7 邮件通道审计未命中 %s: %v", sup.UserID, err)
		}
	}
	if items, _, err := testkit.ListNotifications(ctx, fx.SupplierE, "#7", "", 100); err != nil {
		t.Fatalf("查未受邀 E inbox: %v", err)
	} else {
		for _, it := range items {
			if it.RefID != nil && *it.RefID == sr.ID {
				t.Fatalf("未受邀供应商 E 不应收到本轮 #7")
			}
		}
	}
}
