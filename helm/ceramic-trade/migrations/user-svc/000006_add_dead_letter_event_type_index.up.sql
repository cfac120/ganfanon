-- 000006: outbox_dead_letter 补齐 event_type 索引（OB5 权威源：(moved_at) / (event_type)）。
-- 000003 建表时只建了 idx_moved_at，缺 idx_event_type：管理后台「待人工处理」
-- 按事件类型筛选死信与人工重放（OR20）会走全表扫描。
-- 按 DP3 expand-contract：已上线的 000003 不改，以独立迁移补齐。
ALTER TABLE outbox_dead_letter
    ADD INDEX idx_event_type (event_type);
