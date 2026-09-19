package db_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
)

func TestNewMySQL_PingFailure(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	defer cleanup()

	_, err := db.NewMySQL("root:bad@tcp(127.0.0.1:13306)/testdb?parseTime=true")
	if err == nil {
		t.Fatal("expected error for unreachable host")
	}
	if !strings.Contains(err.Error(), "pkg/db: ping") {
		t.Errorf("error should wrap ping failure, got: %v", err)
	}
}

func TestNewMySQL_PingFailureLogsError(t *testing.T) {
	logDir := t.TempDir()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(logDir))

	_, err := db.NewMySQL("root:hunter2@tcp(127.0.0.1:13306)/testdb?parseTime=true")
	if err == nil {
		t.Fatal("expected error")
	}

	// Sync 后读取日志文件，断言 ERROR 日志内容
	cleanup()

	f, err := os.Open(filepath.Join(logDir, "test_svc_log.json"))
	if err != nil {
		t.Fatalf("open log file: %v", err)
	}
	defer func() { _ = f.Close() }()

	var found bool
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			continue
		}
		if entry["level"] != "error" || entry["msg"] != "mysql ping failed" {
			continue
		}
		found = true

		dsnPrefix, ok := entry["dsn_prefix"].(string)
		if !ok {
			t.Fatal("dsn_prefix field missing in log entry")
		}
		if strings.Contains(dsnPrefix, "hunter2") {
			t.Errorf("dsn_prefix leaks password: %s", dsnPrefix)
		}
		break
	}
	if !found {
		t.Fatal("expected ERROR log 'mysql ping failed' not found")
	}
}
