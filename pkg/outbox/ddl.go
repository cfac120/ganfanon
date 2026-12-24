package outbox

// OutboxTableDDL 是发布端 outbox 表 DDL 的终态结构：各服务 create 迁移
// 与该服务的 000004_add_outbox_aggregate_pending_index 增量迁移组合后与
// 本常量（及 helm 迁移终态）一致；services/*/migrations 的 .up.sql 为对照源。
const OutboxTableDDL = `CREATE TABLE outbox (
	id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层生成',
	aggregate_id VARCHAR(36) NOT NULL COMMENT '聚合根 ID（业务实体主键）',
	event_type VARCHAR(128) NOT NULL COMMENT 'PascalCase 事件名',
	payload JSON NOT NULL COMMENT '事件体',
	delivery_attempts INT NOT NULL DEFAULT 0 COMMENT '已投递次数',
	trace_context JSON DEFAULT NULL COMMENT 'W3C trace context JSON',
	created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
	published_at DATETIME(3) DEFAULT NULL COMMENT 'NULL=待投递',
	next_retry_at DATETIME(3) DEFAULT NULL COMMENT '下次重试时间',
	INDEX idx_poll_pending (published_at, created_at),
	INDEX idx_poll_retry (published_at, next_retry_at),
	INDEX idx_aggregate_id (aggregate_id),
	INDEX idx_aggregate_pending (aggregate_id, published_at, created_at, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;`

// DeadLetterTableDDL 是发布端死信表 DDL（重试耗尽移入，original_id 唯一）。
const DeadLetterTableDDL = `CREATE TABLE outbox_dead_letter (
	id VARCHAR(36) NOT NULL PRIMARY KEY COMMENT 'UUID，应用层 google/uuid 生成',
	original_id VARCHAR(36) NOT NULL COMMENT '原 outbox 行 ID',
	UNIQUE INDEX idx_original_id (original_id),
	aggregate_id VARCHAR(36) NOT NULL,
	event_type VARCHAR(128) NOT NULL,
	payload JSON NOT NULL COMMENT '事件体',
	delivery_attempts INT NOT NULL COMMENT '死信时的投递次数',
	trace_context JSON DEFAULT NULL COMMENT 'W3C trace context JSON',
	error_message TEXT DEFAULT NULL COMMENT '最后一次错误信息',
	original_created_at DATETIME(3) NOT NULL COMMENT '原始 outbox 记录创建时间',
	moved_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '移入死信时间',
	INDEX idx_moved_at (moved_at),
	INDEX idx_event_type (event_type)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;`

// ProcessedEventsTableDDL 是消费端幂等去重表 DDL（event_id 主键去重）。
const ProcessedEventsTableDDL = `CREATE TABLE processed_events (
	event_id VARCHAR(255) NOT NULL PRIMARY KEY COMMENT 'Kafka event ID',
	event_type VARCHAR(128) NOT NULL COMMENT 'dot.case 格式',
	processed_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
	INDEX idx_processed_at (processed_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;`

// ConsumerDeadLetterTableDDL 消费端死信表，重试耗尽后写入。
// 独立于 processed_events，避免宽字段拖慢幂等去重点查询。
const ConsumerDeadLetterTableDDL = `CREATE TABLE consumer_dead_letter (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;`
