package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return mr, rdb
}

func TestRedisRevocation_MissingKey(t *testing.T) {
	_, rdb := newTestRedis(t)
	store := NewRedisRevocation(rdb)
	at, err := store.RevokedAt(context.Background(), "user-never-revoked")
	require.NoError(t, err)
	assert.True(t, at.IsZero(), "redis.Nil 必须归一为零值时间，不得报错")
}

func TestRedisRevocation_ValidValue(t *testing.T) {
	mr, rdb := newTestRedis(t)
	want := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, mr.Set("user:revoked_at:user-1", want.Format(time.RFC3339Nano)))

	store := NewRedisRevocation(rdb)
	at, err := store.RevokedAt(context.Background(), "user-1")
	require.NoError(t, err)
	assert.True(t, at.Equal(want))
}

// TestRedisRevocation_KeyPrefix 守住 GC17 附表 A 的唯一键名：只读 user:revoked_at:{user_id}。
func TestRedisRevocation_KeyPrefix(t *testing.T) {
	mr, rdb := newTestRedis(t)
	require.NoError(t, mr.Set("revoked_at:user-1", time.Now().Format(time.RFC3339Nano)))
	require.NoError(t, mr.Set("user:revoked_at:user-2", time.Now().Format(time.RFC3339Nano)))

	store := NewRedisRevocation(rdb)
	at, err := store.RevokedAt(context.Background(), "user-1")
	require.NoError(t, err)
	assert.True(t, at.IsZero(), "不得读无前缀的键")

	at, err = store.RevokedAt(context.Background(), "user-2")
	require.NoError(t, err)
	assert.False(t, at.IsZero())
}

func TestRedisRevocation_MalformedValueFailClosed(t *testing.T) {
	mr, rdb := newTestRedis(t)
	require.NoError(t, mr.Set("user:revoked_at:user-bad", "yesterday"))

	store := NewRedisRevocation(rdb)
	at, err := store.RevokedAt(context.Background(), "user-bad")
	require.Error(t, err)
	assert.True(t, at.IsZero())
	var parseErr *time.ParseError
	require.True(t, errors.As(err, &parseErr), "必须以 %%w 包装 *time.ParseError 供 M4 fail-closed，got %T", err)
}

func TestRedisRevocation_UnavailableIsNotParseError(t *testing.T) {
	mr, rdb := newTestRedis(t)
	mr.Close()

	store := NewRedisRevocation(rdb)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := store.RevokedAt(ctx, "user-1")
	require.Error(t, err)
	var parseErr *time.ParseError
	assert.False(t, errors.As(err, &parseErr), "可用性故障不得伪装成值损坏（否则绕过 M4 降级）")
}

func TestRedisRevocation_ReadOnly(t *testing.T) {
	mr, rdb := newTestRedis(t)
	require.NoError(t, mr.Set("user:revoked_at:user-1", time.Now().Format(time.RFC3339Nano)))
	before := mr.Keys()

	store := NewRedisRevocation(rdb)
	_, err := store.RevokedAt(context.Background(), "user-1")
	require.NoError(t, err)
	_, err = store.RevokedAt(context.Background(), "user-absent")
	require.NoError(t, err)
	assert.ElementsMatch(t, before, mr.Keys(), "gateway 只读吊销键，不得写入任何 Redis key")
}
