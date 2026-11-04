package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/go-sql-driver/mysql"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

const (
	templateCols   = "id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at"
	instanceCols   = "id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date"
	usageCols      = "id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at"
	deadLetterCols = "id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at"
)

// expiringWindow 是 #25 到期提醒的提前量（PR10 默认 3 天）。
const expiringWindow = 72 * time.Hour

type mysqlStore struct {
	db *sql.DB
}

// isDuplicateKeyError 检测 MySQL 1062（ER_DUP_ENTRY）重复键错误。
// 判据与 pkg/outbox/worker.go 同源（该 helper 未导出，本包自持一份）。
func isDuplicateKeyError(err error) bool {
	if mysqlErr, ok := errors.AsType[*mysql.MySQLError](err); ok {
		return mysqlErr.Number == 1062
	}
	msg := err.Error()
	return strings.Contains(msg, "Duplicate") ||
		strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key")
}

// --- 模板 ---

func (s *mysqlStore) CreateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error {
	_, err := db.InsertRow(ctx, tx, "coupon_templates", &t)
	if err != nil && isDuplicateKeyError(err) {
		return ErrNameExists
	}
	return err
}

func (s *mysqlStore) UpdateTemplateTx(ctx context.Context, tx *sql.Tx, t model.CouponTemplate) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE coupon_templates SET name = ?, discount_rate = ?, category_scope = ?, pattern = ?, min_order_qty = ?, customer_scope = ?, region_scope = ?, valid_from = ?, valid_to = ?, quota = ?, schedule_type = ?, schedule_at = ?, trigger_type = ?, target_scope = ?, enabled = ? WHERE id = ?`,
		t.Name, t.DiscountRate, t.CategoryScope, t.Pattern, t.MinOrderQty, t.CustomerScope, t.RegionScope,
		t.ValidFrom, t.ValidTo, t.Quota, t.ScheduleType, t.ScheduleAt, t.TriggerType, t.TargetScope, t.Enabled, t.ID)
	// 与创建路径同款：uk_name 冲突（改名为已存在/已软删的模板名）不得穿透成 500（PR12 / §九 ⑧①）。
	if err != nil && isDuplicateKeyError(err) {
		return ErrNameExists
	}
	if err != nil {
		return fmt.Errorf("coupon store: update template: %w", err)
	}
	return nil
}

func (s *mysqlStore) GetTemplate(ctx context.Context, id string) (*model.CouponTemplate, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+templateCols+" FROM coupon_templates WHERE id = ?", id)
	if err != nil {
		return nil, fmt.Errorf("coupon store: get template: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponTemplate
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan template: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) ListTemplates(ctx context.Context, onlyEnabled bool, page, pageSize int) ([]model.CouponTemplate, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	where := ""
	if onlyEnabled {
		where = " WHERE enabled = 1"
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM coupon_templates"+where).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("coupon store: count templates: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+templateCols+" FROM coupon_templates"+where+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("coupon store: list templates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponTemplate
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, 0, fmt.Errorf("coupon store: scan templates: %w", err)
	}
	return derefAll(out), total, nil
}

func (s *mysqlStore) ListOrderTriggeredTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+templateCols+" FROM coupon_templates WHERE enabled = 1 AND trigger_type = 'order_completed'")
	if err != nil {
		return nil, fmt.Errorf("coupon store: list order triggered: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponTemplate
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan order triggered: %w", err)
	}
	return derefAll(out), nil
}

func (s *mysqlStore) ListSchedulableTemplates(ctx context.Context) ([]model.CouponTemplate, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+templateCols+" FROM coupon_templates WHERE enabled = 1 AND schedule_type <> 'none'")
	if err != nil {
		return nil, fmt.Errorf("coupon store: list schedulable: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponTemplate
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan schedulable: %w", err)
	}
	return derefAll(out), nil
}

// --- 发放 ---

func (s *mysqlStore) CountInstancesForUpdateTx(ctx context.Context, tx *sql.Tx, templateID string) (int64, error) {
	// 所有带配额发放先竞争同一模板行；直接对聚合结果 FOR UPDATE 会让并发 INSERT
	// 持有不同间隙锁并产生 1213 死锁。固定串行点后，COUNT 不再需要间隙锁。
	var id string
	if err := tx.QueryRowContext(ctx,
		"SELECT id FROM coupon_templates WHERE id = ? FOR UPDATE", templateID).Scan(&id); err != nil {
		return 0, fmt.Errorf("coupon store: lock template for quota: %w", err)
	}
	var n int64
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM coupon_instances WHERE template_id = ?", templateID).Scan(&n); err != nil {
		return 0, fmt.Errorf("coupon store: count instances for update: %w", err)
	}
	return n, nil
}

func (s *mysqlStore) ListIssuedCustomerIDsTx(ctx context.Context, tx *sql.Tx, templateID, scheduleDate string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT customer_id FROM coupon_instances WHERE template_id = ? AND schedule_date = ?", templateID, scheduleDate)
	if err != nil {
		return nil, fmt.Errorf("coupon store: list issued customers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	issued := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("coupon store: scan issued customer: %w", err)
		}
		issued[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("coupon store: iterate issued customers: %w", err)
	}
	return issued, nil
}

func (s *mysqlStore) InsertInstanceTx(ctx context.Context, tx *sql.Tx, i model.CouponInstance) error {
	_, err := db.InsertRow(ctx, tx, "coupon_instances", &i)
	if err != nil && isDuplicateKeyError(err) {
		return ErrDuplicateIssue
	}
	return err
}

func (s *mysqlStore) GetInstance(ctx context.Context, id string) (*model.CouponInstance, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+instanceCols+" FROM coupon_instances WHERE id = ?", id)
	if err != nil {
		return nil, fmt.Errorf("coupon store: get instance: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponInstance
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan instance: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) ListAvailable(ctx context.Context, customerID string) ([]model.CouponInstance, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+instanceCols+" FROM coupon_instances WHERE customer_id = ? AND status = 'unused' AND NOW() BETWEEN valid_from AND expires_at ORDER BY expires_at ASC",
		customerID)
	if err != nil {
		return nil, fmt.Errorf("coupon store: list available: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponInstance
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan available: %w", err)
	}
	return derefAll(out), nil
}

// --- 核销 / 回滚 ---

func (s *mysqlStore) MarkUsedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE coupon_instances SET status = 'used', used_at = ? WHERE id = ? AND status = 'unused' AND valid_from <= ? AND expires_at >= ?",
		now, id, now, now)
	if err != nil {
		return false, fmt.Errorf("coupon store: mark used: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("coupon store: mark used rows: %w", err)
	}
	return n > 0, nil
}

func (s *mysqlStore) InsertUsageTx(ctx context.Context, tx *sql.Tx, u model.CouponUsage) error {
	_, err := db.InsertRow(ctx, tx, "coupon_usages", &u)
	if err != nil && isDuplicateKeyError(err) {
		return ErrDuplicateRedeem
	}
	return err
}

func (s *mysqlStore) GetUsageByIdempotencyKey(ctx context.Context, orderID string) (*model.CouponUsage, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+usageCols+" FROM coupon_usages WHERE idempotency_key = ?", orderID)
	if err != nil {
		return nil, fmt.Errorf("coupon store: get usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponUsage
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan usage: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) DeleteUsageTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.CouponUsage, error) {
	// 锁定后删：并发重复回滚只有实际删除当前行的一方可恢复实例（PR19）。
	rows, err := tx.QueryContext(ctx,
		"SELECT "+usageCols+" FROM coupon_usages WHERE idempotency_key = ? FOR UPDATE", orderID)
	if err != nil {
		return nil, fmt.Errorf("coupon store: get usage for delete: %w", err)
	}
	var out []*model.CouponUsage
	if err := db.ScanRows(rows, &out); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("coupon store: scan usage for delete: %w", err)
	}
	_ = rows.Close()
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM coupon_usages WHERE id = ?", out[0].ID)
	if err != nil {
		return nil, fmt.Errorf("coupon store: delete usage: %w", err)
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("coupon store: delete usage rows: %w", err)
	}
	if deleted == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) RestoreInstanceTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	// expires_at 仍在未来 → 清 expiry_notified_at（PR19：让 #25 在后续窗口重新提醒），
	// 已过期则保留通知记录（不会再有提醒窗口）。
	_, err := tx.ExecContext(ctx,
		"UPDATE coupon_instances SET status = 'unused', used_at = NULL, expiry_notified_at = IF(expires_at > ?, NULL, expiry_notified_at) WHERE id = ?",
		now, id)
	if err != nil {
		return fmt.Errorf("coupon store: restore instance: %w", err)
	}
	return nil
}

// --- 定时扫描（PR10） ---

func (s *mysqlStore) ListExpiringInstances(ctx context.Context, windowStart, after time.Time, afterID string, limit int) ([]model.CouponInstance, error) {
	query := "SELECT " + instanceCols + " FROM coupon_instances WHERE status = 'unused' AND expires_at >= ? AND expires_at <= ? AND expiry_notified_at IS NULL"
	args := []any{windowStart, windowStart.Add(expiringWindow)}
	if afterID != "" {
		query += " AND (expires_at > ? OR (expires_at = ? AND id > ?))"
		args = append(args, after, after, afterID)
	}
	query += " ORDER BY expires_at ASC, id ASC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("coupon store: list expiring: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponInstance
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("coupon store: scan expiring: %w", err)
	}
	return derefAll(out), nil
}

func (s *mysqlStore) SetExpiryEventIDTx(ctx context.Context, tx *sql.Tx, id, eventID string) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE coupon_instances SET expiry_event_id = ? WHERE id = ?", eventID, id); err != nil {
		return fmt.Errorf("coupon store: set expiry event id: %w", err)
	}
	return nil
}

func (s *mysqlStore) MarkExpiryNotifiedTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE coupon_instances SET expiry_notified_at = ? WHERE id = ?", now, id); err != nil {
		return fmt.Errorf("coupon store: mark expiry notified: %w", err)
	}
	return nil
}

func (s *mysqlStore) FlipExpired(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		"UPDATE coupon_instances SET status = 'expired' WHERE status = 'unused' AND expires_at < NOW()")
	if err != nil {
		return 0, fmt.Errorf("coupon store: flip expired: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("coupon store: flip expired rows: %w", err)
	}
	return n, nil
}

// --- 统计（§9.2） ---

func (s *mysqlStore) IssueStats(ctx context.Context, templateID *string, from, to *time.Time, page, pageSize int) ([]IssueStatRow, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	where, args := statsWhere(templateID, from, to)

	var total int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(DISTINCT template_id) FROM coupon_instances"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("coupon store: count issue stats: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT template_id, COUNT(*) AS issued_count, SUM(status = 'used') AS used_count, SUM(status = 'expired') AS expired_count FROM coupon_instances"+where+
			" GROUP BY template_id ORDER BY template_id ASC LIMIT ? OFFSET ?",
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("coupon store: list issue stats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]IssueStatRow, 0, limit)
	for rows.Next() {
		var r IssueStatRow
		if err := rows.Scan(&r.TemplateID, &r.IssuedCount, &r.UsedCount, &r.ExpiredCount); err != nil {
			return nil, 0, fmt.Errorf("coupon store: scan issue stats: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("coupon store: iterate issue stats: %w", err)
	}
	return out, total, nil
}

func statsWhere(templateID *string, from, to *time.Time) (string, []any) {
	var conds []string
	var args []any
	if templateID != nil {
		conds = append(conds, "template_id = ?")
		args = append(args, *templateID)
	}
	if from != nil {
		conds = append(conds, "issued_at >= ?")
		args = append(args, *from)
	}
	if to != nil {
		conds = append(conds, "issued_at <= ?")
		args = append(args, *to)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (s *mysqlStore) ListUsages(ctx context.Context, page, pageSize int) ([]model.CouponUsage, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM coupon_usages").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("coupon store: count usages: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+usageCols+" FROM coupon_usages ORDER BY used_at DESC, id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("coupon store: list usages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.CouponUsage
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, 0, fmt.Errorf("coupon store: scan usages: %w", err)
	}
	return derefAll(out), total, nil
}

// --- 死信（OR20 ④ 消费侧） ---

func (s *mysqlStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]DeadLetterRow, int64, error) {
	limit, offset, err := db.Paginate(page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM consumer_dead_letter").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("coupon store: count dead letters: %w", err)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+deadLetterCols+" FROM consumer_dead_letter ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("coupon store: list dead letters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]DeadLetterRow, 0, limit)
	for rows.Next() {
		var r DeadLetterRow
		if err := rows.Scan(&r.ID, &r.EventID, &r.EventType, &r.Topic, &r.ConsumerGroup,
			&r.Payload, &r.ErrorMessage, &r.TraceContext, &r.DeliveryAttempts, &r.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("coupon store: scan dead letter: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("coupon store: iterate dead letters: %w", err)
	}
	return out, total, nil
}

func (s *mysqlStore) GetDeadLetter(ctx context.Context, id string) (*DeadLetterRow, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+deadLetterCols+" FROM consumer_dead_letter WHERE id = ?", id)
	if err != nil {
		return nil, fmt.Errorf("coupon store: get dead letter: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("coupon store: iterate dead letter: %w", err)
		}
		return nil, ErrNotFound
	}
	var r DeadLetterRow
	if err := rows.Scan(&r.ID, &r.EventID, &r.EventType, &r.Topic, &r.ConsumerGroup,
		&r.Payload, &r.ErrorMessage, &r.TraceContext, &r.DeliveryAttempts, &r.CreatedAt); err != nil {
		return nil, fmt.Errorf("coupon store: scan dead letter: %w", err)
	}
	return &r, rows.Err()
}

// derefAll []*T → []T（ScanRows 出指针切片，接口契约要值切片）。
func derefAll[T any](in []*T) []T {
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = *v
	}
	return out
}
