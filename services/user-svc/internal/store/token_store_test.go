package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTokenStore(t *testing.T) (store.TokenStore, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return store.NewRedisTokenStore(rdb), rdb
}

// TestRevokeAll_ConcurrentRotateLeavesNoActiveEntry 吊销与 rotation 并发时，
// Lua 原子删除不得留下 rotation 新建的 active 条目（U24 全量吊销）。
func TestRevokeAll_ConcurrentRotateLeavesNoActiveEntry(t *testing.T) {
	st, _ := newTokenStore(t)
	ctx := context.Background()
	for i := range 50 {
		oldHash := fmt.Sprintf("old-%d", i)
		newHash := oldHash + "-new"
		require.NoError(t, st.Issue(ctx, "U-1", oldHash, "cipher", "", time.Now()))

		var revokeErr, rotateErr error
		rotateAt := time.Now() // 请求快照时刻须早于并发 Revoke，模拟真实 Refresh 调用
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			revokeErr = st.RevokeAll(ctx, "U-1")
		}()
		go func() {
			defer wg.Done()
			_, rotateErr = st.Rotate(ctx, "U-1", oldHash, newHash, "new-cipher", rotateAt)
		}()
		wg.Wait()
		require.NoError(t, revokeErr)
		require.NoError(t, rotateErr)

		entry, ok, err := st.Entry(ctx, "U-1", newHash)
		require.NoError(t, err)
		if ok {
			assert.NotEqual(t, store.RefreshStatusActive, entry.Status,
				"RevokeAll 返回后不得遗留 active refresh 条目")
		}
	}
}

// TestRevokeAll_ScanFallback idx 缺失时仍应删除条目与反查键（J10 兜底）。
func TestRevokeAll_ScanFallback(t *testing.T) {
	st, rdb := newTokenStore(t)
	ctx := context.Background()
	require.NoError(t, st.Issue(ctx, "U-1", "hash-a", "c1", "", time.Now()))
	require.NoError(t, st.Issue(ctx, "U-1", "hash-b", "c2", "", time.Now()))
	require.NoError(t, rdb.Del(ctx, "user:refresh_idx:U-1").Err())

	require.NoError(t, st.RevokeAll(ctx, "U-1"))
	for _, key := range []string{
		"user:refresh:U-1:hash-a", "user:refresh:U-1:hash-b",
		"user:refresh_lookup:hash-a", "user:refresh_lookup:hash-b",
	} {
		n, err := rdb.Exists(ctx, key).Result()
		require.NoError(t, err)
		assert.Zero(t, n, key)
	}
	revoked, err := rdb.Exists(ctx, "user:revoked_at:U-1").Result()
	require.NoError(t, err)
	assert.Greater(t, revoked, int64(0))
}

// TestRevokeAll_PartialIndex 索引非空但漏成员时，SCAN 兜底仍须删除全部条目与反查键。
func TestRevokeAll_PartialIndex(t *testing.T) {
	st, rdb := newTokenStore(t)
	ctx := context.Background()
	require.NoError(t, st.Issue(ctx, "U-1", "hash-a", "c1", "", time.Now()))
	require.NoError(t, st.Issue(ctx, "U-1", "hash-b", "c2", "", time.Now()))
	require.NoError(t, rdb.SRem(ctx, "user:refresh_idx:U-1", "hash-b").Err())

	require.NoError(t, st.RevokeAll(ctx, "U-1"))
	for _, key := range []string{
		"user:refresh:U-1:hash-a", "user:refresh:U-1:hash-b",
		"user:refresh_lookup:hash-a", "user:refresh_lookup:hash-b",
	} {
		n, err := rdb.Exists(ctx, key).Result()
		require.NoError(t, err)
		assert.Zero(t, n, key)
	}
}
