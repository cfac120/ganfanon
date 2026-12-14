package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

// Mailer 出站邮件接口（SMTP 实现落 client/smtpMailer.go；OTP 邮件、账号已存在
// 提示邮件（U2）、一次性口令邮件（U18b）共用同一通道，均不经 notify-svc）。
// 定义在消费方（service），测试注入 mock。
type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

// OTP 用途（U6：注册与密码重置共用 user:otp:{email}，payload 含 purpose，
// 后发覆盖先发；purpose=reset 的消费语义为单次消费）。
const (
	OTPPurposeRegister = "register"
	OTPPurposeReset    = "reset"
)

// OTPService OTP 发送与核验（U2 两道闸门 + U6 purpose 重置）。
type OTPService struct {
	rdb    *redis.Client
	mailer Mailer
	// loc 自然日窗口时区（GC17 附表 A：user:otp_send 的「次日零点」按 Asia/Shanghai）
	loc *time.Location
}

// NewOTPService 组装 OTPService：rdb 存验证码与限频计数，mailer 投递邮件。
// loc 可选（业务时区，缺省 Asia/Shanghai，GC17 附表 A）。
func NewOTPService(rdb *redis.Client, mailer Mailer, loc ...*time.Location) *OTPService {
	s := &OTPService{rdb: rdb, mailer: mailer, loc: ShanghaiLocation()}
	if len(loc) > 0 && loc[0] != nil {
		s.loc = loc[0]
	}
	return s
}

// U2 限频/有效期常量：60s 冷却 + 自然日 10 次配额 + OTP 5min + 每码 3 次失败。
const (
	sendGateTTL  = 60 * time.Second
	sendDailyMax = 10
	otpTTL       = 5 * time.Minute
	otpMaxTries  = 3
)

// Redis key（GC17 附表 A 权威源；键名 2026-10-23 对齐登记表）。
func otpKey(email string) string          { return "user:otp:" + email }
func otpCooldownKey(email string) string  { return "user:otp_cooldown:" + email }
func otpSendDailyKey(email string) string { return "user:otp_send:" + email }
func otpTriesKey(email string) string     { return "user:otp:tries:" + email }
func otpQuotaMarkerKey(email, token string) string {
	return "user:otp_send_req:" + email + ":" + token
}

// auditActionOTPSend OTP 发送审计 action（U11 / L18）。
const auditActionOTPSend = "otp_send"

// otpPayload user:otp:{email} 的存储结构：purpose 与 code 同键（后发覆盖先发，GC17 附表 A）。
type otpPayload struct {
	Purpose string `json:"purpose"`
	Code    string `json:"code"`
}

// acquireGatesScript 原子占用 60s 冷却与自然日配额。配额回滚依据每个请求独立的
// marker（与计数同一天窗口过期），避免跨零点迟到请求递减新一天的他人计数。
// KEYS: 1=cooldown 2=daily 3=marker
// ARGV: 1=request token 2=cooldown ms 3=daily max 4=next-day unix ms 5=marker ms
var acquireGatesScript = redis.NewScript(`
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[2]) == false then
  return {'gate'}
end
local n = redis.call('INCR', KEYS[2])
if n == 1 then
  redis.call('PEXPIREAT', KEYS[2], ARGV[4])
end
if n > tonumber(ARGV[3]) then
  redis.call('DECR', KEYS[2])
  redis.call('DEL', KEYS[1])
  return {'daily'}
end
redis.call('SET', KEYS[3], '1', 'PX', ARGV[5])
return {'ok'}
`)

// rollbackQuotaScript 仅回滚本请求：闸门 compare-and-del；配额 marker 至多删除一次，
// 且只在计数键仍存在时递减，不跨日创建负数键。
// KEYS: 1=cooldown 2=daily 3=marker；ARGV: 1=request token
var rollbackQuotaScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  redis.call('DEL', KEYS[1])
end
if redis.call('DEL', KEYS[3]) == 0 then
  return 0
end
if redis.call('EXISTS', KEYS[2]) == 1 then
  local n = redis.call('DECR', KEYS[2])
  if n < 0 then
    redis.call('SET', KEYS[2], 0)
  end
end
return 1
`)

// setOTPIfGateOwnerScript 只允许仍持有发送闸门的请求写入 OTP；慢请求在冷却过期且
// 新请求已持有闸门后不得覆盖新验证码。成功后同一脚本清除旧 tries。
// KEYS: 1=otp 2=tries 3=cooldown；ARGV: 1=request token 2=payload 3=ttl ms
var setOTPIfGateOwnerScript = redis.NewScript(`
if redis.call('GET', KEYS[3]) ~= ARGV[1] then
  return 0
end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
redis.call('DEL', KEYS[2])
return 1
`)

// verifyOTPScript 在单脚本内完成“比对 → 成功消费 / 失败计数 → 第三次作废”。
// 并发核验同一 OTP 时只有一个请求能观察到原值并成功消费。
// 不比较整段 JSON（键序可不同），分别精确匹配 purpose/code 字段值。
// KEYS: 1=otp 2=tries；ARGV: 1=purpose 2=code 3=tries_ttl_seconds 4=max_tries
var verifyOTPScript = redis.NewScript(`
local raw = redis.call('GET', KEYS[1])
if not raw then
	return {'missing'}
end
local purposeMatch = string.find(raw, '"purpose":"' .. ARGV[1] .. '"', 1, true)
local codeMatch = string.find(raw, '"code":"' .. ARGV[2] .. '"', 1, true)
if purposeMatch and codeMatch then
	redis.call('DEL', KEYS[1])
	redis.call('DEL', KEYS[2])
	return {'ok'}
end
local n = redis.call('INCR', KEYS[2])
if n == 1 then
	redis.call('EXPIRE', KEYS[2], ARGV[3])
end
if n >= tonumber(ARGV[4]) then
	redis.call('DEL', KEYS[1])
	redis.call('DEL', KEYS[2])
	return {'invalidated'}
end
return {'invalid'}
`)

// acquireSendGates 占用 U2 两道闸门（不投递、不写 OTP 键），返回闸门 token 供失败
// 回滚定位：① 冷却 SET NX EX 60（键值 = 本请求随机 token，供 compare-and-del 只删
// 自己的闸门）；② 自然日配额 INCR + 首次 EXPIREAT 次日零点（同一 Lua 原子，GC17 附表 A）。
// 命中任一闸门返回 ErrRateLimitExceeded（E10 ① 两句可区分文案，英文）；脚本执行失败
// （Redis 故障）一律 fail-closed 503——跳过闸门即放行无限量发送（U2「Redis 故障分支」）。
func (s *OTPService) acquireSendGates(ctx context.Context, email string) (string, error) {
	l := logger.LFromContext(ctx)
	token, err := genToken()
	if err != nil {
		return "", fmt.Errorf("generate gate token: %w", err)
	}
	now := time.Now().In(s.loc)
	nextDay := nextDayStart(now)
	reply, err := acquireGatesScript.Run(ctx, s.rdb,
		[]string{otpCooldownKey(email), otpSendDailyKey(email), otpQuotaMarkerKey(email, token)},
		token, sendGateTTL.Milliseconds(), sendDailyMax,
		nextDay.UnixMilli(), nextDay.Sub(now).Milliseconds(),
	).Slice()
	if err != nil {
		// Redis 故障（连接失败 / 超时 / noeviction 写满被拒）→ fail-closed 503：
		// 跳过闸门即等于放行无限量发送（U2「Redis 故障分支」，口径同 GC29a）。
		l.Warn("otp: send gate unavailable", zap.String("email", logger.MaskEmail(email)), zap.Error(err))
		return "", apperr.ErrServiceUnavailable.WithMessage("otp service is unavailable")
	}
	status := fmt.Sprint(reply[0])
	switch status {
	case "ok":
		return token, nil
	case "gate":
		return "", apperr.ErrRateLimitExceeded.WithMessage("please try again later")
	case "daily":
		return "", apperr.ErrRateLimitExceeded.WithMessage("daily send limit reached")
	default:
		l.Error("otp: unexpected gate script reply", zap.String("status", status))
		return "", fmt.Errorf("otp send gate: unexpected reply %q", status)
	}
}

// AcquireMailGate 把 U2 两道闸门开放给注册域复用（同一天花板、同一回滚口径，
// 不在服务内另建第二份限频实现）：返回的 release 在邮件投递失败时回滚闸门。
// §9.1「POST /auth/otp/send」行登记「重复提交由 60s 冷却 / 每日 10 次两道闸门拦为
// 429」未按分支豁免，故「账号已存在」提示邮件（U2 防枚举）同样先过闸门。
func (s *OTPService) AcquireMailGate(ctx context.Context, email string) (func(), error) {
	email = model.NormalizeEmail(email)
	pseudo := logger.Pseudonymize(email)
	token, err := s.acquireSendGates(ctx, email)
	if err != nil {
		// 只有闸门命中（429）才审计 quota_exceeded；Redis 故障的 503 属基础设施错误，
		// 不得记成配额超限（否则告警与统计被污染）。
		if errors.Is(err, apperr.ErrRateLimitExceeded) {
			logger.AuditFailure(logger.LFromContext(ctx), pseudo, auditActionOTPSend, "user:"+pseudo, "quota_exceeded")
		}
		return nil, err
	}
	return func() { s.rollbackRateQuota(ctx, email, token) }, nil
}

// SendOTP 生成 6 位验证码并发送邮件，返回验证码（仅供测试断言；REST 不回传）。
// 顺序即语义（U2）：①② 两道独立闸门（acquireSendGates 单点实现：60s 冷却 +
// 自然日 10 次）→ ③ 生成验证码 → ④ 先发邮件 → ⑤ 写 OTP。
// ④⑤ 失败时回滚限频配额（compare-and-del 闸门 + DECR 日计数），60s 内重试可立即通过闸门。
func (s *OTPService) SendOTP(ctx context.Context, email, purpose string) (string, error) {
	// 邮箱归一化：限频键/OTP 键与注册核验同口径，大小写变体不得绕过限频或换领新码
	email = model.NormalizeEmail(email)
	pseudo := logger.Pseudonymize(email)
	l := logger.LFromContext(ctx)
	auditFail := func(result string) {
		logger.AuditFailure(l, pseudo, auditActionOTPSend, "user:"+pseudo, result)
	}

	// ①② 闸门：命中任一闸门均 429 + 审计 quota_exceeded（基础设施错误不审计）
	token, err := s.acquireSendGates(ctx, email)
	if err != nil {
		// 只有闸门命中（429）才审计 quota_exceeded；Redis 故障的 503 不记配额超限。
		if errors.Is(err, apperr.ErrRateLimitExceeded) {
			auditFail("quota_exceeded")
		}
		return "", err
	}

	// ③ crypto/rand 生成 6 位数字（无偏均匀，非伪随机）
	code, err := genOTPCode()
	if err != nil {
		return "", fmt.Errorf("generate otp code: %w", err)
	}

	// ④ 先发邮件；失败回滚限频配额 → 503（错误细节只进日志，不泄漏给客户端）
	subject, body := otpMailContent(purpose, code)
	if err := s.mailer.Send(ctx, email, subject, body); err != nil {
		l.Warn("otp: smtp send failed", zap.String("email", logger.MaskEmail(email)), zap.Error(err))
		s.rollbackRateQuota(ctx, email, token)
		auditFail("failed")
		return "", apperr.ErrServiceUnavailable.WithMessage("email send failed")
	}

	// ⑤ 写 OTP（purpose + code 同键）；失败同样回滚 → 503（该封邮件验证码无效，
	// 用户可立即重发）
	raw, err := json.Marshal(otpPayload{Purpose: purpose, Code: code})
	if err != nil {
		return "", fmt.Errorf("marshal otp payload: %w", err)
	}
	stored, err := setOTPIfGateOwnerScript.Run(ctx, s.rdb,
		[]string{otpKey(email), otpTriesKey(email), otpCooldownKey(email)},
		token, string(raw), otpTTL.Milliseconds(),
	).Int()
	if err != nil {
		l.Warn("otp: store otp failed", zap.String("email", logger.MaskEmail(email)), zap.Error(err))
		s.rollbackRateQuota(ctx, email, token)
		auditFail("failed")
		return "", apperr.ErrServiceUnavailable.WithMessage("otp store failed")
	}
	if stored == 0 {
		// 慢请求已失去闸门所有权，禁止覆盖新请求的验证码。
		s.rollbackRateQuota(ctx, email, token)
		auditFail("quota_exceeded")
		return "", apperr.ErrRateLimitExceeded.WithMessage("please try again later")
	}
	logger.Audit(l, pseudo, auditActionOTPSend, "user:"+pseudo, "success")
	return code, nil
}

// VerifyOTP 核验验证码（purpose 须匹配）。整个比对、成功消费、失败计数与第三次
// 作废在单个 Lua 脚本内原子完成：并发请求不可能重复消费同一 OTP，失败与成功并发
// 也不会让已作废的码再次通过。失败不清码（防攻击者废掉受害者验证码）。
func (s *OTPService) VerifyOTP(ctx context.Context, email, code, purpose string) error {
	email = model.NormalizeEmail(email) // 与 SendOTP 写键同口径
	reply, err := verifyOTPScript.Run(ctx, s.rdb,
		[]string{otpKey(email), otpTriesKey(email)},
		purpose, code, int(otpTTL.Seconds()), otpMaxTries,
	).Slice()
	if err != nil {
		// Redis 故障 → fail-closed 503（U2「Redis 故障分支」）：不得按「验证码不存在」
		// 回落 400，否则故障期间可用错误码探测 OTP 状态。
		logger.LFromContext(ctx).Warn("otp: verify unavailable", zap.String("email", logger.MaskEmail(email)), zap.Error(err))
		return apperr.ErrServiceUnavailable.WithMessage("otp service is unavailable")
	}
	status := fmt.Sprint(reply[0])
	switch status {
	case "ok":
		return nil
	case "missing":
		return apperr.ErrInvalidParam.WithMessage("verification code has expired or was never sent")
	case "invalidated":
		logger.L().Warn("otp invalidated after max tries", zap.String("email", logger.MaskEmail(email)))
		return apperr.ErrInvalidParam.WithMessage("verification code has been invalidated, please request a new one")
	case "invalid":
		return apperr.ErrInvalidParam.WithMessage("incorrect verification code")
	default:
		return fmt.Errorf("otp verify: unexpected script reply %q", status)
	}
}

// otpMailContent 按用途组装邮件主题与正文（E10：契约文案一律英文）。
func otpMailContent(purpose, code string) (subject, body string) {
	switch purpose {
	case OTPPurposeReset:
		return "Your password reset code", "Use this code to reset your password: " + code
	default:
		return "Your verification code", "This is your verification code: " + code
	}
}

// rollbackRateQuota 失败路径回滚限频配额：闸门 compare-and-del（仅本请求 token）
// + DECR 日计数。回滚命令自身失败仅 WARN：Redis 已不可用时无法回滚，属声明边界；
// 成功路径上回滚保证 60s 内重试立即通过闸门。
func (s *OTPService) rollbackRateQuota(ctx context.Context, email, token string) {
	// 失败常由请求取消/超时触发；回滚必须脱离已取消的请求 context 独立完成。
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := rollbackQuotaScript.Run(rctx, s.rdb,
		[]string{otpCooldownKey(email), otpSendDailyKey(email), otpQuotaMarkerKey(email, token)},
		token,
	).Err(); err != nil {
		logger.L().Warn("otp: rollback quota failed", zap.String("email", logger.MaskEmail(email)), zap.Error(err))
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
