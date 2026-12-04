// Package auth 承载 gateway 的入站身份面：Bearer 验签装配、Redis 吊销只读检查、
// SSR 会话 cookie 的签发与校验、身份头剥离注入，以及本层拒绝的审计包装
// （GW1 / GW16① / GC37 / GC50 / GC55 / FW6–FW9）。
//
// 验签与吊销判定的唯一实现是 pkg/middleware（M4 / M7）：本包只做装配与适配，
// 不自写第三套 JWT 验签、不签 gateway service token。
package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// revokedAtKeyPrefix 是 GC17 附表 A 登记的吊销键前缀。gateway 账号只读该键，
// 不读写 ratelimit:*（限流为进程内令牌桶，GW3）。
const revokedAtKeyPrefix = "user:revoked_at:"

// RedisRevocation 是 middleware.RevocationChecker 的 gateway 实现。
// 客户端生命周期归 cmd（启动 Ping fail-fast、关停时释放）。
type RedisRevocation struct {
	rdb *redis.Client
}

// NewRedisRevocation 由注入的客户端构造只读吊销检查器。
func NewRedisRevocation(client *redis.Client) *RedisRevocation {
	return &RedisRevocation{rdb: client}
}

// RevokedAt 读 user:revoked_at:{user_id}，如实分类三分支供 M4 处置：
//   - redis.Nil（从未吊销）→ 零值时间 + nil
//   - 值解析失败 → 以 %w 包装 *time.ParseError，M4 识别后 401 拒绝（fail-closed，
//     不进降级、不增 auth_revocation_check_unavailable_total）
//   - 其他 Redis 错误 → 非 ParseError 上抛，M4 按不可用降级放行 + WARN + 计数
func (r *RedisRevocation) RevokedAt(ctx context.Context, userID string) (time.Time, error) {
	val, err := r.rdb.Get(ctx, revokedAtKeyPrefix+userID).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("auth: read revoked_at: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, val)
	if err != nil {
		return time.Time{}, fmt.Errorf("auth: parse revoked_at: %w", err)
	}
	return at, nil
}
