package consumer

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/IBM/sarama"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errSessionBoom = errors.New("kafka: broker unavailable")

// fakeGroup 模拟 sarama.ConsumerGroup.Consume 的各类结局；scenario 为 nil 表示正常会话
// （阻塞到 ctx 取消后返回 nil）。
type fakeGroup struct {
	sarama.ConsumerGroup
	mu       sync.Mutex
	calls    int
	scenario func(call int, ctx context.Context, h sarama.ConsumerGroupHandler) error
}

func (f *fakeGroup) Consume(ctx context.Context, _ []string, h sarama.ConsumerGroupHandler) error {
	f.mu.Lock()
	f.calls++
	call, scenario := f.calls, f.scenario
	f.mu.Unlock()
	if scenario == nil {
		<-ctx.Done()
		return nil
	}
	return scenario(call, ctx, h)
}

func (f *fakeGroup) Errors() <-chan error { return nil }
func (f *fakeGroup) Close() error         { return nil }

func (f *fakeGroup) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fakeClaim 只实现 Messages（其余方法沿用内嵌接口）。
type fakeClaim struct {
	sarama.ConsumerGroupClaim
	msgs chan *sarama.ConsumerMessage
}

func (f *fakeClaim) Messages() <-chan *sarama.ConsumerMessage { return f.msgs }

func noopHandle(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error {
	return nil
}

func startLoop(ctx context.Context, g *fakeGroup, handle func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- consumeLoop(ctx, g, "payment-events", "order-svc-payment", &groupHandler{handle: handle})
	}()
	return done
}

// TestConsumeLoop_SessionErrorsBackoffInProcess — 元数据刷新 / 加入组失败不得退出进程：
// 连续失败按 1s→2s→4s（含 0~20% 抖动）退避后重入，恢复后会话照常运行；ctx 取消即返回 nil。
func TestConsumeLoop_SessionErrorsBackoffInProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		start := time.Now()
		var recoveredAtNS atomic.Int64
		g := &fakeGroup{scenario: func(call int, ctx context.Context, _ sarama.ConsumerGroupHandler) error {
			if call <= 3 {
				return errSessionBoom
			}
			recoveredAtNS.Store(int64(time.Since(start)))
			<-ctx.Done()
			return nil
		}}
		ctx, cancel := context.WithCancel(context.Background())
		done := startLoop(ctx, g, noopHandle)
		time.Sleep(time.Hour) // 假时钟推进：三次退避后第四次重入成功
		synctest.Wait()
		assert.Equal(t, 4, g.count(), "三次失败后第四次重入成功")
		recoveredAt := time.Duration(recoveredAtNS.Load())
		assert.GreaterOrEqual(t, recoveredAt, 7*time.Second, "退避 1s+2s+4s 起步")
		assert.LessOrEqual(t, recoveredAt, 9*time.Second, "含抖动的上界为 8.4s")
		cancel()
		synctest.Wait()
		assert.NoError(t, <-done)
	})
}

// TestConsumeLoop_HandlerErrorBacksOffBeforeRejoin — sarama 不回传 ConsumeClaim 的错误
// （Consume 回 nil，只打印到默认 Logger）：handler 报错结束会话后同样须退避再重建，
// 不得立即重投同一条消息。
func TestConsumeLoop_HandlerErrorBacksOffBeforeRejoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		errDB := errors.New("Error 1213: Deadlock found when trying to get lock")
		start := time.Now()
		var rejoinAtNS atomic.Int64
		g := &fakeGroup{scenario: func(call int, ctx context.Context, h sarama.ConsumerGroupHandler) error {
			if call > 1 {
				rejoinAtNS.Store(int64(time.Since(start)))
				<-ctx.Done()
				return nil
			}
			gh, ok := h.(*groupHandler)
			if !ok {
				return errors.New("handler is not *groupHandler")
			}
			claim := &fakeClaim{msgs: make(chan *sarama.ConsumerMessage, 1)}
			claim.msgs <- msgWith("payment.succeeded", `{"event_id":"ev1","order_id":"o1"}`)
			if err := gh.ConsumeClaim(&fakeSession{}, claim); err == nil {
				return errors.New("ConsumeClaim must return the handler error")
			}
			return nil
		}}
		ctx, cancel := context.WithCancel(context.Background())
		done := startLoop(ctx, g, func(context.Context, sarama.ConsumerGroupSession, *sarama.ConsumerMessage) error {
			return errDB
		})
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.Equal(t, 2, g.count(), "handler 错误后重建会话一次")
		rejoinAt := time.Duration(rejoinAtNS.Load())
		assert.GreaterOrEqual(t, rejoinAt, time.Second, "重建会话前须退避")
		assert.LessOrEqual(t, rejoinAt, 2*time.Second)
		cancel()
		synctest.Wait()
		assert.NoError(t, <-done)
	})
}

// TestConsumeLoop_CleanSessionResetsBackoff — 会话正常结束（rebalance）不退避、立即重入，
// 且连续失败计数清零：其后的失败重新从 1s 起（未清零则为 2s，总耗时 ≥3s）。
func TestConsumeLoop_CleanSessionResetsBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		start := time.Now()
		var mu sync.Mutex
		var callAt []time.Duration
		g := &fakeGroup{scenario: func(call int, ctx context.Context, _ sarama.ConsumerGroupHandler) error {
			mu.Lock()
			callAt = append(callAt, time.Since(start))
			mu.Unlock()
			switch call {
			case 1, 3:
				return errSessionBoom
			case 2:
				return nil
			default:
				<-ctx.Done()
				return nil
			}
		}}
		ctx, cancel := context.WithCancel(context.Background())
		done := startLoop(ctx, g, noopHandle)
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.Equal(t, 4, g.count())
		mu.Lock()
		at := append([]time.Duration(nil), callAt...)
		mu.Unlock()
		require.Len(t, at, 4)
		assert.Equal(t, time.Duration(0), at[0])
		assert.GreaterOrEqual(t, at[1], time.Second, "首次失败退避 1s 起")
		assert.Equal(t, at[1], at[2], "正常会话结束立即重入，不退避")
		assert.GreaterOrEqual(t, at[3], 2*time.Second)
		assert.LessOrEqual(t, at[3], 3*time.Second, "计数已清零：第二次失败仍只退避 1s（含抖动 ≤2.4s）")
		cancel()
		synctest.Wait()
		assert.NoError(t, <-done)
	})
}

// TestConsumeLoop_ClosedGroupReturns — 消费组已关闭（关停路径）直接返回 nil，不退避不重入。
func TestConsumeLoop_ClosedGroupReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		g := &fakeGroup{scenario: func(int, context.Context, sarama.ConsumerGroupHandler) error {
			return sarama.ErrClosedConsumerGroup
		}}
		start := time.Now()
		err := consumeLoop(context.Background(), g, "payment-events", "order-svc-payment", &groupHandler{handle: noopHandle})
		assert.NoError(t, err)
		assert.Equal(t, 1, g.count())
		assert.Zero(t, time.Since(start))
	})
}

// TestConsumeLoop_CancelDuringBackoff — 退避等待期间 ctx 取消须立即返回，不再重入。
func TestConsumeLoop_CancelDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.BubbleSafeLogger(t)
		g := &fakeGroup{scenario: func(int, context.Context, sarama.ConsumerGroupHandler) error {
			return errSessionBoom
		}}
		ctx, cancel := context.WithCancel(context.Background())
		done := startLoop(ctx, g, noopHandle)
		synctest.Wait() // 首次失败后阻塞在退避定时器上
		assert.Equal(t, 1, g.count())
		cancel()
		synctest.Wait()
		assert.NoError(t, <-done)
		assert.Equal(t, 1, g.count(), "取消后不得再重入")
	})
}

// TestConsumeLoop_SessionFailureLogged — 会话失败须落 WARN（带 group / topic / 原始 error），
// 不得只留在 sarama 的 stderr 默认 Logger；退避期间不重复记录。
func TestConsumeLoop_SessionFailureLogged(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	g := &fakeGroup{scenario: func(int, context.Context, sarama.ConsumerGroupHandler) error {
		return errSessionBoom
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startLoop(ctx, g, noopHandle)
	require.Eventually(t, func() bool {
		return len(obs.FilterMessage("consumer: session failed, retrying").All()) > 0
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	entries := obs.FilterMessage("consumer: session failed, retrying").All()
	require.Len(t, entries, 1)
	assert.Equal(t, "order-svc-payment", entries[0].ContextMap()["group"])
	assert.Equal(t, "payment-events", entries[0].ContextMap()["topic"])
	assert.Equal(t, int64(1), entries[0].ContextMap()["failures"])
	assert.Equal(t, errSessionBoom.Error(), entries[0].ContextMap()["error"])
}
