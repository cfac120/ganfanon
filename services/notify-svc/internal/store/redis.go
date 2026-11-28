package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis key 与 TTL（GC17 附表 A 为唯一源，本服务只这三个面）：
//   - user:revoked_at:{user_id}：只读，写方 user-svc，TTL 900s 由写方承担
//   - notify:role_members:{role}:{region_id}：角色解析缓存，TTL 5min
//   - notify:ws:broadcast：Pub/Sub 频道，无持久化（故必须有 N24 ② 跳号自愈）
//
// 不得新增 key 或频道；ACL（附表 B notify 账号）只放行上述三面。
const (
	revokedAtKeyPrefix   = "user:revoked_at:"
	roleMembersKeyPrefix = "notify:role_members:"
	roleMembersTTL       = 5 * time.Minute
)

// subscribeBuffer 是订阅转发 channel 的缓冲：Hub.Run 及时消费，有界缓冲防内存无界增长。
const subscribeBuffer = 256

// RedisStore 承载本服务的三个 Redis 面：吊销读源（GC37 / M4）、WS 广播底板（N4）、
// 角色解析缓存（N21）。单个 *redis.Client 同时服务三者，不另建连接。
type RedisStore struct {
	rdb *redis.Client
}

// NewRedis 由注入的客户端构造；客户端生命周期归 cmd（关停时释放）。
func NewRedis(rdb *redis.Client) *RedisStore { return &RedisStore{rdb: rdb} }

// RevokedAt 实现 middleware.RevocationChecker：读 user:revoked_at:{user_id}。
//
// 三分支口径由 pkg/middleware 统一处置，本函数只负责如实分类：
//   - redis.Nil（从未吊销）→ 零值时间 + nil
//   - 值解析失败 → 以 %w 包装 *time.ParseError，middleware 识别后 401 拒绝（fail-closed，
//     不进降级、不增不可用指标）
//   - 其他 Redis 错误 → 原样上抛（非 ParseError），middleware 按不可用降级放行
func (s *RedisStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	val, err := s.rdb.Get(ctx, revokedAtKeyPrefix+userID).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("store: read revoked_at: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: parse revoked_at: %w", err)
	}
	return at, nil
}

// Publish 向频道发布一条 payload（N4）。失败由调用方仅 WARN——
// 广播丢失不影响消息可达性（已先落库，N31），客户端按 N24 ② 自愈。
func (s *RedisStore) Publish(ctx context.Context, channel, payload string) error {
	if err := s.rdb.Publish(ctx, channel, payload).Err(); err != nil {
		return fmt.Errorf("store: publish %s: %w", channel, err)
	}
	return nil
}

// Subscribe 订阅频道并返回 payload channel 与取消函数（N4）。
//
// 连接断开或 ctx 结束时关闭返回的 channel，供 Hub.Run 感知后退避重订；
// 重订间隙丢失的广播由 N24 ② 跳号自愈兜底（Pub/Sub 无持久化）。
// 先 Receive 取订阅确认，失败即关闭并返回 error（不得返回一个永不产出的 channel）。
func (s *RedisStore) Subscribe(ctx context.Context, channel string) (<-chan string, func(), error) {
	sub := s.rdb.Subscribe(ctx, channel)
	if _, err := sub.Receive(ctx); err != nil {
		_ = sub.Close()
		return nil, nil, fmt.Errorf("store: subscribe %s: %w", channel, err)
	}
	out := make(chan string, subscribeBuffer)
	go func() {
		defer close(out)
		// Channel 须在 Receive 之后创建（go-redis：Channel 创建后不得再用 Receive*）；
		// 它随 PubSub 关闭而关闭，并自带 ping 健康检查与重订。
		msgs := sub.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-msgs:
				if !ok {
					return
				}
				select {
				case out <- msg.Payload:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, func() { _ = sub.Close() }, nil
}

// roleMembersKey 拼角色缓存键；region_id 段必须存在（N21：不带该维度会把
// 区域定向结果串给不限区域的调用）。#22 固定传 0。
func roleMembersKey(role string, regionID uint32) string {
	return roleMembersKeyPrefix + role + ":" + strconv.FormatUint(uint64(regionID), 10)
}

// GetRoleMembers 读角色缓存。任何失败（未命中 / Redis 故障 / 垃圾串）一律
// (nil, false, nil)——缓存只是加速层，调用方按未命中直调 gRPC，
// 不得让 Redis 故障使事件失败（N21）。
func (s *RedisStore) GetRoleMembers(ctx context.Context, role string, regionID uint32) ([]string, bool, error) {
	val, err := s.rdb.Get(ctx, roleMembersKey(role, regionID)).Result()
	if err != nil {
		return nil, false, nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(val), &ids); err != nil || len(ids) == 0 {
		return nil, false, nil
	}
	return ids, true, nil
}

// SetRoleMembers 写角色缓存（TTL 5min）。失败返回 error 由调用方仅 WARN，
// 不影响本次解析结果的使用（N21）。「只缓存非空成功结果」的判据在 service.resolveRoles。
func (s *RedisStore) SetRoleMembers(ctx context.Context, role string, regionID uint32, ids []string) error {
	raw, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("store: marshal role members: %w", err)
	}
	if err := s.rdb.Set(ctx, roleMembersKey(role, regionID), raw, roleMembersTTL).Err(); err != nil {
		return fmt.Errorf("store: cache role members: %w", err)
	}
	return nil
}
