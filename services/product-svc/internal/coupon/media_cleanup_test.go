package coupon

import (
	"context"
	"errors"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/require"
)

// fakeReaper 任务 C 的媒体清理端口桩（PR5 / §9.2 该行）。
type fakeReaper struct {
	calls   int
	cleaned int
	err     error
}

func (f *fakeReaper) CleanupExpiredMedia(ctx context.Context) (int, error) {
	f.calls++
	return f.cleaned, f.err
}

// TestRunMediaCleanup_InvokesReaper 锁任务 C 每轮调用清理端口，并透传清理行数。
func TestRunMediaCleanup_InvokesReaper(t *testing.T) {
	testutil.ObserverLogger(t)
	c := NewCron(nil, nil, &fakeReaper{cleaned: 3}, mustLoc(t))

	c.runMediaCleanup(t.Context())

	require.Equal(t, 1, c.reaper.(*fakeReaper).calls)
}

// TestRunMediaCleanup_NilReaperSkipped 锁 reaper 未注入（单元测试只覆盖任务 A / B）时跳过，不 panic。
func TestRunMediaCleanup_NilReaperSkipped(t *testing.T) {
	testutil.ObserverLogger(t)
	c := NewCron(nil, nil, nil, mustLoc(t))

	require.NotPanics(t, func() { c.runMediaCleanup(t.Context()) })
}

// TestRunMediaCleanup_ErrorNotPropagated 锁公开桶失败口径：清理失败仅记 WARN、
// **不阻断任务 A / B 与本循环**（GC29 / PR2 同口径：公开桶孤儿对象无泄露风险）。
func TestRunMediaCleanup_ErrorNotPropagated(t *testing.T) {
	testutil.ObserverLogger(t)
	reaper := &fakeReaper{err: errors.New("s3: connection refused")}
	c := NewCron(nil, nil, reaper, mustLoc(t))

	require.NotPanics(t, func() { c.runMediaCleanup(t.Context()) })
	require.Equal(t, 1, reaper.calls, "失败后下一 tick 仍会重试（认领 5min 超时或清空认领）")
}

// TestRunMediaCleanup_CancelledContextSkipped 锁 GC28 ⑤：上下文已取消 / 非 leader 时不执行副作用。
func TestRunMediaCleanup_CancelledContextSkipped(t *testing.T) {
	testutil.ObserverLogger(t)
	reaper := &fakeReaper{}
	c := NewCron(nil, nil, reaper, mustLoc(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	c.runMediaCleanup(ctx)

	require.Zero(t, reaper.calls, "canRun 门控：取消后不得执行清理")
}
