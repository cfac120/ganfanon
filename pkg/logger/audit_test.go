package logger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// readJSONLines 读取指定日志文件、按行解析为 map；每行 Unmarshal 失败即致命错。
// 抽成 helper 是为了统一 `require.NoError` 处理，避免测试里散落 `_ = json.Unmarshal`
// 吞错后断言以「字段缺失」形式失败、看不出根因。
func readJSONLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoErrorf(t, err, "read %s", path)
	trimmed := bytes.TrimSpace(content)
	if len(trimmed) == 0 {
		return nil
	}
	var out []map[string]any
	for i, line := range bytes.Split(trimmed, []byte("\n")) {
		var m map[string]any
		err := json.Unmarshal(line, &m)
		require.NoErrorf(t, err, "line %d not valid JSON: %s", i, line)
		out = append(out, m)
	}
	return out
}

// newSpanCtx 复用同一份合法 span context，避免每个测试重复构造。
func newSpanCtx(t *testing.T) trace.SpanContext {
	t.Helper()
	traceID, err := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("0102030405060708")
	require.NoError(t, err)
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
}

// TestAudit_WritesAllFields verifies Audit logs all standard audit fields at info level.
// 审计现在落 <svc>_audit.json（与业务日志分离，独立 365 天保留窗口）。
func TestAudit_WritesAllFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_DIR", dir)
	t.Setenv("LOG_MODE", "development")
	t.Setenv("SERVICE_NAME", "audit-svc")
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	spanCtx := newSpanCtx(t)
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	logger.Audit(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "signed")
	_ = logger.L().Sync()

	auditPath := filepath.Join(dir, "audit-svc_audit.json")
	require.FileExists(t, auditPath)

	rows := readJSONLines(t, auditPath)
	require.NotEmpty(t, rows)
	for _, m := range rows {
		assert.Equal(t, "info", m["level"])
		assert.Equal(t, "audit-svc", m["service"])
		assert.Equal(t, spanCtx.TraceID().String(), m["trace_id"])
		assert.Equal(t, spanCtx.SpanID().String(), m["span_id"])
		assert.Equal(t, "user-42", m["user_id"])
		assert.Equal(t, "sign_contract", m["action"])
		assert.Equal(t, "order:ORD-001", m["resource"])
		assert.Equal(t, "signed", m["result"])
	}

	// 反向断言：业务文件不应产生（没有业务日志写入过），审计不会漏到 _log.json
	_, statErr := os.Stat(filepath.Join(dir, "audit-svc_log.json"))
	assert.True(t, os.IsNotExist(statErr), "audit-only run 不应产生业务日志文件")
}

// TestAuditFailure_UsesWarnLevel verifies AuditFailure logs at warn level with result.
func TestAuditFailure_UsesWarnLevel(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_DIR", dir)
	t.Setenv("LOG_MODE", "development")
	t.Setenv("SERVICE_NAME", "auditfailure")
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	spanCtx := newSpanCtx(t)
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	logger.AuditFailure(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "failed")
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "auditfailure_audit.json"))
	require.NotEmpty(t, rows)
	for _, m := range rows {
		assert.Equal(t, "warn", m["level"])
		assert.Equal(t, "failed", m["result"])
		assert.Equal(t, "audit_failure", m["msg"])
	}
}

// TestAuditWithFields_ExtraFields verifies AuditWithFields includes additional structured fields.
func TestAuditWithFields_ExtraFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_DIR", dir)
	t.Setenv("LOG_MODE", "development")
	t.Setenv("SERVICE_NAME", "auditwithfields-svc")
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	spanCtx := newSpanCtx(t)
	ctx := trace.ContextWithSpanContext(context.Background(), spanCtx)
	logger.AuditWithFields(logger.LFromContext(ctx), "user-42", "sign_contract", "order:ORD-001", "success",
		zap.String("reason", "JWT expired"))
	_ = logger.L().Sync()

	auditPath := filepath.Join(dir, "auditwithfields-svc_audit.json")
	require.FileExists(t, auditPath)

	rows := readJSONLines(t, auditPath)
	require.NotEmpty(t, rows)
	for _, m := range rows {
		assert.Equal(t, "info", m["level"])
		assert.Equal(t, "success", m["result"])
		assert.Equal(t, "JWT expired", m["reason"])
	}
}

// TestMaskEmail verifies GC46 脱敏口径：保留 local 首字符与完整域名（a***@b.com）。
func TestMaskEmail(t *testing.T) {
	cases := []struct{ in, want string }{
		{"buyer@example.com", "b***@example.com"},
		{"user:buyer@example.com", "user:b***@example.com"},
		{"a@b", "a***@b"},
		{"中文@example.com", "中***@example.com"},
		{"a@b.com,c@d.com", "a***@b.com,c***@d.com"},
		{"", ""},
		{"ORD-20260916-000123", "ORD-20260916-000123"},
		{"resource=-", "resource=-"},
		{"@example.com", "@example.com"},
	}
	for _, tc := range cases {
		assert.Equalf(t, tc.want, logger.MaskEmail(tc.in), "MaskEmail(%q)", tc.in)
	}
}

// TestAudit_MasksEmails verifies 审计三类 API 的字符串字段统一脱敏（GC46），
// 且 L17 四字段名与级别（Info / Warn）不变。
func TestAudit_MasksEmails(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	t.Setenv("LOG_DIR", dir)
	t.Setenv("LOG_MODE", "development")
	t.Setenv("SERVICE_NAME", "mask-svc")
	cleanup, err := logger.NewFromEnv()
	require.NoError(t, err)
	defer cleanup()

	l := logger.LFromContext(context.Background())
	logger.Audit(l, "buyer@example.com", "login buyer@example.com", "user:buyer@example.com", "failure for buyer@example.com")
	logger.AuditFailure(l, "U-1", "login", "user:U-1", "failure for a@b.com")
	logger.AuditWithFields(l, "U-2", "register", "user:U-2", "success",
		zap.String("field", "c@d.com"), zap.Int("attempt", 3))
	_ = logger.L().Sync()

	audits := readJSONLines(t, filepath.Join(dir, "mask-svc_audit.json"))
	require.Len(t, audits, 3)

	assert.Equal(t, "b***@example.com", audits[0]["user_id"], "GC46：user_id 中的邮箱必须脱敏")
	assert.Equal(t, "login b***@example.com", audits[0]["action"], "action 同样统一脱敏")
	assert.Equal(t, "user:b***@example.com", audits[0]["resource"])
	assert.Equal(t, "audit", audits[0]["msg"])
	assert.Equal(t, "failure for b***@example.com", audits[0]["result"], "result 同样统一脱敏")

	assert.Equal(t, "U-1", audits[1]["user_id"], "非邮箱取值不受影响")
	assert.Equal(t, "failure for a***@b.com", audits[1]["result"], "AuditFailure 的 result 同样脱敏")
	assert.Equal(t, "audit_failure", audits[1]["msg"])
	assert.Equal(t, "warn", audits[1]["level"])

	assert.Equal(t, "c***@d.com", audits[2]["field"], "附加字符串字段同样脱敏")
	assert.Equal(t, float64(3), audits[2]["attempt"], "非字符串字段原样保留")
}

// TestAudit_BypassesLogLevelFilter verifies 审计独立于 LOG_LEVEL（§3.1 收尾口径）：
// LOG_LEVEL=error 时业务 debug/info 被过滤，但 Audit（Info）/ AuditFailure（Warn）
// 必须落盘；业务 core 与审计 core 按 msg 互斥分流，同一行不会重复写入。
// 双 fileWriter 拆分后：业务落 _log.json（此场景应为空文件/不存在），审计落 _audit.json。
func TestAudit_BypassesLogLevelFilter(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("audit-level"),
		logger.WithLevel("error"),
	)
	require.NoError(t, err)
	defer cleanup()

	spanCtx := newSpanCtx(t)

	// 经 LFromContext（内部走 core.With 注入 trace 字段）——同时覆盖 auditFilterCore.With 保留分流口径
	l := logger.LFromContext(trace.ContextWithSpanContext(context.Background(), spanCtx))
	l.Debug("business debug")
	l.Info("business info")
	logger.Audit(l, "U-1", "login", "user:U-1", "success")
	logger.AuditFailure(l, "U-2", "login", "user:U-2", "failure")
	logger.AuditWithFields(l, "U-3", "register", "user:U-3", "success", zap.String("field", "U-3"))
	_ = logger.L().Sync()

	auditPath := filepath.Join(dir, "audit-level_audit.json")
	audits := readJSONLines(t, auditPath)

	var msgs []string
	for _, m := range audits {
		msgs = append(msgs, m["msg"].(string))
		assert.Equal(t, spanCtx.TraceID().String(), m["trace_id"], "审计 core 须保留 With 注入的 trace 字段")
	}
	assert.Equal(t, []string{"audit", "audit_failure", "audit"}, msgs,
		"error 级别下仅审计落盘（三条、按写入顺序、无重复）")

	// 业务文件：level=error 且没有 l.Error() 调用 → 不应产生业务日志
	businessPath := filepath.Join(dir, "audit-level_log.json")
	if _, statErr := os.Stat(businessPath); statErr == nil {
		content, err := os.ReadFile(businessPath)
		require.NoError(t, err)
		assert.NotContains(t, string(content), "business info", "level=error 时业务 info 不得落盘")
		assert.NotContains(t, string(content), "business debug", "level=error 时业务 debug 不得落盘")
		assert.NotContains(t, string(content), "audit", "审计不得漏到业务文件")
	}
}

// TestAudit_DenyListNoFalsePositives 反向断言：deny-list 采用「精确匹配 + 后缀匹配」
// 而非子串包含，避免误伤标识符与时间戳字段。jwtx/rotation.go 里的 token_id（JWT jti）
// 是典型例子：它是 token 的标识符用于日志追踪，不是 token 值本身，必须原样落盘。
func TestAudit_DenyListNoFalsePositives(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("no-fp"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	// 业务日志（redactCore 同样拦截）与审计日志（auditFields 内 redactField）都要验
	l.Info("biz", zap.String("token_id", "jti-abc123"))
	logger.AuditWithFields(l, "U-1", "op", "user:U-1", "success",
		zap.String("token_id", "jti-def456"),
		zap.String("user_id", "U-1"),
		zap.String("password_updated_at", "2026-09-18T00:00:00Z"),
		zap.String("otp_expires_at", "2026-09-18T00:05:00Z"),
		zap.String("caller_service", "ca-svc"),
		zap.String("operator_id", "admin-1"),
		zap.String("sales_id", "S-1"),
		zap.String("cert_serial", "01:23:45"),
	)
	_ = l.Sync()

	biz := readJSONLines(t, filepath.Join(dir, "no-fp_log.json"))
	require.Len(t, biz, 1)
	assert.Equal(t, "jti-abc123", biz[0]["token_id"],
		"token_id 是标识符不是凭据值，不得被 deny-list 误伤")

	audits := readJSONLines(t, filepath.Join(dir, "no-fp_audit.json"))
	require.Len(t, audits, 1)
	row := audits[0]
	assert.Equal(t, "jti-def456", row["token_id"], "token_id 不得被误伤")
	assert.Equal(t, "2026-09-18T00:00:00Z", row["password_updated_at"], "password_updated_at 是时间戳不得被误伤")
	assert.Equal(t, "2026-09-18T00:05:00Z", row["otp_expires_at"], "otp_expires_at 是时间戳不得被误伤")
	assert.Equal(t, "ca-svc", row["caller_service"])
	assert.Equal(t, "admin-1", row["operator_id"])
	assert.Equal(t, "S-1", row["sales_id"])
	assert.Equal(t, "01:23:45", row["cert_serial"], "cert_serial 不在 deny-list，不得误伤")
}

// TestAudit_RedactsSensitiveKeys verifies GC46 deny-list 兜底：调用方误传 password / token /
// otp_code / secret / api_key / private_key 等字段名时，值被强制替换为 [REDACTED]，
// 邮箱脱敏对已 redact 的字段不再叠加（[REDACTED] 里无 @，不会误伤）。
func TestAudit_RedactsSensitiveKeys(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("redact-svc"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	logger.AuditWithFields(l, "U-1", "login", "user:U-1", "success",
		zap.String("password", "hunter2"),
		zap.String("user_password", "hunter3"),  // 后缀匹配
		zap.String("ACCESS_TOKEN", "ya29.AAAA"), // 大小写不敏感
		zap.String("otp_code", "123456"),
		zap.String("client_secret", "sec-abc"),
		zap.String("api_key", "ak-xxx"),
		zap.String("private_key", "-----BEGIN RSA-----"),
		zap.String("aws_secret_key", "aws-xxx"),
		zap.String("smtp_password", "smtp-xxx"),
		zap.String("authorization", "Bearer eyJhbGciOi"), // JWT 载体，最常见误传
		zap.String("cookie", "session=abc123"),
		zap.String("set_cookie", "session=abc123; HttpOnly"),
		zap.String("x_api_key", "ak-xxx"),               // 经 _api_key 后缀命中
		zap.String("user_otp_code", "654321"),           // _otp_code 后缀
		zap.String("email_verification_code", "789012"), // _verification_code 后缀
		zap.String("safe_field", "buyer@example.com"),   // 非敏感 key 仍走邮箱脱敏
		zap.Int("attempt", 3),                           // 非字符串非敏感，原样保留
	)
	_ = l.Sync()

	audits := readJSONLines(t, filepath.Join(dir, "redact-svc_audit.json"))
	require.Len(t, audits, 1)
	row := audits[0]

	for _, k := range []string{
		"password", "user_password", "ACCESS_TOKEN", "otp_code",
		"client_secret", "api_key", "private_key", "aws_secret_key", "smtp_password",
		"authorization", "cookie", "set_cookie", "x_api_key",
		"user_otp_code", "email_verification_code",
	} {
		assert.Equal(t, "[REDACTED]", row[k], "GC46 deny-list 命中 %q 必须被 redact", k)
	}
	assert.Equal(t, "b***@example.com", row["safe_field"], "非敏感 key 仍走邮箱脱敏")
	assert.Equal(t, float64(3), row["attempt"], "非敏感非字符串字段原样保留")
}

// TestBusinessLog_RedactsSensitiveKeys verifies deny-list 兜底同样作用于业务日志（非审计路径），
// 由 redactCore 在 core 树内层拦截 Write 实现。
func TestBusinessLog_RedactsSensitiveKeys(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("biz-redact"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("login_attempt",
		zap.String("user", "buyer@example.com"), // 非敏感 key，业务侧不做邮箱脱敏（GC46 邮箱脱敏是审计路径口径）
		zap.String("password", "hunter2"),
		zap.String("access_token", "ya29.AAAA"),
	)
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "biz-redact_log.json"))
	require.Len(t, rows, 1)
	assert.Equal(t, "[REDACTED]", rows[0]["password"], "业务日志同样过 deny-list")
	assert.Equal(t, "[REDACTED]", rows[0]["access_token"])
	assert.Equal(t, "buyer@example.com", rows[0]["user"], "业务路径不做邮箱脱敏（保持既有契约）")
}

// stringerWithEmail 用于验证 StringerType 的邮箱脱敏。
type stringerWithEmail struct{}

func (stringerWithEmail) String() string { return "contact: buyer@example.com" }

// TestAudit_MasksExtendedFieldTypes 验证 maskField 覆盖 Stringer / Error / ByteString 三种
// 承载字符串的类型（GR101）：调用方常见的 zap.Error(fmt.Errorf("... %s ...", email)) /
// zap.Stringer(...) / zap.ByteString(...) 都能被脱敏，堵住 GC46 PII 泄漏向量。
func TestAudit_MasksExtendedFieldTypes(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("mask-ext"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	logger.AuditWithFields(l, "U-1", "op", "user:U-1", "success",
		zap.Stringer("stringer_field", stringerWithEmail{}),
		zap.Error(errors.New("user buyer@example.com not found")),
		zap.ByteString("bytes_field", []byte("cc@d.com")),
	)
	_ = l.Sync()

	audits := readJSONLines(t, filepath.Join(dir, "mask-ext_audit.json"))
	require.Len(t, audits, 1)
	row := audits[0]

	// Stringer/Error/ByteString 脱敏后统一转成 StringType 落盘（丢失原类型语义可接受）
	assert.Equal(t, "contact: b***@example.com", row["stringer_field"],
		"StringerType 必须被脱敏")
	assert.Equal(t, "user b***@example.com not found", row["error"],
		"ErrorType 必须被脱敏（zap.Error 的默认 key 是 error）")
	assert.Equal(t, "c***@d.com", row["bytes_field"],
		"ByteStringType 必须被脱敏")
}

// TestAudit_DenyListBeatsMask 验证 deny-list 优先于邮箱脱敏：
// 敏感 key（如 access_token）即使 value 里含邮箱，也直接替换为 [REDACTED]，
// 不再暴露邮箱形态（防止通过 deny-list 字段反向推断 PII）。
func TestAudit_DenyListBeatsMask(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("redact-priority"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	logger.AuditWithFields(l, "U-1", "op", "user:U-1", "success",
		zap.String("access_token", "token-for-buyer@example.com"),
	)
	_ = l.Sync()

	audits := readJSONLines(t, filepath.Join(dir, "redact-priority_audit.json"))
	require.Len(t, audits, 1)
	assert.Equal(t, "[REDACTED]", audits[0]["access_token"],
		"deny-list 命中即遮蔽，不叠加邮箱脱敏")
	assert.NotContains(t, audits[0]["access_token"], "example.com", "不得泄漏邮箱域名")
}

// TestAudit_RedactAlsoAppliesToWith 验证 redactCore.With 拦截预置字段：
// 若调用方通过 l.With(zap.String("password", ...)) 把敏感字段挂在子 logger 上，
// 后续每条日志都会带上该字段——redactCore.With 必须在挂载时就 redact，
// 否则每条日志都要 Write 时才发现，且 ce.AddCore 后 With 已固化无法拦截。
func TestAudit_RedactAlsoAppliesToWith(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("redact-with"),
	)
	require.NoError(t, err)
	defer cleanup()

	child := logger.L().With(zap.String("password", "preset-secret"))
	child.Info("biz_msg")
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "redact-with_log.json"))
	require.Len(t, rows, 1)
	assert.Equal(t, "[REDACTED]", rows[0]["password"],
		"With 预置字段必须被 redact")
}
