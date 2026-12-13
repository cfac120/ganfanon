package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/user-svc/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Redis key 构造与实现保持一致（GC17 附表 A 权威源；2026-10-23 键名对齐登记表）。
// 测试中硬编码键名：键格式本身就是契约的一部分。
func otpKey(email string) string   { return "user:otp:" + email }
func gateKey(email string) string  { return "user:otp_cooldown:" + email }
func dailyKey(email string) string { return "user:otp_send:" + email }
func triesKey(email string) string { return "user:otp:tries:" + email }

var sixDigits = regexp.MustCompile(`^\d{6}$`)

// testSMTPSender 是 Mailer 的测试实现：记录发出的正文；err 非 nil 时模拟 SMTP 故障。
type testSMTPSender struct {
	dst map[string][]string // to → body 列表
	err error
}

func (s *testSMTPSender) Send(_ context.Context, to, _, body string) error {
	if s.err != nil {
		return s.err
	}
	s.dst[to] = append(s.dst[to], body)
	return nil
}

func newTestRDB(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

// initTestLogger 为触发 WARN 日志路径的测试初始化全局 logger
// （L13：logger.L() 未初始化会 panic；与 auth_race_internal_test.go 的日志初始化同款做法）。
func initTestLogger(t *testing.T) {
	t.Helper()
	prevLogger := logger.Current()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithServiceName("otp_test"),
		logger.WithLogDir(t.TempDir()),
	)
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
}

// failCmdHook 让指定名称的命令失败（如 eval：模拟日计数 Lua 脚本执行时 Redis 故障）。
type failCmdHook struct{ names map[string]bool }

func (h failCmdHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h failCmdHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h failCmdHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.names[cmd.Name()] {
			return errors.New("redis unavailable")
		}
		return next(ctx, cmd)
	}
}

// blockingSender 第一次 Send 阻塞到 release 释放（模拟慢 SMTP 超过闸门 TTL），
// 之后正常投递。用于断言慢请求的回滚不得误删并发请求的闸门（审查 M2）。
type blockingSender struct {
	started chan struct{}
	release chan struct{}
	dst     map[string][]string
}

func (s *blockingSender) Send(_ context.Context, to, _, body string) error {
	select {
	case <-s.started:
	default:
		close(s.started)
		<-s.release
		return errors.New("smtp down")
	}
	s.dst[to] = append(s.dst[to], body)
	return nil
}

// failSetHook 让指定 key 的 SET 命令失败（模拟写 OTP 时 Redis 宕），其余命令正常。
type failSetHook struct{ key string }

func (h failSetHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h failSetHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h failSetHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "set" && len(cmd.Args()) >= 2 && fmt.Sprint(cmd.Args()[1]) == h.key {
			return errors.New("redis unavailable")
		}
		// OTP 写入已收口为 Lua（SET + DEL tries 原子），故 eval 参数中出现目标 key
		// 时同样注入故障；闸门 Lua 不含该 key，不受影响。
		if cmd.Name() == "eval" || cmd.Name() == "evalsha" {
			for _, arg := range cmd.Args() {
				if fmt.Sprint(arg) == h.key {
					return errors.New("redis unavailable")
				}
			}
		}
		return next(ctx, cmd)
	}
}

// assertAppErr 断言 err 是指定错误码的 apperr.AppError；msg 可选，用于断言消息。
func assertAppErr(t *testing.T, err error, code int, msg ...string) {
	t.Helper()
	var appErr *apperr.AppError
	require.ErrorAs(t, err, &appErr, "应返回 AppError，实际: %v", err)
	assert.Equal(t, code, appErr.Code)
	if len(msg) > 0 {
		assert.Equal(t, msg[0], appErr.Message)
	}
}

// otpPayloadRaw 构造 user:otp:{email} 的存储值（purpose + code 同键 JSON）。
func otpPayloadRaw(purpose, code string) string {
	b, _ := json.Marshal(map[string]string{"purpose": purpose, "code": code})
	return string(b)
}

// otpCodeFromRaw 解析存储值中的 code。
func otpCodeFromRaw(t *testing.T, raw string) string {
	t.Helper()
	var p struct {
		Purpose string `json:"purpose"`
		Code    string `json:"code"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return p.Code
}

// Helper: 创建测试 OTPService，同时返回 rdb（键状态断言）与 sender（发信断言）。
func generateTestOTPService(t *testing.T) (*service.OTPService, *redis.Client, *testSMTPSender) {
	t.Helper()
	sender := &testSMTPSender{dst: make(map[string][]string, 1)}
	rdb := newTestRDB(t)
	return service.NewOTPService(rdb, sender), rdb, sender
}

// TestOTPSend_StoresAndSends 断言成功路径：返回 6 位数字验证码，与发出/存储一致；
// 写入 user:otp:{email}（purpose+code JSON，TTL≈5min）；日计数=1 且 TTL 指向
// 次日零点（自然日窗口 ≤ 24h）；闸门键 60s。
func TestOTPSend_StoresAndSends(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()

	code, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	require.NoError(t, err)

	assert.Regexp(t, sixDigits, code, "验证码应为 6 位数字")
	require.Len(t, sender.dst[email], 1, "sender 应收到 1 封邮件")
	assert.Contains(t, sender.dst[email][0], code, "发出的正文应含验证码")

	raw, err := rdb.Get(ctx, otpKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, code, otpCodeFromRaw(t, raw), "存储的验证码应与返回值一致")
	ttl := rdb.TTL(ctx, otpKey(email)).Val()
	assert.Greater(t, ttl, 0*time.Second, "OTP 必须设 TTL")
	assert.LessOrEqual(t, ttl, 300*time.Second, "OTP TTL 应为 5min")

	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "1", daily)
	ttl = rdb.TTL(ctx, dailyKey(email)).Val()
	assert.Greater(t, ttl, 0*time.Second, "首次发送必须给日计数设 TTL")
	assert.LessOrEqual(t, ttl, 24*time.Hour, "日计数 TTL 指向次日零点（≤ 24h）")

	ttl = rdb.TTL(ctx, gateKey(email)).Val()
	assert.Greater(t, ttl, 0*time.Second)
	assert.LessOrEqual(t, ttl, 60*time.Second, "闸门 TTL 应为 60s")
}

// TestOTPSend_PurposeStored payload 携带 purpose（GC17 附表 A：注册与重置共用键，
// 后发覆盖先发）；重置用途邮件文案区分。
func TestOTPSend_PurposeStored(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeReset)
	require.NoError(t, err)
	raw, err := rdb.Get(ctx, otpKey(email)).Result()
	require.NoError(t, err)
	var p struct {
		Purpose string `json:"purpose"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	assert.Equal(t, service.OTPPurposeReset, p.Purpose)
	assert.Contains(t, sender.dst[email][0], "password", "重置用途邮件正文按用途组装")
}

// TestOTPSend_RateLimited 断言 60s 闸门：闸门期内第二次发送 429，不重复发邮件，
// 日计数不虚增（闸门先行，daily 仍为 1），已有 OTP 不受影响。
func TestOTPSend_RateLimited(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	require.NoError(t, err)

	code, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister) // 60s 闸门未过期，立即重试
	assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "please try again later")
	assert.Empty(t, code, "被拒请求不得返回验证码")

	assert.Len(t, sender.dst[email], 1, "被拒的第二次请求不得发邮件")
	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "1", daily, "闸门先行：被拒请求不得虚增日计数")
	assert.Equal(t, int64(1), rdb.Exists(ctx, otpKey(email)).Val(), "已有 OTP 不受影响")
}

// TestOTPSend_DailyLimit 断言自然日限额：计数已达 10 时拒绝（429）、不发邮件、
// INCR 造成的虚增被 DECR 还原为 10、不写 OTP。
func TestOTPSend_DailyLimit(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()

	require.NoError(t, rdb.Set(ctx, dailyKey(email), 10, 0).Err(), "预置已用尽的日计数")

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrRateLimitExceeded.Code, "daily send limit reached")

	assert.Empty(t, sender.dst[email], "超限不得发邮件")
	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "10", daily, "拒绝请求的 INCR 虚增必须 DECR 还原")
	assert.Equal(t, int64(0), rdb.Exists(ctx, otpKey(email)).Val(), "超限不得写 OTP")
}

// TestOTPSend_SMTPFails 断言 SMTP 失败路径：503、不写 OTP、回滚限频配额
// （闸门键 DEL + 日计数 DECR），60s 内重试可立即通过闸门（前端 CL59 前提）。
func TestOTPSend_SMTPFails(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)
	sender.err = errors.New("smtp down")

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)

	assert.Empty(t, sender.dst[email], "失败的发送不应被记录为成功投递")
	assert.Equal(t, int64(0), rdb.Exists(ctx, otpKey(email)).Val(), "SMTP 失败不得写 OTP")
	assert.Equal(t, int64(0), rdb.Exists(ctx, gateKey(email)).Val(), "闸门键必须回滚 DEL")
	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "0", daily, "日计数必须回滚 DECR 至 0")
}

// TestOTPSend_OTPStoreFails 断言写 OTP 失败路径（邮件已发出但写 Redis 失败）：
// 503 且同样回滚限频键（该封邮件验证码无效，用户可立即重发，边界声明）。
func TestOTPSend_OTPStoreFails(t *testing.T) {
	svc, rdb, sender := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)
	rdb.AddHook(failSetHook{key: otpKey(email)}) // 仅写 OTP 的 SET 失败

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code)

	assert.Len(t, sender.dst[email], 1, "邮件已发出（该封验证码无效，边界声明）")
	assert.Equal(t, int64(0), rdb.Exists(ctx, gateKey(email)).Val(), "闸门键必须回滚 DEL")
	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "0", daily, "日计数必须回滚 DECR 至 0")
}

// TestOTPVerify_ConsumesOnSuccess 断言核验成功即消耗：OTP 被 DEL、失败计数被清，
// 二次核验 400"验证码已过期或未发送"。
func TestOTPVerify_ConsumesOnSuccess(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())
	// 预置旧失败计数：成功后必须清掉（审查 M5——不预置则该断言恒真，毫无意义）
	require.NoError(t, rdb.Set(ctx, triesKey(email), 2, 5*time.Minute).Err())

	require.NoError(t, svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister))
	assert.Equal(t, int64(0), rdb.Exists(ctx, otpKey(email)).Val(), "成功核验必须消耗 OTP")

	err := svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "verification code has expired or was never sent")
	assert.Equal(t, int64(0), rdb.Exists(ctx, triesKey(email)).Val(), "成功后失败计数应清除")
}

// TestOTPVerify_PatternCharactersNotWildcard 输入按字面量匹配，Lua 模式字符不得通配。
func TestOTPVerify_PatternCharactersNotWildcard(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())

	err := svc.VerifyOTP(ctx, email, ".*", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")
	assert.Equal(t, int64(1), rdb.Exists(ctx, otpKey(email)).Val(), "未匹配不得消耗 OTP")
}

// TestOTPVerify_ConcurrentOnlyOneSucceeds 并发核验同一码只能有一个成功；
// 其余请求看到已消费，不能重复完成注册 / 重置。
func TestOTPVerify_ConcurrentOnlyOneSucceeds(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeReset, "123456"), 5*time.Minute).Err())

	const workers = 8
	results := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			results <- svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeReset)
		})
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	assert.Equal(t, 1, successes, "同一 OTP 并发核验只能成功一次")
}

// TestOTPVerify_PurposeMismatch purpose 不匹配（注册 OTP 用于重置）按输错口径
// 计数，正确 purpose + 正确码才消耗（U6：payload 含 purpose）。
func TestOTPVerify_PurposeMismatch(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())

	err := svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeReset)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")
	assert.Equal(t, int64(1), rdb.Exists(ctx, otpKey(email)).Val(), "purpose 不匹配不得消耗 OTP")

	require.NoError(t, svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister))
}

// TestOTPSend_NewCodeClearsStaleTries 锁住"新码开窗清旧 tries"不变式（审查 M4）：
// 旧码错 2 次后重发新码，若不清 tries，新码错 1 次就 2+1=3 被作废——实际只错 1 次。
func TestOTPSend_NewCodeClearsStaleTries(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister) // 码 A
	require.NoError(t, err)
	for range 2 {
		err := svc.VerifyOTP(ctx, email, "000000", service.OTPPurposeRegister)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")
	}

	// 闸门过期后重发（码 B）
	require.NoError(t, rdb.Del(ctx, gateKey(email)).Err())
	codeB, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	require.NoError(t, err)
	assert.Equal(t, int64(0), rdb.Exists(ctx, triesKey(email)).Val(), "新码必须清除旧码失败计数")

	// B 错 1 次：计数=1 且 B 仍有效，不得作废
	err = svc.VerifyOTP(ctx, email, "000000", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")
	tries, err := rdb.Get(ctx, triesKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "1", tries)
	raw, err := rdb.Get(ctx, otpKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, codeB, otpCodeFromRaw(t, raw), "码 B 仍有效")
}

// TestOTPSend_DailyCounterFails 断言闸门 Lua 失败路径（Redis 故障）：fail-closed 503
// （U2「Redis 故障分支」——跳过闸门即放行无限量发送），且不得留闸门残键——否则 Redis
// 瞬时故障伪装成 60s 假 429。
func TestOTPSend_DailyCounterFails(t *testing.T) {
	rdb := newTestRDB(t)
	rdb.AddHook(failCmdHook{names: map[string]bool{"eval": true, "evalsha": true}})
	svc := service.NewOTPService(rdb, &testSMTPSender{dst: make(map[string][]string, 1)})
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)

	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "otp service is unavailable")
	assert.Equal(t, int64(0), rdb.Exists(ctx, gateKey(email)).Val(), "Lua 未执行不得留闸门残键")
	assert.Equal(t, int64(0), rdb.Exists(ctx, dailyKey(email)).Val(), "Lua 未执行，日计数不存在")
}

// TestOTPSend_SlowSMTPRollbackKeepsConcurrentGate 断言回滚的 compare-and-del（审查 M2）：
// 慢请求 A 的 SMTP 失败回滚时，若闸门已被并发请求 B 重新持有，不得误删 B 的闸门。
func TestOTPSend_SlowSMTPRollbackKeepsConcurrentGate(t *testing.T) {
	rdb := newTestRDB(t)
	sender := &blockingSender{
		started: make(chan struct{}),
		release: make(chan struct{}),
		dst:     make(map[string][]string, 1),
	}
	svc := service.NewOTPService(rdb, sender)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)

	// 请求 A：持有闸门，SMTP 阻塞
	errCh := make(chan error, 1)
	go func() { _, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister); errCh <- err }()
	<-sender.started

	// 模拟闸门 TTL 过期：请求 B 合法获取新闸门并成功
	require.NoError(t, rdb.Del(ctx, gateKey(email)).Err())
	_, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	require.NoError(t, err)

	// 释放 A：SMTP 失败 → 回滚不得误删 B 的闸门
	close(sender.release)
	assertAppErr(t, <-errCh, apperr.ErrServiceUnavailable.Code)
	assert.Equal(t, int64(1), rdb.Exists(ctx, gateKey(email)).Val(), "A 的回滚不得删除 B 的闸门")
	daily, err := rdb.Get(ctx, dailyKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "1", daily, "A 的 DECR 只补偿 A 自己的 INCR，B 的计数保留")
}

// blockingSuccessSender 第一次 Send 阻塞后成功；用于验证慢请求成功也不能覆盖新码。
type blockingSuccessSender struct {
	started chan struct{}
	release chan struct{}
	once    bool
}

func (s *blockingSuccessSender) Send(_ context.Context, _, _, _ string) error {
	if !s.once {
		s.once = true
		close(s.started)
		<-s.release
	}
	return nil
}

// TestOTPSend_SlowSuccessDoesNotOverwriteNewerCode A 在闸门过期后成功返回，
// 不得覆盖 B 已写入的新验证码（fencing token）。
func TestOTPSend_SlowSuccessDoesNotOverwriteNewerCode(t *testing.T) {
	rdb := newTestRDB(t)
	sender := &blockingSuccessSender{started: make(chan struct{}), release: make(chan struct{})}
	svc := service.NewOTPService(rdb, sender)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)

	errCh := make(chan error, 1)
	go func() { _, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister); errCh <- err }()
	<-sender.started
	require.NoError(t, rdb.Del(ctx, gateKey(email)).Err())
	codeB, err := svc.SendOTP(ctx, email, service.OTPPurposeRegister)
	require.NoError(t, err)
	close(sender.release)
	assertAppErr(t, <-errCh, apperr.ErrRateLimitExceeded.Code)

	raw, err := rdb.Get(ctx, otpKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, codeB, otpCodeFromRaw(t, raw), "慢请求 A 不得覆盖 B 的验证码")
}

// TestOTPVerify_WrongCode 断言输错不毁码（非消耗读）：400 且 OTP 保留，
// 随后输正确码仍可过；失败计数=1 且设 TTL（防爆破闭环的另一半）。
func TestOTPVerify_WrongCode(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())

	err := svc.VerifyOTP(ctx, email, "999999", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")

	raw, err := rdb.Get(ctx, otpKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "123456", otpCodeFromRaw(t, raw), "输错不得消耗 OTP（防攻击者废掉受害者验证码）")
	tries, err := rdb.Get(ctx, triesKey(email)).Result()
	require.NoError(t, err)
	assert.Equal(t, "1", tries)
	ttl := rdb.TTL(ctx, triesKey(email)).Val()
	assert.Greater(t, ttl, 0*time.Second, "失败计数必须设 TTL")
	assert.LessOrEqual(t, ttl, 300*time.Second)

	require.NoError(t, svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister), "随后输正确码仍应通过")
}

// TestOTPVerify_ThreeFailuresInvalidates 断言防爆破闭环：连续 3 次错误 → 第 3 次返
// "验证码已作废"并 DEL OTP + 清失败计数；此后即使输正确码也 400（该码已毁）。
func TestOTPVerify_ThreeFailuresInvalidates(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())

	for range 2 {
		err := svc.VerifyOTP(ctx, email, "000000", service.OTPPurposeRegister)
		assertAppErr(t, err, apperr.ErrInvalidParam.Code, "incorrect verification code")
	}
	err := svc.VerifyOTP(ctx, email, "000000", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "verification code has been invalidated, please request a new one")

	assert.Equal(t, int64(0), rdb.Exists(ctx, otpKey(email)).Val(), "3 次错误后 OTP 必须作废")
	assert.Equal(t, int64(0), rdb.Exists(ctx, triesKey(email)).Val(), "作废后失败计数必须清除")

	// 作废后正确码也不得通过（该码已被毁，需重新发送）
	err = svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrInvalidParam.Code, "verification code has expired or was never sent")
}

// TestOTPVerify_RedisFailure 断言核验侧 Redis 故障 fail-closed 503（U2「Redis 故障分支」）：
// 不得按「验证码不存在」回落 400（否则故障期间可用错误码探测 OTP 状态），且不得消耗 OTP。
func TestOTPVerify_RedisFailure(t *testing.T) {
	svc, rdb, _ := generateTestOTPService(t)
	const email = "buyer@example.com"
	ctx := t.Context()
	initTestLogger(t)
	require.NoError(t, rdb.Set(ctx, otpKey(email), otpPayloadRaw(service.OTPPurposeRegister, "123456"), 5*time.Minute).Err())
	rdb.AddHook(failCmdHook{names: map[string]bool{"eval": true, "evalsha": true}})

	err := svc.VerifyOTP(ctx, email, "123456", service.OTPPurposeRegister)
	assertAppErr(t, err, apperr.ErrServiceUnavailable.Code, "otp service is unavailable")
	assert.Equal(t, int64(1), rdb.Exists(ctx, otpKey(email)).Val(), "Redis 故障不得消耗 OTP")
	assert.Equal(t, int64(0), rdb.Exists(ctx, triesKey(email)).Val(), "Redis 故障不得写失败计数")
}
