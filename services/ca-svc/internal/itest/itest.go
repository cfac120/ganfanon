//go:build integration

// Package itest 收敛 ca-svc 两模块集成测试的同构 testcontainers 样板（MR102）。
// 此前 certificate / contract 两个 _test 包各自维护一套 MySQL 容器启动、隔离建库、
// 迁移执行与 skip 入口（contract 侧注释自认「样板复制证书模块」）——镜像钉版、
// 服务端时区、wait-for 日志串等口径双处维护、易改一漏一。本包为唯一承载点，
// 两模块集成测试只传自己的迁移清单与专属资源（如 Redis）。
//
// 仅 -tags=integration 编译；常规 build/vet/test 不含本包（同两模块 integration_test.go）。
package itest

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// 容器连接信息：首次调用 InitMySQL 时从 testcontainers 获取并缓存，整个测试进程共享一套。
// testcontainers 的 ryuk 容器在 go test 进程退出后自动清理，无需显式 Stop；
// 容器句柄不作包级保引用（MR117：原 mysqlContainer/redisContainer 变量仅写不读）。
var (
	mysqlOnce sync.Once
	mysqlErr  error
	mysqlHost string
	mysqlPort int
	redisOnce sync.Once
	redisErr  error
	redisHost string
	redisPort int
)

// InitMySQL 启动共享 MySQL 8.4 容器（幂等，sync.Once 保证并行用例也只启动一次）。
// 与本地 compose / helm 同口径钉死服务端时区 UTC（--default-time-zone=+00:00）：
// 集成链的 store 写入时间列均取应用侧时钟（GC56 ③），但时钟假设仍须与生产一致
// （D10 / 镜像默认 TZ 在带 TZ 注入的宿主上会跟着漂移）。
func InitMySQL(t *testing.T) {
	t.Helper()
	mysqlOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "mysql:8.4",
			Cmd:          []string{"--default-time-zone=+00:00"},
			ExposedPorts: []string{"3306/tcp"},
			Env: map[string]string{
				"MYSQL_ROOT_PASSWORD": "test",
				"MYSQL_USER":          "test",
				"MYSQL_PASSWORD":      "test",
				"MYSQL_DATABASE":      "test",
			},
			WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").
				WithStartupTimeout(60 * time.Second),
		}
		container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req,
			Started:          true,
		})
		if err != nil {
			mysqlErr = err
			return
		}
		mysqlHost, mysqlErr = container.Host(ctx)
		if mysqlErr != nil {
			return
		}
		p, err := container.MappedPort(ctx, "3306/tcp")
		if err != nil {
			mysqlErr = err
			return
		}
		mysqlPort, mysqlErr = strconv.Atoi(p.Port())
	})
	require.NoError(t, mysqlErr, "start MySQL container")
}

// InitRedis 启动共享 Redis 8.4 容器（幂等；仅证书模块 CRL 链路需要）。
func InitRedis(t *testing.T) {
	t.Helper()
	redisOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "redis:8.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor: wait.ForLog("Ready to accept connections").
				WithStartupTimeout(30 * time.Second),
		}
		container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req,
			Started:          true,
		})
		if err != nil {
			redisErr = err
			return
		}
		redisHost, redisErr = container.Host(ctx)
		if redisErr != nil {
			return
		}
		p, err := container.MappedPort(ctx, "6379/tcp")
		if err != nil {
			redisErr = err
			return
		}
		redisPort, redisErr = strconv.Atoi(p.Port())
	})
	require.NoError(t, redisErr, "start Redis container")
}

// SkipIfShort 是集成测试的统一 skip 入口：make test 默认带 -short，
// 只有显式 go test -tags=integration（不带 -short）才会执行。
func SkipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// MySQLDSN 返回共享容器的 root DSN（charset/parseTime/timeout/loc 口径原样保留）。
func MySQLDSN(t *testing.T, dbName string) string {
	t.Helper()
	InitMySQL(t)
	return fmt.Sprintf("root:test@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort, dbName)
}

// DB 从共享 MySQL 容器创建带纳秒时间戳的隔离测试数据库，执行 migrations 列出的迁移文件
// （相对调用包目录的路径，如 ../../migrations/000001_create_certificates.up.sql）后返回
// *sql.DB。测试结束自动 DROP DATABASE。
func DB(t *testing.T, migrations ...string) *sql.DB {
	t.Helper()
	InitMySQL(t)

	// root 用于建库/删库（MYSQL_USER 仅有单库权限）
	rootDSN := fmt.Sprintf("root:test@tcp(%s:%d)/?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort)
	rootDB, err := sql.Open("mysql", rootDSN)
	require.NoError(t, err, "connect to MySQL container (root)")
	t.Cleanup(func() { _ = rootDB.Close() })

	dbName := fmt.Sprintf("ca_db_test_%d", time.Now().UnixNano())
	_, err = rootDB.ExecContext(context.Background(),
		fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", dbName))
	require.NoError(t, err, "create test database")
	t.Cleanup(func() {
		_, _ = rootDB.ExecContext(context.Background(),
			fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", dbName))
	})

	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, dbName)

	// 迁移专用连接：multiStatements 保留为样板统一项（合并原 000003 后各迁移文件均为单条 DDL）；
	// 应用连接不开该参数，避免多语句干扰业务查询（同 user-svc 集成样板）。
	migrateDB, err := sql.Open("mysql", dsn+"&multiStatements=true")
	require.NoError(t, err, "connect for migrations")
	RunMigrations(t, migrateDB, migrations...)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err, "connect to test database")
	t.Cleanup(func() { _ = testDB.Close() })

	return testDB
}

// RunMigrations 读取迁移 SQL 文件并逐条执行。不依赖 golang-migrate CLI，
// 直接执行 SQL 保证与生产 DDL 严格一致。
func RunMigrations(t *testing.T, database *sql.DB, paths ...string) {
	t.Helper()
	for _, path := range paths {
		sqlBytes, err := os.ReadFile(path)
		require.NoErrorf(t, err, "read migration %s", path)
		_, err = database.ExecContext(context.Background(), string(sqlBytes))
		require.NoErrorf(t, err, "execute migration %s", path)
	}
}

// Redis 从共享 Redis 容器创建连接，测试前 FLUSHDB 清空当前 db。
func Redis(t *testing.T) *redis.Client {
	t.Helper()
	InitRedis(t)

	rdb := redis.NewClient(&redis.Options{
		Addr: fmt.Sprintf("%s:%d", redisHost, redisPort),
	})
	require.NoError(t, rdb.Ping(context.Background()).Err(), "connect to Redis container")
	t.Cleanup(func() { _ = rdb.Close() })

	require.NoError(t, rdb.FlushDB(context.Background()).Err(), "flush Redis test db")
	return rdb
}
