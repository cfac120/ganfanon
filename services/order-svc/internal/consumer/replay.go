package consumer

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// ReplayRouter 消费侧死信重放路由（OR20④：以原 event_id 重跑注册 handler；
// 组件⑨注入 Deps.ReplayConsumeHandler）。event_type 为消费死信记录的 dot.case。
type ReplayRouter struct {
	PE       processRunner
	Sourcing SourcingHandlers
	Payment  PaymentHandler
	// SourcingTopic / PaymentTopic 注入 topic（死信重放 ProcessParams 用）。
	SourcingTopic string
	PaymentTopic  string
}

// Replay 按 event_type 分派重跑（pe.Process 以原 event_id 幂等：已成功处理过
// 的事件 IsProcessed 命中直接返回，不重复副作用）。
func (r *ReplayRouter) Replay(ctx context.Context, eventType, eventID string, payload []byte) error {
	var runTx func(context.Context, *sql.Tx) error
	var topic, group string
	switch eventType {
	case "sourcing.review.started", "sourcing.supplier.selected":
		topic, group = r.SourcingTopic, GroupSourcing
		runTx = func(ctx context.Context, tx *sql.Tx) error {
			return dispatchSourcing(ctx, tx, eventType, payload, r.Sourcing)
		}
	case "payment.succeeded", "payment.closed", "payment.refunded":
		topic, group = r.PaymentTopic, GroupPayment
		runTx = func(ctx context.Context, _ *sql.Tx) error {
			var ev model.PaymentEvent
			if err := json.Unmarshal(payload, &ev); err != nil {
				return fmt.Errorf("consumer: replay decode %s: %w", eventType, err)
			}
			return r.Payment(ctx, ev, eventType)
		}
	default:
		return fmt.Errorf("consumer: replay unknown event type %q", eventType)
	}
	var deadLetterErr error
	err := r.PE.Process(ctx, outbox.ProcessParams{
		EventID: eventID, EventType: eventType, Topic: topic, ConsumerGroup: group,
		Payload: payload, RunTx: runTx,
		OnDeadLetter: func(err error) { deadLetterErr = err },
	})
	if err != nil {
		return err
	}
	if deadLetterErr != nil {
		return fmt.Errorf("consumer: replay retries exhausted: %w", deadLetterErr)
	}
	return nil
}
