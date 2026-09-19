package logger

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// emailRe 匹配日志中的邮箱形状子串（GC46 PII 脱敏的目标形态）。
// local 仅接受「字母 / 数字 / . _ % + -」（含非 ASCII 字母，兼容 EAI 邮箱），
// 不收任何标点，避免把 `user:x@b.com` 的 `user:x`、`a@b.com,c@d.com` 的逗号吞进 local。
var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-\p{L}\p{N}]+@[A-Za-z0-9\-\p{L}\p{N}]+(\.[A-Za-z0-9\-\p{L}\p{N}]+)*`)

// 审计消息名（GC46 分流判据：Filebeat 按 msg 路由到 logs-audit-*）：
// 取值必须与 configs/filebeat.yml 及 helm 内嵌副本的 when.equals 一致（INF8）。
const (
	auditLogMessage     = "audit"
	auditFailureMessage = "audit_failure"
)

// redactedPlaceholder 命中 deny-list 后的替代值（保留 key 名以便定位泄漏点）。
const redactedPlaceholder = "[REDACTED]"

// sensitiveKeyExact 是 GC46「禁止入日志字段」清单在 logger 层的兜底 deny-list（精确匹配部分），
// case-insensitive。命中即整字段替换为 [REDACTED]。
//
// 设计取舍：不用「子串包含」匹配，避免误伤 token_id / password_updated_at /
// otp_expires_at 等标识符与时间戳字段——GC46 禁止的是凭据值本身，不是其标识符。
// 派生字段名（如 user_password / access_token）走 sensitiveKeySuffixes 后缀匹配。
//
// 说明：应用层仍应自律不把这些字段传进日志；此处仅为兜底，不代替契约约束。
// 已核对本仓现有 AuditWithFields 与 jwtx/rotation.go 里的 key（sales_id / operator_id /
// field / role / caller_service / token_id / user_id 等）均不命中，无误伤。
var sensitiveKeyExact = map[string]struct{}{
	// 口令 / OTP
	"password": {}, "passwd": {}, "pwd": {},
	"otp": {}, "otp_code": {}, "verification_code": {}, "verify_code": {},
	// token 类（含 access_token / refresh_token / pay_token / id_token / jwt / bearer）
	"token": {}, "jwt": {}, "bearer": {},
	"access_token": {}, "refresh_token": {}, "id_token": {}, "pay_token": {},
	// 请求头载体（最常见的误传形态：JWT 原样落盘 / 会话 cookie 泄漏）
	"authorization": {}, "cookie": {}, "set_cookie": {},
	// 通用 secret / credential
	"secret": {}, "credential": {}, "credentials": {},
	"client_secret": {}, "api_secret": {},
	// 私钥 / 证书 PEM
	"private_key": {}, "privkey": {}, "privatekey": {},
	"key_pem": {}, "cert_pem": {},
	// API / S3 / SMTP 凭据
	"api_key": {}, "apikey": {},
	"access_key": {}, "secret_key": {},
	"aws_access_key_id": {}, "aws_secret_access_key": {},
	"s3_access_key": {}, "s3_secret_key": {},
	"smtp_password": {}, "smtp_pass": {}, "smtp_auth": {},
}

// sensitiveKeySuffixes 后缀匹配（case-insensitive）：xxx_password / xxx_token 等派生字段名。
// 只匹配后缀不匹配子串，避免误伤 token_id / password_updated_at / otp_expires_at 等
// 标识符与时间戳字段。
var sensitiveKeySuffixes = []string{
	"_password", "_passwd", "_pwd",
	"_secret",
	"_token",
	"_jwt",
	"_otp", "_otp_code", "_verification_code",
	"_api_key", "_apikey",
	"_access_key", "_secret_key",
	"_private_key", "_privkey",
	"_pem",
	"_credential", "_credentials",
	"_bearer",
}

// MaskEmail 按 GC46 / L21 口径对字符串中的邮箱做脱敏：保留 local 首字符与完整域名（a***@b.com）。
// 无邮箱子串时原样返回；应用日志（非审计路径）需脱敏时直接复用本函数。
func MaskEmail(s string) string {
	return emailRe.ReplaceAllStringFunc(s, maskLocalPart)
}

// maskLocalPart 对单个邮箱匹配做 a***@b.com 形式脱敏（rune 安全，避免截断多字节首字符）。
// 用 strings.Cut + utf8.DecodeRuneInString：相比 []rune(local)[0] 全量转 rune slice 零分配。
func maskLocalPart(mail string) string {
	local, domain, found := strings.Cut(mail, "@")
	if !found || local == "" || domain == "" {
		return mail
	}
	r, _ := utf8.DecodeRuneInString(local)
	return string(r) + "***@" + domain
}

// lowerASCII 仅折叠 ASCII 大写字母（'A'-'Z' → 'a'-'z'）：字段 key 按约定为 ASCII
// 标识符，deny-list 本身也全为 ASCII，无需 unicode 完整大小写语义。isSensitiveKey
// 处于每条日志每个字段的必经热路径，相比 strings.ToLower 省去逐 rune 的
// unicode.ToLower 表查找（CPU）；无大写时原样返回零分配，有大写时一次分配。
func lowerASCII(s string) string {
	hasUpper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return s
	}
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// isSensitiveKey 判断 field key 是否命中 GC46 deny-list：大小写不敏感的精确匹配
// 或后缀匹配（避免子串包含误伤 token_id / password_updated_at 等标识符/时间戳字段）。
func isSensitiveKey(key string) bool {
	lower := lowerASCII(key)
	if _, ok := sensitiveKeyExact[lower]; ok {
		return true
	}
	for _, s := range sensitiveKeySuffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}

// redactField 若 key 命中 deny-list 则整字段替换为 [REDACTED]（类型统一成 StringType），
// 否则原样返回。deny-list 优先于邮箱脱敏——命中即遮蔽，不再暴露原值形态。
func redactField(f zapcore.Field) zapcore.Field {
	if !isSensitiveKey(f.Key) {
		return f
	}
	return zapcore.Field{
		Key:    f.Key,
		Type:   zapcore.StringType,
		String: redactedPlaceholder,
	}
}

// redactFields 批量 redact；fast path：无命中时原样返回，避免热路径分配。
func redactFields(fields []zapcore.Field) []zapcore.Field {
	hit := false
	for _, f := range fields {
		if isSensitiveKey(f.Key) {
			hit = true
			break
		}
	}
	if !hit {
		return fields
	}
	out := make([]zapcore.Field, len(fields))
	for i, f := range fields {
		out[i] = redactField(f)
	}
	return out
}

// redactCore 在 core 树内层（贴着 ioCore）拦截 Write / With，对 GC46 deny-list
// 命中的字段做兜底遮蔽；置于 auditFilterCore 内层保证 msg 分流与级别过滤仍由
// auditFilterCore.Check + ioCore.Check 处理（redactCore 不改变分流语义）。
type redactCore struct {
	zapcore.Core
}

// With 保留 redact 包装并对预置字段立即生效（防止 l.With(zap.String("password", ...)) 绕过）。
func (c redactCore) With(fields []zapcore.Field) zapcore.Core {
	return redactCore{Core: c.Core.With(redactFields(fields))}
}

// Check 委托内层 core 做级别判定；命中后 AddCore(c) 让 Write 走到 redactCore.Write。
func (c redactCore) Check(ent zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(ent.Level) {
		return ce.AddCore(ent, c)
	}
	return ce
}

// Write 对每条日志的字段做 deny-list 兜底后再交给内层 core 编码落盘。
func (c redactCore) Write(ent zapcore.Entry, fields []zapcore.Field) error {
	return c.Core.Write(ent, redactFields(fields))
}

// Audit logs an audit event at info level with user, action, resource, and result.
// 字符串字段统一按 GC46 做邮箱脱敏（审计落 365 天索引）；msg 固定 auditLogMessage，
// 由 auditFilterCore 分流到固定 Info 门槛的审计 core，不受 LOG_LEVEL 影响。
func Audit(l *zap.Logger, userID, action, resource, result string) {
	l.Info(auditLogMessage, auditFields(userID, action, resource, result, nil)...)
}

// AuditFailure logs a failed audit event at warn level.
func AuditFailure(l *zap.Logger, userID, action, resource, result string) {
	l.Warn(auditFailureMessage, auditFields(userID, action, resource, result, nil)...)
}

// AuditWithFields logs an audit event with additional structured fields.
// extra 字段先按 GC46 deny-list 兜底遮蔽，再对字符串形态做邮箱脱敏（覆盖
// StringType / StringerType / ErrorType / ByteStringType；ReflectType /
// *MarshalerType 因无法安全反序列化暂不覆盖，调用方须自律不塞邮箱）。
func AuditWithFields(l *zap.Logger, userID, action, resource, result string, fields ...zap.Field) {
	l.Info(auditLogMessage, auditFields(userID, action, resource, result, fields)...)
}

// auditFields 组装审计字段（L17 四字段名固定：user_id / action / resource / result），
// 并对全部字符串取值做 GC46 邮箱脱敏；附加字段先经 deny-list redact，再做类型分派脱敏。
func auditFields(userID, action, resource, result string, extra []zap.Field) []zap.Field {
	fields := make([]zap.Field, 0, 4+len(extra))
	fields = append(fields,
		zap.String("user_id", MaskEmail(userID)),
		zap.String("action", MaskEmail(action)),
		zap.String("resource", MaskEmail(resource)),
		zap.String("result", MaskEmail(result)),
	)
	for _, f := range extra {
		fields = append(fields, maskField(redactField(f)))
	}
	return fields
}

// maskField 对可能承载邮箱的字段类型统一脱敏（GC46 PII）：
//   - StringType：直接对 String 做 MaskEmail
//   - StringerType：调用 String() 后脱敏，转成 StringType 落盘（丢失 Stringer 语义可接受）
//   - ErrorType：调用 Error() 后脱敏，转成 StringType 落盘
//   - ByteStringType：转 string 后脱敏
//   - ReflectType / *MarshalerType：结构复杂，无法安全反序列化，暂原样保留；调用方须
//     自律不将邮箱塞进 Any/Reflect 字段（该限制在 doc comment 中显式声明，避免误期）。
func maskField(f zapcore.Field) zapcore.Field {
	switch f.Type {
	case zapcore.StringType:
		if masked := MaskEmail(f.String); masked != f.String {
			return zap.String(f.Key, masked)
		}
	case zapcore.StringerType:
		if s, ok := f.Interface.(fmt.Stringer); ok {
			str := s.String()
			if masked := MaskEmail(str); masked != str {
				return zap.String(f.Key, masked)
			}
		}
	case zapcore.ErrorType:
		if err, ok := f.Interface.(error); ok {
			str := err.Error()
			if masked := MaskEmail(str); masked != str {
				return zap.String(f.Key, masked)
			}
		}
	case zapcore.ByteStringType:
		if b, ok := f.Interface.([]byte); ok {
			str := string(b)
			if masked := MaskEmail(str); masked != str {
				return zap.String(f.Key, masked)
			}
		}
	}
	return f
}
