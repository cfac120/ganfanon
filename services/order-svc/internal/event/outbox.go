package event

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
)

// EventTypeMap OB4 权威映射的 11 项精确清单（PascalCase 表内 → dot.case Kafka）。
// 漏配不得被 DefaultSerializer 的 PascalCase fallback 掩盖——序列化测试逐项断言。
var EventTypeMap = map[string]string{
	TypeOrderConfirmed:         "order.confirmed",
	TypeOrderCompleted:         "order.completed",
	TypeOrderCancelled:         "order.cancelled",
	TypeOrderCancelledNotified: "order.cancelled.notified",
	TypeOrderQcRecorded:        "order.qc.recorded",
	TypeOrderDepositPaid:       "order.deposit.paid",
	TypeContractSigned:         "contract.signed",
	TypeOrderProductionStarted: "order.production.started",
	TypeOrderProgressUpdated:   "order.progress.updated",
	TypeOrderBlGenerated:       "order.bl.generated",
	TypeOrderShipped:           "order.shipped",
}

// NewOutboxWorker 构造 order-events 发布 worker（OB1 / EV6：不直发、不套 leader，
// 多副本靠 OB3 原子认领；topic 经 KAFKA_TOPIC_ORDER 注入不得硬编码；
// OB10 producer 参数与 trace 注入由 pkg/outbox 默认保证）。
func NewOutboxWorker(db *sql.DB, topic string, brokers []string, poll time.Duration, batch int) (*outbox.Worker, error) {
	cfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(brokers...),
		outbox.WithPollInterval(poll),
		outbox.WithBatchSize(batch),
	)
	if err != nil {
		return nil, fmt.Errorf("event: outbox worker config: %w", err)
	}
	w, err := outbox.NewWorker(db, outbox.NewDefaultSerializer(topic, EventTypeMap), *cfg)
	if err != nil {
		return nil, fmt.Errorf("event: outbox worker: %w", err)
	}
	return w, nil
}
