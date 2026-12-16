package testkit

import (
	"context"
	"errors"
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
	// 死信 / 五次重试 / 截止任务是单独的更长预算（4.2），不得复用普通收敛预算。
	if RetryExhaustedBudget <= AsyncConvergeBudget {
		t.Errorf("RetryExhaustedBudget = %v，须大于普通收敛预算 %v", RetryExhaustedBudget, AsyncConvergeBudget)
	}
	if DeadLetterBudget <= 151*time.Second {
		t.Errorf("DeadLetterBudget = %v，须覆盖发布侧 9 段退避合计 151s 的下限", DeadLetterBudget)
	}
	if DeadlineTaskBudget <= LeaderCronBudget {
		t.Errorf("DeadlineTaskBudget = %v，须在 leader/cron 预算 %v 之上再留下游收敛余量", DeadlineTaskBudget, LeaderCronBudget)
	}
}

func TestEventuallyTolerant_RetriesTransientErrors(t *testing.T) {
	transient := errors.New("upstream 503")
	calls := 0
	err := EventuallyTolerant(context.Background(), time.Second, 5*time.Millisecond,
		func(err error) bool { return errors.Is(err, transient) },
		func() (bool, string, error) {
			calls++
			if calls < 3 {
				return false, "status=503", transient
			}
			return true, "converged", nil
		})
	if err != nil {
		t.Fatalf("瞬态错误后收敛应成功: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3（瞬态错误应继续轮询）", calls)
	}
}

func TestEventuallyTolerant_FailFastOnOtherErrors(t *testing.T) {
	fatal := errors.New("decode failed")
	calls := 0
	start := time.Now()
	err := EventuallyTolerant(context.Background(), time.Second, 5*time.Millisecond,
		func(err error) bool { return !errors.Is(err, fatal) },
		func() (bool, string, error) {
			calls++
			return false, "snap", fatal
		})
	if !errors.Is(err, fatal) {
		t.Fatalf("未被 tolerate 的错误应原样上抛: %v", err)
	}
	if calls != 1 || time.Since(start) > 300*time.Millisecond {
		t.Errorf("未被 tolerate 的错误应立即返回: calls=%d elapsed=%v", calls, time.Since(start))
	}
}

func TestEventuallyTolerant_TimeoutReportsTransientHistory(t *testing.T) {
	transient := errors.New("upstream 503")
	err := EventuallyTolerant(context.Background(), 100*time.Millisecond, 10*time.Millisecond,
		func(error) bool { return true },
		func() (bool, string, error) { return false, "last-resp biz=ORD-1 trace=abc", transient })
	if err == nil {
		t.Fatal("expected timeout error")
	}
	for _, want := range []string{"瞬态错误", "upstream 503", "last-resp biz=ORD-1 trace=abc"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("超时错误须含 %q: %v", want, err)
		}
	}
}

// TestEventually_StillFailsFast 普通 Eventually 对 probe 错误保持立即上抛（瞬态错误须显式用 Tolerant 变体）。
func TestEventually_StillFailsFast(t *testing.T) {
	calls := 0
	err := Eventually(context.Background(), time.Second, 5*time.Millisecond, func() (bool, string, error) {
		calls++
		return false, "snap", errors.New("transient")
	})
	if err == nil || calls != 1 {
		t.Errorf("Eventually 对 probe 错误应立即上抛: err=%v calls=%d", err, calls)
	}
}
