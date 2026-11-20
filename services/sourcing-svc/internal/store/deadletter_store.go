package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// ListDeadLetters 双死信 UNION ALL 归一后统一分页（OR20 ④：不得分别取两页再在 service 拼接；
// total 为两表合计）。发布侧 topic / consumer_group 以空串占位（topic 由 service 以注入的
// SourcingTopic 回填）、消费侧 moved_at 为 NULL；归一 created_at DESC, source ASC, id ASC 稳定排序。
func (s *mysqlStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters paginate: %w", err)
	}
	const unionQuery = `SELECT id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, ` +
		`COALESCE(error_message, '') AS error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at ` +
		`FROM outbox_dead_letter UNION ALL ` +
		`SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, ` +
		`COALESCE(error_message, '') AS error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at ` +
		`FROM consumer_dead_letter ORDER BY created_at DESC, source ASC, id ASC LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, unionQuery, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rowPtrs []*deadLetterRow
	if err := db.ScanRows(rows, &rowPtrs); err != nil {
		return nil, 0, err
	}
	items := make([]model.DeadLetterItem, 0, len(rowPtrs))
	for _, r := range rowPtrs {
		items = append(items, *r.toDeadLetterItem())
	}
	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM outbox_dead_letter) + (SELECT COUNT(*) FROM consumer_dead_letter)`), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters count: %w", err)
	}
	return items, total, nil
}

// GetPublishDeadLetter 发布侧死信整行（重放按序先查发布侧，OR20 ④ 双表消歧；未命中 (nil, nil)）。
func (s *mysqlStore) GetPublishDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	row := &publishDeadLetterRow{}
	if err := s.db.QueryRowContext(ctx,
		`SELECT id, original_id, aggregate_id, event_type, payload, delivery_attempts, trace_context, `+
			`COALESCE(error_message, '') AS error_message, original_created_at, moved_at FROM outbox_dead_letter WHERE id = ?`, id).
		Scan(&row.ID, &row.OriginalID, &row.AggregateID, &row.EventType, &row.Payload, &row.DeliveryAttempts, &row.TraceContext, &row.ErrorMessage, &row.OriginalCreated, &row.MovedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get publish dead letter %s: %w", id, err)
	}
	return row.toDeadLetterItem(), nil
}

// GetConsumeDeadLetter 消费侧死信整行（发布侧未命中后查消费侧，OR20 ④；未命中 (nil, nil)）。
func (s *mysqlStore) GetConsumeDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	row := &consumeDeadLetterRow{}
	if err := s.db.QueryRowContext(ctx,
		`SELECT id, event_id, event_type, topic, consumer_group, payload, `+
			`COALESCE(error_message, '') AS error_message, retry_count, trace_context, created_at FROM consumer_dead_letter WHERE id = ?`, id).
		Scan(&row.ID, &row.EventID, &row.EventType, &row.Topic, &row.ConsumerGroup, &row.Payload, &row.ErrorMessage, &row.RetryCount, &row.TraceContext, &row.CreatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get consume dead letter %s: %w", id, err)
	}
	return row.toDeadLetterItem(), nil
}
