package testutil

import (
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
)

// TestRestoreLoggerNilPath 锁双路径之 nil 分支：prev 为 nil 必须走 Reset——
// SetTestLogger(nil) 会 panic，两条路径不可合并。
func TestRestoreLoggerNilPath(t *testing.T) {
	prev := logger.Current()
	logger.SetTestLogger(zap.NewNop())
	t.Cleanup(func() {
		if prev == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prev)
	})

	restoreLogger(nil)()
	assert.Nil(t, logger.Current(), "nil 前值必须复位为未初始化态")
	assert.NotNil(t, logger.L(), "Reset 后 Current() 为 nil，但 L() 回退为非 nil no-op（不再 panic）")
}

// TestRestoreLoggerNonNilPath 锁非 nil 分支：原实例被 SetTestLogger 原样装回。
func TestRestoreLoggerNonNilPath(t *testing.T) {
	prev := logger.Current()
	marker := zap.NewNop()
	t.Cleanup(func() {
		if prev == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prev)
	})

	restoreLogger(marker)()
	assert.Same(t, marker, logger.Current(), "非 nil 前值应恢复同一实例而非 Reset")
}
