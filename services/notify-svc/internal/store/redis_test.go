package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTestRedis 起 miniredis 并返回绑定它的客户端与 RedisStore。
func newTestRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client, *RedisStore) {
	t.Helper()
	mr := miniredis.RunT(t)
	// 关掉重试与长超时：本组只断言错误分类，不测 go-redis 自身的退避（GC14），
	// 默认重试会让「Redis 已关闭」两例白等数秒。
	rdb := redis.NewClient(&redis.Options{
		Addr: mr.Addr(), MaxRetries: -1,
		DialTimeout: 500 * time.Millisecond, ReadTimeout: 500 * time.Millisecond, WriteTimeout: 500 * time.Millisecond,
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return mr, rdb, NewRedis(rdb)
}

// mustSet 写入 miniredis 键并断言成功——测试前置条件失败须立即暴露，
// 不得让后续断言在「键根本没写进去」的状态下假绿。
func mustSet(t *testing.T, mr *miniredis.Miniredis, key, val string) {
	t.Helper()
	if err := mr.Set(key, val); err != nil {
		t.Fatalf("miniredis SET %s: %v", key, err)
	}
}

// TestRevokedAt_Missing — GC17 附表 A：redis.Nil = 从未吊销 → 零值时间 + nil error
// （不得报错，否则每个正常请求都会走 M4 降级并增不可用指标）。
func TestRevokedAt_Missing(t *testing.T) {
	_, _, s := newTestRedis(t)
	got, err := s.RevokedAt(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("RevokedAt on missing key: %v", err)
	}
	if !got.IsZero() {
		t.Errorf("RevokedAt = %v, want zero time", got)
	}
}

// TestRevokedAt_Value — 值 = time.RFC3339Nano 串，读回须等值（含纳秒）。
func TestRevokedAt_Value(t *testing.T) {
	mr, _, s := newTestRedis(t)
	want := time.Unix(1764115200, 123456789).UTC()
	mustSet(t, mr, "user:revoked_at:user-1", want.Format(time.RFC3339Nano))
	got, err := s.RevokedAt(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("RevokedAt: %v", err)
	}
	if !got.Equal(want) {
		t.Errorf("RevokedAt = %v, want %v", got, want)
	}
}

// TestRevokedAt_Malformed — GC37 / M4 fail-closed：解析失败必须返回可被
// errors.As 识别的 *time.ParseError（允许 %w 包装），middleware 据此 401 拒绝、
// 不进降级、不增 auth_revocation_check_unavailable_total。
func TestRevokedAt_Malformed(t *testing.T) {
	mr, _, s := newTestRedis(t)
	for _, bad := range []string{"garbage", "2026-13-45", "1764115200", ""} {
		t.Run(bad, func(t *testing.T) {
			mustSet(t, mr, "user:revoked_at:user-1", bad)
			_, err := s.RevokedAt(context.Background(), "user-1")
			if err == nil {
				t.Fatalf("RevokedAt(%q) = nil error, want parse error", bad)
			}
			if _, ok := errors.AsType[*time.ParseError](err); !ok {
				t.Errorf("error %v is not a *time.ParseError — middleware would degrade instead of 401", err)
			}
		})
	}
}

// TestRevokedAt_StoreUnavailable — 仅 Redis 不可用按 M4 降级放行：
// 返回的 error 不得是 *time.ParseError（否则会被误判为 fail-closed 401）。
func TestRevokedAt_StoreUnavailable(t *testing.T) {
	mr, _, s := newTestRedis(t)
	mr.Close()
	_, err := s.RevokedAt(context.Background(), "user-1")
	if err == nil {
		t.Fatal("RevokedAt with Redis down = nil error, want unavailable error")
	}
	if _, ok := errors.AsType[*time.ParseError](err); ok {
		t.Errorf("unavailable error masquerades as ParseError: %v", err)
	}
}

// TestRoleMembers_CacheHit — N21：键名 notify:role_members:{role}:{region_id}，
// region_id 段恒 0（#22 固定传 0）；TTL 5min；命中返回 ok=true。
func TestRoleMembers_CacheHit(t *testing.T) {
	mr, _, s := newTestRedis(t)
	ctx := context.Background()
	if err := s.SetRoleMembers(ctx, "senior_admin", 0, []string{"u1", "u2"}); err != nil {
		t.Fatalf("SetRoleMembers: %v", err)
	}
	const key = "notify:role_members:senior_admin:0"
	if !mr.Exists(key) {
		t.Fatalf("cache key %q not written; keys = %v", key, mr.Keys())
	}
	if ttl := mr.TTL(key); ttl != 5*time.Minute {
		t.Errorf("TTL = %v, want 5m", ttl)
	}
	got, ok, err := s.GetRoleMembers(ctx, "senior_admin", 0)
	if err != nil || !ok {
		t.Fatalf("GetRoleMembers = %v, ok=%v, err=%v; want hit", got, ok, err)
	}
	if len(got) != 2 || got[0] != "u1" || got[1] != "u2" {
		t.Errorf("members = %v, want [u1 u2]", got)
	}
}

// TestRoleMembers_RegionDimension — N21：键必须带 region_id 维度，
// 不同区域不得串结果（0 = 不限区域）。
func TestRoleMembers_RegionDimension(t *testing.T) {
	mr, _, s := newTestRedis(t)
	ctx := context.Background()
	if err := s.SetRoleMembers(ctx, "senior_admin", 0, []string{"all"}); err != nil {
		t.Fatalf("SetRoleMembers region 0: %v", err)
	}
	if err := s.SetRoleMembers(ctx, "senior_admin", 3, []string{"region3"}); err != nil {
		t.Fatalf("SetRoleMembers region 3: %v", err)
	}
	if !mr.Exists("notify:role_members:senior_admin:3") {
		t.Fatalf("region-scoped key missing; keys = %v", mr.Keys())
	}
	got, ok, err := s.GetRoleMembers(ctx, "senior_admin", 3)
	if err != nil || !ok || len(got) != 1 || got[0] != "region3" {
		t.Errorf("region 3 = %v ok=%v err=%v, want [region3]", got, ok, err)
	}
	got, ok, err = s.GetRoleMembers(ctx, "senior_admin", 0)
	if err != nil || !ok || len(got) != 1 || got[0] != "all" {
		t.Errorf("region 0 = %v ok=%v err=%v, want [all]", got, ok, err)
	}
}

// TestRoleMembers_MissAndFailures — N21：缓存只是加速层——未命中 / Redis 故障 /
// 垃圾串一律 ok=false 且 err=nil，由调用方按未命中直调 gRPC，不得让事件失败。
func TestRoleMembers_MissAndFailures(t *testing.T) {
	mr, _, s := newTestRedis(t)
	ctx := context.Background()

	t.Run("miss", func(t *testing.T) {
		got, ok, err := s.GetRoleMembers(ctx, "senior_admin", 0)
		if ok || err != nil || got != nil {
			t.Errorf("miss = %v ok=%v err=%v, want nil/false/nil", got, ok, err)
		}
	})

	t.Run("garbage_value", func(t *testing.T) {
		mustSet(t, mr, "notify:role_members:senior_admin:0", "not-json")
		got, ok, err := s.GetRoleMembers(ctx, "senior_admin", 0)
		if ok || err != nil || got != nil {
			t.Errorf("garbage = %v ok=%v err=%v, want nil/false/nil", got, ok, err)
		}
	})

	t.Run("redis_down", func(t *testing.T) {
		mr.Close()
		got, ok, err := s.GetRoleMembers(ctx, "senior_admin", 0)
		if ok || err != nil || got != nil {
			t.Errorf("down = %v ok=%v err=%v, want nil/false/nil", got, ok, err)
		}
		if err := s.SetRoleMembers(ctx, "senior_admin", 0, []string{"u1"}); err == nil {
			t.Error("SetRoleMembers with Redis down = nil error, want error (caller only WARNs)")
		}
	})
}

// TestPubSub_RoundTrip — N4：全局频道 notify:ws:broadcast 的发布 / 订阅原语。
func TestPubSub_RoundTrip(t *testing.T) {
	_, _, s := newTestRedis(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ch, unsub, err := s.Subscribe(ctx, "notify:ws:broadcast")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()

	const payload = `{"origin":"a","ids":["u1"]}`
	if err := s.Publish(ctx, "notify:ws:broadcast", payload); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case got := <-ch:
		if got != payload {
			t.Errorf("received %q, want %q", got, payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for published payload")
	}
}

// TestPubSub_CancelClosesChannel — 取消函数须关闭返回的 channel，
// 供 Hub.Run 感知后重订（N4 底板自愈）；不得泄漏 goroutine。
func TestPubSub_CancelClosesChannel(t *testing.T) {
	_, _, s := newTestRedis(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ch, unsub, err := s.Subscribe(ctx, "notify:ws:broadcast")
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	unsub()
	// 关闭前可能仍有缓冲消息：排空后必须见到关闭，且全程有界等待。
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("channel not closed after cancel")
		}
	}
}

// TestPubSub_CtxCancelClosesChannel — ctx 结束时同样关闭 channel（关停路径）。
func TestPubSub_CtxCancelClosesChannel(t *testing.T) {
	_, _, s := newTestRedis(t)
	ctx, cancel := context.WithCancel(t.Context())
	ch, unsub, err := s.Subscribe(ctx, "notify:ws:broadcast")
	if err != nil {
		cancel()
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()
	cancel()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("channel not closed after ctx cancel")
		}
	}
}
