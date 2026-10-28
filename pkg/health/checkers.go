package health

import (
	"context"
	"database/sql"

	"github.com/redis/go-redis/v9"
)

// --- MySQLChecker ---

// mysqlChecker MySQL 健康检查器。内部持有 *sql.DB 连接池，
// 通过 PingContext 验证数据库连接是否存活。
type mysqlChecker struct{ db *sql.DB }

// Check 通过 PingContext 验证 MySQL 连接池中的连接是否存活。
func (c *mysqlChecker) Check(ctx context.Context) error {
	return c.db.PingContext(ctx)
}

// Name 返回依赖标识名称 "mysql"。
func (c *mysqlChecker) Name() string { return "mysql" }

// NewMySQLChecker 创建 MySQL 健康检查器。db 应由调用方保证非 nil 且连接池已配置。
// 传 nil 不会 panic 崩溃，但 Check 内的 nil 指针 panic 会被 checkWithRecover 收敛为
// 「mysql: panic: …」并使 readiness 置 NOT_SERVING——即构造阶段不 fail-fast，
// 错误延后到探针才可见，故调用方应自行校验。
func NewMySQLChecker(db *sql.DB) NamedChecker { return &mysqlChecker{db: db} }

// --- RedisChecker ---

// redisChecker Redis 健康检查器。内部持有 *redis.Client，
// 通过 PING 命令验证 Redis 服务是否可达。
type redisChecker struct{ client *redis.Client }

// Check 向 Redis 发送 PING 命令，验证服务是否可达。
func (c *redisChecker) Check(ctx context.Context) error {
	return c.client.Ping(ctx).Err()
}

// Name 返回依赖标识名称 "redis"。
func (c *redisChecker) Name() string { return "redis" }

// NewRedisChecker 创建 Redis 健康检查器。client 应由调用方保证非 nil。
// 传 nil 的后果同 NewMySQLChecker：经 checkWithRecover 收敛为「redis: panic: …」并置 NOT_SERVING。
func NewRedisChecker(client *redis.Client) NamedChecker {
	return &redisChecker{client: client}
}
