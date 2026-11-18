package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// RevocationStore access token 吊销检查（GC17 附表 B：sourcing 账号只读 user:revoked_at:*；
// 契约参照 user-svc internal/store/token_store.go 的 RevokedAt）。
type RevocationStore struct {
	rdb *redis.Client
}

// NewRevocationStore 构造只读吊销检查源。
func NewRevocationStore(rdb *redis.Client) *RevocationStore {
	return &RevocationStore{rdb: rdb}
}

// RevokedAt 返回最近一次「吊销全部」时刻；从未吊销返回零值 + nil。
// Redis 故障返回 error（GC37：校验侧 fail-open 由 middleware 按错误降级放行，
// 本 store 只如实上报）。
func (s *RevocationStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	if userID == "" {
		return time.Time{}, fmt.Errorf("store: RevokedAt: userID is empty")
	}
	ts, err := s.rdb.Get(ctx, "user:revoked_at:"+userID).Int64()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("store: RevokedAt %s: %w", userID, err)
	}
	return time.Unix(ts, 0).UTC(), nil
}
