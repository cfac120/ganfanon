//go:build integration

// Package integration 收敛 payment-svc 集成测试：testcontainers 样板（本文件）：
// 官方 mysql:8.4 / redis:8.4-alpine（禁 bitnami，2025-08-28 起历史 tag 下架）+
// 按需启动的官方 apache/kafka:4.2.0（仅 HealthReadiness 用例，其余不付 Kafka 启动成本）。
// 镜像 tag 与 docker-compose.infra.yml 完全一致（INF1）。
//
// 仅 -tags=integration 编译；常规 build/vet/test 不含本包。
package integration

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

var (
	mysqlOnce sync.Once
	mysqlErr  error
	mysqlHost string
	mysqlPort int

	redisOnce sync.Once
	redisErr  error
	redisHost string
	redisPort int

	kafkaOnce   sync.Once
	kafkaErr    error
	kafkaAddr   string
	kafkaHandle testcontainers.Container
)

// SkipIfShort 是集成测试的统一 skip 入口：make test 默认带 -short，
// 只有显式 go test -tags=integration（不带 -short）才会执行。
func SkipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// InitMySQL 启动共享 MySQL 8.4 容器（幂等）。服务端时区钉死 UTC（D10 / GC56 ④，
// 与 compose / helm 同口径）。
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
			},
			WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").
				WithStartupTimeout(60 * time.Second),
		}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			mysqlErr = err
			return
		}
		mysqlHost, mysqlErr = c.Host(ctx)
		if mysqlErr != nil {
			return
		}
		p, err := c.MappedPort(ctx, "3306/tcp")
		if err != nil {
			mysqlErr = err
			return
		}
		mysqlPort, mysqlErr = strconv.Atoi(p.Port())
	})
	require.NoError(t, mysqlErr, "start MySQL container")
}

// DB 从共享 MySQL 容器创建带纳秒时间戳的隔离测试数据库，执行 migrations 列出的迁移文件
// （相对调用包目录的路径）后返回 *sql.DB。测试结束自动 DROP DATABASE。
func DB(t *testing.T, migrations ...string) *sql.DB {
	t.Helper()
	InitMySQL(t)

	rootDSN := fmt.Sprintf("root:test@tcp(%s:%d)/?charset=utf8mb4&parseTime=true&timeout=5s&loc=UTC",
		mysqlHost, mysqlPort)
	rootDB, err := sql.Open("mysql", rootDSN)
	require.NoError(t, err, "connect to MySQL container (root)")
	t.Cleanup(func() { _ = rootDB.Close() })

	dbName := fmt.Sprintf("payment_db_test_%d", time.Now().UnixNano())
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
	RunMigrations(t, migrateDB, migrations...)
	require.NoError(t, migrateDB.Close())

	testDB, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err, "connect to test database")
	t.Cleanup(func() { _ = testDB.Close() })
	return testDB
}

// RunMigrations 读取迁移 SQL 文件并逐条执行（不依赖 golang-migrate CLI，
// 直接执行 SQL 保证与生产 DDL 严格一致，D14）。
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
	redisOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "redis:8.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   wait.ForLog("Ready to accept connections").WithStartupTimeout(30 * time.Second),
		}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			redisErr = err
			return
		}
		redisHost, redisErr = c.Host(ctx)
		if redisErr != nil {
			return
		}
		p, err := c.MappedPort(ctx, "6379/tcp")
		if err != nil {
			redisErr = err
			return
		}
		redisPort, redisErr = strconv.Atoi(p.Port())
	})
	require.NoError(t, redisErr, "start Redis container")

	rdb := redis.NewClient(&redis.Options{Addr: fmt.Sprintf("%s:%d", redisHost, redisPort)})
	require.NoError(t, rdb.Ping(context.Background()).Err(), "connect to Redis container")
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.FlushDB(context.Background()).Err(), "flush Redis test db")
	return rdb
}

// InitKafka 按需启动官方 apache/kafka:4.2.0（KRaft 单节点，仅 HealthReadiness 调用）。
// 占宿主空闲端口固定映射：apache 镜像的 advertised.listeners 为静态配置，
// 广告地址须与宿主映射端口一致（客户端从 metadata 取回）。
// 返回 handle 供 H5 用例 Stop / Start 验证 readiness 切换。
func InitKafka(t *testing.T) testcontainers.Container {
	t.Helper()
	kafkaOnce.Do(func() {
		ctx := context.Background()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			kafkaErr = err
			return
		}
		hostPort := l.Addr().(*net.TCPAddr).Port
		if cerr := l.Close(); cerr != nil {
			// 与 mysql / redis 分支同口径：错误写 kafkaErr 后 return，不在 Once 内 require
			// （Once 内 require 只作用于当前 t，其它用例会拿到空地址、以难懂的错误失败）。
			kafkaErr = fmt.Errorf("release probe port %d: %w", hostPort, cerr)
			return
		}

		req := testcontainers.ContainerRequest{
			Image:        "apache/kafka:4.2.0",
			ExposedPorts: []string{"9092/tcp"},
			Env: map[string]string{
				"KAFKA_NODE_ID":                                  "0",
				"KAFKA_PROCESS_ROLES":                            "broker,controller",
				"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "0@localhost:9093",
				"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CONTROLLER://:9093",
				"KAFKA_ADVERTISED_LISTENERS":                     fmt.Sprintf("PLAINTEXT://localhost:%d", hostPort),
				"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
				"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
				"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
				"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
				"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
			},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.PortBindings = network.PortMap{
					network.MustParsePort("9092/tcp"): []network.PortBinding{{HostIP: netip.IPv4Unspecified(), HostPort: strconv.Itoa(hostPort)}},
				}
			},
			WaitingFor: wait.ForListeningPort("9092/tcp").WithStartupTimeout(180 * time.Second),
		}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			// 固定宿主端口属 apache/kafka 静态 advertised.listeners 的必然取舍；拿端口到绑定
			// 之间存在 TOCTOU 窗口，把该可能性写进错误，便于归因偶发失败。
			kafkaErr = fmt.Errorf("start Kafka container on host port %d (可能被占用): %w", hostPort, err)
			return
		}
		kafkaHandle = c
		kafkaAddr = fmt.Sprintf("localhost:%d", hostPort)
	})
	require.NoError(t, kafkaErr, "start Kafka container")
	return kafkaHandle
}

// KafkaAddr 返回宿主侧 broker 地址。
func KafkaAddr(t *testing.T) string {
	t.Helper()
	InitKafka(t)
	return kafkaAddr
}
