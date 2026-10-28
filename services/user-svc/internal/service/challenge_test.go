package service_test

import (
	"context"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newChallengeService(t *testing.T) (*service.ChallengeService, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return service.NewChallengeService(rdb), rdb
}

func TestChallenge_CreateConsumeOnce(t *testing.T) {
	svc, rdb := newChallengeService(t)
	ctx := context.Background()
	id, nonce, err := svc.Create(ctx)
	require.NoError(t, err)
	assert.Len(t, nonce, 64)
	assert.Greater(t, rdb.Exists(ctx, "user:challenge:"+id).Val(), int64(0))

	got, ok, err := svc.Consume(ctx, id)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, nonce, got)

	_, ok, err = svc.Consume(ctx, id)
	require.NoError(t, err)
	assert.False(t, ok, "GETDEL 单次消费")
}

func TestChallenge_ConsumeMissing(t *testing.T) {
	svc, _ := newChallengeService(t)
	_, ok, err := svc.Consume(context.Background(), "missing")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestChallenge_ConcurrentConsumeOnlyOne(t *testing.T) {
	svc, _ := newChallengeService(t)
	ctx := context.Background()
	id, _, err := svc.Create(ctx)
	require.NoError(t, err)

	const workers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	for range workers {
		wg.Go(func() {
			_, ok, err := svc.Consume(ctx, id)
			assert.NoError(t, err)
			if ok {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 1, successes)
}
