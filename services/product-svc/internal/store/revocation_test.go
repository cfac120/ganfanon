package store

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// TestRevokedAt_Hit 锁命中路径：读取 user:revoked_at:{id} 并解析 RFC3339Nano（GC37 / M4 口径）。
func TestRevokedAt_Hit(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	want := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.rdb.Set(t.Context(), "user:revoked_at:u-1", want.Format(time.RFC3339Nano), 0).Err())

	got, err := s.RevokedAt(t.Context(), "u-1")
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// TestRevokedAt_Nil_Zero 锁「从未吊销 → 零值 + nil」口径（redis.Nil 即零值，M4 放行）。
func TestRevokedAt_Nil_Zero(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	got, err := s.RevokedAt(t.Context(), "u-missing")
	require.NoError(t, err)
	require.True(t, got.IsZero())
}

// TestRevokedAt_BadValue_FailsClosed 锁「值损坏 fail-closed」：解析失败必须返回 error（不得放行）。
func TestRevokedAt_BadValue_FailsClosed(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	require.NoError(t, s.rdb.Set(t.Context(), "user:revoked_at:u-1", "not-a-time", 0).Err())

	_, err := s.RevokedAt(t.Context(), "u-1")
	require.ErrorContains(t, err, "parse revoked at")
}
