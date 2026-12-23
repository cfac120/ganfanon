package journey

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.6 通知/邮件/聊天。PR 线覆盖 9 条通知中的 #1/#33（其余 #4/#6/#7/#26/#30/#31/#32 已在
// 订单/寻源/券/身份域触发并断言）；N42 换绑会话；WS 连接时钟 4401/补拉/30s ping/60s 1001。
// 「仅 inbox / inbox+邮件」通知的无帧负向（#4/#6/#30/#31/#32）集中在 NotifyInboxOnlyNoFrame。
// N21/N39 目录失败真实故障链归 ./disruptive（阶段 12），本文件不覆盖。

// TestJourney_NotifyInboxReadUnread 已读/全部已读/会话已读 204；两个 unread-count 200；游标 limit>100 400。
func TestJourney_NotifyInboxReadUnread(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	cust := fx.CustomerA
	// 触发一条 #26（发券）使 inbox 有未读。
	couponID := issueCouponTo(t, s, cust, "0.5", []string{"bone-china"})
	if _, err := testkit.WaitInbox(ctx, kit, cust, "#26", couponID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#26 未到 inbox: %v", err)
	}
	// 两个 unread-count 200。
	if _, err := testkit.NotificationUnreadCount(ctx, cust); err != nil {
		t.Fatalf("inbox unread-count: %v", err)
	}
	if _, err := testkit.ConversationUnreadCount(ctx, cust); err != nil {
		t.Fatalf("会话 unread-count: %v", err)
	}
	// 单条已读 204。
	items, _, err := testkit.ListNotifications(ctx, cust, "#26", "", 100)
	if err != nil || len(items) == 0 {
		t.Fatalf("inbox 列表: %v", err)
	}
	if err := testkit.MarkNotificationRead(ctx, cust, items[0].ID); err != nil {
		t.Fatalf("单条已读: %v", err)
	}
	// 全部已读 204。
	if err := testkit.MarkAllNotificationsRead(ctx, cust); err != nil {
		t.Fatalf("全部已读: %v", err)
	}
	// 游标 limit>100 → 400。
	resp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/notifications?limit=101"})
	if err != nil {
		t.Fatalf("limit 超限: %v", err)
	}
	testkit.ExpectError(t, resp, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	// 先建会话：客户经 WS 发一条消息（send_ack 回带 conversation_id），保证下面两条断言作用在真实会话上。
	// 原写法「有会话才断言」——无会话时整段静默通过，等于没测。
	custWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	defer func() { _ = custWS.Close() }()
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: kit.RunID + "-readconv", Kind: "text", Payload: "read conv"}); err != nil {
		t.Fatalf("发送建会话消息: %v", err)
	}
	var ack testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
		t.Fatalf("send_ack: %v", err)
	}
	convID := ack.ConversationID
	if convID == "" {
		t.Fatalf("send_ack 缺 conversation_id")
	}
	convs, _, err := testkit.ListConversations(ctx, cust, "", 100)
	if err != nil {
		t.Fatalf("会话列表: %v", err)
	}
	if testkit.FindConversation(convs, convID) == nil {
		t.Fatalf("会话列表应含刚建的会话 %s", convID)
	}
	// 会话历史 limit>100 → 400。
	hr, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodGet, Path: "/api/v1/conversations/" + convID + "/messages?limit=101", BusinessID: convID})
	if err != nil {
		t.Fatalf("会话历史超限: %v", err)
	}
	testkit.ExpectError(t, hr, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	// 会话已读 → 204 无体（helper 内校验状态码与空体）。
	if err := testkit.ConversationRead(ctx, cust, convID, ack.Seq); err != nil {
		t.Fatalf("会话已读: %v", err)
	}
}

// TestJourney_NotifySourcingCancelled33 #33 OPEN 段取消：已报价供应商收 inbox + notification 帧（S17）。
func TestJourney_NotifySourcingCancelled33(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("副本同步: %v", err)
		}
	}
	cust := fx.CustomerA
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
	var sr *testkit.SourcingRequestRow
	if err := kit.Eventually(ctx, "寻源生成", of.OrderID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		row, found, err := obs.SourcingByOrderID(ctx, of.OrderID)
		if err != nil {
			return false, "", err
		}
		if found {
			sr = row
		}
		return found, "", nil
	}); err != nil {
		t.Fatalf("寻源未生成: %v", err)
	}
	// 供应商 A/B 报价，A 建 WS 准备收 notification 帧。
	bidBody, _ := json.Marshal(map[string]any{"quote_amount": "90.00", "quote_lead_days": 10})
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB} {
		r, err := sup.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/sourcing/" + sr.ID + "/bids", Body: bidBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sr.ID,
		})
		if err != nil {
			t.Fatalf("报价: %v", err)
		}
		testkit.ExpectStatus(t, r, http.StatusOK)
	}
	supWS, err := fx.SupplierA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("供应商 WS: %v", err)
	}
	// 取消订单 → sourcing CANCELLED → #33。
	cancelResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	// #33 inbox（ref_id=sourcing_id）+ notification 帧。
	if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierA, "#33", sr.ID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#33 未到供应商 inbox: %v", err)
	}
	// 读 #33 notification 帧并断言原始 payload 不带 seq（N44：notification 不参与 seq 连续性）。
	var nf testkit.NotificationFrame
	var notifRaw map[string]any
	if err := kit.Eventually(ctx, "#33 notification 帧", sr.ID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		f, err := supWS.ReadFrame(ctx)
		if err != nil {
			return false, "", err
		}
		if f.Type != testkit.FrameNotification {
			return false, "other frame " + f.Type, nil
		}
		if err := f.DecodeAs(testkit.FrameNotification, &nf); err != nil {
			return false, "", err
		}
		if uerr := json.Unmarshal(f.Payload, &notifRaw); uerr != nil {
			// 解码失败不得静默放行：否则 notifRaw 为 nil，「不应带 seq」的负向断言会恒真。
			return false, "", fmt.Errorf("解 notification payload 为 map: %w", uerr)
		}
		return true, "notification " + nf.Type, nil
	}); err != nil {
		t.Fatalf("#33 notification 帧: %v", err)
	}
	if nf.Type != "#33" {
		t.Fatalf("notification 帧 type 应 #33, got %s", nf.Type)
	}
	if _, hasSeq := notifRaw["seq"]; hasSeq {
		t.Fatalf("notification 帧 payload 不应带 seq")
	}
}

// TestJourney_N42RebindConversation 换绑后会话 sales_id/participant 更新、历史与 last_seq 保留、
// 新销售 last_read_seq=0、旧销售不再可见、新销售可见（N42）。
func TestJourney_N42RebindConversation(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	cust, salesA, salesB := fx.CustomerA, fx.SalesA, fx.SalesB

	custWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	salesAWS, err := salesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售甲 WS: %v", err)
	}
	// 客户发 2 条消息建立会话与历史。
	var convID string
	var lastSeq uint64
	for i := 0; i < 2; i++ {
		mid := kit.RunID + "-n42-" + string(rune('a'+i))
		if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: mid, Kind: "text", Payload: "n42 msg"}); err != nil {
			t.Fatalf("发送: %v", err)
		}
		var ack testkit.SendAckFrame
		if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
			t.Fatalf("ack: %v", err)
		}
		convID, lastSeq = ack.ConversationID, ack.Seq
		var sm testkit.ChatMessageFrame
		if err := salesAWS.ReadType(ctx, testkit.FrameChatMessage, &sm); err != nil {
			t.Fatalf("销售甲接收: %v", err)
		}
	}
	_ = custWS.Close()
	_ = salesAWS.Close()
	// 换绑前销售甲可见会话。
	convsA, _, err := testkit.ListConversations(ctx, salesA, "", 100)
	if err != nil {
		t.Fatalf("销售甲会话列表: %v", err)
	}
	if testkit.FindConversation(convsA, convID) == nil {
		t.Fatalf("换绑前销售甲应可见会话")
	}
	// 管理端换绑 custA → salesB。
	if _, err := testkit.BindCustomerSales(ctx, fx.Admin, cust.UserID, salesB.UserID); err != nil {
		t.Fatalf("换绑: %v", err)
	}
	// 客户下次 WS 建连触发 N42 更新。
	custWS2, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户换绑后 WS: %v", err)
	}
	_ = custWS2.Close()
	// 新销售乙可见会话且 unread_count=2（last_read_seq=0，客户 2 条消息全计未读）。
	if err := kit.Eventually(ctx, "销售乙可见会话", convID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		convsB, _, err := testkit.ListConversations(ctx, salesB, "", 100)
		if err != nil {
			return false, "", err
		}
		c := testkit.FindConversation(convsB, convID)
		if c == nil {
			return false, "not visible", nil
		}
		if c.UnreadCount != 2 {
			return false, "unread=" + string(rune('0'+c.UnreadCount)), nil
		}
		return true, "visible unread=2", nil
	}); err != nil {
		t.Fatalf("换绑后销售乙应可见会话且未读 2: %v", err)
	}
	// 旧销售甲不再可见。
	convsA2, _, err := testkit.ListConversations(ctx, salesA, "", 100)
	if err != nil {
		t.Fatalf("销售甲换绑后会话列表: %v", err)
	}
	if testkit.FindConversation(convsA2, convID) != nil {
		t.Fatalf("换绑后销售甲不应再可见会话")
	}
	// 历史与 last_seq 保留（客户仍可读 2 条，seq 到 lastSeq）。
	msgs, _, err := testkit.ConversationMessages(ctx, cust, convID, "", 100)
	if err != nil {
		t.Fatalf("会话历史: %v", err)
	}
	if len(msgs) != 2 || msgs[len(msgs)-1].Seq != lastSeq {
		t.Fatalf("换绑后历史/last_seq 应保留: len=%d lastSeq=%d", len(msgs), lastSeq)
	}
}

// TestJourney_NotifyEmail PR 线邮件通知 #26/#30 Mailpit 收件人/主题核对（N14）。
func TestJourney_NotifyEmail(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	cust := fx.CustomerA
	mailpit := testkit.NewMailpitClient(kit.Cfg.MailpitURL)
	// #26 新券发放邮件。
	couponID := issueCouponTo(t, s, cust, "0.5", []string{"bone-china"})
	if _, err := testkit.WaitInbox(ctx, kit, cust, "#26", couponID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#26 inbox: %v", err)
	}
	msg26, err := mailpit.WaitForMessage(ctx, kit.RunID, cust.Email, "New coupon issued", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("#26 邮件: %v", err)
	}
	if !containsRecipient(msg26.Recipients(), cust.Email) {
		t.Fatalf("#26 邮件收件人应含客户")
	}
	// #30 订单取消邮件。
	pf := s.newProduct(t, "100.00", 1)
	items := s.itemsFor(t, pf, cust.RegionID, 1, 1)
	of, err := testkit.NewOrderFlow(ctx, kit, cust, items, nil, nil, "e2e delivery "+kit.RunID, s.f.IdempotencyKey())
	if err != nil {
		t.Fatalf("下单: %v", err)
	}
	if _, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID}); err != nil {
		t.Fatalf("取消: %v", err)
	}
	msg30, err := mailpit.WaitForMessage(ctx, kit.RunID, cust.Email, "Order cancelled", testkit.AsyncConvergeBudget)
	if err != nil {
		t.Fatalf("#30 邮件: %v", err)
	}
	if !containsRecipient(msg30.Recipients(), cust.Email) {
		t.Fatalf("#30 邮件收件人应含客户")
	}
}

func containsRecipient(recipients []string, email string) bool {
	for _, r := range recipients {
		if strings.EqualFold(r, email) {
			return true
		}
	}
	return false
}

// frameCollector 后台持续读一条 WS 连接，按到达顺序收集帧类型（notification 帧另记 type）；读循环退出时
// 记下错误（nil = 仍在读）。断言只在主线程做，不在 goroutine 内 Fatal。
//
// 注意 WSClient 单次读预算 70s：静默超过预算的连接，读循环会因读超时退出。被测连接的静默窗口须短，
// 并以真实数据帧（chat_message）作活标记；管理员连接没有可用的数据帧标记，只以「读循环未退出」判活。
type frameCollector struct {
	mu      sync.Mutex
	frames  []string
	notif   []string
	readErr error
}

func newFrameCollector(ws *testkit.WSClient, ctx context.Context) *frameCollector {
	c := &frameCollector{}
	go func() {
		for {
			f, err := ws.ReadFrame(ctx)
			if err != nil {
				c.mu.Lock()
				c.readErr = err
				c.mu.Unlock()
				return
			}
			c.mu.Lock()
			c.frames = append(c.frames, f.Type)
			if f.Type == testkit.FrameNotification {
				var nf testkit.NotificationFrame
				if json.Unmarshal(f.Payload, &nf) == nil {
					c.notif = append(c.notif, nf.Type)
				}
			}
			c.mu.Unlock()
		}
	}()
	return c
}

// snapshot 返回至今收集到的帧类型、notification type 与读循环错误（nil = 仍在读）。
func (c *frameCollector) snapshot() (frames, notif []string, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.frames...), append([]string(nil), c.notif...), c.readErr
}

func countString(ss []string, want string) int {
	n := 0
	for _, s := range ss {
		if s == want {
			n++
		}
	}
	return n
}

// TestJourney_NotifyInboxOnlyNoFrame 「仅 inbox」通知断言 inbox 有行、无 notification 帧（负向，N15）：
// #4 定金 / #6 签章（绑定销售连接）、#30 取消（inbox+邮件；客户与绑定销售连接）、#31 供应商注册待审核
// （引导管理员连接）、#32 供应商审核结果（供应商本人连接）。
//
// 负向须有正向标记才可判，且不用固定 sleep 充当到达窗口：
//
//   - 同环境内 #33 的 notification 帧真实到达（notification 帧通道在本轮可用）；
//   - 被测连接读到 chat_message（读循环在跑、连接未断）；连接被读超时或对端关闭则负向不可判，明确失败。
func TestJourney_NotifyInboxOnlyNoFrame(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx, obs := s.ctx, s.kit, s.fx, s.obs
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB, fx.SupplierC, fx.SupplierD, fx.SupplierE, fx.SupplierF} {
		if err := testkit.WaitSupplierReplicaSync(ctx, kit, obs, sup.UserID, fx.SupplierTags[sup.UserID], testkit.AsyncConvergeBudget); err != nil {
			t.Fatalf("副本同步: %v", err)
		}
	}
	cust := fx.CustomerA

	// ── #4 定金 / #6 签章 → 绑定销售的活连接 ──
	salesWS, err := fx.SalesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售 WS: %v", err)
	}
	t.Cleanup(func() { _ = salesWS.Close() })
	sales := newFrameCollector(salesWS, ctx)

	// 客户 WS：每完成一个异步步骤就发一条 chat_message 作活标记（销售侧收 chat_message；客户侧收自己的
	// 回显）。收集器单次读预算 70s，静默过久的连接其读循环会因读超时退出——把销售连接的静默窗口切短，
	// 每个负向窗口之后都紧跟一条标记，才既不误判「连接已退出」，也证明连接覆盖了该窗口。
	custWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	t.Cleanup(func() { _ = custWS.Close() })
	sendChat := func(label string) {
		t.Helper()
		if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: kit.RunID + "-" + label, Kind: "text", Payload: label}); err != nil {
			t.Fatalf("发送 %s: %v", label, err)
		}
		var ack testkit.SendAckFrame
		if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
			t.Fatalf("%s send_ack: %v", label, err)
		}
	}
	// waitEcho 等到客户连接上 client_msg_id 精确匹配的回显：缓冲区里更早的回显不算（不假定 ack/回显先后）。
	waitEcho := func(clientMsgID string) {
		t.Helper()
		echoCtx, cancel := context.WithTimeout(ctx, testkit.AsyncConvergeBudget)
		defer cancel()
		for {
			var echo testkit.ChatMessageFrame
			if err := custWS.ReadType(echoCtx, testkit.FrameChatMessage, &echo); err != nil {
				t.Fatalf("客户连接活标记（等回显 %s）: %v", clientMsgID, err)
			}
			if echo.ClientMsgID == clientMsgID {
				return
			}
		}
	}
	// waitCollected 等收集器读到的指定帧（帧类型或 notification type）累计 ≥ atLeast 条。活标记须按条数而非
	//「出现过」判：同一条连接上的第 N 条 chat_message 才证明连接覆盖了其前的事件。读循环已退出则立即报错。
	waitCollected := func(c *frameCollector, what, businessID, key string, atLeast int) {
		t.Helper()
		if err := kit.Eventually(ctx, what, businessID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
			frames, notif, readErr := c.snapshot()
			if readErr != nil {
				return false, "", fmt.Errorf("WS 读循环已退出: %v", readErr)
			}
			n := countString(frames, key) + countString(notif, key)
			return n >= atLeast, fmt.Sprintf("key=%s count=%d want>=%d frames=%v notif=%v", key, n, atLeast, frames, notif), nil
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// assertNoNotifFrame 断言收集器至今未读到指定 notification 帧，且读循环仍在（否则负向不可判）。
	assertNoNotifFrame := func(c *frameCollector, businessID string, typeIDs ...string) {
		t.Helper()
		_, notif, readErr := c.snapshot()
		if readErr != nil {
			t.Fatalf("WS 读循环已退出，「无 %v 帧」不可判（%s）: %v", typeIDs, businessID, readErr)
		}
		for _, id := range typeIDs {
			if countString(notif, id) > 0 {
				t.Fatalf("仅 inbox 通知 %s 不应产生 notification 帧（%s）", id, businessID)
			}
		}
	}

	// 下单 + 签章（#6 发给绑定销售）→ 活标记 1。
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
	sendChat("live1")
	waitCollected(sales, "销售连接活标记（第 1 条 chat_message）", of.OrderID, testkit.FrameChatMessage, 1)

	// 定金（#4 发给绑定销售）→ 等 #4/#6 的 inbox 行 → 活标记 2 → 无帧断言。
	if _, err := of.PayDepositUntilSuccess(ctx, 20); err != nil {
		t.Fatalf("定金: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#4", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#4 inbox: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#6", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#6 inbox: %v", err)
	}
	sendChat("live2")
	waitCollected(sales, "销售连接活标记（第 2 条 chat_message）", of.OrderID, testkit.FrameChatMessage, 2)
	assertNoNotifFrame(sales, of.OrderID, "#4", "#6")

	// ── 正向标记（notification 帧通道在本轮可用）：寻源 OPEN 段报价后取消 → 已报价供应商收 #33 帧 ──
	supAWS, err := fx.SupplierA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("供应商 A WS: %v", err)
	}
	t.Cleanup(func() { _ = supAWS.Close() })
	supA := newFrameCollector(supAWS, ctx)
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
	bidBody, _ := json.Marshal(map[string]any{"quote_amount": "90.00", "quote_lead_days": 10})
	for _, sup := range []*testkit.Actor{fx.SupplierA, fx.SupplierB} {
		r, err := sup.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/sourcing/" + sr.ID + "/bids", Body: bidBody,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sr.ID,
		})
		if err != nil {
			t.Fatalf("报价: %v", err)
		}
		testkit.ExpectStatus(t, r, http.StatusOK)
	}
	// 报价完成 → 活标记 3（缩短销售连接在寻源等待期间的静默窗口）。
	sendChat("live3")
	waitCollected(sales, "销售连接活标记（第 3 条 chat_message）", of.OrderID, testkit.FrameChatMessage, 3)

	// 取消订单：寻源取消 → 已报价供应商收 #33（inbox + 帧）；客户与绑定销售各收 #30（inbox + 邮件，无帧）。
	cancelResp, err := cust.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/orders/" + of.OrderID + "/cancel", BusinessID: of.OrderID})
	if err != nil {
		t.Fatalf("取消: %v", err)
	}
	testkit.ExpectStatus(t, cancelResp, http.StatusOK)
	if _, err := testkit.WaitInbox(ctx, kit, fx.SupplierA, "#33", sr.ID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#33 未到供应商 inbox: %v", err)
	}
	waitCollected(supA, "#33 notification 帧（帧通道正向标记）", sr.ID, "#33", 1)

	// ── #30 订单取消（inbox + 邮件；收件人 = 客户 + 绑定销售）→ 两者的活连接 ──
	if _, err := testkit.WaitInbox(ctx, kit, cust, "#30", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#30 未到客户 inbox: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, fx.SalesA, "#30", of.OrderID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#30 未到绑定销售 inbox: %v", err)
	}
	// 活标记 4：#30 的 inbox 行已出现之后，两条连接都仍能收到数据帧——销售侧第 4 条 chat_message；
	// 客户侧等 client_msg_id 精确匹配的回显（缓冲区里更早的回显不算）。
	liveID := kit.RunID + "-live4"
	sendChat("live4")
	waitEcho(liveID)
	waitCollected(sales, "销售连接活标记（第 4 条 chat_message）", of.OrderID, testkit.FrameChatMessage, 4)
	for _, ft := range custWS.BufferedTypes() {
		if ft == testkit.FrameNotification {
			t.Fatalf("inbox+邮件通知 #30 不应产生 notification 帧（客户连接，%s）", of.OrderID)
		}
	}
	assertNoNotifFrame(sales, of.OrderID, "#4", "#6", "#30")

	// ── #31 供应商注册待审核 → 全部 active admin/SA（引导管理员的活连接；只读，不改动引导账号） ──
	bootstrap := mustBootstrap(t, kit)
	adminWS, err := bootstrap.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("引导管理员 WS: %v", err)
	}
	t.Cleanup(func() { _ = adminWS.Close() })
	adminCol := newFrameCollector(adminWS, ctx)
	_, _, sup31 := registerPendingSupplier(t, ctx, kit, s.f, "ntf31sup")
	if _, err := testkit.WaitInbox(ctx, kit, bootstrap, "#31", sup31, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#31 未到引导管理员 inbox: %v", err)
	}
	assertNoNotifFrame(adminCol, sup31, "#31")

	// ── #32 供应商审核结果 → 供应商本人的活连接 ──
	// #32 只在 approve / reject / 启用时产生，而供应商在 pending_review 与 disabled 状态下都不能登录；
	// 能带着活连接经历 #32 的路径：approve → 登录建连 → 禁用（不发 #32；吊销会话，但 notify-svc 不踢在线
	// 连接）→ 启用（发 #32）→ 重登读 inbox。
	supEmail, supPwd, sup32 := registerPendingSupplier(t, ctx, kit, s.f, "ntf32sup")
	approveResp, err := s.admin.Do(ctx, testkit.RequestSpec{Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup32 + "/approve", BusinessID: sup32})
	if err != nil {
		t.Fatalf("供应商 approve: %v", err)
	}
	testkit.ExpectStatus(t, approveResp, http.StatusNoContent)
	supAccess, _, _, st := loginRaw(t, ctx, kit, supEmail, supPwd)
	if st != http.StatusOK {
		t.Fatalf("供应商 approve 后登录: %d", st)
	}
	supActor := supplierActorStub(kit, sup32, supEmail)
	if err := supActor.SetAccessToken(supAccess); err != nil {
		t.Fatalf("装配供应商 access token: %v", err)
	}
	supWS, err := supActor.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("供应商 WS: %v", err)
	}
	t.Cleanup(func() { _ = supWS.Close() })
	supCol := newFrameCollector(supWS, ctx)
	for _, want := range []string{"disabled", "active"} {
		body, _ := json.Marshal(map[string]string{"status": want})
		resp, err := s.admin.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/admin/suppliers/" + sup32 + "/status", Body: body,
			Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: sup32,
		})
		if err != nil {
			t.Fatalf("供应商 /status %s: %v", want, err)
		}
		testkit.ExpectStatus(t, resp, http.StatusNoContent)
	}
	// 禁用已吊销旧会话：重登后读 inbox。approve 与启用各发一条 #32（收件人=供应商本人）。
	supAccess2, _, _, st2 := loginRaw(t, ctx, kit, supEmail, supPwd)
	if st2 != http.StatusOK {
		t.Fatalf("供应商启用后登录: %d", st2)
	}
	if err := supActor.SetAccessToken(supAccess2); err != nil {
		t.Fatalf("重装供应商 access token: %v", err)
	}
	if _, err := testkit.WaitInbox(ctx, kit, supActor, "#32", sup32, 2, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#32（approve+启用）未到供应商 inbox: %v", err)
	}
	assertNoNotifFrame(supCol, sup32, "#32")
}

// TestJourney_NotifyFrameNegatives 非参与者发送/非法卡片 → error 帧；notification 帧不带 seq、
// 不占用会话序号（负向）；会话历史游标分页 next_cursor 续拉。
func TestJourney_NotifyFrameNegatives(t *testing.T) {
	s := setupOrder(t)
	ctx, kit, fx := s.ctx, s.kit, s.fx
	custA, custC, salesA := fx.CustomerA, fx.CustomerC, fx.SalesA

	custWS, err := custA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 A WS: %v", err)
	}
	salesWS, err := salesA.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售 WS: %v", err)
	}
	// 建立会话：seq1。
	mid1 := kit.RunID + "-neg1"
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: mid1, Kind: "text", Payload: "neg msg1"}); err != nil {
		t.Fatalf("发送: %v", err)
	}
	var ack1 testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack1); err != nil {
		t.Fatalf("ack: %v", err)
	}
	convID, seq1 := ack1.ConversationID, ack1.Seq
	var sm1 testkit.ChatMessageFrame
	if err := salesWS.ReadType(ctx, testkit.FrameChatMessage, &sm1); err != nil {
		t.Fatalf("销售接收: %v", err)
	}

	// 非参与者（客户 C 归销售乙）向客户 A 会话发送 → error 帧。
	custCWS, err := custC.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 C WS: %v", err)
	}
	if err := custCWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ConversationID: convID, ClientMsgID: kit.RunID + "-nonpart", Kind: "text", Payload: "intrude"}); err != nil {
		t.Fatalf("非参与者发送: %v", err)
	}
	var errFrame testkit.ErrorFrame
	if err := custCWS.ReadType(ctx, testkit.FrameError, &errFrame); err != nil {
		t.Fatalf("非参与者应回 error 帧: %v", err)
	}
	if errFrame.Code == 0 {
		t.Fatalf("error 帧缺 code")
	}

	// 非法 product_list 卡片（currency_code 非 USD）→ error 帧。
	badCard := map[string]any{
		"items": []map[string]any{{
			"product_id": "00000000-0000-0000-0000-000000000001",
			"name":       "e2e", "spec": "plate", "qty": 1, "snapshot_price": "10.00",
		}},
		"total": "10.00", "currency_code": "EUR", "sent_at": time.Now().UTC().Format(time.RFC3339),
	}
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: kit.RunID + "-badcard", Kind: "product_list", Payload: badCard}); err != nil {
		t.Fatalf("非法卡片发送: %v", err)
	}
	var cardErr testkit.ErrorFrame
	if err := custWS.ReadType(ctx, testkit.FrameError, &cardErr); err != nil {
		t.Fatalf("非法卡片应回 error 帧: %v", err)
	}

	// 被拒发送（非参与者/非法卡片）不占用会话序号：再发一条，seq 应为 seq1+1。
	// （notification 帧无 seq 的负向在 NotifySourcingCancelled33 以 #33 帧断言——#26 属 inbox+邮件无 WS 帧。）
	mid2 := kit.RunID + "-neg2"
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: mid2, Kind: "text", Payload: "neg msg2"}); err != nil {
		t.Fatalf("发送2: %v", err)
	}
	var ack2 testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack2); err != nil {
		t.Fatalf("ack2: %v", err)
	}
	if ack2.Seq != seq1+1 {
		t.Fatalf("notification/被拒发送不应占序号: seq2=%d want %d", ack2.Seq, seq1+1)
	}

	// 游标分页：再发一条使共 3 条，limit=2 续拉 next_cursor。
	mid3 := kit.RunID + "-neg3"
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: mid3, Kind: "text", Payload: "neg msg3"}); err != nil {
		t.Fatalf("发送3: %v", err)
	}
	var ack3 testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack3); err != nil {
		t.Fatalf("ack3: %v", err)
	}
	page1, cursor1, err := testkit.ConversationMessages(ctx, custA, convID, "", 2)
	if err != nil {
		t.Fatalf("历史页1: %v", err)
	}
	if len(page1) != 2 || cursor1 == "" {
		t.Fatalf("页1 应 2 条且有 next_cursor: len=%d cursor=%q", len(page1), cursor1)
	}
	page2, cursor2, err := testkit.ConversationMessages(ctx, custA, convID, cursor1, 2)
	if err != nil {
		t.Fatalf("历史页2: %v", err)
	}
	if len(page2) != 1 || page2[0].Seq != ack3.Seq {
		t.Fatalf("页2 应续拉末条: len=%d", len(page2))
	}
	if cursor2 != "" {
		t.Fatalf("末页 next_cursor 应为空")
	}
}
