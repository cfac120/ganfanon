package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/gateway/internal/proxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminRouter_ReadyGateWiring 断言 admin 实际 handler 经 ReadyGate 包装且 ReadyHandler 空调用。
func TestAdminRouter_ReadyGateWiring(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	h := proxy.ReadyGate(&down, proxy.NewAdminRouter())
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}
	require.Equal(t, http.StatusOK, get("/ready").Code)
	require.Equal(t, http.StatusOK, get("/health").Code)
	down.Store(true)
	w := get("/ready")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, w.Body.String())
	require.Equal(t, http.StatusOK, get("/health").Code)
}

// TestShutdown_Order 关停六步顺序：ready 先失败 → 在途排空 → root ctx cancel → 连接关闭。
func TestShutdown_Order(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	var mu sync.Mutex
	var events []string
	record := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }

	var inflight atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		inflight.Add(1)
		record("inflight-done")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(business.Close)
	admin := httptest.NewServer(proxy.ReadyGate(&down, proxy.NewAdminRouter()))
	t.Cleanup(admin.Close)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := http.Get(business.URL + "/x")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-entered // 确保请求已在途，再触发关停
	done := make(chan error, 1)
	go func() {
		done <- drainAndClose(business.Config, admin.Config, &down, 3*time.Second,
			[]func(){rootCancel, func() { record("stats") }, func() { record("redis") },
				func() { record("tracer") }, func() { record("meter") }},
			func() { record("force-close") })
	}()
	// 等 shuttingDown 置位后再放行在途请求，确保 Shutdown 真实处于排空等待态。
	require.Eventually(t, down.Load, time.Second, time.Millisecond, "① 先置 shuttingDown")
	close(release)

	require.NoError(t, <-done)
	<-clientDone
	assert.True(t, down.Load(), "① 先置 shuttingDown")
	assert.Equal(t, int32(1), inflight.Load(), "② 在途请求完成")
	assert.Error(t, rootCtx.Err(), "③ 排空后 cancel 根 ctx")

	mu.Lock()
	defer mu.Unlock()
	idx := map[string]int{}
	for i, e := range events {
		idx[e] = i
	}
	require.Contains(t, idx, "inflight-done")
	require.Contains(t, idx, "stats")
	assert.Less(t, idx["inflight-done"], idx["stats"], "④ 连接在排空后关闭")
	assert.Less(t, idx["stats"], idx["redis"])
	assert.Less(t, idx["redis"], idx["tracer"])
	assert.Less(t, idx["tracer"], idx["meter"])
}

// TestShutdown_GraceTimeoutForcesClose 短 grace 触发强制退出分支（非零语义），
// 并断言强制断连先于依赖回收（GR101：Shutdown 超时不中断活跃连接）。
func TestShutdown_GraceTimeoutForcesClose(t *testing.T) {
	testutil.ObserverLogger(t)
	var down atomic.Bool
	var mu sync.Mutex
	var events []string
	record := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
	entered := make(chan struct{})
	block := make(chan struct{})
	business := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-block
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() { close(block); business.Close() })
	admin := httptest.NewServer(proxy.NewAdminRouter())
	t.Cleanup(admin.Close)

	_, rootCancel := context.WithCancel(context.Background())
	req, err := http.NewRequest(http.MethodGet, business.URL+"/x", nil)
	require.NoError(t, err)
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, doErr := http.DefaultClient.Do(req)
		if doErr == nil {
			_ = resp.Body.Close()
		}
	}()
	<-entered

	// 用 Config.Close（原生 http.Server.Close）而非 httptest.Server.Close：
	// 后者会等待被 block 阻塞的 handler，导致 forceClose 自锁。
	err = drainAndClose(business.Config, admin.Config, &down, 50*time.Millisecond,
		[]func(){rootCancel, func() { record("stats") }, func() { record("redis") },
			func() { record("tracer") }, func() { record("meter") }},
		func() {
			record("force-close")
			_ = business.Config.Close()
			_ = admin.Config.Close()
		})
	require.Error(t, err, "超时必须返回错误供非零退出")
	assert.Contains(t, err.Error(), "优雅关停超时")
	<-clientDone

	mu.Lock()
	defer mu.Unlock()
	idx := map[string]int{}
	for i, e := range events {
		idx[e] = i
	}
	require.Contains(t, idx, "force-close")
	require.Contains(t, idx, "stats")
	assert.Less(t, idx["force-close"], idx["stats"], "③ 超时强制 Close 必须早于 ⑤ 依赖回收")
	assert.Less(t, idx["force-close"], idx["redis"])
	assert.Less(t, idx["stats"], idx["redis"])
	assert.Less(t, idx["redis"], idx["tracer"])
	assert.Less(t, idx["tracer"], idx["meter"])
}

// TestServe_ListenerFailureRecyclesBothServers 覆盖 serve 的 errCh 分支（GR106）：
// 任一监听失败时立即关闭双 server 并回收全部已建依赖，避免对端监听 goroutine 与 OTel 泄漏。
func TestServe_ListenerFailureRecyclesBothServers(t *testing.T) {
	testutil.ObserverLogger(t)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = occupied.Close() })

	var down atomic.Bool
	var mu sync.Mutex
	var events []string
	record := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }

	addr := occupied.Addr().String()
	newServer := func() *http.Server {
		return &http.Server{Addr: addr, Handler: http.NotFoundHandler()}
	}
	business, admin := newServer(), newServer()
	rootCtx, rootCancel := context.WithCancel(context.Background())

	err = serve(business, admin, &down, time.Second,
		[]func(){rootCancel, func() { record("stats") }, func() { record("redis") },
			func() { record("tracer") }, func() { record("meter") }})
	require.Error(t, err, "监听失败必须返回 error 供非零退出")
	assert.Error(t, rootCtx.Err(), "监听失败分支须 cancel 根 ctx")

	mu.Lock()
	defer mu.Unlock()
	assert.ElementsMatch(t, []string{"stats", "redis", "tracer", "meter"}, events,
		"双 server 与全部已建依赖均被回收")
}
