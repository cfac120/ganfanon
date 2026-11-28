//go:build integration

// 容器生命周期：共享容器 sync.Once 幂等启动，镜像 tag 与 docker-compose.infra.yml 一致
// （INF1；禁 bitnami——2025-08-28 起历史 tag 下架）。机制照 order-svc integration/containers.go
// 复制，本服务不 import 其 internal 包（ST2）。
//
// 仅 -tags=integration 编译：make test 的 -short 路径由 build tag 排除，不设 testing.Short() 判断。

package integration

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

const (
	mongoRootUser = "root"
	mongoRootPass = "test-root"
	mongoAppUser  = "notify"
	mongoAppPass  = "notify-test"
	mongoAppDB    = "notify_db"

	// initScriptPath 权威源 scripts/init-mongo.js（INF4）。go test 的 CWD 为包目录，
	// 上溯四级到仓库根。只读执行、不改脚本。
	initScriptPath = "../../../../scripts/init-mongo.js"
)

var (
	mongoOnce sync.Once
	mongoErr  error
	mongoHost string
	mongoPort int
	mongoCtr  testcontainers.Container

	redisOnce sync.Once
	redisErr  error
	redisAddr string
)

// startMongo 启动官方 mongo:8.0 并按 compose 首次启动 initdb 口径执行权威脚本：
// root 执行、MONGO_SKIP_USER_INIT 未设故会建应用账号（不等价于 make mongo-init——
// 后者以应用账号 + MONGO_SKIP_USER_INIT=1 只建索引不建号）。
func startMongo() {
	ctx := context.Background()
	script, err := os.ReadFile(initScriptPath)
	if err != nil {
		mongoErr = fmt.Errorf("read init script: %w", err)
		return
	}
	req := testcontainers.ContainerRequest{
		Image:        "mongo:8.0",
		ExposedPorts: []string{"27017/tcp"},
		Env: map[string]string{
			"MONGO_INITDB_ROOT_USERNAME": mongoRootUser,
			"MONGO_INITDB_ROOT_PASSWORD": mongoRootPass,
			"MONGO_INITDB_DATABASE":      mongoAppDB,
			"MONGO_USER":                 mongoAppUser,
			"MONGO_PASSWORD":             mongoAppPass,
			"MONGO_DATABASE":             mongoAppDB,
		},
		// 入口脚本先起无 auth 的临时 mongod 再重启带 auth 的正式实例：端口就绪不等于
		// 可认证，故以 root ping 的 exec 策略为准（重试由策略内部承担，不手写 sleep 轮询）。
		WaitingFor: wait.ForExec([]string{
			"mongosh", "-u", mongoRootUser, "-p", mongoRootPass,
			"--authenticationDatabase", "admin", "--quiet", "--eval", "db.adminCommand('ping')",
		}).WithStartupTimeout(180 * time.Second).WithPollInterval(500 * time.Millisecond),
	}
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req, Started: true,
	})
	if err != nil {
		mongoErr = fmt.Errorf("start mongo container: %w", err)
		return
	}
	mongoCtr = c
	host, err := c.Host(ctx)
	if err != nil {
		mongoErr = err
		return
	}
	p, err := c.MappedPort(ctx, "27017/tcp")
	if err != nil {
		mongoErr = err
		return
	}
	port, err := strconv.Atoi(p.Port())
	if err != nil {
		mongoErr = err
		return
	}
	mongoHost, mongoPort = host, port

	if err := execInitScript(ctx, c, mongoAppDB, string(script)); err != nil {
		mongoErr = err
	}
}

// execInitScript 以 root 在容器内执行权威脚本；dbName 非默认时经 process.env 覆盖
// MONGO_DATABASE，使同一脚本为每个测试库幂等重放（脚本自身可重复执行）。
func execInitScript(ctx context.Context, c testcontainers.Container, dbName, script string) error {
	eval := script
	if dbName != mongoAppDB {
		eval = fmt.Sprintf("process.env.MONGO_DATABASE=%q;\n%s", dbName, script)
	}
	code, out, err := c.Exec(ctx, []string{
		"mongosh", "-u", mongoRootUser, "-p", mongoRootPass,
		"--authenticationDatabase", "admin", "--quiet", "--eval", eval,
	})
	if err != nil {
		return fmt.Errorf("exec init-mongo.js on %s: %w", dbName, err)
	}
	if code != 0 {
		return fmt.Errorf("init-mongo.js on %s exited %d: %s", dbName, code, out)
	}
	return nil
}

// MongoDB 为每个测试开一个独立库：以权威脚本初始化（幂等重放），返回应用账号客户端与库名。
// 独立库避免测试间串数据；收尾 drop 的是容器内测试库，不触碰共享 dev 库 notify_db。
func MongoDB(t *testing.T) (*mongo.Client, string) {
	t.Helper()
	mongoOnce.Do(startMongo)
	require.NoError(t, mongoErr, "start MongoDB container")

	dbName := "t_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ctx := context.Background()
	script, err := os.ReadFile(initScriptPath)
	require.NoError(t, err, "read init script")
	require.NoError(t, execInitScript(ctx, mongoCtr, dbName, string(script)), "init test database")

	uri := fmt.Sprintf("mongodb://%s:%s@%s:%d/%s?authSource=%s",
		mongoAppUser, mongoAppPass, mongoHost, mongoPort, dbName, dbName)
	client, err := mongo.Connect(options.Client().ApplyURI(uri).
		SetBSONOptions(&options.BSONOptions{DefaultDocumentM: true}))
	require.NoError(t, err, "connect mongo")
	require.NoError(t, client.Ping(ctx, readpref.Primary()), "ping mongo")
	t.Cleanup(func() {
		_ = client.Database(dbName).Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})
	return client, dbName
}

// MongoURI 返回默认库 notify_db 的应用账号 URI（供需要「脚本原样初始化」断言的场景）。
func MongoURI(t *testing.T) string {
	t.Helper()
	mongoOnce.Do(startMongo)
	require.NoError(t, mongoErr, "start MongoDB container")
	return fmt.Sprintf("mongodb://%s:%s@%s:%d/%s?authSource=%s",
		mongoAppUser, mongoAppPass, mongoHost, mongoPort, mongoAppDB, mongoAppDB)
}

// Redis 返回共享 Redis 容器的客户端（测试前 FLUSHDB）。
func Redis(t *testing.T) *redis.Client {
	t.Helper()
	redisOnce.Do(func() {
		ctx := context.Background()
		req := testcontainers.ContainerRequest{
			Image:        "redis:8.4-alpine",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   wait.ForLog("Ready to accept connections").WithStartupTimeout(60 * time.Second),
		}
		c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: req, Started: true,
		})
		if err != nil {
			redisErr = err
			return
		}
		host, err := c.Host(ctx)
		if err != nil {
			redisErr = err
			return
		}
		p, err := c.MappedPort(ctx, "6379/tcp")
		if err != nil {
			redisErr = err
			return
		}
		redisAddr = host + ":" + p.Port()
	})
	require.NoError(t, redisErr, "start Redis container")

	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	ctx := context.Background()
	require.NoError(t, rdb.Ping(ctx).Err(), "connect Redis container")
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.FlushDB(ctx).Err(), "flush Redis test db")
	return rdb
}

// ---- Kafka（机制照 order-svc integration/kafka.go 复制，ST2 不 import 其 internal 包）----

var (
	kafkaOnce sync.Once
	kafkaErr  error
	kafkaAddr string
)

// Kafka 启动官方 apache/kafka:4.2.0（KRaft 单节点）。advertised.listeners 须与宿主
// 映射端口一致——固定空闲端口 + 显式 PortBinding。禁 bitnami（历史 tag 已下架）。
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
			kafkaErr = fmt.Errorf("start kafka container: %w", err)
			return
		}
		host, err := c.Host(ctx)
		if err != nil {
			kafkaErr = err
			return
		}
		p, err := c.MappedPort(ctx, "9092/tcp")
		if err != nil {
			kafkaErr = err
			return
		}
		kafkaAddr = net.JoinHostPort(host, p.Port())
	})
	require.NoError(t, kafkaErr, "start Kafka container")
	return kafkaAddr
}
