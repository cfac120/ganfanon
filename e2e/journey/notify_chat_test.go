package journey

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.6 聊天帧（#1）。从 notify_test.go 拆出（800 行文件上限）；文件名排在 notify_test.go 之前，
// 保持用例执行顺序不变。域说明见 notify_test.go 文件头。

// TestJourney_NotifyChatFrames #1 走 chat_message 帧不进 inbox；text/product_list、发送方回显、
// 多连接接收、client_msg_id 重放同 seq；超限文本/非法卡片回 error 帧；无绑定客户握手 403（E10⑲）。
func TestJourney_NotifyChatFrames(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	cust, sales := fx.CustomerA, fx.SalesA

	custWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	salesWS, err := sales.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售 WS: %v", err)
	}
	// 客户发 text（省略 conversation_id 即本人唯一会话）→ send_ack + 双方 chat_message。
	msgID := kit.RunID + "-chat1"
	text := "e2e hello " + kit.RunID
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: msgID, Kind: "text", Payload: text}); err != nil {
		t.Fatalf("发送 text: %v", err)
	}
	var ack testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
		t.Fatalf("send_ack: %v", err)
	}
	convID, seq := ack.ConversationID, ack.Seq
	if convID == "" || seq == 0 {
		t.Fatalf("send_ack 缺 conv/seq")
	}
	var custEcho, salesMsg testkit.ChatMessageFrame
	if err := custWS.ReadType(ctx, testkit.FrameChatMessage, &custEcho); err != nil {
		t.Fatalf("客户回显: %v", err)
	}
	if err := salesWS.ReadType(ctx, testkit.FrameChatMessage, &salesMsg); err != nil {
		t.Fatalf("销售接收: %v", err)
	}
	if custEcho.ConversationID != convID || custEcho.Seq != seq || salesMsg.ConversationID != convID || salesMsg.Seq != seq {
		t.Fatalf("双方 chat_message 会话/seq 不一致")
	}
	// client_msg_id 重放 → 同 seq。
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: msgID, Kind: "text", Payload: text}); err != nil {
		t.Fatalf("重放: %v", err)
	}
	var ack2 testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &ack2); err != nil {
		t.Fatalf("重放 ack: %v", err)
	}
	if ack2.Seq != seq {
		t.Fatalf("重放应回同 seq: %d != %d", ack2.Seq, seq)
	}
	// product_list 卡片（纯展示，合法入参）。
	card := map[string]any{
		"items": []map[string]any{{
			"product_id": "00000000-0000-0000-0000-000000000001",
			"name":       "e2e product", "spec": "plate / 10in", "qty": 1, "snapshot_price": "100.00",
		}},
		"total": "100.00", "currency_code": "USD", "sent_at": time.Now().UTC().Format(time.RFC3339),
	}
	cardID := kit.RunID + "-card1"
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: cardID, Kind: "product_list", Payload: card}); err != nil {
		t.Fatalf("发送卡片: %v", err)
	}
	var cardAck testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &cardAck); err != nil {
		t.Fatalf("卡片 ack: %v", err)
	}
	var cardMsg testkit.ChatMessageFrame
	if err := salesWS.ReadType(ctx, testkit.FrameChatMessage, &cardMsg); err != nil {
		t.Fatalf("销售收卡片: %v", err)
	}
	if cardMsg.Kind != "product_list" {
		t.Fatalf("卡片 kind 应 product_list, got %s", cardMsg.Kind)
	}
	// 多连接接收：客户第二连接也收到回显。
	custWS2, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户第二 WS: %v", err)
	}
	multiID := kit.RunID + "-multi"
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: multiID, Kind: "text", Payload: "multi"}); err != nil {
		t.Fatalf("多连接发送: %v", err)
	}
	var multiAck testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &multiAck); err != nil {
		t.Fatalf("多连接 ack: %v", err)
	}
	var multiEcho testkit.ChatMessageFrame
	if err := custWS2.ReadType(ctx, testkit.FrameChatMessage, &multiEcho); err != nil {
		t.Fatalf("第二连接未收到回显: %v", err)
	}
	if multiEcho.Seq != multiAck.Seq {
		t.Fatalf("多连接回显 seq 不一致")
	}
	// 超限文本（>2000 字符）→ error 帧。
	longText := strings.Repeat("a", 2001)
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: kit.RunID + "-long", Kind: "text", Payload: longText}); err != nil {
		t.Fatalf("发送超限文本: %v", err)
	}
	var errFrame testkit.ErrorFrame
	if err := custWS.ReadType(ctx, testkit.FrameError, &errFrame); err != nil {
		t.Fatalf("超限文本应回 error 帧: %v", err)
	}
	expectWSCode(t, errFrame.Code, 40001)
	if errFrame.Message == "" || errFrame.TraceID == "" {
		t.Fatalf("超限文本 error 帧缺 message/trace_id")
	}
	// #1 不进 inbox（负向）：用**不过滤类型**的 inbox 列表核对。原写法带 type=#1 过滤——过滤条件本身
	// 失效（或 type 取值口径不同）时同样得到空列表，负向恒真。正向标记：先发一张券（#26 进 inbox），
	// 未被分页截断的全量列表须含 #26，再断言其中无 #1。
	s := &orderSetup{kit: kit, ctx: ctx, fx: fx, admin: fx.Admin, f: mustFactory(t, kit)}
	couponID := issueCouponTo(t, s, cust, "0.5", []string{"bone-china"})
	if _, err := testkit.WaitInbox(ctx, kit, cust, "#26", couponID, 1, testkit.AsyncConvergeBudget); err != nil {
		t.Fatalf("#26 正向标记未到 inbox: %v", err)
	}
	items, next, err := testkit.ListNotifications(ctx, cust, "", "", 100)
	if err != nil {
		t.Fatalf("inbox: %v", err)
	}
	if next != "" {
		t.Fatalf("inbox 超过一页（limit=100），#1 负向核对不完整")
	}
	has26 := false
	for _, it := range items {
		switch it.Type {
		case "#1":
			t.Fatalf("#1 不应进 inbox: id=%s", it.ID)
		case "#26":
			has26 = true
		}
	}
	if !has26 {
		t.Fatalf("inbox 全量列表应含 #26（正向标记），实得 %d 行", len(items))
	}
	// 无绑定客户 D 握手 403（E10⑲）。
	if status := wsHandshakeStatus(t, kit, fx.CustomerD.AccessTokenValue()); status != http.StatusForbidden {
		t.Fatalf("无绑定客户 WS 握手应 403, got %d", status)
	}
}
