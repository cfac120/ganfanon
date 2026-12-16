package testkit

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// 脱敏口径与 pkg/logger/audit.go（GC46 / L21）同源：精确键 + 后缀键，case-insensitive，
// 命中整字段替换 [REDACTED]；只匹配后缀不匹配子串，避免误伤 token_id / password_updated_at 等标识符。
const redactedPlaceholder = "[REDACTED]"

var sensitiveExact = map[string]struct{}{
	"password": {}, "passwd": {}, "pwd": {},
	"otp": {}, "otp_code": {}, "verification_code": {}, "verify_code": {},
	"token": {}, "jwt": {}, "bearer": {},
	"access_token": {}, "refresh_token": {}, "id_token": {}, "pay_token": {},
	"authorization": {}, "cookie": {}, "set_cookie": {},
	"secret": {}, "credential": {}, "credentials": {},
	"client_secret": {}, "api_secret": {},
	"private_key": {}, "privkey": {}, "privatekey": {},
	"key_pem": {}, "cert_pem": {},
	"signature": {},
	"api_key":   {}, "apikey": {},
	"access_key": {}, "secret_key": {},
	"aws_access_key_id": {}, "aws_secret_access_key": {},
	"s3_access_key": {}, "s3_secret_key": {},
	"smtp_password": {}, "smtp_pass": {}, "smtp_auth": {},
}

var sensitiveSuffixes = []string{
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
	// e2e 侧补充（纪律 5 的 DB 凭据；pkg/logger deny-list 未含 DSN 类键）。
	"_dsn", "_database_url",
}

// e2e 侧补充的精确禁入键：数据库连接串（纪律 5「S3/SMTP/DB 凭据」）。
var sensitiveExactE2E = map[string]struct{}{
	"dsn": {}, "database_url": {},
}

// IsSensitiveKey 判定字段名是否属 GC46 禁入键（精确或后缀，case-insensitive）。
// 连字符与下划线等价（HTTP 头 Set-Cookie / X-Api-Key 与 JSON 键 set_cookie / x_api_key 同判）。
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	if k == "must_change_password" {
		return false
	}
	if _, ok := sensitiveExact[k]; ok {
		return true
	}
	if _, ok := sensitiveExactE2E[k]; ok {
		return true
	}
	for _, suf := range sensitiveSuffixes {
		if strings.HasSuffix(k, suf) {
			return true
		}
	}
	return false
}

// emailRe 与 pkg/logger/audit.go 的 emailRe 逐字一致：GC46 规定 PII 脱敏唯一实现 = pkg/logger 的
// MaskEmail，e2e 是独立 module 不能 import，故内嵌同款副本（pkg/logger 变更须同步本副本）。
var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-\p{L}\p{N}]+@[A-Za-z0-9\-\p{L}\p{N}]+(\.[A-Za-z0-9\-\p{L}\p{N}]+)*`)

// MaskEmailInString 把字符串中的邮箱掩为 a***@b.com（L21 MaskEmail 同口径，rune 安全）。
func MaskEmailInString(s string) string {
	if !emailRe.MatchString(s) {
		return s
	}
	return emailRe.ReplaceAllStringFunc(s, maskLocalPart)
}

func maskLocalPart(mail string) string {
	local, domain, found := strings.Cut(mail, "@")
	if !found || local == "" || domain == "" {
		return mail
	}
	r, _ := utf8.DecodeRuneInString(local)
	return string(r) + "***@" + domain
}

// 凭据形态（与键名无关，按值识别）：
//   - URL query 里的 token / 签名 / 访问密钥参数（WS URL 的 token、预签名 URL 的 X-Amz-*）；
//   - URL userinfo（https://user:pass@host、mysql://user:pass@host）；
//   - Go MySQL DSN 的口令段（user:pass@tcp(...)）。
var (
	sensitiveURLParamRe = regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|pay_token|jwt|signature|x-amz-signature|x-amz-credential|x-amz-security-token|awsaccesskeyid)=)[^&\s<>"']+`)
	urlUserInfoRe       = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^/\s:@]+:)[^@\s/]+(@)`)
	mysqlDSNPasswordRe  = regexp.MustCompile(`([A-Za-z0-9_.-]+:).+(@tcp\()`)
)

// RedactURLToken 脱敏完整 URL 或文本内嵌 URL 中的 token、签名与凭据 query 参数。
func RedactURLToken(raw string) string {
	return sensitiveURLParamRe.ReplaceAllString(raw, `${1}[REDACTED]`)
}

// RedactString 对任意字符串做 GC46 脱敏：先按凭据形态剥离（URL 参数 / userinfo / DSN 口令），再掩邮箱。
func RedactString(s string) string {
	s = sensitiveURLParamRe.ReplaceAllString(s, `${1}[REDACTED]`)
	s = urlUserInfoRe.ReplaceAllString(s, `${1}[REDACTED]${2}`)
	s = mysqlDSNPasswordRe.ReplaceAllString(s, `${1}[REDACTED]${2}`)
	return MaskEmailInString(s)
}

// redactText 在 RedactString 之上，对字符串里整体或内嵌的 JSON 对象 / 数组再按键级规则脱敏：
// 快照与错误文案常是「响应体原文」或「说明 + 响应体」的字符串，只做值形态脱敏会让键级禁入键
// （access_token 等）整段绕过。逐个定位 JSON 值片段（Decoder 取首个完整值），不是 JSON 的花括号原样保留。
func redactText(s string) string {
	s = RedactString(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c != '{' && c != '[' {
			b.WriteByte(c)
			i++
			continue
		}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			b.WriteByte(c)
			i++
			continue
		}
		n := int(dec.InputOffset())
		b.Write(RedactJSON([]byte(s[i : i+n])))
		i += n
	}
	return b.String()
}

// otpCodeValueRe OTP 的形态：6 位数字（U2；含前导零）。
var otpCodeValueRe = regexp.MustCompile(`^\d{6}$`)

// isOTPCodeValue OTP 在 REST 请求体里的键名是 code（/auth/otp/verify、/auth/password-reset），
// 与错误 envelope 的 code 同名，deny-list 不能整体禁 code：仅当同对象带 email 且值为 6 位数字时
// 按 OTP 脱敏（错误 envelope 无 email 键，其数字 code 不受影响）。
func isOTPCodeValue(key string, v any, hasSiblingEmail bool) bool {
	if !hasSiblingEmail || key != "code" {
		return false
	}
	s, ok := v.(string)
	return ok && otpCodeValueRe.MatchString(s)
}

// RedactMap 递归脱敏 map：禁入键整值替换 [REDACTED]，其余字符串值按凭据形态与邮箱脱敏，递归 map/slice。
// 返回新 map，不改原对象（ immutability）。
func RedactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	_, hasSiblingEmail := m["email"]
	for k, v := range m {
		if isOTPCodeValue(k, v, hasSiblingEmail) {
			out[k] = redactedPlaceholder
			continue
		}
		out[k] = redactValue(k, v)
	}
	return out
}

func redactValue(key string, v any) any {
	if IsSensitiveKey(key) {
		return redactedPlaceholder
	}
	switch val := v.(type) {
	case map[string]any:
		return RedactMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactValue("", item)
		}
		return out
	case string:
		return redactText(val)
	default:
		return v
	}
}

// redactAny 对任意可序列化值做 GC46 脱敏：先序列化为 JSON 再按键级规则脱敏（结构体经 json tag 命中禁入键）。
// 不能序列化时整值 [REDACTED]（宁可丢现场，不冒泄露风险）。
func redactAny(v any) any {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return redactedPlaceholder
	}
	var r any
	if err := json.Unmarshal(RedactJSON(b), &r); err != nil {
		return redactedPlaceholder
	}
	return r
}

// RedactJSON 解析 JSON 对象/数组并脱敏后重新序列化；非法 JSON 原样返回（不吞错误证据）。
func RedactJSON(data []byte) []byte {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return data
	}
	var red any
	switch val := v.(type) {
	case map[string]any:
		red = RedactMap(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactValue("", item)
		}
		red = out
	case string:
		red = redactText(val)
	default:
		return data
	}
	b, err := json.Marshal(red)
	if err != nil {
		return data
	}
	return b
}

// ContainsCanary 检索数据中是否含 canary 值（observability 脱敏验证：命中须=0）。
func ContainsCanary(data []byte, canary string) bool {
	return bytes.Contains(data, []byte(canary))
}
