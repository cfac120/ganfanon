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
	"go.uber.org/zap/zapcore"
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

// TestMaskEmail verifies 脱敏口径：保留 local 首字符与完整域名（a***@b.com）。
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

// TestAudit_MasksEmails verifies 审计三类 API 的字符串字段统一脱敏，
// 且四字段名与级别（Info / Warn）不变。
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

// TestAudit_BypassesLogLevelFilter verifies 审计独立于 LOG_LEVEL：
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
		zap.String("signature_id", "sig-uuid-123"), // 标识符（同 token_id 先例），不得被 signature 精确键误伤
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
	assert.Equal(t, "sig-uuid-123", row["signature_id"], "signature_id 是标识符不得被 signature 精确键误伤")
}

// TestAudit_RedactsSensitiveKeys verifies deny-list 兜底：调用方误传 password / token /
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
		zap.String("signature", "MEUCIQDfoo+base64signature"),  // 精确匹配（GC46 / CT1 / CT4）
		zap.String("client_signature", "MEUCIQDbar"),           // _signature 后缀匹配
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
		"client_secret", "api_key", "private_key", "signature", "client_signature",
		"aws_secret_key", "smtp_password",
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
		zap.String("user", "buyer@example.com"), // 非敏感 key，业务侧不做邮箱脱敏（邮箱脱敏是审计路径口径）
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
// 承载字符串的类型（PII）：调用方常见的 zap.Error(fmt.Errorf("... %s ...", email)) /
// zap.Stringer(...) / zap.ByteString(...) 都能被脱敏，堵住 PII 泄漏向量。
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

// mustJSON 把任意值序列化为字符串（供「整行不得出现某凭据」类断言使用）。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// TestBusinessLog_StripsURLCredentials 验证「WS URL 的 token 参数禁止入日志」的兜底：
// url 类字段落盘前剥离整个 query string（与采集层 configs/filebeat.yml 的 gsub 同口径）。
// 采集层只在入库前剥离，落盘文件与采集管道里的原文不受其保护，故应用层先剥一次。
func TestBusinessLog_StripsURLCredentials(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("url-strip"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().Info("ws_handshake",
		zap.String("url", "/ws/chat?token=eyJhbGciOiJIUzI1NiJ9.JWT-SECRET"),
		zap.String("path", "/api/v1/orders?access_token=ya29.AAAA&x=1"),
		// 反向断言：以下三者均不得被改写
		zap.String("url_noquery", "/ws/chat"),
		zap.String("path_plain", "./config.yaml"),
		zap.String("url_hint", "/ws/chat?token=keep-me"),
	)
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "url-strip_log.json"))
	require.Len(t, rows, 1)
	row := rows[0]
	assert.Equal(t, "/ws/chat", row["url"], "query string 必须被剥离")
	assert.Equal(t, "/api/v1/orders", row["path"], "query string 必须被剥离")
	assert.Equal(t, "/ws/chat", row["url_noquery"])
	assert.Equal(t, "./config.yaml", row["path_plain"])
	assert.Equal(t, "/ws/chat?token=keep-me", row["url_hint"],
		"key 不在形态规则集合内（url_hint ≠ url）时不得改写")

	encoded := mustJSON(t, row)
	for _, raw := range []string{"JWT-SECRET", "ya29.AAAA"} {
		assert.NotContains(t, encoded, raw, "凭据不得出现在落盘日志中")
	}
}

// TestAudit_StripsURLCredentials 验证审计路径同样剥离 URL 内嵌凭据（审计链留存 365 天）。
func TestAudit_StripsURLCredentials(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("url-audit"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.AuditWithFields(logger.L(), "U-1", "ws_connect", "ws:-", "success",
		zap.String("url", "/ws/chat?token=eyJhbGciOi.AUDIT-JWT-SECRET"),
		zap.String("referer", "https://x.example.com/?jwt=LEAK"),
	)
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "url-audit_audit.json"))
	require.Len(t, rows, 1)
	assert.Equal(t, "/ws/chat", rows[0]["url"])
	assert.Equal(t, "https://x.example.com/", rows[0]["referer"])

	encoded := mustJSON(t, rows[0])
	assert.NotContains(t, encoded, "AUDIT-JWT-SECRET")
	assert.NotContains(t, encoded, "LEAK")
}

// TestBusinessLog_StripsURLCredentials_OnWithFields 验证形态规则也覆盖 l.With 预置字段
// （redactCore.With 与 Write 两条路径都过 stripURLCredentials）。
func TestBusinessLog_StripsURLCredentials_OnWithFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("url-with"),
	)
	require.NoError(t, err)
	defer cleanup()

	logger.L().With(zap.String("url", "/ws/chat?token=PRESET-SECRET")).Info("ws")
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "url-with_log.json"))
	require.Len(t, rows, 1)
	assert.Equal(t, "/ws/chat", rows[0]["url"], "预置字段同样必须剥离")
	assert.NotContains(t, mustJSON(t, rows[0]), "PRESET-SECRET")
}

// panickingStringer 的 String() 必定 panic：模拟第三方类型在日志字段编码时炸掉。
type panickingStringer struct{}

func (panickingStringer) String() string { panic("boom in String()") }

// panickingObjectMarshaler 的 MarshalLogObject 必定 panic（zap.Object / zap.Inline 路径）。
type panickingObjectMarshaler struct{}

func (panickingObjectMarshaler) MarshalLogObject(zapcore.ObjectEncoder) error {
	panic("boom in MarshalLogObject()")
}

// TestAudit_MasksFieldWhenCallerCodePanics 验证：审计脱敏会调用调用方提供的
// String()/MarshalLogObject()，其 panic 不得冒泡到业务请求，且该字段被遮蔽
// （脱敏失败不放行原值）——项目口径：checker panic 一律 recover，不逃逸终止进程。
func TestAudit_MasksFieldWhenCallerCodePanics(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("panic-mask"),
	)
	require.NoError(t, err)
	defer cleanup()

	var logged bool
	require.NotPanics(t, func() {
		logger.AuditWithFields(logger.L(), "U-1", "op", "user:U-1", "success",
			zap.Stringer("stringer_panic", panickingStringer{}),
			zap.Object("object_panic", panickingObjectMarshaler{}),
			zap.Inline(panickingObjectMarshaler{}),
			zap.Error(panickingError{}),
			zap.String("safe", "buyer@example.com"),
		)
		logged = true
	})
	require.True(t, logged)
	_ = logger.L().Sync()

	rows := readJSONLines(t, filepath.Join(dir, "panic-mask_audit.json"))
	require.Len(t, rows, 1)
	row := rows[0]
	for _, k := range []string{"stringer_panic", "object_panic", "_inline", "error"} {
		assert.Equalf(t, "[REDACTED]", row[k], "字段 %s 编码 panic 后必须被遮蔽", k)
	}
	// 脱敏失败不得牵连同条日志的其它字段
	assert.Equal(t, "b***@example.com", row["safe"], "相邻字段仍应正常脱敏")
}

// panickingError 的 Error() 必定 panic（zap.Error 路径）。
type panickingError struct{}

func (panickingError) Error() string { panic("boom in Error()") }

// TestPseudonymize 验证确定性伪匿名：HMAC-SHA256(pepper, lower(trim(s))) 截 24 hex。
// 期望值为独立预计算的固定向量，锁算法与截断口径，防止实现漂移。
func TestPseudonymize(t *testing.T) {
	t.Setenv("AUDIT_PSEUDO_PEPPER", "unit-test-pepper")

	assert.Equal(t, "30637597201d9b6410d40a87", logger.Pseudonymize("user@example.com"),
		"固定向量：算法 / pepper / 截断口径任一漂移即失败")
	// 归一化：大小写与首尾空白不影响结果（同一标识符恒等，跨来源聚合的前提）
	assert.Equal(t, "30637597201d9b6410d40a87", logger.Pseudonymize("USER@Example.COM "))
	// 空串原样返回（审计调用方不因空值产生哈希歧义）
	assert.Equal(t, "", logger.Pseudonymize(""))
	// 确定性：同输入重复调用恒等
	assert.Equal(t, logger.Pseudonymize("user@example.com"), logger.Pseudonymize("user@example.com"))
}

// TestPseudonymize_FallbackWithoutPepper 验证 pepper 未设置时的回退口径：
// 降级为 MaskEmail + WARN once（可用性优先），不阻断审计落盘。
func TestPseudonymize_FallbackWithoutPepper(t *testing.T) {
	t.Setenv("AUDIT_PSEUDO_PEPPER", "")
	assert.Equal(t, "u***@example.com", logger.Pseudonymize("user@example.com"))
}

// structuredUser 承载 ObjectMarshaler（zap.Object / zap.Inline）与 Reflect（zap.Any）两条路径。
type structuredUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

func (u structuredUser) MarshalLogObject(enc zapcore.ObjectEncoder) error {
	enc.AddString("id", u.ID)
	enc.AddString("email", u.Email)
	return nil
}

type structuredUsers []structuredUser

func (us structuredUsers) MarshalLogArray(arr zapcore.ArrayEncoder) error {
	for _, u := range us {
		if err := arr.AppendObject(u); err != nil {
			return err
		}
	}
	return nil
}

// TestAudit_MasksStructuredFields 验证「全部字符串取值自动脱敏」在复合字段上不漏：
// Reflect / Object / Inline / Array / Binary 五条承载路径内嵌的邮箱均须脱敏。
func TestAudit_MasksStructuredFields(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("structured"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	logger.AuditWithFields(l, "U-1", "op", "user:U-1", "success",
		zap.Any("reflect_field", structuredUser{ID: "U-9", Email: "buyer@example.com"}),
		zap.Object("object_field", structuredUser{ID: "U-8", Email: "c@example.com"}),
		zap.Inline(structuredUser{ID: "U-7", Email: "d@example.com"}),
		zap.Array("array_field", structuredUsers{{ID: "U-6", Email: "e@example.com"}}),
		zap.Binary("binary_field", []byte("token-for-f@example.com")),
	)
	_ = l.Sync()

	row := readJSONLines(t, filepath.Join(dir, "structured_audit.json"))[0]
	for _, k := range []string{"reflect_field", "object_field", "array_field", "binary_field"} {
		require.IsTypef(t, "", row[k], "%s 应被降级为字符串承载脱敏结果，实际 %T", k, row[k])
	}
	assert.Contains(t, row["reflect_field"], "b***@example.com")
	assert.Contains(t, row["object_field"], "c***@example.com")
	assert.Contains(t, row["array_field"], "e***@example.com")
	// Binary 走 string 形态：整个 local（token-for-f）被折叠为首字符，域名单独保留
	assert.Equal(t, "t***@example.com", row["binary_field"])
	// zap.Inline 无 key：脱敏后统一挂到固定承载键 _inline 下（不落空字符串字段名）
	assert.Contains(t, row["_inline"], "d***@example.com")

	encoded, err := json.Marshal(row)
	require.NoError(t, err)
	for _, raw := range []string{"buyer@example.com", "c@example.com", "d@example.com", "e@example.com", "token-for-f@example.com"} {
		assert.NotContains(t, string(encoded), raw, "复合字段不得泄漏原始邮箱")
	}
	assert.NotContains(t, string(encoded), `"":`, "不得落出空字符串字段名")
}

// TestAudit_StructuredFieldsConservativeFallback 验证复合字段兜底的保守分支：
// 序列化失败（chan）或摊平后仍残留 '@'（非邮箱形状）时整字段替换为 [REDACTED]，
// 宁可遮蔽也不让未脱敏的 PII 落盘；无邮箱痕迹时保持原类型不降级。
func TestAudit_StructuredFieldsConservativeFallback(t *testing.T) {
	logger.Reset()
	dir := t.TempDir()
	cleanup, err := logger.New(
		logger.WithMode("development"),
		logger.WithLogDir(dir),
		logger.WithServiceName("fallback"),
	)
	require.NoError(t, err)
	defer cleanup()

	l := logger.L()
	logger.AuditWithFields(l, "U-1", "op", "user:U-1", "success",
		zap.Any("chan_field", make(chan int)),    // json 不可序列化 → 遮蔽
		zap.Reflect("at_field", "not-an-email@"), // '@' 残留但形状不匹配 → 遮蔽
		// 无邮箱痕迹 → 原样保留（不降级为字符串）
		zap.Any("plain_field", structuredUser{ID: "U-10"}),
	)
	_ = l.Sync()

	row := readJSONLines(t, filepath.Join(dir, "fallback_audit.json"))[0]
	assert.Equal(t, "[REDACTED]", row["chan_field"], "序列化失败必须遮蔽")
	assert.Equal(t, "[REDACTED]", row["at_field"], "残留 '@' 必须遮蔽")
	plain, ok := row["plain_field"].(map[string]any)
	require.Truef(t, ok, "无邮箱痕迹的复合字段不应被降级为字符串，实际 %T", row["plain_field"])
	assert.Equal(t, "U-10", plain["id"])
}
