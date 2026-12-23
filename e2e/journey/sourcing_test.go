package journey

import (
	"encoding/json"
	"net/http"
	"testing"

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
	// §5.3：等供应商副本与标签同步到 sourcing 后再触发订单确认，避免把 Kafka 延迟误判为不匹配。
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("供应商 %s 副本/标签同步: %v", sup.UserID, err)
		}
	}
	// bone-china 单材质、质量 SGS(1) 订单。
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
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
	// 材质覆盖 / 最低质量等级 / 明细快照。
	if len(sr.Categories) != 1 || sr.Categories[0] != "bone-china" || sr.QualityStandard != 1 {
		t.Fatalf("寻源材质/质量不符: categories=%v quality=%d", sr.Categories, sr.QualityStandard)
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
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD} {
		if !invitedSet[sup.UserID] {
			t.Fatalf("供应商 %s 应在邀约快照", sup.UserID)
		}
	}
	if invitedSet[fx.SupplierE.UserID] {
		t.Fatalf("供应商 E（quality0<SGS）不应受邀")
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
			SupplierID  string `json:"supplier_id"`
			QuoteAmount string `json:"quote_amount"`
		} `json:"bids"`
	}
	testkit.DecodeJSON(t, detailResp, &detail)
	bidBySup := map[string]string{}
	for _, b := range detail.Bids {
		bidBySup[b.SupplierID] = b.QuoteAmount
	}
	if len(bidBySup) != 3 {
		t.Fatalf("应恰 3 家报价, got %d", len(bidBySup))
	}
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierA.UserID], "90.00")
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierB.UserID], "85.00")
	testkit.ExpectDecimalEqual(t, bidBySup[fx.SupplierC.UserID], "95.00")
	if _, ok := bidBySup[fx.SupplierD.UserID]; ok {
		t.Fatalf("D 受邀未报价，不应有 bid")
	}

	// #7 采购需求发布 → 受邀供应商 inbox（+邮件）。
	if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierA, "#7", sr.ID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#7 未到受邀供应商 inbox: %v", err)
	}
	// #7 邮件通道：经 ES 查 notify-svc 的 notify_deliver 审计（本轮受邀供应商的 type=#7 +
	// channel=email + result=success）。不走 Mailpit：sourcing 匹配按全库标签 + 纪律 3 不删历史数据，
	// 单次 sourcing.published 的受邀集合实测 1204 人，会击穿 Mailpit 默认 500 条容量把本轮邮件挤出，
	// 且 ListMessages 不传 limit（默认只看最新 50 条）——2026-12-22 裁定，见 02 §7.6 追记。
	if _, err := kit.WaitAuditLog(ctx, "#7 邮件通道（notify_deliver email）", fx.SupplierA.UserID, map[string]string{
		"service": "notify-svc", "action": "notify_deliver", "result": "success",
		"type.keyword": "#7", "channel.keyword": "email",
		"target_user_id.keyword": fx.SupplierA.UserID,
	}, timeNowMinus5m(), 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#7 邮件通道审计未命中: %v", err)
	}
}
