package journey

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/e2e/internal/testkit"
)

// 阶段 7 §7.6 WS 连接时钟（N2/N7/N8）：合法短 exp token → 4401；正常 refresh 后重连补拉；
// 30s ping 正常回 pong；60s 无入站帧 → 1001。写超时 1011 由同 commit notify 单测辅助（不在此伪造）。
// N9 客户端退避算法后端 N/A（阶段 15 Playwright）。

// TestJourney_WSClock 短 exp 4401 + refresh 重连补拉 + 30s ping + 60s 无入站帧 1001。
func TestJourney_WSClock(t *testing.T) {
	kit := testkit.New(t)
	ctx := context.Background()
	fx := mustFullFixture(t, kit)
	cust := fx.CustomerA
	if kit.Cfg.JWTSecret == "" {
		t.Fatalf("缺 E2E_JWT_SECRET（WS 短 exp token 需要）")
	}
	forger, err := testkit.NewTokenForger(kit.Cfg.JWTSecret)
	if err != nil {
		t.Fatalf("TokenForger: %v", err)
	}

	// 先建会话与一条消息（供补拉断言）。
	ws0, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("客户 WS: %v", err)
	}
	mid := kit.RunID + "-wsclock"
	if err := ws0.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{ClientMsgID: mid, Kind: "text", Payload: "ws clock"}); err != nil {
		t.Fatalf("发送: %v", err)
	}
	var ack testkit.SendAckFrame
	if err := ws0.ReadType(ctx, testkit.FrameSendAck, &ack); err != nil {
		t.Fatalf("ack: %v", err)
	}
	convID := ack.ConversationID
	firstSeq := ack.Seq
	// 再发 200 条，会话共 201 条：把 catchup 单批上限 200 真实压到边界——只有 1 条历史时「≤200」恒真。
	// notify-svc 对上行 send_message 按用户限流（5/s、突发 20，超限回 42900 error 帧且不回 ack），故按 4/s
	// 节拍发送（约 50s；这是合规节拍而非等待条件的 sleep）；逐条读帧等到 send_ack，遇 error 帧立即失败。
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for i := 2; i <= 201; i++ {
		<-tick.C
		if err := ws0.Send(ctx, testkit.FrameSendMessage, testkit.SendMessageFrame{
			ClientMsgID: fmt.Sprintf("%s-b%03d", kit.RunID, i), Kind: "text", Payload: "bulk",
		}); err != nil {
			t.Fatalf("批量发送第 %d 条: %v", i, err)
		}
		ackCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		got := false
		for !got {
			f, err := ws0.ReadFrame(ackCtx)
			if err != nil {
				cancel()
				t.Fatalf("批量发送第 %d 条等 send_ack: %v", i, err)
			}
			switch f.Type {
			case testkit.FrameSendAck:
				var a testkit.SendAckFrame
				if err := f.DecodeAs(testkit.FrameSendAck, &a); err != nil {
					cancel()
					t.Fatalf("批量发送第 %d 条 ack 解码: %v", i, err)
				}
				if a.Seq != firstSeq+uint64(i-1) {
					cancel()
					t.Fatalf("第 %d 条 seq = %d, want %d", i, a.Seq, firstSeq+uint64(i-1))
				}
				got = true
			case testkit.FrameError:
				var ef testkit.ErrorFrame
				derr := f.DecodeAs(testkit.FrameError, &ef)
				cancel()
				t.Fatalf("批量发送第 %d 条被拒: error 帧 code=%d message=%s（解码错误: %v）", i, ef.Code, ef.Message, derr)
			}
		}
		cancel()
	}
	_ = ws0.Close()

	// 合法短 exp token（数秒后过期）→ 握手成功后服务端主动 4401 关闭。
	shortToken, err := forger.Legit(cust.UserID, "customer", int8(cust.RegionID), 3*time.Second)
	if err != nil {
		t.Fatalf("铸短 exp token: %v", err)
	}
	shortWS, err := testkit.DialWS(t, ctx, kit.Cfg.WSURL+"?token="+shortToken, true)
	if err != nil {
		t.Fatalf("短 exp WS 握手: %v", err)
	}
	closeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var closeErr error
	for {
		_, e := shortWS.ReadFrame(closeCtx)
		if e != nil {
			closeErr = e
			break
		}
	}
	if !testkit.IsCloseCode(closeErr, testkit.CloseTokenExpired) {
		t.Fatalf("短 exp token 应被 4401 关闭, got %v", closeErr)
	}

	// 正常 refresh 续期 → 重连 → catchup_request/catchup_messages 补拉。
	if err := cust.RefreshTokens(ctx); err != nil {
		t.Fatalf("refresh 续期: %v", err)
	}
	ws1, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("续期后重连: %v", err)
	}
	if err := ws1.Send(ctx, testkit.FrameCatchupRequest, testkit.CatchupRequestFrame{ConversationID: convID, LastSeq: 0}); err != nil {
		t.Fatalf("catchup_request: %v", err)
	}
	var catchup testkit.CatchupMessagesFrame
	if err := ws1.ReadType(ctx, testkit.FrameCatchupMessages, &catchup); err != nil {
		t.Fatalf("catchup_messages: %v", err)
	}
	// 首批：从头补拉恰 200 条（单批上限），seq 连续且止于第 200 条。
	if len(catchup.Messages) != 200 {
		t.Fatalf("catchup 首批应恰 200 条（会话共 201 条）, got %d", len(catchup.Messages))
	}
	if catchup.Messages[0].Seq != firstSeq || catchup.Messages[199].Seq != firstSeq+199 {
		t.Fatalf("catchup 首批 seq 区间应 %d..%d, got %d..%d", firstSeq, firstSeq+199, catchup.Messages[0].Seq, catchup.Messages[199].Seq)
	}
	// 以首批末条 seq 续拉：只剩「201 条 + 首条之前已有的 firstSeq−1 条 − 200」= firstSeq 条
	//（新客户会话首条 seq=1 时即恰 1 条），末条 = 本轮最后一条。payload 无 has_more，客户端按本批条数续拉。
	batch2 := testkit.CatchupMessagesFrame{}
	if err := ws1.Send(ctx, testkit.FrameCatchupRequest, testkit.CatchupRequestFrame{ConversationID: convID, LastSeq: catchup.Messages[199].Seq}); err != nil {
		t.Fatalf("catchup_request 续拉: %v", err)
	}
	if err := ws1.ReadType(ctx, testkit.FrameCatchupMessages, &batch2); err != nil {
		t.Fatalf("catchup_messages 续拉: %v", err)
	}
	if len(batch2.Messages) != int(firstSeq) || batch2.Messages[len(batch2.Messages)-1].Seq != firstSeq+200 {
		t.Fatalf("catchup 续拉应恰 %d 条且末条 seq=%d, got %d 条", firstSeq, firstSeq+200, len(batch2.Messages))
	}
	_ = ws1.Close()

	// 30s ping（正常回 pong）与 60s 无入站帧 1001 并行观察。
	var pingMu sync.Mutex
	pingCount := 0
	pingWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, true)
	if err != nil {
		t.Fatalf("ping WS: %v", err)
	}
	pingWS.SetPingRecorder(func() {
		pingMu.Lock()
		pingCount++
		pingMu.Unlock()
	})
	// gorilla 在 ReadMessage 时才处理 ping 控制帧，须持续读 pingWS 才会触发 recorder。
	go func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer rcancel()
		for {
			if _, e := pingWS.ReadFrame(rctx); e != nil {
				return
			}
		}
	}()
	noPongWS, err := cust.DialWS(t, ctx, kit.Cfg.WSURL, false) // 禁回 pong
	if err != nil {
		t.Fatalf("no-pong WS: %v", err)
	}
	// no-pong 连接读至关闭码（60s 无入站帧 → 1001）。
	type closeResult struct {
		err error
	}
	closeCh := make(chan closeResult, 1)
	go func() {
		rctx, rcancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer rcancel()
		for {
			_, e := noPongWS.ReadFrame(rctx)
			if e != nil {
				closeCh <- closeResult{err: e}
				return
			}
		}
	}()
	// 等服务端 30s ping：有界轮询至计数 ≥1（预算 38s，须小于上面 ping 读循环的 40s ctx）。
	if err := kit.Eventually(ctx, "服务端 30s ping", cust.UserID, 38*time.Second, func() (bool, string, error) {
		pingMu.Lock()
		n := pingCount
		pingMu.Unlock()
		return n >= 1, fmt.Sprintf("ping_count=%d", n), nil
	}); err != nil {
		t.Fatalf("预算内未收到服务端 30s ping: %v", err)
	}
	// 等 no-pong 连接 1001 关闭。
	select {
	case res := <-closeCh:
		if !testkit.IsCloseCode(res.err, testkit.CloseGoingAway) {
			t.Fatalf("60s 无入站帧应 1001 关闭, got %v", res.err)
		}
	case <-time.After(45 * time.Second):
		t.Fatalf("no-pong 连接未在预算内 1001 关闭")
	}
	_ = pingWS.Close()
}
