package model

import "go.mongodb.org/mongo-driver/v2/bson"

// 集合名（N16 为唯一源）：三套业务集合 + 消费幂等 + 消费死信。
// 过滤器一律以这些常量取集合，不得散落字面量（GC7 / D12）。
const (
	CollMessages           = "messages"
	CollNotifications      = "notifications"
	CollConversations      = "conversations"
	CollProcessedEvents    = "processed_events"
	CollConsumerDeadLetter = "consumer_dead_letter"
)

// TTL 取值（N35 / OB7 ③）：聊天记录与 inbox 各 180 天，消费幂等 7 天。
// 两套 180 天与 7 天分列、不合并；conversations 不设 TTL（N17 / N42）。
const (
	ttl180Days int32 = 15552000
	ttl7Days   int32 = 604800
)

// IndexSpec 是一条索引的键模式（N17）：集合、有序键与方向、唯一性、TTL。
// ExpireAfterSeconds 为 nil 表示非 TTL 索引。
type IndexSpec struct {
	Collection         string
	Keys               bson.D
	Unique             bool
	ExpireAfterSeconds *int32
}

// IndexManifest 返回 N17 规定的 15 条索引，逐项镜像权威源 scripts/init-mongo.js
// 的键模式（含排序方向、unique、expireAfterSeconds）——Go 侧清单与脚本同提交维护。
//
// 启动自检（store.VerifyIndexes）以本清单为基准比对各集合 listIndexes，
// 任一缺失或不一致即启动失败：不得惰性创建、不得带病就绪（N17）。
func IndexManifest() []IndexSpec {
	return []IndexSpec{
		// messages（N26 / N24 增量、N28 幂等、N35 TTL 建在 sent_at）
		{Collection: CollMessages, Keys: bson.D{
			{Key: "conversation_id", Value: int32(1)}, {Key: "seq", Value: int32(1)}}},
		{Collection: CollMessages, Keys: bson.D{
			{Key: "conversation_id", Value: int32(1)}, {Key: "client_msg_id", Value: int32(1)}}, Unique: true},
		{Collection: CollMessages, Keys: bson.D{
			{Key: "sent_at", Value: int32(1)}}, ExpireAfterSeconds: new(ttl180Days)},

		// notifications（N34 未读数 / 游标排序 / 类型筛选、N32 幂等、N35 TTL）
		{Collection: CollNotifications, Keys: bson.D{
			{Key: "user_id", Value: int32(1)}, {Key: "read", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}}},
		{Collection: CollNotifications, Keys: bson.D{
			{Key: "user_id", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}, {Key: "_id", Value: int32(1)}}},
		{Collection: CollNotifications, Keys: bson.D{
			{Key: "user_id", Value: int32(1)}, {Key: "type", Value: int32(1)}, {Key: "created_at", Value: int32(-1)}}},
		{Collection: CollNotifications, Keys: bson.D{
			{Key: "event_id", Value: int32(1)}, {Key: "target_user_id", Value: int32(1)}}, Unique: true},
		{Collection: CollNotifications, Keys: bson.D{
			{Key: "created_at", Value: int32(1)}}, ExpireAfterSeconds: new(ttl180Days)},

		// conversations（N42 一客一会话、N39 按参与者列表；不设 TTL）
		{Collection: CollConversations, Keys: bson.D{
			{Key: "customer_id", Value: int32(1)}}, Unique: true},
		{Collection: CollConversations, Keys: bson.D{
			{Key: "participants.user_id", Value: int32(1)}, {Key: "last_message_at", Value: int32(-1)}}},

		// processed_events（N37 幂等、OB7 ③ TTL 7 天）
		{Collection: CollProcessedEvents, Keys: bson.D{
			{Key: "event_id", Value: int32(1)}}, Unique: true},
		{Collection: CollProcessedEvents, Keys: bson.D{
			{Key: "processed_at", Value: int32(1)}}, ExpireAfterSeconds: new(ttl7Days)},

		// consumer_dead_letter（OB7 重投幂等、§9.5 游标排序与消费组筛选）
		{Collection: CollConsumerDeadLetter, Keys: bson.D{
			{Key: "event_id", Value: int32(1)}}, Unique: true},
		{Collection: CollConsumerDeadLetter, Keys: bson.D{
			{Key: "created_at", Value: int32(1)}}},
		{Collection: CollConsumerDeadLetter, Keys: bson.D{
			{Key: "consumer_group", Value: int32(1)}, {Key: "created_at", Value: int32(1)}}},
	}
}
