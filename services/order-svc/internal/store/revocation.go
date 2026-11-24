package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// RevocationStore access token 吊销检查（GC17 附表 B：order 账号只读
// user:revoked_at:*；GC37 校验侧 Redis 故障 fail-open 由 middleware 降级放行，
// 本 store 只如实上报）。
type RevocationStore struct {
	rdb *redis.Client
}

// NewRevocationStore 构造只读吊销检查源。
func NewRevocationStore(rdb *redis.Client) *RevocationStore {
	return &RevocationStore{rdb: rdb}
}

// RevokedAt 返回最近一次「吊销全部」时刻；从未吊销返回零值 + nil（redis.Nil 即
// 零值口径，M4 放行）。值形态由写入方 user-svc U24 决定：RFC3339Nano 字符串
// （`tokenTime` 固定 9 位小数），故按 RFC3339Nano 解析、不得按整数读——整数读法
// 对真实值必然解析失败，会让 GC37 的吊销检查恒走 middleware 的 fail-open 降级。
// 值存在但解析失败按 error 返回（数据损坏不得静默当「从未吊销」放行）。
func (s *RevocationStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	if userID == "" {
		return time.Time{}, fmt.Errorf("store: RevokedAt: userID is empty")
	}
	val, err := s.rdb.Get(ctx, "user:revoked_at:"+userID).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("store: RevokedAt %s: %w", userID, err)
	}
	ts, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: parse revoked at %s: %w", userID, err)
	}
	return ts.UTC(), nil
}
