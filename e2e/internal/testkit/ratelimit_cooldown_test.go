package testkit

import (
	"path/filepath"
	"testing"
	"time"
)

func TestBudget_OTPCooldownRemaining(t *testing.T) {
	base := time.Unix(1764115200, 0).UTC()
	clock := base
	b, err := NewBudget(filepath.Join(t.TempDir(), "budget.json"), func() time.Time { return clock }, defaultNegativeLoginBudget)
	if err != nil {
		t.Fatalf("NewBudget: %v", err)
	}
	email := "x-run1-1@e2e.invalid"

	// 未发送：无冷却。
	if rem := b.OTPCooldownRemaining(email); rem != 0 {
		t.Errorf("未发送冷却 = %v, want 0", rem)
	}
	// 发送一次：冷却 (0, 60s]。
	if err := b.AcquireOTP(email, "run1", OTPReset); err != nil {
		t.Fatalf("AcquireOTP: %v", err)
	}
	if rem := b.OTPCooldownRemaining(email); rem <= 0 || rem > otpCooldown {
		t.Errorf("发送后冷却 = %v, want (0, %v]", rem, otpCooldown)
	}
	// 推进 30s：剩余约 30s。
	clock = base.Add(30 * time.Second)
	if rem := b.OTPCooldownRemaining(email); rem <= 20*time.Second || rem > 31*time.Second {
		t.Errorf("30s 后冷却 = %v, want ~30s", rem)
	}
	// 推进 61s：冷却解除。
	clock = base.Add(61 * time.Second)
	if rem := b.OTPCooldownRemaining(email); rem != 0 {
		t.Errorf("61s 后冷却 = %v, want 0", rem)
	}
}
