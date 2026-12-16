package testkit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestWaitBucketRecovery_WaitsForConsecutive200 前 4 次探测 429（带 Retry-After），之后 200：
// 须等到连续 200 才返回；探测请求不计入预期 / 非预期 429。
func TestWaitBucketRecovery_WaitsForConsecutive200(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 4 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":42900,"message":"too many requests, please try again later","trace_id":"t"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	c, dir := newTestClient(t, srv)

	if err := c.waitBucketRecovery(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/api/v1/categories"}, 2, 5*time.Millisecond, 2*time.Second); err != nil {
		t.Fatalf("桶恢复等待应成功: %v", err)
	}
	if got := calls.Load(); got != 6 {
		t.Errorf("探测次数 = %d, want 6（4 次 429 + 连续 2 次 200）", got)
	}
	if c.Unexpected429Count() != 0 || c.Expected429Count() != 0 {
		t.Errorf("探测请求的 429 不得计入预期/非预期: unexpected=%d expected=%d",
			c.Unexpected429Count(), c.Expected429Count())
	}
	// 探测轨迹仍落证据（恢复期间的 429 与恢复后的 200 均可见）。
	ev := readEvidence(t, dir)
	if !strings.Contains(ev, `"status":429`) || !strings.Contains(ev, `"status":200`) {
		t.Errorf("证据应记录探测的 429 与 200: %s", ev)
	}
}

// TestWaitBucketRecovery_ResetsStreakOn429 连续 200 被中间一次 429 打断时须重新计数。
func TestWaitBucketRecovery_ResetsStreakOn429(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 3 { // 200, 200, 429, 200, 200
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":42900,"trace_id":"t"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := newTestClient(t, srv)
	if err := c.waitBucketRecovery(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/x"}, 3, 5*time.Millisecond, 2*time.Second); err != nil {
		t.Fatalf("桶恢复等待应成功: %v", err)
	}
	if got := calls.Load(); got != 6 {
		t.Errorf("探测次数 = %d, want 6（200, 200, 429 清零, 再连续 3 次 200）", got)
	}
}

// TestWaitBucketRecovery_TimeoutIsBlocked 桶在预算内未恢复（如 IP 锁 900s）：返回 ErrBlocked（BLOCKED 而非 FAIL），
// 错误带最后状态与 Retry-After，不含任何凭据。
func TestWaitBucketRecovery_TimeoutIsBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "900")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":42900,"message":"ip temporarily locked","trace_id":"t"}`))
	}))
	t.Cleanup(srv.Close)
	c, _ := newTestClient(t, srv)
	err := c.waitBucketRecovery(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/x"}, 2, 5*time.Millisecond, 60*time.Millisecond)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("等桶恢复超时应为 ErrBlocked, got %v", err)
	}
	if !strings.Contains(err.Error(), "status=429") || !strings.Contains(err.Error(), `retry_after="900"`) {
		t.Errorf("超时错误应带最后状态与 Retry-After: %v", err)
	}
}

// TestWaitBucketRecovery_TransportErrorSurfaced gateway 不可达属环境问题：直接上抛，不当成「桶未恢复」空等。
func TestWaitBucketRecovery_TransportErrorSurfaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	ev, err := NewEvidenceWriter(t.TempDir(), "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ev.Close() })
	c, err := NewClient(url, ev)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = c.waitBucketRecovery(context.Background(), RequestSpec{Method: http.MethodGet, Path: "/x"}, 2, 5*time.Millisecond, 2*time.Second)
	if err == nil || errors.Is(err, ErrBlocked) {
		t.Fatalf("传输错误应原样上抛而非 BLOCKED: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("传输错误不应继续空等: %v", time.Since(start))
	}
}

// TestWaitBucketRecovery_ContextCancel ctx 取消即退出。
func TestWaitBucketRecovery_ContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	c, _ := newTestClient(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if err := c.waitBucketRecovery(ctx, RequestSpec{Method: http.MethodGet, Path: "/x"}, 2, 5*time.Millisecond, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消应退出: %v", err)
	}
}
