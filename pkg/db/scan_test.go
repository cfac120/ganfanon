package db_test

import (
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/cfac120/ganfanon/pkg/db"
)

type User struct {
	ID    int64  `db:"id"`
	Name  string `db:"name"`
	Email string `db:"email"`
}

func TestScanRows_MapsColumnByTag(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name", "email"}).
		AddRow(1, "Alice", "alice@test.com")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("len = %d, want 1", len(users))
	}
	if users[0].ID != 1 || users[0].Name != "Alice" || users[0].Email != "alice@test.com" {
		t.Errorf("unexpected user: %+v", users[0])
	}
}

func TestScanRows_MultipleRows(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name", "email"}).
		AddRow(1, "Alice", "alice@test.com").
		AddRow(2, "Bob", "bob@123.com").
		AddRow(3, "Tom", "tom@abc.com")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("len = %d, want 3", len(users))
	}
	ids := map[int64]bool{}
	for _, u := range users {
		ids[u.ID] = true
	}
	if len(ids) != 3 {
		t.Error("IDs should be unique")
	}
}

func TestScanRows_EmptyResult(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name", "email"})
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if len(users) != 0 {
		t.Errorf("len = %d, want 0", len(users))
	}
}

func TestScanRows_ColumnOrderIndependent(t *testing.T) {
	sqlDB, mock := newMock(t)

	// 列顺序与 struct 字段声明顺序不同
	rows := mock.NewRows([]string{"email", "id", "name"}).
		AddRow("alice@test.com", 1, "Alice")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if users[0].ID != 1 || users[0].Name != "Alice" || users[0].Email != "alice@test.com" {
		t.Errorf("column-order independence failed: %+v", users[0])
	}
}

func TestScanRows_ExtraColumnIgnored(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name", "email", "extra_col"}).
		AddRow(1, "Alice", "alice@test.com", "ignored")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if users[0].ID != 1 || users[0].Name != "Alice" {
		t.Errorf("extra column should be ignored: %+v", users[0])
	}
}

func TestScanRows_MissingColumnZeroValue(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id"}).AddRow(42)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var users []*User
	if err := db.ScanRows(rs, &users); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if users[0].ID != 42 {
		t.Errorf("ID = %d, want 42", users[0].ID)
	}
	if users[0].Name != "" {
		t.Errorf("Name = %q, want empty (zero value)", users[0].Name)
	}
}

func TestScanRows_RejectsNestedStruct(t *testing.T) {
	// D5 约束：仅平铺 struct，字段含嵌套/嵌入 struct 时必须返回错误。
	// time.Time 和 database/sql.Null* 是允许的平铺类型，不触发嵌套拒绝。
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name"}).AddRow(1, "Alice")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	type Address struct {
		City string `db:"city"`
	}
	type UserWithAddress struct {
		ID      int64   `db:"id"`
		Name    string  `db:"name"`
		Address Address // 嵌套 struct — 应被拒绝
	}
	var users []*UserWithAddress
	err = db.ScanRows(rs, &users)
	if err == nil {
		t.Fatal("expected error for nested struct, got nil")
	}
}

func TestScanRows_RejectsNonPointerSlice(t *testing.T) {
	// D5 约束：dest 必须为 *[]*T（指向结构体指针切片的指针）。
	// nil dest 在运行时被检测并返回错误。
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name"}).AddRow(1, "Alice")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var dest *[]*User // nil（非指针切片）
	err = db.ScanRows(rs, dest)
	if err == nil {
		t.Fatal("expected error for nil dest, got nil")
	}
}

func TestScanRows_UntaggedField(t *testing.T) {
	sqlDB, mock := newMock(t)

	// 查询返回 id, name, email 三列，struct 只有 id, name 有 db: tag
	rows := mock.NewRows([]string{"id", "name", "email"}).
		AddRow(1, "Alice", "alice@test.com")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	type Partial struct {
		ID    int64  `db:"id"`
		Name  string `db:"name"`
		Email string // 无 db: tag，不被映射
	}
	var results []*Partial
	if err := db.ScanRows(rs, &results); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("len = %d, want 1", len(results))
	}
	if results[0].ID != 1 || results[0].Name != "Alice" {
		t.Errorf("tagged fields: ID=%d Name=%q", results[0].ID, results[0].Name)
	}
	if results[0].Email != "" {
		t.Errorf("untagged field Email = %q, want empty (zero value)", results[0].Email)
	}
}

// ---------- ScanValues tests ----------

func TestScanValues_Int64Slice(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id"}).
		AddRow(1).AddRow(2).AddRow(3)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var ids []int64
	if err := db.ScanValues(rs, &ids); err != nil {
		t.Fatalf("ScanValues: %v", err)
	}
	if len(ids) != 3 {
		t.Fatalf("len = %d, want 3", len(ids))
	}
	if ids[0] != 1 || ids[1] != 2 || ids[2] != 3 {
		t.Errorf("unexpected ids: %v", ids)
	}
}

func TestScanValues_StringSlice(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"name"}).
		AddRow("Alice").AddRow("Bob")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, _ := sqlDB.Query("SELECT")
	defer func() { _ = rs.Close() }()

	var names []string
	if err := db.ScanValues(rs, &names); err != nil {
		t.Fatalf("ScanValues: %v", err)
	}
	if len(names) != 2 {
		t.Fatalf("len = %d, want 2", len(names))
	}
}

func TestScanValues_ExtraColumnsIgnored(t *testing.T) {
	sqlDB, mock := newMock(t)

	// SELECT id, name, email — 只有第一列被扫描
	rows := mock.NewRows([]string{"id", "name", "email"}).
		AddRow(1, "Alice", "alice@test.com")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, _ := sqlDB.Query("SELECT")
	defer func() { _ = rs.Close() }()

	var ids []int64
	if err := db.ScanValues(rs, &ids); err != nil {
		t.Fatalf("ScanValues: %v", err)
	}
	if ids[0] != 1 {
		t.Errorf("id = %d, want 1", ids[0])
	}
}

func TestScanValues_EmptyResult(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id"})
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, _ := sqlDB.Query("SELECT")
	defer func() { _ = rs.Close() }()

	var ids []int64
	if err := db.ScanValues(rs, &ids); err != nil {
		t.Fatalf("ScanValues: %v", err)
	}
	if len(ids) != 0 {
		t.Errorf("len = %d, want 0", len(ids))
	}
}

func TestScanValues_NilRows(t *testing.T) {
	var ids []int64
	err := db.ScanValues(nil, &ids)
	if err == nil {
		t.Fatal("expected error for nil rows")
	}
}

func TestScanValues_NilDest(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id"}).AddRow(1)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, _ := sqlDB.Query("SELECT")
	defer func() { _ = rs.Close() }()

	err := db.ScanValues[int64](rs, nil)
	if err == nil {
		t.Fatal("expected error for nil dest")
	}
}

// ---------- ScanValue tests ----------

func TestScanValue_Int64(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"count"}).AddRow(42)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	row := sqlDB.QueryRow("SELECT")
	var count int64
	if err := db.ScanValue(row, &count); err != nil {
		t.Fatalf("ScanValue: %v", err)
	}
	if count != 42 {
		t.Errorf("count = %d, want 42", count)
	}
}

func TestScanValue_String(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"name"}).AddRow("Alice")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	row := sqlDB.QueryRow("SELECT")
	var name string
	if err := db.ScanValue(row, &name); err != nil {
		t.Fatalf("ScanValue: %v", err)
	}
	if name != "Alice" {
		t.Errorf("name = %q, want Alice", name)
	}
}

func TestScanValue_ErrNoRows(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"name"}) // 无数据行
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	row := sqlDB.QueryRow("SELECT")
	var name string
	err := db.ScanValue(row, &name)
	if err != sql.ErrNoRows {
		t.Fatalf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestScanValue_DestNil(t *testing.T) {
	sqlDB, _ := newMock(t)

	row := sqlDB.QueryRow("SELECT 1")
	err := db.ScanValue[string](row, nil)
	if err == nil {
		t.Fatal("expected error for nil dest")
	}
}

func TestScanValue_NilRow(t *testing.T) {
	var name string
	err := db.ScanValue(nil, &name)
	if err == nil {
		t.Fatal("expected error for nil row")
	}
}

// newMock returns a sql.DB with sqlmock for query simulation.
func newMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB, mock
}
