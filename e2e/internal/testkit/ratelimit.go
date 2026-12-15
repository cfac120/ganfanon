package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ErrBlocked 表示预算耗尽或闸门拒绝（BLOCKED，非 FAIL；总述 §4.4）。
var ErrBlocked = errors.New("BLOCKED: 预算/闸门拒绝")

// 上海自然日（UTC+8，无 DST）：OTP/登录/预签名日配额按此日界（GC29a / U2 / U5）。
var shanghai = time.FixedZone("Asia/Shanghai", 8*3600)

const (
	defaultNegativeLoginBudget = 15 // 保守滚动 1h 窗口预算（服务端固定窗口 20 锁 900s，U5）
	negativeLoginWindow        = time.Hour
	otpCooldown                = 60 * time.Second
	otpDailyMax                = 10
	loginFailDailyMax          = 5
	presignDailyMax            = 50
	presignInflightMax         = 5
	presignInflightTTL         = 30 * time.Minute
	defaultGlobalRPS           = 8  // < IP 桶 10
	defaultGlobalBurst         = 15 // >= 阶段9全局齐射 15，<= IP 桶 burst 20
	defaultAccountRPS          = 4  // < 最低角色桶 customer 5
	defaultAccountBurst        = 6  // >= 单客户齐射 6，<= customer 桶 burst 10
)

// RateLimiter 两层令牌桶：全局（IP 桶下）+ 按账号（角色桶下）。所有 HTTP 统一经过。
type RateLimiter struct {
	global       *rate.Limiter
	mu           sync.Mutex
	accounts     map[string]*rate.Limiter
	accountRate  rate.Limit
	accountBurst int
}

// NewRateLimiter 构造两层限速器。
func NewRateLimiter(globalRPS, accountRPS float64, globalBurst, accountBurst int) *RateLimiter {
	return &RateLimiter{
		global:       rate.NewLimiter(rate.Limit(globalRPS), globalBurst),
		accounts:     map[string]*rate.Limiter{},
		accountRate:  rate.Limit(accountRPS),
		accountBurst: accountBurst,
	}
}

// DefaultRateLimiter 用总述 §4.3 纪律 2 默认值（全局 8rps/burst15，账号 4rps/burst6）。
func DefaultRateLimiter() *RateLimiter {
	return NewRateLimiter(defaultGlobalRPS, defaultAccountRPS, defaultGlobalBurst, defaultAccountBurst)
}

func (rl *RateLimiter) accountLimiter(userID string) *rate.Limiter {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	l, ok := rl.accounts[userID]
	if !ok {
		l = rate.NewLimiter(rl.accountRate, rl.accountBurst)
		rl.accounts[userID] = l
	}
	return l
}

// Wait 依次经全局与账号两层令牌桶（阻塞至两层均放行）。
func (rl *RateLimiter) Wait(ctx context.Context, userID string) error {
	if err := rl.global.Wait(ctx); err != nil {
		return err
	}
	return rl.accountLimiter(userID).Wait(ctx)
}

// WaitGlobalOnly 仅经全局桶：两个 unread-count 端点免角色限流但仍计 IP 桶（GW3c）。
func (rl *RateLimiter) WaitGlobalOnly(ctx context.Context) error {
	return rl.global.Wait(ctx)
}

// budgetState 是持久化预算状态（相对仓库根的状态文件，不落 e2e/；跨轮累计）。
type budgetState struct {
	NegativeLogin         []int64            `json:"negative_login"`
	OTP                   map[string][]int64 `json:"otp"`
	LoginFail             map[string][]int64 `json:"login_fail"`
	Presign               map[string][]int64 `json:"presign"`
	PresignInflight       map[string]int     `json:"presign_inflight,omitempty"`
	PresignInflightEvents map[string][]int64 `json:"presign_inflight_events,omitempty"`
}

// Budget 登记负向登录 IP 预算与按邮箱/账号独立闸门（纪律 2）。各闸分别累计、不混计。
type Budget struct {
	mu                  sync.Mutex
	statePath           string
	now                 func() time.Time
	negativeLoginBudget int
	state               budgetState
}

// NewBudget 加载持久化状态（不存在则空），now 注入时钟便于测试日界/窗口；
// negativeLoginBudget 来自 E2E_NEGATIVE_LOGIN_BUDGET（总述 §5.4），不再硬编码。
func NewBudget(statePath string, now func() time.Time, negativeLoginBudget int) (*Budget, error) {
	if negativeLoginBudget <= 0 {
		return nil, fmt.Errorf("负向登录预算须为正整数，got %d", negativeLoginBudget)
	}
	b := &Budget{statePath: statePath, now: now, negativeLoginBudget: negativeLoginBudget}
	b.state.OTP = map[string][]int64{}
	b.state.LoginFail = map[string][]int64{}
	b.state.Presign = map[string][]int64{}
	b.state.PresignInflight = map[string]int{}
	b.state.PresignInflightEvents = map[string][]int64{}
	data, err := os.ReadFile(statePath)
	if err == nil {
		if err := json.Unmarshal(data, &b.state); err != nil {
			return nil, fmt.Errorf("解析预算状态 %q: %w", statePath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读预算状态 %q: %w", statePath, err)
	}
	if b.state.OTP == nil {
		b.state.OTP = map[string][]int64{}
	}
	if b.state.LoginFail == nil {
		b.state.LoginFail = map[string][]int64{}
	}
	if b.state.Presign == nil {
		b.state.Presign = map[string][]int64{}
	}
	if b.state.PresignInflight == nil {
		b.state.PresignInflight = map[string]int{}
	}
	if b.state.PresignInflightEvents == nil {
		b.state.PresignInflightEvents = map[string][]int64{}
	}
	nowNano := b.now().UnixNano()
	for userID, count := range b.state.PresignInflight {
		for range count {
			b.state.PresignInflightEvents[userID] = append(b.state.PresignInflightEvents[userID], nowNano)
		}
	}
	b.state.PresignInflight = map[string]int{}
	return b, nil
}

func (b *Budget) save() error {
	if err := os.MkdirAll(filepath.Dir(b.statePath), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(b.state)
	if err != nil {
		return err
	}
	return os.WriteFile(b.statePath, data, 0o644)
}

func dayKey(t time.Time) string { return t.In(shanghai).Format("20060102") }

func countToday(events []int64, now time.Time) int {
	today := dayKey(now)
	n := 0
	for _, ts := range events {
		if dayKey(time.Unix(0, ts)) == today {
			n++
		}
	}
	return n
}

// pruneWindow 丢弃滚动窗口外的事件，返回窗口内事件。
func pruneWindow(events []int64, now time.Time, window time.Duration) []int64 {
	cutoff := now.Add(-window).UnixNano()
	out := events[:0]
	for _, ts := range events {
		if ts >= cutoff {
			out = append(out, ts)
		}
	}
	return out
}

// RemainingNegativeLogin 返回滚动 1h 窗口内剩余负向登录预算（可被测试读取断言）。
func (b *Budget) RemainingNegativeLogin() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state.NegativeLogin = pruneWindow(b.state.NegativeLogin, b.now(), negativeLoginWindow)
	return b.negativeLoginBudget - len(b.state.NegativeLogin)
}

// ConsumeNegativeLogin 登记一次负向登录；超预算返回 ErrBlocked（不继续发请求）。
func (b *Budget) ConsumeNegativeLogin() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.state.NegativeLogin = pruneWindow(b.state.NegativeLogin, now, negativeLoginWindow)
	if len(b.state.NegativeLogin) >= b.negativeLoginBudget {
		return fmt.Errorf("%w: 负向登录 IP 预算 %d 已耗尽（滚动 1h）", ErrBlocked, b.negativeLoginBudget)
	}
	b.state.NegativeLogin = append(b.state.NegativeLogin, now.UnixNano())
	return b.save()
}

// CheckOTP 校验邮箱 OTP 闸门：60s 冷却 + 上海自然日 10 次。
func (b *Budget) CheckOTP(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	events := b.state.OTP[email]
	if len(events) > 0 {
		last := time.Unix(0, events[len(events)-1])
		if now.Sub(last) < otpCooldown {
			return fmt.Errorf("%w: OTP 60s 冷却（%s）", ErrBlocked, MaskEmailInString(email))
		}
	}
	if countToday(events, now) >= otpDailyMax {
		return fmt.Errorf("%w: OTP 日配额 %d（%s）", ErrBlocked, otpDailyMax, MaskEmailInString(email))
	}
	return nil
}

// RecordOTP 登记一次 OTP 发送；持久化失败返回 error（跨轮累计不得静默失效）。
func (b *Budget) RecordOTP(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state.OTP[email] = append(b.state.OTP[email], b.now().UnixNano())
	return b.save()
}

// CheckLoginFail 校验邮箱登录失败闸门：上海自然日 5 次。
func (b *Budget) CheckLoginFail(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if countToday(b.state.LoginFail[email], b.now()) >= loginFailDailyMax {
		return fmt.Errorf("%w: 登录邮箱锁日配额 %d（%s）", ErrBlocked, loginFailDailyMax, MaskEmailInString(email))
	}
	return nil
}

// RecordLoginFail 登记一次登录失败；持久化失败返回 error。
func (b *Budget) RecordLoginFail(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state.LoginFail[email] = append(b.state.LoginFail[email], b.now().UnixNano())
	return b.save()
}

func (b *Budget) prunePresignInflightLocked(userID string, now time.Time) {
	events := b.state.PresignInflightEvents[userID]
	cutoff := now.Add(-presignInflightTTL).UnixNano()
	kept := events[:0]
	for _, ts := range events {
		if ts >= cutoff {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(b.state.PresignInflightEvents, userID)
		return
	}
	b.state.PresignInflightEvents[userID] = kept
}

func (b *Budget) checkPresignLocked(userID string, now time.Time) error {
	b.prunePresignInflightLocked(userID, now)
	if len(b.state.PresignInflightEvents[userID]) >= presignInflightMax {
		return fmt.Errorf("%w: 预签名在飞 %d（%s）", ErrBlocked, presignInflightMax, userID)
	}
	if countToday(b.state.Presign[userID], now) >= presignDailyMax {
		return fmt.Errorf("%w: 预签名日配额 %d（%s）", ErrBlocked, presignDailyMax, userID)
	}
	return nil
}

// CheckPresign 校验预签名闸门：30min 在飞 5 + 上海自然日 50（GC29a）。
func (b *Budget) CheckPresign(userID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkPresignLocked(userID, b.now())
}

func (b *Budget) acquirePresign(userID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if err := b.checkPresignLocked(userID, now); err != nil {
		return err
	}
	b.state.Presign[userID] = append(b.state.Presign[userID], now.UnixNano())
	b.state.PresignInflightEvents[userID] = append(b.state.PresignInflightEvents[userID], now.UnixNano())
	return b.save()
}

// RecordPresign 登记一次已签发的预签名（在飞 +1）；持久化失败返回 error。
func (b *Budget) RecordPresign(userID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.prunePresignInflightLocked(userID, now)
	b.state.Presign[userID] = append(b.state.Presign[userID], now.UnixNano())
	b.state.PresignInflightEvents[userID] = append(b.state.PresignInflightEvents[userID], now.UnixNano())
	return b.save()
}

// ReleasePresign 释放一个在飞预签名额度；持久化失败返回 error。
func (b *Budget) ReleasePresign(userID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prunePresignInflightLocked(userID, b.now())
	events := b.state.PresignInflightEvents[userID]
	if len(events) > 0 {
		events = events[:len(events)-1]
		if len(events) == 0 {
			delete(b.state.PresignInflightEvents, userID)
		} else {
			b.state.PresignInflightEvents[userID] = events
		}
	}
	return b.save()
}
