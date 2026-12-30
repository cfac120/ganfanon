package resilience

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 11 类 sourcing-svc（bids upsert）+ notify-svc（已读/通知天然幂等）。
// select 需截止后状态，在 contract 侧标 BLOCKED（第 7 类）。

func behaviorSourcingNotify(t *testing.T, s *rsSetup) {
	ctx, kit, obs := s.ctx, s.kit, s.obs

	// 声明：bids upsert——同供应商重复报价更新而非新增（S6）。
	t.Run("post_sourcing_id_bids", func(t *testing.T) {
		sales := s.sales(t, "rsbs-sales")
		cust := s.customer(t, "rsbs-cust", sales.EmployeeNo)
		pf := s.newProduct(t, "100.00", 1)
		// 供应商须在订单到 SOURCING 前建好并同步副本——邀约快照在寻源单生成时落定（S1/S4）。
		fullTags := []testkit.Tag{{Category: "bone-china", QualityStandard: 1}, {Category: "porcelain", QualityStandard: 1},
			{Category: "stoneware", QualityStandard: 1}, {Category: "earthenware", QualityStandard: 1}, {Category: "glass", QualityStandard: 1}}
		sup, err := testkit.SetupSupplier(ctx, kit, s.bootstrap, s.f, "rsbs-sup", testkit.IdentitySpec{}, fullTags)
		if err != nil {
			t.Fatal(err)
		}
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fullTags, testkit.AsyncConvergeBudget); err != nil {
			t.Fatal(err)
		}
		of := s.signedOrder(t, cust, pf, nil)
		if err := s.waitDepositPaid(ctx, of); err != nil {
			t.Fatal(err)
		}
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
			t.Fatal(err)
		}
		bid := func(amount string, leadDays int) {
			body, _ := json.Marshal(map[string]any{"quote_amount": amount, "quote_lead_days": leadDays})
			r, err := sup.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/sourcing/" + sr.ID + "/bids", Body: body,
				Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sr.ID})
			if err != nil {
				t.Fatal(err)
			}
			testkit.ExpectStatus(t, r, http.StatusOK)
		}
		bid("80.00", 5)
		row1, _, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			t.Fatal(err)
		}
		bid("75.00", 6) // 同供应商重报 → upsert
		row2, _, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			t.Fatal(err)
		}
		if row2.QuoteCount != row1.QuoteCount {
			t.Fatalf("同供应商重报应 upsert 不新增报价: before=%d after=%d", row1.QuoteCount, row2.QuoteCount)
		}
		bidRow, bidCount, err := obs.SourcingBidBySupplier(ctx, sr.ID, sup.UserID)
		if err != nil {
			t.Fatalf("读重报后的报价: %v", err)
		}
		if bidCount != 1 || bidRow.QuoteAmount != "75.00" || bidRow.QuoteLeadDays != 6 {
			t.Fatalf("重报后应恰 1 行且更新为 75.00/6: count=%d amount=%s lead_days=%d", bidCount, bidRow.QuoteAmount, bidRow.QuoteLeadDays)
		}
	})

	// 声明：conversations/read 单调推进——同值重放 204 位点不变（详见第 9 类）。
	t.Run("post_conversations_id_read", func(t *testing.T) {
		sales := s.sales(t, "rsbn-sales")
		cust := s.customer(t, "rsbn-cust", sales.EmployeeNo)
		ws, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ws.Close() }()
		if err := ws.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: s.f.ClientMsgID(), Kind: "text", Payload: "rsbn"}); err != nil {
			t.Fatal(err)
		}
		var ack testkit.SendAckFrame
		if err := ws.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := testkit.ConversationRead(ctx, cust, ack.ConversationID, ack.Seq); err != nil {
				t.Fatalf("同值已读重放应 204: %v", err)
			}
		}
		if unread, err := testkit.ConversationUnreadCount(ctx, cust); err != nil || unread != 0 {
			t.Fatalf("同值已读后未读应 0: %d err=%v", unread, err)
		}
	})

	// 声明：notifications/read-all 与单条 read 天然幂等——重复置位无副作用。
	t.Run("post_notifications_read_all", func(t *testing.T) {
		cust := s.customer(t, "rsbn-ra", "")
		s.issueCoupon(t, cust) // #26 新券通知
		if _, err := testkit.WaitInbox(ctx, kit, cust, "#26", "", 1, testkit.AsyncConvergeBudget); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := testkit.MarkAllNotificationsRead(ctx, cust); err != nil {
				t.Fatalf("read-all 重放应 204: %v", err)
			}
		}
		if unread, err := testkit.NotificationUnreadCount(ctx, cust); err != nil || unread != 0 {
			t.Fatalf("read-all 后未读应 0: %d err=%v", unread, err)
		}
	})

	t.Run("post_notifications_id_read", func(t *testing.T) {
		cust := s.customer(t, "rsbn-r1", "")
		s.issueCoupon(t, cust)
		items, err := testkit.WaitInbox(ctx, kit, cust, "#26", "", 1, testkit.AsyncConvergeBudget)
		if err != nil {
			t.Fatal(err)
		}
		id := items[0].ID
		for i := 0; i < 2; i++ {
			if err := testkit.MarkNotificationRead(ctx, cust, id); err != nil {
				t.Fatalf("单条 read 重放应 204: %v", err)
			}
		}
		if unread, err := testkit.NotificationUnreadCount(ctx, cust); err != nil || unread != 0 {
			t.Fatalf("单条 read 重放后未读应 0: %d err=%v", unread, err)
		}
	})
}
