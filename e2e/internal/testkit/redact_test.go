package testkit

import (
	"strings"
	"testing"
)

// GC46 精确禁入键（与 pkg/logger/audit.go sensitiveKeyExact 同口径）。
var gc46ExactKeys = []string{
	"password", "passwd", "pwd",
	"otp", "otp_code", "verification_code", "verify_code",
	"token", "jwt", "bearer",
	"access_token", "refresh_token", "id_token", "pay_token",
	"authorization", "cookie", "set_cookie",
	"secret", "credential", "credentials",
	"client_secret", "api_secret",
	"private_key", "privkey", "privatekey",
	"key_pem", "cert_pem",
	"signature",
	"api_key", "apikey",
	"access_key", "secret_key",
	"aws_access_key_id", "aws_secret_access_key",
	"s3_access_key", "s3_secret_key",
	"smtp_password", "smtp_pass", "smtp_auth",
}

func TestRedact_GC46ExactKeys(t *testing.T) {
	for _, k := range gc46ExactKeys {
		m := map[string]any{k: "CANARY-SECRET-VALUE"}
		out := RedactMap(m)
		if out[k] != "[REDACTED]" {
			t.Errorf("key %q not redacted: %v", k, out[k])
		}
	}
}

func TestRedact_GC46CaseInsensitive(t *testing.T) {
	for _, k := range []string{"Password", "AUTHORIZATION", "Access_Token", "Set_Cookie"} {
		out := RedactMap(map[string]any{k: "CANARY"})
		if out[k] != "[REDACTED]" {
			t.Errorf("case-insensitive key %q not redacted", k)
		}
	}
}

func TestRedact_GC46SuffixKeys(t *testing.T) {
	for _, k := range []string{"user_password", "admin_secret", "refresh_token", "x_jwt", "send_otp", "my_api_key", "s3_secret_key", "client_private_key", "key_pem", "doc_signature", "x_bearer", "svc_credential"} {
		out := RedactMap(map[string]any{k: "CANARY"})
		if out[k] != "[REDACTED]" {
			t.Errorf("suffix key %q not redacted", k)
		}
	}
}

func TestRedact_NonSensitiveIdentifiersNotOverRedacted(t *testing.T) {
	// token_id / password_updated_at / otp_expires_at 是标识符/时间戳，非凭据值，不得误伤。
	for _, k := range []string{"token_id", "password_updated_at", "otp_expires_at", "user_id", "role"} {
		out := RedactMap(map[string]any{k: "visible-value"})
		if out[k] != "visible-value" {
			t.Errorf("non-sensitive key %q over-redacted: %v", k, out[k])
		}
	}
}

// TestRedact_HeaderNamesWithHyphen HTTP 头名用连字符（Set-Cookie / X-Api-Key），须与下划线同判。
func TestRedact_HeaderNamesWithHyphen(t *testing.T) {
	for _, k := range []string{"Set-Cookie", "set-cookie", "X-Api-Key", "Authorization", "X-Auth-Token"} {
		if !IsSensitiveKey(k) {
			t.Errorf("头名 %q 应判为敏感（连字符与下划线等价）", k)
		}
	}
	for _, k := range []string{"X-Request-Id", "Content-Type", "Cache-Control", "Retry-After"} {
		if IsSensitiveKey(k) {
			t.Errorf("头名 %q 不应判为敏感", k)
		}
	}
}

func TestRedact_NestedAndSlice(t *testing.T) {
	m := map[string]any{
		"data": map[string]any{"access_token": "CANARY", "name": "ok"},
		"list": []any{map[string]any{"password": "CANARY"}},
	}
	out := RedactMap(m)
	data := out["data"].(map[string]any)
	if data["access_token"] != "[REDACTED]" || data["name"] != "ok" {
		t.Errorf("nested redaction wrong: %v", data)
	}
	item := out["list"].([]any)[0].(map[string]any)
	if item["password"] != "[REDACTED]" {
		t.Errorf("slice nested redaction wrong: %v", item)
	}
}

func TestRedact_SignatureBase64Hex(t *testing.T) {
	for _, k := range []string{"signature", "pop_signature", "contract_signature"} {
		out := RedactMap(map[string]any{k: "base64==SIGCANARY"})
		if out[k] != "[REDACTED]" {
			t.Errorf("signature key %q not redacted", k)
		}
	}
}

func TestMaskEmail(t *testing.T) {
	cases := map[string]string{
		"alice@example.com":       "a***@example.com",
		"contact bob@x.io please": "contact b***@x.io please",
		"no email here":           "no email here",
	}
	for in, want := range cases {
		if got := MaskEmailInString(in); got != want {
			t.Errorf("MaskEmailInString(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedact_URLTokenParam(t *testing.T) {
	in := "ws://127.0.0.1:8089/ws/chat?token=SECRETJWT&x=1"
	out := RedactURLToken(in)
	if strings.Contains(out, "SECRETJWT") {
		t.Errorf("URL token not redacted: %s", out)
	}
	if !strings.Contains(out, "/ws/chat") {
		t.Errorf("URL path lost: %s", out)
	}
}

func TestRedact_JSONBody(t *testing.T) {
	body := []byte(`{"access_token":"CANARY-TOKEN","email":"alice@example.com","name":"ok"}`)
	out := string(RedactJSON(body))
	if strings.Contains(out, "CANARY-TOKEN") {
		t.Errorf("JSON token not redacted: %s", out)
	}
	if strings.Contains(out, "alice@example.com") {
		t.Errorf("JSON email not masked: %s", out)
	}
	if !strings.Contains(out, "ok") {
		t.Errorf("JSON non-sensitive lost: %s", out)
	}
}

func TestRedact_JSONAndTextURLSecrets(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		canaries []string
	}{
		{"JSON WS URL", `{"url":"ws://127.0.0.1:8089/ws/chat?token=CANARY-WS-TOKEN&x=1"}`, []string{"CANARY-WS-TOKEN"}},
		{"nested presigned URL", `{"items":[{"url":"http://localhost:9000/b/k?X-Amz-Credential=CANARY-CREDENTIAL&X-Amz-Signature=CANARY-SIGNATURE"}]}`, []string{"CANARY-CREDENTIAL", "CANARY-SIGNATURE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := string(RedactJSON([]byte(tc.body)))
			for _, canary := range tc.canaries {
				if strings.Contains(out, canary) {
					t.Errorf("URL 敏感参数未脱敏: %s", out)
				}
			}
		})
	}
	text := RedactURLToken(`request ws://localhost:8089/ws/chat?token=CANARY-TEXT-TOKEN&x=1 failed`)
	if strings.Contains(text, "CANARY-TEXT-TOKEN") || !strings.Contains(text, "x=1") {
		t.Errorf("文本内嵌 URL token 脱敏错误: %s", text)
	}
}

func TestContainsCanary(t *testing.T) {
	data := []byte("log line with CANARY-VALUE inside")
	if !ContainsCanary(data, "CANARY-VALUE") {
		t.Error("canary should be found")
	}
	if ContainsCanary([]byte("clean log"), "CANARY-VALUE") {
		t.Error("canary should not be found in clean data")
	}
	// 脱敏后 canary 命中=0
	red := RedactJSON([]byte(`{"password":"CANARY-VALUE"}`))
	if ContainsCanary(red, "CANARY-VALUE") {
		t.Errorf("canary survives redaction: %s", red)
	}
}
