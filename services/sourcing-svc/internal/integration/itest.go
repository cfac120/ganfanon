//go:build integration

// Package integration 收敛 sourcing-svc 集成测试（组件⑧，D14 / CI2 / GC32）：
// testcontainers 官方 mysql:8.4 / redis:8.4-alpine / apache/kafka:4.2.0（禁 bitnami；
// 镜像 tag 与 docker-compose.infra.yml 一致，INF1）——容器机制照 payment-svc 同款
// （本服务不 import 其 internal 包，只复制所需机制）。
// 每测试独立临时库、真实迁移执行器；仅 -tags=integration 编译。
package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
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

// SkipIfShort 集成测试统一 skip 入口（make test 默认 -short）。
func SkipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test skipped in short mode; run with -tags=integration")
	}
}

// InitMySQL 启动共享 MySQL 8.4 容器（幂等；服务端时区钉死 UTC，D10 / GC56 ④）。
func InitMySQL(t *testing.T) {
	t.Helper()
	mysqlOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "mysql:8.4",
			Cmd:          []string{"--default-time-zone=+00:00"},
			ExposedPorts: []string{"3306/tcp"},
			Env:          map[string]string{"MYSQL_ROOT_PASSWORD": "test"},
			WaitingFor:   wait.ForLog("port: 3306  MySQL Community Server").WithStartupTimeout(60 * time.Second),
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

// migrationFiles 四对迁移文件（组件①固定四对；与 production DDL 严格一致，D14）。
var migrationFiles = []string{
	"../../migrations/000001_create_sourcing_tables.up.sql",
	"../../migrations/000002_create_outbox.up.sql",
	"../../migrations/000003_create_consumer_tables.up.sql",
	"../../migrations/000004_add_outbox_aggregate_pending_index.up.sql",
}

var downFiles = []string{
	"../../migrations/000004_add_outbox_aggregate_pending_index.down.sql",
	"../../migrations/000003_create_consumer_tables.down.sql",
	"../../migrations/000002_create_outbox.down.sql",
	"../../migrations/000001_create_sourcing_tables.down.sql",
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

	dbName := fmt.Sprintf("sourcing_db_test_%d", time.Now().UnixNano())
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

// Redis 共享 Redis 容器连接（测试前 FLUSHDB）。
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

// Kafka 启动官方 apache/kafka:4.2.0（KRaft 单节点；advertised.listeners 静态配置
// 须与宿主映射端口一致——固定空闲端口 + 显式 PortBinding）。
func Kafka(t *testing.T) string {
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
			kafkaErr = fmt.Errorf("start Kafka container on host port %d (可能被占用): %w", hostPort, err)
			return
		}
		kafkaAddr = fmt.Sprintf("localhost:%d", hostPort)
		kafkaHandle = c
	})
	require.NoError(t, kafkaErr, "start Kafka container")
	return kafkaAddr
}

// produce 同步投递一条原始消息（供消费侧场景注入 order-events / user-events 事件）。
func produce(t *testing.T, addr, topic, key, eventType, body string) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Producer.Return.Successes = true
	producer, err := sarama.NewSyncProducer([]string{addr}, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = producer.Close() })

	_, _, err = producer.SendMessage(&sarama.ProducerMessage{
		Topic:   topic,
		Key:     sarama.StringEncoder(key),
		Value:   sarama.StringEncoder(body),
		Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}},
	})
	require.NoError(t, err)
}

// newGroupReader 为测试创建一次性消费组读取 topic（读不到时按 timeout 返回已读集合）。
func newGroupReader(t *testing.T, addr, topic string) (read func(ctx context.Context, timeout time.Duration) []*sarama.ConsumerMessage, closeFn func() error) {
	t.Helper()
	cfg := sarama.NewConfig()
	cfg.Version = sarama.V4_2_0_0
	cfg.Consumer.Offsets.Initial = sarama.OffsetOldest
	group, err := sarama.NewConsumerGroup([]string{addr}, fmt.Sprintf("itest-reader-%d", time.Now().UnixNano()), cfg)
	require.NoError(t, err)

	read = func(ctx context.Context, timeout time.Duration) []*sarama.ConsumerMessage {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var mu sync.Mutex
		var got []*sarama.ConsumerMessage
		handler := groupHandlerFunc(func(msg *sarama.ConsumerMessage) {
			mu.Lock()
			got = append(got, msg)
			mu.Unlock()
		})
		done := make(chan struct{})
		go func() {
			for {
				if err := group.Consume(ctx, []string{topic}, handler); err != nil {
					break
				}
				if ctx.Err() != nil {
					break
				}
			}
			close(done)
		}()
		<-done
		mu.Lock()
		defer mu.Unlock()
		return got
	}
	return read, group.Close
}

// groupHandlerFunc 收集消息的最简 ConsumerGroupHandler（手动 mark+commit）。
type groupHandlerFunc func(msg *sarama.ConsumerMessage)

func (h groupHandlerFunc) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h groupHandlerFunc) Cleanup(sarama.ConsumerGroupSession) error { return nil }
func (h groupHandlerFunc) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	for msg := range claim.Messages() {
		h(msg)
		session.MarkMessage(msg, "")
	}
	session.Commit()
	return nil
}

// seedSupplier 在临时库播种供应商主数据与标签（供匹配场景）。
func seedSupplier(t *testing.T, database *sql.DB, supplierID, name, status string, tags ...[2]any) {
	t.Helper()
	_, err := database.ExecContext(context.Background(),
		`INSERT INTO suppliers (supplier_id, name, status, updated_at) VALUES (?, ?, ?, NOW(3)) ON DUPLICATE KEY UPDATE name = VALUES(name), status = VALUES(status), updated_at = NOW(3)`,
		supplierID, name, status)
	require.NoError(t, err)
	for _, tag := range tags {
		_, err := database.ExecContext(context.Background(),
			`INSERT INTO supplier_tags (supplier_id, category, quality_standard, updated_at) VALUES (?, ?, ?, NOW(3)) ON DUPLICATE KEY UPDATE quality_standard = VALUES(quality_standard), updated_at = NOW(3)`,
			supplierID, tag[0], tag[1])
		require.NoError(t, err)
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

// countRows 单表计数（断言辅助）。
func countRows(t *testing.T, database *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, database.QueryRowContext(context.Background(), query, args...).Scan(&n))
	return n
}

// KafkaStop / KafkaStart 失败注入用启停（NewWorker 构造期要求 broker 可达，
// 故失败注入只能在构造后停容器）；Start 后等元数据就绪再返回（KRaft 重选举需时）。
func KafkaStop(t *testing.T) {
	t.Helper()
	Kafka(t)
	require.NoError(t, kafkaHandle.Stop(context.Background(), nil))
}

func KafkaStart(t *testing.T) {
	t.Helper()
	Kafka(t)
	require.NoError(t, kafkaHandle.Start(context.Background()))
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		client, err := sarama.NewClient([]string{kafkaAddr}, nil)
		if err == nil {
			_ = client.Close()
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("kafka not ready after restart")
}

// uniqueTopic 每测试唯一 topic（Kafka 共享容器下隔离测试间串扰：
// 同组同 topic 的位点竞争与跨测试消息残留会破坏计数断言）。
func uniqueTopic(base string) string {
	return fmt.Sprintf("%s-itest-%d", base, time.Now().UnixNano())
}

// mustJSON 领域对象 → JSON 字符串（事件 payload 构造辅助）。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}
