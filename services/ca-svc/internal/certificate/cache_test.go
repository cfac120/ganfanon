package certificate_test

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cert "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
)

// MR122：ctx 统一取 context.Background()——与同包 service / verify / audit 用例一致
//（此前 t.Context() 仅本文件使用，两种习惯并存）。
// MR121：裸 if 断言统一为 testify（断言值不变）。

// newTestCache 创建连接 miniredis 的 Cache 实例，用于单元测试（无 Docker 依赖）。
func newTestCache(t *testing.T) cert.Cache {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return cert.NewRedisCache(rdb)
}

func TestCache_AddAndIsRevoked(t *testing.T) {
	cache := newTestCache(t)
	ctx := context.Background()

	// 未添加的 serial 返回 false（成功响应，不是错误）
	revoked, err := cache.IsRevoked(ctx, "SN-001")
	require.NoError(t, err, "IsRevoked returned unexpected error")
	assert.False(t, revoked, "IsRevoked should return false for missing serial")

	// 添加后返回 true
	require.NoError(t, cache.AddRevoked(ctx, "SN-001"), "AddRevoked returned unexpected error")
	revoked, err = cache.IsRevoked(ctx, "SN-001")
	require.NoError(t, err, "IsRevoked after AddRevoked returned error")
	assert.True(t, revoked, "IsRevoked should return true after AddRevoked")
}

func TestCache_RedisDown_Degrades(t *testing.T) {
	// 连接一个已关闭的 miniredis 模拟 Redis 不可用
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := cert.NewRedisCache(rdb)
	_ = rdb.Close() // 关闭连接

	ctx := context.Background()

	// IsRevoked 返回 (false, error)，不 panic
	revoked, err := cache.IsRevoked(ctx, "SN-001")
	require.Error(t, err, "IsRevoked should return error when Redis is down")
	assert.False(t, revoked, "IsRevoked should return false (zero value) when Redis is down")
}

func TestCache_AddRevoked_Error(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := cert.NewRedisCache(rdb)
	_ = rdb.Close() // 关闭连接

	ctx := context.Background()

	err := cache.AddRevoked(ctx, "SN-001")
	require.Error(t, err, "AddRevoked should return error when Redis is down")
}
