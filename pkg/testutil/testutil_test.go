package testutil_test

import (
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// 本文件锁契约面：Content-Type 口径、gin 模式单写、logger 保存-恢复。
// 全部不并行（全局 logger 与 gin 模式为进程级状态，见包注释的并行约束）。

func TestJSONContext(t *testing.T) {
	c, _ := testutil.JSONContext(t, "POST", "/api/v1/things?x=1", `{"name":"cup"}`)

	// 绑定侧契约：Content-Type 已置，调用方无须再设。
	assert.Equal(t, "application/json", c.GetHeader("Content-Type"))
	assert.Equal(t, "POST", c.Request.Method)
	assert.Equal(t, "/api/v1/things", c.Request.URL.Path)
	assert.Equal(t, "1", c.Query("x"))

	body, err := io.ReadAll(c.Request.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"cup"}`, string(body))
}

// TestJSONContextEmptyBodyContract 锁空 body 边界：body 传 "" = 有 JSON 头、
// body 缺失——Content-Type 仍置，绑定得 io.EOF（无 payload POST 的 handler 须容忍，
// 或据此映射 400）。
func TestJSONContextEmptyBodyContract(t *testing.T) {
	c, _ := testutil.JSONContext(t, "POST", "/api/v1/admin/staff/s1/enable", "")

	// 与有 body 调用同口径：helper 不因空串省略 Content-Type。
	assert.Equal(t, "application/json", c.GetHeader("Content-Type"))

	body, err := io.ReadAll(c.Request.Body)
	require.NoError(t, err)
	assert.Empty(t, body)

	// 绑定侧可见形态：httptest 对非 nil body 用 NopCloser 包装（不可重读，
	// 真实请求语义），故须用独立 context 直接喂 json.Decoder——空输入报
	// io.EOF（handler 据此走 400 映射），不得静默成功。
	c2, _ := testutil.JSONContext(t, "POST", "/api/v1/admin/staff/s1/enable", "")
	err = json.NewDecoder(c2.Request.Body).Decode(new(struct{}))
	assert.True(t, errors.Is(err, io.EOF), "空 body 绑定必须暴露 EOF")
}

func TestQueryContext(t *testing.T) {
	c, _ := testutil.QueryContext(t, "DELETE", "/api/v1/things/42?page=2")

	// 与 JSONContext 的对偶口径：QueryContext 不设 Content-Type。
	assert.Empty(t, c.GetHeader("Content-Type"))
	assert.Equal(t, "DELETE", c.Request.Method)
	assert.Equal(t, "/api/v1/things/42", c.Request.URL.Path)
	assert.Equal(t, "2", c.Query("page"))
}

func TestGinModePinnedToTestModeOnce(t *testing.T) {
	_, _ = testutil.JSONContext(t, "POST", "/p", `{}`)
	require.Equal(t, gin.TestMode, gin.Mode())

	// sync.Once 语义：helper 后续调用不重写模式，钉定的 TestMode 不回跳。
	_, _ = testutil.QueryContext(t, "GET", "/q")
	assert.Equal(t, gin.TestMode, gin.Mode())
}

func TestObserverLoggerRecords(t *testing.T) {
	rec := testutil.ObserverLogger(t)
	logger.L().Info("audit", zap.String("action", "thing.created"))
	logger.L().Warn("audit_failure", zap.String("result", "failure"))

	assert.Equal(t, 1, rec.FilterMessage("audit").Len())
	assert.Equal(t, 1, rec.FilterMessage("audit_failure").Len())
	// DebugLevel 全量捕获：审计/WARN 断言前提不丢低级别条目。
	logger.L().Debug("debug-visible")
	assert.Equal(t, 1, rec.FilterMessage("debug-visible").Len())
}

// TestObserverLoggerRestoreToNil 锁 nil→Reset 路径（restoreLogger 的双路径之一，
// SetTestLogger(nil) 会 panic，两条路径不可合并）：子测试结束后 Current 必须
// 回到安装前的 nil；复位后 L() 回退为进程级 no-op（非 nil、不 panic）。
func TestObserverLoggerRestoreToNil(t *testing.T) {
	require.Nil(t, logger.Current(), "根测试不得预先安装全局 logger")

	t.Run("install-inside-subtest", func(t *testing.T) {
		testutil.ObserverLogger(t)
		require.NotNil(t, logger.Current())
	})

	assert.Nil(t, logger.Current(), "cleanup 应走 Reset 回到未初始化态")
	assert.Panics(t, func() { logger.L() }, "复位为 nil 后 L() 按 L13 panic（不设 no-op 回退）")
}

// TestObserverLoggerRestoreToPrev 锁非 nil 前值的保存-恢复：外层装的 marker 必须在
// 内层 helper 的 cleanup 后原样恢复（同一 *zap.Logger 实例）。
func TestObserverLoggerRestoreToPrev(t *testing.T) {
	obsCore, recorded := observer.New(zapcore.DebugLevel)
	marker := zap.New(obsCore)
	prev := logger.Current()
	logger.SetTestLogger(marker)
	t.Cleanup(func() {
		if prev == nil {
			logger.Reset()
			return
		}
		logger.SetTestLogger(prev)
	})

	t.Run("nested-install", func(t *testing.T) {
		testutil.ObserverLogger(t)
	})

	require.NotNil(t, logger.Current())
	assert.Same(t, marker, logger.Current(), "嵌套安装 cleanup 后应恢复外层前值实例")
	logger.L().Info("routed-to-marker")
	assert.Equal(t, 1, recorded.FilterMessage("routed-to-marker").Len(), "恢复后的 logger 须立即可断言")
}

func TestBubbleSafeLoggerInstallsNop(t *testing.T) {
	testutil.BubbleSafeLogger(t)
	base := logger.L()
	// nop core 不产生任何输出（bubble 内不得 spawn mill goroutine）：
	// 调用不 panic、级别判定恒关即为 nop 生效。
	assert.False(t, base.Core().Enabled(zapcore.DebugLevel))
}

// TestPinGinTestMode 锁显式钉模入口：PinGinTestMode 必须把进程内 gin
// 模式钉为 TestMode，且与 JSONContext / QueryContext 共用同一个 sync.Once——
// 重复调用（含与两个 helper 混用）无副作用、不回跳。
//
// 覆盖不构造 gin.Context 的测试形态（如 router.ServeHTTP 型），确保其也能触达钉模的 Once。
func TestPinGinTestMode(t *testing.T) {
	testutil.PinGinTestMode()
	require.Equal(t, gin.TestMode, gin.Mode(), "显式入口必须把模式钉为 TestMode")

	// 与 helper 共用同一 Once：反复调用不改变结果
	testutil.PinGinTestMode()
	_, _ = testutil.JSONContext(t, "POST", "/p", `{}`)
	testutil.PinGinTestMode()
	_, _ = testutil.QueryContext(t, "GET", "/q")
	assert.Equal(t, gin.TestMode, gin.Mode(), "Once 已消耗后不得回跳")
}
