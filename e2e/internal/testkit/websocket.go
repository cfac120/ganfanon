package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 8 种 frame_type（覆盖台账 C.4 / N44）。
const (
	FrameSendMessage     = "send_message"     // ↑
	FrameSendAck         = "send_ack"         // ↓
	FrameError           = "error"            // ↓
	FrameChatMessage     = "chat_message"     // ↓
	FrameNotification    = "notification"     // ↓ 仅 #8/#10/#22/#33
	FrameUnreadCount     = "unread_count"     // ↓ 不携 seq
	FrameCatchupRequest  = "catchup_request"  // ↑
	FrameCatchupMessages = "catchup_messages" // ↓ 单批 ≤200
)

// WS 关闭码（N2/N7/N8/N30）。
const (
	CloseGoingAway     = 1001 // 60s 无入站帧 / 优雅停机
	CloseTokenExpired  = 4401 // token 到期
	CloseMessageTooBig = 1009 // 单帧 >64KB
)

var knownFrames = map[string]bool{
	FrameSendMessage: true, FrameSendAck: true, FrameError: true, FrameChatMessage: true,
	FrameNotification: true, FrameUnreadCount: true, FrameCatchupRequest: true, FrameCatchupMessages: true,
}

// Frame 是 WS 帧信封：Type + 原始 payload（按类型分派解码，不假定 send_ack/chat_message 顺序）。
type Frame struct {
	Type string          `json:"frame_type"`
	Raw  json.RawMessage `json:"-"`
}

// ParseFrame 解析帧类型并校验为已知 8 种之一。
func ParseFrame(data []byte) (*Frame, error) {
	var env struct {
		Type string `json:"frame_type"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("解析 WS 帧: %w", err)
	}
	if !knownFrames[env.Type] {
		return nil, fmt.Errorf("未知 frame_type %q", env.Type)
	}
	return &Frame{Type: env.Type, Raw: json.RawMessage(data)}, nil
}

// 各帧 DTO（关键断言字段；完整字段集见 C.4 / N26）。
type SendMessageFrame struct {
	ConversationID string `json:"conversation_id"`
	ClientMsgID    string `json:"client_msg_id"`
	Kind           string `json:"kind"`
	Payload        any    `json:"payload"`
}
type SendAckFrame struct {
	ClientMsgID    string `json:"client_msg_id"`
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
}
type ErrorFrame struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}
type ChatMessageFrame struct {
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
	Kind           string `json:"kind"`
	Payload        any    `json:"payload"`
	SenderID       string `json:"sender_id"`
	ClientMsgID    string `json:"client_msg_id"`
}
type NotificationFrame struct {
	Type    string `json:"type"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	RefType string `json:"ref_type"`
	RefID   string `json:"ref_id"`
}
type UnreadCountFrame struct {
	Count int `json:"count"`
}
type CatchupRequestFrame struct {
	ConversationID string `json:"conversation_id"`
	LastSeq        uint64 `json:"last_seq"`
}
type CatchupMessagesFrame struct {
	Messages []json.RawMessage `json:"messages"`
}

// IsCloseCode 判定错误是否为指定 WS 关闭码。
func IsCloseCode(err error, code int) bool {
	return websocket.IsCloseError(err, code)
}

// NoAutoPongHandler 返回禁止自动回 pong 的 ping handler（N7/N8 真实心跳测试开关）。
func NoAutoPongHandler() func(string) error {
	return func(string) error { return nil } // 不回 pong
}

// WSClient 是 gorilla/websocket 薄包装：读循环按类型分派、写并发须单 writer 或加锁、连接 t.Cleanup 关闭。
type WSClient struct {
	conn *websocket.Conn
}

// DialWS 建连并注册 t.Cleanup 关闭（阶段 4.5）；autoPong=false 时挂 NoAutoPongHandler（禁自动回 pong）。
func DialWS(t *testing.T, ctx context.Context, url string, autoPong bool) (*WSClient, error) {
	t.Helper()
	d := websocket.Dialer{}
	conn, _, err := d.DialContext(ctx, url, nil)
	if err != nil {
		return nil, fmt.Errorf("WS 拨号 %s: %w", RedactURLToken(url), err)
	}
	c := &WSClient{conn: conn}
	if !autoPong {
		conn.SetPingHandler(NoAutoPongHandler())
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, nil
}

// SetPongHandler 暴露 pong handler（观测服务端心跳回 pong，N7）；须在启动读循环前设置。
func (c *WSClient) SetPongHandler(h func(string) error) { c.conn.SetPongHandler(h) }

const (
	defaultWSReadTimeout  = 70 * time.Second
	defaultWSWriteTimeout = 30 * time.Second
)

// ReadFrame 读一帧并解析类型；context 取消或无 deadline 时的默认预算均有界。
func (c *WSClient) ReadFrame(ctx context.Context) (*Frame, error) {
	deadline := time.Now().Add(defaultWSReadTimeout)
	ctxDeadline, hasCtxDeadline := ctx.Deadline()
	if hasCtxDeadline && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetReadDeadline(time.Now()) })
	defer stop()
	_, data, err := c.conn.ReadMessage()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		if hasCtxDeadline && !time.Now().Before(ctxDeadline) {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	return ParseFrame(data)
}

// WriteJSON 写一帧；context 取消或写 deadline 到达时退出。
func (c *WSClient) WriteJSON(ctx context.Context, v any) error {
	deadline := time.Now().Add(defaultWSWriteTimeout)
	ctxDeadline, hasCtxDeadline := ctx.Deadline()
	if hasCtxDeadline && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.conn.SetWriteDeadline(time.Now()) })
	defer stop()
	err := c.conn.WriteJSON(v)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil && hasCtxDeadline && !time.Now().Before(ctxDeadline) {
		return context.DeadlineExceeded
	}
	return err
}

// Close 关闭连接。
func (c *WSClient) Close() error {
	return c.conn.Close()
}
