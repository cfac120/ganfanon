package logger_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// TestAudit_WritesAllFields verifies Audit logs all standard audit fields at info level.
func TestAudit_WritesAllFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	os.Setenv("LOG_DIR", dir)
	os.Setenv("SERVICE_NAME", "audit-svc")
	t.Cleanup(func() {
		os.Unsetenv("LOG_DIR")
		os.Unsetenv("SERVICE_NAME")
	})
	cleanup, _ := logger.NewFromEnv()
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
	logger.Audit(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "signed")
	_ = logger.L().Sync()

	require.FileExists(t, filepath.Join(dir, "audit-svc_log.json"))
	entries, _ := os.ReadDir(dir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(dir, entry.Name()))
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			_ = json.Unmarshal(scanner.Bytes(), &m)
			assert.Equal(t, "info", m["level"])
			assert.Equal(t, "audit-svc", m["service"])
			assert.NotEmpty(t, m["trace_id"])
			assert.Equal(t, "user-42", m["user_id"])
			assert.Equal(t, "sign_contract", m["action"])
			assert.Equal(t, "order:ORD-001", m["resource"])
			assert.Equal(t, "signed", m["result"])
		}
		assert.NoError(t, scanner.Err())
	}
}

// TestAuditFailure_UsesWarnLevel verifies AuditFailure logs at warn level with result.
func TestAuditFailure_UsesWarnLevel(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	os.Setenv("LOG_DIR", dir)
	os.Setenv("SERVICE_NAME", "auditfailure")
	t.Cleanup(func() {
		os.Unsetenv("LOG_DIR")
		os.Unsetenv("SERVICE_NAME")
	})
	cleanup, _ := logger.NewFromEnv()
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
	logger.AuditFailure(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "failed")
	_ = logger.L().Sync()

	entries, _ := os.ReadDir(dir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(dir, entry.Name()))
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			_ = json.Unmarshal(scanner.Bytes(), &m)
			assert.Equal(t, "warn", m["level"])
			assert.Equal(t, "failed", m["result"])
		}
		assert.NoError(t, scanner.Err())
	}
}

// TestAuditWithFields_ExtraFields verifies AuditWithFields includes additional structured fields.
func TestAuditWithFields_ExtraFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	os.Setenv("LOG_DIR", dir)
	os.Setenv("SERVICE_NAME", "auditwithfields-svc")
	t.Cleanup(func() {
		os.Unsetenv("LOG_DIR")
		os.Unsetenv("SERVICE_NAME")
	})
	cleanup, _ := logger.NewFromEnv()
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
	logger.AuditWithFields(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "success", zap.String("reason", "JWT expired"))
	_ = logger.L().Sync()

	require.FileExists(t, filepath.Join(dir, "auditwithfields-svc_log.json"))
	entries, _ := os.ReadDir(dir)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		f, _ := os.Open(filepath.Join(dir, entry.Name()))
		defer f.Close()
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := make(map[string]any)
			_ = json.Unmarshal(scanner.Bytes(), &m)
			assert.Equal(t, "info", m["level"])
			assert.Equal(t, "success", m["result"])
			assert.Equal(t, "JWT expired", m["reason"])
		}
		assert.NoError(t, scanner.Err())
	}
}
