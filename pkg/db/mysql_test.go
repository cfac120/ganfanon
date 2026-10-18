package db_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/logger"
)

// cancelledCtx 返回已取消的 ctx：驱动在拨号前短路（net.Dialer 先查 ctx.Done），
// 探活失败用例因此不再依赖「宿主 13306 端口无监听」这一外部状态，
// 同时覆盖 ctx 取消路径。脱敏断言仍走同一条 ping 失败分支。
func cancelledCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// newTestLogger 初始化 development logger 并把「复用全局态」的复位交给 t.Cleanup：
// 用例提前 t.Fatal 也不会留下指向已删除临时目录的进程级 logger。
func newTestLogger(t *testing.T) func() {
	t.Helper()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
	return cleanup
}

func TestNewMySQL_PingFailure(t *testing.T) {
	newTestLogger(t)

	_, err := db.NewMySQL(cancelledCtx(t), "root:bad@tcp(127.0.0.1:13306)/testdb?parseTime=true")
	if err == nil {
		t.Fatal("expected error for cancelled ctx")
	}
	if !strings.Contains(err.Error(), "pkg/db: ping") {
		t.Errorf("error should wrap ping failure, got: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error should wrap context.Canceled, got: %v", err)
	}
}

func TestNewMySQL_NilCtx(t *testing.T) {
	// 故意传 nil ctx（经变量而非字面量，避免 SA1012 只认字面量 nil 的告警）：
	// 入参校验必须先于 context.WithTimeout，否则调用方拿到的是 panic 而非 error。
	var ctx context.Context
	_, err := db.NewMySQL(ctx, "root:bad@tcp(127.0.0.1:13306)/testdb")
	if err == nil || !strings.Contains(err.Error(), "ctx is nil") {
		t.Errorf("expected \"ctx is nil\" error, got: %v", err)
	}
}

// DSN 解析失败：sql.Open 阶段即返回错误（mysql 驱动实现 OpenConnector），不触网。
func TestNewMySQL_InvalidDSN(t *testing.T) {
	_, err := db.NewMySQL(t.Context(), "no-slash-dsn")
	if err == nil {
		t.Fatal("expected error for invalid DSN")
	}
	if !strings.Contains(err.Error(), "pkg/db: sql.Open") {
		t.Errorf("error should wrap sql.Open failure, got: %v", err)
	}
}

func TestNewMySQL_PingFailureLogsError(t *testing.T) {
	logDir := t.TempDir()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(logDir))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})

	_, err := db.NewMySQL(cancelledCtx(t), "root:hunter2@tcp(127.0.0.1:13306)/testdb?parseTime=true")
	if err == nil {
		t.Fatal("expected error")
	}

	// Sync 后读取日志文件，断言 ERROR 日志内容
	cleanup()

	dsnPrefix := readErrorLogField(t, logDir, "mysql ping failed", "dsn_prefix")
	if strings.Contains(dsnPrefix, "hunter2") {
		t.Errorf("dsn_prefix leaks password: %s", dsnPrefix)
	}
}

// 口令含 '@' 时脱敏必须以最后一个 '@' 为 userinfo 结束符，
// 否则口令残余与主机一并落入日志。
func TestNewMySQL_PingFailureMasksPasswordWithAt(t *testing.T) {
	logDir := t.TempDir()
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(logDir))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})

	_, err := db.NewMySQL(cancelledCtx(t), "root:p@ssw0rd@tcp(127.0.0.1:13306)/testdb?parseTime=true")
	if err == nil {
		t.Fatal("expected error")
	}
	cleanup()

	dsnPrefix := readErrorLogField(t, logDir, "mysql ping failed", "dsn_prefix")
	if strings.Contains(dsnPrefix, "ssw0rd") || strings.Contains(dsnPrefix, "ss@tcp") {
		t.Errorf("dsn_prefix leaks password: %s", dsnPrefix)
	}
}

// DSN 参数口径（charset / parseTime / loc=UTC / dial timeout）回归保护。
func TestMySQLDSN_Parameters(t *testing.T) {
	dsn := db.MySQLDSN("u", "p", "dbhost", 3306, "user_db")
	for _, want := range []string{
		"u:p@tcp(dbhost:3306)/user_db",
		"charset=utf8mb4", "parseTime=true", "timeout=5s", "loc=UTC",
	} {
		if !strings.Contains(dsn, want) {
			t.Errorf("dsn %q missing %q", dsn, want)
		}
	}
}

// readErrorLogField 从 development 文件落点取首条匹配 msg 的 ERROR 日志的指定字段。
func readErrorLogField(t *testing.T, logDir, msg, field string) string {
	t.Helper()

	f, err := os.Open(filepath.Join(logDir, "test_svc_log.json"))
	if err != nil {
		t.Fatalf("open log file: %v", err)
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var entry map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			continue
		}
		if entry["level"] != "error" || entry["msg"] != msg {
			continue
		}
		v, ok := entry[field].(string)
		if !ok {
			t.Fatalf("%s field missing in log entry", field)
		}
		return v
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan log file: %v", err)
	}
	t.Fatalf("expected ERROR log %q not found", msg)
	return ""
}
