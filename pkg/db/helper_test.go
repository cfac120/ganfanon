package db_test

import (
	"database/sql"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPaginate_Defaults(t *testing.T) {
	limit, offset, err := db.Paginate(0, 0)
	require.NoError(t, err)
	assert.Equal(t, 20, limit)
	assert.Equal(t, 0, offset)
}

func TestPaginate_Page2(t *testing.T) {
	limit, offset, err := db.Paginate(2, 10)
	require.NoError(t, err)
	// offset = (page-1) * pageSize = (2-1) * 10 = 10
	assert.Equal(t, 10, limit)
	assert.Equal(t, 10, offset)
}

func TestPaginate_MaxPageSize(t *testing.T) {
	limit, offset, err := db.Paginate(1, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, limit)
	assert.Equal(t, 0, offset)
}

func TestPaginate_ExceedsMax(t *testing.T) {
	_, _, err := db.Paginate(1, 101)
	assert.Error(t, err)
}

func TestPaginate_NegativePage(t *testing.T) {
	_, _, err := db.Paginate(-1, 20)
	assert.Error(t, err)
}

func TestInClause_Single(t *testing.T) {
	query, args, err := db.InClause("status", []any{"active"})
	require.NoError(t, err)
	assert.Equal(t, "status IN (?)", query)
	assert.Equal(t, []any{"active"}, args)
}

func TestInClause_Multiple(t *testing.T) {
	query, args, err := db.InClause("id", []any{1, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, "id IN (?,?,?)", query)
	assert.Equal(t, []any{1, 2, 3}, args)
	assert.Len(t, args, 3)
}

func TestInClause_Empty(t *testing.T) {
	query, args, err := db.InClause("id", []any{})
	assert.Error(t, err)
	assert.Empty(t, query)
	assert.Nil(t, args)
}

func TestInClause_MixedTypes(t *testing.T) {
	query, args, err := db.InClause("x", []any{1, "two", 3.0})
	require.NoError(t, err)
	assert.Contains(t, query, "x IN (?,?,?)")
	assert.Len(t, args, 3)
}

func TestInClause_InvalidColumn(t *testing.T) {
	_, _, err := db.InClause("col; DROP TABLE users", []any{1})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid column name")
}

func TestUpdateWithVersion_Success(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectExec(regexp.QuoteMeta(
		"UPDATE products SET version = version + 1, name = ? WHERE id = ? AND version = ?",
	)).
		WithArgs("new_name", 1, 3).
		WillReturnResult(sqlmock.NewResult(0, 1))

	ctx := t.Context()
	ok, err := db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "id = ?", Version: 3,
	}, "new_name", 1)
	require.NoError(t, err)
	assert.True(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateWithVersion_Conflict(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectExec(regexp.QuoteMeta(
		"UPDATE products SET version = version + 1, name = ? WHERE id = ? AND version = ?",
	)).
		WithArgs("new_name", 1, 3).
		WillReturnResult(sqlmock.NewResult(0, 0)) // RowsAffected == 0

	ctx := t.Context()
	ok, err := db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "id = ?", Version: 3,
	}, "new_name", 1)
	require.NoError(t, err) // version conflict is not an error
	assert.False(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateWithVersion_EmptyFields(t *testing.T) {
	ctx := t.Context()
	sqlDB, _ := newMock(t)

	// Empty Table
	_, err := db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "", Set: "name = ?", Where: "id = ?", Version: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not be empty")

	// Empty Set
	_, err = db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "", Where: "id = ?", Version: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not be empty")

	// Empty Where
	_, err = db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "", Version: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not be empty")
}

func TestUpdateWithVersion_NilDB(t *testing.T) {
	ctx := t.Context()
	_, err := db.UpdateWithVersion(ctx, nil, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "id = ?", Version: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db is nil")
}

func TestUpdateWithVersion_InvalidTableName(t *testing.T) {
	ctx := t.Context()
	sqlDB, _ := newMock(t)

	_, err := db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products; DROP TABLE products", Set: "name = ?", Where: "id = ?", Version: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid table name")
}

func TestUpdateWithVersion_ExecError(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectExec(regexp.QuoteMeta(
		"UPDATE products SET version = version + 1, name = ? WHERE id = ? AND version = ?",
	)).
		WithArgs("new_name", 1, 3).
		WillReturnError(errors.New("db connection lost"))

	ctx := t.Context()
	ok, err := db.UpdateWithVersion(ctx, sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "id = ?", Version: 3,
	}, "new_name", 1)
	require.Error(t, err)
	assert.False(t, ok)
	assert.Contains(t, err.Error(), "pkg/db: update with version")
	assert.Contains(t, err.Error(), "db connection lost")
	require.NoError(t, mock.ExpectationsWereMet())
}

var errTestSentinel = errors.New("tx test sentinel error")

func TestWithTx_Commit(t *testing.T) {
	sqlDB, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectCommit()

	err := db.WithTx(t.Context(), sqlDB, func(tx *sql.Tx) error {
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWithTx_NilDB(t *testing.T) {
	err := db.WithTx(t.Context(), nil, func(tx *sql.Tx) error {
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db is nil")
}

func TestWithTx_Rollback(t *testing.T) {
	sqlDB, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()

	err := db.WithTx(t.Context(), sqlDB, func(tx *sql.Tx) error {
		return errTestSentinel
	})
	require.ErrorIs(t, err, errTestSentinel)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWithTx_Panic(t *testing.T) {
	sqlDB, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback()

	require.Panics(t, func() {
		_ = db.WithTx(t.Context(), sqlDB, func(tx *sql.Tx) error {
			panic("function panic")
		})
	})
	require.NoError(t, mock.ExpectationsWereMet())
}
