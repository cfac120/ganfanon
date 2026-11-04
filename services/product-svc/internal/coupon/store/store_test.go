package store

import (
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
)

func newTestStore(t *testing.T) (Store, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return NewMySQLStore(sqlDB), sqlDB, mock
}

func mustBegin(t *testing.T, mock sqlmock.Sqlmock, sqlDB *sql.DB) *sql.Tx {
	t.Helper()
	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func dupEntryErr() *mysql.MySQLError {
	return &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}
}

// TestInsertUsageTx_DuplicateKey 锁「幂等键冲突 → ErrDuplicateRedeem」哨兵（PR17 权威判据在 DB UNIQUE）。
func TestInsertUsageTx_DuplicateKey(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	u := model.CouponUsage{ID: "u-1", CouponInstanceID: "ci-1", OrderID: "o-1", CustomerID: "c-1",
		IdempotencyKey: "o-1", CouponAmount: "12.50", CurrencyCode: "USD", UsedAt: time.Now()}

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO coupon_usages")).
		WillReturnError(dupEntryErr())

	err := s.InsertUsageTx(t.Context(), tx, u)
	require.ErrorIs(t, err, ErrDuplicateRedeem)
}

// TestInsertUsageTx_OtherError 锁「非 1062 错误原样返回」（不做错误吞没）。
func TestInsertUsageTx_OtherError(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	u := model.CouponUsage{ID: "u-1", CouponInstanceID: "ci-1", OrderID: "o-1", CustomerID: "c-1",
		IdempotencyKey: "o-1", CouponAmount: "1.00", CurrencyCode: "USD", UsedAt: time.Now()}

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO coupon_usages")).
		WillReturnError(errors.New("boom"))

	err := s.InsertUsageTx(t.Context(), tx, u)
	require.ErrorContains(t, err, "boom")
	require.NotErrorIs(t, err, ErrDuplicateRedeem)
}

// TestCreateTemplateTx_DuplicateName 锁「模板重名 → ErrNameExists」哨兵（PR12 409 数据源）。
func TestCreateTemplateTx_DuplicateName(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	tmpl := model.CouponTemplate{ID: "t-1", Name: "VIP 95折", DiscountRate: "0.05",
		ValidFrom: time.Now(), ValidTo: time.Now().Add(24 * time.Hour),
		ScheduleType: model.ScheduleTypeNone, TriggerType: model.TriggerTypeNone,
		TargetScope: model.TargetScopeAllCustomer, Enabled: true}

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO coupon_templates")).
		WillReturnError(dupEntryErr())

	err := s.CreateTemplateTx(t.Context(), tx, tmpl)
	require.ErrorIs(t, err, ErrNameExists)
}

// TestInsertInstanceTx_Duplicate 锁「定时发放唯一键冲突 → ErrDuplicateIssue」哨兵（PR14 ① 逐户续发跳过）。
func TestInsertInstanceTx_Duplicate(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	inst := model.CouponInstance{ID: "i-1", TemplateID: "t-1", CustomerID: "c-1", CouponName: "n",
		DiscountRate: "0.05", ValidFrom: time.Now(), Status: model.InstanceStatusUnused,
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
		ScheduleDate: new("2026-11-01")}

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO coupon_instances")).
		WillReturnError(dupEntryErr())

	err := s.InsertInstanceTx(t.Context(), tx, inst)
	require.ErrorIs(t, err, ErrDuplicateIssue)
}

// TestMarkUsedTx_CAS 锁「行锁 CAS：仅 unused → used」语义（PR17；rows=0 表示已被并发核销）。
func TestMarkUsedTx_CAS(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET status = 'used', used_at = ? WHERE id = ? AND status = 'unused' AND valid_from <= ? AND expires_at >= ?")).
		WithArgs(now, "i-1", now, now).
		WillReturnResult(sqlmock.NewResult(0, 1))

	ok, err := s.MarkUsedTx(t.Context(), tx, "i-1", now)
	require.NoError(t, err)
	require.True(t, ok)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET status = 'used', used_at = ? WHERE id = ? AND status = 'unused' AND valid_from <= ? AND expires_at >= ?")).
		WithArgs(now, "i-1", now, now).
		WillReturnResult(sqlmock.NewResult(0, 0))

	ok, err = s.MarkUsedTx(t.Context(), tx, "i-1", now)
	require.NoError(t, err)
	require.False(t, ok)
}

// TestDeleteUsageTx_ReturnsDeletedRow 锁「回滚删除返回被删行」语义（PR19 coupon_instance_id 比对数据源）。
func TestDeleteUsageTx_ReturnsDeletedRow(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	rows := sqlmock.NewRows([]string{"id", "coupon_instance_id", "order_id", "customer_id",
		"idempotency_key", "coupon_amount", "currency_code", "used_at"}).
		AddRow("u-1", "ci-1", "o-1", "c-1", "o-1", "9.99", "USD", now)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages WHERE idempotency_key = ? FOR UPDATE")).
		WithArgs("o-1").
		WillReturnRows(rows)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM coupon_usages WHERE id = ?")).
		WithArgs("u-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	got, err := s.DeleteUsageTx(t.Context(), tx, "o-1")
	require.NoError(t, err)
	require.Equal(t, "ci-1", got.CouponInstanceID)
	require.Equal(t, "9.99", got.CouponAmount)

	// 未命中 → ErrNotFound（重复回滚幂等的判定数据源，PR19）。
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages WHERE idempotency_key = ? FOR UPDATE")).
		WithArgs("o-2").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err = s.DeleteUsageTx(t.Context(), tx, "o-2")
	require.ErrorIs(t, err, ErrNotFound)

	// 并发败者删除 0 行也必须按未核销处理，不得继续恢复实例。
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, coupon_instance_id, order_id, customer_id, idempotency_key, coupon_amount, currency_code, used_at FROM coupon_usages WHERE idempotency_key = ? FOR UPDATE")).
		WithArgs("o-3").
		WillReturnRows(sqlmock.NewRows([]string{"id", "coupon_instance_id", "order_id", "customer_id", "idempotency_key", "coupon_amount", "currency_code", "used_at"}).
			AddRow("u-3", "ci-3", "o-3", "c-3", "o-3", "1.00", "USD", now))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM coupon_usages WHERE id = ?")).
		WithArgs("u-3").
		WillReturnResult(sqlmock.NewResult(0, 0))
	_, err = s.DeleteUsageTx(t.Context(), tx, "o-3")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestListAvailable_Predicate 锁 §9.2「可用」谓词：customer + status + NOW() 实时有效期区间。
func TestListAvailable_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	rows := sqlmock.NewRows([]string{"id", "template_id", "customer_id", "coupon_name", "discount_rate",
		"category_scope", "pattern", "min_order_qty", "customer_scope", "region_scope",
		"valid_from", "status", "issued_at", "expires_at", "expiry_event_id", "expiry_notified_at",
		"used_at", "schedule_date"}).
		AddRow("i-1", "t-1", "c-1", "n", "0.05", nil, nil, nil, nil, nil,
			now, "unused", now, now.Add(time.Hour), nil, nil, nil, nil)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE customer_id = ? AND status = 'unused' AND NOW() BETWEEN valid_from AND expires_at ORDER BY expires_at ASC")).
		WithArgs("c-1").
		WillReturnRows(rows)

	got, err := s.ListAvailable(t.Context(), "c-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "i-1", got[0].ID)
}

// TestCountInstancesForUpdateTx_Locks 先锁模板行形成固定串行点，再读实例数，避免并发间隙锁死锁。
func TestCountInstancesForUpdateTx_Locks(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM coupon_templates WHERE id = ? FOR UPDATE")).
		WithArgs("t-1").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("t-1"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM coupon_instances WHERE template_id = ?")).
		WithArgs("t-1").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(5))

	n, err := s.CountInstancesForUpdateTx(t.Context(), tx, "t-1")
	require.NoError(t, err)
	require.Equal(t, int64(5), n)
}

// TestRestoreInstanceTx_ClearsNotifiedWhenFuture 锁 PR19：expires_at 仍在未来时清 expiry_notified_at。
func TestRestoreInstanceTx_ClearsNotifiedWhenFuture(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET status = 'unused', used_at = NULL, expiry_notified_at = IF(expires_at > ?, NULL, expiry_notified_at) WHERE id = ?")).
		WithArgs(now, "i-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := s.RestoreInstanceTx(t.Context(), tx, "i-1", now)
	require.NoError(t, err)
}

// TestFlipExpired_Predicate 锁 PR10 过期翻转谓词（只翻 unused 且 expires_at < NOW()）。
func TestFlipExpired_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectExec(regexp.QuoteMeta("UPDATE coupon_instances SET status = 'expired' WHERE status = 'unused' AND expires_at < NOW()")).
		WillReturnResult(sqlmock.NewResult(0, 3))

	n, err := s.FlipExpired(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(3), n)
}

// TestListOrderTriggeredTemplates_Predicate 锁 PR14 ② 行为触发匹配谓词。
func TestListOrderTriggeredTemplates_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, valid_to, quota, schedule_type, schedule_at, trigger_type, target_scope, enabled, created_at FROM coupon_templates WHERE enabled = 1 AND trigger_type = 'order_completed'")).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, err := s.ListOrderTriggeredTemplates(t.Context())
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestListExpiringInstances_Predicate 锁 PR10 #25 扫描谓词（3 天窗口 + 未通知）。
func TestListExpiringInstances_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE status = 'unused' AND expires_at >= ? AND expires_at <= ? AND expiry_notified_at IS NULL ORDER BY expires_at ASC, id ASC LIMIT ?")).
		WithArgs(now, now.Add(72*time.Hour), 100).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, err := s.ListExpiringInstances(t.Context(), now, time.Time{}, "", 100)
	require.NoError(t, err)
	require.Empty(t, got)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, template_id, customer_id, coupon_name, discount_rate, category_scope, pattern, min_order_qty, customer_scope, region_scope, valid_from, status, issued_at, expires_at, expiry_event_id, expiry_notified_at, used_at, schedule_date FROM coupon_instances WHERE status = 'unused' AND expires_at >= ? AND expires_at <= ? AND expiry_notified_at IS NULL AND (expires_at > ? OR (expires_at = ? AND id > ?)) ORDER BY expires_at ASC, id ASC LIMIT ?")).
		WithArgs(now, now.Add(72*time.Hour), now, now, "i-1", 100).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	_, err = s.ListExpiringInstances(t.Context(), now, now, "i-1", 100)
	require.NoError(t, err)
}
