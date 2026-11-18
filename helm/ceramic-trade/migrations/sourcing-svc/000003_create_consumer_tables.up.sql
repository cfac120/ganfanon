-- 消费端两张框架表：processed_events（幂等去重）+ consumer_dead_letter（重试耗尽死信）
-- 本服务消费 order-events（order.confirmed / order.cancelled，组 sourcing-svc-order）与
-- user-events（user.supplier.changed / user.supplier_tag.changed，组 sourcing-svc-user）
-- 的消费闭环（OB7 / GC16 / S2 / S5 / S17 / S22）。
-- DDL 与 pkg/outbox 的 ProcessedEventsTableDDL / ConsumerDeadLetterTableDDL 常量逐字一致
-- （OB7 权威，禁手抄改写）；event_id = Outbox 行 id 或直接发布方 UUID（GC18）。

CREATE TABLE processed_events (
	event_id VARCHAR(255) NOT NULL PRIMARY KEY COMMENT 'Kafka event ID',
	event_type VARCHAR(128) NOT NULL COMMENT 'dot.case 格式',
	processed_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
	INDEX idx_processed_at (processed_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE consumer_dead_letter (
	id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成',
	event_id VARCHAR(255) NOT NULL COMMENT 'Kafka 消息 event ID',
	event_type VARCHAR(128) NOT NULL COMMENT '消费时 Kafka header 中的 event_type',
	topic VARCHAR(128) NOT NULL,
	consumer_group VARCHAR(128) NOT NULL,
	payload JSON DEFAULT NULL COMMENT '完整消息体',
	error_message TEXT DEFAULT NULL COMMENT '最后一次错误信息',
	trace_context JSON DEFAULT NULL COMMENT 'W3C trace context JSON',
	retry_count INT NOT NULL DEFAULT 0 COMMENT '死信时的重试次数',
	created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
	INDEX idx_created_at (created_at),
	INDEX idx_consumer_group_created (consumer_group, created_at),
	UNIQUE INDEX idx_event_id (event_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
