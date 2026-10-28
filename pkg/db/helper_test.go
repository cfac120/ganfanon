package db_test

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/testutil"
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

func TestPaginate_NegativePageSize(t *testing.T) {
	// pageSize<=0 一律归一化为默认 20（先归一化再校验上界）。
	limit, offset, err := db.Paginate(1, -1)
	require.NoError(t, err)
	assert.Equal(t, 20, limit)
	assert.Equal(t, 0, offset)
}

func TestPaginate_PageExceedsMax(t *testing.T) {
	// 极大 page 必须被拒：否则 (page-1)*pageSize 溢出为负 offset，
	// 生成非法负 OFFSET（500）而非预期的 400。
	_, _, err := db.Paginate(math.MaxInt, 100)
	require.Error(t, err)
	// 恰好越过上界一格也必须被拒（上界判定不能写成 >=）。上界 1e6 与 proto 注解
	// （buf.validate lte:1000000）同值——收紧会让 proto 放行的合法翻页
	// 在服务层被拒，故此处锁定的是 1e6 而非任何更小的数。
	_, _, err = db.Paginate(1_000_001, 100)
	require.Error(t, err)

	// 上界之内合法，且 offset 不溢出（(1e6-1)*100 = 99,999,900）
	limit, offset, err := db.Paginate(1_000_000, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, limit)
	assert.Equal(t, 99_999_900, offset)

	// 1e4 是合法的中间页，不得被拒——本用例锁定「上界不得收窄到 1e4」。
	limit, offset, err = db.Paginate(10_000, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, limit)
	assert.Equal(t, 999_900, offset)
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

// 回滚失败时：fn 的 error 必须仍可被 errors.Is 判定，回滚错误一并回传。
// 回滚失败分支会经 logger.L() 写 WARN（L13：logger 须先初始化），经 testutil 注入。
func TestWithTx_RollbackFailureReturnsFnError(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	sqlDB, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback().WillReturnError(errors.New("rollback boom"))

	err := db.WithTx(t.Context(), sqlDB, func(tx *sql.Tx) error {
		return errTestSentinel
	})
	require.ErrorIs(t, err, errTestSentinel)
	require.ErrorContains(t, err, "rollback boom")
	require.NoError(t, mock.ExpectationsWereMet())
}

// panic + 回滚失败：必须原样重抛 fn 的 panic（回滚失败 WARN 经 testutil 注入的
// logger 落盘；L13 下不再有「未初始化 panic 顶替」形态）。
func TestWithTx_PanicRollbackFailureRethrows(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	sqlDB, mock := newMock(t)
	mock.ExpectBegin()
	mock.ExpectRollback().WillReturnError(errors.New("rollback boom"))

	require.PanicsWithValue(t, "function panic", func() {
		_ = db.WithTx(t.Context(), sqlDB, func(tx *sql.Tx) error {
			panic("function panic")
		})
	})
	require.NoError(t, mock.ExpectationsWereMet())
}

// RowsAffected 报错不得被当作「版本冲突」静默返回 (false, nil)。
func TestUpdateWithVersion_RowsAffectedError(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectExec(regexp.QuoteMeta(
		"UPDATE products SET version = version + 1, name = ? WHERE id = ? AND version = ?",
	)).
		WithArgs("new_name", 1, 3).
		WillReturnResult(sqlmock.NewErrorResult(errors.New("rows affected unsupported")))

	ok, err := db.UpdateWithVersion(t.Context(), sqlDB, db.UpdateVersionOpt{
		Table: "products", Set: "name = ?", Where: "id = ?", Version: 3,
	}, "new_name", 1)
	require.Error(t, err)
	assert.False(t, ok)
	assert.Contains(t, err.Error(), "rows affected")
	require.NoError(t, mock.ExpectationsWereMet())
}

// 标识符校验以函数暴露：正则不可被外部包改写（防注入不被静默失效）。
func TestValidTableName(t *testing.T) {
	assert.True(t, db.ValidTableName("orders"))
	assert.True(t, db.ValidTableName("_t1"))
	assert.False(t, db.ValidTableName(""))
	assert.False(t, db.ValidTableName("1orders"))
	assert.False(t, db.ValidTableName("orders; DROP TABLE orders"))
	assert.False(t, db.ValidTableName("db.orders"))
}

func TestWithTx_NilFn(t *testing.T) {
	sqlDB, mock := newMock(t)

	err := db.WithTx(t.Context(), sqlDB, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fn is nil")
	// 入参校验在 BeginTx 之前：不得开启事务。
	require.NoError(t, mock.ExpectationsWereMet())
}

// ---------- Set / Where 片段白名单 ----------

// driverValues 把调用方参数（不含 version）转成期望透传驱动的参数序列：args → version。
func driverValues(args []any, version int) []driver.Value {
	out := make([]driver.Value, 0, len(args)+1)
	for _, a := range args {
		out = append(out, driver.Value(a))
	}
	return append(out, int64(version))
}

// 正向：多列 SET 与 AND / OR / IS [NOT] NULL 组合仍按原样拼装，
// 且参数顺序（调用方参数 → version）不变。
func TestUpdateWithVersion_FragmentAccepted(t *testing.T) {
	cases := []struct {
		name  string
		set   string
		where string
		args  []any
	}{
		{
			name:  "multi_set_where_and",
			set:   "name = ?, updated_at = ?",
			where: "id = ? AND status = ?",
			args:  []any{"n", "t", 1, "active"},
		},
		{
			name:  "where_or_is_null",
			set:   "name = ?",
			where: "id = ? OR revoked_at IS NULL",
			args:  []any{"n", 1},
		},
		{
			name:  "where_and_is_not_null",
			set:   "status = ?",
			where: "id = ? AND revoked_at IS NOT NULL",
			args:  []any{"active", 1},
		},
		{
			name:  "no_space_and_lower_keywords",
			set:   "name=?",
			where: "id=?  and  status=?",
			args:  []any{"n", 1, "active"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock := newMock(t)

			wantSQL := "UPDATE products SET version = version + 1, " + tc.set +
				" WHERE " + tc.where + " AND version = ?"
			mock.ExpectExec(regexp.QuoteMeta(wantSQL)).
				WithArgs(driverValues(tc.args, 3)...).
				WillReturnResult(sqlmock.NewResult(0, 1))

			ok, err := db.UpdateWithVersion(t.Context(), sqlDB, db.UpdateVersionOpt{
				Table: "products", Set: tc.set, Where: tc.where, Version: 3,
			}, tc.args...)
			require.NoError(t, err)
			assert.True(t, ok)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// 反向：Set / Where 只接受「列名 + 占位符 + 固定骨架」，
// 语句分隔符、引号标识符、注释、函数调用、字面量、用户变量等一律被拒（fail-closed）。
func TestUpdateWithVersion_FragmentRejected(t *testing.T) {
	cases := []struct {
		name    string
		set     string
		where   string
		wantErr string
	}{
		{"set_statement_separator", "name = ?; DROP TABLE products", "id = ?", `expected ","`},
		{"set_quoted_identifier", "`name` = ?", "id = ?", "invalid column name"},
		{"set_line_comment", "name = ? -- x", "id = ?", `expected ","`},
		{"set_block_comment", "name = ? /* x */", "id = ?", `expected ","`},
		{"set_function_call", "updated_at = NOW()", "id = ?", `must be assigned a "?" placeholder`},
		{"set_string_literal", "name = 'x'", "id = ?", `must be assigned a "?" placeholder`},
		{"set_missing_comma", "name = ? updated_at = ?", "id = ?", `expected ","`},
		{"set_trailing_comma", "name = ?,", "id = ?", `trailing ","`},
		{"set_whitespace_only", " ", "id = ?", "at least one column"},
		{"set_illegal_char", "name ! = ?", "id = ?", "illegal character"},
		{"set_empty_column", "= ?", "id = ?", "invalid column name"},
		{"where_union", "name = ?", "id = ? UNION SELECT 1", `expected "AND" or "OR"`},
		{"where_like", "name = ?", "id LIKE ?", "unsupported operator"},
		{"where_tautology", "name = ?", "1=1", "invalid column name"},
		{"where_user_variable", "name = ?", "id = @x", `must be compared to a "?" placeholder`},
		{"where_hash_comment", "name = ?", "id = ? #x", `expected "AND" or "OR"`},
		{"where_dangling_conjunction", "name = ?", "id = ? AND", "expected a column condition"},
		{"where_table_qualified_column", "name = ?", "products.id = ?", "invalid column name"},
		{"where_is_without_null", "name = ?", "id IS ?", `expected "NULL"`},
		{"where_keyword_in_column_position", "name = ?", "AND = ?", "unexpected keyword"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock := newMock(t)

			ok, err := db.UpdateWithVersion(t.Context(), sqlDB, db.UpdateVersionOpt{
				Table: "products", Set: tc.set, Where: tc.where, Version: 3,
			}, 1)
			require.Error(t, err)
			assert.False(t, ok)
			assert.Contains(t, err.Error(), tc.wantErr)
			// 校验先于 Exec：不得带病触达数据库。
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestUpdateWithVersion_RejectsVersionColumn 锁 version 列的强制禁用：
// 最终 SQL 恒含 "SET version = version + 1" 与 "AND version = ?"，调用方片段再带
// version 会破坏乐观锁——Set侧让 MySQL 以「同列后者覆盖」写入任意 version（破坏
// 单调性、引发 ABA），Where 侧让锁谓词由调用方控制（恒真则 RowsAffected>0 恒成立、
// 乐观锁被静默废掉）。两者语法均合法，故必须在校验期拒绝。
func TestUpdateWithVersion_RejectsVersionColumn(t *testing.T) {
	sqlDB, mock := newMock(t)

	tests := []struct {
		name string
		opt  db.UpdateVersionOpt
	}{
		{"Set 带 version", db.UpdateVersionOpt{Table: "products", Set: "status = ?, version = ?", Where: "id = ?", Version: 3}},
		{"Set 仅 version", db.UpdateVersionOpt{Table: "products", Set: "version = ?", Where: "id = ?", Version: 3}},
		{"Where 带 version 谓词", db.UpdateVersionOpt{Table: "products", Set: "status = ?", Where: "id = ? AND version >= ?", Version: 3}},
		{"Where 仅 version", db.UpdateVersionOpt{Table: "products", Set: "status = ?", Where: "version = ?", Version: 3}},
		{"大写 VERSION", db.UpdateVersionOpt{Table: "products", Set: "VERSION = ?", Where: "id = ?", Version: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ok, err := db.UpdateWithVersion(t.Context(), sqlDB, tt.opt, 1)
			require.Error(t, err, "version 列由 UpdateWithVersion 全权管理，必须被拒")
			assert.False(t, ok)
			assert.Contains(t, err.Error(), "is managed by this function")
		})
	}
	// 未落库：校验期即拒，驱动不应收到任何 Exec
	assert.NoError(t, mock.ExpectationsWereMet(), "version 列违规必须在校验期拦下，不得下发到驱动")
}
