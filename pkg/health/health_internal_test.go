package health

import (
	"context"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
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

// TestCheckWithRecover_PanicEmitsWarn 验证「WARN 是 checker panic 的唯一留痕」：
// 断言 panic 收敛时日志确实落盘、字段带依赖名。经 logger.SetTestLogger 注入 observer core
// （替代此前 warnLogger 包级 seam），cleanup 恢复前值。
func TestCheckWithRecover_PanicEmitsWarn(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	prev := logger.Current()
	logger.SetTestLogger(zap.New(core))
	t.Cleanup(func() {
		if prev == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prev)
	})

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

// TestCheckWithRecover_WarnSourcePanic 验证 H4 内层 recover：WARN 取源自身 panic
// （如 logger 未初始化时 LFromContext 按 L13 panic）不得逃逸出 checkWithRecover，
// 外层仍返回原 checker panic 对应的检查失败；经 warnFromContext 包级变量注入验证
// H4 的可替换取源。
func TestCheckWithRecover_WarnSourcePanic(t *testing.T) {
	prev := warnFromContext
	warnFromContext = func(context.Context) *zap.Logger { panic("warn source exploded") }
	t.Cleanup(func() { warnFromContext = prev })

	name, err := checkWithRecover(context.Background(), internalPanicChecker{})
	require.Error(t, err)
	assert.Equal(t, "mysql", name)
	assert.Contains(t, err.Error(), "mysql: panic: checker exploded")
}
