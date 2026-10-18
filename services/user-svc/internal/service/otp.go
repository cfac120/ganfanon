// Package service 是 user-svc 的业务服务层（分层约定见 rbac.go 包注释）。
package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// OTPSender 发送验证码邮件的出站接口。定义在消费方（service），
// SMTP 实现放 client 包（出站适配层），测试用 mock 实现。
type OTPSender interface {
	Send(ctx context.Context, to, code string) error
}

// OTPService OTP 发送与核验（实施计划 §4.2 U2）。
type OTPService struct {
	rdb    *redis.Client
	sender OTPSender
}

// NewOTPService 组装 OTPService：rdb 存验证码与限频计数，sender 投递邮件。
func NewOTPService(rdb *redis.Client, sender OTPSender) *OTPService {
	return &OTPService{rdb: rdb, sender: sender}
}

// U2 限频/有效期常量：60s 闸门 + 滚动 24h 日限额 10 次 + OTP 5min + 每码 3 次失败。
const (
	sendGateTTL  = 60 * time.Second
	sendDailyTTL = 24 * time.Hour
	sendDailyMax = 10
	otpTTL       = 5 * time.Minute
	otpMaxTries  = 3
)

// Redis key（§13.15：统一 user: 前缀）。计划文档中 {email} 是占位符，
// 实际键为 user:otp:buyer@example.com，不带花括号。
func otpKey(email string) string       { return "user:otp:" + email }
func sendGateKey(email string) string  { return "user:otp:send:" + email }
func sendDailyKey(email string) string { return "user:otp:send:daily:" + email }
func otpTriesKey(email string) string  { return "user:otp:tries:" + email }

// gateDelScript 闸门 compare-and-del 回滚（审查 M2）：
// 慢 SMTP 超过闸门 TTL 后，并发请求可能已持有新闸门；
// 仅当闸门值仍是本请求 token 时才删除，不得误删他人闸门。
var gateDelScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
	return redis.call('DEL', KEYS[1])
end
return 0
`)

// SendOTP 生成 6 位验证码并发送邮件，返回验证码。顺序即语义（实施计划 U2）：
// ① 60s 闸门（SET NX，防高频重试烧穿日配额）→ ② 滚动 24h 日限额（INCR 首次设 TTL）
// → ③ 生成验证码 → ④ 先发邮件 → ⑤ 写 OTP。
// ④⑤ 失败时回滚限频配额（DEL 闸门 + DECR 日计数），60s 内重试可立即通过闸门（前端 CL59）。
func (s *OTPService) SendOTP(ctx context.Context, to string) (string, error) {
	// 邮箱归一化：限频键/OTP 键与注册核验同口径，大小写变体不得绕过限频或换领新码
	to = model.NormalizeEmail(to)
	// ① 闸门：值存本次请求 token，失败回滚时 compare-and-del 定位自己的闸门
	token, err := genToken()
	if err != nil {
		return "", fmt.Errorf("generate gate token: %w", err)
	}
	ok, err := s.rdb.SetNX(ctx, sendGateKey(to), token, sendGateTTL).Result()
	if err != nil {
		return "", fmt.Errorf("otp send gate: %w", err)
	}
	if !ok {
		return "", apperr.ErrRateLimitExceeded.WithMessage("please try again later")
	}

	// ② 滚动 24h 日限额（incrWithFirstExpire 原子 INCR+首次 EXPIRE，见 ratelimit.go）；
	// 超限先 DECR 还原（拒绝请求不得虚增计数）再拒
	n, err := incrWithFirstExpire(ctx, s.rdb, sendDailyKey(to), sendDailyTTL)
	if err != nil {
		// 脚本失败不得留闸门残键，否则 Redis 瞬时故障会伪装成 60s 假 429（审查 M1）
		logger.L().Warn("otp: daily counter failed", zap.String("email", to), zap.Error(err))
		if err := s.rdb.Del(ctx, sendGateKey(to)).Err(); err != nil {
			logger.L().Warn("otp: clear gate after daily failure failed", zap.String("email", to), zap.Error(err))
		}
		return "", fmt.Errorf("otp daily counter: %w", err)
	}
	if n > sendDailyMax {
		if err := s.rdb.Decr(ctx, sendDailyKey(to)).Err(); err != nil {
			logger.L().Warn("otp: rollback daily counter failed", zap.String("email", to), zap.Error(err))
		}
		return "", apperr.ErrRateLimitExceeded.WithMessage("daily send limit reached")
	}

	// ③ crypto/rand 生成 6 位数字（无偏均匀，非伪随机）
	code, err := genOTPCode()
	if err != nil {
		return "", fmt.Errorf("generate otp code: %w", err)
	}

	// ④ 先发邮件；失败回滚限频配额 → 503（错误细节只进日志，不泄漏给客户端）
	if err := s.sender.Send(ctx, to, code); err != nil {
		logger.L().Warn("otp: smtp send failed", zap.String("email", to), zap.Error(err))
		s.rollbackRateQuota(ctx, to, token)
		return "", apperr.ErrServiceUnavailable.WithMessage("email send failed")
	}

	// ⑤ 写 OTP；失败同样回滚 → 503（该封邮件验证码无效，用户可立即重发，边界声明）
	if err := s.rdb.Set(ctx, otpKey(to), code, otpTTL).Err(); err != nil {
		logger.L().Warn("otp: store otp failed", zap.String("email", to), zap.Error(err))
		s.rollbackRateQuota(ctx, to, token)
		return "", apperr.ErrServiceUnavailable.WithMessage("otp store failed")
	}
	// 新码开窗：清除旧码的失败计数（best-effort——tries 键自带 300s TTL，
	// 不清则旧码的失败次数会连累新码提前作废）
	if err := s.rdb.Del(ctx, otpTriesKey(to)).Err(); err != nil {
		logger.L().Warn("otp: clear tries failed", zap.String("email", to), zap.Error(err))
	}
	return code, nil
}

// VerifyOTP 核验验证码。非消耗读：输错不毁码（防攻击者废掉受害者验证码）；
// 比对用 crypto/subtle.ConstantTimeCompare 防时序侧信道。
// 同一码最多 3 次失败，第 3 次即作废该码并清失败计数（防爆破闭环的另一半）。
// 仅供注册 Saga 内部调用，不暴露公开 REST 端点（先 verify 再 register 会双消费冲突）。
func (s *OTPService) VerifyOTP(ctx context.Context, email, code string) error {
	email = model.NormalizeEmail(email) // 与 SendOTP 写键同口径
	stored, err := s.rdb.Get(ctx, otpKey(email)).Result()
	if errors.Is(err, redis.Nil) {
		return apperr.ErrInvalidParam.WithMessage("verification code has expired or was never sent")
	}
	if err != nil {
		return fmt.Errorf("otp get: %w", err)
	}

	// 一致 → 消耗 OTP + 清失败计数
	if subtle.ConstantTimeCompare([]byte(stored), []byte(code)) == 1 {
		if err := s.rdb.Del(ctx, otpKey(email)).Err(); err != nil {
			return fmt.Errorf("otp consume: %w", err)
		}
		if err := s.rdb.Del(ctx, otpTriesKey(email)).Err(); err != nil {
			logger.L().Warn("otp: clear tries failed", zap.String("email", email), zap.Error(err))
		}
		return nil
	}

	// 不一致 → 失败计数（原子 INCR+首次 TTL，与日限额同款助手）；≥3 作废该码
	tries, err := incrWithFirstExpire(ctx, s.rdb, otpTriesKey(email), otpTTL)
	if err != nil {
		return fmt.Errorf("otp tries: %w", err)
	}
	if tries >= otpMaxTries {
		if err := s.rdb.Del(ctx, otpKey(email)).Err(); err != nil {
			logger.L().Warn("otp: invalidate del failed", zap.String("email", email), zap.Error(err))
		}
		if err := s.rdb.Del(ctx, otpTriesKey(email)).Err(); err != nil {
			logger.L().Warn("otp: invalidate del tries failed", zap.String("email", email), zap.Error(err))
		}
		logger.L().Warn("otp invalidated after max tries", zap.String("email", email))
		return apperr.ErrInvalidParam.WithMessage("verification code has been invalidated, please request a new one")
	}
	return apperr.ErrInvalidParam.WithMessage("incorrect verification code")
}

// rollbackRateQuota 失败路径回滚限频配额：闸门 compare-and-del（仅本请求 token）+ DECR 日计数。
// 回滚命令自身失败仅 WARN：Redis 已不可用时无法回滚，属声明边界；
// 成功路径上回滚保证 60s 内重试立即通过闸门（前端 CL59 "5xx 立即恢复按钮"前提）。
func (s *OTPService) rollbackRateQuota(ctx context.Context, email, token string) {
	if _, err := gateDelScript.Run(ctx, s.rdb, []string{sendGateKey(email)}, token).Result(); err != nil {
		logger.L().Warn("otp: rollback gate failed", zap.String("email", email), zap.Error(err))
	}
	if err := s.rdb.Decr(ctx, sendDailyKey(email)).Err(); err != nil {
		logger.L().Warn("otp: rollback daily counter failed", zap.String("email", email), zap.Error(err))
	}
}

// genToken 用 crypto/rand 生成 16 字节随机 token（闸门值）。
func genToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// genOTPCode 用 crypto/rand 生成 6 位数字验证码（前导零补齐）。
func genOTPCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}
