package order

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRedisSequence — OR18：INCR 日键 + 48h TTL + ORD-{yyyymmdd}-{seq} 格式 +
// Asia/Shanghai 日界；Redis 故障上抛由 service 降级；DB 路径复用调用方 tx。
func TestRedisSequence(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	_, fs, _, _, _, _, _, _, _ := testDeps(t)
	clock := fakeClock{t: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)} // Shanghai 16:00 同日
	a := NewRedisSequenceAllocator(rdb, fs, clock)

	no, err := a.NextRedisOrderNo(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "ORD-20261121-1", no)
	no, err = a.NextRedisOrderNo(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "ORD-20261121-2", no)
	assert.Equal(t, 48*time.Hour, mr.TTL("order:seq:20261121"))

	t.Run("Shanghai 日界（17:00 UTC = 次日 01:00）", func(t *testing.T) {
		a2 := NewRedisSequenceAllocator(rdb, fs, fakeClock{t: time.Date(2026, 11, 21, 17, 0, 0, 0, time.UTC)})
		no, err := a2.NextRedisOrderNo(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "ORD-20261122-1", no)
	})
	t.Run("历史永久 key → INCR 同时补 TTL", func(t *testing.T) {
		require.NoError(t, mr.Set("order:seq:20261123", "41"))
		a2 := NewRedisSequenceAllocator(rdb, fs, fakeClock{t: time.Date(2026, 11, 22, 17, 0, 0, 0, time.UTC)})
		no, err := a2.NextRedisOrderNo(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "ORD-20261123-42", no)
		assert.Equal(t, 48*time.Hour, mr.TTL("order:seq:20261123"))
	})
	t.Run("Redis 故障 → 错误上抛", func(t *testing.T) {
		mr.Close()
		_, err := a.NextRedisOrderNo(context.Background())
		require.Error(t, err)
	})
	t.Run("DB 路径格式与 tx 复用", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		mock.ExpectBegin()
		tx, err := db.Begin()
		require.NoError(t, err)
		fs.nextDBSeq = func(_ context.Context, gotTx *sql.Tx, day string) (uint64, error) {
			require.Same(t, tx, gotTx, "必须复用调用方 tx")
			assert.Equal(t, "20261121", day)
			return 7, nil
		}
		a3 := NewRedisSequenceAllocator(rdb, fs, clock)
		no, err := a3.NextDBOrderNo(context.Background(), tx)
		require.NoError(t, err)
		assert.Equal(t, "ORD-20261121-7", no)
	})
}
