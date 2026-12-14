//go:build integration

package integration

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrderSequence_RedisFallbackConcurrent(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	badRDB := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 50 * time.Millisecond, MaxRetries: 1})
	t.Cleanup(func() { _ = badRDB.Close() })
	app.deps.Seq = order.NewRedisSequenceAllocator(badRDB, app.st, order.RealClock{})
	svc := order.NewOrderService(app.deps)

	const n = 8
	start := make(chan struct{})
	ids := make([]string, n)
	numbers := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.CreateOrder(context.Background(), validInput(newKey()))
			if err != nil {
				errs[i] = err
				return
			}
			ids[i], numbers[i] = res.Order.Order.ID, res.Order.Order.OrderNo
		}()
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}

	seenIDs, seenNumbers, seenSeq := map[string]bool{}, map[string]bool{}, map[int]bool{}
	for i := range n {
		assert.False(t, seenIDs[ids[i]], "订单 ID 重复")
		assert.False(t, seenNumbers[numbers[i]], "订单号重复: %s", numbers[i])
		seenIDs[ids[i]], seenNumbers[numbers[i]] = true, true
		parts := strings.Split(numbers[i], "-")
		require.Len(t, parts, 3)
		seq, err := strconv.Atoi(parts[2])
		require.NoError(t, err)
		seenSeq[seq] = true
	}
	for seq := 1; seq <= n; seq++ {
		assert.True(t, seenSeq[seq], "DB 降级序号缺 %d", seq)
	}
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM order_seq`))
	assert.Equal(t, int64(n), countRows(t, app.db, `SELECT seq FROM order_seq`))
}
