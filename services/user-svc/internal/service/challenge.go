package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// challengeTTL PoP nonce 有效期（GC17 附表 A：user:challenge:{nonce_id} TTL 5min）。
const challengeTTL = 5 * time.Minute

// ChallengeService 注册 / 补发的 PoP nonce 签发与单次消耗（U2 / U21 ③）。
// nonce_id 是 Redis 键 user:challenge:{nonce_id} 的定位符，注册 / 补发请求必须回传；
// 消耗经 GETDEL 单命令原子完成——同 nonce_id 的并发提交只有一个能通过验签。
type ChallengeService struct {
	rdb *redis.Client
}

// NewChallengeService 组装 ChallengeService。
func NewChallengeService(rdb *redis.Client) *ChallengeService {
	return &ChallengeService{rdb: rdb}
}

func challengeKey(nonceID string) string { return "user:challenge:" + nonceID }

// Create 签发一组 {nonce_id, nonce}（GET /api/v1/auth/challenge 响应）。
func (s *ChallengeService) Create(ctx context.Context) (nonceID, nonce string, err error) {
	nonceID = uuid.NewString()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("challenge: generate nonce: %w", err)
	}
	nonce = hex.EncodeToString(b)
	if err := s.rdb.Set(ctx, challengeKey(nonceID), nonce, challengeTTL).Err(); err != nil {
		return "", "", fmt.Errorf("challenge: store nonce: %w", err)
	}
	return nonceID, nonce, nil
}

// Consume GETDEL 单次消耗 nonce；ok=false 表示 nonce_id 不存在或已被消费
// （重复提交 / 幂等重放的拦截点，U21 ③）。
func (s *ChallengeService) Consume(ctx context.Context, nonceID string) (nonce string, ok bool, err error) {
	val, err := s.rdb.GetDel(ctx, challengeKey(nonceID)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("challenge: consume nonce: %w", err)
	}
	return val, true, nil
}
