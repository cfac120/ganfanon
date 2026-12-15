package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestParseFrame_AllEightTypes(t *testing.T) {
	cases := map[string]string{
		FrameSendMessage:     `{"frame_type":"send_message","conversation_id":"c1","client_msg_id":"m1","kind":"text","payload":"hi"}`,
		FrameSendAck:         `{"frame_type":"send_ack","client_msg_id":"m1","conversation_id":"c1","seq":1}`,
		FrameError:           `{"frame_type":"error","code":40001,"message":"x","trace_id":"t"}`,
		FrameChatMessage:     `{"frame_type":"chat_message","conversation_id":"c1","seq":1,"kind":"text","payload":"hi","sender_id":"u1","client_msg_id":"m1"}`,
		FrameNotification:    `{"frame_type":"notification","type":"#8","title":"t","body":"b","ref_type":"sourcing","ref_id":"s1"}`,
		FrameUnreadCount:     `{"frame_type":"unread_count","count":3}`,
		FrameCatchupRequest:  `{"frame_type":"catchup_request","conversation_id":"c1","last_seq":5}`,
		FrameCatchupMessages: `{"frame_type":"catchup_messages","messages":[{"seq":1,"kind":"text"}]}`,
	}
	if len(cases) != 8 {
		t.Fatalf("须覆盖 8 种 frame_type, got %d", len(cases))
	}
	for wantType, data := range cases {
		f, err := ParseFrame([]byte(data))
		if err != nil {
			t.Errorf("ParseFrame(%s): %v", wantType, err)
			continue
		}
		if f.Type != wantType {
			t.Errorf("frame type = %q, want %q", f.Type, wantType)
		}
	}
}

func TestParseFrame_UnknownTypeRejected(t *testing.T) {
	if _, err := ParseFrame([]byte(`{"frame_type":"bogus"}`)); err == nil {
		t.Error("未知 frame_type 应拒绝")
	}
}

func TestDecodeSendAck_Fields(t *testing.T) {
	data := `{"frame_type":"send_ack","client_msg_id":"m1","conversation_id":"c1","seq":7}`
	var ack SendAckFrame
	if err := json.Unmarshal([]byte(data), &ack); err != nil {
		t.Fatal(err)
	}
	if ack.ClientMsgID != "m1" || ack.ConversationID != "c1" || ack.Seq != 7 {
		t.Errorf("send_ack 字段不符: %+v", ack)
	}
}

func TestDecodeNotification_Fields(t *testing.T) {
	data := `{"frame_type":"notification","type":"#10","title":"T","body":"B","ref_type":"sourcing","ref_id":"s1"}`
	var n NotificationFrame
	if err := json.Unmarshal([]byte(data), &n); err != nil {
		t.Fatal(err)
	}
	if n.Type != "#10" || n.RefType != "sourcing" || n.RefID != "s1" {
		t.Errorf("notification 字段不符: %+v", n)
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
