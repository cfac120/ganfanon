package model

import (
	"encoding/json"
	"time"
)

// 死信来源（OR20 ④ 双表消歧：发布侧 outbox_dead_letter / 消费侧 consumer_dead_letter）。
const (
	SourcePublish = "publish"
	SourceConsume = "consume"
)

// DeadLetterItem 双死信归一列表行（字段清单以 OR20 ④ 为唯一权威源）。
//   - EventID：发布侧 = original_id（原 outbox 行 id）；消费侧 = 死信行 event_id 原值；
//   - Topic：消费侧取行值；发布侧由 service 以注入的 SourcingTopic 回填（本模型置空）；
//   - ConsumerGroup：发布侧为空串；
//   - DeliveryAttempts：发布侧 = 投递尝试次数；消费侧承载 OB7 retry_count；
//   - CreatedAt：发布侧 = original_created_at；消费侧 = 死信落库时刻；
//   - MovedAt：发布侧专有（消费侧 nil → 渲染空串）；
//   - Replayable：发布侧恒 true；本服务消费侧无 N20 类降级条件、恒 true；
//   - AggregateID：不在 OR20 ④ 响应字段清单内，仅承载发布侧重放重插 outbox 所需的聚合 ID
//     （handler 视图不渲染）。
type DeadLetterItem struct {
	ID               string
	Source           string
	EventID          string
	EventType        string
	Topic            string
	ConsumerGroup    string
	Payload          json.RawMessage
	ErrorMessage     string
	DeliveryAttempts int
	TraceContext     json.RawMessage
	CreatedAt        time.Time
	MovedAt          *time.Time
	Replayable       bool
	AggregateID      string
}

// ReplayResult 死信人工重放响应（OR20 ④：{replayed: true, id, source}，重复重放同结果）。
type ReplayResult struct {
	Replayed bool   `json:"replayed"`
	ID       string `json:"id"`
	Source   string `json:"source"`
}
