package testkit

import (
	"testing"
	"time"
)

func TestBudgetRecordOTPSendCompletedUsesResponseTime(t *testing.T) {
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	b, err := NewBudget(t.TempDir()+"/budget.json", func() time.Time { return now }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	const email = "otp@e2e.invalid"
	if err := b.AcquireOTP(email, "runotp1", OTPRegistration); err != nil {
		t.Fatalf("首次 AcquireOTP: %v", err)
	}
	// 限速排队使真实请求比预算登记晚 2 秒完成。
	now = now.Add(2 * time.Second)
	if err := b.RecordOTPSendCompleted(email); err != nil {
		t.Fatalf("RecordOTPSendCompleted: %v", err)
	}
	if rem := b.OTPCooldownRemaining(email); rem != 60*time.Second {
		t.Fatalf("校正后冷却应完整 60s, got %v", rem)
	}
	now = now.Add(59 * time.Second)
	if err := b.AcquireOTP(email, "runotp1", OTPReset); err == nil {
		t.Fatalf("校正时刻后 59s 仍应被冷却拦截")
	}
	now = now.Add(1 * time.Second)
	if err := b.AcquireOTP(email, "runotp1", OTPReset); err != nil {
		t.Fatalf("校正时刻满 60s 后应放行: %v", err)
	}
	if got := len(b.state.OTP[emailGateKey(email)]); got != 2 {
		t.Fatalf("完成校正不应重复计数，got %d want 2", got)
	}
}
