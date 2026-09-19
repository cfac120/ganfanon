package logger_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// TestNew_OptionsPattern verifies New returns a valid logger via functional options.
func TestNew_OptionsPattern(t *testing.T) {
	logger.Reset()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	s := logger.S()
	assert.NotNil(t, l)
	assert.NotNil(t, s)
}

// TestMustNew_Panic verifies MustNew panics on invalid options.
func TestMustNew_Panic(t *testing.T) {
	logger.Reset()
	assert.NotPanics(t, func() { logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir())) })
	assert.Panics(t, func() { logger.MustNew(logger.WithMode("invalid")) })
}

// TestNew_InvalidMode verifies New returns an error for an invalid mode string.
func TestNew_InvalidMode(t *testing.T) {
	logger.Reset()
	_, err := logger.New(logger.WithMode("invalid"))

	assert.Error(t, err)
}

// TestNew_DefaultOptions verifies New works with no options (all defaults).
func TestNew_DefaultOptions(t *testing.T) {
	logger.Reset()
	cleanup, err := logger.New()
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	s := logger.S()
	assert.NotNil(t, l)
	assert.NotNil(t, s)
}

// TestFromContext_WithValidSpan verifies trace_id and span_id are injected when a span is present.
func TestFromContext_WithValidSpan(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(tmpdir))
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	traceID, err := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("0102030405060708")
	require.NoError(t, err)
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	l := logger.LFromContext(ctx)
	require.NotNil(t, l)
	l.Info("log_with_spanctx")
	_ = l.Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		func() {
			f, err := os.Open(filepath.Join(tmpdir, entry.Name()))
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				m := make(map[string]any)
				require.NoError(t, json.Unmarshal(scanner.Bytes(), &m), "line: %s", scanner.Text())
				assert.NotEmpty(t, m["trace_id"], "每条日志应包含 trace_id 字段")
				assert.NotEmpty(t, m["span_id"], "每条日志应包含 span_id 字段")
			}
			assert.NoError(t, scanner.Err())
		}()
	}
}

// TestFromContext_NoSpan verifies log output still works when context has no span.
func TestFromContext_NoSpan(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(tmpdir))
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	l := logger.LFromContext(context.Background())
	require.NotNil(t, l) // logger不为nil就意味着LFromContext()没有panic
	l.Info("log_with_nospanctx")
	_ = l.Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	assert.NotEmpty(t, entries) //意味着可以正常写日志
}

// TestFromContext_NilContext verifies graceful degradation when ctx is nil.
func TestFromContext_NilContext(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(tmpdir))
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	var ctx context.Context = nil
	l := logger.LFromContext(ctx) // nil context — 需要优雅降级
	require.NotNil(t, l)          // logger不为nil就意味着LFromContext()没有panic
	l.Info("log_with_nilctx")
	_ = l.Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	assert.NotEmpty(t, entries) //意味着可以正常写日志
}

// TestNew_PanicsBeforeInit verifies L() and S() panic before initialization.
func TestNew_PanicsBeforeInit(t *testing.T) {
	logger.Reset()
	assert.Panics(t, func() { logger.L() })
	assert.Panics(t, func() { logger.S() })
}

// TestNew_FileOutput verifies log entries are written as valid JSON to file.
func TestNew_FileOutput(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()

	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(tmpdir))
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Info("log_to_file")
	_ = logger.L().Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		func() {
			f, err := os.Open(filepath.Join(tmpdir, entry.Name()))
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				line := scanner.Text()
				assert.True(t, json.Valid([]byte(line)), "每行应是合法JSON: %s", line)
			}
			assert.NoError(t, scanner.Err())
		}()
	}
}

// TestNew_ServiceName verifies the service field is set in every log entry.
func TestNew_ServiceName(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()

	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(tmpdir),
		logger.WithServiceName("level-test"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Info("log_to_file")
	_ = logger.L().Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		func() {
			f, err := os.Open(filepath.Join(tmpdir, entry.Name()))
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				m := make(map[string]any)
				require.NoError(t, json.Unmarshal(scanner.Bytes(), &m), "line: %s", scanner.Text())
				assert.Equal(t, "level-test", m["service"], "每条日志应包含 service 字段")
			}
			assert.NoError(t, scanner.Err())
		}()
	}
}

// TestNew_LevelControl verifies log level filtering and default level behavior.
func TestNew_LevelControl(t *testing.T) {
	t.Run("With valid Level error ", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		cleanup, err := logger.New(
			logger.WithMode("development"),
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
			logger.WithLevel("error"),
		)
		require.NoError(t, err)

		l := logger.L()
		l.Debug("debug should not appear")
		l.Error("error should appear")
		_ = l.Sync()

		entries, err := os.ReadDir(tmpdir)
		require.NoError(t, err)
		require.NotEmpty(t, entries)
		content, err := os.ReadFile(filepath.Join(tmpdir, entries[0].Name()))
		require.NoError(t, err)
		lines := bytes.Split(bytes.TrimSpace(content), []byte("\n"))
		for _, line := range lines {
			var m map[string]any
			require.NoError(t, json.Unmarshal(line, &m), "line: %s", line)
			assert.NotEqual(t, "debug should not appear", m["msg"])
		}
		assert.Contains(t, string(content), "error should appear")
		cleanup()
	})

	t.Run("With no Level, default to info", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		cleanup, err := logger.New(
			logger.WithMode("development"),
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
		)
		require.NoError(t, err)

		l := logger.L()
		l.Debug("debug should not appear")
		l.Info("info should appear")
		_ = l.Sync()

		entries, err := os.ReadDir(tmpdir)
		require.NoError(t, err)
		require.NotEmpty(t, entries)
		content, err := os.ReadFile(filepath.Join(tmpdir, entries[0].Name()))
		require.NoError(t, err)
		lines := bytes.Split(bytes.TrimSpace(content), []byte("\n"))
		for _, line := range lines {
			var m map[string]any
			require.NoError(t, json.Unmarshal(line, &m), "line: %s", line)
			assert.NotEqual(t, "debug should not appear", m["msg"])
		}
		assert.Contains(t, string(content), "info should appear")
		cleanup()
	})

	t.Run("With invalid level ", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		_, err := logger.New(
			logger.WithMode("development"),
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
			logger.WithLevel("nonsense"),
		)
		assert.Error(t, err)
	})

}

// captureStderr 临时把 os.Stderr 重定向到 pipe，返回 restore 与 read 两个函数：
// 封装 3 处重复样板，并保证 r/w 两端都能被 Close（避免测试 fd 泄漏）。
// 调用方必须在 read() 前手动 restore()，否则尚未刷新的写入会丢失。
func captureStderr(t *testing.T) (restore func(), read func() string) {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	origStderr := os.Stderr
	os.Stderr = w
	t.Cleanup(func() {
		os.Stderr = origStderr
		_ = r.Close()
	})
	restore = func() {
		_ = w.Close()
		os.Stderr = origStderr
	}
	read = func() string {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		return strings.TrimSpace(buf.String())
	}
	return restore, read
}

// TestNew_DevMode_DualOutput verifies development mode writes to both file and stderr console.
func TestNew_DevMode_DualOutput(t *testing.T) {
	logger.Reset()
	restore, read := captureStderr(t)
	tmpdir := t.TempDir()

	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(tmpdir),
		logger.WithServiceName("level-test"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("dual_output_test")
	_ = logger.L().Sync()
	restore()

	stderrOut := read()
	assert.Contains(t, stderrOut, "dual_output_test")
	assert.False(t, strings.HasPrefix(stderrOut, "{")) // console 格式不是 JSON
}

// TestNew_ProdMode_WritesStdout verifies production 落点：JSON 单流 stdout、不写 stderr、不落文件。
func TestNew_ProdMode_WritesStdout(t *testing.T) {
	logger.Reset()
	restoreErr, readErr := captureStderr(t)
	restoreOut, readOut := captureStdout(t)

	cleanup, err := logger.New(
		logger.WithMode("production"),
		logger.WithServiceName("stdout-svc"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("prod_stdout_test")
	_ = logger.L().Sync()
	restoreErr()
	restoreOut()

	assert.Empty(t, readErr(), "production 不得写 stderr")
	out := readOut()
	assert.Contains(t, out, "prod_stdout_test")
	assert.Contains(t, out, `"service":"stdout-svc"`)
	nonEmpty := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmpty++
		}
	}
	assert.Equal(t, 1, nonEmpty, "一次日志一行 JSON（单条日志只落一行）")
}

// TestNew_Cleanup verifies the cleanup function is safe to call multiple times.
func TestNew_Cleanup(t *testing.T) {
	logger.Reset()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	require.NoError(t, err)
	defer cleanup()

	assert.NotPanics(t, func() { cleanup() })
	assert.NotPanics(t, func() { cleanup() })
	assert.NotPanics(t, func() { cleanup() })
}

// TestNewFromEnv_ValidEnv verifies NewFromEnv reads and applies all env vars correctly.
func TestNewFromEnv_ValidEnv(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_MODE", "development")
	t.Setenv("LOG_LEVEL", "warn")
	t.Setenv("LOG_DIR", dir)
	t.Setenv("SERVICE_NAME", "env-svc")

	cleanup, err := logger.NewFromEnv()
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Warn("from_env")
	_ = l.Sync()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	// 只扫业务日志文件（审计文件在无 Audit 调用时不会产生）
	var found bool
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), "_log.json") {
			continue
		}
		found = true
		func() {
			f, err := os.Open(filepath.Join(dir, entry.Name()))
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				m := make(map[string]any)
				require.NoError(t, json.Unmarshal(scanner.Bytes(), &m), "line: %s", scanner.Text())
				assert.Equal(t, "env-svc", m["service"], "每条日志应包含 service 字段")
			}
			assert.NoError(t, scanner.Err())
		}()
	}
	assert.True(t, found, "应产生业务日志文件")
}

// TestNewFromEnv_NoEnv verifies NewFromEnv falls back to the GC43 documented defaults
// when optional env vars are unset：LOG_MODE=production（→ stdout 单流）、LOG_LEVEL=info。
func TestNewFromEnv_NoEnv(t *testing.T) {
	logger.Reset()
	restoreOut, readOut := captureStdout(t)
	t.Setenv("SERVICE_NAME", "env-svc") // SERVICE_NAME为必须设置项(否则报错),不设默认值,没有意义
	// t.Setenv 不能直接 unset；用空串等价（logger 将空串视为未设置）
	t.Setenv("LOG_MODE", "")
	t.Setenv("LOG_LEVEL", "")

	cleanup, err := logger.NewFromEnv()
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	// GC43 默认 mode=production / level=info → debug 被过滤，info 写 stdout
	l := logger.L()
	l.Debug("debug should not appear")
	l.Info("info should appear")
	_ = l.Sync()
	restoreOut()

	out := readOut()
	assert.NotContains(t, out, "debug should not appear")
	assert.Contains(t, out, "info should appear")
}

// TestNew_DefaultsFollowGC43 verifies New() 的内置默认与 GC43 登记值一致：
// mode=production → JSON 单流 stdout（不写 stderr、不落文件）、level=info，
// 且 ts 为 epoch 毫秒（对齐 ES 索引模板 `ts: date` 的默认 format epoch_millis）。
func TestNew_DefaultsFollowGC43(t *testing.T) {
	logger.Reset()
	restoreErr, readErr := captureStderr(t)
	restoreOut, readOut := captureStdout(t)

	cleanup, err := logger.New(logger.WithServiceName("defaults-svc"))
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Debug("debug should not appear")
	l.Info("info should appear")
	_ = l.Sync()
	restoreErr()
	restoreOut()

	assert.Empty(t, readErr(), "production 不得写 stderr")
	out := readOut()
	assert.NotContains(t, out, "debug should not appear", "默认 level=info 应过滤 debug")
	require.Contains(t, out, "info should appear")

	infoLine := ""
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), "line: %s", line)
		if m["msg"] == "info should appear" {
			infoLine = line
		}
	}
	require.NotEmpty(t, infoLine, "info 级日志应写 stdout")

	var entry map[string]any
	require.NoError(t, json.Unmarshal([]byte(infoLine), &entry))
	ts, ok := entry["ts"].(float64)
	require.True(t, ok, "ts 应为数值（epoch 毫秒）: %s", infoLine)
	assert.Greater(t, ts, float64(1e12), "ts 应为毫秒精度，避免被 ES 按 epoch_millis 解释为 1970")
	assert.Equal(t, ts, math.Trunc(ts), "ts 应为整数毫秒")
}

// TestNewFromEnv_EmptyValuesTreatedAsUnset verifies `.env` 中留空的 LOG_LEVEL / LOG_MODE
// 不再被当成非法值（原实现会 error → MustNewFromEnv 启动 panic）。
func TestNewFromEnv_EmptyValuesTreatedAsUnset(t *testing.T) {
	logger.Reset()
	restoreOut, readOut := captureStdout(t)
	t.Setenv("SERVICE_NAME", "env-svc")
	t.Setenv("LOG_DIR", "") // 空串同样视为未设置（与 LOG_MODE / LOG_LEVEL 一致）
	t.Setenv("LOG_MODE", "")
	t.Setenv("LOG_LEVEL", "")

	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	logger.L().Info("empty env ok")
	_ = logger.L().Sync()
	restoreOut()

	assert.Contains(t, readOut(), "empty env ok")
}

// TestNewFromEnv_MissingServiceName verifies SERVICE_NAME 缺失/为空 → error
// （MustNewFromEnv 对应 panic，供启动期 fail-fast）。
func TestNewFromEnv_MissingServiceName(t *testing.T) {
	logger.Reset()
	t.Setenv("SERVICE_NAME", "")
	t.Setenv("LOG_DIR", t.TempDir())

	_, err := logger.NewFromEnv()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SERVICE_NAME")
	assert.Panics(t, func() { logger.MustNewFromEnv() })
}

// TestNewFromEnv_RotationEnv verifies LOG_MAX_* 注入（GC43）：合法生效、
// 非数字/越界 fail-fast、留空按未设置取默认。
func TestNewFromEnv_RotationEnv(t *testing.T) {
	cases := []struct {
		name    string
		size    string
		backups string
		age     string
		wantErr bool
	}{
		{name: "全部合法", size: "200", backups: "5", age: "7"},
		{name: "部分留空取默认", size: "", backups: "5", age: ""},
		{name: "非数字", size: "abc", wantErr: true},
		{name: "超出上限", size: "2048", wantErr: true},
		{name: "负数", age: "-1", wantErr: true},
		{name: "双零永不清理", size: "100", backups: "0", age: "0", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger.Reset()
			t.Setenv("SERVICE_NAME", "env-svc")
			t.Setenv("LOG_MODE", "development")
			t.Setenv("LOG_DIR", t.TempDir())
			t.Setenv("LOG_MAX_SIZE_MB", tc.size)
			t.Setenv("LOG_MAX_BACKUPS", tc.backups)
			t.Setenv("LOG_MAX_AGE_DAYS", tc.age)

			cleanup, err := logger.NewFromEnv()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			defer cleanup()
		})
	}
}

// TestWithRotation_Bounds verifies 轮转参数取值范围校验（越界 fail-fast）。
func TestWithRotation_Bounds(t *testing.T) {
	dir := t.TempDir()
	logger.Reset()

	_, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(0, 10, 30))
	require.Error(t, err)
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(100, 101, 30))
	require.Error(t, err)
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(100, 10, 366))
	require.Error(t, err)
	// 双零组合：lumberjack 在 MaxBackups==0 && MaxAge==0 时永不清备份（磁盘无界增长）→ 拒绝
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(100, 0, 0))
	require.Error(t, err)

	// 单侧为 0 合法（另一侧兜底清理）
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(100, 0, 30))
	require.NoError(t, err)
	cleanup()
	cleanup, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(100, 10, 0))
	require.NoError(t, err)
	cleanup()

	cleanup, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithRotation(1024, 100, 365))
	require.NoError(t, err)
	defer cleanup()
}

// TestWithLevel_RegisteredLevelsOnly verifies L5 只登记四档：大小写不敏感，
// dpanic / panic / fatal 等超出登记集的值一律报错。
func TestWithLevel_RegisteredLevelsOnly(t *testing.T) {
	dir := t.TempDir()
	logger.Reset()
	for _, lv := range []string{"debug", "info", "warn", "error", "WARN", "Info"} {
		cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithLevel(lv))
		require.NoErrorf(t, err, "level %s 应被接受", lv)
		cleanup()
	}
	for _, lv := range []string{"dpanic", "panic", "fatal", "nonsense", ""} {
		_, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithLevel(lv))
		require.Errorf(t, err, "level %q 不在 L5 登记集内应报错", lv)
	}
}

// TestNew_UnwritableLogDir verifies 初始化期写权限校验：目录不可写 → fail-fast
// （避免运行期日志/审计静默丢失）。
func TestNew_UnwritableLogDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	logger.Reset()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	_, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithServiceName("unwritable"))
	require.Error(t, err)
}

// TestSFromContext verifies 糖化 logger 的 trace 注入与无 span 时的优雅降级。
func TestSFromContext(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithServiceName("sugar-svc"))
	require.NoError(t, err)
	defer cleanup()

	traceID, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	spanID, _ := trace.SpanIDFromHex("0102030405060708")
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})

	require.NotNil(t, logger.SFromContext(context.Background()))
	logger.SFromContext(trace.ContextWithSpanContext(context.Background(), spanCtx)).Infow("sugar_with_span", "k", "v")
	_ = logger.L().Sync()

	content, err := os.ReadFile(filepath.Join(dir, "sugar-svc_log.json"))
	require.NoError(t, err)
	assert.Contains(t, string(content), "sugar_with_span")
	assert.Contains(t, string(content), traceID.String())
}

// TestWithServiceName_RejectsTraversal 验证 GR100 修复：SERVICE_NAME 直接拼接到
// filepath.Join(logDir, service+"_log.json")，若不拦截 ../ 会造成路径穿越。
// 白名单：^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$。
func TestWithServiceName_RejectsTraversal(t *testing.T) {
	cases := []struct {
		name    string
		svc     string
		wantErr bool
	}{
		{name: "合法-典型服务名", svc: "user-svc"},
		{name: "合法-下划线与点", svc: "user_svc.v1"},
		{name: "合法-数字开头", svc: "1svc"},
		{name: "非法-空串", svc: "", wantErr: true},
		{name: "非法-相对穿越", svc: "../etc/passwd", wantErr: true},
		{name: "非法-内嵌穿越", svc: "foo/../bar", wantErr: true},
		{name: "非法-绝对路径", svc: "/var/log/evil", wantErr: true},
		{name: "非法-正斜杠", svc: "foo/bar", wantErr: true},
		{name: "非法-反斜杠", svc: `foo\bar`, wantErr: true},
		{name: "非法-NUL 控制字符", svc: "foo\x00bar", wantErr: true},
		{name: "非法-换行", svc: "foo\nbar", wantErr: true},
		{name: "非法-首字符为点", svc: ".hidden", wantErr: true},
		{name: "非法-首字符为连字符", svc: "-x", wantErr: true},
		{name: "非法-超长（65）", svc: strings.Repeat("a", 65), wantErr: true},
		{name: "合法-最长（64）", svc: strings.Repeat("a", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger.Reset()
			dir := t.TempDir()
			cleanup, err := logger.New(
				logger.WithMode("development"),
				logger.WithLogDir(dir),
				logger.WithServiceName(tc.svc),
			)
			if tc.wantErr {
				require.Errorf(t, err, "svc=%q 应被拒绝", tc.svc)
				assert.Nil(t, cleanup)
				return
			}
			require.NoErrorf(t, err, "svc=%q 应被接受", tc.svc)
			defer cleanup()
		})
	}
}

// TestWithAuditRotation_Bounds 验证审计轮转参数校验（GR46 365 天下限不可路）。
func TestWithAuditRotation_Bounds(t *testing.T) {
	dir := t.TempDir()
	logger.Reset()

	// age 低于 365（GC46下限）
	_, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(100, 100, 364))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "365")

	// age 超过 3650
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(100, 100, 3651))
	require.Error(t, err)

	// maxBackups 超过 1000
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(100, 1001, 365))
	require.Error(t, err)

	// maxSizeMB 越界
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(0, 100, 365))
	require.Error(t, err)
	_, err = logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(1025, 100, 365))
	require.Error(t, err)

	// 边界合法值
	cleanup, err := logger.New(logger.WithMode("development"), logger.WithLogDir(dir), logger.WithAuditRotation(1024, 1000, 3650))
	require.NoError(t, err)
	defer cleanup()
}

// TestNewFromEnv_AuditRotationEnv 验证 LOG_AUDIT_MAX_* 环境变量注入：
// 合法生效、非数字/越界 fail-fast、留空按未设置取默认（与业务侧同机制）。
func TestNewFromEnv_AuditRotationEnv(t *testing.T) {
	cases := []struct {
		name    string
		size    string
		backups string
		age     string
		wantErr bool
	}{
		{name: "全部合法", size: "200", backups: "50", age: "730"},
		{name: "部分留空取默认", size: "", backups: "50", age: ""},
		{name: "非数字", size: "abc", wantErr: true},
		{name: "age 低于 365", age: "30", wantErr: true},
		{name: "backups 越界", backups: "1001", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger.Reset()
			t.Setenv("SERVICE_NAME", "env-svc")
			t.Setenv("LOG_MODE", "development")
			t.Setenv("LOG_DIR", t.TempDir())
			t.Setenv("LOG_AUDIT_MAX_SIZE_MB", tc.size)
			t.Setenv("LOG_AUDIT_MAX_BACKUPS", tc.backups)
			t.Setenv("LOG_AUDIT_MAX_AGE_DAYS", tc.age)

			cleanup, err := logger.NewFromEnv()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			defer cleanup()
		})
	}
}

// TestSetTestLogger_NilPanics 验证 GR103：nil 传入直接 panic，避免后续 L() 报错时
// 排障方向跑偏（Reset() 是清空的唯一合法路径）。
func TestSetTestLogger_NilPanics(t *testing.T) {
	logger.Reset()
	assert.Panics(t, func() { logger.SetTestLogger(nil) },
		"SetTestLogger(nil) 应 panic")
	// panic 后全局 logger 仍为 nil（未被覆盖）
	assert.Panics(t, func() { logger.L() },
		"SetTestLogger(nil) panic 后 L() 仍应 panic（未被注入 nil）")
}

// TestNew_DualFileSeparation 验证业务与审计落到两个独立文件（双 fileWriter 拆分）：
// 业务日志 → <svc>_log.json，审计日志 → <svc>_audit.json，互不污染。
func TestNew_DualFileSeparation(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("dual-file"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Info("business_msg", zap.String("k", "v"))
	logger.Audit(l, "U-1", "login", "user:U-1", "success")
	logger.AuditFailure(l, "U-2", "login", "user:U-2", "failure")
	_ = l.Sync()

	businessPath := filepath.Join(dir, "dual-file_log.json")
	auditPath := filepath.Join(dir, "dual-file_audit.json")
	require.FileExists(t, businessPath)
	require.FileExists(t, auditPath)

	bizContent, err := os.ReadFile(businessPath)
	require.NoError(t, err)
	auditContent, err := os.ReadFile(auditPath)
	require.NoError(t, err)

	assert.Contains(t, string(bizContent), "business_msg")
	assert.NotContains(t, string(bizContent), `"msg":"audit"`, "业务文件不得含审计")
	assert.NotContains(t, string(bizContent), "audit_failure", "业务文件不得含审计失败")

	assert.Contains(t, string(auditContent), `"msg":"audit"`)
	assert.Contains(t, string(auditContent), "audit_failure")
	assert.NotContains(t, string(auditContent), "business_msg", "审计文件不得含业务日志")
}

// TestL_PanicMessageIsClear 验证 GR106：未初始化时 L() panic 消息可读，
// 包含包名与修复提示（避免旧消息 "Logger need initial" 的语法错）。
func TestL_PanicMessageIsClear(t *testing.T) {
	logger.Reset()
	defer func() {
		r := recover()
		require.NotNil(t, r, "L() 应 panic")
		msg, ok := r.(string)
		require.True(t, ok, "panic 值应为 string")
		assert.Contains(t, msg, "pkg/logger", "panic 消息应包含包名")
		assert.Contains(t, msg, "not initialized", "panic 消息应说明未初始化")
		assert.NotContains(t, msg, "need initial", "旧消息应已被替换")
	}()
	_ = logger.L()
}

// TestWithLogDir_RejectsEmpty 验证 WithLogDir 对空串 fail-fast（与 WithServiceName 对齐）。
func TestWithLogDir_RejectsEmpty(t *testing.T) {
	logger.Reset()
	_, err := logger.New(logger.WithMode("development"), logger.WithLogDir(""), logger.WithServiceName("x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "log dir")
}

// captureStdout 临时把 os.Stdout 重定向到 pipe，返回 restore 与 read 两个函数。
// 调用方必须在 read() 前手动 restore()，否则尚未刷新的写入会丢失。
func captureStdout(t *testing.T) (restore func(), read func() string) {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stdout
	os.Stdout = w
	return func() { os.Stdout = orig },
		func() string {
			require.NoError(t, w.Close())
			data, err := io.ReadAll(r)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			return string(data)
		}
}

// TestNew_ProductionMode_AuditBypassesLogLevel verifies production 落点下审计仍不受 LOG_LEVEL 过滤：
// stdout 单流里只有审计行（msg=audit / audit_failure），业务 info 被 error 级别过滤。
func TestNew_ProductionMode_AuditBypassesLogLevel(t *testing.T) {
	logger.Reset()
	restoreOut, readOut := captureStdout(t)

	cleanup, err := logger.New(logger.WithServiceName("prod-audit-svc"), logger.WithLevel("error"))
	require.NoError(t, err)
	defer cleanup()

	l := logger.LFromContext(context.Background())
	l.Info("business info")
	logger.Audit(l, "U-1", "login", "user:U-1", "success")
	logger.AuditFailure(l, "U-2", "login", "user:U-2", "failure")
	_ = logger.L().Sync()
	restoreOut()

	out := readOut()
	assert.NotContains(t, out, "business info")
	assert.Contains(t, out, `"msg":"audit"`)
	assert.Contains(t, out, `"msg":"audit_failure"`)
}

// TestNew_ProductionWithLogDirFails verifies 落点冲突 fail-fast：production（stdout 落点）
// 下显式配置日志目录属配置冲突，直接报错而非静默忽略（配置漂移必须可见）。
func TestNew_ProductionWithLogDirFails(t *testing.T) {
	logger.Reset()
	_, err := logger.New(logger.WithMode("production"), logger.WithLogDir(t.TempDir()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LOG_DIR")

	t.Setenv("SERVICE_NAME", "conflict-svc")
	t.Setenv("LOG_MODE", "production")
	t.Setenv("LOG_DIR", t.TempDir())
	_, err = logger.NewFromEnv()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LOG_DIR")
}
