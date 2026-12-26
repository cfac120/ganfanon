package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 真实线格式样本（N44 统一信封 {frame_type, payload}，形态取自 notify-svc service/frames.go 的出站结构）。
var envelopeSamples = map[string]string{
	FrameSendMessage:     `{"frame_type":"send_message","payload":{"conversation_id":"c1","client_msg_id":"m1","kind":"text","payload":"hi"}}`,
	FrameSendAck:         `{"frame_type":"send_ack","payload":{"client_msg_id":"m1","conversation_id":"c1","seq":7}}`,
	FrameError:           `{"frame_type":"error","payload":{"code":40001,"message":"x","trace_id":"t1"}}`,
	FrameChatMessage:     `{"frame_type":"chat_message","payload":{"conversation_id":"c1","seq":3,"kind":"text","payload":"hi","client_msg_id":"m1","sender_id":"u1","sent_at":"2026-12-14T08:30:00.123Z"}}`,
	FrameNotification:    `{"frame_type":"notification","payload":{"type":"#10","title":"T","body":"B","ref_type":"sourcing","ref_id":"s1"}}`,
	FrameUnreadCount:     `{"frame_type":"unread_count","payload":{"unread_count":3}}`,
	FrameCatchupRequest:  `{"frame_type":"catchup_request","payload":{"conversation_id":"c1","last_seq":5}}`,
	FrameCatchupMessages: `{"frame_type":"catchup_messages","payload":{"messages":[{"conversation_id":"c1","seq":1,"kind":"text","payload":"a","client_msg_id":"m1","sender_id":"u1","sent_at":"2026-12-14T08:30:00Z"},{"conversation_id":"c1","seq":2,"kind":"text","payload":"b","client_msg_id":"m2","sender_id":"u2","sent_at":"2026-12-14T08:30:01Z"}]}}`,
}

func TestParseFrame_AllEightTypes(t *testing.T) {
	if len(envelopeSamples) != 8 {
		t.Fatalf("须覆盖 8 种 frame_type, got %d", len(envelopeSamples))
	}
	for wantType, data := range envelopeSamples {
		f, err := ParseFrame([]byte(data))
		if err != nil {
			t.Errorf("ParseFrame(%s): %v", wantType, err)
			continue
		}
		if f.Type != wantType {
			t.Errorf("frame type = %q, want %q", f.Type, wantType)
		}
		if !strings.HasPrefix(string(f.Payload), "{") {
			t.Errorf("%s 的 payload 须为 JSON 对象, got %s", wantType, f.Payload)
		}
	}
}

func TestParseFrame_UnknownTypeRejected(t *testing.T) {
	if _, err := ParseFrame([]byte(`{"frame_type":"bogus","payload":{}}`)); err == nil {
		t.Error("未知 frame_type 应拒绝")
	}
}

// TestParseFrame_RejectsFlatFrame 扁平帧（字段与 frame_type 同级）不是契约形态：
// 旧 DTO 曾按扁平样本自洽通过单测，对真实帧却只解出零值——缺 payload 必须直接拒绝。
func TestParseFrame_RejectsFlatFrame(t *testing.T) {
	for _, data := range []string{
		`{"frame_type":"send_ack","client_msg_id":"m1","conversation_id":"c1","seq":7}`,
		`{"frame_type":"unread_count","count":3}`,
		`{"frame_type":"error","payload":"not-an-object"}`,
		`{"frame_type":"chat_message","payload":null}`,
	} {
		if _, err := ParseFrame([]byte(data)); err == nil {
			t.Errorf("扁平或缺 payload 的帧应被拒绝: %s", data)
		}
	}
}

// TestDecodePayload_AllEightTypes 逐类型解码 payload 并核对关键字段（8 种各 ≥1 解析用例）。
func TestDecodePayload_AllEightTypes(t *testing.T) {
	decode := func(frameType string, dst any) {
		t.Helper()
		f, err := ParseFrame([]byte(envelopeSamples[frameType]))
		if err != nil {
			t.Fatalf("ParseFrame(%s): %v", frameType, err)
		}
		if err := f.DecodeAs(frameType, dst); err != nil {
			t.Fatalf("DecodeAs(%s): %v", frameType, err)
		}
	}

	var send SendMessageFrame
	decode(FrameSendMessage, &send)
	if send.ConversationID != "c1" || send.ClientMsgID != "m1" || send.Kind != "text" || send.Payload != "hi" {
		t.Errorf("send_message 字段不符: %+v", send)
	}

	var ack SendAckFrame
	decode(FrameSendAck, &ack)
	if ack.ClientMsgID != "m1" || ack.ConversationID != "c1" || ack.Seq != 7 {
		t.Errorf("send_ack 字段不符: %+v", ack)
	}

	var efr ErrorFrame
	decode(FrameError, &efr)
	if efr.Code != 40001 || efr.Message != "x" || efr.TraceID != "t1" {
		t.Errorf("error 字段不符: %+v", efr)
	}

	var chat ChatMessageFrame
	decode(FrameChatMessage, &chat)
	if chat.ConversationID != "c1" || chat.Seq != 3 || chat.SenderID != "u1" || chat.ClientMsgID != "m1" {
		t.Errorf("chat_message 字段不符: %+v", chat)
	}
	if chat.SentAt != "2026-12-14T08:30:00.123Z" {
		t.Errorf("chat_message 的 sent_at 须保留 ISO 8601 UTC（N26）: %q", chat.SentAt)
	}

	var n NotificationFrame
	decode(FrameNotification, &n)
	if n.Type != "#10" || n.RefType != "sourcing" || n.RefID == nil || *n.RefID != "s1" {
		t.Errorf("notification 字段不符: %+v", n)
	}

	// unread_count 的字段名是 unread_count（N44）：按旧名 count 解码会恒得 0。
	var uc UnreadCountFrame
	decode(FrameUnreadCount, &uc)
	if uc.UnreadCount != 3 {
		t.Errorf("unread_count = %d, want 3", uc.UnreadCount)
	}

	var req CatchupRequestFrame
	decode(FrameCatchupRequest, &req)
	if req.ConversationID != "c1" || req.LastSeq != 5 {
		t.Errorf("catchup_request 字段不符: %+v", req)
	}

	var cm CatchupMessagesFrame
	decode(FrameCatchupMessages, &cm)
	if len(cm.Messages) != 2 || cm.Messages[0].Seq != 1 || cm.Messages[1].ClientMsgID != "m2" {
		t.Errorf("catchup_messages 字段不符: %+v", cm.Messages)
	}
}

func TestDecodeNotification_RefIDNullable(t *testing.T) {
	f, err := ParseFrame([]byte(`{"frame_type":"notification","payload":{"type":"#8","title":"T","body":"B","ref_type":"sourcing","ref_id":null}}`))
	if err != nil {
		t.Fatal(err)
	}
	var n NotificationFrame
	if err := f.DecodeAs(FrameNotification, &n); err != nil {
		t.Fatal(err)
	}
	if n.RefID != nil {
		t.Errorf("ref_id 为 null 时应解出 nil, got %v", *n.RefID)
	}
}

func TestDecodeAs_RejectsNonUTCTime(t *testing.T) {
	for _, tc := range []struct {
		frameType   string
		dst         any
		sample      string
		old         string
		replacement string
	}{
		{FrameChatMessage, &ChatMessageFrame{}, envelopeSamples[FrameChatMessage], "2026-12-14T08:30:00.123Z", "2026-12-14T16:30:00.123+08:00"},
		{FrameCatchupMessages, &CatchupMessagesFrame{}, envelopeSamples[FrameCatchupMessages], "2026-12-14T08:30:00Z", "2026-12-14T16:30:00+08:00"},
	} {
		f, err := ParseFrame([]byte(strings.Replace(tc.sample, tc.old, tc.replacement, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.DecodeAs(tc.frameType, tc.dst); err == nil {
			t.Errorf("%s 的非 UTC sent_at 应被拒绝", tc.frameType)
		}
	}
}

func TestDecodeAs_WrongTypeRejected(t *testing.T) {
	f, err := ParseFrame([]byte(envelopeSamples[FrameChatMessage]))
	if err != nil {
		t.Fatal(err)
	}
	var ack SendAckFrame
	if err := f.DecodeAs(FrameSendAck, &ack); err == nil {
		t.Error("把 chat_message 帧当 send_ack 解码应报错，不得静默解出零值")
	}
}

func TestCloseCodes(t *testing.T) {
	if CloseGoingAway != 1001 || CloseTokenExpired != 4401 || CloseMessageTooBig != 1009 {
		t.Errorf("关闭码常量不符: %d/%d/%d", CloseGoingAway, CloseTokenExpired, CloseMessageTooBig)
	}
	// IsCloseCode 识别 websocket 关闭错误
	err := &websocket.CloseError{Code: CloseTokenExpired, Text: "token expired"}
	if !IsCloseCode(err, CloseTokenExpired) {
		t.Error("应识别 4401 关闭码")
	}
	if IsCloseCode(err, CloseGoingAway) {
		t.Error("4401 不应误判为 1001")
	}
}

// wsEchoServer 起一个 WS 服务端：建连后执行 onConn（由用例决定发 ping / pong 与读循环）。
func wsServer(t *testing.T, onConn func(conn *websocket.Conn)) *httptest.Server {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		onConn(conn)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(srv *httptest.Server) string { return "ws" + strings.TrimPrefix(srv.URL, "http") }

// wsWrite 由服务端向客户端写一帧文本（服务端 handler 的 goroutine 内不调 t.Fatal，错误只记录）。
// WriteControl 只接受控制帧，数据帧须走 WriteMessage。
func wsWrite(conn *websocket.Conn, data string) error {
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	return conn.WriteMessage(websocket.TextMessage, []byte(data))
}

// drainReads 启动客户端读循环（gorilla 的 ping/pong handler 只在读期间触发）。
func drainReads(c *WSClient) {
	go func() {
		for {
			if _, err := c.ReadFrame(context.Background()); err != nil {
				return
			}
		}
	}()
}

// TestWSClient_ReadTypeDispatchesOutOfOrderFrames 读循环按类型分派：服务端先发 unread_count、
// chat_message，最后才发 send_ack；等 send_ack 期间读到的其它帧留在缓冲区，不丢失、不假定顺序。
func TestWSClient_ReadTypeDispatchesOutOfOrderFrames(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) {
		for _, data := range []string{envelopeSamples[FrameUnreadCount], envelopeSamples[FrameChatMessage], envelopeSamples[FrameSendAck]} {
			if err := wsWrite(conn, data); err != nil {
				return
			}
		}
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}

	var ack SendAckFrame
	if err := c.ReadType(context.Background(), FrameSendAck, &ack); err != nil {
		t.Fatalf("ReadType(send_ack): %v", err)
	}
	if ack.Seq != 7 {
		t.Errorf("send_ack seq = %d, want 7", ack.Seq)
	}

	// 早到的 unread_count 已缓冲：按类型取出时字段须完整（不是零值）。
	var uc UnreadCountFrame
	if err := c.ReadType(context.Background(), FrameUnreadCount, &uc); err != nil {
		t.Fatalf("ReadType(unread_count): %v", err)
	}
	if uc.UnreadCount != 3 {
		t.Errorf("缓冲的 unread_count = %d, want 3", uc.UnreadCount)
	}

	if got := c.BufferedTypes(); len(got) != 1 || got[0] != FrameChatMessage {
		t.Errorf("缓冲区应剩 chat_message, got %v", got)
	}
	var chat ChatMessageFrame
	if err := c.ReadType(context.Background(), FrameChatMessage, &chat); err != nil {
		t.Fatalf("ReadType(chat_message): %v", err)
	}
	if chat.Seq != 3 {
		t.Errorf("chat_message seq = %d, want 3", chat.Seq)
	}
}

func TestWSClient_ReadFrameTypePreservesPayload(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) {
		_ = wsWrite(conn, envelopeSamples[FrameNotification])
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	frame, err := c.ReadFrameType(context.Background(), FrameNotification)
	if err != nil {
		t.Fatalf("ReadFrameType: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(frame.Payload, &payload); err != nil {
		t.Fatalf("解析原始 payload: %v", err)
	}
	if err := CheckExactKeys(payload, "type", "title", "body", "ref_type", "ref_id"); err != nil {
		t.Fatalf("原始 notification 字段集不符: %v", err)
	}
}

// TestWSClient_ReadTypeTimeoutNamesBufferedFrames 等不到目标帧时，超时错误列出已缓冲的帧类型，
// 便于区分「没来」与「来了别的」（不打印帧内容，避免 GC46 禁入值进日志）。
func TestWSClient_ReadTypeTimeoutNamesBufferedFrames(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) {
		_ = wsWrite(conn, envelopeSamples[FrameNotification])
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	var ack SendAckFrame
	err = c.ReadType(ctx, FrameSendAck, &ack)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("等不到 send_ack 应随 ctx 超时退出, err=%v", err)
	}
	if !strings.Contains(err.Error(), FrameNotification) {
		t.Errorf("超时错误应列出已缓冲的帧类型 %q: %v", FrameNotification, err)
	}
}

// TestWSClient_SendUsesEnvelope 上行帧一律套 N44 信封：服务端按 frame_type 分派并读 payload。
func TestWSClient_SendUsesEnvelope(t *testing.T) {
	got := make(chan map[string]any, 1)
	srv := wsServer(t, func(conn *websocket.Conn) {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env map[string]any
		_ = json.Unmarshal(data, &env)
		got <- env
		_ = wsWrite(conn, envelopeSamples[FrameSendAck])
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	msg := SendMessageFrame{ClientMsgID: "m1", Kind: "text", Payload: "hi"}
	if err := c.Send(context.Background(), FrameSendMessage, msg); err != nil {
		t.Fatalf("Send(send_message): %v", err)
	}
	select {
	case env := <-got:
		if env["frame_type"] != FrameSendMessage {
			t.Errorf("frame_type = %v, want %s", env["frame_type"], FrameSendMessage)
		}
		payload, ok := env["payload"].(map[string]any)
		if !ok {
			t.Fatalf("信封须带 payload 对象, got %T", env["payload"])
		}
		if payload["client_msg_id"] != "m1" || payload["kind"] != "text" {
			t.Errorf("payload 字段不符: %v", payload)
		}
		if _, has := payload["conversation_id"]; has {
			t.Error("客户侧省略 conversation_id 时不应发送空串")
		}
	case <-time.After(time.Second):
		t.Fatal("服务端未收到上行帧")
	}
	var ack SendAckFrame
	if err := c.ReadType(context.Background(), FrameSendAck, &ack); err != nil {
		t.Fatalf("ReadType(send_ack): %v", err)
	}
}

func TestWSClient_SendRejectsDownlinkFrameType(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) { _, _, _ = conn.ReadMessage() })
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	for _, frameType := range []string{FrameSendAck, FrameError, FrameUnreadCount, "bogus"} {
		if err := c.Send(context.Background(), frameType, map[string]any{}); err == nil {
			t.Errorf("上行只允许 send_message / catchup_request，%q 应被拒绝", frameType)
		}
	}
}

// TestWSClient_ConcurrentWritesSerialized 写并发加锁：gorilla 对并发写会 panic，
// 多 goroutine 同时写时服务端须完整收到全部帧。
func TestWSClient_ConcurrentWritesSerialized(t *testing.T) {
	const writers = 20
	received := make(chan string, writers)
	srv := wsServer(t, func(conn *websocket.Conn) {
		for i := 0; i < writers; i++ {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			received <- string(data)
		}
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_ = c.Send(context.Background(), FrameCatchupRequest, CatchupRequestFrame{ConversationID: "c1", LastSeq: uint64(i)})
		}(i)
	}
	close(start)
	wg.Wait()
	got := 0
	deadline := time.After(2 * time.Second)
	for got < writers {
		select {
		case <-received:
			got++
		case <-deadline:
			t.Fatalf("服务端只收到 %d/%d 帧，并发写被破坏", got, writers)
		}
	}
}

// TestDialWS_HandshakeFailureReturns 非 WS 端点握手失败须返回错误（握手响应体由 DialWS 关闭），不挂起。
// Dialer 设 HandshakeTimeout：ctx 无 deadline 时握手也有界。
func TestDialWS_ErrorRedactsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	raw := wsURL(srv) + "?token=CANARY-WS-SECRET"
	if _, err := DialWS(t, context.Background(), raw, true); err == nil || strings.Contains(err.Error(), "CANARY-WS-SECRET") {
		t.Errorf("WS 拨号错误不得泄漏 token: %v", err)
	}
}

func TestDialWS_HandshakeFailureReturns(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40100}`))
	}))
	t.Cleanup(srv.Close)
	start := time.Now()
	if _, err := DialWS(t, context.Background(), wsURL(srv), true); err == nil {
		t.Error("非 WS 端点握手应失败")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("握手失败未在预算内返回: %v", elapsed)
	}
}

// TestNoAutoPongHandler_SuppressesPong 禁自动回 pong 的开关须真的生效（阶段 4.5 判据）：
// 服务端发 ping 后，默认 handler 会回 pong，NoAutoPongHandler 不回。
func TestNoAutoPongHandler_SuppressesPong(t *testing.T) {
	for _, tc := range []struct {
		name     string
		autoPong bool
		wantPong bool
	}{
		{"auto pong", true, true},
		{"no auto pong", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pong := make(chan struct{}, 1)
			srv := wsServer(t, func(conn *websocket.Conn) {
				conn.SetPongHandler(func(string) error {
					select {
					case pong <- struct{}{}:
					default:
					}
					return nil
				})
				_ = conn.WriteControl(websocket.PingMessage, []byte("p"), time.Now().Add(time.Second))
				_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			})

			c, err := DialWS(t, context.Background(), wsURL(srv), tc.autoPong)
			if err != nil {
				t.Fatalf("DialWS: %v", err)
			}
			drainReads(c)

			select {
			case <-pong:
				if !tc.wantPong {
					t.Error("禁自动回 pong 时不应收到 pong")
				}
			case <-time.After(time.Second):
				if tc.wantPong {
					t.Error("默认 handler 应自动回 pong")
				}
			}
		})
	}
}

// TestSetPingHandler_SuppressesPong 经 SetPingHandler 挂禁止回 pong 的 handler（02 §7.6 的 N8 用法）同样生效。
func TestSetPingHandler_SuppressesPong(t *testing.T) {
	pong := make(chan struct{}, 1)
	srv := wsServer(t, func(conn *websocket.Conn) {
		conn.SetPongHandler(func(string) error {
			select {
			case pong <- struct{}{}:
			default:
			}
			return nil
		})
		_ = conn.WriteControl(websocket.PingMessage, []byte("p"), time.Now().Add(time.Second))
		_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	c.SetPingHandler(NoAutoPongHandler())
	drainReads(c)
	select {
	case <-pong:
		t.Error("SetPingHandler(NoAutoPongHandler) 后不应收到 pong")
	case <-time.After(time.Second):
	}
}

func TestWSClient_ReadFrameHonorsContextDeadline(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) {
		_, _, _ = conn.ReadMessage()
	})
	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.ReadFrame(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("读帧应随 context 超时退出，err=%v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("读帧超时退出耗时 %v", elapsed)
	}
}

// TestWSClient_PongHandlerExposed pong handler 须可暴露（观测服务端心跳，N7）。
func TestWSClient_PongHandlerExposed(t *testing.T) {
	srv := wsServer(t, func(conn *websocket.Conn) {
		_ = conn.WriteControl(websocket.PongMessage, []byte("pong-data"), time.Now().Add(time.Second))
		_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})

	c, err := DialWS(t, context.Background(), wsURL(srv), true)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	got := make(chan string, 1)
	c.SetPongHandler(func(appData string) error {
		select {
		case got <- appData:
		default:
		}
		return nil
	})
	drainReads(c)

	select {
	case s := <-got:
		if s != "pong-data" {
			t.Errorf("pong appData = %q, want pong-data", s)
		}
	case <-time.After(time.Second):
		t.Error("SetPongHandler 未被触发")
	}
}

// TestWSClient_CloseCodesRecognized 关闭码识别：服务端分别以 1001 / 4401 / 1009 关闭时，
// 客户端读到的错误须被 IsCloseCode 按各自关闭码识别，且互不误判（阶段 4 判据）。
func TestWSClient_CloseCodesRecognized(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{
		{"1001 going away", CloseGoingAway},
		{"4401 token expired", CloseTokenExpired},
		{"1009 message too big", CloseMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := wsServer(t, func(conn *websocket.Conn) {
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(tc.code, "bye"), time.Now().Add(time.Second))
				_, _, _ = conn.ReadMessage()
			})
			c, err := DialWS(t, context.Background(), wsURL(srv), true)
			if err != nil {
				t.Fatalf("DialWS: %v", err)
			}
			_, err = c.ReadFrame(context.Background())
			if err == nil {
				t.Fatal("服务端关闭后读应返回错误")
			}
			if !IsCloseCode(err, tc.code) {
				t.Errorf("IsCloseCode(err, %d) = false, err=%v", tc.code, err)
			}
			for _, other := range []int{CloseGoingAway, CloseTokenExpired, CloseMessageTooBig} {
				if other != tc.code && IsCloseCode(err, other) {
					t.Errorf("关闭码 %d 不应被误判为 %d", tc.code, other)
				}
			}
		})
	}
}

// 注：gorilla 的读/写错误是**一次性缓存**的（conn.go：`for c.readErr == nil` / `prepWrite` 读 `c.writeErr`），
// 一次读或写失败后连接即不可复用，故「取消读/写之后的下一次读/写仍成功」在任何实现下都不成立，
// 无法为 websocket.go 的 AfterFunc 收尾等待写确定性回归用例；该收尾等待由真实连接用例（阶段 5/7）覆盖。
