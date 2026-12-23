//go:build integration

// 迁移文件清单、隔离临时库，以及迁移执行 / down-up 演练连接。

package integration

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/stretchr/testify/require"
)

// migrationFiles 四对迁移文件（组件①固定四对；与 production DDL 严格一致，D14）。
var migrationFiles = []string{
	"../../migrations/000001_create_order_tables.up.sql",
	"../../migrations/000002_create_outbox.up.sql",
	"../../migrations/000003_create_consumer_tables.up.sql",
	"../../migrations/000004_add_outbox_aggregate_pending_index.up.sql",
}

var downFiles = []string{
	"../../migrations/000004_add_outbox_aggregate_pending_index.down.sql",
	"../../migrations/000003_create_consumer_tables.down.sql",
	"../../migrations/000002_create_outbox.down.sql",
	"../../migrations/000001_create_order_tables.down.sql",
}

// DB 创建带纳秒时间戳的隔离临时库，执行全部 up 迁移后返回 *sql.DB（测试结束 DROP DATABASE）。
func DB(t *testing.T) *sql.DB {
	t.Helper()
	InitMySQL(t)

	rootDSN := fmt.Sprintf("root:test@tcp(%s:%d)/?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort)
	rootDB, err := sql.Open("mysql", rootDSN)
	require.NoError(t, err, "connect to MySQL container (root)")
	t.Cleanup(func() { _ = rootDB.Close() })

	dbName := fmt.Sprintf("order_db_test_%d", time.Now().UnixNano())
	_, err = rootDB.ExecContext(context.Background(),
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", dbName))
	require.NoError(t, err, "create test database")
	t.Cleanup(func() {
		_, _ = rootDB.ExecContext(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	})

	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, dbName)
	migrateDB, err := sql.Open("mysql", dsn+"&multiStatements=true")
	require.NoError(t, err, "connect for migrations")
	RunMigrations(t, migrateDB, migrationFiles...)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err, "connect to test database")
	t.Cleanup(func() { _ = testDB.Close() })
	return testDB
}

// RunMigrations 逐文件执行迁移 SQL（不依赖 golang-migrate CLI，D14）。
func RunMigrations(t *testing.T, database *sql.DB, paths ...string) {
	t.Helper()
	for _, path := range paths {
		sqlBytes, err := os.ReadFile(path)
		require.NoErrorf(t, err, "read migration %s", path)
		_, err = database.ExecContext(context.Background(), string(sqlBytes))
		require.NoErrorf(t, err, "execute migration %s", path)
	}
}

// MigrationConn 打开 multiStatements 迁移专用连接（down/up 演练用；业务连接不开多语句）。
func MigrationConn(t *testing.T, database *sql.DB) *sql.DB {
	t.Helper()
	var dbName string
	require.NoError(t, database.QueryRowContext(context.Background(), `SELECT DATABASE()`).Scan(&dbName))
	dsn := fmt.Sprintf("root:test@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC&multiStatements=true",
		mysqlHost, mysqlPort, dbName)
	conn, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
