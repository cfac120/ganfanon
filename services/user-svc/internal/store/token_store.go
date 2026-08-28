// Package store 内的 Redis 持久化组件：jwtx.TokenStore 的实现（refresh 已用
// 标记 + 吊销时间戳）。与 user_store.go 等 MySQL 存储并列，但刻意不挂入
// store.Store 聚合接口——那是 MySQL 用户/角色/标签的 DB 语义面，TokenStore
// 是 pkg/jwtx 定义的认证存储契约，两者仅共享"纯持久化、零业务规则"的分层
// 定位（GC25）；业务编排（失败计数、审计、错误映射）仍在 service 层。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/redis/go-redis/v9"
)

// tokenStoreTTL refresh 已用标记与吊销时间戳的 Redis TTL（与 refresh token 7d 有效期对齐）。
const tokenStoreTTL = 7 * 24 * time.Hour

// Redis key（GC17 user: 前缀；jwtx.TokenStore 接口只收 tokenID/userID，前缀在此拼接）。
func refreshUsedKey(tokenID string) string { return "user:refresh:" + tokenID }
func revokedAtKey(userID string) string    { return "user:revoked_at:" + userID }

// redisTokenStore 是 jwtx.TokenStore 的 Redis 实现。ctx 由调用链穿透
// （请求取消/超时可传播至 Redis 命令），不得替换为 Background。
type redisTokenStore struct {
	rdb *redis.Client
}

// NewRedisTokenStore 创建 Redis token store（authSvc 与 staffSvc 共用同一实例）。
func NewRedisTokenStore(rdb *redis.Client) jwtx.TokenStore {
	return redisTokenStore{rdb: rdb}
}

// MarkUsedIfAbsent 原子标记 tokenID 已使用（SET NX EX，rotation 语义只用 bool 返回值，
// value 为占位串）。err 非 nil 时调用方 fail-closed 终止 rotation。
func (s redisTokenStore) MarkUsedIfAbsent(ctx context.Context, tokenID string) (bool, error) {
	ok, err := s.rdb.SetNX(ctx, refreshUsedKey(tokenID), "1", tokenStoreTTL).Result()
	if err != nil {
		return false, fmt.Errorf("token store: mark used: %w", err)
	}
	return ok, nil
}

// RevokeAll 记录吊销全部时间戳（单 key 写入，无 SCAN 不动 user:refresh:*，
// J10 对用户当前持有的活 token 同样生效）。失败必须返回 error。
func (s redisTokenStore) RevokeAll(ctx context.Context, userID string) error {
	if err := s.rdb.Set(ctx, revokedAtKey(userID),
		time.Now().Format(time.RFC3339Nano), tokenStoreTTL).Err(); err != nil {
		return fmt.Errorf("token store: revoke all: %w", err)
	}
	return nil
}

// RevokedAt 返回该用户最近一次吊销全部时刻；从未吊销返回零值。
// 值存在但解析失败按 error 返回（数据损坏 fail-closed，不得放行 rotation）。
func (s redisTokenStore) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	val, err := s.rdb.Get(ctx, revokedAtKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("token store: revoked at: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("token store: parse revoked at: %w", err)
	}
	return t, nil
}
