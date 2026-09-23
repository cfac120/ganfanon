package health

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// internalPanicChecker 恒 panic，供 WARN 留痕断言使用（panic 值与依赖名均可断言）。
type internalPanicChecker struct{}

func (internalPanicChecker) Name() string                { return "mysql" }
func (internalPanicChecker) Check(context.Context) error { panic("checker exploded") }

// TestWarnSafely_LoggerUninitializedIsContained 回归 C102 / C105：取 logger 时 panic
// （pkg/logger 未初始化）必须被二次 recover 收敛，不得逸出拖垮检查协程。此前该分支
// 只有注释说明、无任何用例覆盖（GR106）。
func TestWarnSafely_LoggerUninitializedIsContained(t *testing.T) {
	orig := warnLogger
	t.Cleanup(func() { warnLogger = orig })
	warnLogger = func(context.Context) *zap.Logger { panic("pkg/logger: not initialized") }

	assert.NotPanics(t, func() { warnSafely(context.Background(), "health: checker panicked") })
}

// TestCheckWithRecover_PanicEmitsWarn 回归「WARN 是 checker panic 的唯一留痕」（GR106）：
// 此前 panic 收敛路径只断言 503 / NOT_SERVING，日志是否真的落盘、字段是否带依赖名均无覆盖。
// 经 warnLogger 注入 observer core，避免依赖全局 logger 的落盘位置。
func TestCheckWithRecover_PanicEmitsWarn(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	orig := warnLogger
	t.Cleanup(func() { warnLogger = orig })
	warnLogger = func(context.Context) *zap.Logger { return zap.New(core) }

	name, err := checkWithRecover(context.Background(), internalPanicChecker{})
	require.Error(t, err)
	assert.Equal(t, "mysql", name)
	assert.Contains(t, err.Error(), "mysql: panic: checker exploded")

	entries := logs.All()
	require.Len(t, entries, 1)
	assert.Equal(t, zapcore.WarnLevel, entries[0].Level)
	assert.Equal(t, "health: checker panicked", entries[0].Message)
	fields := entries[0].ContextMap()
	assert.Equal(t, "mysql", fields["dependency"])
	panicField, _ := fields["panic"].(string)
	assert.Contains(t, panicField, "checker exploded")
}
