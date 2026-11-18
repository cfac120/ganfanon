package service

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/outbox"
)

// NewOutboxWorker 组装发布端 Worker（OB3）：EventTypeMap 精确映射五类事件
// （PascalCase → dot.case，不依赖 serializer 对漏配事件的 fallback）；
// 聚合前序认领护栏、W3C 头注入、重试与清理全部复用 pkg/outbox 框架。
// 参数由组件⑨经 config 注入（OUTBOX_POLL_INTERVAL / OUTBOX_BATCH_SIZE / KAFKA_BROKERS /
// KAFKA_TOPIC_SOURCING），禁止硬编码。
func NewOutboxWorker(db *sql.DB, topic string, brokers []string, poll time.Duration, batch int) (*outbox.Worker, error) {
	serializer := outbox.NewDefaultSerializer(topic, EventTypeMap)
	cfg, err := outbox.NewWorkerConfig(
		outbox.WithKafkaBrokers(brokers...),
		outbox.WithPollInterval(poll),
		outbox.WithBatchSize(batch),
		outbox.WithKafkaVersion("4.2.0"),
	)
	if err != nil {
		return nil, fmt.Errorf("service: outbox worker config: %w", err)
	}
	return outbox.NewWorker(db, serializer, *cfg)
}
