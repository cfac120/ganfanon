package resilience

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 9 类：已读位点并发（N36/N42，GC32-06 已读位点单调有上界）。
// 新身份仅有该会话：先上报当前 last_seq → conversations/unread-count=0；再并发上报较小值与较大值，
// 最终位点取较大值（较小值不回退）；越界 400 不写任何 participant；只能修改本人 participant（对端未读不变）。
// 齐射留 notify-svc span 重叠证据。

func TestResilience_ReadPositionRace(t *testing.T) {
	s := newSetup(t)
	ctx, kit := s.ctx, s.kit
	sales := s.sales(t, "rss9")
	cust := s.customer(t, "rso9", sales.EmployeeNo)

	custWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	defer func() { _ = custWS.Close() }()
	// 客户首条消息创建会话（seq1）。
	firstID := s.f.ClientMsgID()
	if err := custWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: firstID, Kind: "text", Payload: "rs9 first"}); err != nil {
		t.Fatalf("客户首条: %v", err)
	}
	var firstAck testkit.SendAckFrame
	if err := custWS.ReadType(ctx, testkit.FrameSendAck, &firstAck); err != nil {
		t.Fatalf("读首条 ack: %v", err)
	}
	convID := firstAck.ConversationID

	// 销售发 M-1 条（seq2..M），制造客户未读。
	const m = 8
	salesWS, err := sales.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("销售 WS: %v", err)
	}
	defer func() { _ = salesWS.Close() }()
	for i := 0; i < m-1; i++ {
		if err := salesWS.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{
			ConversationID: convID, ClientMsgID: s.f.ClientMsgID(), Kind: "text", Payload: "rs9 sales",
		}); err != nil {
			t.Fatalf("销售发送[%d]: %v", i, err)
		}
		var ack testkit.SendAckFrame
		if err := salesWS.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
			t.Fatalf("销售 ack[%d]: %v", i, err)
		}
	}
	// 客户会话历史收敛到 M 条。
	if err := kit.Eventually(ctx, "会话历史 M 条", convID, testkit.AsyncConvergeBudget, func() (bool, string, error) {
		msgs, _, err := testkit.ConversationMessages(ctx, cust, convID, "", 100)
		if err != nil {
			return false, "", err
		}
		return len(msgs) == m, "msgs=" + strconv.Itoa(len(msgs)), nil
	}); err != nil {
		t.Fatalf("会话历史未收敛: %v", err)
	}

	// 先上报当前 last_seq=M → 未读 0。
	if err := testkit.ConversationRead(ctx, cust, convID, m); err != nil {
		t.Fatalf("上报当前 last_seq: %v", err)
	}
	if unread, err := testkit.ConversationUnreadCount(ctx, cust); err != nil || unread != 0 {
		t.Fatalf("上报当前 last_seq 后未读应 0: unread=%d err=%v", unread, err)
	}
	salesUnreadBefore, err := testkit.ConversationUnreadCount(ctx, sales)
	if err != nil {
		t.Fatalf("销售未读基线: %v", err)
	}

	// 并发上报较小值(1)与较大值(M)：最终取较大值，较小值不回退（未读仍 0）。
	readBody := func(seq uint64) []byte {
		b, _ := json.Marshal(map[string]uint64{"last_read_seq": seq})
		return b
	}
	const n = 4
	results := s.fireSalvo(t, cust, "并发已读位点", convID, "notify-svc", n, func(ctx context.Context, i int) (*testkit.RawResponse, error) {
		seq := uint64(m)
		if i%2 == 0 {
			seq = 1
		}
		return cust.Do(ctx, testkit.RequestSpec{
			Method: http.MethodPost, Path: "/api/v1/conversations/" + convID + "/read",
			Body: readBody(seq), Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: convID,
		})
	})
	for _, r := range results {
		testkit.ExpectStatus(t, r, http.StatusNoContent)
		testkit.ExpectNoBody(t, r)
	}
	if unread, err := testkit.ConversationUnreadCount(ctx, cust); err != nil || unread != 0 {
		t.Fatalf("并发较小值不得回退位点（未读应仍 0）: unread=%d err=%v", unread, err)
	}
	// 只能修改本人 participant：销售未读不变。
	if unread, err := testkit.ConversationUnreadCount(ctx, sales); err != nil || unread != salesUnreadBefore {
		t.Fatalf("客户已读不得改销售 participant: before=%d after=%d err=%v", salesUnreadBefore, unread, err)
	}

	// 越界（M+1）→ 400，不写任何 participant。
	oob, err := cust.Do(ctx, testkit.RequestSpec{
		Method: http.MethodPost, Path: "/api/v1/conversations/" + convID + "/read",
		Body: readBody(m + 1), Header: http.Header{"Content-Type": []string{"application/json"}}, BusinessID: convID,
	})
	if err != nil {
		t.Fatalf("越界上报: %v", err)
	}
	testkit.ExpectError(t, oob, testkit.ErrorWant{HTTP: http.StatusBadRequest, Code: 40001})
	if unread, err := testkit.ConversationUnreadCount(ctx, cust); err != nil || unread != 0 {
		t.Fatalf("越界 400 不得写客户 participant: unread=%d err=%v", unread, err)
	}
	if unread, err := testkit.ConversationUnreadCount(ctx, sales); err != nil || unread != salesUnreadBefore {
		t.Fatalf("越界 400 不得写销售 participant: before=%d after=%d err=%v", salesUnreadBefore, unread, err)
	}
}
