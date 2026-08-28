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
const userCols = "id, email, name, password_hash, region_id, country, language, role, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, disabled_at, created_at, updated_at"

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
	return []driver.Value{"U-1", "alice@example.com", "Alice", "hash", 1, "CN", "en", model.RoleCustomer, "active", "S-1", nil, nil, nil, nil, false, nil, now, now}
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
		Role:               model.RoleCustomer,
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
		Role:         model.RoleCustomer,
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
		"INSERT INTO users (id, email, name, password_hash, region_id, country, language, role, status, sales_id, employee_no, cert_id, cert_status, cert_issued_at, must_change_password, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")).
		WithArgs("U-1", "alice@example.com", "Alice", "hash", int8(1), "CN", "en", model.RoleCustomer, "active", "S-1", "E-001", "CERT-uuid", "active", u.CertIssuedAt, true, u.CreatedAt, u.UpdatedAt).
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
	// 零值时间（CreatedAt/UpdatedAt）、nil 指针（SalesID 等）、false（MustChangePassword）均被 InsertRow 跳过；
	// role 必填列恒携带
	mock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO users (id, email, name, password_hash, region_id, country, language, role, status) VALUES (?,?,?,?,?,?,?,?,?)")).
		WithArgs("U-1", "alice@example.com", "Alice", "hash", int8(1), "CN", "en", model.RoleCustomer, "active").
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
				"INSERT INTO users (id, email, name, password_hash, region_id, country, language, role, status) VALUES (?,?,?,?,?,?,?,?,?)")).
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

func TestStore_GetUserByEmployeeNo(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE employee_no = ?")).
		WithArgs("E-001").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	u, err := st.GetUserByEmployeeNo(ctx, "E-001")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "U-1", u.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserByEmployeeNo_NotFound(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE employee_no = ?")).
		WithArgs("E-404").
		WillReturnRows(userRows())

	u, err := st.GetUserByEmployeeNo(ctx, "E-404")
	assert.Nil(t, u)
	assert.True(t, errors.Is(err, model.ErrUserNotFound), "err=%v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserByCertID(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE cert_id = ?")).
		WithArgs("CERT-uuid").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	u, err := st.GetUserByCertID(ctx, "CERT-uuid")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "U-1", u.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserByCertID_NotFound(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE cert_id = ?")).
		WithArgs("CERT-404").
		WillReturnRows(userRows())

	u, err := st.GetUserByCertID(ctx, "CERT-404")
	assert.Nil(t, u)
	assert.True(t, errors.Is(err, model.ErrUserNotFound), "err=%v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- Update 方法 ---

func TestStore_UpdateCertFields(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	// 单条 UPDATE 自带原子性，无需事务（与 UpdateStatus 同款）
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET cert_id = ?, cert_status = ?, cert_issued_at = ? WHERE id = ?")).
		WithArgs("CERT-uuid", "active", now, "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateCertFields(ctx, "U-1", "CERT-uuid", "active", &now))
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

	q := store.CustomerQuery{Search: "a%li_ce", SalesID: "S-1", Page: 2, PageSize: 20}
	base := " FROM users u WHERE u.role = 'customer' AND (u.email LIKE ? OR u.name LIKE ?) AND u.sales_id = ?"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)"+base)).
		// 搜索词中的通配符 %/_ 被转义（防改变匹配语义，同 ListCertificates）
		WithArgs("%a\\%li\\_ce%", "%a\\%li\\_ce%", "S-1").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(42))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs("%a\\%li\\_ce%", "%a\\%li\\_ce%", "S-1", 20, 20).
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
	base := " FROM users u WHERE u.role = 'customer'"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(userRows())

	items, total, err := st.ListCustomers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(0), total)
	assert.Empty(t, items)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListCertificates ---

// certCols ListCertificates 的列清单（与实现 SELECT 一致，测试侧独立硬编码）。
const certCols = "u.id, u.email, u.name, u.cert_id, u.cert_status, u.cert_issued_at"

func certRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"id", "email", "name", "cert_id", "cert_status", "cert_issued_at"})
}

func TestStore_ListCertificates_Filters(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	issued := time.Now()

	q := store.CertQuery{Status: "revoked", Search: "50%", Page: 1, PageSize: 20}
	base := " FROM users u WHERE u.cert_id IS NOT NULL AND u.cert_status = ? AND (u.email LIKE ? OR u.name LIKE ?)"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)"+base)).
		// 搜索词中的通配符 % 被转义（防改变匹配语义）
		WithArgs("revoked", "%50\\%%", "%50\\%%").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+certCols+base+" ORDER BY u.cert_issued_at DESC LIMIT ? OFFSET ?")).
		WithArgs("revoked", "%50\\%%", "%50\\%%", 20, 0).
		WillReturnRows(certRows().AddRow("U-1", "a@example.com", "Alice", "CERT-1", "revoked", issued))

	items, total, err := st.ListCertificates(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, "U-1", items[0].UserID)
	assert.Equal(t, "CERT-1", items[0].CertID)
	assert.Equal(t, "revoked", items[0].CertStatus)
	assert.True(t, items[0].CertIssuedAt.Equal(issued))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListCertificates_NoFilters(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.CertQuery{Page: 1, PageSize: 20}
	base := " FROM users u WHERE u.cert_id IS NOT NULL"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+certCols+base+" ORDER BY u.cert_issued_at DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(certRows())

	items, total, err := st.ListCertificates(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(0), total)
	assert.Empty(t, items)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListStaff ---

func TestStore_ListStaff(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.StaffQuery{Search: "b%ob_er", Role: model.RoleSales, Page: 1, PageSize: 10}
	base := " FROM users u WHERE u.role IN ('sales','order_tracker','inspector','admin','senior_admin') AND (u.email LIKE ? OR u.name LIKE ?) AND u.role = ?"

	// 搜索词含 LIKE 通配符，断言经 escapeLike 转义后传入（与 ListCustomers 同口径）
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)"+base)).
		WithArgs(`%b\%ob\_er%`, `%b\%ob\_er%`, model.RoleSales).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs(`%b\%ob\_er%`, `%b\%ob\_er%`, model.RoleSales, 10, 0).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	items, total, err := st.ListStaff(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListActiveSales(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	// role=sales 且 active，按创建时间升序（平分取先创建者的确定性前提）
	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE role = 'sales' AND status = 'active' ORDER BY created_at ASC, id ASC")).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	users, err := st.ListActiveSales(ctx)
	require.NoError(t, err)
	require.Len(t, users, 1)
	assert.Equal(t, "U-1", users[0].ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListActiveSales_Empty(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE role = 'sales' AND status = 'active' ORDER BY created_at ASC, id ASC")).
		WillReturnRows(userRows())

	users, err := st.ListActiveSales(ctx)
	require.NoError(t, err)
	assert.Empty(t, users)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ListSuppliers / GetSupplierByID ---

func TestStore_ListSuppliers_WithTags(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.SupplierQuery{Status: model.UserStatusPendingReview, Page: 1, PageSize: 10}
	base := " FROM users u WHERE u.role = 'supplier' AND u.status = ?"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs(model.UserStatusPendingReview).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs(model.UserStatusPendingReview, 10, 0).
		WillReturnRows(userRows().AddRow(userRowValues()...))

	// 按页内 supplier_id 集合一次查询标签，避免 N+1
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id IN (?)")).
		WithArgs("U-1").
		WillReturnRows(tagRows().AddRow("TAG-1", "U-1", "porcelain", 3, now, now))

	items, total, err := st.ListSuppliers(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, "U-1", items[0].User.ID)
	require.Len(t, items[0].Tags, 1)
	assert.Equal(t, "porcelain", items[0].Tags[0].Category)
	assert.Equal(t, 3, items[0].Tags[0].QualityStandard)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_ListSuppliers_WithTagCategoryFilter(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	q := store.SupplierQuery{TagCategory: "porcelain", Page: 1, PageSize: 10}
	base := " FROM users u WHERE u.role = 'supplier' AND EXISTS (SELECT 1 FROM supplier_tags t WHERE t.supplier_id = u.id AND t.category = ?)"

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*)" + base)).
		WithArgs("porcelain").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT "+userCols+base+" ORDER BY u.created_at DESC LIMIT ? OFFSET ?")).
		WithArgs("porcelain", 10, 0).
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

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE id = ? AND role = 'supplier'")).
		WithArgs("SUP-1").
		WillReturnRows(userRows().AddRow(userRowValues()...))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagRows().AddRow("TAG-1", "SUP-1", "porcelain", 3, now, now))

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

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + userCols + " FROM users WHERE id = ? AND role = 'supplier'")).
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
			AddRow("TAG-1", "SUP-1", "porcelain", 3, now, now).
			AddRow("TAG-2", "SUP-1", "stoneware", 1, now, now))

	tags, err := st.GetSupplierTags(ctx, "SUP-1")
	require.NoError(t, err)
	require.Len(t, tags, 2)
	assert.Equal(t, "porcelain", tags[0].Category)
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
		WithArgs("SUP-1", "porcelain").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category, quality_standard) VALUES (?,?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "porcelain", model.QualityStandardCE).
		WillReturnResult(sqlmock.NewResult(1, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE}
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
		WithArgs("SUP-1", "porcelain").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("TAG-1"))

	mock.ExpectExec(regexp.QuoteMeta("UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?")).
		WithArgs(model.QualityStandardFDA, "SUP-1", "porcelain").
		WillReturnResult(sqlmock.NewResult(0, 1))

	tag := &model.SupplierTag{SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardFDA}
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
		WithArgs("SUP-1", "porcelain").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	// NONE=0 被 InsertRow 零值跳过，由列 DEFAULT 0 兜底（迁移 000002 注释口径）
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category) VALUES (?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "porcelain").
		WillReturnResult(sqlmock.NewResult(1, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardNone}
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
		WithArgs("SUP-1", "porcelain").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	// 并发同自然键：INSERT 撞 uk_supplier_category → 回退 UPDATE 分支，created=false
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO supplier_tags (id, supplier_id, category, quality_standard) VALUES (?,?,?,?)")).
		WithArgs("TAG-1", "SUP-1", "porcelain", model.QualityStandardCE).
		WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'supplier_tags.uk_supplier_category'"})

	mock.ExpectExec(regexp.QuoteMeta("UPDATE supplier_tags SET quality_standard = ? WHERE supplier_id = ? AND category = ?")).
		WithArgs(model.QualityStandardCE, "SUP-1", "porcelain").
		WillReturnResult(sqlmock.NewResult(0, 1))

	tag := &model.SupplierTag{ID: "TAG-1", SupplierID: "SUP-1", Category: "porcelain", QualityStandard: model.QualityStandardCE}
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
		WithArgs("SUP-1", "porcelain").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.DeleteSupplierTagTx(ctx, tx, "SUP-1", "porcelain"))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- 角色 ---

func TestStore_UpdateRoleTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	// 单角色模型：角色变更就是一条 UPDATE users.role
	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET role = ? WHERE id = ?")).
		WithArgs(model.RoleSales, "U-1").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, st.UpdateRoleTx(ctx, tx, "U-1", model.RoleSales))
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStore_GetUserIDsByRoles(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM users WHERE role IN (?,?) AND status = 'active'")).
		WithArgs(model.RoleAdmin, model.RoleSeniorAdmin).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("U-1").AddRow("U-2"))

	ids, err := st.GetUserIDsByRoles(ctx, []string{model.RoleAdmin, model.RoleSeniorAdmin}, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"U-1", "U-2"}, ids)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- 销售分配聚合 ---

func TestStore_CountCustomersBySales(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectQuery(regexp.QuoteMeta(
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND status = 'active' AND sales_id IS NOT NULL GROUP BY sales_id")).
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
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND sales_id IS NOT NULL AND created_at >= ? GROUP BY sales_id")).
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

	mock.ExpectQuery(regexp.QuoteMeta("SELECT role, COUNT(*) AS cnt FROM users GROUP BY role")).
		WillReturnRows(sqlmock.NewRows([]string{"role", "cnt"}).
			AddRow("customer", 60).
			AddRow("supplier", 20))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'customer' AND status = 'active'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(55))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'supplier'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(20))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' GROUP BY region_id")).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "cnt"}).
			AddRow(1, 10).
			AddRow(2, 5))

	stats, err := st.GetUserStats(ctx, nil, nil)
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

	mock.ExpectQuery(regexp.QuoteMeta("SELECT role, COUNT(*) AS cnt FROM users WHERE created_at >= ? GROUP BY role")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"role", "cnt"}))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'customer' AND status = 'active' AND created_at >= ?")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(5))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'supplier' AND created_at >= ?")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(2))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND created_at >= ? GROUP BY region_id")).
		WithArgs(since).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "cnt"}))

	stats, err := st.GetUserStats(ctx, &since, nil)
	require.NoError(t, err)
	require.NotNil(t, stats)
	assert.Equal(t, int64(10), stats.TotalUsers)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_GetUserStats_WithTimeRange start/end 均设 → 全部 5 维查询携带
// created_at >= ? AND created_at <= ? 双边界闭区间过滤（TimeRange 口径）。
func TestStore_GetUserStats_WithTimeRange(t *testing.T) {
	st, _, mock := newTestStore(t)
	ctx := context.Background()
	start := time.Now().Add(-30 * 24 * time.Hour)
	end := time.Now().Add(-7 * 24 * time.Hour)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE created_at >= ? AND created_at <= ?")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(12))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT role, COUNT(*) AS cnt FROM users WHERE created_at >= ? AND created_at <= ? GROUP BY role")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"role", "cnt"}).AddRow("customer", 12))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'customer' AND status = 'active' AND created_at >= ? AND created_at <= ?")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(9))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM users WHERE role = 'supplier' AND created_at >= ? AND created_at <= ?")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(3))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND created_at >= ? AND created_at <= ? GROUP BY region_id")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "cnt"}).AddRow(1, 9))

	stats, err := st.GetUserStats(ctx, &start, &end)
	require.NoError(t, err)
	require.NotNil(t, stats)
	assert.Equal(t, int64(12), stats.TotalUsers)
	assert.Equal(t, map[string]int64{"customer": 12}, stats.RoleDistribution)
	assert.Equal(t, int64(9), stats.ActiveCustomers)
	assert.Equal(t, int64(3), stats.TotalSuppliers)
	assert.Equal(t, map[int8]int64{1: 9}, stats.RegionDistribution)
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- 事务变体（U9 标签 upsert/delete 与 U20 审核需同事务读/写）---

// TestStore_GetSupplierTagsTx 事务内查询供应商全部能力标签
// （upsert/delete 同事务读"变更后全量"供事件 payload 与响应，
// 与 GetSupplierTags 共用 querySupplierTags 核心）。
func TestStore_GetSupplierTagsTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()
	now := time.Now()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectQuery(regexp.QuoteMeta("SELECT " + tagCols + " FROM supplier_tags WHERE supplier_id = ? ORDER BY category ASC")).
		WithArgs("SUP-1").
		WillReturnRows(tagRows().
			AddRow("TAG-1", "SUP-1", "porcelain", model.QualityStandardCE, now, now).
			AddRow("TAG-2", "SUP-1", "stoneware", model.QualityStandardSGS, now, now))

	tags, err := st.GetSupplierTagsTx(ctx, tx, "SUP-1")
	require.NoError(t, err)
	require.Len(t, tags, 2)
	assert.Equal(t, "porcelain", tags[0].Category)
	assert.Equal(t, model.QualityStandardCE, tags[0].QualityStandard)

	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_UpdateStatusTx 事务内按前置状态变更账号状态（U20 审核：
// 与 outbox SupplierReviewCompleted 同事务）；当前状态等于 fromStatus 才更新，
// 否则 RowsAffected=0 返回 false（并发下已被他人变更 → 调用方拒绝重复审核）。
func TestStore_UpdateStatusTx(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusActive, model.UserStatusActive, "U-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 1))

	updated, err := st.UpdateStatusTx(ctx, tx, "U-1", model.UserStatusPendingReview, model.UserStatusActive)
	require.NoError(t, err)
	assert.True(t, updated, "前置状态匹配应更新成功")

	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestStore_UpdateStatusTx_AlreadyChanged 前置状态不匹配 → RowsAffected=0 → false
// （并发审核已被他人先行处理）。
func TestStore_UpdateStatusTx_AlreadyChanged(t *testing.T) {
	st, sqlDB, mock := newTestStore(t)
	ctx := context.Background()

	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET status = ?, disabled_at = IF(? = 'disabled', NOW(), NULL) WHERE id = ? AND status = ?")).
		WithArgs(model.UserStatusActive, model.UserStatusActive, "U-1", model.UserStatusPendingReview).
		WillReturnResult(sqlmock.NewResult(0, 0))

	updated, err := st.UpdateStatusTx(ctx, tx, "U-1", model.UserStatusPendingReview, model.UserStatusActive)
	require.NoError(t, err)
	assert.False(t, updated)

	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}
