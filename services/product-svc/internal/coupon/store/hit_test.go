package store

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

// 命中路径补齐（锁扫描与快照字段语义）。

// TestPaginate_UpperBound_NoSQL 锁 GC23 分页上界：page_size 越界直接报错、不发 SQL。
func TestPaginate_UpperBound_NoSQL(t *testing.T) {
	s, _, _ := newTestStore(t)
	_, _, err := s.ListTemplates(t.Context(), false, 1, 101)
	require.ErrorContains(t, err, "page_size")
	_, _, err = s.ListUsages(t.Context(), 1, 101)
	require.ErrorContains(t, err, "page_size")
	_, _, err = s.ListDeadLetters(t.Context(), 1, 101)
	require.ErrorContains(t, err, "page_size")
	_, _, err = s.IssueStats(t.Context(), nil, nil, nil, 1, 101)
	require.ErrorContains(t, err, "page_size")
}

// TestGetTemplate_QueryError 锁查询错误透传包装。
func TestGetTemplate_QueryError(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE id = ?")).
		WillReturnError(errors.New("db down"))
	_, err := s.GetTemplate(t.Context(), "t-1")
	require.ErrorContains(t, err, "db down")
}

// TestListAvailable_QueryError 锁可用券查询错误透传包装。
func TestListAvailable_QueryError(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE customer_id = ? AND status = 'unused' AND NOW() BETWEEN valid_from AND expires_at ORDER BY expires_at ASC")).
		WillReturnError(errors.New("db down"))
	_, err := s.ListAvailable(t.Context(), "c-1")
	require.ErrorContains(t, err, "db down")
}

func TestGetTemplate_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE id = ?")).
		WithArgs("t-1").
		WillReturnRows(sqlmock.NewRows(templateTestCols).
			AddRow("t-1", "VIP", "0.05", nil, nil, nil, nil, nil, now, now.Add(time.Hour), nil, "none", nil, "none", "all_customer", true, now))
	got, err := s.GetTemplate(t.Context(), "t-1")
	require.NoError(t, err)
	require.Equal(t, "VIP", got.Name)
	require.Equal(t, "0.05", got.DiscountRate)
	require.True(t, got.Enabled)
}

func TestListTemplates_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM coupon_templates")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows(templateTestCols).
			AddRow("t-1", "VIP", "0.05", nil, nil, nil, nil, nil, now, now.Add(time.Hour), nil, "none", nil, "none", "all_customer", true, now))
	got, total, err := s.ListTemplates(t.Context(), false, 1, 20)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, int64(1), total)
}

func TestListOrderTriggeredTemplates_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE enabled = 1 AND trigger_type = 'order_completed'")).
		WillReturnRows(sqlmock.NewRows(templateTestCols).
			AddRow("t-1", "VIP", "0.05", nil, nil, nil, nil, nil, now, now.Add(time.Hour), nil, "none", nil, "order_completed", "all_customer", true, now))
	got, err := s.ListOrderTriggeredTemplates(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestGetInstance_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE id = ?")).
		WithArgs("i-1").
		WillReturnRows(sqlmock.NewRows(instanceTestCols).
			AddRow("i-1", "t-1", "c-1", "VIP", "0.05", nil, nil, nil, nil, nil, now, "unused", now, now.Add(time.Hour), nil, nil, nil, nil))
	got, err := s.GetInstance(t.Context(), "i-1")
	require.NoError(t, err)
	require.Equal(t, model.InstanceStatusUnused, got.Status)
	require.Equal(t, "0.05", got.DiscountRate)
}

func TestGetUsageByIdempotencyKey_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages WHERE idempotency_key = ?")).
		WithArgs("o-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "coupon_instance_id", "order_id", "customer_id", "idempotency_key", "coupon_amount", "currency_code", "used_at"}).
			AddRow("u-1", "ci-1", "o-1", "c-1", "o-1", "8.80", "USD", now))
	got, err := s.GetUsageByIdempotencyKey(t.Context(), "o-1")
	require.NoError(t, err)
	require.Equal(t, "ci-1", got.CouponInstanceID)
	require.Equal(t, "USD", got.CurrencyCode)
}

func TestGetDeadLetter_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at FROM consumer_dead_letter WHERE id = ?")).
		WithArgs("d-1").
		WillReturnRows(sqlmock.NewRows([]string{"id", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "trace_context", "retry_count", "created_at"}).
			AddRow("d-1", "evt-1", "order.completed", "order-events", "product-svc-order", []byte(`{"x":1}`), "boom", nil, 5, now))
	got, err := s.GetDeadLetter(t.Context(), "d-1")
	require.NoError(t, err)
	require.Equal(t, "evt-1", got.EventID)
	require.Equal(t, 5, got.DeliveryAttempts)
	require.Equal(t, "boom", got.ErrorMessage)
}

func TestListDeadLetters_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM consumer_dead_letter")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, event_id, event_type, topic, consumer_group, payload, error_message, trace_context, retry_count, created_at FROM consumer_dead_letter ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id", "event_id", "event_type", "topic", "consumer_group", "payload", "error_message", "trace_context", "retry_count", "created_at"}).
			AddRow("d-1", "evt-1", "order.completed", "order-events", "product-svc-order", nil, "boom", nil, 5, now))
	got, total, err := s.ListDeadLetters(t.Context(), 1, 20)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, int64(1), total)
}

func TestIssueStats_ToAndNoTemplate(t *testing.T) {
	s, _, mock := newTestStore(t)
	to := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(DISTINCT template_id) FROM coupon_instances WHERE issued_at <= ?")).
		WithArgs(to).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(DISTINCT template_id)"}).AddRow(2))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT template_id, COUNT(*) AS issued_count, SUM(status = 'used') AS used_count, SUM(status = 'expired') AS expired_count FROM coupon_instances WHERE issued_at <= ? GROUP BY template_id ORDER BY template_id ASC LIMIT ? OFFSET ?")).
		WithArgs(to, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"template_id", "issued_count", "used_count", "expired_count"}))
	_, total, err := s.IssueStats(t.Context(), nil, nil, &to, 1, 20)
	require.NoError(t, err)
	require.Equal(t, int64(2), total)
}
