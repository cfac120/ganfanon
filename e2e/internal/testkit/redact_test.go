package testkit

import (
	"os"
	"path/filepath"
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
			t.Errorf("key %q not redacted", k)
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

func TestRedact_MustChangePasswordPreserved(t *testing.T) {
	out := RedactMap(map[string]any{"must_change_password": false})
	if got, ok := out["must_change_password"].(bool); !ok || got {
		t.Error("must_change_password 布尔标志不得被当作口令脱敏")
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
		t.Error("nested redaction wrong")
	}
	item := out["list"].([]any)[0].(map[string]any)
	if item["password"] != "[REDACTED]" {
		t.Error("slice nested redaction wrong")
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
		"alice@example.com":              "a***@example.com",
		"contact bob@example.com please": "contact b***@example.com please",
		"no email here":                  "no email here",
	}
	for in, want := range cases {
		if got := MaskEmailInString(in); got != want {
			t.Error("邮箱脱敏结果不符合登记形态")
		}
	}
}

func TestRedact_URLTokenParam(t *testing.T) {
	in := "ws://127.0.0.1:8089/ws/chat?token=SECRETJWT&x=1"
	out := RedactURLToken(in)
	if strings.Contains(out, "SECRETJWT") {
		t.Error("URL token not redacted")
	}
	if !strings.Contains(out, "/ws/chat") {
		t.Error("URL path lost")
	}
}

func TestRedact_JSONBody(t *testing.T) {
	body := []byte(`{"access_token":"CANARY-TOKEN","email":"alice@example.com","name":"ok"}`)
	out := string(RedactJSON(body))
	if strings.Contains(out, "CANARY-TOKEN") {
		t.Error("JSON token not redacted")
	}
	if strings.Contains(out, "alice@example.com") {
		t.Error("JSON email not masked")
	}
	if !strings.Contains(out, "ok") {
		t.Error("JSON non-sensitive lost")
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
					t.Error("URL 敏感参数未脱敏")
				}
			}
		})
	}
	text := RedactURLToken(`request ws://localhost:8089/ws/chat?token=CANARY-TEXT-TOKEN&x=1 failed`)
	if strings.Contains(text, "CANARY-TEXT-TOKEN") || !strings.Contains(text, "x=1") {
		t.Error("文本内嵌 URL token 脱敏错误")
	}
}

func TestContainsCanary(t *testing.T) {
	data := []byte("log line with CANARY-VALUE inside")
	if !ContainsCanary(data, "CANARY-VALUE") {
		t.Error("canary should be found")
	}
	if ContainsCanary([]byte("clean data"), "CANARY-VALUE") {
		t.Error("canary should not be found in clean data")
	}
	// 脱敏后 canary 命中=0
	red := RedactJSON([]byte(`{"password":"CANARY-VALUE"}`))
	if ContainsCanary(red, "CANARY-VALUE") {
		t.Error("canary survives redaction")
	}
}

// TestRedact_GC46Carriers 按 GC46「禁止入日志字段」的类别逐项验证，载体名取自需求与各服务 REST DTO
// （不是 redact.go 自己的键表——那张表与本用例同源时只是自己比自己）。每类一独立断言：canary 值不得残留。
func TestRedact_GC46Carriers(t *testing.T) {
	for _, tc := range []struct {
		category string
		body     string
		canary   string
	}{
		{"口令", `{"email":"a@e2e.invalid","password":"CANARY-PW","old_password":"CANARY-PW","new_password":"CANARY-PW"}`, "CANARY-PW"},
		{"OTP code（请求体键名为 code，与 email 同对象）", `{"email":"a@e2e.invalid","code":"012345"}`, "012345"},
		{"access / refresh token", `{"access_token":"CANARY-AT","refresh_token":"CANARY-AT"}`, "CANARY-AT"},
		{"pay_token", `{"pay_token":"CANARY-PAY"}`, "CANARY-PAY"},
		{"私钥 PEM", `{"private_key":"-----BEGIN PRIVATE KEY-----\nCANARY-PEM\n-----END PRIVATE KEY-----"}`, "CANARY-PEM"},
		{"证书 PEM", `{"cert_pem":"-----BEGIN CERTIFICATE-----\nCANARY-PEM\n-----END CERTIFICATE-----"}`, "CANARY-PEM"},
		{"客户数字签名值 base64", `{"signature":"Q0FOQVJZLVNJRw==","pop_signature":"Q0FOQVJZLVNJRw=="}`, "Q0FOQVJZLVNJRw=="},
		{"客户数字签名值 hex", `{"contract_signature":"43414e415259"}`, "43414e415259"},
		{"S3 凭据（键）", `{"aws_access_key_id":"CANARY-AKID","aws_secret_access_key":"CANARY-SK"}`, "CANARY-SK"},
		{"S3 凭据（预签名 URL）", `{"url":"http://localhost:9000/b/k?X-Amz-Credential=CANARY-CRED&X-Amz-Signature=CANARY-SIG"}`, "CANARY-SIG"},
		{"SMTP 凭据", `{"smtp_password":"CANARY-SMTP"}`, "CANARY-SMTP"},
		{"DB 凭据（键）", `{"E2E_DB_ADMIN_DSN":"CANARY-DSN","database_url":"CANARY-DSN"}`, "CANARY-DSN"},
		{"DB 凭据（Go DSN 值形态）", `{"note":"e2e_ro:CANARY-DSN@tcp(127.0.0.1:3306)/ganfanon"}`, "CANARY-DSN"},
		{"DB 凭据（URL userinfo 值形态）", `{"note":"mysql://e2e:CANARY-DSN@127.0.0.1:3306/ganfanon"}`, "CANARY-DSN"},
		{"WS URL 的 token 参数", `{"url":"ws://127.0.0.1:8089/ws/chat?token=CANARY-WS"}`, "CANARY-WS"},
		{"authorization / cookie / set-cookie 请求头载体", `{"Authorization":"Bearer CANARY-H","Cookie":"sid=CANARY-H","Set-Cookie":"sid=CANARY-H"}`, "CANARY-H"},
	} {
		t.Run(tc.category, func(t *testing.T) {
			out := string(RedactJSON([]byte(tc.body)))
			if ContainsCanary([]byte(out), tc.canary) {
				t.Errorf("GC46 类别「%s」的 canary 残留", tc.category)
			}
		})
	}
}

// TestRedact_ErrorEnvelopeCodeNotMistakenForOTP 错误 envelope 的 code 是数字且无 email 同对象：
// 不得被「OTP 的 code」规则误伤（否则所有错误码在证据里都成 [REDACTED]）；无 email 的业务 code 同理。
func TestRedact_ErrorEnvelopeCodeNotMistakenForOTP(t *testing.T) {
	for _, body := range []string{
		`{"code":40100,"message":"authorization token required","trace_id":"t"}`,
		`{"code":"SAVE10","discount":"0.10"}`,
		`{"email":"a@e2e.invalid","code":"SAVE10"}`,
	} {
		out := string(RedactJSON([]byte(body)))
		if strings.Contains(out, "[REDACTED]") {
			t.Error("非 OTP 的 code 被误脱敏")
		}
	}
}

// TestMaskEmail_ParityWithLoggerRegex 与 pkg/logger/audit.go 的 emailRe 同款：Unicode（EAI）邮箱、
// 无点号域名同样掩码；保留 local 首字符与完整域名（GC46 / L21）。
func TestMaskEmail_ParityWithLoggerRegex(t *testing.T) {
	cases := map[string]string{
		"alice@example.com":          "a***@example.com",
		"张三@例子.invalid":              "张***@例子.invalid",
		"root@localhost":             "r***@localhost",
		"first.last+tag@example.com": "f***@example.com",
		"2026-12-14T08:30:00Z":       "2026-12-14T08:30:00Z",
	}
	for in, want := range cases {
		if got := MaskEmailInString(in); got != want {
			t.Error("邮箱脱敏结果不符合登记形态")
		}
	}
}

func TestRedactString_CredentialShapes(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"URL userinfo", "https://e2e:CANARY@localhost:9000/b/k", "https://e2e:[REDACTED]@localhost:9000/b/k"},
		{"presigned query", "http://localhost:9000/b/k?X-Amz-Credential=a&X-Amz-Signature=CANARY", "http://localhost:9000/b/k?X-Amz-Credential=[REDACTED]&X-Amz-Signature=[REDACTED]"},
		{"host:port 不受影响", "http://localhost:9000/b/k", "http://localhost:9000/b/k"},
		{"wss 带 token 参数", "wss://127.0.0.1:8080/ws/chat?token=CANARY&x=1", "wss://127.0.0.1:8080/ws/chat?token=[REDACTED]&x=1"},
		{"MySQL DSN 特殊字符口令", "e2e:p@ss/word@tcp(127.0.0.1:3306)/ganfanon", "e2e:[REDACTED]@tcp(127.0.0.1:3306)/ganfanon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactString(tc.in); got != tc.want {
				t.Errorf("RedactString 用例 %q 的脱敏结果不符", tc.name)
			}
		})
	}
}

// TestRedactText_EmbeddedJSONIsKeyRedacted 快照 / 错误文案常是「响应体原文」或「说明 + 响应体」的字符串：
// 整体与内嵌的 JSON（含嵌套、数组）都须按键级规则脱敏；非 JSON 的花括号原样保留。
func TestRedactText_EmbeddedJSONIsKeyRedacted(t *testing.T) {
	for _, tc := range []struct {
		name, in, keep string
	}{
		{"整体 JSON 字符串", `{"status":"PENDING","access_token":"CANARY-AT"}`, "PENDING"},
		{"说明 + 内嵌 JSON", `eventually 超时：最后快照 {"status":"PENDING","access_token":"CANARY-AT"}`, "eventually 超时"},
		{"内嵌嵌套 JSON", `x {"a":{"refresh_token":"CANARY-AT","n":1}} y`, `"n":1`},
		{"内嵌数组", `items [{"pay_token":"CANARY-AT"},{"code":"SAVE10"}]`, "SAVE10"},
		{"内嵌含邮箱", `{"email":"alice@example.com","code":"012345"}`, "a***@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := redactText(tc.in)
			if strings.Contains(out, "CANARY-AT") || strings.Contains(out, "012345") && tc.keep != "012345" {
				t.Error("内嵌 JSON 的禁入值残留")
			}
			if !strings.Contains(out, tc.keep) {
				t.Errorf("非敏感内容应保留 %q", tc.keep)
			}
		})
	}
	for _, in := range []string{`status={open}`, `<p>hello {a}</p>`, `2026-12-14T08:30:00Z`} {
		if got := redactText(in); got != in {
			t.Errorf("非 JSON 花括号不应被改写: %q -> %q", in, got)
		}
	}
}

func TestRedactAny(t *testing.T) {
	type loginReq struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	out := redactAny(loginReq{Email: "alice@example.com", Password: "CANARY-PW"})
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("redactAny 结构体应得 map, got %T", out)
	}
	if m["password"] != "[REDACTED]" || m["email"] != "a***@example.com" {
		t.Error("结构体字段未按 json tag 脱敏")
	}
	if got := redactAny(nil); got != nil {
		t.Errorf("nil 应保持 nil, got %v", got)
	}
	if got := redactAny(map[string]any{"code": 40100}); got.(map[string]any)["code"] != float64(40100) {
		t.Errorf("非敏感数值不应被改写: %v", got)
	}
	if got := redactAny(make(chan int)); got != "[REDACTED]" {
		t.Errorf("不可序列化的值应整值 [REDACTED], got %v", got)
	}
}

// TestRedact_TruncatedJSONKeyRedaction 响应体被截断（非法 JSON）时键级规则仍须生效：
// 不能因 json.Unmarshal 失败就把凭据键值原样落证据（GC46）。
func TestRedact_TruncatedJSONKeyRedaction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      string
		canary  string
		present string
	}{
		{"truncated access_token", `{"access_token":"CANARY-TRUNC-AT"`, "CANARY-TRUNC-AT", `"access_token"`},
		{"truncated refresh_token", `{"refresh_token":"CANARY-TRUNC-RT","x":1`, "CANARY-TRUNC-RT", `"x":1`},
		{"truncated password unclosed quote", `{"email":"a@e2e.invalid","password":"CANARY-TRUNC-PW`, "CANARY-TRUNC-PW", `"email"`},
		{"truncated private key", `{"private_key":"-----BEGIN PRIVATE KEY-----\nCANARY-TRUNC-PEM`, "CANARY-TRUNC-PEM", `"private_key"`},
		{"truncated nested secret", `{"data":{"api_key":"CANARY-TRUNC-AK","n":1`, "CANARY-TRUNC-AK", `"data"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, out := range []string{redactText(tc.in), string(RedactJSON([]byte(tc.in)))} {
				if ContainsCanary([]byte(out), tc.canary) {
					t.Errorf("截断 JSON 的敏感值残留: %q", out)
				}
				if !strings.Contains(out, tc.present) {
					t.Errorf("非敏感结构应保留 %q: %q", tc.present, out)
				}
			}
		})
	}
}

// TestRedact_TruncatedJSONOTPWithEmail 截断 JSON 中 email 同对象的 code 6 位数字同样按 OTP 脱敏；
// 错误 envelope 的数字 code 与非 OTP 的 6 位数字不受影响。
func TestRedact_TruncatedJSONOTPWithEmail(t *testing.T) {
	out := redactText(`{"email":"a@e2e.invalid","code":"012345"`)
	if strings.Contains(out, "012345") {
		t.Errorf("截断 JSON 的 OTP code 残留: %q", out)
	}
	if !strings.Contains(out, "a***@e2e.invalid") {
		t.Errorf("email 应掩码: %q", out)
	}
	errOut := redactText(`{"code":40100,"message":"authorization token required","trace_id":"t"`)
	if !strings.Contains(errOut, `"code":40100`) || !strings.Contains(errOut, "authorization token required") {
		t.Errorf("错误 envelope 的 code/message 不应被误脱敏: %q", errOut)
	}
	noEmail := redactText(`{"code":"123456"`)
	if !strings.Contains(noEmail, "123456") {
		t.Errorf("无 email 上下文的 code 不应被当作 OTP 脱敏: %q", noEmail)
	}
}

// TestRedact_LooseKeyValueText 非 JSON 文本的 key=value / Authorization 头形态同样脱敏；
// must_change_password 标志保持可见。
func TestRedact_LooseKeyValueText(t *testing.T) {
	for _, tc := range []struct{ name, in, canary string }{
		{"bare equals", "access_token=CANARY-KV-AT&x=1", "CANARY-KV-AT"},
		{"bare colon", "password: CANARY-KV-PW", "CANARY-KV-PW"},
		{"authorization header", "Authorization: Bearer CANARY-KV-BEARER", "CANARY-KV-BEARER"},
		{"cookie header", "Cookie: sid=CANARY-KV-COOKIE; csrf=other", "CANARY-KV-COOKIE"},
		{"dsn", "dsn=user:CANARY-KV-DSN@tcp(127.0.0.1:3306)/db", "CANARY-KV-DSN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := redactText(tc.in)
			if ContainsCanary([]byte(out), tc.canary) {
				t.Errorf("键值文本的敏感值残留: %q", out)
			}
		})
	}
	if out := redactText("must_change_password: false"); !strings.Contains(out, "must_change_password: false") {
		t.Errorf("must_change_password 不应被脱敏: %q", out)
	}
}

// TestRedact_RedactedPlaceholderKeepsTrailingText 值已是 [REDACTED] 占位符的 key=value 片段，兜底键值
// 脱敏不得把占位符后的文本一并吞掉：占位符以 `[` 开头，曾被当成 JSON 数组起点、解析失败后截到
// 文本末尾，预签名 URL 在证据里只剩 X-Amz-Credential=[REDACTED]（阶段 7 审查 P-18）。
func TestRedact_RedactedPlaceholderKeepsTrailingText(t *testing.T) {
	body := []byte(`{"upload_url":"http://localhost:9000/b/k.jpg?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=CANARY-CRED/20261221/us-east-1/s3/aws4_request&X-Amz-Date=20261221T000000Z&X-Amz-Expires=300&X-Amz-SignedHeaders=host&X-Amz-Signature=CANARY-SIG"}`)
	out := redactBody(body)
	// 证据里响应体是转义后的 JSON 字符串（& → \u0026），比较前还原。
	out = strings.ReplaceAll(out, `\u0026`, "&")
	for _, canary := range []string{"CANARY-CRED", "CANARY-SIG"} {
		if ContainsCanary([]byte(out), canary) {
			t.Errorf("预签名 URL 的凭据/签名参数残留 canary %q: %s", canary, out)
		}
	}
	for _, keep := range []string{
		`X-Amz-Credential=[REDACTED]&X-Amz-Date=20261221T000000Z&X-Amz-Expires=300&X-Amz-SignedHeaders=host&X-Amz-Signature=[REDACTED]`,
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("占位符后的参数应原样保留 %q: %s", keep, out)
		}
	}
	// 文本形态同理：值形态脱敏（URL 参数）先产出占位符、其后还有非敏感键值时不得截断。
	if got := redactText("u=/ws/chat?token=CANARY-TK&next=1"); got != "u=/ws/chat?token=[REDACTED]&next=1" {
		t.Errorf("文本形态占位符后的文本被截断: %q", got)
	}
}

// TestEvidenceWriter_RecordRedacts Record 自身统一脱敏（不依赖调用方）：头按敏感键、体按截断 JSON 兜底。
func TestEvidenceWriter_RecordRedacts(t *testing.T) {
	dir := t.TempDir()
	w, err := NewEvidenceWriter(dir, "record")
	if err != nil {
		t.Fatalf("NewEvidenceWriter: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	err = w.Record(RequestEvidence{
		Method: "POST", Path: "/api/v1/auth/login?token=CANARY-PATH-TOKEN", Status: 200, TraceID: "t1",
		Headers: map[string]string{
			"Authorization": "Bearer CANARY-HDR-AT",
			"Set-Cookie":    "sid=CANARY-HDR-COOKIE",
			"Cache-Control": "no-store",
		},
		Body: `{"access_token":"CANARY-BODY-AT","email":"a@e2e.invalid"`,
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "record.requests.jsonl"))
	if err != nil {
		t.Fatalf("读证据: %v", err)
	}
	for _, canary := range []string{"CANARY-HDR-AT", "CANARY-HDR-COOKIE", "CANARY-BODY-AT", "CANARY-PATH-TOKEN", "a@e2e.invalid"} {
		if ContainsCanary(data, canary) {
			t.Errorf("Record 证据残留 canary %q: %s", canary, data)
		}
	}
	for _, keep := range []string{`"Cache-Control":"no-store"`, `[REDACTED]`} {
		if !strings.Contains(string(data), keep) {
			t.Errorf("证据应保留 %q: %s", keep, data)
		}
	}
}
