-- outbox / outbox_dead_letter
-- 逐字复制 pkg/outbox/ddl.go 的 OutboxTableDDL / DeadLetterTableDDL 常量。
-- 列与索引（next_retry_at、idx_poll_pending、idx_poll_retry）与 Worker poll 逻辑
-- 严格对齐，勿自行增删列。
-- outbox_dead_letter 索引为 OB5 权威源 (moved_at) / (event_type)：管理后台
-- 「待人工处理」按事件类型筛选死信与人工重放（OR20）走 idx_event_type。

CREATE TABLE outbox (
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
	INDEX idx_aggregate_id (aggregate_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE outbox_dead_letter (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 每日供应商全量快照执行记录：run_date 主键保证跨副本 / 崩溃恢复后每日至多成功一次；
-- 与全量 outbox 写入同一事务，插入成功才发布，事务回滚则当日后续 tick 可安全重试。
CREATE TABLE supplier_snapshot_runs (
	run_date DATE NOT NULL PRIMARY KEY COMMENT 'Asia/Shanghai 自然日',
	created_at DATETIME(3) NOT NULL COMMENT '应用侧完成时刻（GC56 ③）'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
