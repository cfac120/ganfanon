//go:build integration
// +build integration

// 集成测试：product-svc 与真实 MySQL / Redis / Kafka / RustFS 的交互（GC32 必测场景）。
// 运行：go test -tags=integration -count=1 -v ./internal/integration/
package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/cfac120/ganfanon/pkg/logger"
	couponmodel "github.com/cfac120/ganfanon/services/product-svc/internal/coupon/model"
	productmodel "github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"net/netip"
)

// TestMain 初始化全局 logger（service 层 LFromContext 依赖）。
func TestMain(m *testing.M) {
	cleanup := logger.MustNew(
		logger.WithMode("development"),
		logger.WithServiceName("product-svc-it"),
		logger.WithLogDir("./logs/product-svc-it"),
	)
	code := m.Run()
	cleanup()
	os.Exit(code)
}

var (
	containerOnce sync.Once
	containerErr  error
	mysqlHost     string
	mysqlPort     int
	redisHost     string
	redisPort     int
	kafkaAddrs    []string
	rustfsAddr    string
	rustfsKey     string
	rustfsSecret  string
)

// initContainers 启动 MySQL 8.4 / Redis 8.4 / Kafka 4.2（官方镜像，禁 bitnami）/
// RustFS；整个包共享一套（ryuk 进程退出自动清理）。
func initContainers() {
	containerOnce.Do(func() {
		ctx := context.Background()

		mysqlReq := testcontainers.ContainerRequest{
			Image:        "mysql:8.4",
			ExposedPorts: []string{"3306/tcp"},
			Env: map[string]string{
				"MYSQL_ROOT_PASSWORD": "test",
				"MYSQL_DATABASE":      "product_db",
			},
			WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").
				WithStartupTimeout(120 * time.Second),
		}
		mc, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: mysqlReq, Started: true,
		})
		if err != nil {
			containerErr = fmt.Errorf("mysql: %w", err)
			return
		}
		mysqlHost, err = mc.Host(ctx)
		if err != nil {
			containerErr = err
			return
		}
		p, err := mc.MappedPort(ctx, "3306/tcp")
		if err != nil {
			containerErr = err
			return
		}
		mysqlPort, _ = strconv.Atoi(p.Port())

		redisReq := testcontainers.ContainerRequest{
			Image:        "redis:8.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor: wait.ForLog("Ready to accept connections").
				WithStartupTimeout(60 * time.Second),
		}
		rc, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: redisReq, Started: true,
		})
		if err != nil {
			containerErr = fmt.Errorf("redis: %w", err)
			return
		}
		redisHost, _ = rc.Host(ctx)
		rp, _ := rc.MappedPort(ctx, "6379/tcp")
		redisPort, _ = strconv.Atoi(rp.Port())

		// Kafka（官方镜像，env 前缀 KAFKA_；KRaft 单节点）。
		// 固定宿主端口 9092：apache/kafka 镜像的 advertised.listeners 为静态配置，
		// 广告 localhost:9092 需要宿主侧同端口映射（否则客户端按元数据重连随机端口死等）。
		kafkaReq := testcontainers.ContainerRequest{
			Image:        "apache/kafka:4.2.0",
			ExposedPorts: []string{"9092/tcp"},
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.PortBindings = network.PortMap{
					network.MustParsePort("9092/tcp"): []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "9092"}},
				}
			},
			Env: map[string]string{
				"KAFKA_NODE_ID":                                  "1",
				"KAFKA_PROCESS_ROLES":                            "broker,controller",
				"KAFKA_LISTENERS":                                "PLAINTEXT://:9092,CONTROLLER://:9093",
				"KAFKA_ADVERTISED_LISTENERS":                     "PLAINTEXT://localhost:9092",
				"KAFKA_CONTROLLER_LISTENER_NAMES":                "CONTROLLER",
				"KAFKA_LISTENER_SECURITY_PROTOCOL_MAP":           "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT",
				"KAFKA_CONTROLLER_QUORUM_VOTERS":                 "1@localhost:9093",
				"KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR":         "1",
				"KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR": "1",
				"KAFKA_TRANSACTION_STATE_LOG_MIN_ISR":            "1",
				"KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS":         "0",
				"KAFKA_AUTO_CREATE_TOPICS_ENABLE":                "true",
			},
			WaitingFor: wait.ForLog("Kafka Server started").
				WithStartupTimeout(180 * time.Second),
		}
		_, err = testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: kafkaReq, Started: true,
		})
		if err != nil {
			containerErr = fmt.Errorf("kafka: %w", err)
			return
		}
		kafkaAddrs = []string{"localhost:9092"} // 固定映射，与 advertised.listeners 同口径

		// RustFS（S3 API 9000）
		rustfsReq := testcontainers.ContainerRequest{
			Image:        "rustfs/rustfs:latest",
			ExposedPorts: []string{"9000/tcp"},
			Env: map[string]string{
				"RUSTFS_ACCESS_KEY": "test-access",
				"RUSTFS_SECRET_KEY": "test-secret",
			},
			WaitingFor: wait.ForListeningPort("9000/tcp").
				WithStartupTimeout(120 * time.Second),
		}
		fc, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: rustfsReq, Started: true,
		})
		if err != nil {
			containerErr = fmt.Errorf("rustfs: %w", err)
			return
		}
		fh, _ := fc.Host(ctx)
		fp, _ := fc.MappedPort(ctx, "9000/tcp")
		rustfsAddr = fmt.Sprintf("%s:%s", fh, fp.Port())
		rustfsKey = "test-access"
		rustfsSecret = "test-secret"
	})
}

// setupDB 建库连接并对 product-svc migrations 全部 up 执行（golang-migrate 语义：
// 逐文件 Exec，记录 schema_migrations）。
func setupDB(t *testing.T) *sql.DB {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr)
	// multiStatements=true：迁移文件含多语句（单 Exec 逐文件执行）。
	dsn := db.MySQLDSN("root", "test", mysqlHost, mysqlPort, "product_db") + "&multiStatements=true"
	database, err := db.NewMySQL(context.Background(), dsn)
	require.NoError(t, err)
	require.NoError(t, database.Ping())

	files, err := filepath.Glob("../../migrations/*.up.sql")
	require.NoError(t, err)
	sort.Strings(files)
	_, err = database.Exec("CREATE TABLE IF NOT EXISTS schema_migrations (version BIGINT PRIMARY KEY, dirty BOOL)")
	require.NoError(t, err)

	// 幂等：共享容器库已迁移则跳过（多测试共用同一 testcontainers 实例）。
	var applied int
	_ = database.QueryRow("SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'product_db' AND table_name = 'products'").Scan(&applied)
	if applied > 0 {
		return database
	}
	for _, f := range files {
		content, err := os.ReadFile(f)
		require.NoError(t, err)
		_, err = database.Exec(string(content))
		require.NoError(t, err, "migration %s", f)
		base := filepath.Base(f)
		version, err := strconv.Atoi(base[:6])
		require.NoError(t, err)
		_, err = database.Exec("INSERT INTO schema_migrations (version, dirty) VALUES (?, false)", version)
		require.NoError(t, err)
	}
	return database
}

func newRedis(t *testing.T) *redis.Client {
	t.Helper()
	initContainers()
	require.NoError(t, containerErr)
	rdb := redis.NewClient(&redis.Options{Addr: fmt.Sprintf("%s:%d", redisHost, redisPort)})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// VerifyColumnsAll 全表比对 model db tag 与真库列（D14）。
func VerifyColumnsAll(t *testing.T, database *sql.DB) {
	t.Helper()
	// products / skus / categories / media / coupon_templates / coupon_instances / coupon_usages
	missing, extra, err := dbtest.VerifyColumns[productmodel.Product](database, "products")
	require.NoError(t, err)
	require.Empty(t, missing, "products 缺列")
	require.Empty(t, extra, "products 多列")
	missing, extra, err = dbtest.VerifyColumns[productmodel.Sku](database, "skus")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
	missing, extra, err = dbtest.VerifyColumns[productmodel.Category](database, "categories")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
	missing, extra, err = dbtest.VerifyColumns[productmodel.Media](database, "media")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
	missing, extra, err = dbtest.VerifyColumns[couponmodel.CouponTemplate](database, "coupon_templates")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
	missing, extra, err = dbtest.VerifyColumns[couponmodel.CouponInstance](database, "coupon_instances")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
	missing, extra, err = dbtest.VerifyColumns[couponmodel.CouponUsage](database, "coupon_usages")
	require.NoError(t, err)
	require.Empty(t, missing)
	require.Empty(t, extra)
}
