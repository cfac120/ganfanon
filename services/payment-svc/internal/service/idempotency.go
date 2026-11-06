package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// op 段取值 —— pay:idem:{biz_no}:{op}（GC17 附表 A：op ∈ CREATE | CONFIRM | REFUND）。
const (
	opCreate  = "CREATE"
	opConfirm = "CONFIRM"
	opRefund  = "REFUND"
)

const (
	idemKeyPrefix     = "pay:idem:"
	idemPendingPrefix = "PENDING:"
	// idemInFlightTTL 在飞占位 60s；idemTerminalTTL 终态缓存 24h（GC17 附表 A）。
	idemInFlightTTL = 60 * time.Second
	idemTerminalTTL = 24 * time.Hour
)

func idemKey(bizNo, op string) string { return idemKeyPrefix + bizNo + ":" + op }

// AcquireState 是三态判定的结果（PAY5 ① 的唯一入口）。
type AcquireState uint8

const (
	AcquireHeld     AcquireState = iota // 本次 SETNX 取得占位，可进入业务分支
	AcquireInFlight                     // 值以 PENDING: 开头（他请求在飞）→ 调用方一律返 Aborted
	AcquireTerminal                     // 值为终态名 → 按 PAY5 ② 查历史返回原结果
)

// AcquireResult 是 Acquire 的判定结果。
type AcquireResult struct {
	State AcquireState
	// Terminal 在 State == AcquireTerminal 时为占位里的终态名（SUCCESS / CLOSED / REFUNDED）。
	Terminal string
	// HolderID 在 State == AcquireHeld 时等于本次 holderID，供 Release 比对。
	HolderID string
}

// Idempotency 是 Redis 加速层的窄接口。Redis 命令错误一律向上返回，
// 由 service 统一转 Unavailable + redis_write_failed_total{op}（PAY5 末段 fail-closed）。
type Idempotency interface {
	Acquire(ctx context.Context, bizNo, op, holderID string) (AcquireResult, error)
	Pending(ctx context.Context, bizNo, op string) (bool, error)
	Complete(ctx context.Context, bizNo, op, terminal string) error
	Release(ctx context.Context, bizNo, op, holderID string) error
}

type redisIdempotency struct {
	rdb *redis.Client
}

// NewRedisIdempotency 构造真实 Redis 实现。
func NewRedisIdempotency(rdb *redis.Client) Idempotency {
	return &redisIdempotency{rdb: rdb}
}

// releaseScript 是 holder 比对后 DEL 的 Lua（协议同 GC28 锁释放，禁裸 DEL）。
var releaseScript = redis.NewScript(`
if redis.call("get", KEYS[1]) == ARGV[1] then
  return redis.call("del", KEYS[1])
else
  return 0
end
`)

// Acquire 实现 GET → SETNX → 重读一次的占位协议（PAY5 ①）：
//   - 值以 PENDING: 开头 → AcquireInFlight（前缀判定，不整串等值比较）；
//   - 值为终态名 → AcquireTerminal；
//   - 键不存在 → SETNX PENDING:{holder} EX 60s，成功 AcquireHeld；
//     SETNX 失败重读一次再判，仍无法判定（TTL 恰好过期）按在飞保守处理。
func (r *redisIdempotency) Acquire(ctx context.Context, bizNo, op, holderID string) (AcquireResult, error) {
	key := idemKey(bizNo, op)
	val, err := r.rdb.Get(ctx, key).Result()
	switch {
	case err == redis.Nil:
		// 键不存在 → 尝试 SETNX
	case err != nil:
		return AcquireResult{}, fmt.Errorf("payment: idem get: %w", err)
	default:
		return classifyHeldValue(val), nil
	}

	for range 2 {
		ok, err := r.rdb.SetNX(ctx, key, idemPendingPrefix+holderID, idemInFlightTTL).Result()
		if err != nil {
			return AcquireResult{}, fmt.Errorf("payment: idem setnx: %w", err)
		}
		if ok {
			return AcquireResult{State: AcquireHeld, HolderID: holderID}, nil
		}
		// SETNX 失败 → 重读一次再判（PAY5 ①）
		val, err := r.rdb.Get(ctx, key).Result()
		if err == redis.Nil {
			continue // TTL 恰好过期：再尝试一次 SETNX
		}
		if err != nil {
			return AcquireResult{}, fmt.Errorf("payment: idem get after setnx: %w", err)
		}
		return classifyHeldValue(val), nil
	}
	// 极端竞态（两次 SETNX 失败且两次 GET 均未命中）：按在飞保守处理（fail-closed 方向）。
	return AcquireResult{State: AcquireInFlight}, nil
}

func classifyHeldValue(val string) AcquireResult {
	if strings.HasPrefix(val, idemPendingPrefix) {
		return AcquireResult{State: AcquireInFlight}
	}
	return AcquireResult{State: AcquireTerminal, Terminal: val}
}

// Pending 判断 CONFIRM 占位是否以 PENDING: 开头（PAY11 ⑤ / PAY12 在飞判定）。
// 键不存在不是错误（返回 false）。
func (r *redisIdempotency) Pending(ctx context.Context, bizNo, op string) (bool, error) {
	val, err := r.rdb.Get(ctx, idemKey(bizNo, op)).Result()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("payment: idem get: %w", err)
	}
	return strings.HasPrefix(val, idemPendingPrefix), nil
}

// Complete 写终态名 EX 24h（PAY5 ④，仅作加速；FAILED 不写缓存）。
func (r *redisIdempotency) Complete(ctx context.Context, bizNo, op, terminal string) error {
	if err := r.rdb.Set(ctx, idemKey(bizNo, op), terminal, idemTerminalTTL).Err(); err != nil {
		return fmt.Errorf("payment: idem complete: %w", err)
	}
	return nil
}

// Release 以 Lua 比对 holder 后删除占位（禁裸 DEL，GC28 同款协议）。
func (r *redisIdempotency) Release(ctx context.Context, bizNo, op, holderID string) error {
	if err := releaseScript.Run(ctx, r.rdb, []string{idemKey(bizNo, op)}, idemPendingPrefix+holderID).Err(); err != nil {
		return fmt.Errorf("payment: idem release: %w", err)
	}
	return nil
}
