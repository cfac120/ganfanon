package order

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/redis/go-redis/v9"
)

// RedisSequenceAllocator OR18 订单号取号器实现（组件⑤产出、注入组件④）：
// Redis INCR 日键主路径（事务外）；DB 降级 / 撞号续取（CR3 事务内同连接）。
// 日期段与序号段均按 Asia/Shanghai；幂等命中不得进入任一方法（由调用方保证）。
type RedisSequenceAllocator struct {
	rdb   *redis.Client
	store store.Store
	clock Clock
}

// NewRedisSequenceAllocator 构造取号器。
func NewRedisSequenceAllocator(rdb *redis.Client, st store.Store, clock Clock) *RedisSequenceAllocator {
	return &RedisSequenceAllocator{rdb: rdb, store: st, clock: clock}
}

const orderSeqTTL = 48 * time.Hour

// orderSeqLua 原子 INCR + TTL；TTL < 0 同时兼容修复历史遗留的无过期日键。
const orderSeqLua = `local n = redis.call('INCR', KEYS[1])
if n == 1 or redis.call('TTL', KEYS[1]) < 0 then
    redis.call('EXPIRE', KEYS[1], ARGV[1])
end
return n`

// NextRedisOrderNo Redis 主路径（只在事务外调用）：单个 Lua 原子完成
// INCR order:seq:{yyyymmdd} 与 48h TTL，命令错误上抛由 service 标记 DB 降级。
func (a *RedisSequenceAllocator) NextRedisOrderNo(ctx context.Context) (string, error) {
	day := a.clock.Now().In(shanghai).Format("20060102")
	key := "order:seq:" + day
	n, err := a.rdb.Eval(ctx, orderSeqLua, []string{key}, int64(orderSeqTTL/time.Second)).Int64()
	if err != nil {
		return "", fmt.Errorf("order: redis sequence: %w", err)
	}
	return fmt.Sprintf("ORD-%s-%d", day, n), nil
}

// NextDBOrderNo DB 降级 / 撞号续取（只在 CR3 事务内，复用调用方 tx 同连接）。
func (a *RedisSequenceAllocator) NextDBOrderNo(ctx context.Context, tx *sql.Tx) (string, error) {
	day := a.clock.Now().In(shanghai).Format("20060102")
	seq, err := a.store.NextDBSequenceTx(ctx, tx, day)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ORD-%s-%d", day, seq), nil
}
