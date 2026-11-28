// Package model 是 notify-svc 的纯领域词汇层（GC25）：只依赖 mongo-driver 的 bson
// 与标准库，不含持久化、编排或入站适配逻辑。BSON 键名逐个等于需求字段名
// （N26 messages / N32 notifications / N42 conversations / N37 消费幂等与死信）。
package model

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// 消息种类（N29）：仅影响客户端渲染，服务端不做业务解析。
const (
	KindText        = "text"
	KindProductList = "product_list"
)

// Message 是 messages 集合的一行（N26，7 字段 + _id）。
//
// Payload 入站经 json.Unmarshal（不启用 UseNumber，整数量以 float64 承载）落为
// BSON 子文档 / 字符串；出站 json.Marshal 还原。生产解码须开启
// options.BSONOptions{DefaultDocumentM: true}，否则 any 会落为 bson.D、
// json.Marshal 输出 [{Key,Value}] 数组而破坏 N44 帧形状。
//
// Seq 由服务端 FindOneAndUpdate 原子分配（N27），契约是「单调递增、允许空洞」：
// 取号后落库失败不回收序号，客户端按 N24 的缺口等待上限放行。
type Message struct {
	ID             bson.ObjectID `bson:"_id,omitempty"`
	ConversationID string        `bson:"conversation_id"`
	Seq            uint64        `bson:"seq"`
	Kind           string        `bson:"kind"`
	Payload        any           `bson:"payload"`
	ClientMsgID    string        `bson:"client_msg_id"`
	SenderID       string        `bson:"sender_id"`
	SentAt         time.Time     `bson:"sent_at"`
}
