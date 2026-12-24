-- outbox 认领前序检查覆盖索引：
-- claim 按 (aggregate_id, published_at IS NULL, created_at, id) 检查同一聚合的
-- 未发布前序行；覆盖索引避免误扫 idx_poll_retry 的全部待发布区间并持有无关聚合锁。
ALTER TABLE outbox
	ADD INDEX idx_aggregate_pending (aggregate_id, published_at, created_at, id);
