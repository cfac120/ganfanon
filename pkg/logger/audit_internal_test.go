package logger

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// newObservedLogger 装一个 observer core 作为全局 logger，返回 recorded 与还原函数。
// 直接操作包级 global 而非 SetTestLogger，是为了让本文件的复位断言覆盖「装 → 观测 → 还原」全链路。
func newObservedLogger(t *testing.T) (*observer.ObservedLogs, func()) {
	t.Helper()
	core, recorded := observer.New(zapcore.DebugLevel)
	prev := global.Load()
	global.Store(&instance{l: zap.New(core)})
	return recorded, func() {
		global.Store(nil)
		if prev != nil {
			global.Store(prev)
		}
	}
}

// resetPseudoWarnOnce 复位进程级 Once，使「pepper 缺失 → WARN 一次」可被断言。
// 外部测试包（package logger_test）无法复位，故本断言只能落在同包的 internal 测试里。
func resetPseudoWarnOnce() { pseudoWarnOnce = sync.Once{} }

// resetFieldPanicWarnOnce 复位字段 panic 告警 Once。
func resetFieldPanicWarnOnce() { warnFieldPanicOnce = sync.Once{} }

// TestPseudonymize_WarnsExactlyOnce 验证回退口径的可观测面：pepper 缺失时
// Pseudonymize 回退 MaskEmail 并**恰好告警一次**（重复调用不再刷屏）。
// 无此断言时 warn-once 信号完全无覆盖，且 Once 一旦被其它用例消耗，
// 后续断言必然顺序脆弱——这是本用例必须放在 internal 包并复位 Once 的原因。
func TestPseudonymize_WarnsExactlyOnce(t *testing.T) {
	t.Setenv("AUDIT_PSEUDO_PEPPER", "")
	resetPseudoWarnOnce()
	recorded, restore := newObservedLogger(t)
	defer restore()

	for range 3 {
		assert.Equal(t, "b***@example.com", Pseudonymize("buyer@example.com"))
	}

	warns := recorded.FilterMessageSnippet("AUDIT_PSEUDO_PEPPER").All()
	require.Len(t, warns, 1, "pepper 缺失必须告警且只告警一次")
	assert.Equal(t, zapcore.WarnLevel, warns[0].Level, "回退告警应为 WARN")
}

// TestFieldPanic_WarnsOnce 验证 panic 告警同样是 once 语义（避免字段编码
// panic 在高 QPS 下刷屏），且告警本身带字段名便于定位。
func TestFieldPanic_WarnsOnce(t *testing.T) {
	resetFieldPanicWarnOnce()
	recorded, restore := newObservedLogger(t)
	defer restore()

	for range 3 {
		_ = maskFieldSafe(zap.Stringer("boom", panicStringer{}))
	}

	warns := recorded.FilterMessageSnippet("审计字段编码 panic").All()
	require.Len(t, warns, 1)
	ctxMap := warns[0].ContextMap()
	assert.Equal(t, "boom", ctxMap["field"], "告警须带字段名以便定位")

	// Once 已消耗后再触发：不 panic、不重复告警
	resetCheck := maskFieldSafe(zap.Stringer("boom", panicStringer{}))
	assert.Equal(t, "[REDACTED]", resetCheck.String)
	assert.Len(t, recorded.FilterMessageSnippet("审计字段编码 panic").All(), 1)
}

// panicStringer 的 String() 必定 panic。
type panicStringer struct{}

func (panicStringer) String() string { panic("boom") }

// TestMaskFieldSafe_ConvergesToRedacted 验证脱敏失败一律遮蔽（绝不放行原值），
// 且不影响同批次的其它字段。
func TestMaskFieldSafe_ConvergesToRedacted(t *testing.T) {
	resetFieldPanicWarnOnce()

	got := maskFieldSafe(zap.Stringer("user", panicStringer{}))
	assert.Equal(t, "[REDACTED]", got.String)
	assert.Equal(t, "user", got.Key, "key 必须保留以便定位泄漏点")
}
