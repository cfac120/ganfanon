package service

import (
	"context"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

// incrExpireScript 原子完成"INCR + 首次 EXPIRE"（审查 H1）：
// 两条命令分开执行时，EXPIRE 失败（或两步间进程崩溃）会留下无 TTL 的计数键——
// 计数永不回落，用户被永久锁定（登录/改密失败计数与 OTP 日限额/失败计数同款风险）。
// Lua 单命令无中间状态；后续 INCR 不触碰已存在的 TTL（防临近零点重放失败推后解锁）。
var incrExpireScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
	redis.call('EXPIRE', KEYS[1], ARGV[1])
end
return n
`)

// incrWithFirstExpire INCR 并在首次创建时设置 TTL（原子），返回 INCR 后的计数值。
// TTL 按秒向上取整（<1s 的窗口取 1s，避免 EXPIRE 0 即删键）。
func incrWithFirstExpire(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration) (int64, error) {
	return incrExpireScript.Run(ctx, rdb, []string{key}, int(math.Ceil(ttl.Seconds()))).Int64()
}
