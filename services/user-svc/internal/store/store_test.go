package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// userCols / tagCols 与实现中的显式列清单一致（测试侧独立硬编码，防止实现与表结构漂移）。
const userCols = "id, email, name, password_hash, region_id, country, language, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

const tagCols = "id, supplier_id, category, quality_standard, created_at, updated_at"

func newTestStore(t *testing.T) (store.Store, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return store.NewMySQLStore(sqlDB), sqlDB, mock
}

func userRowValues() []driver.Value {
	now := time.Now()
	return []driver.Value{"U-1", "alice@example.com", "Alice", "hash", 1, "CN", "en", "active", "S-1", nil, nil, nil, nil, false, nil, now, now}
}

func userRows() *sqlmock.Rows {
	return sqlmock.NewRows(strings.Split(userCols, ", "))
}

func tagRows() *sqlmock.Rows {
	return sqlmock.NewRows(strings.Split(tagCols, ", "))
}

func fullUserFixture() model.User {
	now := time.Now()
	salesID, empNo, certID, certStatus := "S-1", "E-001", "CERT-uuid", "active"
	return model.User{
		ID:                 "U-1",
		Email:              "alice@example.com",
		Name:               "Alice",
		PasswordHash:       "hash",
		RegionID:           1,
		Country:            "CN",
		Language:           "en",
		Status:             model.UserStatusActive,
		SalesID:            &salesID,
		EmployeeNo:         &empNo,
		CertID:             &certID,
		CertStatus:         &certStatus,
		CertIssuedAt:       &now,
		MustChangePassword: true,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
}

func minimalUserFixture() model.User {
	return model.User{
		ID:           "U-1",
		Email:        "alice@example.com",
		Name:         "Alice",
		PasswordHash: "hash",
		RegionID:     1,
		Country:      "CN",
		Language:     "en",
		Status:       model.UserStatusActive,
	}
}

// --- CreateUserTx ---

func TestStore_CreateUser_FullFields(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	u := fullUserFixture()
	mock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO users (id, email, name, password_hash, region_id, country, language, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")).
		WithArgs("U-1", "alice@example.com", "Alice", "hash", int8(1), "CN", "en", "active", "S-1", "E-001", "CERT-uuid", "active", u.CertIssuedAt, true, u.CreatedAt, u.UpdatedAt).
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, st.CreateUserTx(ctx, tx, &u))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_CreateUser_MinimalSkipsZeroValues(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	u := minimalUserFixture()
	// 零值时间（CreatedAt/UpdatedAt）、nil 指针（SalesID 等）、false（MustChangePassword）均被 InsertRow 跳过
	mock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO users (id, email, name, password_hash, region_id, country, language, status) VALUES (?,?,?,?,?,?,?,?)")).
		WithArgs("U-1", "alice@example.com", "Alice", "hash", int8(1), "CN", "en", "active").
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, st.CreateUserTx(ctx, tx, &u))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_CreateUser_DuplicateKeyMapped(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		wantErr error
	}{
		{"邮箱重复", "users.uk_email", model.ErrEmailDuplicate},
		{"工号重复", "users.uk_employee_no", model.ErrEmployeeNoDuplicate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, sqlDB, mock := newTestStore(t)
			ctx := context.Background()

			mock.ExpectBegin()
			tx, err := sqlDB.Begin()
			require.NoError(t, err)

			u := minimalUserFixture()
			mock.ExpectExec(regexp.QuoteMeta(
				"INSERT INTO users (id, email, name, password_hash, region_id, country, language, status) VALUES (?,?,?,?,?,?,?,?)")).
				WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key '" + tt.key + "'"})

			err = st.CreateUserTx(ctx, tx, &u)
			require.Error(t, err)
			assert.True(t, errors.Is(err, tt.wantErr), "err=%v", err)
			mock.ExpectRollback()
			require.NoError(t, tx.Rollback())
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// --- GetUserByEmail / GetUserByID ---

func TestStore_GetUserByEmail(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE email = ?")).
		WithArgs("alice@example.com").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	u, err := st.GetUserByEmail(ctx, "alice@example.com")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "U-1", u.ID)
	assert.Equal(t, "alice@example.com", u.Email)
	assert.Equal(t, "Alice", u.Name)
	assert.Equal(t, int8(1), u.RegionID)
	assert.Equal(t, "CN", u.Country)
	assert.Equal(t, "en", u.Language)
	assert.Equal(t, model.UserStatusActive, u.Status)
	require.NotNil(t, u.SalesID)
	assert.Equal(t, "S-1", *u.SalesID)
	assert.Nil(t, u.EmployeeNo)
	assert.Nil(t, u.CertID)
	assert.Nil(t, u.CertStatus)
	assert.Nil(t, u.CertIssuedAt)
	assert.False(t, u.MustChangePassword)
	assert.Nil(t, u.DisabledAt)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserByEmail_NotFound(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE email = ?")).
		WithArgs("nobody@example.com").
		WillReturnRows(userRows())

	u, err := st.GetUserByEmail(ctx, "nobody@example.com")
	assert.Nil(t, u)
	assert.True(t, errors.Is(err, model.ErrUserNotFound), "err=%v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserByID(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE id = ?")).
		WithArgs("U-1").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	u, err := st.GetUserByID(ctx, "U-1")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "U-1", u.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- Update 方法 ---

func TestStore_UpdateCertFields(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET cert_id = ?, cert_status = ?, cert_issued_at = ? WHERE id = ?")).
		WithArgs("CERT-uuid", "active", now, "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateCertFields(ctx, tx, "U-1", "CERT-uuid", "active", now))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpdateSalesID(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET sales_id = ? WHERE id = ?")).
		WithArgs("S-2", "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateSalesID(ctx, tx, "U-1", "S-2"))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpdateUserNameTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ? WHERE id = ?")).
		WithArgs("Bob", "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateUserNameTx(ctx, tx, "U-1", "Bob"))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpdateUser(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET name = ?, language = ? WHERE id = ?")).
		WithArgs("Bob", "fr", "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateUser(ctx, "U-1", "Bob", "fr"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpdatePasswordTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	// 改密同事务将 must_change_password 置 0
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET password_hash = ?, must_change_password = 0 WHERE id = ?")).
		WithArgs("newhash", "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdatePasswordTx(ctx, tx, "U-1", "newhash"))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpdateStatus(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ?")).
		WithArgs(model.UserStatusDisabled, model.UserStatusDisabled, "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateStatus(ctx, "U-1", model.UserStatusDisabled))
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListCustomers ---

func TestStore_UpdateStatus_Active(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	// 启用/审核通过：disabled_at 清空（IF 的 NULL 分支）
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ?")).
		WithArgs(model.UserStatusActive, model.UserStatusActive, "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateStatus(ctx, "U-1", model.UserStatusActive))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListCustomers_Paginate(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.CustomerQuery{Search: "alice", SalesID: "S-1", Page: 2, PageSize: 20}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND (u.email LIKE ? OR u.name LIKE ?) AND u.sales_id = ?"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs("%alice%", "%alice%", "S-1").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(42))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + base + " ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs("%alice%", "%alice%", "S-1", 20, 20).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	items, total, err := st.ListCustomers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(42), total)
	require.Len(t, items, 1)
	assert.Equal(t, "alice@example.com", items[0].Email)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListCustomers_NoFilters(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.CustomerQuery{Page: 1, PageSize: 20}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer'"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + base + " ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(userRows())

	items, total, err := st.ListCustomers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(0), total)
	assert.Empty(t, items)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListStaff ---

func TestStore_ListStaff(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.StaffQuery{Search: "bob", Role: model.RoleSales, Page: 1, PageSize: 10}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name IN ('sales','order_tracker','inspector','admin','senior_admin') AND (u.email LIKE ? OR u.name LIKE ?) AND ur.role_name = ?"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs("%bob%", "%bob%", model.RoleSales).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + base + " ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs("%bob%", "%bob%", model.RoleSales, 10, 0).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	items, total, err := st.ListStaff(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListSuppliers / GetSupplierByID ---

func TestStore_ListSuppliers_WithTags(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.SupplierQuery{Status: model.UserStatusPendingReview, Page: 1, PageSize: 10}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier' AND u.status = ?"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs(model.UserStatusPendingReview).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + base + " ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs(model.UserStatusPendingReview, 10, 0).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	// 按页内 supplier_id 集合一次查询标签，避免 N+1
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id IN (?)")).
		WithArgs("U-1").
		WillReturnRows(tagRows().AddRow("TAG-1", "U-1", "bowls", 3, now, now))

	items, total, err := st.ListSuppliers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, "U-1", items[0].User.ID)
	require.Len(t, items[0].Tags, 1)
	assert.Equal(t, "bowls", items[0].Tags[0].Category)
	assert.Equal(t, 3, items[0].Tags[0].QualityStandard)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListSuppliers_WithTagCategoryFilter(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.SupplierQuery{TagCategory: "bowls", Page: 1, PageSize: 10}
	base := " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier' AND EXISTS (SELECT 1 FROM supplier_tags t WHERE t.supplier_id = u.id AND t.category = ?)"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs("bowls").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + base + " ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs("bowls", 10, 0).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id IN (?)")).
		WithArgs("U-1").
		WillReturnRows(tagRows())

	items, total, err := st.ListSuppliers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetSupplierByID(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE u.id = ? AND ur.role_name = 'supplier'")).
		WithArgs("SUP-1").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagRows().AddRow("TAG-1", "SUP-1", "bowls", 3, now, now))

	sup, err := st.GetSupplierByID(ctx, "SUP-1")
	require.NoError(t, err)
	require.NotNil(t, sup)
	assert.Equal(t, "U-1", sup.User.ID)
	require.Len(t, sup.Tags, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetSupplierByID_NotFound(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE u.id = ? AND ur.role_name = 'supplier'")).
		WithArgs("SUP-X").
		WillReturnRows(userRows())

	sup, err := st.GetSupplierByID(ctx, "SUP-X")
	assert.Nil(t, sup)
	assert.True(t, errors.Is(err, model.ErrUserNotFound), "err=%v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- SupplierTag CRUD ---

func TestStore_GetSupplierTags(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagRows().
			AddRow("TAG-1", "SUP-1", "bowls", 3, now, now).
			AddRow("TAG-2", "SUP-1", "plates", 1, now, now))

	tags, err := st.GetSupplierTags(ctx, "SUP-1")
	require.NoError(t, err)
	require.Len(t, tags, 2)
	assert.Equal(t, "bowls", tags[0].Category)
	assert.Equal(t, 3, tags[0].QualityStandard)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpsertSupplierTag_Created(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	// 存在性 SELECT 未命中 → INSERT 分支
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "bowls").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category, quality_standard) VALUES (?,?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "bowls", model.QualityStandardCE).
		WillReturnResult(sqlmock.NewResult(1, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "bowls", QualityStandard: model.QualityStandardCE}
	created, err := st.UpsertSupplierTagTx(ctx, tx, tag)
	require.NoError(t, err)
	assert.True(t, created)
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpsertSupplierTag_Updated(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "bowls").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("TAG-1"))

	mock.ExpectExec(regexp.QuoteMeta("UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?")).
		WithArgs(model.QualityStandardFDA, "SUP-1", "bowls").
		WillReturnResult(sqlmock.NewResult(0, 1))

	tag := &model.SupplierTag{SupplierID: "SUP-1", Category: "bowls", QualityStandard: model.QualityStandardFDA}
	created, err := st.UpsertSupplierTagTx(ctx, tx, tag)
	require.NoError(t, err)
	assert.False(t, created)
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpsertSupplierTag_NoneZeroSkipped(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "bowls").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	// NONE=0 被 InsertRow 零值跳过，由列 DEFAULT 0 兜底（迁移 000002 注释口径）
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category) VALUES (?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "bowls").
		WillReturnResult(sqlmock.NewResult(1, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "bowls", QualityStandard: model.QualityStandardNone}
	created, err := st.UpsertSupplierTagTx(ctx, tx, tag)
	require.NoError(t, err)
	assert.True(t, created)
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_UpsertSupplierTag_ConcurrentDuplicate(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "bowls").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	// 并发同自然键：INSERT 撞 uk_supplier_category → 回退 UPDATE 分支，created=false
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category, quality_standard) VALUES (?,?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "bowls", model.QualityStandardCE).
		WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'supplier_tags.uk_supplier_category'"})

	mock.ExpectExec(regexp.QuoteMeta("UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?")).
		WithArgs(model.QualityStandardCE, "SUP-1", "bowls").
		WillReturnResult(sqlmock.NewResult(0, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "bowls", QualityStandard: model.QualityStandardCE}
	created, err := st.UpsertSupplierTagTx(ctx, tx, tag)
	require.NoError(t, err)
	assert.False(t, created)
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_DeleteSupplierTagTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	// 按自然键删除，不用 tagID
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM supplier_tags WHERE supplier_id = ? AND category = ?")).
		WithArgs("SUP-1", "bowls").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.DeleteSupplierTagTx(ctx, tx, "SUP-1", "bowls"))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- 角色 ---

func TestStore_AssignRoleTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	// 单角色替换语义：DELETE 旧角色行 + INSERT 新角色行
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM user_roles WHERE user_id = ?")).
		WithArgs("U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO user_roles (user_id, role_name) VALUES (?,?)")).
		WithArgs("U-1", model.RoleSales).
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, st.AssignRoleTx(ctx, tx, "U-1", model.RoleSales))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetRoleByUserID(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT role_name FROM user_roles WHERE user_id = ?")).
		WithArgs("U-1").
		WillReturnRows(sqlmock.NewRows([]string{"role_name"}).AddRow(model.RoleCustomer))

	role, err := st.GetRoleByUserID(ctx, "U-1")
	require.NoError(t, err)
	assert.Equal(t, model.RoleCustomer, role)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetRoleByUserID_NotFound(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT role_name FROM user_roles WHERE user_id = ?")).
		WithArgs("U-X").
		WillReturnRows(sqlmock.NewRows([]string{"role_name"}))

	role, err := st.GetRoleByUserID(ctx, "U-X")
	assert.Empty(t, role)
	assert.True(t, errors.Is(err, model.ErrUserNotFound), "err=%v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserIDsByRoles(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT user_id FROM user_roles WHERE role_name IN (?,?)")).
		WithArgs(model.RoleAdmin, model.RoleSeniorAdmin).
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow("U-1").AddRow("U-2"))

	ids, err := st.GetUserIDsByRoles(ctx, []string{model.RoleAdmin, model.RoleSeniorAdmin})
	require.NoError(t, err)
	assert.Equal(t, []string{"U-1", "U-2"}, ids)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- 销售分配聚合 ---

func TestStore_CountCustomersBySales(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta(
		"SELECT sales_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.status = 'active' AND u.sales_id IS NOT NULL GROUP BY sales_id")).
		WillReturnRows(sqlmock.NewRows([]string{"sales_id", "cnt"}).
			AddRow("S-1", 5).
			AddRow("S-2", 3))

	counts, err := st.CountCustomersBySales(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"S-1": 5, "S-2": 3}, counts)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_CountNewCustomersBySalesSince(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	since := time.Now().Add(-90 * 24 * time.Hour)

	mock.ExpectQuery(regexp.QuoteMeta(
		"SELECT sales_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.sales_id IS NOT NULL AND u.created_at >= ? GROUP BY sales_id")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"sales_id", "cnt"}).AddRow("S-1", 2))

	counts, err := st.CountNewCustomersBySalesSince(ctx, since)
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"S-1": 2}, counts)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- GetUserStats ---

func TestStore_GetUserStats(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(100))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT ur.role_name, COUNT(*) AS cnt FROM user_roles ur JOIN users u ON u.id = ur.user_id GROUP BY ur.role_name")).
		WillReturnRows(sqlmock.NewRows([]string{"role_name", "cnt"}).
			AddRow("customer", 60).
			AddRow("supplier", 20))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.status = 'active'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(55))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(20))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT u.region_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' GROUP BY u.region_id")).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "cnt"}).
			AddRow(1, 10).
			AddRow(2, 5))

	stats, err := st.GetUserStats(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, stats)
	assert.Equal(t, int64(100), stats.TotalUsers)
	assert.Equal(t, map[string]int64{"customer": 60, "supplier": 20}, stats.RoleDistribution)
	assert.Equal(t, int64(55), stats.ActiveCustomers)
	assert.Equal(t, int64(20), stats.TotalSuppliers)
	assert.Equal(t, map[int8]int64{1: 10, 2: 5}, stats.RegionDistribution)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserStats_WithSince(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	since := time.Now().Add(-7 * 24 * time.Hour)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE created_at >= ?")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(10))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT ur.role_name, COUNT(*) AS cnt FROM user_roles ur JOIN users u ON u.id = ur.user_id WHERE u.created_at >= ? GROUP BY ur.role_name")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"role_name", "cnt"}))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.status = 'active' AND u.created_at >= ?")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(5))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'supplier' AND u.created_at >= ?")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(2))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT u.region_id, COUNT(*) AS cnt FROM users u JOIN user_roles ur ON ur.user_id = u.id WHERE ur.role_name = 'customer' AND u.created_at >= ? GROUP BY u.region_id")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "cnt"}))

	stats, err := st.GetUserStats(ctx, &since)
	require.NoError(t, err)
	require.NotNil(t, stats)
	assert.Equal(t, int64(10), stats.TotalUsers)
	require.NoError(t, mock.ExpectationsWereMet())
}
