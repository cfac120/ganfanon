package db

import (
	"database/sql"
	"testing"
)

// 池参数回归。MaxIdleConns / ConnMaxLifetime / ConnMaxIdleTime 不在
// sql.DBStats 中暴露，此处断言可读回的 MaxOpenConnections；四项由
// applyPoolDefaults 单点维护，改值必须同步本测试。
func TestApplyPoolDefaults_MaxOpenConns(t *testing.T) {
	sqlDB, err := sql.Open("mysql", "u:p@tcp(127.0.0.1:1)/db")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	applyPoolDefaults(sqlDB)

	if got := sqlDB.Stats().MaxOpenConnections; got != 25 {
		t.Errorf("MaxOpenConnections = %d, want 25 (D1)", got)
	}
}
