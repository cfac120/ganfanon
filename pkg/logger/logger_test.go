package logger_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func TestNew_OptionsPattern(t *testing.T) {
	logger.Reset()
	cleanup, err := logger.New(logger.WithMode("development"))
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	s := logger.S()
	assert.NotNil(t, l)
	assert.NotNil(t, s)
}

func TestMustNew_Panic(t *testing.T) {
	logger.Reset()
	assert.NotPanics(t, func() { logger.MustNew(logger.WithMode("development")) })
	assert.Panics(t, func() { logger.MustNew(logger.WithMode("invalid")) })
}

func TestNew_InvalidMode(t *testing.T) {
	logger.Reset()
	_, err := logger.New(logger.WithMode("invalid"))

	assert.Error(t, err)
}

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

func TestFromContext_WithValidSpan(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, _ := logger.New(logger.WithLogDir(tmpdir))
	require.NotNil(t, cleanup)
	defer cleanup()

	traceID, _ := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	spanID, _ := trace.SpanIDFromHex("0102030405060708")
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	l := logger.LFromContext(ctx)
	require.NotNil(t, l)
	l.Info("log_with_spanctx")
	l.Sync()

	entries, _ := os.ReadDir(tmpdir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(tmpdir, entry.Name()))
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			json.Unmarshal(scanner.Bytes(), &m)
			assert.NotEmpty(t, m["trace_id"], "每条日志应包含 trace_id 字段")
			assert.NotEmpty(t, m["span_id"], "每条日志应包含 span_id 字段")
		}
		assert.NoError(t, scanner.Err())
		f.Close()
	}
}

func TestFromContext_NoSpan(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, _ := logger.New(logger.WithLogDir(tmpdir))
	require.NotNil(t, cleanup)
	defer cleanup()

	l := logger.LFromContext(context.Background())
	require.NotNil(t, l) // logger不为nil就意味着LFromContext()没有panic
	l.Info("log_with_nospanctx")
	l.Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	assert.NotEmpty(t, entries) //意味着可以正常写日志
}

func TestFromContext_NilContext(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()
	cleanup, _ := logger.New(logger.WithLogDir(tmpdir))
	require.NotNil(t, cleanup)
	defer cleanup()

	var ctx context.Context = nil
	l := logger.LFromContext(ctx) // nil context — 需要优雅降级
	require.NotNil(t, l)          // logger不为nil就意味着LFromContext()没有panic
	l.Info("log_with_nilctx")
	l.Sync()

	entries, err := os.ReadDir(tmpdir)
	require.NoError(t, err)
	assert.NotEmpty(t, entries) //意味着可以正常写日志
}

func TestNew_PanicsBeforeInit(t *testing.T) {
	logger.Reset()
	assert.Panics(t, func() { logger.L() })
	assert.Panics(t, func() { logger.S() })
}

func TestNew_FileOutput(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()

	cleanup, err := logger.New(logger.WithLogDir(tmpdir))
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Info("log_to_file")
	logger.L().Sync()

	entries, _ := os.ReadDir(tmpdir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(tmpdir, entry.Name()))
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := scanner.Text()
			assert.True(t, json.Valid([]byte(line)), "每行应是合法JSON: %s", line)
		}
		assert.NoError(t, scanner.Err())
		f.Close()
	}

}

func TestNew_ServiceName(t *testing.T) {
	logger.Reset()
	tmpdir := t.TempDir()

	cleanup, err := logger.New(
		logger.WithMode("production"),
		logger.WithLogDir(tmpdir),
		logger.WithServiceName("level-test"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Info("log_to_file")
	logger.L().Sync()

	entries, _ := os.ReadDir(tmpdir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(tmpdir, entry.Name()))
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			json.Unmarshal(scanner.Bytes(), &m)
			assert.Equal(t, "level-test", m["service"], "每条日志应包含 service 字段")
		}
		assert.NoError(t, scanner.Err())
		f.Close()
	}
}

func TestNew_LevelControl(t *testing.T) {
	t.Run("With valid Level error ", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		cleanup, err := logger.New(
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
			logger.WithLevel("error"),
		)
		require.NoError(t, err)

		l := logger.L()
		l.Debug("debug should not appear")
		l.Error("error should appear")
		l.Sync()

		entries, _ := os.ReadDir(tmpdir)
		require.NotEmpty(t, entries)
		content, _ := os.ReadFile(filepath.Join(tmpdir, entries[0].Name()))
		lines := bytes.Split(bytes.TrimSpace(content), []byte("\n"))
		for _, line := range lines {
			var m map[string]any
			json.Unmarshal(line, &m)
			assert.NotEqual(t, "debug should not appear", m["msg"])
		}
		assert.Contains(t, string(content), "error should appear")
		cleanup()
	})

	t.Run("With no Level, default to info", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		cleanup, err := logger.New(
			logger.WithMode("production"),
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
		)
		require.NoError(t, err)

		l := logger.L()
		l.Debug("debug should not appear")
		l.Info("info should appear")
		l.Sync()

		entries, _ := os.ReadDir(tmpdir)
		require.NotEmpty(t, entries)
		content, _ := os.ReadFile(filepath.Join(tmpdir, entries[0].Name()))
		lines := bytes.Split(bytes.TrimSpace(content), []byte("\n"))
		for _, line := range lines {
			var m map[string]any
			json.Unmarshal(line, &m)
			assert.NotEqual(t, "debug should not appear", m["msg"])
		}
		assert.Contains(t, string(content), "info should appear")
		cleanup()
	})

	t.Run("With invalid level ", func(t *testing.T) {
		logger.Reset()
		tmpdir := t.TempDir()
		_, err := logger.New(
			logger.WithLogDir(tmpdir),
			logger.WithServiceName("level-test"),
			logger.WithLevel("nonsense"),
		)
		assert.Error(t, err)
	})

}

// development模式文件输出已经在"TestNew_FileOutput"测试,本条只测其console输出
func TestNew_DevMode_DualOutput(t *testing.T) {
	logger.Reset()
	r, w, _ := os.Pipe()
	origStderr := os.Stderr
	os.Stderr = w
	tmpdir := t.TempDir()

	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(tmpdir),
		logger.WithServiceName("level-test"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("dual_output_test")
	logger.L().Sync()
	w.Close()
	os.Stderr = origStderr

	var buf bytes.Buffer
	io.Copy(&buf, r)
	stderrOut := strings.TrimSpace(buf.String())
	assert.Contains(t, stderrOut, "dual_output_test")
	assert.False(t, strings.HasPrefix(stderrOut, "{")) // console 格式不是 JSON

}

// prodcution模式文件输出已经在"TestNew_ServiceName"测试,本条只测其没有console输出
func TestNew_ProductMode_OnlyFile(t *testing.T) {
	logger.Reset()
	r, w, _ := os.Pipe()
	origStderr := os.Stderr
	os.Stderr = w
	tmpdir := t.TempDir()

	cleanup, err := logger.New(
		logger.WithMode("production"),
		logger.WithLogDir(tmpdir),
		logger.WithServiceName("file_only_test"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("dual_output_test")
	logger.L().Sync()
	w.Close()
	os.Stderr = origStderr

	var buf bytes.Buffer
	io.Copy(&buf, r)
	assert.Empty(t, strings.TrimSpace(buf.String()))
}

func TestNew_Cleanup(t *testing.T) {
	logger.Reset()
	cleanup, err := logger.New(logger.WithLogDir(t.TempDir()))
	require.NoError(t, err)
	defer cleanup()

	assert.NotPanics(t, func() { cleanup() })
	assert.NotPanics(t, func() { cleanup() })
	assert.NotPanics(t, func() { cleanup() })
}

func TestNewFromEnv_ValidEnv(t *testing.T) {
	logger.Reset()
	os.Setenv("LOG_MODE", "production")
	os.Setenv("LOG_LEVEL", "warn")
	os.Setenv("LOG_DIR", t.TempDir())
	os.Setenv("SERVICE_NAME", "env-svc")
	t.Cleanup(func() {
		os.Unsetenv("LOG_MODE")
		os.Unsetenv("LOG_LEVEL")
		os.Unsetenv("LOG_DIR")
		os.Unsetenv("SERVICE_NAME")
	})

	cleanup, err := logger.NewFromEnv()
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	l.Warn("from_env")
	l.Sync()

	entries, _ := os.ReadDir(os.Getenv("LOG_DIR"))
	require.NotEmpty(t, entries)
	entry := entries[0]
	f, _ := os.Open(filepath.Join(os.Getenv("LOG_DIR"), entry.Name()))
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		m := make(map[string]any)
		json.Unmarshal(scanner.Bytes(), &m)
		assert.Equal(t, "env-svc", m["service"], "每条日志应包含 service 字段")
	}
	assert.NoError(t, scanner.Err())

}

func TestNewFromEnv_NoEnv(t *testing.T) {
	logger.Reset()
	os.Setenv("SERVICE_NAME", "env-svc") // SERVICE_NAME为必须设置项(否则报错),不设默认值,没有意义
	os.Setenv("LOG_DIR", t.TempDir())

	os.Unsetenv("LOG_MODE")
	os.Unsetenv("LOG_LEVEL")
	t.Cleanup(func() {
		os.Unsetenv("SERVICE_NAME")
		os.Unsetenv("LOG_DIR")
	})

	cleanup, err := logger.NewFromEnv()
	require.NotNil(t, cleanup)
	require.NoError(t, err)
	defer cleanup()

	// level默认为development模式对应的debug
	l := logger.L()
	l.Debug("debug should appear")
	l.Sync()

	entries, _ := os.ReadDir(os.Getenv("LOG_DIR"))
	require.NotEmpty(t, entries)
	content, _ := os.ReadFile(filepath.Join(os.Getenv("LOG_DIR"), entries[0].Name()))
	lines := bytes.Split(bytes.TrimSpace(content), []byte("\n"))
	for _, line := range lines {
		var m map[string]any
		json.Unmarshal(line, &m)
		assert.Equal(t, "debug should appear", m["msg"])
	}

}
