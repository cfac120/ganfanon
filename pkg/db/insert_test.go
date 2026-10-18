package db_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/db"
)

// 验证 SQL 生成正确：列名来自 db: tag，占位符数量一致，参数值正确。
func TestInsertRow_GeneratesCorrectSQL(t *testing.T) {
	sqlDB, mock := newMock(t)

	// 使用单 struct 内联定义，精确控制字段和预期 SQL
	type Product struct {
		ID   int64  `db:"id"`
		Name string `db:"name"`
	}
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO products (id, name) VALUES (?,?)")).
		WithArgs(int64(1), "Teacup").
		WillReturnResult(sqlmock.NewResult(1, 1))

	p := Product{ID: 1, Name: "Teacup"}
	ctx := t.Context()
	res, err := db.InsertRow(ctx, sqlDB, "products", &p)
	require.NoError(t, err)
	assert.NotNil(t, res)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}

// 验证返回的 sql.Result 的 LastInsertId 正确。
func TestInsertRow_ReturnsLastInsertID(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectExec("INSERT INTO users").
		WillReturnResult(sqlmock.NewResult(42, 1))

	u := User{ID: 1, Name: "Alice", Email: "alice@test.com"}
	ctx := t.Context()
	res, err := db.InsertRow(ctx, sqlDB, "users", &u)
	require.NoError(t, err)

	id, err := res.LastInsertId()
	require.NoError(t, err)
	assert.Equal(t, int64(42), id)
}

// struct 含无 db: tag 的字段：SQL 不含该列，也不作为参数。
func TestInsertRow_SkipsUntaggedFields(t *testing.T) {
	sqlDB, mock := newMock(t)

	// Order 有 4 个字段，但 notes 无 db: tag，应被跳过
	// SQL 应仅含 (id, user_id, total) 三列
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO orders (id, user_id, total) VALUES (?,?,?)")).
		WithArgs(int64(1), int64(100), float64(99.99)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	type Order struct {
		ID     int64   `db:"id"`
		UserID int64   `db:"user_id"`
		Total  float64 `db:"total"`
		Notes  string  // 无 db: tag — 应被跳过
	}
	o := Order{ID: 1, UserID: 100, Total: 99.99, Notes: "gift wrap"}
	ctx := t.Context()
	res, err := db.InsertRow(ctx, sqlDB, "orders", &o)
	require.NoError(t, err)
	assert.NotNil(t, res)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}

// 传入 nil src → 返回 error（不 panic）。
// 泛型签名已保证编译期指针约束，运行时 nil 指针仍需安全处理。
func TestInsertRow_NilSrcReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	ctx := t.Context()
	_, err := db.InsertRow[User](ctx, sqlDB, "users", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pkg/db: InsertRow")
}

// 边界条件: 传入 nil *sql.DB → 返回 error（不 panic）。
func TestInsertRow_NilDBReturnsError(t *testing.T) {
	u := User{ID: 1, Name: "Alice"}
	ctx := t.Context()
	_, err := db.InsertRow(ctx, nil, "users", &u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "db is nil")
}

// 边界条件: 泛型 T 为非 struct 类型 → 编译期已约束，此处验证运行时错误信息。
func TestInsertRow_NonStructTypeReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	ctx := t.Context()
	v := 42
	_, err := db.InsertRow(ctx, sqlDB, "users", &v) // int is not a struct
	require.Error(t, err)
	assert.Contains(t, err.Error(), "T must be a struct")
}

// 边界条件: struct 所有字段无 db: tag 或均为 db:"-" → 返回 error。
func TestInsertRow_NoTaggedFieldsReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	type Untagged struct {
		A string
		B int64
	}
	u := Untagged{A: "x", B: 1}
	ctx := t.Context()
	_, err := db.InsertRow(ctx, sqlDB, "t", &u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no db:-tagged non-zero fields")
}

// 边界条件: table 为空字符串 → 返回 error。
func TestInsertRow_EmptyTableReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	u := User{ID: 1, Name: "Alice"}
	ctx := t.Context()
	_, err := db.InsertRow(ctx, sqlDB, "", &u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "table must not be empty")
}

// 边界条件: table 含有非法字符（非标识符）→ 返回 error。
func TestInsertRow_InvalidTableNameReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	u := User{ID: 1, Name: "Alice"}
	ctx := t.Context()
	_, err := db.InsertRow(ctx, sqlDB, "users; DROP TABLE users", &u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid table name")
}

// 零值跳过: 零值字段（零值 time.Time / nil 指针 / 空串）不出现在 SQL 中，
// 对应列交由数据库默认值填充（如 TIMESTAMP DEFAULT CURRENT_TIMESTAMP）。
func TestInsertRow_SkipsZeroValueFields(t *testing.T) {
	sqlDB, mock := newMock(t)

	type Cert struct {
		CertID    string     `db:"cert_id"`
		Status    string     `db:"status"`
		Reason    *string    `db:"reason"`     // nil → 跳过
		RevokedAt *time.Time `db:"revoked_at"` // nil → 跳过
		IssuedAt  time.Time  `db:"issued_at"`
		CreatedAt time.Time  `db:"created_at"`
		UpdatedAt time.Time  `db:"updated_at"` // time.Time 零值 → 跳过
	}

	now := time.Now()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO certificates (cert_id, status, issued_at, created_at) VALUES (?,?,?,?)")).
		WithArgs("CERT-x", "active", now, now).
		WillReturnResult(sqlmock.NewResult(1, 1))

	c := Cert{CertID: "CERT-x", Status: "active", IssuedAt: now, CreatedAt: now}
	ctx := t.Context()
	res, err := db.InsertRow(ctx, sqlDB, "certificates", &c)
	require.NoError(t, err)
	assert.NotNil(t, res)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}

// 零值跳过边界: 所有 db: 标签字段均为零值 → 无列可插 → 返回 error。
func TestInsertRow_AllZeroFieldsReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	type AllZero struct {
		A string    `db:"a"`
		B time.Time `db:"b"`
	}
	u := AllZero{}
	ctx := t.Context()
	_, err := db.InsertRow(ctx, sqlDB, "t", &u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no db:-tagged non-zero fields")
}

// 列名与表名同口径校验，tag 含非法标识符即拒绝（不得裸拼进 SQL）。
func TestInsertRow_InvalidColumnNameReturnsError(t *testing.T) {
	sqlDB, _ := newMock(t)

	type Evil struct {
		ID int64 `db:"id; DROP TABLE users"`
	}
	e := Evil{ID: 1}
	_, err := db.InsertRow(t.Context(), sqlDB, "users", &e)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid column name")
}

// 未导出字段带 db tag：reflect 取值后 Interface() 会 panic
// （cannot return value obtained from unexported field），必须返回 error。
// 字段为零值时同样报错——不得因「零值跳过」把同一结构体的问题变成时隐时现的 panic。
func TestInsertRow_RejectsUnexportedTaggedField(t *testing.T) {
	t.Run("non_zero", func(t *testing.T) {
		sqlDB, mock := newMock(t)

		src := unexportedField{Tabled: 1, hidden: "x"}
		_, err := db.InsertRow(t.Context(), sqlDB, "users", &src)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unexported field")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("zero", func(t *testing.T) {
		sqlDB, mock := newMock(t)

		src := unexportedField{Tabled: 1} // hidden 为零值：也必须报错
		_, err := db.InsertRow(t.Context(), sqlDB, "users", &src)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unexported field")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// unexportedField 供 TestInsertRow_RejectsUnexportedTaggedField 使用（低层结构体定义）。
type unexportedField struct {
	Tabled int64  `db:"id"`
	hidden string `db:"name"`
}

// InsertRow 与 ScanRows 同口径：嵌套 struct 字段一律在校验期拒绝
// （time.Time / sql.Null* 族除外），不得把整个 struct 值塞进参数等到 exec 期才报错。
func TestInsertRow_RejectsNestedStruct(t *testing.T) {
	sqlDB, mock := newMock(t)

	type Nested struct {
		Name string
	}
	type Row struct {
		ID     int64  `db:"id"`
		Detail Nested `db:"detail"`
	}
	_, err := db.InsertRow(t.Context(), sqlDB, "users", &Row{ID: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nested struct")
	// 校验先于 Exec：不得带病触达数据库。
	require.NoError(t, mock.ExpectationsWereMet())
}

// 事务内写入: InsertRow 接受 *sql.Tx（Execer 接口，配合 WithTx 用于
// 多表事务插入场景，如注册同事务写 users + user_roles）。
func TestInsertRow_WorksWithinTx(t *testing.T) {
	sqlDB, mock := newMock(t)

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO users (id, name) VALUES (?,?)")).
		WithArgs(int64(1), "Alice").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	tx, err := sqlDB.Begin()
	require.NoError(t, err)

	u := User{ID: 1, Name: "Alice"}
	res, err := db.InsertRow(t.Context(), tx, "users", &u)
	require.NoError(t, err)
	assert.NotNil(t, res)
	require.NoError(t, tx.Commit())

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}
