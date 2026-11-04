// Package store 内的 Redis 持久化组件：refresh token 的 U24 存储与生命周期。
// 键结构（GC17 附表 A 权威源）：
//
//	user:refresh:{user_id}:{token_hash}  Hash   7d   status / rotated_from / replaced_by / payload / created_at / used_at
//	user:refresh_lookup:{token_hash}     String 7d   token_hash → user_id 反查（不透明 token 唯一定位入口）
//	user:refresh_idx:{user_id}           Set    7d   条目索引（RevokeAll 枚举；缺失时 SCAN 兜底）
//	user:revoked_at:{user_id}            String 900s 吊销时刻（M4 / GC37 校验侧读取）
//
// 与 user_store.go 等 MySQL 存储并列，但刻意不挂入 store.Store 聚合接口——那是 MySQL
// 用户/角色/标签的 DB 语义面，TokenStore 是认证会话的 Redis 语义面，两者仅共享"纯持久化、
// 零业务规则"的分层定位（GC25）；判定与编排（60s 窗口、链回溯、审计、错误映射）在
// service 层（auth.go 的 Refresh）。
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// refreshTTL = 7d（J3 / GC17 附表 A：条目、反查键与 idx 同寿命；各条目独立不互相续期）。
	refreshTTL = 7 * 24 * time.Hour
	// revokedAtTTL = 900s（GC37 / GC17 附表 A——**不是** refresh 的 7d）。
	revokedAtTTL = 900 * time.Second
)

// refresh 条目状态（GC36 唯一枚举处：active / used 两态，单向不可逆）。
const (
	RefreshStatusActive = "active"
	RefreshStatusUsed   = "used"
)

// Redis key（GC17 附表 A；user: 前缀在此拼接）。
func refreshEntryKey(userID, tokenHash string) string {
	return "user:refresh:" + userID + ":" + tokenHash
}
func refreshEntryPrefix(userID string) string  { return "user:refresh:" + userID + ":" }
func refreshLookupKey(tokenHash string) string { return "user:refresh_lookup:" + tokenHash }
func refreshIdxKey(userID string) string       { return "user:refresh_idx:" + userID }
func revokedAtKey(userID string) string        { return "user:revoked_at:" + userID }

// tokenTime 固定 9 位小数，保证 Redis Lua 内 created_at 与 revoked_at 可直接按
// 字符串比较（RFC3339Nano 省略尾零会导致字典序与时间序不一致）。
func tokenTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// RefreshEntry 是 `user:refresh:{user_id}:{token_hash}` Hash 的投影。
type RefreshEntry struct {
	Status      string
	RotatedFrom string
	ReplacedBy  string
	Payload     string // J13 密文（仅 active 持有）
	CreatedAt   time.Time
	UsedAt      time.Time
	HasUsedAt   bool
}

// RotateOutcome 是 [TokenStore.Rotate] 的判定结果。
type RotateOutcome string

const (
	// RotateMissing：条目不存在（J3「不存在即拒绝」；被 RevokeAll 删除亦落此分支）。
	RotateMissing RotateOutcome = "missing"
	// RotateRotated：本次调用完成 active → used，并为新条目建档（正常 rotation）。
	RotateRotated RotateOutcome = "rotated"
	// RotateUsed：旧条目已是 used（复用），由调用方按 60s 窗口判定（J9）。
	RotateUsed RotateOutcome = "used"
)

// RotateResult 携带 used 分支的窗口判定依据（均为该条目的既有值，Rotate 不改写）。
type RotateResult struct {
	Outcome    RotateOutcome
	UsedAt     time.Time
	HasUsedAt  bool
	ReplacedBy string
}

// TokenStore 是 refresh token 的 Redis 持久化契约（U24 落地；算法原语取自 pkg/jwtx
// 的 J3 / J4 / J13）。所有方法尊重 ctx 的 deadline（service 层按 store 调用预算下传）。
type TokenStore interface {
	// Issue 建立一条 active 条目（登录新发；rotatedFrom 为空 = 非 rotation 来源）。
	Issue(ctx context.Context, userID, tokenHash, payloadCipher, rotatedFrom string, now time.Time) error
	// Rotate 原子完成 rotation：active → used（回填 used_at / replaced_by 并摘除 payload 密文）
	// 且为新条目建档；已是 used 则原样返回窗口判定依据，不新发、不改写。
	Rotate(ctx context.Context, userID, oldHash, newHash, newPayloadCipher string, now time.Time) (RotateResult, error)
	// Reissue 服务 J9 的降级路径（链断裂 / replaced_by 或 used_at 缺失的脏数据）：为旧条目回填
	// replaced_by（不覆盖已有 used_at），并为新条目建档；旧条目不存在返回错误。
	Reissue(ctx context.Context, userID, oldHash, newHash, newPayloadCipher string, now time.Time) error
	// Entry 读取单条目（链路回溯用）；不存在返回 ok=false。
	Entry(ctx context.Context, userID, tokenHash string) (RefreshEntry, bool, error)
	// RevokeAll 吊销该用户全部 refresh token：**先**写 `user:revoked_at`（TTL 900s，供 M4 拒绝
	// 旧 access token，GC37），**再**经 idx Set 枚举删除条目与反查键（Set 缺失时 SCAN 兜底）。
	// 任一失败返回 error（调用方 fail-closed）。
	RevokeAll(ctx context.Context, userID string) error
	// RevokedAt 返回最近一次"吊销全部"时刻；从未吊销返回零值（M4 / GC37 校验侧）。
	RevokedAt(ctx context.Context, userID string) (time.Time, error)
	// LookupUser 经 `user:refresh_lookup:{token_hash}` 反查归属 user_id——不透明 refresh token
	// 只带 token 本身（J3），而条目 key 含 user_id，故反查是唯一定位入口。
	LookupUser(ctx context.Context, tokenHash string) (userID string, ok bool, err error)
}

// redisTokenStore 是 TokenStore 的 Redis 实现（单实例 MVP，GC17 附表 B）。ctx 由调用链
// 穿透（请求取消/超时可传播至 Redis 命令），不得替换为 Background。
type redisTokenStore struct {
	rdb *redis.Client
}

// NewRedisTokenStore 创建 Redis token store（authSvc 与 staffSvc 共用同一实例，
// 同时满足 pkg/jwtx 的 RevocationChecker——M4 校验侧注入）。
func NewRedisTokenStore(rdb *redis.Client) TokenStore {
	return redisTokenStore{rdb: rdb}
}

// rotateScript 在一个脚本内完成 active → used 与新条目建档（原子：并发持有同一 token 的
// 两个请求只有一个能完成 rotation，另一个落到 used 分支）。
// KEYS：1=旧条目 2=新条目 3=idx 4=新条目反查键 5=吊销时刻键（revoked_at）
// ARGV：1=旧 hash 2=新 hash 3=新 payload 4=now 5=TTL 秒 6=user_id
const rotateScript = `
local created = redis.call('HGET', KEYS[1], 'created_at')
local revoked = redis.call('GET', KEYS[5])
if revoked and (not created or created <= revoked) then
  return {'missing', '', ''}
end
local status = redis.call('HGET', KEYS[1], 'status')
if not status then
  return {'missing', '', ''}
end
if status == 'active' then
  redis.call('HSET', KEYS[1], 'status', 'used', 'used_at', ARGV[4], 'replaced_by', ARGV[2])
  redis.call('HDEL', KEYS[1], 'payload')
  redis.call('HSET', KEYS[2], 'status', 'active', 'rotated_from', ARGV[1], 'payload', ARGV[3], 'created_at', ARGV[4])
  redis.call('EXPIRE', KEYS[2], ARGV[5])
  redis.call('SET', KEYS[4], ARGV[6], 'EX', ARGV[5])
  redis.call('SADD', KEYS[3], ARGV[2])
  redis.call('EXPIRE', KEYS[3], ARGV[5])
  return {'rotated', '', ''}
end
return {'used', redis.call('HGET', KEYS[1], 'used_at') or '', redis.call('HGET', KEYS[1], 'replaced_by') or ''}
`

// reissueScript 服务 J9 降级路径：旧条目（used/脏数据）回填 replaced_by，不覆盖已有 used_at，
// 同时为新条目建档。KEYS / ARGV 同 rotateScript。
const reissueScript = `
if redis.call('EXISTS', KEYS[1]) == 0 then
  return 'missing'
end
local created = redis.call('HGET', KEYS[1], 'created_at')
local revoked = redis.call('GET', KEYS[5])
if revoked and (not created or created <= revoked) then
  return 'missing'
end
redis.call('HSET', KEYS[1], 'replaced_by', ARGV[2])
if redis.call('HEXISTS', KEYS[1], 'used_at') == 0 then
  redis.call('HSET', KEYS[1], 'used_at', ARGV[4])
end
redis.call('HDEL', KEYS[1], 'payload')
redis.call('HSET', KEYS[2], 'status', 'active', 'rotated_from', ARGV[1], 'payload', ARGV[3], 'created_at', ARGV[4])
redis.call('EXPIRE', KEYS[2], ARGV[5])
redis.call('SET', KEYS[4], ARGV[6], 'EX', ARGV[5])
redis.call('SADD', KEYS[3], ARGV[2])
redis.call('EXPIRE', KEYS[3], ARGV[5])
return 'ok'
`

func (s redisTokenStore) Issue(ctx context.Context, userID, tokenHash, payloadCipher, rotatedFrom string, now time.Time) error {
	key := refreshEntryKey(userID, tokenHash)
	fields := map[string]any{
		"status":     RefreshStatusActive,
		"payload":    payloadCipher,
		"created_at": tokenTime(now),
	}
	if rotatedFrom != "" {
		fields["rotated_from"] = rotatedFrom
	}
	pipe := s.rdb.TxPipeline()
	pipe.HSet(ctx, key, fields)
	pipe.Expire(ctx, key, refreshTTL)
	pipe.Set(ctx, refreshLookupKey(tokenHash), userID, refreshTTL)
	pipe.SAdd(ctx, refreshIdxKey(userID), tokenHash)
	pipe.Expire(ctx, refreshIdxKey(userID), refreshTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("token store: issue: %w", err)
	}
	return nil
}

func (s redisTokenStore) Rotate(ctx context.Context, userID, oldHash, newHash, newPayloadCipher string, now time.Time) (RotateResult, error) {
	raw, err := s.rdb.Eval(ctx, rotateScript,
		[]string{refreshEntryKey(userID, oldHash), refreshEntryKey(userID, newHash), refreshIdxKey(userID), refreshLookupKey(newHash), revokedAtKey(userID)},
		oldHash, newHash, newPayloadCipher, tokenTime(now), int(refreshTTL.Seconds()), userID,
	).Slice()
	if err != nil {
		return RotateResult{}, fmt.Errorf("token store: rotate: %w", err)
	}
	if len(raw) == 0 {
		return RotateResult{}, errors.New("token store: rotate: empty script reply")
	}
	outcome := RotateOutcome(fmt.Sprint(raw[0]))
	res := RotateResult{Outcome: outcome}
	if outcome == RotateUsed && len(raw) >= 3 {
		res.ReplacedBy = fmt.Sprint(raw[2])
		if usedAt := fmt.Sprint(raw[1]); usedAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, usedAt); err == nil {
				res.UsedAt, res.HasUsedAt = t, true
			}
		}
	}
	return res, nil
}

func (s redisTokenStore) Reissue(ctx context.Context, userID, oldHash, newHash, newPayloadCipher string, now time.Time) error {
	reply, err := s.rdb.Eval(ctx, reissueScript,
		[]string{refreshEntryKey(userID, oldHash), refreshEntryKey(userID, newHash), refreshIdxKey(userID), refreshLookupKey(newHash), revokedAtKey(userID)},
		oldHash, newHash, newPayloadCipher, tokenTime(now), int(refreshTTL.Seconds()), userID,
	).Text()
	if err != nil {
		return fmt.Errorf("token store: reissue: %w", err)
	}
	if reply != "ok" {
		return fmt.Errorf("token store: reissue: old entry missing")
	}
	return nil
}

func (s redisTokenStore) Entry(ctx context.Context, userID, tokenHash string) (RefreshEntry, bool, error) {
	raw, err := s.rdb.HGetAll(ctx, refreshEntryKey(userID, tokenHash)).Result()
	if err != nil {
		return RefreshEntry{}, false, fmt.Errorf("token store: entry: %w", err)
	}
	if len(raw) == 0 {
		return RefreshEntry{}, false, nil
	}
	e := RefreshEntry{
		Status:      raw["status"],
		RotatedFrom: raw["rotated_from"],
		ReplacedBy:  raw["replaced_by"],
		Payload:     raw["payload"],
	}
	e.CreatedAt = parseTimeOrZero(raw["created_at"])
	if s, ok := raw["used_at"]; ok && s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			e.UsedAt, e.HasUsedAt = t, true
		}
	}
	return e, true, nil
}

// revokeEntryScript 删除单个已判定属于本次吊销边界的 refresh 条目、反查键，
// 并从 idx 精确移除成员（不 DEL 整个 idx，避免误删并发新建会话）。
// KEYS: 1=entry 2=lookup 3=idx；ARGV: 1=hash
var revokeEntryScript = redis.NewScript(`
redis.call('DEL', KEYS[1])
redis.call('DEL', KEYS[2])
redis.call('SREM', KEYS[3], ARGV[1])
return 1
`)

// RevokeAll 吊销全部会话。先写 revoked_at 形成吊销边界，再删除 idx 成员与扫描
// 兜底得到的条目。SCAN 在 Go 侧分批执行，避免单个 Lua 阻塞 Redis；删除脚本按
// created_at 跳过吊销后新建的会话，因此并发 Issue/rotation 不会被误删。
func (s redisTokenStore) RevokeAll(ctx context.Context, userID string) error {
	revokedAt := time.Now().UTC()
	revokedAtText := tokenTime(revokedAt)
	if err := s.rdb.Set(ctx, revokedAtKey(userID), revokedAtText, revokedAtTTL).Err(); err != nil {
		return fmt.Errorf("token store: revoke all: write revoked_at: %w", err)
	}

	seen := make(map[string]struct{})
	hashes, err := s.rdb.SMembers(ctx, refreshIdxKey(userID)).Result()
	if err != nil {
		return fmt.Errorf("token store: revoke all: read idx: %w", err)
	}
	for _, hash := range hashes {
		seen[hash] = struct{}{}
	}
	prefix := refreshEntryPrefix(userID)
	iter := s.rdb.Scan(ctx, 0, prefix+"*", 100).Iterator()
	for iter.Next(ctx) {
		hash := strings.TrimPrefix(iter.Val(), prefix)
		if hash != "" {
			seen[hash] = struct{}{}
		}
	}
	if err := iter.Err(); err != nil {
		return fmt.Errorf("token store: revoke all: scan: %w", err)
	}

	for hash := range seen {
		createdAt, err := s.rdb.HGet(ctx, refreshEntryKey(userID, hash), "created_at").Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return fmt.Errorf("token store: revoke all: read entry time: %w", err)
		}
		if err == nil {
			created, parseErr := time.Parse(time.RFC3339Nano, createdAt)
			if parseErr == nil && created.After(revokedAt) {
				continue // 吊销边界之后新建的会话
			}
		}
		if err := revokeEntryScript.Run(ctx, s.rdb,
			[]string{refreshEntryKey(userID, hash), refreshLookupKey(hash), refreshIdxKey(userID)},
			hash,
		).Err(); err != nil {
			return fmt.Errorf("token store: revoke all: delete entry: %w", err)
		}
	}
	return nil
}

// RevokedAt 返回该用户最近一次"吊销全部"时刻；从未吊销返回零值。
// 值存在但解析失败按 error 返回（数据损坏 fail-closed，不得放行）。
func (s redisTokenStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	val, err := s.rdb.Get(ctx, revokedAtKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("token store: revoked at: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("token store: parse revoked at: %w", err)
	}
	return t, nil
}

func (s redisTokenStore) LookupUser(ctx context.Context, tokenHash string) (string, bool, error) {
	userID, err := s.rdb.Get(ctx, refreshLookupKey(tokenHash)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("token store: lookup user: %w", err)
	}
	return userID, true, nil
}

// parseTimeOrZero 解析 RFC3339Nano；脏数据（格式不符）按零值处理，由调用方按"缺失"分支降级。
func parseTimeOrZero(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
