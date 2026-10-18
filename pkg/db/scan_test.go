package db_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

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

// 0 列结果集：与 ScanValues 同口径，必须作为可判定的边界返回 error，
// 不得静默产出全零值行（rows.Scan 对 0 列 0 目标直接成功）。
func TestScanRows_NoColumns(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{}).AddRow()
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	type Row struct {
		ID int64 `db:"id"`
	}
	var got []*Row
	err = db.ScanRows(rs, &got)
	if err == nil {
		t.Fatal("expected error for zero-column result set, got nil")
	}
	if !strings.Contains(err.Error(), "no columns") {
		t.Errorf("error should mention no columns, got: %v", err)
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
	// 仅平铺 struct：字段含嵌套/嵌入 struct 时必须返回错误。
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

// 放行白名单：time.Time / database/sql.Null* / *time.Time 属"平铺"类型，
// 不得被嵌套检测误拒（业务侧指针字段用于可空列，见 ca-svc CertRecord）。
func TestScanRows_AllowsFlatSQLTypes(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "created_at", "nickname", "deleted_at"}).
		AddRow(1, time.Now(), "n", nil)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	type Row struct {
		ID        int64          `db:"id"`
		CreatedAt time.Time      `db:"created_at"`
		Nickname  sql.NullString `db:"nickname"`
		DeletedAt *time.Time     `db:"deleted_at"`
	}
	var got []*Row
	if err := db.ScanRows(rs, &got); err != nil {
		t.Fatalf("ScanRows: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Nickname.String != "n" || !got[0].Nickname.Valid {
		t.Errorf("nickname = %+v, want valid \"n\"", got[0].Nickname)
	}
	if got[0].DeletedAt != nil {
		t.Errorf("deleted_at = %v, want nil", got[0].DeletedAt)
	}
}

// 未导出字段带 db tag：Scan 目标需取址后 Interface()，reflect 会 panic
// （cannot return value obtained from unexported field）——必须返回 error。
func TestScanRows_RejectsUnexportedTaggedField(t *testing.T) {
	// 未导出字段正是被审对象：此处显式读取一次，避免 unused 静态检查误报
	//（ScanRows 必须在构建期拒绝它，不会把它当 scan 目标读取）。
	fixture := unexportedRow{ID: 1, name: "Alice"}
	if fixture.name != "Alice" {
		t.Fatalf("fixture name = %q, want Alice", fixture.name)
	}

	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"id", "name"}).AddRow(1, "Alice")
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var got []*unexportedRow
	err = db.ScanRows(rs, &got)
	if err == nil {
		t.Fatal("expected error for unexported db-tagged field, got nil")
	}
	if !strings.Contains(err.Error(), "unexported field") {
		t.Errorf("error should mention unexported field, got: %v", err)
	}
}

type unexportedRow struct {
	ID   int64  `db:"id"`
	name string `db:"name"`
}

func TestScanRows_RejectsNonPointerSlice(t *testing.T) {
	// dest 必须为 *[]*T（指向结构体指针切片的指针）。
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

// 0 列结果集：targets[0] 越界会 panic，必须作为可判定的边界返回 error。
func TestScanValues_NoColumns(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{}).AddRow()
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	rs, err := sqlDB.Query("SELECT")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()

	var ids []int64
	err = db.ScanValues(rs, &ids)
	if err == nil {
		t.Fatal("expected error for zero-column result set, got nil")
	}
	if !strings.Contains(err.Error(), "no columns") {
		t.Errorf("error should mention no columns, got: %v", err)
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
	// 用 errors.Is 判定：包装后的 sql.ErrNoRows 也必须被识别。
	if !errors.Is(err, sql.ErrNoRows) {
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
