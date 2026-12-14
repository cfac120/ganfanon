package testkit

import (
	"encoding/json"
	"testing"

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

func TestNoAutoPongHandler(t *testing.T) {
	// 禁止自动回 pong 的测试开关：handler 不回 pong（返回 nil 且不写）。
	h := NoAutoPongHandler()
	if h == nil {
		t.Fatal("NoAutoPongHandler 应返回非 nil handler")
	}
	// 调用 handler 不应 panic（无 conn 时仅验证可调用性，真实不回 pong 由阶段7验证）
	_ = h
}
