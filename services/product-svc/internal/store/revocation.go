// Package store 承载跨域的服务级持久化件（吊销查询只读代理）。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// RevocationStore 只读查询 user:revoked_at:{user_id}（GC37 / M4 校验侧口径，
// ACL 只读——PR21 / GC17 附表 B；写方为 user-svc）。
// 契约参照 user-svc internal/store/token_store.go 的 RevokedAt。
type RevocationStore struct {
	rdb *redis.Client
}

// NewRevocationStore 创建吊销查询代理。
func NewRevocationStore(rdb *redis.Client) *RevocationStore {
	return &RevocationStore{rdb: rdb}
}

// RevokedAt 返回最近一次「吊销全部」时刻；从未吊销返回零值 + nil
// （redis.Nil 即零值口径，GC37 / M4）。值存在但解析失败按 error 返回
// （数据损坏 fail-closed，不得放行）。
func (s *RevocationStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	val, err := s.rdb.Get(ctx, "user:revoked_at:"+userID).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("revocation store: get revoked at: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("revocation store: parse revoked at: %w", err)
	}
	return t, nil
}
