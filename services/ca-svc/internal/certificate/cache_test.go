package certificate_test

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	cert "github.com/cfac120/ganfanon/services/ca-svc/internal/certificate"
)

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
	ctx := t.Context()

	// 未添加的 serial 返回 false（成功响应，不是错误）
	revoked, err := cache.IsRevoked(ctx, "SN-001")
	if err != nil {
		t.Fatalf("IsRevoked returned unexpected error: %v", err)
	}
	if revoked {
		t.Fatal("IsRevoked should return false for missing serial")
	}

	// 添加后返回 true
	if err := cache.AddRevoked(ctx, "SN-001"); err != nil {
		t.Fatalf("AddRevoked returned unexpected error: %v", err)
	}
	revoked, err = cache.IsRevoked(ctx, "SN-001")
	if err != nil {
		t.Fatalf("IsRevoked after AddRevoked returned error: %v", err)
	}
	if !revoked {
		t.Fatal("IsRevoked should return true after AddRevoked")
	}
}

func TestCache_RedisDown_Degrades(t *testing.T) {
	// 连接一个已关闭的 miniredis 模拟 Redis 不可用
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := cert.NewRedisCache(rdb)
	_ = rdb.Close() // 关闭连接

	ctx := t.Context()

	// IsRevoked 返回 (false, error)，不 panic
	revoked, err := cache.IsRevoked(ctx, "SN-001")
	if err == nil {
		t.Fatal("IsRevoked should return error when Redis is down")
	}
	if revoked {
		t.Fatal("IsRevoked should return false (zero value) when Redis is down")
	}
}

func TestCache_AddRevoked_Error(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	cache := cert.NewRedisCache(rdb)
	_ = rdb.Close() // 关闭连接

	ctx := t.Context()

	err := cache.AddRevoked(ctx, "SN-001")
	if err == nil {
		t.Fatal("AddRevoked should return error when Redis is down")
	}
}
