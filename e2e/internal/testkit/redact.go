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

// 畸形/非 JSON 文本的键值兜底：响应体被截断（如 `{"access_token":"...`）时 json.Unmarshal
// 失败，键级规则不能只依赖解析结果；这里按 key[:=]value 形态扫描并脱敏。键名判定复用
// IsSensitiveKey（精确 + 后缀规则）；code 仅在文本含 email 上下文且值为 6 位数字串时按 OTP 脱敏。
var looseKeyRe = regexp.MustCompile(`(?i)(["']?)([A-Za-z_][A-Za-z0-9_-]*)(["']?)(\s*[:=]\s*)`)

func isHeaderLineKey(key string) bool {
	switch strings.ToLower(key) {
	case "authorization", "cookie", "set-cookie", "set_cookie":
		return true
	}
	return false
}

// looseValueEnd 从 start 起定位键值对的值区间 [start,end)：引号值扫到配对的未转义引号
// （截断时到文本末尾）；对象/数组用 Decoder 取完整值（不完整则吞到文本末尾）；
// 头部类键取整行；其余无引号值取到常见分隔符。
func looseValueEnd(s string, start int, headerLine bool) (end int, quote byte, closed bool) {
	if start >= len(s) {
		return start, 0, false
	}
	switch c := s[start]; c {
	case '"', '\'':
		for i := start + 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++
				continue
			}
			if s[i] == c {
				return i + 1, c, true
			}
		}
		return len(s), c, false
	case '{', '[':
		dec := json.NewDecoder(strings.NewReader(s[start:]))
		var v json.RawMessage
		if err := dec.Decode(&v); err == nil {
			return start + int(dec.InputOffset()), 0, false
		}
		return len(s), 0, false
	default:
		if headerLine {
			i := start
			for i < len(s) && s[i] != '\r' && s[i] != '\n' {
				i++
			}
			return i, 0, false
		}
		i := start
		for i < len(s) && !strings.ContainsRune(" \t\r\n,}])&;", rune(s[i])) {
			i++
		}
		return i, 0, false
	}
}

// redactLoosePairs 对任意文本做键值形态兜底脱敏（畸形/截断 JSON、非 JSON 的 key=value /
// Authorization 头文本）。对已是合法 JSON 的脱敏结果幂等（引号值替换后仍保留引号）。
func redactLoosePairs(s string) string {
	if s == "" {
		return s
	}
	matches := looseKeyRe.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	hasEmail := strings.Contains(strings.ToLower(s), "email")
	var b strings.Builder
	last := 0
	changed := false
	for _, m := range matches {
		if m[0] < last {
			continue
		}
		key := s[m[4]:m[5]]
		vstart := m[1]
		if vstart >= len(s) {
			continue
		}
		sensitive := IsSensitiveKey(key)
		isCode := strings.EqualFold(key, "code")
		if !sensitive && !isCode {
			continue
		}
		// 值已是脱敏占位符（上游按值形态替换过，如 URL 参数）：原样保留。不得再经 looseValueEnd——
		// 占位符以 `[` 开头会被当成 JSON 数组起点，解析失败后吞到文本末尾，把其后的非敏感文本
		// 一并截掉（预签名 URL 在证据里曾只剩 `X-Amz-Credential=[REDACTED]`）。
		if strings.HasPrefix(s[vstart:], redactedPlaceholder) {
			continue
		}
		vend, quote, closed := looseValueEnd(s, vstart, isHeaderLineKey(key))
		if vend <= vstart {
			continue
		}
		if isCode && !sensitive {
			inner := strings.Trim(s[vstart:vend], `"'`)
			if !hasEmail || !otpCodeValueRe.MatchString(inner) {
				continue
			}
		}
		b.WriteString(s[last:vstart])
		if quote != 0 {
			b.WriteByte(quote)
		}
		b.WriteString(redactedPlaceholder)
		if quote != 0 && closed {
			b.WriteByte(quote)
		}
		last = vend
		changed = true
	}
	if !changed {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// redactText 在 RedactString 之上，对字符串里整体或内嵌的 JSON 对象 / 数组再按键级规则脱敏：
// 快照与错误文案常是「响应体原文」或「说明 + 响应体」的字符串，只做值形态脱敏会让键级禁入键
// （access_token 等）整段绕过。逐个定位 JSON 值片段（Decoder 取首个完整值），不是 JSON 的花括号原样保留；
// 截断/畸形 JSON 的残余片段再由 redactLoosePairs 按 key[:=]value 兜底脱敏。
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
	return redactLoosePairs(b.String())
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

// redactHeaderMap 对已合并为字符串的头做脱敏（EvidenceWriter.Record 收口用）。
func redactHeaderMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		if IsSensitiveKey(k) {
			out[k] = redactedPlaceholder
			continue
		}
		out[k] = redactText(v)
	}
	return out
}

// RedactJSON 解析 JSON 对象/数组并脱敏后重新序列化；非法 JSON 先经值形态与键值兜底脱敏再返回
// （不吞错误证据，也不让截断 JSON 里的凭据键值原样穿透）。
func RedactJSON(data []byte) []byte {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []byte(redactLoosePairs(RedactString(string(data))))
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

func canaryForms(value string) [][]byte {
	forms := [][]byte{[]byte(value)}
	encoded := value
	for range 3 {
		b, _ := json.Marshal(encoded)
		if len(b) < 2 {
			break
		}
		encoded = string(b[1 : len(b)-1])
		forms = append(forms, []byte(encoded))
	}
	return forms
}

// RedactValues 按原文及多层 JSON 转义形态替换本次请求的额外敏感值。
func RedactValues(data []byte, values ...string) []byte {
	out := append([]byte(nil), data...)
	for _, value := range values {
		if value == "" {
			continue
		}
		for _, form := range canaryForms(value) {
			out = bytes.ReplaceAll(out, form, []byte(redactedPlaceholder))
		}
	}
	return out
}

// ContainsCanary 检索数据中是否含 canary 值，兼容原文及多层 JSON 转义形态。
func ContainsCanary(data []byte, canary string) bool {
	for _, form := range canaryForms(canary) {
		if bytes.Contains(data, form) {
			return true
		}
	}
	return false
}
