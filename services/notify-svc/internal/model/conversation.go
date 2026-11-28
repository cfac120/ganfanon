package model

import (
	"time"
)

// Participant 是会话参与方子文档（N42，三字段）。
// LastReadSeq 只增不退：N36 位点上报以 max(现值, 提交值) 推进，且只能改自己那条。
type Participant struct {
	UserID      string `bson:"user_id"`
	Role        string `bson:"role"`
	LastReadSeq uint64 `bson:"last_read_seq"`
}

// Conversation 是 conversations 集合的一行（N42）。
//
// ID 即 conversation_id：UUIDv4、应用层生成（GC27），REST 与 WS 帧均取此值。
// Participants 定长 2（客户 + 销售），以 customer_id 唯一索引保证一客一会话。
// LastSeq 是 N27 原子取号基准；LastMessage / LastMessageAt 仅为物化缓存——
// N39 / N40 的响应与未读判据始终取实际 messages，缓存不得覆盖真实消息。
// 本集合不设 TTL：消息 180 天清理后会话仍须在列表可见（N17 / N39）。
type Conversation struct {
	ID            string         `bson:"_id"`
	CustomerID    string         `bson:"customer_id"`
	SalesID       string         `bson:"sales_id"`
	Participants  [2]Participant `bson:"participants"`
	LastSeq       uint64         `bson:"last_seq"`
	LastMessage   *string        `bson:"last_message"`
	LastMessageAt *time.Time     `bson:"last_message_at"`
	CreatedAt     time.Time      `bson:"created_at"`
}
