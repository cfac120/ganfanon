package certificate

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// crlKey 是 Redis CRL Set 的唯一 key，ca-svc 内所有 CRL 操作统一使用此常量（GC17 附表 A）。
// 未导出：无包外消费点。
const crlKey = "ca:crl"

// Cache 定义 Redis CRL Set 缓存层接口。
// 仅含吊销 serial 集合操作，不含根证书/公钥缓存。
type Cache interface {
	// AddRevoked 将 serialNumber 加入 CRL Set（SADD）。
	AddRevoked(ctx context.Context, serialNumber string) error

	// IsRevoked 检查 serialNumber 是否在 CRL Set 中（SISMEMBER）。
	// 返回 (true, nil) 表示已吊销；(false, nil) 表示未找到；
	// (false, error) 表示 Redis 不可用，调用方应降级到 MySQL status。
	IsRevoked(ctx context.Context, serialNumber string) (bool, error)
}

// redisCache 是 Cache 的 *redis.Client 实现。
type redisCache struct {
	client *redis.Client
}

// NewRedisCache 创建 redisCache。
func NewRedisCache(rdb *redis.Client) *redisCache {
	return &redisCache{client: rdb}
}

// AddRevoked 将 serialNumber 加入 CRL Set。
func (c *redisCache) AddRevoked(ctx context.Context, serialNumber string) error {
	if serialNumber == "" {
		return fmt.Errorf("cache: AddRevoked: serialNumber must not be empty")
	}
	return c.client.SAdd(ctx, crlKey, serialNumber).Err()
}

// IsRevoked 检查 serialNumber 是否在 CRL Set 中。
// Redis 不可用时返回 (false, error)，调用方应 WARN 日志并降级到 MySQL status。
func (c *redisCache) IsRevoked(ctx context.Context, serialNumber string) (bool, error) {
	if serialNumber == "" {
		return false, fmt.Errorf("cache: IsRevoked: serialNumber must not be empty")
	}
	return c.client.SIsMember(ctx, crlKey, serialNumber).Result()
}
