package dbtest_test

import (
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/cfac120/ganfanon/pkg/db/dbtest"
)

type User struct {
	ID    int64  `db:"id"`
	Name  string `db:"name"`
	Email string `db:"email"`
}

func newMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB, mock
}

func TestVerifyColumns_AllMatch(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"COLUMN_NAME"}).
		AddRow("id").AddRow("name").AddRow("email")
	mock.ExpectQuery("SELECT COLUMN_NAME").WillReturnRows(rows)

	missing, extra, err := dbtest.VerifyColumns[User](sqlDB, "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		t.Errorf("missing = %v, want empty", missing)
	}
	if len(extra) > 0 {
		t.Errorf("extra = %v, want empty", extra)
	}
}

func TestVerifyColumns_MissingColumn(t *testing.T) {
	sqlDB, mock := newMock(t)

	// DB has "age" column but User struct doesn't have db:"age"
	rows := mock.NewRows([]string{"COLUMN_NAME"}).
		AddRow("id").AddRow("name").AddRow("email").AddRow("age")
	mock.ExpectQuery("SELECT COLUMN_NAME").WillReturnRows(rows)

	missing, extra, err := dbtest.VerifyColumns[User](sqlDB, "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 1 || missing[0] != "age" {
		t.Errorf("missing = %v, want [age]", missing)
	}
	if len(extra) > 0 {
		t.Errorf("extra = %v, want empty", extra)
	}
}

func TestVerifyColumns_ExtraTag(t *testing.T) {
	sqlDB, mock := newMock(t)

	// DB has id, name but missing email → struct has extra db:"email"
	rows := mock.NewRows([]string{"COLUMN_NAME"}).
		AddRow("id").AddRow("name")
	mock.ExpectQuery("SELECT COLUMN_NAME").WillReturnRows(rows)

	missing, extra, err := dbtest.VerifyColumns[User](sqlDB, "users")
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		t.Errorf("missing = %v, want empty", missing)
	}
	if len(extra) != 1 || extra[0] != "email" {
		t.Errorf("extra = %v, want [email]", extra)
	}
}

func TestVerifyColumns_EmptyTable(t *testing.T) {
	sqlDB, mock := newMock(t)

	rows := mock.NewRows([]string{"COLUMN_NAME"})
	mock.ExpectQuery("SELECT COLUMN_NAME").WillReturnRows(rows)

	_, _, err := dbtest.VerifyColumns[User](sqlDB, "nonexistent")
	if err == nil {
		t.Fatal("expected error for empty / non-existent table")
	}
}

func TestVerifyColumns_NonStructType(t *testing.T) {
	sqlDB, _ := newMock(t)

	_, _, err := dbtest.VerifyColumns[int](sqlDB, "users")
	if err == nil {
		t.Fatal("expected error for non-struct T")
	}
}

func TestVerifyColumns_NilDB(t *testing.T) {
	_, _, err := dbtest.VerifyColumns[User](nil, "users")
	if err == nil {
		t.Fatal("expected error for nil db")
	}
}
