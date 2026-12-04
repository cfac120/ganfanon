package logger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// emailRe 匹配日志中的邮箱形状子串（PII 脱敏的目标形态）。
// local 仅接受「字母 / 数字 / . _ % + -」（含非 ASCII 字母，兼容 EAI 邮箱），
// 不收任何标点，避免把 `user:x@b.com` 的 `user:x`、`a@b.com,c@d.com` 的逗号吞进 local。
var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-\p{L}\p{N}]+@[A-Za-z0-9\-\p{L}\p{N}]+(\.[A-Za-z0-9\-\p{L}\p{N}]+)*`)

// 审计消息名（分流判据：Filebeat 按 msg 路由到 logs-audit-*）：
// 取值必须与 configs/filebeat.yml 及 helm 内嵌副本的 when.equals 一致。
const (
	auditLogMessage     = "audit"
	auditFailureMessage = "audit_failure"
)

// redactedPlaceholder 命中 deny-list 后的替代值（保留 key 名以便定位泄漏点）。
const redactedPlaceholder = "[REDACTED]"

// 审计字段的固定取值（L18 / L26）：resource 无归属与 user_id 未认证时恒 "-"，禁留空；
// ResultSuccess / ResultFailed / ResultRejected 是审计 result 的通用取值。
// 各服务以常量别名引用，不散落同值字面量。
const (
	AuditResourceNone  = "-"
	AuditUserAnonymous = "-"
	ResultSuccess      = "success"
	ResultFailed       = "failed"
	ResultRejected     = "rejected"
)

// sensitiveKeyExact 是「禁止入日志字段」清单在 logger 层的兜底 deny-list（精确匹配部分），
// case-insensitive。命中即整字段替换为 [REDACTED]。
//
// 设计取舍：不用「子串包含」匹配，避免误伤 token_id / password_updated_at /
// otp_expires_at 等标识符与时间戳字段——禁止的是凭据值本身，不是其标识符。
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
	// 客户数字签名值（含 base64 / hex 形态；可被重放于同一 document_hash，GC46 / CT1 / CT4）
	"signature": {},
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
	"_signature",
}

// MaskEmail 对字符串中的邮箱做脱敏：保留 local 首字符与完整域名（a***@b.com）。
// 无邮箱子串时原样返回；应用日志（非审计路径）需脱敏时直接复用本函数。
//
// 先 MatchString 短路：ReplaceAllStringFunc 即使无匹配也会走一遍 replaceAll 并
// 复制全串（stdlib regexp.go 的 `buf = append(buf, src…)` + `string(b)` 共 2 次分配）。
// 审计每条固定 4 次 + 每个附加字符串字段 1 次，短路可省掉无匹配时的分配。
func MaskEmail(s string) string {
	if !emailRe.MatchString(s) {
		return s
	}
	return emailRe.ReplaceAllStringFunc(s, maskLocalPart)
}

// pseudoWarnOnce 确保 pepper 缺失的回退提示只 WARN 一次（每条审计都告警等于刷屏）。
var pseudoWarnOnce sync.Once

// Pseudonymize 对标识符字符串（典型为邮箱）做确定性伪匿名：审计 `user_id`
// 在拿不到内部 UUID 时的承载形态（如登录失败的未知邮箱、注册路径 UUID 预生成前的
// 销售分配）。HMAC-SHA256(pepper, lower(trim(s))) 截取 24 位小写 hex：
//   - 确定性：同一标识符跨调用 / 跨进程 / 跨服务恒等——按账号聚合失败次数、
//     跨时间关联、拿 DB 候选邮箱反查（逐个 hash 比对）全部可用，审计能力不因脱敏失守；
//   - 不可逆：无 pepper 无法还原，也不泄露 MaskEmail 会保留的域名等部分信息；
//
// pepper 取 `AUDIT_PSEUDO_PEPPER`；未设置时回退 MaskEmail 并 WARN 一次
// （审计可用性优先；生产环境应显式注入，使伪匿名口径生效）。
// 不改变「PII 脱敏唯一实现 = MaskEmail」口径：本函数是伪匿名化，不是脱敏，
// 仅供审计 user_id 场景显式调用，应用日志兜底仍走 MaskEmail。
func Pseudonymize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	pepper := os.Getenv("AUDIT_PSEUDO_PEPPER")
	if pepper == "" {
		pseudoWarnOnce.Do(func() {
			if l := currentLogger(); l != nil {
				l.Warn("pkg/logger: AUDIT_PSEUDO_PEPPER 未设置，审计 user_id 回退 MaskEmail（L26 回退口径）")
			}
		})
		return MaskEmail(s)
	}
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(s))
	return hex.EncodeToString(mac.Sum(nil))[:24]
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

// isSensitiveKey 判断 field key 是否命中 deny-list：大小写不敏感的精确匹配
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

// redactField 先按 URL 形态规则剥离 query string，再对 key 命中 deny-list 的字段整字段
// 替换为 [REDACTED]（类型统一成 StringType）；未命中则原样返回。
// deny-list 优先于邮箱脱敏——命中即遮蔽，不再暴露原值形态。
func redactField(f zapcore.Field) zapcore.Field {
	f = stripURLCredentials(f)
	if !isSensitiveKey(f.Key) {
		return f
	}
	return zapcore.Field{
		Key:    f.Key,
		Type:   zapcore.StringType,
		String: redactedPlaceholder,
	}
}

// urlCredentialKeys 是「URL 内嵌凭据」形态规则的适用字段 key（禁止 WS URL 的
// `token` 参数入日志）：这些字段的 query string 一律剥离后再落盘。
// 采集层（configs/filebeat.yml 的 gsub）只在**入库前**剥离，落盘文件与采集管道里的
// 原文不受其保护，故应用层先剥一次。
var urlCredentialKeys = map[string]struct{}{
	"url": {}, "uri": {}, "path": {}, "referer": {}, "location": {}, "ws_url": {},
}

// needsURLCredentialStrip 判断该字段是否会因 URL 形态规则被改写（用于 redactFields 的 fast path）。
func needsURLCredentialStrip(f zapcore.Field) bool {
	if _, ok := urlCredentialKeys[lowerASCII(f.Key)]; !ok || f.Type != zapcore.StringType {
		return false
	}
	return strings.Contains(f.String, "?")
}

// stripURLCredentials 形态规则：url 类字段剥离整个 query string。
// 与采集层 gsub 同口径（`\?.*$` 全量剥离而非逐参数挑选），宁可少信息也不漏凭据。
// 只处理字符串形态——非字符串（Reflect/Object 等）无法安全改写，调用方须自律。
func stripURLCredentials(f zapcore.Field) zapcore.Field {
	if !needsURLCredentialStrip(f) {
		return f
	}
	base, _, _ := strings.Cut(f.String, "?")
	return zap.String(f.Key, base)
}

// redactFields 批量 redact；fast path：无命中时原样返回，避免热路径分配。
func redactFields(fields []zapcore.Field) []zapcore.Field {
	hit := false
	for _, f := range fields {
		if isSensitiveKey(f.Key) || needsURLCredentialStrip(f) {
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

// redactCore 在 core 树内层（贴着 ioCore）拦截 Write / With，对 deny-list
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
// 字符串字段统一做邮箱脱敏（审计落 365 天索引）；msg 固定 auditLogMessage，
// 由 auditFilterCore 分流到固定 Info 门槛的审计 core，不受 LOG_LEVEL 影响。
func Audit(l *zap.Logger, userID, action, resource, result string) {
	l.Info(auditLogMessage, auditFields(userID, action, resource, result, nil)...)
}

// AuditFailure logs a failed audit event at warn level.
func AuditFailure(l *zap.Logger, userID, action, resource, result string) {
	l.Warn(auditFailureMessage, auditFields(userID, action, resource, result, nil)...)
}

// AuditFailureWithFields logs a failed audit event at warn level with additional
// structured fields（E11：gRPC 出站未登记码兜底处的 WARN 审计须携带原始 error；
// 与 AuditWithFields 同一条 auditFields 装配链，附加字段先 deny-list redact 再脱敏）。
func AuditFailureWithFields(l *zap.Logger, userID, action, resource, result string, fields ...zap.Field) {
	l.Warn(auditFailureMessage, auditFields(userID, action, resource, result, fields)...)
}

// AuditWithFields logs an audit event with additional structured fields.
// extra 字段先按 deny-list 兜底遮蔽，再对字符串形态做邮箱脱敏（覆盖
// StringType / StringerType / ErrorType / ByteStringType / BinaryType 与
// ReflectType / Object·Inline·ArrayMarshalerType 的保守兜底，见 maskField）。
func AuditWithFields(l *zap.Logger, userID, action, resource, result string, fields ...zap.Field) {
	l.Info(auditLogMessage, auditFields(userID, action, resource, result, fields)...)
}

// auditFields 组装内部 audit_id 与四个业务审计字段，并对全部字符串取值做邮箱脱敏。
// audit_id 由本包生成，调用方同名字段不得覆盖；附加字段先经 deny-list redact，再做类型分派脱敏。
func auditFields(userID, action, resource, result string, extra []zap.Field) []zap.Field {
	fields := make([]zap.Field, 0, 5+len(extra))
	fields = append(fields,
		zap.String("audit_id", uuid.NewString()),
		zap.String("user_id", MaskEmail(userID)),
		zap.String("action", MaskEmail(action)),
		zap.String("resource", MaskEmail(resource)),
		zap.String("result", MaskEmail(result)),
	)
	for _, f := range extra {
		if f.Key == "audit_id" {
			continue
		}
		fields = append(fields, maskFieldSafe(redactField(f)))
	}
	return fields
}

// warnFieldPanicOnce 保证「字段编码 panic」这类运维信号只 WARN 一次（每条审计都告警等于刷屏），
// 与 pseudoWarnOnce 同风格。
var warnFieldPanicOnce sync.Once

// warnFieldPanic 记录字段编码 panic。panic 值本身可能是会 panic 的 Stringer/Error
// （zap 的 String / Error / Reflect 编码都会调它们），故这里再包一层 recover：
// 记录动作本身绝不允许反过来打断业务流程。Once 已消耗即不再复报。
func warnFieldPanic(field string, r any) {
	defer func() { _ = recover() }()
	warnFieldPanicOnce.Do(func() {
		if l := currentLogger(); l != nil {
			l.Warn("pkg/logger: 审计字段编码 panic，该字段已遮蔽（脱敏失败不放行原值）",
				zap.String("field", field), zap.String("panic", fmt.Sprintf("%v", r)))
		}
	})
}

// maskFieldSafe 在**单字段粒度**兜住调用方代码的 panic：审计是旁路信号，不应让第三方
// String() / Error() / MarshalLogObject() / MarshalLogArray() / 自定义 MarshalJSON 的
// panic 冒泡到业务请求（项目口径：checker panic 一律 recover 并记 WARN，不逃逸终止进程）。
// 脱敏失败时**遮蔽该字段**而非放行原值——宁可丢字段，不可泄漏 PII。
func maskFieldSafe(f zapcore.Field) (out zapcore.Field) {
	defer func() {
		if r := recover(); r != nil {
			out = redactedFor(f)
			warnFieldPanic(f.Key, r)
		}
	}()
	return maskField(f)
}

// maskField 对承载字符串的字段类型统一脱敏（PII）：
//   - StringType：直接对 String 做 MaskEmail
//   - StringerType：调用 String() 后脱敏，转成 StringType 落盘（丢失 Stringer 语义可接受）
//   - ErrorType：调用 Error() 后脱敏，转成 StringType 落盘
//   - ByteStringType / BinaryType：转 string 后脱敏
//   - ReflectType / Object·Inline·ArrayMarshalerType：走 maskStructuredField 保守兜底
//     （要求「全部字符串取值」自动脱敏，复合字段内嵌的邮箱不得绕过）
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
	case zapcore.BinaryType, zapcore.ReflectType,
		zapcore.ObjectMarshalerType, zapcore.InlineMarshalerType, zapcore.ArrayMarshalerType:
		return maskStructuredField(f)
	}
	return f
}

// structuredArrayKey 是 ArrayMarshalerType 摊平进 MapObjectEncoder 时的占位键
// （MarshalLogArray 只接受 encoder，不接受 key，故需一层包装）。
const structuredArrayKey = "_array"

// structuredInlineKey 是 InlineMarshalerType 降级为字符串字段时的固定承载键：
// zap.Inline 语义忽略 key（其 Key 恒为空），若沿用空 key 会在 JSON 里落出 "" 字段名
// （ES dynamic mapping 会多出一个空名字段），故统一改挂到该固定键下。
const structuredInlineKey = "_inline"

// carryKey 返回该字段「降级为字符串字段」时的承载键：zap.Inline 语义忽略 key
// （其 Key 恒为空），沿用会在 JSON 里落出 "" 字段名（ES dynamic mapping 会多出一个
// 空名字段），故归一化到 structuredInlineKey。
func carryKey(f zapcore.Field) string {
	if f.Type == zapcore.InlineMarshalerType {
		return structuredInlineKey
	}
	return f.Key
}

// redactedFor 返回该字段的遮蔽形态（统一成 StringType 的 [REDACTED]）。
// 归一化承载键，使「deny-list 命中 / 序列化失败 / 调用方代码 panic」三条遮蔽路径一致。
func redactedFor(f zapcore.Field) zapcore.Field {
	return zap.String(carryKey(f), redactedPlaceholder)
}

// maskStructuredField 对无法直接取字符串的复合字段做保守兜底：
// 能安全摊平为 JSON 时按摊平结果脱敏；摊平失败、或摊平结果仍含 '@'（邮箱形状
// 不被 emailRe 识别，无法保证已脱敏）时整字段替换为 [REDACTED]——审计链留存
// 365 天，宁可遮蔽也不让未脱敏的 PII 落盘。
// 未命中邮箱时原样返回（保留原字段类型，不做无谓降级）。
//
// 代价：复合字段每次都要序列化一次（审计路径专用，非业务日志热路径）。
func maskStructuredField(f zapcore.Field) zapcore.Field {
	s, err := structuredFieldToString(f)
	if err != nil {
		return redactedFor(f)
	}
	if masked := MaskEmail(s); masked != s {
		return zap.String(carryKey(f), masked)
	}
	if strings.ContainsRune(s, '@') {
		return redactedFor(f)
	}
	return f
}

// structuredFieldToString 把复合字段取值摊平成文本，供脱敏匹配。
func structuredFieldToString(f zapcore.Field) (string, error) {
	switch f.Type {
	case zapcore.BinaryType:
		b, ok := f.Interface.([]byte)
		if !ok {
			return "", errors.New("binary field does not carry []byte")
		}
		return string(b), nil
	case zapcore.ArrayMarshalerType:
		arr, ok := f.Interface.(zapcore.ArrayMarshaler)
		if !ok {
			return "", errors.New("array field does not carry ArrayMarshaler")
		}
		enc := zapcore.NewMapObjectEncoder()
		if err := enc.AddArray(structuredArrayKey, arr); err != nil {
			return "", err
		}
		return marshalFieldJSON(enc.Fields[structuredArrayKey])
	case zapcore.ObjectMarshalerType, zapcore.InlineMarshalerType:
		obj, ok := f.Interface.(zapcore.ObjectMarshaler)
		if !ok {
			return "", errors.New("object field does not carry ObjectMarshaler")
		}
		enc := zapcore.NewMapObjectEncoder()
		if err := obj.MarshalLogObject(enc); err != nil {
			return "", err
		}
		return marshalFieldJSON(enc.Fields)
	default: // zapcore.ReflectType：Interface 为任意值
		return marshalFieldJSON(f.Interface)
	}
}

// marshalFieldJSON 序列化为 JSON 文本；不可序列化（如含 chan / func）时返回 error，
// 由调用方按保守路径整字段遮蔽。
func marshalFieldJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
