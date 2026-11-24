// Package event 持有 order-svc 的 Outbox 事件常量与事务内插入入口。
// 不得 import internal/order / internal/fulfillment（避免与消费 handler 成环，计划组件④）；
// payload DTO 在 internal/model（纯领域），EventTypeMap 与 Worker 在组件⑤落地。
package event

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/google/uuid"
)

// 11 类 Outbox 事件 PascalCase 常量（OB4 权威映射的表内侧；dot.case 映射在组件⑤
// EventTypeMap，漏配不得被 fallback 掩盖）。全部经 order-events 发布、不直发。
const (
	TypeOrderConfirmed         = "OrderConfirmed"         // order.confirmed（仅 sourcing 消费）
	TypeOrderCompleted         = "OrderCompleted"         // order.completed（#19 唯一载体 + 行为发券）
	TypeOrderCancelled         = "OrderCancelled"         // order.cancelled（仅 sourcing 消费）
	TypeOrderCancelledNotified = "OrderCancelledNotified" // order.cancelled.notified（#30 单一投递）
	TypeOrderQcRecorded        = "OrderQcRecorded"        // order.qc.recorded（#13）
	TypeOrderDepositPaid       = "OrderDepositPaid"       // order.deposit.paid（#4）
	TypeContractSigned         = "ContractSigned"         // contract.signed（#6）
	TypeOrderProductionStarted = "OrderProductionStarted" // order.production.started（#11）
	TypeOrderProgressUpdated   = "OrderProgressUpdated"   // order.progress.updated（#12）
	TypeOrderBlGenerated       = "OrderBlGenerated"       // order.bl.generated（#16）
	TypeOrderShipped           = "OrderShipped"           // order.shipped（#17）
)

// InsertTx 在调用方事务内写一条 Outbox 记录（ST11 ⑦：业务写与事件同事务，
// 禁先发事件后落库）。预生成 UUID 令 OutboxRecord.ID == payload 顶层 event_id
// （GC18 / §2.2 全项目唯一口径）；AggregateID 恒为 order_id（OB3 聚合级前序认领护栏）；
// trace_context 由 outbox.InsertRecord 自动从 ctx 提取（OB2 / W3C）。
func InsertTx(ctx context.Context, tx *sql.Tx, aggregateID, pascalType string, payload any) error {
	id := uuid.NewString()
	final, err := marshalPayloadWithEventID(payload, id)
	if err != nil {
		return fmt.Errorf("event: marshal payload: %w", err)
	}
	return outbox.InsertRecord(ctx, tx, "outbox", &outbox.OutboxRecord{
		ID:          id,
		AggregateID: aggregateID,
		EventType:   pascalType,
		Payload:     final,
	})
}

// marshalPayloadWithEventID 单次序列化注入 event_id（GR103）：结构体指针带
// EventID string 字段时预置后一次 json.Marshal（11 类出站 DTO 均满足）；
// map / 其他形态回退「marshal → 注入 → remarshal」路径，保持 event_id 单点。
func marshalPayloadWithEventID(payload any, id string) ([]byte, error) {
	if v := reflect.ValueOf(payload); v.Kind() == reflect.Pointer && v.Elem().Kind() == reflect.Struct {
		if f := v.Elem().FieldByName("EventID"); f.IsValid() && f.CanSet() && f.Kind() == reflect.String {
			f.SetString(id)
			return json.Marshal(payload)
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("payload must be a JSON object: %w", err)
	}
	if m == nil {
		return nil, errors.New("payload must be a non-nil JSON object")
	}
	m["event_id"] = id
	return json.Marshal(m)
}
