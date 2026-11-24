package store

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// 卡单分支谓词（EV8：① PENDING 48h 起点 created_at——不是 prepared_at，覆盖
// prepared_at NULL / 非 NULL 两类残留；④ SHIPPED 30d 起点 shipped_at）。
const stuckPendingBranch = `SELECT id AS order_id, order_no, status, created_at, created_at AS stuck_since FROM orders WHERE status = 'PENDING' AND created_at < NOW(3) - INTERVAL 48 HOUR`
const stuckShippedBranch = `SELECT id, order_no, status, created_at, shipped_at FROM orders WHERE status = 'SHIPPED' AND shipped_at < NOW(3) - INTERVAL 30 DAY`

// ListStuckOrders worker 四档扫描（EV8 / GC28 ②）：PENDING 48h / SOURCING
// 报价窗口+24h（起点 sourcing_at）/ SOURCING_REVIEW 24h（起点 sourcing_review_at）/
// SHIPPED 30d；stuck_since 按分支原样返回，Gauge 计数与自动取消分派在 worker。
func (s *mysqlStore) ListStuckOrders(ctx context.Context, quoteWindow time.Duration) ([]model.StuckOrder, error) {
	hours := int(quoteWindow.Hours()) + 24
	q := stuckPendingBranch +
		` UNION ALL SELECT id, order_no, status, created_at, sourcing_at FROM orders WHERE status = 'SOURCING' AND sourcing_at < NOW(3) - INTERVAL ? HOUR` +
		` UNION ALL SELECT id, order_no, status, created_at, sourcing_review_at FROM orders WHERE status = 'SOURCING_REVIEW' AND sourcing_review_at < NOW(3) - INTERVAL 24 HOUR` +
		` UNION ALL ` + stuckShippedBranch +
		` ORDER BY stuck_since DESC, order_id ASC`
	rows, err := s.db.QueryContext(ctx, q, hours)
	if err != nil {
		return nil, fmt.Errorf("store: list stuck: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*stuckRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: list stuck scan: %w", err)
	}
	items := make([]model.StuckOrder, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	return items, nil
}

// ListStuckOrdersPaged OR20 ③ 运维列表：只含 PENDING / SHIPPED 两分支，
// 合并 stuck_since DESC, order_id ASC 稳定排序 + GC23 分页。
func (s *mysqlStore) ListStuckOrdersPaged(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: stuck paged: %w", err)
	}
	union := stuckPendingBranch + ` UNION ALL ` + stuckShippedBranch
	rows, err := s.db.QueryContext(ctx, union+` ORDER BY stuck_since DESC, order_id ASC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: stuck paged: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*stuckRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, 0, fmt.Errorf("store: stuck paged scan: %w", err)
	}
	items := make([]model.StuckOrder, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+union+`) AS stuck`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: stuck paged count: %w", err)
	}
	return items, total, nil
}

// ListSagaOps OR20 ① Saga 补偿列表：JOIN orders 取 order_no（同库 JOIN，GC20 允许），
// updated_at DESC, id ASC；status 筛选可选（AD75 / OR13 人工列表 FAILED）。
func (s *mysqlStore) ListSagaOps(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: saga ops: %w", err)
	}
	where := ""
	var args []any
	if status != "" {
		where = ` WHERE s.status = ?`
		args = append(args, status)
	}
	const base = `SELECT s.id, o.order_no, s.action, s.payment_biz_no, s.reason, s.attempts, s.status, s.updated_at FROM saga_compensations s JOIN orders o ON o.id = s.order_id`
	queryArgs := make([]any, 0, len(args)+2)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, limit, offset)
	rows, err := s.db.QueryContext(ctx, base+where+` ORDER BY s.updated_at DESC, s.id ASC LIMIT ? OFFSET ?`,
		queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: saga ops: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*sagaOpsRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, 0, fmt.Errorf("store: saga ops scan: %w", err)
	}
	items := make([]model.SagaOpsItem, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM saga_compensations s`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: saga ops count: %w", err)
	}
	return items, total, nil
}

// ListReopenExhausted OR20 ② / PAY17：payment_count 只计已受理行
// （COUNT(payment_no) 忽略 NULL），HAVING ≥5；order_id ASC, payment_type ASC。
func (s *mysqlStore) ListReopenExhausted(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: reopen exhausted: %w", err)
	}
	const group = `SELECT o.id, p.payment_type FROM orders o JOIN order_payments p ON p.order_id = o.id WHERE p.payment_no IS NOT NULL GROUP BY o.id, o.order_no, p.payment_type HAVING COUNT(p.payment_no) >= 5`
	const q = `SELECT o.id AS order_id, o.order_no, p.payment_type, COUNT(p.payment_no) AS payment_count FROM orders o JOIN order_payments p ON p.order_id = o.id WHERE p.payment_no IS NOT NULL GROUP BY o.id, o.order_no, p.payment_type HAVING COUNT(p.payment_no) >= 5 ORDER BY o.id ASC, p.payment_type ASC LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, q, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: reopen exhausted: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*reopenRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, 0, fmt.Errorf("store: reopen exhausted scan: %w", err)
	}
	items := make([]model.ReopenExhaustedItem, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+group+`) AS exhausted`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: reopen exhausted count: %w", err)
	}
	return items, total, nil
}

// deadLetterUnion 双死信归一（OR20 ④）：发布侧 event_id=original_id、
// created_at=original_created_at、moved_at 专有、topic 空串由 service 以注入的
// KAFKA_TOPIC_ORDER 回填（store 不持有 topic）；消费侧 delivery_attempts 承载
// retry_count、moved_at NULL（响应空串）。replayable 恒 true（order-svc 消费死信
// 均为已注册事件类型；硬性不可重放判定在 service）。
const deadLetterUnion = `SELECT id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter` +
	` UNION ALL SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at FROM consumer_dead_letter`

const publishDeadLetterSelect = `SELECT id, aggregate_id, 'publish' AS source, original_id AS event_id, event_type, '' AS topic, '' AS consumer_group, payload, error_message, delivery_attempts, trace_context, original_created_at AS created_at, moved_at FROM outbox_dead_letter`
const consumeDeadLetterSelect = `SELECT id, 'consume' AS source, event_id, event_type, topic, consumer_group, payload, error_message, retry_count AS delivery_attempts, trace_context, created_at, NULL AS moved_at FROM consumer_dead_letter`

// ListDeadLetters 双死信合并列表：归一 created_at DESC, source ASC, id ASC + GC23 分页。
func (s *mysqlStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: dead letters: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, deadLetterUnion+` ORDER BY created_at DESC, source ASC, id ASC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: dead letters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*deadLetterRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, 0, fmt.Errorf("store: dead letters scan: %w", err)
	}
	items := make([]model.DeadLetterItem, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT id FROM outbox_dead_letter UNION ALL SELECT id FROM consumer_dead_letter) AS dl`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: dead letters count: %w", err)
	}
	return items, total, nil
}

func (s *mysqlStore) GetPublishDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	return scanDeadLetter(ctx, s.db, publishDeadLetterSelect+` WHERE id = ?`, id)
}

func (s *mysqlStore) GetConsumeDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	return scanDeadLetter(ctx, s.db, consumeDeadLetterSelect+` WHERE id = ?`, id)
}

func scanDeadLetter(ctx context.Context, q querier, query string, args ...any) (*model.DeadLetterItem, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: dead letter: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*deadLetterRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: dead letter scan: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	item := list[0].toModel()
	return &item, nil
}
