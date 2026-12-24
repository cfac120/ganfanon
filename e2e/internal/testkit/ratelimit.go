package testkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	// 预签名三组时效（阶段 3 第 4 条：明确区分、不得混写）——三者量纲不同，不得互相套用：
	// ① 预签名 URL 有效期、② Redis 在飞键 TTL、③ 未回流 DB 登记行清理窗口。
	PresignPUTValidity       = 5 * time.Minute  // ① PUT 预签名 URL 有效期（GC29）
	PresignGETValidity       = time.Hour        // ① 客户端 GET 预签名 URL 有效期（GC29 / FF8）
	PresignBLGETValidity     = 24 * time.Hour   // ① 唯一例外：#16 内部提单附件 GET
	PresignInflightTTL       = 30 * time.Minute // ② Redis 在飞键 upload:presign_pend:{user_id} TTL（GC29a）
	MediaOrphanCleanupWindow = 24 * time.Hour   // ③ 未回流 DB 登记行清理窗口（GC29 / GC39 ③）
	MediaClaimRetryWindow    = 5 * time.Minute  // ③ CAS 认领后崩溃的可重认窗口，与 PUT 5min 相互独立
	defaultGlobalRPS         = 8                // < IP 桶 10
	defaultGlobalBurst       = 15               // >= 阶段9全局齐射 15，<= IP 桶 burst 20
	defaultAccountRPS        = 4                // < 最低角色桶 customer 5
	defaultAccountBurst      = 6                // >= 单客户齐射 6，<= customer 桶 burst 10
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
	OTPRegistrations      map[string]int     `json:"otp_registrations,omitempty"`
	LoginFail             map[string][]int64 `json:"login_fail"`
	ChangePassword        map[string][]int64 `json:"change_password"`
	Presign               map[string][]int64 `json:"presign"`
	PresignInflight       map[string]int     `json:"presign_inflight,omitempty"`
	PresignInflightEvents map[string][]int64 `json:"presign_inflight_events,omitempty"`
	// E10⑬ 登录 IP 锁：每次消耗单独登记（Case + 时间），锁期截止时间供后续套件启动前核对。
	IPLockEvents []ipLockEvent `json:"ip_lock_events,omitempty"`
	IPLockUntil  int64         `json:"ip_lock_until,omitempty"`
}

// ipLockEvent 是 E10⑬ 用例的一次负向登录消耗登记。
type ipLockEvent struct {
	Case string `json:"case"`
	At   int64  `json:"at"` // UnixNano
}

// IPLockCase 是 E10⑬（登录 IP 锁 429）用例的显式声明。该用例触发即锁死共享 IP 900s，属破坏性用例：
// 只允许 ./disruptive 在全部套件末尾执行并单独登记消耗，其后 ≥900s 内不得运行任何需要登录的套件
// （总述 §4.3 纪律 2 / 03 §8.4）。未显式声明或未开破坏性开关时一律 ErrBlocked，不消耗预算。
type IPLockCase struct {
	Name            string // 必须为当前真实用例 TestDisruptive_E10_13_IPLock
	AllowDisruption bool   // 取自 cfg.AllowDisruption（E2E_ALLOW_DISRUPTION=true）
}

// 服务端口径（U5）：同一 IP 自首次凭证错误起 1h 固定窗口内累计 ≥20 次即写独立锁键，锁 900s。
// 普通预算 15 刻意低于该阈值，故只有显式声明的 E10⑬ 用例可以越过预算把失败次数打到锁线。
const (
	ipLockThreshold = 20
	ipLockDuration  = 900 * time.Second
)

func (c IPLockCase) validate(actualTestName string) error {
	if !c.AllowDisruption {
		return fmt.Errorf("%w: E10⑬ 属破坏性用例，须 E2E_ALLOW_DISRUPTION=true 且在 ./disruptive 执行", ErrBlocked)
	}
	if c.Name != "TestDisruptive_E10_13_IPLock" || c.Name != actualTestName {
		return fmt.Errorf("%w: E10⑬ 声明须绑定当前真实用例 TestDisruptive_E10_13_IPLock", ErrBlocked)
	}
	return nil
}

// Budget 登记负向登录 IP 预算与按邮箱/账号独立闸门（纪律 2）。各闸分别累计、不混计。
type Budget struct {
	mu                  sync.Mutex
	statePath           string
	now                 func() time.Time
	negativeLoginBudget int
	testName            string
	state               budgetState
}

// NewBudget 加载持久化状态（不存在则空），now 注入时钟便于测试日界/窗口；
// negativeLoginBudget 来自 E2E_NEGATIVE_LOGIN_BUDGET（总述 §5.4），不再硬编码。
func NewBudget(statePath string, now func() time.Time, negativeLoginBudget int) (*Budget, error) {
	if negativeLoginBudget <= 0 || negativeLoginBudget > defaultNegativeLoginBudget {
		return nil, fmt.Errorf("负向登录预算须在 1–%d，got %d", defaultNegativeLoginBudget, negativeLoginBudget)
	}
	b := &Budget{statePath: statePath, now: now, negativeLoginBudget: negativeLoginBudget}
	b.state.OTP = map[string][]int64{}
	b.state.OTPRegistrations = map[string]int{}
	b.state.LoginFail = map[string][]int64{}
	b.state.ChangePassword = map[string][]int64{}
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
	if b.state.OTPRegistrations == nil {
		b.state.OTPRegistrations = map[string]int{}
	}
	if b.state.LoginFail == nil {
		b.state.LoginFail = map[string][]int64{}
	}
	if b.state.ChangePassword == nil {
		b.state.ChangePassword = map[string][]int64{}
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
	// 旧版状态文件以明文邮箱为键；迁移为哈希键，既不落明文（GC46）也不重置跨轮累计。
	if migratePlaintextEmailKeys(&b.state) {
		if err := b.save(); err != nil {
			return nil, fmt.Errorf("迁移预算状态 %q 的明文邮箱键: %w", statePath, err)
		}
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

// emailGateKey 把邮箱换成 SHA-256 十六进制作闸门键：预算状态文件（tmp/e2e/budget.json）不得落明文
// 邮箱（GC46 PII 脱敏 / 阶段 4.3）；哈希保持「一邮箱一闸门」的唯一性——掩码形态会撞键（a***@x）故不用。
func emailGateKey(email string) string {
	sum := sha256.Sum256([]byte(email))
	return hex.EncodeToString(sum[:])
}

// migratePlaintextEmailKeys 把旧版状态文件里的明文邮箱键改写为哈希键（同键事件合并，不丢计数）；
// 返回是否发生迁移（迁移时由调用方落盘）。
func migratePlaintextEmailKeys(s *budgetState) bool {
	migrated := false
	for _, m := range []map[string][]int64{s.OTP, s.LoginFail, s.ChangePassword} {
		for k, events := range m {
			if !strings.Contains(k, "@") {
				continue
			}
			delete(m, k)
			hashed := emailGateKey(k)
			m[hashed] = append(m[hashed], events...)
			migrated = true
		}
	}
	return migrated
}

func (b *Budget) save() error {
	dir := filepath.Dir(b.statePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(b.state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".budget-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, b.statePath)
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
// IP 登录锁生效期间同样返回 ErrBlocked：此时登录一律 429，负向用例得不到 401/403 口径。
func (b *Budget) ConsumeNegativeLogin() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if err := b.checkIPNotLockedLocked(now); err != nil {
		return err
	}
	b.state.NegativeLogin = pruneWindow(b.state.NegativeLogin, now, negativeLoginWindow)
	if len(b.state.NegativeLogin) >= b.negativeLoginBudget {
		return fmt.Errorf("%w: 负向登录 IP 预算 %d 已耗尽（滚动 1h）", ErrBlocked, b.negativeLoginBudget)
	}
	b.state.NegativeLogin = append(b.state.NegativeLogin, now.UnixNano())
	return b.save()
}

// ConsumeNegativeLoginForIPLock 是 E10⑬ 的登记入口：只有显式声明为该用例（IPLockCase）时才允许越过
// 普通预算继续消耗负向登录额度——每登记一次返回滚动 1h 窗口内的累计次数（达到 ipLockThreshold 即
// 服务端锁线），并单独登记本次消耗（IPLockEvents）。这些次数同时计入普通负向登录预算，故其后 1h 内
// 普通负向登录用例一律 ErrBlocked，不会被锁锁死而误判。未显式声明即拒绝、不消耗预算。
func (b *Budget) ConsumeNegativeLoginForIPLock(decl IPLockCase) (int, error) {
	if err := decl.validate(b.testName); err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if err := b.checkIPNotLockedLocked(now); err != nil {
		return 0, err
	}
	b.state.NegativeLogin = pruneWindow(b.state.NegativeLogin, now, negativeLoginWindow)
	b.state.NegativeLogin = append(b.state.NegativeLogin, now.UnixNano())
	b.state.IPLockEvents = append(b.state.IPLockEvents, ipLockEvent{Case: decl.Name, At: now.UnixNano()})
	if err := b.save(); err != nil {
		return 0, err
	}
	return len(b.state.NegativeLogin), nil
}

// RecordIPLockTriggered 在观察到服务端返回 IP 锁 429 后登记锁期（observedAt + 900s）。
// 锁期内 CheckIPNotLocked 返回 ErrBlocked：其后不得运行任何需要登录的套件。
func (b *Budget) RecordIPLockTriggered(decl IPLockCase, observedAt time.Time) error {
	if err := decl.validate(b.testName); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	until := observedAt.Add(ipLockDuration).UnixNano()
	if until > b.state.IPLockUntil {
		b.state.IPLockUntil = until
	}
	return b.save()
}

// CheckIPNotLocked 供任何需要登录的套件启动前核对：E10⑬ 触发后的 900s 内返回 ErrBlocked
// （BLOCKED 而非 FAIL：是已知的环境状态，等锁期过后再跑）。
func (b *Budget) CheckIPNotLocked() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkIPNotLockedLocked(b.now())
}

func (b *Budget) checkIPNotLockedLocked(now time.Time) error {
	until := time.Unix(0, b.state.IPLockUntil)
	if now.Before(until) {
		return fmt.Errorf("%w: E10⑬ 登录 IP 锁生效中（至 %s，剩余 %s），其后不得运行任何需要登录的套件",
			ErrBlocked, until.UTC().Format(time.RFC3339), until.Sub(now).Round(time.Second))
	}
	return nil
}

// IPLockConsumption 返回已登记的 E10⑬ 消耗（用例名 + 时间），供用例把「单独登记消耗」写入证据。
func (b *Budget) IPLockConsumption() []ipLockEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]ipLockEvent, len(b.state.IPLockEvents))
	copy(out, b.state.IPLockEvents)
	return out
}

func (b *Budget) checkOTPLocked(email string, now time.Time) error {
	events := b.state.OTP[emailGateKey(email)]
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

// CheckOTP 校验邮箱 OTP 闸门：60s 冷却 + 上海自然日 10 次。
func (b *Budget) CheckOTP(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkOTPLocked(email, b.now())
}

// OTPCooldownRemaining 返回该邮箱 60s 冷却的剩余时长（无冷却或已过期返回 0）。
// 供轮首自愈等「须距上次发送 ≥60s」的有界等待区分冷却（可等）与日配额（不可恢复，BLOCKED）。
func (b *Budget) OTPCooldownRemaining(email string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	events := b.state.OTP[emailGateKey(email)]
	if len(events) == 0 {
		return 0
	}
	last := time.Unix(0, events[len(events)-1])
	rem := otpCooldown - b.now().Sub(last)
	if rem < 0 {
		return 0
	}
	return rem
}

type OTPPurpose string

const (
	OTPRegistration      OTPPurpose = "registration"
	OTPReset             OTPPurpose = "reset"
	OTPRateLimitContract OTPPurpose = "rate_limit_contract"
)

// AcquireOTP 原子校验并登记一次发送。注册 OTP 按 RunID+邮箱每轮一次；重置与 E10① 契约场景
// 不设每轮一次限制，但三者始终共享该邮箱的 60s 冷却和自然日 10 次闸门。
func (b *Budget) AcquireOTP(email, runID string, purpose OTPPurpose) error {
	if !runIDRe.MatchString(runID) {
		return fmt.Errorf("%w: OTP RunID 非法", ErrBlocked)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	registrationKey := emailGateKey(email) + ":" + runID
	switch purpose {
	case OTPRegistration:
		if b.state.OTPRegistrations[registrationKey] >= 1 {
			return fmt.Errorf("%w: 该邮箱本轮已登记注册 OTP（%s）", ErrBlocked, MaskEmailInString(email))
		}
	case OTPReset, OTPRateLimitContract:
	default:
		return fmt.Errorf("%w: 未知 OTP 用途", ErrBlocked)
	}
	now := b.now()
	if err := b.checkOTPLocked(email, now); err != nil {
		return err
	}
	k := emailGateKey(email)
	b.state.OTP[k] = append(b.state.OTP[k], now.UnixNano())
	if purpose == OTPRegistration {
		b.state.OTPRegistrations[registrationKey]++
	}
	return b.save()
}

// RecordOTPSendCompleted 在 OTP 204 响应返回后校正最后一次发送时间。
// AcquireOTP 发生在请求前，限速排队可能让真实服务端发送晚于预算登记时刻；以响应完成时刻
// 覆盖最后一条事件时间（服务端在响应前已写入冷却键），不新增计数、不改变日配额与注册标记。
func (b *Budget) RecordOTPSendCompleted(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := emailGateKey(email)
	events := b.state.OTP[key]
	if len(events) == 0 {
		return nil
	}
	events[len(events)-1] = b.now().UnixNano()
	b.state.OTP[key] = events
	return b.save()
}

// CheckLoginFail 校验邮箱登录失败闸门：上海自然日 5 次。
func (b *Budget) CheckLoginFail(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if countToday(b.state.LoginFail[emailGateKey(email)], b.now()) >= loginFailDailyMax {
		return fmt.Errorf("%w: 登录邮箱锁日配额 %d（%s）", ErrBlocked, loginFailDailyMax, MaskEmailInString(email))
	}
	return nil
}

// RecordLoginFail 登记一次登录失败；持久化失败返回 error。
func (b *Budget) RecordLoginFail(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := emailGateKey(email)
	b.state.LoginFail[k] = append(b.state.LoginFail[k], b.now().UnixNano())
	return b.save()
}

// ConsumeChangePasswordFailure 原子登记一次改密凭证失败；同一邮箱每上海自然日最多 5 次。
func (b *Budget) ConsumeChangePasswordFailure(email string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	k := emailGateKey(email)
	now := b.now()
	if countToday(b.state.ChangePassword[k], now) >= loginFailDailyMax {
		return fmt.Errorf("%w: 改密邮箱锁日配额 %d（%s）", ErrBlocked, loginFailDailyMax, MaskEmailInString(email))
	}
	b.state.ChangePassword[k] = append(b.state.ChangePassword[k], now.UnixNano())
	return b.save()
}

func (b *Budget) prunePresignInflightLocked(userID string, now time.Time) {
	events := b.state.PresignInflightEvents[userID]
	cutoff := now.Add(-PresignInflightTTL).UnixNano()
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
