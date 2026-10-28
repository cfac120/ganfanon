package service

import (
	"context"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

// incrExpireScript 原子完成“INCR + 首次 EXPIRE(相对 TTL)”：仅用于 IP 1h 计数与
// OTP tries 5min 等相对窗口。自然日计数必须走 incrWithFirstExpireAt（EXPIREAT），
// 否则跨零点时相对 TTL 会产生数秒漂移。
var incrExpireScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
	redis.call('EXPIRE', KEYS[1], ARGV[1])
end
return n
`)

// incrExpireAtScript 原子完成“INCR + 首次 EXPIREAT(绝对时刻)”，用于自然日计数。
var incrExpireAtScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
	redis.call('EXPIREAT', KEYS[1], ARGV[1])
end
return n
`)

// incrWithFirstExpire INCR 并在首次创建时设置相对 TTL（原子），返回 INCR 后的值。
func incrWithFirstExpire(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration) (int64, error) {
	return incrExpireScript.Run(ctx, rdb, []string{key}, int(math.Ceil(ttl.Seconds()))).Int64()
}

// incrWithFirstExpireAt INCR 并在首次创建时按绝对时刻 EXPIREAT（自然日口径）。
func incrWithFirstExpireAt(ctx context.Context, rdb *redis.Client, key string, at time.Time) (int64, error) {
	return incrExpireAtScript.Run(ctx, rdb, []string{key}, at.Unix()).Int64()
}
