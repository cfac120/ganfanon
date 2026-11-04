package store

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

var templateTestCols = []string{"id", "name", "discount_rate", "category_scope", "pattern", "min_order_qty", "customer_scope", "region_scope", "valid_from", "valid_to", "quota", "schedule_type", "schedule_at", "trigger_type", "target_scope", "enabled", "created_at"}
var instanceTestCols = []string{"id", "template_id", "customer_id", "coupon_name", "discount_rate", "category_scope", "pattern", "min_order_qty", "customer_scope", "region_scope", "valid_from", "status", "issued_at", "expires_at", "expiry_event_id", "expiry_notified_at", "used_at", "schedule_date"}

// TestUpdateTemplateTx_FullFields 锁编辑模板全字段更新（PR12 含 enabled 软删恢复）。
func TestUpdateTemplateTx_FullFields(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	tmpl := model.CouponTemplate{ID: "t-1", Name: "n", DiscountRate: "0.10", ValidFrom: time.Now(),
		ValidTo: time.Now().Add(time.Hour), ScheduleType: model.ScheduleTypeOnce, ScheduleAt: new("2026-12-01T00:00:00Z"),
		TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: true}
	q := "UPDATE coupon_templates SET name = ?, discount_rate = ?, category_scope = ?, pattern = ?, min_order_qty = ?, customer_scope = ?, region_scope = ?, valid_from = ?, valid_to = ?, quota = ?, schedule_type = ?, schedule_at = ?, trigger_type = ?, target_scope = ?, enabled = ? WHERE id = ?"

	mock.ExpectExec(regexp.QuoteMeta(q)).
		WithArgs("n", "0.10", nil, nil, nil, nil, nil, tmpl.ValidFrom, tmpl.ValidTo, nil, "once", "2026-12-01T00:00:00Z", "none", "all_customer", true, "t-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, s.UpdateTemplateTx(t.Context(), tx, tmpl))
}

// TestUpdateTemplateTx_DuplicateName 锁改名为已存在（含软删）模板名 → ErrNameExists（PR12 409，
// 不得穿透成 500）。
func TestUpdateTemplateTx_DuplicateName(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	tmpl := model.CouponTemplate{ID: "t-1", Name: "dup", DiscountRate: "0.10", ValidFrom: time.Now(),
		ValidTo: time.Now().Add(time.Hour), ScheduleType: model.ScheduleTypeNone,
		TriggerType: model.TriggerTypeNone, TargetScope: model.TargetScopeAllCustomer, Enabled: true}
	q := "UPDATE coupon_templates SET name = ?, discount_rate = ?, category_scope = ?, pattern = ?, min_order_qty = ?, customer_scope = ?, region_scope = ?, valid_from = ?, valid_to = ?, quota = ?, schedule_type = ?, schedule_at = ?, trigger_type = ?, target_scope = ?, enabled = ? WHERE id = ?"

	mock.ExpectExec(regexp.QuoteMeta(q)).
		WithArgs("dup", "0.10", nil, nil, nil, nil, nil, tmpl.ValidFrom, tmpl.ValidTo, nil, "none", nil, "none", "all_customer", true, "t-1").
		WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'dup' for key 'uk_name'"})

	require.ErrorIs(t, s.UpdateTemplateTx(t.Context(), tx, tmpl), ErrNameExists)
}

// TestGetTemplate_NotFound 锁模板未命中哨兵（PR14 发放前置 404 判据）。
func TestGetTemplate_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE id = ?")).
		WithArgs("t-x").
		WillReturnRows(sqlmock.NewRows(templateTestCols))

	_, err := s.GetTemplate(t.Context(), "t-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestListTemplates_EnabledFilterAndPage 锁软删过滤 + 分页组合。
func TestListTemplates_EnabledFilterAndPage(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM coupon_templates WHERE enabled = 1")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(7))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE enabled = 1 ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows(templateTestCols))

	got, total, err := s.ListTemplates(t.Context(), true, 1, 20)
	require.NoError(t, err)
	require.Empty(t, got)
	require.Equal(t, int64(7), total)
}

// TestListSchedulableTemplates_Predicate 锁 PR14 ① 定时扫描谓词（enabled + schedule_type != none）。
func TestListSchedulableTemplates_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE enabled = 1 AND schedule_type <> 'none'")).
		WillReturnRows(sqlmock.NewRows(templateTestCols))

	got, err := s.ListSchedulableTemplates(t.Context())
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestListIssuedCustomerIDsTx_Collects 锁 PR14 ①「已执行」判定数据源：已覆盖接收人集合。
func TestListIssuedCustomerIDsTx_Collects(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT customer_id FROM coupon_instances WHERE template_id = ? AND schedule_date = ?")).
		WithArgs("t-1", "2026-11-01").
		WillReturnRows(sqlmock.NewRows([]string{"customer_id"}).AddRow("c-1").AddRow("c-2"))

	got, err := s.ListIssuedCustomerIDsTx(t.Context(), tx, "t-1", "2026-11-01")
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"c-1": true, "c-2": true}, got)
}

// TestGetInstance_NotFound 锁实例未命中哨兵（PR16 券不存在口径）。
func TestGetInstance_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE id = ?")).
		WithArgs("i-x").
		WillReturnRows(sqlmock.NewRows(instanceTestCols))

	_, err := s.GetInstance(t.Context(), "i-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestGetUsageByIdempotencyKey_NotFound 锁 PR18 幂等查询未命中哨兵（UNSPECIFIED 判据）。
func TestGetUsageByIdempotencyKey_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages WHERE idempotency_key = ?")).
		WithArgs("o-x").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, err := s.GetUsageByIdempotencyKey(t.Context(), "o-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestSetExpiryEventIDTx 锁 PR10 稳定 event_id 落库 SQL。
func TestSetExpiryEventIDTx(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET expiry_event_id = ? WHERE id = ?")).
		WithArgs("evt-1", "i-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, s.SetExpiryEventIDTx(t.Context(), tx, "i-1", "evt-1"))
}

// TestMarkExpiryNotifiedTx 锁 PR10 通知成功回写 SQL。
func TestMarkExpiryNotifiedTx(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET expiry_notified_at = ? WHERE id = ?")).
		WithArgs(now, "i-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, s.MarkExpiryNotifiedTx(t.Context(), tx, "i-1", now))
}

// TestIssueStats_GroupQuery 锁 §9.2 统计分组 SQL（template 过滤 + issued_at 区间 + 分页）。
func TestIssueStats_GroupQuery(t *testing.T) {
	s, _, mock := newTestStore(t)
	from := time.Now().Add(-24 * time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(DISTINCT template_id) FROM coupon_instances WHERE template_id = ? AND issued_at >= ?")).
		WithArgs("t-1", from).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(DISTINCT template_id)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT template_id, COUNT(*) AS issued_count, SUM(status = 'used') AS used_count, SUM(status = 'expired') AS expired_count FROM coupon_instances WHERE template_id = ? AND issued_at >= ? GROUP BY template_id ORDER BY template_id ASC LIMIT ? OFFSET ?")).
		WithArgs("t-1", from, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"template_id", "issued_count", "used_count", "expired_count"}).
			AddRow("t-1", 10, 3, 2))

	got, total, err := s.IssueStats(t.Context(), new("t-1"), &from, nil, 1, 20)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Equal(t, []IssueStatRow{{TemplateID: "t-1", IssuedCount: 10, UsedCount: 3, ExpiredCount: 2}}, got)
}

// TestListUsages_Page 锁核销记录分页列表 SQL。
func TestListUsages_Page(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM coupon_usages")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages ORDER BY used_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, total, err := s.ListUsages(t.Context(), 1, 20)
	require.NoError(t, err)
	require.Empty(t, got)
	require.Equal(t, int64(1), total)
}

// TestListDeadLetters_Page 锁 OR20 ④ 死信列表 SQL（consumer_dead_letter）。
func TestListDeadLetters_Page(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM consumer_dead_letter")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at FROM consumer_dead_letter ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, total, err := s.ListDeadLetters(t.Context(), 1, 20)
	require.NoError(t, err)
	require.Empty(t, got)
	require.Equal(t, int64(1), total)
}

// TestGetDeadLetter_NotFound 锁死信未命中哨兵。
func TestGetDeadLetter_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at FROM consumer_dead_letter WHERE id = ?")).
		WithArgs("d-x").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, err := s.GetDeadLetter(t.Context(), "d-x")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestGetDeadLetter_RowErrorIsNotNotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	rows := sqlmock.NewRows([]string{"id", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "trace_context", "retry_count", "created_at"}).
		AddRow("d-1", "evt-1", "order.completed", "order-events", "product-svc-order", nil, "boom", nil, 5, time.Now()).
		RowError(0, errors.New("connection lost"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at FROM consumer_dead_letter WHERE id = ?")).
		WithArgs("d-1").WillReturnRows(rows)

	_, err := s.GetDeadLetter(t.Context(), "d-1")
	require.ErrorContains(t, err, "connection lost")
	require.NotErrorIs(t, err, ErrNotFound)
}
