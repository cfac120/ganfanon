package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
)

// shutdownBubble 取消 ctx 并把假时钟推过读 deadline：readLoop 阻塞在 ReadMessage 上，
// ctx 取消不会唤醒它——必须让读到点返回，否则 bubble 退出时仍有阻塞 goroutine（判死锁）。
func shutdownBubble(cancel context.CancelFunc) {
	cancel()
	time.Sleep(readDeadline)
	synctest.Wait()
}

// connFixture 造一条连接与假 ws，并在 bubble 内启动 Run。
func connFixture(t *testing.T, exp time.Time, dispatch FrameDispatcher) (*Conn, *fakeWS, *Hub, context.CancelFunc) {
	t.Helper()
	h := NewHub(nil, 100, "inst-1")
	ws := newFakeWS()
	c := NewConn(ws, ConnIdentity{UserID: "u1", Role: "sales", Exp: exp}, h)
	require.NoError(t, h.Register(c))
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx, dispatch)
	return c, ws, h, cancel
}

func chatFrame(seq uint64) OutboundFrame {
	return OutboundFrame{FrameType: FrameChatMessage, Payload: OutboundMessage{
		ConversationID: testConvID, Seq: seq, Kind: model.KindText, Payload: "m",
	}}
}

// chatFrameIn 造指定会话的 chat_message 帧（销售一条连接承载多个会话）。
func chatFrameIn(convID string, seq uint64) OutboundFrame {
	return OutboundFrame{FrameType: FrameChatMessage, Payload: OutboundMessage{
		ConversationID: convID, Seq: seq, Kind: model.KindText, Payload: "m",
	}}
}

// convSeqsOf 从线上字节解出的帧里取 (conversation_id, seq) 对，保持下发顺序。
func convSeqsOf(frames []OutboundFrame) [][2]any {
	out := make([][2]any, 0, len(frames))
	for _, f := range frames {
		if f.FrameType != FrameChatMessage {
			continue
		}
		m, ok := f.Payload.(map[string]any)
		if !ok {
			continue
		}
		seq, _ := m["seq"].(float64)
		out = append(out, [2]any{m["conversation_id"], uint64(seq)})
	}
	return out
}

// seqsOf 从**线上字节**解出的帧里取 seq：经 json 往返后 Payload 是 map[string]any
// （不是 OutboundMessage），故按 JSON 数值取——这也顺带验证了下行帧的 seq 字段形态。
func seqsOf(frames []OutboundFrame) []uint64 {
	var out []uint64
	for _, f := range frames {
		if f.FrameType != FrameChatMessage {
			continue
		}
		m, ok := f.Payload.(map[string]any)
		if !ok {
			continue
		}
		if seq, ok := m["seq"].(float64); ok {
			out = append(out, uint64(seq))
		}
	}
	return out
}

// TestConn — N7 / N8 / N2：心跳、读 / 写 deadline、关闭码与 token 到期。
// 全部用 synctest 假时钟驱动（禁真实等待）；bubble 内一律 BubbleSafeLogger。
func TestConn(t *testing.T) {
	t.Run("read_limit_is_64kb", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			require.Equal(t, int64(model.MaxFrameBytes), ws.readLimit(), "N30 ① 单帧 64KB")
			shutdownBubble(cancel)
		})
	})

	t.Run("ping_every_30s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			require.Empty(t, ws.controlCodes())
			time.Sleep(pingInterval)
			synctest.Wait()
			require.Contains(t, ws.controlCodes(), websocket.PingMessage, "N7 每 30s ping")
			time.Sleep(pingInterval)
			synctest.Wait()
			var pings int
			for _, c := range ws.controlCodes() {
				if c == websocket.PingMessage {
					pings++
				}
			}
			require.Equal(t, 2, pings)
			shutdownBubble(cancel)
		})
	})

	t.Run("read_timeout_closes_1001", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			time.Sleep(readDeadline)
			synctest.Wait()
			require.Contains(t, ws.controlCodes(), closeGoingAway, "N8 读超时 → 1001")
			shutdownBubble(cancel)
		})
	})

	t.Run("data_frame_renews_read_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			var got int
			dispatch := func(context.Context, *Conn, InboundFrame) { got++ }
			_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), dispatch)
			synctest.Wait()
			// 每 40s 来一帧（< 60s），连续 3 次不得被读超时关闭。
			for range 3 {
				time.Sleep(40 * time.Second)
				ws.readCh <- readResult{mt: websocket.TextMessage, buf: []byte(`{"frame_type":"send_message"}`)}
				synctest.Wait()
			}
			require.Equal(t, 3, got)
			require.NotContains(t, ws.controlCodes(), closeGoingAway)
			shutdownBubble(cancel)
		})
	})

	t.Run("pong_renews_read_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			require.NotNil(t, ws.pongFn, "须注册 pong handler 以续期（N8 含 pong）")
			// 只回 pong、不发数据帧：60s 内续期即不得断开。
			for range 3 {
				time.Sleep(40 * time.Second)
				require.NoError(t, ws.pongFn(""))
				synctest.Wait()
			}
			require.NotContains(t, ws.controlCodes(), closeGoingAway)
			shutdownBubble(cancel)
		})
	})

	t.Run("write_timeout_closes_1011", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			ws.mu.Lock()
			ws.writeErr = &fakeTimeout{"write"}
			ws.mu.Unlock()
			c.Enqueue(chatFrame(1))
			synctest.Wait()
			require.Contains(t, ws.controlCodes(), closeInternalErr, "N8 写超时 → 1011")
			shutdownBubble(cancel)
		})
	})

	t.Run("token_expiry_closes_4401", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, ws, _, cancel := connFixture(t, time.Now().Add(20*time.Second), nil)
			synctest.Wait()
			require.NotContains(t, ws.controlCodes(), closeTokenExpired)
			time.Sleep(20 * time.Second)
			synctest.Wait()
			require.Contains(t, ws.controlCodes(), closeTokenExpired, "N2 到期主动关闭 4401")
			shutdownBubble(cancel)
		})
	})

	t.Run("write_deadline_set_and_cleared", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			c.Enqueue(chatFrame(1))
			synctest.Wait()
			ws.mu.Lock()
			dl := ws.writeDL
			ws.mu.Unlock()
			require.True(t, dl.IsZero(), "写后须清除 deadline，不得留空档以外的常驻 deadline")
			shutdownBubble(cancel)
		})
	})

	t.Run("unregister_on_exit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			_, _, h, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			require.NoError(t, h.Admit("u2"), "退出前配额仍被占用")
			shutdownBubble(cancel)
			h.mu.Lock()
			total := h.total
			h.mu.Unlock()
			require.Zero(t, total, "退出时须 Unregister 释放配额")
		})
	})
}

// TestConn_CatchupGate — N24：补投完成前不得转发实时消息。
// 末批（hasMore=false）后才按 seq 排序、去重冲刷；断连丢弃缓存。
func TestConn_CatchupGate(t *testing.T) {
	t.Run("buffers_until_last_batch_then_sorted_dedupe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()

			c.BeginCatchup()
			c.Enqueue(chatFrame(9))
			c.Enqueue(chatFrame(7))
			c.Enqueue(chatFrame(7)) // 重复帧
			// 非 chat_message 不参与 seq 闸门，立即下发。
			c.Enqueue(OutboundFrame{FrameType: FrameUnreadCount, Payload: UnreadCountFrame{UnreadCount: 3}})
			synctest.Wait()
			require.Empty(t, seqsOf(ws.frames()), "补投期间实时 chat_message 只缓存")
			require.Len(t, ws.frames(), 1, "unread_count 不受闸门影响")

			// 首批 hasMore=true：不得冲刷缓存。
			c.SendCatchup([]OutboundMessage{{ConversationID: testConvID, Seq: 5}}, true)
			synctest.Wait()
			require.Empty(t, seqsOf(ws.frames()), "末批前不得冲刷")
			require.Len(t, ws.frames(), 2)
			require.Equal(t, FrameCatchupMessages, ws.frames()[1].FrameType)

			// 末批 hasMore=false：冲刷并按 seq 升序去重。
			c.SendCatchup([]OutboundMessage{{ConversationID: testConvID, Seq: 6}}, false)
			synctest.Wait()
			require.Equal(t, []uint64{7, 9}, seqsOf(ws.frames()), "按 seq 排序去重后释放")

			// 闸门已落：后续实时帧直接下发。
			c.Enqueue(chatFrame(10))
			synctest.Wait()
			require.Equal(t, []uint64{7, 9, 10}, seqsOf(ws.frames()))
			shutdownBubble(cancel)
		})
	})

	t.Run("cross_conversation_same_seq_is_not_duplicate", func(t *testing.T) {
		// N24 ② / N39：销售一条连接承载多个会话，seq 只在会话内单调。补投期间缓存了
		// 两个会话各一条 seq=7 的实时帧——不得被当成「重复帧」丢弃；同会话同号才是真重复。
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()

			c.BeginCatchup()
			c.Enqueue(chatFrameIn("conv-A", 7))
			c.Enqueue(chatFrameIn("conv-B", 7))
			c.Enqueue(chatFrameIn("conv-A", 9))
			c.Enqueue(chatFrameIn("conv-B", 7)) // 同会话同号：真重复
			c.SendCatchup(nil, false)
			synctest.Wait()

			require.Equal(t, [][2]any{{"conv-A", uint64(7)}, {"conv-A", uint64(9)}, {"conv-B", uint64(7)}},
				convSeqsOf(ws.frames()), "按会话分组各按 seq 回放，仅同会话同号去重")
			shutdownBubble(cancel)
		})
	})

	t.Run("catchup_payload_has_no_has_more", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			c.BeginCatchup()
			c.SendCatchup([]OutboundMessage{{Seq: 1}}, true)
			synctest.Wait()
			raw := ws.frames()[0]
			b, err := json.Marshal(raw)
			require.NoError(t, err)
			require.NotContains(t, string(b), "has_more", "hasMore 只作内部闸门，不外泄")
			require.Contains(t, string(b), `"messages"`)
			shutdownBubble(cancel)
		})
	})

	t.Run("disconnect_discards_pending", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			c.BeginCatchup()
			c.Enqueue(chatFrame(9))
			synctest.Wait()
			require.Empty(t, seqsOf(ws.frames()))
			shutdownBubble(cancel)
			require.Empty(t, seqsOf(ws.frames()), "断连丢弃缓存，不冲刷")
		})
	})
}

// TestConn_Dispatch — N44：上行帧经注入的分派器处理；坏 envelope 回 error 帧不静默丢弃。
func TestConn_Dispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		var frames []InboundFrame
		dispatch := func(_ context.Context, _ *Conn, f InboundFrame) { frames = append(frames, f) }
		_, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), dispatch)
		synctest.Wait()

		ws.readCh <- readResult{mt: websocket.TextMessage, buf: []byte(`{"frame_type":"send_message","payload":{"client_msg_id":"c1"}}`)}
		synctest.Wait()
		require.Len(t, frames, 1)
		require.Equal(t, FrameSendMessage, frames[0].FrameType)

		ws.readCh <- readResult{mt: websocket.TextMessage, buf: []byte(`not json`)}
		synctest.Wait()
		var sawErr bool
		for _, f := range ws.frames() {
			if f.FrameType == FrameError {
				sawErr = true
			}
		}
		require.True(t, sawErr, "坏 envelope 须回 error 帧")
		shutdownBubble(cancel)
	})
}

// pendingCount 读取连接当前的补投缓存条数与字节数（持锁）。
func pendingCount(c *Conn) (frames, bytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pendingRealtime), c.pendingBytes
}

// bigFrame 造一帧 payload 约 60KB 的实时 chat_message（接近单帧上限）。
func bigFrame(seq uint64) OutboundFrame {
	return OutboundFrame{FrameType: FrameChatMessage, Payload: OutboundMessage{
		ConversationID: testConvID, Seq: seq, Kind: model.KindText, Payload: strings.Repeat("x", 60<<10),
	}}
}

func connClosed(c *Conn) bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// TestConn_CatchupBufferOverflowCloses — 闸门期间缓存的实时帧有界：条数 / 字节 / 实例级预算任一超出即
// 关闭该连接（1013）、不冲刷缓存；关闭后继续投递不阻塞、缓存不再增长；断连后实例级预算归还。
func TestConn_CatchupBufferOverflowCloses(t *testing.T) {
	t.Run("frame_cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, h, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			c.BeginCatchup()
			for i := uint64(1); i <= maxPendingFrames; i++ {
				c.Enqueue(chatFrame(i))
			}
			n, _ := pendingCount(c)
			require.Equal(t, maxPendingFrames, n, "恰到上限不关闭")
			require.False(t, connClosed(c))

			c.Enqueue(chatFrame(maxPendingFrames + 1)) // 超出 1 帧
			synctest.Wait()
			require.True(t, connClosed(c), "补投缓存溢出须关闭连接")
			require.Contains(t, ws.controlCodes(), closeTryAgainLater, "溢出以 1013 关闭")
			require.Empty(t, seqsOf(ws.frames()), "溢出关闭不得冲刷缓存")

			// 关闭后继续投递：不阻塞，缓存不超过上限。
			for i := uint64(0); i < 100; i++ {
				c.Enqueue(chatFrame(maxPendingFrames + 2 + i))
			}
			synctest.Wait()
			n, _ = pendingCount(c)
			require.LessOrEqual(t, n, maxPendingFrames)
			shutdownBubble(cancel)
			require.Zero(t, h.pendingReserved.Load(), "断连后实例级预算须归还")
		})
	})

	t.Run("byte_cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			c, ws, h, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
			synctest.Wait()
			c.BeginCatchup()
			// 每帧约 61KB：34 帧仍在 2MiB 内，第 35 帧起超出字节上限（远未到条数上限）。
			for i := uint64(1); i <= 36; i++ {
				c.Enqueue(bigFrame(i))
			}
			synctest.Wait()
			require.True(t, connClosed(c), "累计字节超出上限须关闭连接")
			n, b := pendingCount(c)
			require.Less(t, n, 36, "超出上限的帧不得入缓存")
			require.LessOrEqual(t, b, maxPendingBytes)
			require.Contains(t, ws.controlCodes(), closeTryAgainLater)
			require.Empty(t, seqsOf(ws.frames()))
			shutdownBubble(cancel)
			require.Zero(t, h.pendingReserved.Load(), "断连后实例级预算须归还")
		})
	})

	// 不同会话的帧各不相同：单条连接守住自己的上限，仍可能多条连接合计撑爆进程内存——
	// 故另有实例级总预算，按连接重复计账（各连接共享同一份线上字节时偏保守）。
	t.Run("hub_budget_shared_across_connections", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			testutil.BubbleSafeLogger(t)
			h := NewHub(nil, 100, "inst-budget")
			ctx, cancel := context.WithCancel(context.Background())
			var conns []*Conn
			var wss []*fakeWS
			for i := range 18 {
				ws := newFakeWS()
				c := NewConn(ws, ConnIdentity{UserID: fmt.Sprintf("u%d", i), Role: "sales", Exp: time.Now().Add(time.Hour)}, h)
				require.NoError(t, h.Register(c))
				go c.Run(ctx, nil)
				c.BeginCatchup()
				conns = append(conns, c)
				wss = append(wss, ws)
			}
			synctest.Wait()

			// 每条连接装 31 帧（约 1.9MiB，低于连接级上限）：17 条合计约 32.4MiB，仍在 32MiB 预算边缘内；
			// 第 18 条装到一半即撞实例级预算。
			for _, c := range conns {
				for s := uint64(1); s <= 31; s++ {
					c.Enqueue(bigFrame(s))
				}
			}
			synctest.Wait()
			for i := range 17 {
				require.False(t, connClosed(conns[i]), "第 %d 条连接不应被关闭", i)
			}
			require.True(t, connClosed(conns[17]), "实例级预算耗尽：最后一条连接被关闭")
			require.Contains(t, wss[17].controlCodes(), closeTryAgainLater)
			require.LessOrEqual(t, h.pendingReserved.Load(), int64(hubPendingBudget), "实例级总账不得超过预算")

			cancel()
			time.Sleep(readDeadline)
			synctest.Wait()
			require.Zero(t, h.pendingReserved.Load(), "全部断连后实例级预算须归还")
		})
	})
}

// TestConn_SlowConsumerDoesNotBlockPublisher — 对端停止读取时，写队列填满后投递方最多等待
// sendStallTimeout（而非 writeDeadline）即关闭慢连接：Hub 的唯一订阅协程与 Push 的调用方
// 不被一条连接拖住（N8「不得拖住同实例的广播」）；关闭后的投递立即返回。
func TestConn_SlowConsumerDoesNotBlockPublisher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
		synctest.Wait()
		gate := make(chan struct{})
		ws.setHooks(func() { <-gate }, nil) // 写循环取走首帧即卡住：对端停止读取

		start := time.Now()
		// 首帧被写循环取走后卡在写入里，其余帧填满写队列（sendBuffer），再多一帧即进入等待。
		for i := uint64(1); i <= sendBuffer+2; i++ {
			c.Enqueue(chatFrame(i))
		}
		synctest.Wait()
		require.Equal(t, sendStallTimeout, time.Since(start), "投递方的阻塞时长受 sendStallTimeout 约束")
		require.True(t, connClosed(c), "慢连接须已关闭")
		require.Contains(t, ws.controlCodes(), closeTryAgainLater, "慢连接以 1013 关闭")

		c.Enqueue(chatFrame(sendBuffer + 3))
		require.Equal(t, sendStallTimeout, time.Since(start), "关闭后的投递立即返回")

		close(gate) // 放行卡住的写入，让写循环退出
		shutdownBubble(cancel)
	})
}

// TestConn_BurstBeyondSendBufferIsDelivered — 写队列放不下的突发（如补投末批后的冲刷）属正常：
// 投递方等待写循环排空后全部送达，不得被判为慢连接而关闭。
func TestConn_BurstBeyondSendBufferIsDelivered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
		synctest.Wait()
		c.BeginCatchup()
		const burst = 200
		for i := uint64(1); i <= burst; i++ {
			c.Enqueue(chatFrame(i))
		}
		c.SendCatchup(nil, false)
		synctest.Wait()
		require.False(t, connClosed(c), "突发不得触发慢连接关闭")
		require.NotContains(t, ws.controlCodes(), closeTryAgainLater)
		require.Len(t, seqsOf(ws.frames()), burst, "突发帧全部送达")
		shutdownBubble(cancel)
	})
}

// TestConn_CloseFlushesQueuedFramesFirst — Close 经写循环排队：已在队列中的帧（如 error 帧）先写出，
// 再发关闭帧并断开——客户端先收到 error 帧、后收到关闭帧（N44：无法处理的请求一律回错，不静默丢弃）。
// Close 不阻塞调用方，重复调用合并为一次关闭。
func TestConn_CloseFlushesQueuedFramesFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		c, ws, _, cancel := connFixture(t, time.Now().Add(time.Hour), nil)
		synctest.Wait()

		c.sendFrame(OutboundFrame{FrameType: FrameError, Payload: ErrorFrame{Code: 42900, Message: "limited"}})
		c.Close(closeTryAgainLater, "catchup failed")
		c.Close(closeTryAgainLater, "catchup failed")
		synctest.Wait()

		require.True(t, connClosed(c))
		require.Equal(t, []string{"data", "ctrl:1013", "close"}, ws.eventLog())
		shutdownBubble(cancel)
	})
}

// TestHub_CloseAllConcurrent — 关闭全部连接逐条并发：每条连接写关闭帧受 writeDeadline 约束，
// 并发后整体仍是这一个时限；串行时三条无响应连接要 3×writeDeadline。
func TestHub_CloseAllConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		h := NewHub(nil, 100, "inst-1")
		var wss []*fakeWS
		for i := range 3 {
			_, ws := newTestConn(h, fmt.Sprintf("u%d", i))
			ws.setHooks(nil, func() { time.Sleep(writeDeadline) }) // 关闭帧写入卡满 writeDeadline
			wss = append(wss, ws)
		}

		done := make(chan struct{})
		go func() {
			h.CloseAll(1001, "going away")
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("关闭帧尚未写完，CloseAll 不应返回")
		default:
		}

		time.Sleep(writeDeadline)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("三条连接并发关闭，整体应在一个 writeDeadline 内完成")
		}
		for i, ws := range wss {
			require.Contains(t, ws.controlCodes(), closeGoingAway, "第 %d 条连接须收到 1001", i)
		}
	})
}
