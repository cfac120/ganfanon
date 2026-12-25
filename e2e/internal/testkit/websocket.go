package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 8 种 frame_type（覆盖台账 C.4 / N44：统一 envelope {frame_type, payload}，恰八值）。
const (
	FrameSendMessage     = "send_message"     // ↑ payload: SendMessageFrame
	FrameCatchupRequest  = "catchup_request"  // ↑ payload: CatchupRequestFrame
	FrameSendAck         = "send_ack"         // ↓ payload: SendAckFrame
	FrameError           = "error"            // ↓ payload: ErrorFrame
	FrameChatMessage     = "chat_message"     // ↓ payload: ChatMessageFrame
	FrameNotification    = "notification"     // ↓ payload: NotificationFrame，仅 #8/#10/#22/#33
	FrameUnreadCount     = "unread_count"     // ↓ payload: UnreadCountFrame，不携 seq
	FrameCatchupMessages = "catchup_messages" // ↓ payload: CatchupMessagesFrame，单批 ≤200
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

// inboundFrames 是上行帧（客户端 → 服务端）仅有的两种；其余六种只收不发。
var inboundFrames = map[string]bool{FrameSendMessage: true, FrameCatchupRequest: true}

// Frame 是 WS 帧信封（N44）：Type = frame_type，Payload = 原始 payload JSON，Raw = 整帧。
// payload 按类型经 Decode 解码进对应 DTO，不假定 send_ack / chat_message 的先后。
type Frame struct {
	Type    string
	Payload json.RawMessage
	Raw     json.RawMessage
}

// ParseFrame 解析 N44 信封：frame_type 须为 8 种之一，payload 须存在且为 JSON 对象。
// 扁平帧（字段与 frame_type 同级）不是契约形态，缺 payload 即拒绝，避免解码出零值被误当真实数据。
func ParseFrame(data []byte) (*Frame, error) {
	var env struct {
		Type    string          `json:"frame_type"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("解析 WS 帧: %w", err)
	}
	if !knownFrames[env.Type] {
		return nil, fmt.Errorf("未知 frame_type %q", env.Type)
	}
	trimmed := bytes.TrimSpace(env.Payload)
	if !bytes.HasPrefix(trimmed, []byte("{")) || !json.Valid(trimmed) {
		return nil, fmt.Errorf("frame_type %q 的 payload 须为 JSON 对象（N44 统一信封 {frame_type, payload}）", env.Type)
	}
	return &Frame{Type: env.Type, Payload: trimmed, Raw: json.RawMessage(data)}, nil
}

// DecodeAs 在帧类型匹配时把 payload 解码进 dst（对应 payload DTO 的指针）。
// 类型不符即报错，防止把别的帧解进 DTO 得到零值。
func (f *Frame) DecodeAs(frameType string, dst any) error {
	if f.Type != frameType {
		return fmt.Errorf("帧类型 = %q, want %q", f.Type, frameType)
	}
	if err := json.Unmarshal(f.Payload, dst); err != nil {
		return fmt.Errorf("解码 %s 帧 payload: %w", f.Type, err)
	}
	switch v := dst.(type) {
	case *ChatMessageFrame:
		if err := CheckISO8601UTC(v.SentAt); err != nil {
			return fmt.Errorf("chat_message sent_at: %w", err)
		}
	case *CatchupMessagesFrame:
		for i := range v.Messages {
			if err := CheckISO8601UTC(v.Messages[i].SentAt); err != nil {
				return fmt.Errorf("catchup_messages messages[%d].sent_at: %w", i, err)
			}
		}
	}
	return nil
}

// 各帧 payload DTO（N44；完整字段集见覆盖台账 C.4 / N26）。DTO 不含 frame_type，发送时套 Envelope。
type SendMessageFrame struct {
	ConversationID string `json:"conversation_id,omitempty"` // 客户侧可省略（省略即本人唯一会话），销售侧必填
	ClientMsgID    string `json:"client_msg_id"`
	Kind           string `json:"kind"`
	Payload        any    `json:"payload"`
}
type SendAckFrame struct {
	ClientMsgID    string `json:"client_msg_id"`
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
}
type ErrorFrame struct { // 与 FE7 错误 envelope 同字段
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}
type ChatMessageFrame struct {
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
	Kind           string `json:"kind"`
	Payload        any    `json:"payload"`
	ClientMsgID    string `json:"client_msg_id"`
	SenderID       string `json:"sender_id"`
	SentAt         string `json:"sent_at"` // ISO 8601 UTC（GC56）
}
type NotificationFrame struct {
	Type    string  `json:"type"`
	Title   string  `json:"title"`
	Body    string  `json:"body"`
	RefType string  `json:"ref_type"`
	RefID   *string `json:"ref_id"` // 复用 inbox 回链字段，可为 null
}
type UnreadCountFrame struct {
	UnreadCount int64 `json:"unread_count"` // 本人 inbox 未读总数，与 GET /notifications/unread-count 同值（N25）
}
type CatchupRequestFrame struct {
	ConversationID string `json:"conversation_id"`
	LastSeq        uint64 `json:"last_seq"`
}
type CatchupMessagesFrame struct {
	Messages []ChatMessageFrame `json:"messages"` // 元素与 chat_message payload 同形，单批 ≤200
}

// Envelope 是 N44 统一上行信封。
type Envelope struct {
	FrameType string `json:"frame_type"`
	Payload   any    `json:"payload"`
}

// IsCloseCode 判定错误是否为指定 WS 关闭码。
func IsCloseCode(err error, code int) bool {
	return websocket.IsCloseError(err, code)
}

// NoAutoPongHandler 返回禁止自动回 pong 的 ping handler（N7/N8 真实心跳测试开关）。
func NoAutoPongHandler() func(string) error {
	return func(string) error { return nil } // 不回 pong
}

// WSClient 是 gorilla/websocket 薄包装：读循环按类型分派，写并发加锁，连接 t.Cleanup 关闭。
// gorilla 只允许一个并发读者与一个并发 writer：读经 readMu 串行化，写经 writeMu 串行化。
type WSClient struct {
	conn    *websocket.Conn
	readMu  sync.Mutex
	writeMu sync.Mutex
	pending []*Frame // 已读到但尚未按类型消费的帧
}

// wsHandshakeTimeout 握手预算：gorilla 的 Dialer 默认不设超时，ctx 无 deadline 时会无限等待。
const wsHandshakeTimeout = 10 * time.Second

// DialWS 建连并注册 t.Cleanup 关闭（阶段 4.5）；autoPong=false 时挂 NoAutoPongHandler（禁自动回 pong）。
func DialWS(t *testing.T, ctx context.Context, url string, autoPong bool) (*WSClient, error) {
	t.Helper()
	d := websocket.Dialer{HandshakeTimeout: wsHandshakeTimeout}
	conn, resp, err := d.DialContext(ctx, url, nil)
	if err != nil {
		// gorilla 约定：握手失败时 resp 可能非 nil，调用方须关闭其 Body，否则连接泄漏。
		if resp != nil && resp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
		return nil, fmt.Errorf("WS 拨号 %s: %w", RedactString(url), transportErrorCause(err))
	}
	c := &WSClient{conn: conn}
	if !autoPong {
		conn.SetPingHandler(NoAutoPongHandler())
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, nil
}

// WSHandshakeStatus 只做 WS 握手并返回 HTTP 状态码（成功 101 后立即关闭连接），供「禁用后握手 401」
// 「无绑定客户握手 403」等只关心握手状态的负向断言。token 在内部拼接，调用方不接触裸 URL；
// 拨号失败（无 HTTP 响应）时错误信息经脱敏且不带 query。
func WSHandshakeStatus(ctx context.Context, wsURL, accessToken string) (int, error) {
	if accessToken == "" {
		return 0, fmt.Errorf("WS 握手缺 access token")
	}
	status, _, err := WSHandshakeRejection(ctx, wsURL, accessToken)
	return status, err
}

// WSHandshakeRejection 与 WSHandshakeStatus 同款拨号，但保留握手拒绝响应体（E10⑲：
// 无绑定销售客户的 403 文案仅供日志与排障，浏览器读不到，须以响应体断言）。
// 握手成功时 body 为空、status=101。token 只拼进 URL，不入返回的 error 文本（GC46）。
// accessToken 允许为空串：E10⑦ 的「空 token」分支须以 `?token=` 真实拨号断言
// （服务端回 401 authorization token required），不得在客户端提前拒绝。
func WSHandshakeRejection(ctx context.Context, wsURL, accessToken string) (int, []byte, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return 0, nil, fmt.Errorf("WS 基地址非法: %w", err)
	}
	q := u.Query()
	q.Set("token", accessToken)
	u.RawQuery = q.Encode()
	d := websocket.Dialer{HandshakeTimeout: wsHandshakeTimeout}
	conn, resp, err := d.DialContext(ctx, u.String(), nil)
	var body []byte
	if resp != nil && resp.Body != nil {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return resp.StatusCode, body, nil
		}
		return 0, nil, fmt.Errorf("WS 拨号 %s://%s%s: %w", u.Scheme, u.Host, u.Path, transportErrorCause(err))
	}
	_ = conn.Close()
	return http.StatusSwitchingProtocols, nil, nil
}

// SetPongHandler 暴露 pong handler（观测服务端心跳回 pong，N7）；须在启动读循环前设置。
func (c *WSClient) SetPongHandler(h func(string) error) { c.conn.SetPongHandler(h) }

// SetPingHandler 暴露 ping handler（N7/N8：记录服务端 30s ping；传 NoAutoPongHandler 即禁止回 pong）。
func (c *WSClient) SetPingHandler(h func(string) error) { c.conn.SetPingHandler(h) }

// SetPingRecorder 挂「记录 ping 并正常回 pong」的 handler（N7：服务端每 30s ping，客户端 pong）。
// record 在每次收到 ping 时调用（并发安全由调用方保证）；回 pong 保持连接不被 60s 无入站帧关闭。
func (c *WSClient) SetPingRecorder(record func()) {
	c.conn.SetPingHandler(func(appData string) error {
		record()
		return c.conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(defaultWSWriteTimeout))
	})
}

const (
	defaultWSReadTimeout  = 70 * time.Second
	defaultWSWriteTimeout = 30 * time.Second
)

// readLock 取读锁并返回解锁函数。
func (c *WSClient) readLock() func() {
	c.readMu.Lock()
	return c.readMu.Unlock
}

// ReadFrame 读一帧并按 N44 解析；context 取消或无 deadline 时的默认预算均有界。
func (c *WSClient) ReadFrame(ctx context.Context) (*Frame, error) {
	unlock := c.readLock()
	defer unlock()
	return c.readLocked(ctx)
}

func (c *WSClient) readLocked(ctx context.Context) (*Frame, error) {
	deadline := time.Now().Add(defaultWSReadTimeout)
	ctxDeadline, hasCtxDeadline := ctx.Deadline()
	if hasCtxDeadline && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = c.conn.SetReadDeadline(time.Now())
	})
	// stop() 只在收尾函数未启动时取消；已启动时必须等它结束，否则它可能与下一次读并发，
	// 把新设的 read deadline 覆盖为 now（表现为「服务端没发帧」的假失败）。
	defer func() {
		if !stop() {
			<-done
		}
	}()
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

// ReadType 读到指定类型的帧并解码进 dst：先取缓冲区里已读到的同类型帧，否则继续读，
// 期间读到的其它类型帧留在缓冲区供后续 ReadType 消费——按类型分派，不假定帧的先后。
// 读被关闭码终止时原样上抛（调用方以 IsCloseCode 识别 1001/4401/1009）。
// ReadFrameType 按类型读取原始帧并保留 payload，供精确字段集断言；其它帧按原顺序缓冲。
func (c *WSClient) ReadFrameType(ctx context.Context, frameType string) (*Frame, error) {
	if !knownFrames[frameType] {
		return nil, fmt.Errorf("未知 frame_type %q", frameType)
	}
	unlock := c.readLock()
	defer unlock()
	if f := c.takePending(frameType); f != nil {
		return f, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, c.waitError(frameType, err)
		}
		f, err := c.readLocked(ctx)
		if err != nil {
			// 连接被关闭码终止：原样上抛，调用方以 IsCloseCode 识别 1001/4401/1009。
			// 其余（ctx 到点、读预算用尽、传输错误）：带上已缓冲的帧类型再返回。
			var closeErr *websocket.CloseError
			if errors.As(err, &closeErr) {
				return nil, err
			}
			return nil, c.waitError(frameType, err)
		}
		if f.Type == frameType {
			return f, nil
		}
		c.pending = append(c.pending, f)
	}
}

func (c *WSClient) ReadType(ctx context.Context, frameType string, dst any) error {
	f, err := c.ReadFrameType(ctx, frameType)
	if err != nil {
		return err
	}
	return f.DecodeAs(frameType, dst)
}

// waitError 组装「等不到目标帧」的错误：带上已缓冲的帧类型（只列类型，不列内容）。
func (c *WSClient) waitError(frameType string, err error) error {
	return fmt.Errorf("等待 %s 帧: %w（已缓冲 %d 帧: %v）", frameType, err, len(c.pending), c.pendingTypes())
}

// takePending 取出缓冲区中首个指定类型的帧。
func (c *WSClient) takePending(frameType string) *Frame {
	for i, f := range c.pending {
		if f.Type == frameType {
			c.pending = append(c.pending[:i], c.pending[i+1:]...)
			return f
		}
	}
	return nil
}

func (c *WSClient) pendingTypes() []string {
	out := make([]string, 0, len(c.pending))
	for _, f := range c.pending {
		out = append(out, f.Type)
	}
	return out
}

// BufferedTypes 返回尚未按类型消费的帧类型（负向断言用：等到正向 marker 后核对缓冲里没有某类帧）。
func (c *WSClient) BufferedTypes() []string {
	unlock := c.readLock()
	defer unlock()
	return c.pendingTypes()
}

// Send 以 N44 信封发送一帧上行：frameType 须为 send_message / catchup_request，payload 为对应 DTO。
func (c *WSClient) Send(ctx context.Context, frameType string, payload any) error {
	if !inboundFrames[frameType] {
		return fmt.Errorf("frame_type %q 不是上行帧（仅 %s / %s）", frameType, FrameSendMessage, FrameCatchupRequest)
	}
	return c.WriteJSON(ctx, Envelope{FrameType: frameType, Payload: payload})
}

// WriteJSON 写一帧（写并发经 writeMu 串行化）；context 取消或写 deadline 到达时退出。
func (c *WSClient) WriteJSON(ctx context.Context, v any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeLocked(ctx, v)
}

func (c *WSClient) writeLocked(ctx context.Context, v any) error {
	deadline := time.Now().Add(defaultWSWriteTimeout)
	ctxDeadline, hasCtxDeadline := ctx.Deadline()
	if hasCtxDeadline && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = c.conn.SetWriteDeadline(time.Now())
	})
	// 同 readLocked：收尾函数已启动时须等它结束，避免打掉下一次写的 deadline。
	defer func() {
		if !stop() {
			<-done
		}
	}()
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
