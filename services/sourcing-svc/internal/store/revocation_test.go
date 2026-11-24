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

// TestRevokedAt_Hit 命中路径：写入方 user-svc U24 落的是 RFC3339Nano 字符串
// （token_store.go 的 tokenTime 固定 9 位小数），本 store 必须按同格式解析——
// 按整数读会让 GC37 的吊销检查恒落 middleware 的 fail-open 降级分支。
func TestRevokedAt_Hit(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	want := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, s.rdb.Set(t.Context(), "user:revoked_at:u-1", want.Format(time.RFC3339Nano), 0).Err())

	got, err := s.RevokedAt(t.Context(), "u-1")
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// TestRevokedAt_Hit_Nanos 纳秒精度不得被截断（tokenTime 固定 9 位小数即为保序）。
func TestRevokedAt_Hit_Nanos(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	want := time.Date(2026, 11, 22, 8, 30, 15, 123456789, time.UTC)
	require.NoError(t, s.rdb.Set(t.Context(), "user:revoked_at:u-1", want.Format(time.RFC3339Nano), 0).Err())

	got, err := s.RevokedAt(t.Context(), "u-1")
	require.NoError(t, err)
	require.True(t, want.Equal(got), "want %s got %s", want, got)
}

// TestRevokedAt_Nil_Zero 「从未吊销 → 零值 + nil」（redis.Nil 即零值口径，M4 放行）。
func TestRevokedAt_Nil_Zero(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))

	got, err := s.RevokedAt(t.Context(), "u-missing")
	require.NoError(t, err)
	require.True(t, got.IsZero())
}

// TestRevokedAt_BadValue_FailsClosed 值损坏按 error 返回，不得静默当「从未吊销」放行。
func TestRevokedAt_BadValue_FailsClosed(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))
	require.NoError(t, s.rdb.Set(t.Context(), "user:revoked_at:u-1", "not-a-time", 0).Err())

	_, err := s.RevokedAt(t.Context(), "u-1")
	require.ErrorContains(t, err, "parse revoked at")
}

// TestRevokedAt_EmptyUserID 空 user_id 直接 error，不查 `user:revoked_at:` 空键（jwtx 同口径）。
func TestRevokedAt_EmptyUserID(t *testing.T) {
	s := NewRevocationStore(newTestRedis(t))

	_, err := s.RevokedAt(t.Context(), "")
	require.ErrorContains(t, err, "userID is empty")
}
