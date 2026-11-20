package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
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

// TestLogError_LoggerNotInitialized 锁 D8：日志组件未就绪时错误旁路不得 panic。
func TestLogError_LoggerNotInitialized(t *testing.T) {
	prev := logger.Current()
	logger.Reset()
	t.Cleanup(func() {
		if prev != nil {
			logger.SetTestLogger(prev)
			return
		}
		logger.Reset()
	})

	logError(context.Background(), "tx rollback failed")
}
