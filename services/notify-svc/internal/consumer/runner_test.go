package consumer

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/pkg/outbox"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

// TestNewGroupConfig — GC44 / OB10：V4_2_0_0、手动 commit、earliest。
func TestNewGroupConfig(t *testing.T) {
	cfg := newGroupConfig()
	require.Equal(t, sarama.V4_2_0_0, cfg.Version)
	require.False(t, cfg.Consumer.Offsets.AutoCommit.Enable, "必须手动 commit")
	require.Equal(t, sarama.OffsetOldest, cfg.Consumer.Offsets.Initial)
}

// fakeConsumerGroup 是 sarama.ConsumerGroup 的替身：Consume 按脚本逐次返回（脚本用尽后重复末项），
// 记录调用次数；不连 broker。
type fakeConsumerGroup struct {
	mu     sync.Mutex
	script []error
	calls  int
	closed bool
}

func (f *fakeConsumerGroup) Consume(context.Context, []string, sarama.ConsumerGroupHandler) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.script) == 0 {
		return nil
	}
	return f.script[min(f.calls-1, len(f.script)-1)]
}
func (f *fakeConsumerGroup) Errors() <-chan error { return nil }
func (f *fakeConsumerGroup) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
func (f *fakeConsumerGroup) Pause(map[string][]int32)  {}
func (f *fakeConsumerGroup) Resume(map[string][]int32) {}
func (f *fakeConsumerGroup) PauseAll()                 {}
func (f *fakeConsumerGroup) ResumeAll()                {}

func (f *fakeConsumerGroup) callsOf() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }
func (f *fakeConsumerGroup) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

type noopHandler struct{}

func (noopHandler) HandleEvent(context.Context, service.Event) (bool, error) { return false, nil }

// sleepRecorder 记录 Runner 的每次退避等待时长（会话循环跑在别的 goroutine）。
type sleepRecorder struct {
	mu     sync.Mutex
	sleeps []time.Duration
}

func (s *sleepRecorder) record(_ context.Context, d time.Duration) bool {
	s.mu.Lock()
	s.sleeps = append(s.sleeps, d)
	s.mu.Unlock()
	return true
}

func (s *sleepRecorder) all() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.sleeps...)
}

func (s *sleepRecorder) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sleeps)
}

// singleSpec 是测试用单组规格（GroupSpecs 返回五组：五个会话循环共用一个假消费组会让脚本错乱）。
var singleSpec = []GroupSpec{{Group: GroupOrder, Topic: "t-order"}}

// scriptedRunner 用假消费组装配单组 Runner：Consume 按脚本返回，退避等待只记录、不真实计时。
func scriptedRunner(t *testing.T, script []error) (*Runner, *fakeConsumerGroup, *sleepRecorder) {
	t.Helper()
	fg := &fakeConsumerGroup{script: script}
	proc := NewProcessor(nil, noopHandler{}, outbox.NewConsumerMetrics(prometheus.NewRegistry()))
	r, err := NewRunner([]string{"127.0.0.1:9092"}, singleSpec, proc)
	require.NoError(t, err)
	r.newGroup = func([]string, string, *sarama.Config) (sarama.ConsumerGroup, error) { return fg, nil }
	rec := &sleepRecorder{}
	r.sleep = rec.record
	return r, fg, rec
}

// waitLoopExit 等全部会话循环退出（脚本走到 ErrClosedConsumerGroup 即返回）。
func waitLoopExit(t *testing.T, r *Runner) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("会话循环未退出")
	}
}

// TestRunner_ReentersWithBackoffAfterSessionError — 会话出错（Mongo 故障下 ConsumeClaim 返回 error）
// 不得立即重入：按 1s→30s 指数退避后再入；会话正常结束（再均衡）后退避重置、且不等待；
// ErrClosedConsumerGroup 直接退出。
func TestRunner_ReentersWithBackoffAfterSessionError(t *testing.T) {
	testutil.ObserverLogger(t)
	r, fg, rec := scriptedRunner(t, []error{errBoom, errBoom, nil, errBoom, sarama.ErrClosedConsumerGroup})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, r.Start(ctx))
	waitLoopExit(t, r)
	cancel()
	r.Stop()

	require.Equal(t, []time.Duration{time.Second, 2 * time.Second, time.Second}, rec.all(),
		"出错后 1s→2s 退避；会话正常结束后重置为 1s；正常结束本身不等待")
	require.Equal(t, 5, fg.callsOf(), "每次退避后恰重入一次")
	require.True(t, fg.isClosed(), "Stop 关闭消费组")
}

// TestRunner_BackoffCapsAtMax — 连续出错的退避 1s→2s→…→16s→30s，封顶 30s。
func TestRunner_BackoffCapsAtMax(t *testing.T) {
	testutil.ObserverLogger(t)
	r, fg, rec := scriptedRunner(t, []error{
		errBoom, errBoom, errBoom, errBoom, errBoom, errBoom, errBoom, sarama.ErrClosedConsumerGroup,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, r.Start(ctx))
	waitLoopExit(t, r)
	cancel()
	r.Stop()

	require.Equal(t, []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second,
	}, rec.all())
	require.Equal(t, 8, fg.callsOf())
}

// TestRunner_NoWaitOnNormalEnd — 会话正常结束立即重入，不退避。
func TestRunner_NoWaitOnNormalEnd(t *testing.T) {
	testutil.ObserverLogger(t)
	r, fg, rec := scriptedRunner(t, []error{nil, nil, nil, sarama.ErrClosedConsumerGroup})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, r.Start(ctx))
	waitLoopExit(t, r)
	cancel()
	r.Stop()

	require.Empty(t, rec.all(), "正常结束不等待")
	require.Equal(t, 4, fg.callsOf())
}

// TestRunner_StopsReenteringWhenCtxDone — 关停：退避等待随 ctx 结束而中断，之后不再重入
// （不被最长 30s 的退避睡眠拖住）。
func TestRunner_StopsReenteringWhenCtxDone(t *testing.T) {
	testutil.ObserverLogger(t)
	// 每次会话都出错；退避等待处停住直到 ctx 结束（模拟长睡眠被关停打断），等待被中断后循环须退出。
	fg := &fakeConsumerGroup{script: []error{errBoom}}
	proc := NewProcessor(nil, noopHandler{}, outbox.NewConsumerMetrics(prometheus.NewRegistry()))
	r, err := NewRunner([]string{"127.0.0.1:9092"}, singleSpec, proc)
	require.NoError(t, err)
	r.newGroup = func([]string, string, *sarama.Config) (sarama.ConsumerGroup, error) { return fg, nil }
	rec := &sleepRecorder{}
	r.sleep = func(ctx context.Context, d time.Duration) bool { rec.record(ctx, d); <-ctx.Done(); return false }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, r.Start(ctx))
	require.Eventually(t, func() bool { return rec.count() == 1 }, 5*time.Second, time.Millisecond,
		"第一次出错后进入一次退避等待")
	cancel()
	r.Stop()

	require.Equal(t, 1, fg.callsOf(), "ctx 结束后不得再重入")
	require.Equal(t, 1, rec.count())
	require.True(t, fg.isClosed())
}

// TestSleepCtx — 真实计时等待：到点返回 true；ctx 先结束立即返回 false（不被长睡眠拖住）。
func TestSleepCtx(t *testing.T) {
	require.True(t, sleepCtx(context.Background(), time.Millisecond))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	require.False(t, sleepCtx(ctx, time.Hour))
	require.Less(t, time.Since(start), time.Second, "ctx 已结束时不得真等 1h")
}
