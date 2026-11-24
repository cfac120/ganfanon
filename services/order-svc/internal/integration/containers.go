//go:build integration

// 容器生命周期（MySQL / Redis）：共享容器，sync.Once 幂等启动；镜像 tag 与 docker-compose.infra.yml 一致。

package integration

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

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
)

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
