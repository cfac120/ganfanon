package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadyGateHandler — 已知 / chunked 超 1MB → 413 空体不进 handler；
// SIGTERM 后 /ready 503；小请求正常分发。
func TestReadyGateHandler(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})
	t.Run("已知长度超限 → 413 空体", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		h := readyGateHandler(&shutting, next)
		req := httptest.NewRequest("POST", "/api/v1/orders", strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)))
		req.ContentLength = int64(maxRequestBodyBytes + 1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		body, _ := io.ReadAll(w.Body)
		require.Empty(t, body)
		require.False(t, nextCalled)
	})
	t.Run("chunked 超限 → 413 空体", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		h := readyGateHandler(&shutting, next)
		req := httptest.NewRequest("POST", "/api/v1/orders", nil)
		req.ContentLength = -1
		req.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		require.Empty(t, w.Body.String())
		require.False(t, nextCalled)
	})
	t.Run("chunked 小请求 → 回填分发", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		h := readyGateHandler(&shutting, next)
		req := httptest.NewRequest("POST", "/x", nil)
		req.ContentLength = -1
		req.Body = io.NopCloser(strings.NewReader(`{"a":1}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.True(t, nextCalled)
	})
	t.Run("SIGTERM 后 /ready → 503", func(t *testing.T) {
		var shutting atomic.Bool
		shutting.Store(true)
		h := readyGateHandler(&shutting, next)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}

// TestNewHTTPServer_Protocols — HTTP1 + h2c 双协议与四项超时。
func TestNewHTTPServer_Protocols(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	require.NotNil(t, srv.Protocols)
	assert.True(t, srv.Protocols.HTTP1())
	assert.True(t, srv.Protocols.UnencryptedHTTP2())
	assert.Equal(t, 5*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 30*time.Second, srv.ReadTimeout)
	assert.Equal(t, 30*time.Second, srv.WriteTimeout)
	assert.Equal(t, 120*time.Second, srv.IdleTimeout)
}

// —— run() 生命周期假组件 ——

type lifecycleLog struct {
	mu     sync.Mutex
	events []string
}

func (l *lifecycleLog) add(e string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}
func (l *lifecycleLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

type fakeWorker struct {
	log       *lifecycleLog
	stopBlock chan struct{}
}

func (f *fakeWorker) Start(ctx context.Context) func(time.Duration) {
	return func(time.Duration) {
		if f.stopBlock != nil {
			<-f.stopBlock
		}
		f.log.add("worker")
	}
}

type fakeConsumer struct {
	run      chan struct{}
	name     string
	log      *lifecycleLog
	closeErr error
}

func (f *fakeConsumer) Run(ctx context.Context) error {
	<-f.run
	return ctx.Err()
}
func (f *fakeConsumer) Close() error {
	close(f.run)
	f.log.add(f.name + "-close")
	return f.closeErr
}

type fakeLeader struct{ log *lifecycleLog }

func (f *fakeLeader) Start(ctx context.Context) func() {
	return func() { f.log.add("leader") }
}

type fakeCleanup struct {
	starts int
	stops  int
}

func (f *fakeCleanup) Start(context.Context) func() {
	f.starts++
	return func() { f.stops++ }
}

type fakeGRPC struct{ graceful, hard bool }

func (f *fakeGRPC) GracefulStop() { f.graceful = true }
func (f *fakeGRPC) Stop()         { f.hard = true }

func addrOf(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

func waitReady(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("listener not ready")
}

// TestRun_ShutdownOrder — GC53：readyGate 503 → HTTP/gRPC 排空 → consumer.Close →
// Outbox 当前批次 → leader 释放；超时硬 Stop 返回 error。
func TestRun_ShutdownOrder(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	t.Run("正常关停顺序", func(t *testing.T) {
		log := &lifecycleLog{}
		worker := &fakeWorker{log: log}
		sourcingC := &fakeConsumer{run: make(chan struct{}), name: "sourcing", log: log}
		paymentC := &fakeConsumer{run: make(chan struct{}), name: "payment", log: log}
		leader := &fakeLeader{log: log}
		cleaner := &fakeCleanup{}
		grpcSrv := &fakeGRPC{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 3 * time.Second}, runtimeDeps{
				router: http.NotFoundHandler(), grpc: grpcSrv, grpcClean: func() {},
				worker: worker, sourcingC: sourcingC, paymentC: paymentC, leader: leader, cleaner: cleaner,
			})
		}()
		waitReady(t, addr)
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("run did not return")
		}
		assert.True(t, grpcSrv.graceful)
		assert.Equal(t, 1, cleaner.starts, "两个 consumer 共存时仍只启动一个清理 worker")
		assert.Equal(t, 1, cleaner.stops)
		ev := log.snapshot()
		// consumer 先于 worker / leader。
		idx := func(name string) int {
			for i, e := range ev {
				if e == name {
					return i
				}
			}
			return -1
		}
		assert.Less(t, idx("sourcing-close"), idx("worker"))
		assert.Less(t, idx("payment-close"), idx("worker"))
		assert.Less(t, idx("worker"), idx("leader"))
	})
	t.Run("关停超时 → 硬 Stop + error", func(t *testing.T) {
		log := &lifecycleLog{}
		worker := &fakeWorker{log: log, stopBlock: make(chan struct{})} // 永不释放 → 关停超时
		sourcingC := &fakeConsumer{run: make(chan struct{}), name: "sourcing", log: log}
		paymentC := &fakeConsumer{run: make(chan struct{}), name: "payment", log: log}
		leader := &fakeLeader{log: log}
		grpcSrv := &fakeGRPC{}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 3 * time.Second}, runtimeDeps{
				router: http.NotFoundHandler(), grpc: grpcSrv, grpcClean: func() {},
				worker: worker, sourcingC: sourcingC, paymentC: paymentC, leader: leader,
				shutdownTimeout: 50 * time.Millisecond,
			})
		}()
		waitReady(t, addr)
		cancel()
		select {
		case err := <-done:
			require.Error(t, err, "超时必须返回 error")
		case <-time.After(5 * time.Second):
			t.Fatal("run did not return")
		}
		assert.True(t, grpcSrv.hard)
	})
}

// TestRun_ConsumerCloseWarn — GR108：consumer.Close 失败须落 WARN，不得静默丢弃。
func TestRun_ConsumerCloseWarn(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	log := &lifecycleLog{}
	worker := &fakeWorker{log: log}
	sourcingC := &fakeConsumer{run: make(chan struct{}), name: "sourcing", log: log, closeErr: errors.New("close failed")}
	paymentC := &fakeConsumer{run: make(chan struct{}), name: "payment", log: log}
	leader := &fakeLeader{log: log}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	addr := addrOf(t)
	go func() {
		done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 3 * time.Second}, runtimeDeps{
			router: http.NotFoundHandler(), grpc: &fakeGRPC{}, grpcClean: func() {},
			worker: worker, sourcingC: sourcingC, paymentC: paymentC, leader: leader,
		})
	}()
	waitReady(t, addr)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return")
	}
	assert.NotEmpty(t, obs.FilterMessage("order-svc: consumer close").All(), "Close 失败须落 WARN")
}
