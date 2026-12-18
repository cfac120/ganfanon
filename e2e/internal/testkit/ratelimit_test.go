package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRateLimiter_Defaults(t *testing.T) {
	rl := DefaultRateLimiter()
	if rl.global.Limit() != 8 {
		t.Errorf("global rate = %v, want 8", rl.global.Limit())
	}
	if rl.global.Burst() != 15 {
		t.Errorf("global burst = %d, want 15 (>=齐射15, <=IP桶20)", rl.global.Burst())
	}
	if rl.accountRate != 4 {
		t.Errorf("account rate = %v, want 4 (<customer桶5)", rl.accountRate)
	}
	if rl.accountBurst != 6 {
		t.Errorf("account burst = %d, want 6 (>=齐射6, <=customer桶10)", rl.accountBurst)
	}
}

func TestRateLimiter_AccountThrottlesBelow5rps(t *testing.T) {
	rl := DefaultRateLimiter()
	ctx := context.Background()
	// 单账号以远超 5rps 的意图连发 12 次；账号桶 4rps/burst6 应节流，
	// burst 后 6 次按 4rps 排队 → 耗时 >= ~1.4s（证明限速生效，不会击穿 customer 5rps）。
	start := time.Now()
	for i := 0; i < 12; i++ {
		if err := rl.Wait(ctx, "u1"); err != nil {
			t.Fatalf("Wait: %v", err)
		}
	}
	elapsed := time.Since(start)
	if elapsed < 1200*time.Millisecond {
		t.Errorf("12 次账号请求耗时 %v，账号限速未生效（应 >=~1.4s）", elapsed)
	}
}

func newTestBudget(t *testing.T, now *time.Time) *Budget {
	t.Helper()
	b, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return *now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	return b
}

func TestBudget_NegativeLoginBlockedAndReadable(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	if b.RemainingNegativeLogin() != 15 {
		t.Errorf("initial remaining = %d, want 15", b.RemainingNegativeLogin())
	}
	for i := 0; i < 15; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatalf("consume %d: %v", i, err)
		}
	}
	if b.RemainingNegativeLogin() != 0 {
		t.Errorf("remaining after 15 = %d, want 0", b.RemainingNegativeLogin())
	}
	if err := b.ConsumeNegativeLogin(); !errors.Is(err, ErrBlocked) {
		t.Errorf("16th consume err = %v, want ErrBlocked", err)
	}
}

func TestBudget_NegativeLoginPersistsAcrossReload(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	b1, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := b1.ConsumeNegativeLogin(); err != nil {
			t.Fatal(err)
		}
	}
	// 同一 1h 内第二次启动：计数延续而非归零。
	b2, err := NewBudget(path, func() time.Time { return now.Add(10 * time.Minute) }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	if b2.RemainingNegativeLogin() != 10 {
		t.Errorf("reload remaining = %d, want 10 (跨轮延续)", b2.RemainingNegativeLogin())
	}
}

func TestBudget_NegativeLoginWindowRolls(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	for i := 0; i < 15; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatal(err)
		}
	}
	if b.RemainingNegativeLogin() != 0 {
		t.Fatalf("remaining = %d, want 0", b.RemainingNegativeLogin())
	}
	now = now.Add(time.Hour + time.Second) // 滚动 1h 窗口过期
	if b.RemainingNegativeLogin() != 15 {
		t.Errorf("after 1h roll remaining = %d, want 15", b.RemainingNegativeLogin())
	}
}

func TestBudget_OTPCooldownAndDaily(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	const email = "a@e2e.invalid"
	if err := b.CheckOTP(email); err != nil {
		t.Fatalf("first OTP: %v", err)
	}
	if err := b.AcquireOTP(email, "run1", OTPReset); err != nil {
		t.Fatalf("AcquireOTP: %v", err)
	}
	now = now.Add(30 * time.Second)
	if err := b.CheckOTP(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("OTP within 60s cooldown err = %v, want ErrBlocked", err)
	}
	now = now.Add(31 * time.Second) // 累计 61s
	if err := b.CheckOTP(email); err != nil {
		t.Errorf("OTP after 61s: %v", err)
	}
	// 日配额 10：再发到第 11 次被拒（同一上海自然日，间隔 >=60s）。
	for i := 0; i < 9; i++ {
		now = now.Add(61 * time.Second)
		if err := b.CheckOTP(email); err != nil {
			t.Fatalf("OTP %d: %v", i+2, err)
		}
		if err := b.AcquireOTP(email, "run1", OTPReset); err != nil {
			t.Fatalf("AcquireOTP %d: %v", i+2, err)
		}
	}
	now = now.Add(61 * time.Second)
	if err := b.CheckOTP(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("11th OTP same day err = %v, want ErrBlocked (日10)", err)
	}
}

// TestBudget_AcquireOTPEnforcesCooldownAndDaily 注册/重置/契约 OTP 实际走的是 AcquireOTP（CheckOTP 无生产
// 调用方）：冷却与日配额必须在 AcquireOTP 入口拒绝，被拒的尝试不得记入当日次数。
func TestBudget_AcquireOTPEnforcesCooldownAndDaily(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	const email = "acquire@e2e.invalid"
	if err := b.AcquireOTP(email, "run1", OTPReset); err != nil {
		t.Fatalf("首次 AcquireOTP: %v", err)
	}
	// 60s 冷却内：三种用途一律拒绝（注册换 RunID 也不豁免——冷却按邮箱计）。
	now = now.Add(30 * time.Second)
	for _, purpose := range []OTPPurpose{OTPRegistration, OTPReset, OTPRateLimitContract} {
		if err := b.AcquireOTP(email, "run2", purpose); !errors.Is(err, ErrBlocked) {
			t.Errorf("冷却内 AcquireOTP(%s) err = %v, want ErrBlocked", purpose, err)
		}
	}
	if n := len(b.state.OTP[emailGateKey(email)]); n != 1 {
		t.Fatalf("冷却内被拒的尝试记入了 OTP 次数: %d, want 1", n)
	}
	// 冷却结束后当日剩余额度仍可发满（累计 10 次），第 11 次按日配额拒绝。
	for i := 0; i < otpDailyMax-1; i++ {
		now = now.Add(61 * time.Second)
		if err := b.AcquireOTP(email, "run1", OTPReset); err != nil {
			t.Fatalf("当日第 %d 次 AcquireOTP: %v", i+2, err)
		}
	}
	now = now.Add(61 * time.Second)
	if err := b.AcquireOTP(email, "run1", OTPReset); !errors.Is(err, ErrBlocked) {
		t.Errorf("当日第 %d 次 AcquireOTP err = %v, want ErrBlocked（日 %d）", otpDailyMax+1, err, otpDailyMax)
	}
}

func TestBudget_RegistrationOTPOncePerRun(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	b, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	const email = "register@e2e.invalid"
	if err := b.AcquireOTP(email, "roundA", OTPRegistration); err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Second)
	if err := b.AcquireOTP(email, "roundA", OTPRegistration); !errors.Is(err, ErrBlocked) {
		t.Errorf("同邮箱同 RunID 第二次注册 OTP 应 BLOCKED: %v", err)
	}
	if err := b.AcquireOTP(email, "roundB", OTPRegistration); err != nil {
		t.Errorf("不同 RunID 应使用独立注册名额: %v", err)
	}
	now = now.Add(61 * time.Second)
	reloaded, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloaded.AcquireOTP(email, "roundA", OTPRegistration); !errors.Is(err, ErrBlocked) {
		t.Errorf("每轮注册记录须跨启动延续: %v", err)
	}
	if err := reloaded.AcquireOTP(email, "roundA", OTPRateLimitContract); err != nil {
		t.Errorf("E10① 契约邮箱例外仍须可登记: %v", err)
	}
	if err := reloaded.AcquireOTP(email, "roundA", OTPPurpose("unknown")); !errors.Is(err, ErrBlocked) {
		t.Errorf("未知 OTP 用途应 BLOCKED: %v", err)
	}
}

func TestBudget_ChangePasswordDaily(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	b, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	const email = "change@e2e.invalid"
	for range 5 {
		if err := b.ConsumeChangePasswordFailure(email); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.ConsumeChangePasswordFailure(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("第 6 次改密失败应 BLOCKED: %v", err)
	}
	if err := b.ConsumeNegativeLogin(); err != nil {
		t.Errorf("改密锁不得消耗 IP 预算: %v", err)
	}
	if err := b.CheckOTP(email); err != nil {
		t.Errorf("改密锁不得消耗 OTP 闸门: %v", err)
	}
	if err := b.CheckPresign("admin1"); err != nil {
		t.Errorf("改密锁不得消耗预签名闸门: %v", err)
	}
	reloaded, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatal(err)
	}
	if err := reloaded.ConsumeChangePasswordFailure(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("改密计数须跨启动延续: %v", err)
	}
}

func TestBudget_LoginFailDaily(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	const email = "b@e2e.invalid"
	for i := 0; i < 5; i++ {
		if err := b.CheckLoginFail(email); err != nil {
			t.Fatalf("login fail %d: %v", i, err)
		}
		if err := b.RecordLoginFail(email); err != nil {
			t.Fatalf("RecordLoginFail %d: %v", i, err)
		}
	}
	if err := b.CheckLoginFail(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("6th login fail err = %v, want ErrBlocked (日5)", err)
	}
}

func TestBudget_PresignDailyAndInflight(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	const u = "admin1"
	// 在飞 5：第 6 个被拒。
	for i := 0; i < 5; i++ {
		if err := b.CheckPresign(u); err != nil {
			t.Fatalf("presign inflight %d: %v", i, err)
		}
		if err := b.RecordPresign(u); err != nil {
			t.Fatalf("RecordPresign %d: %v", i, err)
		}
	}
	if err := b.CheckPresign(u); !errors.Is(err, ErrBlocked) {
		t.Errorf("6th inflight err = %v, want ErrBlocked (在飞5)", err)
	}
	if err := b.ReleasePresign(u); err != nil {
		t.Fatalf("ReleasePresign: %v", err)
	}
	if err := b.CheckPresign(u); err != nil {
		t.Errorf("after release: %v", err)
	}
	if err := b.RecordPresign(u); err != nil {
		t.Fatalf("RecordPresign: %v", err)
	}
	// 日配额 50：释放在飞后继续发到第 51 次被拒。
	for i := 0; i < 44; i++ {
		if err := b.ReleasePresign(u); err != nil {
			t.Fatalf("ReleasePresign %d: %v", i, err)
		}
		if err := b.CheckPresign(u); err != nil {
			t.Fatalf("presign daily %d: %v", i+7, err)
		}
		if err := b.RecordPresign(u); err != nil {
			t.Fatalf("RecordPresign %d: %v", i+7, err)
		}
	}
	if err := b.ReleasePresign(u); err != nil {
		t.Fatalf("ReleasePresign: %v", err)
	}
	if err := b.CheckPresign(u); !errors.Is(err, ErrBlocked) {
		t.Errorf("51st presign same day err = %v, want ErrBlocked (日50)", err)
	}
}

// TestBudget_NegativeLoginBudgetFromConfig 预算额度来自配置（E2E_NEGATIVE_LOGIN_BUDGET），不硬编码。
func TestBudget_NegativeLoginBudgetFromConfig(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return now }, 3)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	if got := b.RemainingNegativeLogin(); got != 3 {
		t.Errorf("remaining = %d, want 3", got)
	}
	for i := 0; i < 3; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatalf("consume %d: %v", i, err)
		}
	}
	if err := b.ConsumeNegativeLogin(); !errors.Is(err, ErrBlocked) {
		t.Errorf("第 4 次 err = %v, want ErrBlocked（预算 3）", err)
	}
	if _, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return now }, 0); err == nil {
		t.Error("非正预算应报错")
	}
	if _, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return now }, 16); err == nil {
		t.Error("预算超过保守上限 15 应报错")
	}
}

func TestBudget_PresignInflightExpiresAfter30Minutes(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	for range 5 {
		if err := AcquirePresign(b, "admin-ttl"); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(29 * time.Minute)
	if err := b.CheckPresign("admin-ttl"); !errors.Is(err, ErrBlocked) {
		t.Errorf("29 分钟内在飞额度仍应占用: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := b.CheckPresign("admin-ttl"); err != nil {
		t.Errorf("30 分钟后在飞额度应自动释放: %v", err)
	}
}

func TestAcquirePresign_ConcurrentCheckAndRecordIsAtomic(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	for range 4 {
		if err := AcquirePresign(b, "admin-race"); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	errs := make(chan error, 20)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- AcquirePresign(b, "admin-race")
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	succeeded := 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrBlocked) {
			t.Errorf("并发 AcquirePresign 返回非预期错误: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("并发签发成功数 = %d, want 1（第 5 个名额只能被领取一次）", succeeded)
	}
}

func TestBudget_MediaWindowsDistinct(t *testing.T) {
	if MediaClaimRetryWindow != 5*time.Minute {
		t.Errorf("崩溃重认窗口 = %v, want 5m", MediaClaimRetryWindow)
	}
	if MediaOrphanCleanupWindow != 24*time.Hour || MediaClaimRetryWindow == MediaOrphanCleanupWindow {
		t.Error("24h 清理与 5min 重认必须使用独立常量")
	}
}

func TestBudget_GatesIndependent(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	b := newTestBudget(t, &now)
	// 耗尽 IP 负向登录预算不影响邮箱 OTP / 登录 / 预签名闸门。
	for i := 0; i < 15; i++ {
		if err := b.ConsumeNegativeLogin(); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.CheckOTP("c@e2e.invalid"); err != nil {
		t.Errorf("OTP gate affected by IP budget: %v", err)
	}
	if err := b.CheckLoginFail("c@e2e.invalid"); err != nil {
		t.Errorf("login gate affected by IP budget: %v", err)
	}
	if err := b.CheckPresign("adminX"); err != nil {
		t.Errorf("presign gate affected by IP budget: %v", err)
	}
}

// TestBudget_StateFileHasNoPlaintextEmail 预算状态文件不得落明文邮箱（GC46 / 阶段 4.3）：
// 键改 SHA-256 后闸门仍按该邮箱独立累计（60s 冷却与日配额不因换键失效）。
func TestBudget_StateFileHasNoPlaintextEmail(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	b, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	const email = "customer-run1-1@e2e.invalid"
	if err := b.AcquireOTP(email, "run1", OTPRegistration); err != nil {
		t.Fatalf("AcquireOTP: %v", err)
	}
	if err := b.ConsumeChangePasswordFailure(email); err != nil {
		t.Fatalf("ConsumeChangePasswordFailure: %v", err)
	}
	for i := 0; i < loginFailDailyMax; i++ {
		if err := b.RecordLoginFail(email); err != nil {
			t.Fatalf("RecordLoginFail %d: %v", i, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读状态文件: %v", err)
	}
	if strings.Contains(string(data), email) || strings.Contains(string(data), "@") {
		t.Error("状态文件不得含明文邮箱")
	}
	if err := b.CheckOTP(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("换键后 OTP 60s 冷却应仍生效: %v", err)
	}
	if err := b.CheckLoginFail(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("换键后登录邮箱锁日配额应仍生效: %v", err)
	}
}

// TestBudget_MigratesPlaintextEmailKeys 旧版状态文件（明文邮箱键）迁移为哈希键：计数不丢、不重置。
func TestBudget_MigratesPlaintextEmailKeys(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	path := filepath.Join(t.TempDir(), "budget.json")
	const email = "legacy@e2e.invalid"
	ts := now.UnixNano()
	legacy := fmt.Sprintf(`{"otp":{%q:[%d]},"login_fail":{%q:[%d,%d,%d,%d,%d]}}`,
		email, ts, email, ts, ts, ts, ts, ts)
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatalf("写旧版状态: %v", err)
	}
	b, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读状态文件: %v", err)
	}
	if strings.Contains(string(data), email) {
		t.Error("迁移后状态文件不得含明文邮箱")
	}
	if err := b.CheckOTP(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("迁移后 OTP 60s 冷却应仍生效: %v", err)
	}
	if err := b.CheckLoginFail(email); !errors.Is(err, ErrBlocked) {
		t.Errorf("迁移后登录邮箱锁日配额（5 次）应仍生效: %v", err)
	}
}

// TestBudget_SaveIsAtomicAndLeavesNoTemp save 走临时文件 + rename，不在状态目录残留临时文件，文件始终可解析。
func TestBudget_SaveIsAtomicAndLeavesNoTemp(t *testing.T) {
	now := time.Unix(1764115200, 0).UTC()
	dir := t.TempDir()
	path := filepath.Join(dir, "budget.json")
	b, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	if err := b.ConsumeNegativeLogin(); err != nil {
		t.Fatalf("ConsumeNegativeLogin: %v", err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".budget-*.tmp"))
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("save 后残留临时文件: %v", leftovers)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读预算状态: %v", err)
	}
	if !json.Valid(data) {
		t.Errorf("预算状态非合法 JSON: %q", data)
	}
	if _, err := NewBudget(path, func() time.Time { return now }, defaultNegativeLoginBudget); err != nil {
		t.Errorf("重载预算状态失败: %v", err)
	}
}
