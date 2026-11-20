package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/db"
)

// ErrDeadLetterNotFound 死信行不存在（replay / 详情定位失败）。
var ErrDeadLetterNotFound = errors.New("store: dead letter not found")

// ListDeadLetters 分页查询发布侧死信（OR20 ④：user-svc 仅覆盖 outbox_dead_letter），
// 按归一 created_at（发布侧 original_created_at）DESC, id ASC 稳定排序。
func (s *mysqlStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]DeadLetterRow, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: %w", err)
	}

	var total int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM outbox_dead_letter"), &total); err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: count: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT id, original_id, aggregate_id, event_type, payload, delivery_attempts, trace_context, error_message, original_created_at, moved_at FROM outbox_dead_letter ORDER BY original_created_at DESC, id ASC LIMIT ? OFFSET ?",
		limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*DeadLetterRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, 0, fmt.Errorf("store: list dead letters: scan: %w", err)
	}
	items := make([]DeadLetterRow, 0, len(scanned))
	for _, r := range scanned {
		items = append(items, *r)
	}
	return items, total, nil
}

// GetDeadLetter 按 ID 查发布侧死信行，未命中返回 ErrDeadLetterNotFound。
func (s *mysqlStore) GetDeadLetter(ctx context.Context, id string) (*DeadLetterRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, original_id, aggregate_id, event_type, payload, delivery_attempts, trace_context, error_message, original_created_at, moved_at FROM outbox_dead_letter WHERE id = ?",
		id)
	if err != nil {
		return nil, fmt.Errorf("store: get dead letter: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*DeadLetterRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: get dead letter: scan: %w", err)
	}
	if len(scanned) == 0 {
		return nil, ErrDeadLetterNotFound
	}
	return scanned[0], nil
}
