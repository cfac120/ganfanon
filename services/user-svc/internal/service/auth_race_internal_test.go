package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRejectIfRevokedSince 身份快照后发生 RevokeAll 必须拒绝；快照晚于吊销则放行。
func TestRejectIfRevokedSince(t *testing.T) {
	prevLogger := logger.Current()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithServiceName("auth-race-test"),
		logger.WithLogDir(t.TempDir()))
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanup()
		// L13 后不得把全局置 nil（后续测试会 panic）：恢复进入前的 logger。
		if prevLogger == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prevLogger)
	})

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc := NewAuthService(nil, store.NewRedisTokenStore(rdb), rdb, "test-secret", nil, nil)

	before := time.Now().Add(-time.Second)
	revokedAt := time.Now()
	require.NoError(t, rdb.Set(context.Background(), "user:revoked_at:u1",
		revokedAt.Format(time.RFC3339Nano), 15*time.Minute).Err())

	err = svc.rejectIfRevokedSince(context.Background(), "u1", before)
	appErr, ok := errors.AsType[*apperr.AppError](err)
	require.True(t, ok)
	assert.Equal(t, apperr.ErrUnauthorized.Code, appErr.Code)

	assert.NoError(t, svc.rejectIfRevokedSince(context.Background(), "u1", time.Now()),
		"吊销前已完成快照的新登录不应被误拒")
}
