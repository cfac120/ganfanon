package grpcx

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
)

// setInternalLogger 初始化落盘 logger。熔断器的状态转换路径（transitionToOpenLocked /
// transitionToClosedLocked / reset）都会调 logger.L()，未初始化即 panic。
// 不能复用外部测试包（grpcx_test）的 setFileLogger——两者分属不同包。
func setInternalLogger(t *testing.T) {
	t.Helper()
	logger.Reset()
	dir := t.TempDir()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(dir))
	t.Cleanup(func() {
		cleanup()
		logger.Reset()
	})
}

// TestCircuitBreaker_Reset 验证 reset 强制恢复 Closed + failCount 归零：
// Open 下调 reset 后 Allow 立即返回 true，且需重新累积阈值才再次 Open。
//
// 本用例必须位于同包 internal test（外部测试包 grpcx_test 无法调用非导出的
// reset）——这也是把 reset 保持非导出的理由：状态机的「人工干预」分支只能在
// 包内被测试，服务侧无法绕过它手工清零熔断计数。
func TestCircuitBreaker_Reset(t *testing.T) {
	setInternalLogger(t)
	cb := NewCircuitBreaker("test", 3, 100*time.Millisecond)
	for range 3 {
		assert.True(t, cb.Allow(t.Context()))
		cb.RecordFailure(t.Context())
	}
	assert.False(t, cb.Allow(t.Context()), "reset 前应处于 Open")
	cb.reset()
	// 立即恢复 Closed。
	assert.True(t, cb.Allow(t.Context()), "reset 后应恢复 Closed")

	// 行为验证：failCount 已归零，需重新累积 3 次失败才再次 Open。
	for range 2 {
		assert.True(t, cb.Allow(t.Context()))
		cb.RecordFailure(t.Context())
	}
	assert.True(t, cb.Allow(t.Context()), "reset 后第 2 次失败应仍放行")
	cb.RecordFailure(t.Context()) // failCount=3 → Open
	assert.False(t, cb.Allow(t.Context()), "reset 后第 3 次失败应触发 Open")
}
