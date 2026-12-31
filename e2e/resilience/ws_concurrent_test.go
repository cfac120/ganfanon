package resilience

import (
	"context"
	"sort"
	"testing"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 第 8 类：并发首条 WS 消息（N28/N42，GC32-47 会话并发创建转读）。
// 同一新客户（仅绑定一个销售、尚无会话）齐射 N 条首条消息（各 client_msg_id 不同）→ 仅一行会话、
// seq 为 1..N 的排列、无重复无遗漏。
// 服务端重叠证据：notify WS 帧处理无逐帧 tracing（代码确认），Jaeger 区间重叠不适用——按用户裁决由
// 同 commit 集成证据 TestMust_ConversationConcurrentCreate（20 goroutine 真实并发存储同步点，rpc_evidence
// notify 组逐轮重取）+ 本外部终态断言承接，证据来源 BOTH；Jaeger 逐帧重叠对 WS 帧类不适用记为计划问题。

const notifyConcurrentCmd = "cd services/notify-svc && GOPROXY=off go test -json -tags=integration -count=1 -timeout=8m " +
	"-run '^TestMust_ConversationConcurrentCreate$' ./internal/integration"

func TestResilience_ConcurrentFirstWS(t *testing.T) {
	s := newSetup(t)
	ctx, kit := s.ctx, s.kit
	sales := s.sales(t, "rss8")
	cust := s.customer(t, "rso8", sales.EmployeeNo)

	// N 条独立连接各发首条消息（同集成测试口径）：notify readLoop 逐连接同步 dispatch，
	// 单连接多帧串行无竞态；并发会话创建须由多连接齐射触发（每连接一个 readLoop goroutine）。
	const n = 10
	conns := make([]*testkit.WSClient, n)
	for i := range conns {
		ws, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
		if err != nil {
			t.Fatalf("客户 WS 建连[%d]: %v", i, err)
		}
		conns[i] = ws
	}
	msgIDs := make([]string, n)
	for i := range msgIDs {
		msgIDs[i] = s.f.ClientMsgID()
	}
	// start channel 同步起跑：N 连接各发 1 条首条消息，服务端并发处理（会话创建竞态）。
	_, errs := testkit.FireSalvo(ctx, n, func(ctx context.Context, i int) (struct{}, error) {
		return struct{}{}, conns[i].Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{
			ClientMsgID: msgIDs[i], Kind: "text", Payload: "e2e rs ws " + kit.RunID,
		})
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("齐射发送[%d]: %v", i, err)
		}
	}
	// 每连接读各自的 send_ack，收集 seq 与 client_msg_id。
	seqs := make([]uint64, 0, n)
	ackIDs := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		var ack testkit.SendAckFrame
		if err := conns[i].ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
			t.Fatalf("读 send_ack[%d]: %v", i, err)
		}
		if ack.ClientMsgID != msgIDs[i] {
			t.Fatalf("连接[%d] ack client_msg_id 不符: %s want %s", i, ack.ClientMsgID, msgIDs[i])
		}
		seqs = append(seqs, ack.Seq)
		ackIDs[ack.ClientMsgID] = true
	}
	if len(ackIDs) != n {
		t.Fatalf("send_ack 的 client_msg_id 应 %d 个互异，得 %d", n, len(ackIDs))
	}
	// seq 为 1..N 的排列（无重复无遗漏）。
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	for i, seq := range seqs {
		if seq != uint64(i+1) {
			t.Fatalf("seq 应为 1..%d 排列，得 %v", n, seqs)
		}
	}
	// 仅一行会话（本轮新客户、唯一销售绑定），对端为该销售。
	convs, _, err := testkit.ListConversations(ctx, cust, "", 100)
	if err != nil {
		t.Fatalf("会话列表: %v", err)
	}
	if len(convs) != 1 || convs[0].PeerUserID != sales.UserID {
		t.Fatalf("应恰 1 行会话且对端为销售 %s: %+v", sales.UserID, convs)
	}
	convID := convs[0].ConversationID
	// 会话历史恰 N 条消息（落库终态，不只 ack）。
	msgs, _, err := testkit.ConversationMessages(ctx, cust, convID, "", 100)
	if err != nil {
		t.Fatalf("会话历史: %v", err)
	}
	if len(msgs) != n {
		t.Fatalf("会话历史应 %d 条消息，得 %d", n, len(msgs))
	}

	// 同 commit 集成证据承接（notify 组逐轮重取，核验 commit/命令/计数/点名用例 pass）。
	log, passCnt, err := kit.VerifyDirectEvidenceGroup("notify", notifyConcurrentCmd, "TestMust_ConversationConcurrentCreate")
	if err != nil {
		t.Fatalf("第 8 类同 commit 集成证据: %v", err)
	}
	if err := kit.SaveState(testkit.StateCurrent, "ws_concurrent_create_integration", cust.UserID, map[string]any{
		"source": "INTEGRATION", "evidence_level": "BOTH", "test": "TestMust_ConversationConcurrentCreate",
		"evidence": log, "evidence_commit": kit.Header.Commit, "top_level_pass": passCnt,
		"external_final_state": "single conversation + seq 1..N permutation",
	}); err != nil {
		t.Fatalf("登记第 8 类集成证据: %v", err)
	}
}
