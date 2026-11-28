package service

import (
	"encoding/json"
	"time"
)

// WS 帧类型（N44：统一 envelope {frame_type, payload}，恰八值）。
// 客户端一律按 frame_type 分派渲染，不得按字段猜测。
const (
	FrameSendMessage     = "send_message"     // ↑
	FrameCatchupRequest  = "catchup_request"  // ↑
	FrameSendAck         = "send_ack"         // ↓
	FrameError           = "error"            // ↓
	FrameChatMessage     = "chat_message"     // ↓
	FrameNotification    = "notification"     // ↓ 仅 #8 / #10 / #22 / #33
	FrameUnreadCount     = "unread_count"     // ↓ 可选帧
	FrameCatchupMessages = "catchup_messages" // ↓ payload 仅 messages[]
)

// InboundFrame 是上行 envelope。
type InboundFrame struct {
	FrameType string          `json:"frame_type"`
	Payload   json.RawMessage `json:"payload"`
}

// InboundMessage 是 send_message 的 payload（N26 客户端字段）。
// 客户侧可省略 ConversationID（省略即本人唯一会话，不存在则本帧创建，N42）；
// 销售侧必填且须为本人会话（GC8）。
type InboundMessage struct {
	ConversationID string          `json:"conversation_id"`
	ClientMsgID    string          `json:"client_msg_id"`
	Kind           string          `json:"kind"`
	Payload        json.RawMessage `json:"payload"`
}

// OutboundFrame 是下行 envelope。
type OutboundFrame struct {
	FrameType string `json:"frame_type"`
	Payload   any    `json:"payload"`
}

// OutboundMessage 是 chat_message / catchup_messages 的元素（N26 字段 + conversation_id）。
// 不含 _id：对外以 (conversation_id, seq) 定位。
type OutboundMessage struct {
	ConversationID string    `json:"conversation_id"`
	Seq            uint64    `json:"seq"`
	Kind           string    `json:"kind"`
	Payload        any       `json:"payload"`
	ClientMsgID    string    `json:"client_msg_id"`
	SenderID       string    `json:"sender_id"`
	SentAt         time.Time `json:"sent_at"`
}

// CatchupRequest 是 catchup_request 的 payload（N24 ① 重连与 ② 跳号自愈共用）。
type CatchupRequest struct {
	ConversationID string `json:"conversation_id"`
	LastSeq        uint64 `json:"last_seq"`
}

// ErrorFrame 是 error 帧 payload（与 FE7 错误 envelope 同字段）。
// 被拒的 send_message 与无法处理的 catchup_request 一律经本帧回错，不静默丢弃。
type ErrorFrame struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id"`
}

// SendAck 是 send_ack payload；重复 client_msg_id 回既有消息的 seq（N28）。
type SendAck struct {
	ClientMsgID    string `json:"client_msg_id"`
	ConversationID string `json:"conversation_id"`
	Seq            uint64 `json:"seq"`
}

// NotificationFrame 是 notification payload（仅 #8 / #10 / #22 / #33，N13 / N23）。
// 前三个字段与 inbox 同字段同长度上限；ref_type / ref_id 复用已写入 inbox 的回链字段，
// 不反查业务服务。
type NotificationFrame struct {
	Type    string  `json:"type"`
	Title   string  `json:"title"`
	Body    string  `json:"body"`
	RefType string  `json:"ref_type"`
	RefID   *string `json:"ref_id"`
}

// UnreadCountFrame 是 unread_count payload：本人 inbox 未读总数，与 N25 轮询端点同值。
type UnreadCountFrame struct {
	UnreadCount int64 `json:"unread_count"`
}

// CatchupMessages 是 catchup_messages payload：**仅** messages[]，单批 ≤200。
// hasMore 只作服务端内部闸门，不外泄（客户端按本批条数续拉，N24 / N44）。
type CatchupMessages struct {
	Messages []OutboundMessage `json:"messages"`
}
