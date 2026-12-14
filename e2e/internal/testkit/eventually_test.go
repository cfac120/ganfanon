package testkit

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestEventually_ImmediateFirstCheck(t *testing.T) {
	calls := 0
	start := time.Now()
	err := Eventually(context.Background(), time.Second, 50*time.Millisecond, func() (bool, string, error) {
		calls++
		return true, "done-immediately", nil
	})
	if err != nil {
		t.Fatalf("Eventually: %v", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (首次立即检查)", calls)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Errorf("首次立即检查不应等待 interval")
	}
}

func TestEventually_PollsUntilDone(t *testing.T) {
	calls := 0
	err := Eventually(context.Background(), time.Second, 10*time.Millisecond, func() (bool, string, error) {
		calls++
		if calls >= 3 {
			return true, "converged", nil
		}
		return false, "pending", nil
	})
	if err != nil {
		t.Fatalf("Eventually: %v", err)
	}
	if calls < 3 {
		t.Errorf("calls = %d, want >=3", calls)
	}
}

func TestEventually_BoundedTimeoutOutputsLastSnapshot(t *testing.T) {
	start := time.Now()
	err := Eventually(context.Background(), 100*time.Millisecond, 10*time.Millisecond, func() (bool, string, error) {
		return false, "last-resp biz=ORD-1 trace=abc", nil
	})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Errorf("未在有界预算内退出")
	}
	if !strings.Contains(err.Error(), "last-resp biz=ORD-1 trace=abc") {
		t.Errorf("超时错误须含最后快照（响应/业务ID/trace ID）: %v", err)
	}
}

func TestEventually_ContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Eventually(ctx, time.Second, 10*time.Millisecond, func() (bool, string, error) {
		return false, "x", nil
	})
	if err == nil {
		t.Fatal("expected context error")
	}
}

func TestEventually_ProbeErrorPropagates(t *testing.T) {
	err := Eventually(context.Background(), time.Second, 10*time.Millisecond, func() (bool, string, error) {
		return false, "snap", context.DeadlineExceeded
	})
	if err == nil {
		t.Fatal("expected probe error to propagate")
	}
}

func TestBudgetConstants(t *testing.T) {
	if AsyncConvergeBudget != 45*time.Second {
		t.Errorf("AsyncConvergeBudget = %v, want 45s", AsyncConvergeBudget)
	}
	// leader/cron 预算须 >100s（60s 周期 + ≤40s 切换）并留调度余量。
	if LeaderCronBudget <= 100*time.Second {
		t.Errorf("LeaderCronBudget = %v, 须 >100s 并留调度余量", LeaderCronBudget)
	}
}
