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
	"github.com/stretchr/testify/require"
)

// TestReadyGateHandler — 组件⑨骨架 3：已知 / 未知（chunked）长度超 1MB 均为 413 空体、
// 无业务 code/trace_id、next 不调用；SIGTERM 后 /ready 503；其余路径原样分发。
func TestReadyGateHandler(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})

	t.Run("已知长度超限 → 413 空体、next 不调用", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		h := readyGateHandler(&shutting, next)
		body := strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1))
		req := httptest.NewRequest("POST", "/api/v1/sourcing/s1/bids", body)
		req.ContentLength = int64(maxRequestBodyBytes + 1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		respBody, _ := io.ReadAll(w.Body)
		require.Empty(t, respBody, "413 必须空响应体")
		require.NotContains(t, w.Body.String(), `"code"`, "413 不产生业务 code")
		require.False(t, nextCalled, "超限不得进入业务 handler")
	})

	t.Run("未知长度（chunked）超限 → 413 空体", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		h := readyGateHandler(&shutting, next)
		req := httptest.NewRequest("POST", "/api/v1/sourcing/s1/bids", nil)
		req.ContentLength = -1
		req.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", maxRequestBodyBytes+1)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
		require.Empty(t, w.Body.String())
		require.False(t, nextCalled)
	})

	t.Run("未知长度小请求 → 回填 body 后正常分发", func(t *testing.T) {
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

	t.Run("SIGTERM 后 /ready → 503、其余路径照常", func(t *testing.T) {
		nextCalled = false
		var shutting atomic.Bool
		shutting.Store(true)
		h := readyGateHandler(&shutting, next)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/ready", nil))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.False(t, nextCalled)

		w2 := httptest.NewRecorder()
		h.ServeHTTP(w2, httptest.NewRequest("GET", "/health", nil))
		require.Equal(t, http.StatusOK, w2.Code)
	})
}

// 生命周期假组件（记录调用顺序）。
type lifecycleLog struct {
	mu     sync.Mutex
	events []string
}

func (l *lifecycleLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *lifecycleLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

type fakeWorker struct {
	started bool
	stopped time.Time
	log     *lifecycleLog
}

func (f *fakeWorker) Start(ctx context.Context) func(timeout time.Duration) {
	f.started = true
	return func(timeout time.Duration) {
		_ = ctx
		f.stopped = time.Now().Add(timeout)
		if f.log != nil {
			f.log.add("worker")
		}
	}
}

type fakeConsumer struct {
	closed bool
	run    chan struct{}
	runErr error
	name   string
	log    *lifecycleLog
}

func (f *fakeConsumer) Run(ctx context.Context) error {
	if f.runErr != nil {
		return f.runErr
	}
	<-f.run
	return ctx.Err()
}

func (f *fakeConsumer) Close() error {
	f.closed = true
	close(f.run)
	if f.log != nil {
		f.log.add(f.name + "-close")
	}
	return nil
}

type fakeCron struct {
	stopped     bool
	log         *lifecycleLog
	stopBlock   <-chan struct{}
	stopStarted chan struct{}
	stopDone    chan struct{}
}

func (f *fakeCron) Start(ctx context.Context) func() {
	_ = ctx
	return func() {
		if f.stopStarted != nil {
			close(f.stopStarted)
		}
		if f.stopBlock != nil {
			<-f.stopBlock
		}
		f.stopped = true
		if f.log != nil {
			f.log.add("cron")
		}
		if f.stopDone != nil {
			close(f.stopDone)
		}
	}
}

type fakeGRPC struct{ graceful, hard bool }

func (f *fakeGRPC) GracefulStop() { f.graceful = true }
func (f *fakeGRPC) Stop()         { f.hard = true }

type errorListener struct {
	acceptOnce    sync.Once
	closeOnce     sync.Once
	acceptStarted chan struct{}
	fail          chan error
	closed        chan struct{}
}

func newErrorListener() *errorListener {
	return &errorListener{acceptStarted: make(chan struct{}), fail: make(chan error, 1), closed: make(chan struct{})}
}

func (l *errorListener) Accept() (net.Conn, error) {
	l.acceptOnce.Do(func() { close(l.acceptStarted) })
	select {
	case err := <-l.fail:
		return nil, err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *errorListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *errorListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

// TestRun_ShutdownOrder — 信号后 readyGate 503 → HTTP Shutdown + gRPC GracefulStop →
// consumer.Close → Outbox 当前批次 → cronStop 释放 leader；超时硬 Stop 且返回 error。
func TestRun_ShutdownOrder(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	t.Run("正常关停顺序", func(t *testing.T) {
		log := &lifecycleLog{}
		worker := &fakeWorker{log: log}
		orderC := &fakeConsumer{run: make(chan struct{}), name: "order", log: log}
		userC := &fakeConsumer{run: make(chan struct{}), name: "user", log: log}
		cron := &fakeCron{log: log}
		grpcSrv := &fakeGRPC{}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 3 * time.Second}, runtimeDeps{
				router:    http.NotFoundHandler(),
				grpc:      grpcSrv,
				grpcClean: func() {},
				worker:    worker,
				orderC:    orderC,
				userC:     userC,
				cron:      cron,
			})
		}()
		// 条件探针等监听就绪后取消（不用固定 Sleep）
		waitReady(t, addr)
		cancel()
		require.NoError(t, <-done)
		require.True(t, grpcSrv.graceful, "gRPC GracefulStop")
		require.False(t, grpcSrv.hard, "预算内不得硬 Stop")
		require.True(t, orderC.closed, "consumer.Close 先于 worker")
		require.True(t, userC.closed)
		require.False(t, worker.stopped.IsZero(), "worker shutdown 执行")
		require.True(t, cron.stopped, "cronStop 释放 leader")
		require.Equal(t, []string{"order-close", "user-close", "worker", "cron"}, log.snapshot())
	})

	t.Run("超时 → 硬 Stop 兜底", func(t *testing.T) {
		worker := &fakeWorker{}
		orderC := &fakeConsumer{run: make(chan struct{})}
		userC := &fakeConsumer{run: make(chan struct{})}
		cron := &fakeCron{}
		grpcSrv := &fakeGRPC{}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 50 * time.Millisecond}, runtimeDeps{
				router:    http.NotFoundHandler(),
				grpc:      grpcSrv,
				grpcClean: func() { time.Sleep(7 * time.Second) }, // 拖过 grace+5s watchdog：触发硬 Stop
				worker:    worker,
				orderC:    orderC,
				userC:     userC,
				cron:      cron,
			})
		}()
		waitReady(t, addr)
		cancel()
		require.Error(t, <-done, "GC53 ⑦：超时强制停机必须返回 error（main 据此非零码退出）")
		require.True(t, grpcSrv.hard, "预算耗尽必须硬 Stop 兜底")
	})

	t.Run("永久阻塞也不得等待 gracefulDone", func(t *testing.T) {
		worker := &fakeWorker{}
		orderC := &fakeConsumer{run: make(chan struct{})}
		userC := &fakeConsumer{run: make(chan struct{})}
		cron := &fakeCron{}
		grpcSrv := &fakeGRPC{}
		block := make(chan struct{})

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: 10 * time.Millisecond}, runtimeDeps{
				router: http.NotFoundHandler(), grpc: grpcSrv,
				grpcClean: func() { <-block }, worker: worker, orderC: orderC, userC: userC, cron: cron,
			})
		}()
		waitReady(t, addr)
		cancel()
		select {
		case err := <-done:
			require.Error(t, err)
		case <-time.After(7 * time.Second):
			t.Fatal("强制关停仍被 gracefulDone 无界阻塞")
		}
		close(block) // 放行已脱离主关停路径的测试 goroutine
	})

	t.Run("cronStop 阻塞也受 watchdog 限制", func(t *testing.T) {
		worker := &fakeWorker{}
		orderC := &fakeConsumer{run: make(chan struct{})}
		userC := &fakeConsumer{run: make(chan struct{})}
		grpcSrv := &fakeGRPC{}
		block := make(chan struct{})
		started := make(chan struct{})
		stopped := make(chan struct{})
		cron := &fakeCron{stopBlock: block, stopStarted: started, stopDone: stopped}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		addr := addrOf(t)
		go func() {
			done <- run(ctx, svcConfig{HTTPAddr: addr, ShutdownGrace: time.Second}, runtimeDeps{
				router: http.NotFoundHandler(), grpc: grpcSrv, grpcClean: func() {},
				worker: worker, orderC: orderC, userC: userC, cron: cron, shutdownTimeout: 100 * time.Millisecond,
			})
		}()
		waitReady(t, addr)
		cancel()
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("cronStop 未进入阻塞路径")
		}
		select {
		case err := <-done:
			require.ErrorContains(t, err, "forced shutdown")
		case <-time.After(time.Second):
			t.Fatal("cronStop 阻塞绕过了 watchdog")
		}
		require.True(t, grpcSrv.hard)
		close(block)
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("测试 cronStop 未退出")
		}
	})
}

func TestRun_ConsumerFailure(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	worker := &fakeWorker{}
	orderC := &fakeConsumer{run: make(chan struct{}), runErr: errors.New("consume failed")}
	userC := &fakeConsumer{run: make(chan struct{})}
	cron := &fakeCron{}
	grpcSrv := &fakeGRPC{}

	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), svcConfig{HTTPAddr: addrOf(t), ShutdownGrace: time.Second}, runtimeDeps{
			router: http.NotFoundHandler(), grpc: grpcSrv, grpcClean: func() {},
			worker: worker, orderC: orderC, userC: userC, cron: cron,
		})
	}()
	require.ErrorContains(t, <-done, "order consumer")
	require.True(t, orderC.closed)
	require.True(t, userC.closed)
	require.False(t, worker.stopped.IsZero())
	require.True(t, cron.stopped)
}

// TestNewHTTPServer — h2c 双协议 + 四项超时（组件⑨骨架 3 后半）。
// TestRun_HTTPFailures — Serve 独立故障须触发完整关停；监听失败则不得启动后台组件。
func TestRun_HTTPFailures(t *testing.T) {
	t.Run("Serve 异常进入主监督并关停", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		listener := newErrorListener()
		worker := &fakeWorker{}
		orderC := &fakeConsumer{run: make(chan struct{})}
		userC := &fakeConsumer{run: make(chan struct{})}
		cron := &fakeCron{}
		grpcSrv := &fakeGRPC{}
		done := make(chan error, 1)
		go func() {
			done <- run(t.Context(), svcConfig{HTTPAddr: "injected", ShutdownGrace: time.Second}, runtimeDeps{
				router: http.NotFoundHandler(), grpc: grpcSrv, grpcClean: func() {},
				worker: worker, orderC: orderC, userC: userC, cron: cron,
				listen: func(_, _ string) (net.Listener, error) { return listener, nil },
			})
		}()
		select {
		case <-listener.acceptStarted:
		case <-time.After(time.Second):
			t.Fatal("HTTP Serve 未开始 Accept")
		}
		listener.fail <- errors.New("accept failed")
		select {
		case err := <-done:
			require.ErrorContains(t, err, "http serve")
			require.ErrorContains(t, err, "accept failed")
		case <-time.After(time.Second):
			t.Fatal("HTTP Serve 故障未唤醒主监督")
		}
		require.True(t, orderC.closed)
		require.True(t, userC.closed)
		require.False(t, worker.stopped.IsZero())
		require.True(t, cron.stopped)
	})

	t.Run("监听失败发生在后台启动前", func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		worker := &fakeWorker{}
		err := run(t.Context(), svcConfig{HTTPAddr: "injected", ShutdownGrace: time.Second}, runtimeDeps{
			router: http.NotFoundHandler(), grpc: &fakeGRPC{}, grpcClean: func() {},
			worker: worker, orderC: &fakeConsumer{run: make(chan struct{})},
			userC: &fakeConsumer{run: make(chan struct{})}, cron: &fakeCron{},
			listen: func(_, _ string) (net.Listener, error) { return nil, errors.New("bind failed") },
		})
		require.ErrorContains(t, err, "bind failed")
		require.False(t, worker.started)
	})
}

func TestNewHTTPServer(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	require.True(t, srv.Protocols.UnencryptedHTTP2(), "h2c 必须开启")
	require.True(t, srv.Protocols.HTTP1(), "HTTP/1 必须开启")
	require.Equal(t, 5*time.Second, srv.ReadHeaderTimeout)
	require.Equal(t, 30*time.Second, srv.ReadTimeout)
	require.Equal(t, 30*time.Second, srv.WriteTimeout)
	require.Equal(t, 120*time.Second, srv.IdleTimeout)
}

// addrOf 取随机空闲端口（避免测试间端口竞争）。
func addrOf(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

// waitReady 条件探针直至监听就绪（替代固定 Sleep：慢机上 cancel 先于
// listen 建立会让关停路径断言失真）。
func waitReady(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("listener %s not ready within 3s", addr)
}
