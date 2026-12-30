package testkit

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// 阶段 9 齐射底座单测：start channel 同步起跑（并发非串行）、结果/错误按下标回主 goroutine、
// ctx 取消即退出。goroutine 内不调 require/Fatal——错误经切片回传。

// TestFireSalvo_ConcurrentStart 证明齐射真实并发：每个 fire 进入后等「全部 n 个都进入」的闸门；
// 若 FireSalvo 串行执行，首个 fire 永远等不到其余进入 → 闸门超时 → 报错。全绿即证并发。
func TestFireSalvo_ConcurrentStart(t *testing.T) {
	const n = 6
	var entered sync.WaitGroup
	entered.Add(n)
	release := make(chan struct{})
	go func() { entered.Wait(); close(release) }()
	results, errs := FireSalvo(context.Background(), n, func(ctx context.Context, i int) (int, error) {
		entered.Done()
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			return 0, fmt.Errorf("闸门超时：齐射被串行化")
		}
		return i * 10, nil
	})
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("fire[%d] 应并发通过闸门: %v", i, errs[i])
		}
		if results[i] != i*10 {
			t.Errorf("results[%d] = %d, want %d（下标对齐）", i, results[i], i*10)
		}
	}
}

func TestFireSalvoHTTP_ReleasesTogetherAfterRateLimit(t *testing.T) {
	var mu sync.Mutex
	var starts []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	client, err := NewClient(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.WithRateLimiter(NewRateLimiter(1, 1, 1, 1), "account")
	begin := time.Now()
	results, errs := FireSalvoHTTP(context.Background(), 2, func(ctx context.Context, i int) (int, error) {
		resp, err := client.Do(ctx, RequestSpec{Method: http.MethodGet, Path: "/"})
		if err != nil {
			return 0, err
		}
		return resp.Status, nil
	})
	if time.Since(begin) < 500*time.Millisecond {
		t.Fatal("测试未实际经过令牌桶等待，无法证明限速后的第二道闸门")
	}
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("fire[%d]: %v", i, errs[i])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 2 {
		t.Fatalf("应记录 2 个请求，得 %d", len(starts))
	}
	if delta := starts[1].Sub(starts[0]); delta > 250*time.Millisecond {
		t.Fatalf("限速后的请求未同步放行，起点差 %v", delta)
	}
}

// TestFireSalvo_ErrorsByIndex 错误按下标回传，不影响其余请求；主 goroutine 据此断言。
func TestFireSalvo_ErrorsByIndex(t *testing.T) {
	const n = 5
	results, errs := FireSalvo(context.Background(), n, func(ctx context.Context, i int) (string, error) {
		if i == 2 {
			return "", fmt.Errorf("boom-%d", i)
		}
		return fmt.Sprintf("ok-%d", i), nil
	})
	for i := range n {
		if i == 2 {
			if errs[i] == nil || errs[i].Error() != "boom-2" {
				t.Errorf("errs[2] = %v, want boom-2", errs[i])
			}
			continue
		}
		if errs[i] != nil {
			t.Errorf("errs[%d] = %v, want nil", i, errs[i])
		}
		if results[i] != fmt.Sprintf("ok-%d", i) {
			t.Errorf("results[%d] = %q", i, results[i])
		}
	}
}

// TestFireSalvo_ContextCancelled ctx 已取消时各 goroutine 以 ctx.Err 退出，不挂死。
func TestFireSalvo_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, errs := FireSalvo(ctx, 3, func(ctx context.Context, i int) (int, error) {
		return i, nil
	})
	for i := range 3 {
		if errs[i] == nil {
			t.Errorf("errs[%d] 应为 ctx 取消错误", i)
		}
	}
}

// TestFireSalvo_ZeroN n=0 返回空切片，不 panic。
func TestFireSalvo_ZeroN(t *testing.T) {
	results, errs := FireSalvo(context.Background(), 0, func(ctx context.Context, i int) (int, error) {
		return i, nil
	})
	if len(results) != 0 || len(errs) != 0 {
		t.Errorf("n=0 应返回空切片")
	}
}
