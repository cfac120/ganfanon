package testkit

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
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
}

// IsSensitiveKey 判定字段名是否属 GC46 禁入键（精确或后缀，case-insensitive）。
// 连字符与下划线等价（HTTP 头 Set-Cookie / X-Api-Key 与 JSON 键 set_cookie / x_api_key 同判）。
func IsSensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	if _, ok := sensitiveExact[k]; ok {
		return true
	}
	for _, suf := range sensitiveSuffixes {
		if strings.HasSuffix(k, suf) {
			return true
		}
	}
	return false
}

var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// MaskEmailInString 把字符串中的邮箱掩为 a***@b.com（L21 MaskEmail 同口径）。
func MaskEmailInString(s string) string {
	return emailRe.ReplaceAllStringFunc(s, func(m string) string {
		at := strings.IndexByte(m, '@')
		if at <= 0 {
			return m
		}
		return m[:1] + "***" + m[at:]
	})
}

// RedactMap 递归脱敏 map：禁入键整值替换 [REDACTED]，其余字符串值掩邮箱，递归 map/slice。
// 返回新 map，不改原对象（ immutability）。
func RedactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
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
		return MaskEmailInString(RedactURLToken(val))
	default:
		return v
	}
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
		red = MaskEmailInString(RedactURLToken(val))
	default:
		return data
	}
	b, err := json.Marshal(red)
	if err != nil {
		return data
	}
	return b
}

var sensitiveURLParamRe = regexp.MustCompile(`(?i)([?&](?:token|access_token|refresh_token|pay_token|jwt|signature|x-amz-signature|x-amz-credential|x-amz-security-token|awsaccesskeyid)=)[^&\s<>"']+`)

// RedactURLToken 脱敏完整 URL 或文本内嵌 URL 中的 token、签名与凭据 query 参数。
func RedactURLToken(raw string) string {
	return sensitiveURLParamRe.ReplaceAllString(raw, `${1}[REDACTED]`)
}

// ContainsCanary 检索数据中是否含 canary 值（observability 脱敏验证：命中须=0）。
func ContainsCanary(data []byte, canary string) bool {
	return bytes.Contains(data, []byte(canary))
}
