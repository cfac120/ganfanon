package testkit

import (
	"net/http"
	"strings"
	"testing"
)

func resp(status int, body string) *RawResponse {
	return &RawResponse{Status: status, Body: []byte(body), Header: http.Header{}}
}

func TestCheckStatus(t *testing.T) {
	for _, status := range []int{200, 201, 204} {
		if err := CheckStatus(resp(status, ""), status); err != nil {
			t.Errorf("%d==%d: %v", status, status, err)
		}
	}
	if err := CheckStatus(resp(201, ""), 200); err == nil {
		t.Error("201!=200 should error")
	}
}

func TestCheckNoBody(t *testing.T) {
	if err := CheckNoBody(resp(204, "")); err != nil {
		t.Errorf("204 empty: %v", err)
	}
	for _, body := range []string{`{"x":1}`, " \n\t"} {
		if err := CheckNoBody(resp(204, body)); err == nil {
			t.Errorf("204 with body length %d should error", len(body))
		}
	}
}

func TestCheckError_StandardEnvelopeNoDetails(t *testing.T) {
	r := resp(401, `{"code":40100,"message":"authorization token required","trace_id":"abc"}`)
	m, err := CheckError(r, ErrorWant{HTTP: 401, Code: 40100, Message: "authorization token required"})
	if err != nil {
		t.Fatalf("standard error: %v", err)
	}
	if m["code"].(float64) != 40100 {
		t.Errorf("code wrong")
	}
}

func TestCheckError_TraceIDRequired(t *testing.T) {
	r := resp(401, `{"code":40100,"message":"x","trace_id":""}`)
	if _, err := CheckError(r, ErrorWant{HTTP: 401, Code: 40100}); err == nil {
		t.Error("empty trace_id should error")
	}
}

// TestCheckError_MessageRequired E5 三字段：⑯ 只断言 code 时 message 仍须存在且非空。
func TestCheckError_MessageRequired(t *testing.T) {
	for _, body := range []string{
		`{"code":40900,"trace_id":"t"}`,
		`{"code":40900,"message":"","trace_id":"t"}`,
		`{"code":40900,"message":123,"trace_id":"t"}`,
	} {
		if _, err := CheckError(resp(409, body), ErrorWant{HTTP: 409, Code: 40900}); err == nil {
			t.Errorf("message 缺失/空/非字符串应报错: %s", body)
		}
	}
}

func TestCheckError_DetailsExclusiveBoundary(t *testing.T) {
	// 40002 价格复核 / 40003 起订量：允许带 details 差异行。
	for _, code := range []int{40002, 40003} {
		r := resp(409, `{"code":`+itoa(code)+`,"message":"m","trace_id":"t","details":[{"line":1}]}`)
		if _, err := CheckError(r, ErrorWant{HTTP: 409, Code: code}); err != nil {
			t.Errorf("code %d with details should pass: %v", code, err)
		}
	}
	// 其余错误码不得含 details。
	r := resp(409, `{"code":40900,"message":"m","trace_id":"t","details":[{"line":1}]}`)
	if _, err := CheckError(r, ErrorWant{HTTP: 409, Code: 40900}); err == nil {
		t.Error("40900 with details should error (E5 排他边界)")
	}
	// 40900 无 details 正常。
	r2 := resp(409, `{"code":40900,"message":"failed precondition","trace_id":"t"}`)
	if _, err := CheckError(r2, ErrorWant{HTTP: 409, Code: 40900}); err != nil {
		t.Errorf("40900 no details: %v", err)
	}
}

func TestCheckError_E10_05_PriceMismatchMessage(t *testing.T) {
	want := ErrorWant{HTTP: 409, Code: 40002, Message: "price mismatch"}
	body := `{"code":40002,"message":"price mismatch","trace_id":"t","details":[{"sku_id":"s1","server_price":"12.34","moq":10}]}`
	if _, err := CheckError(resp(409, body), want); err != nil {
		t.Errorf("E10⑤ registered message and details: %v", err)
	}
	bad := strings.Replace(body, `"message":"price mismatch"`, `"message":"unexpected"`, 1)
	if _, err := CheckError(resp(409, bad), want); err == nil {
		t.Error("E10⑤ non-registered message should error")
	}
}

func TestCheckError_E10_16_CodeOnly(t *testing.T) {
	// ⑯ 产品非在售：REST 面只断言 code=40900 + 无 details，message 不锁（哨兵默认文案）。
	r := resp(409, `{"code":40900,"message":"failed precondition","trace_id":"t"}`)
	if _, err := CheckError(r, ErrorWant{HTTP: 409, Code: 40900}); err != nil {
		t.Errorf("⑯ code-only: %v", err)
	}
}

func TestCheckError_E10_18_SynonymMessages(t *testing.T) {
	// ⑱ 口令强度：接受两处登记同义文案。
	msgs := []string{
		"password too weak: 10-128 characters containing letters and digits",
		"password must be 10-128 characters and contain letters and digits",
	}
	for _, msg := range msgs {
		r := resp(400, `{"code":40001,"message":"`+msg+`","trace_id":"t"}`)
		if _, err := CheckError(r, ErrorWant{HTTP: 400, Code: 40001, MessageAnyOf: msgs}); err != nil {
			t.Errorf("⑱ synonym %q: %v", msg, err)
		}
	}
	r := resp(400, `{"code":40001,"message":"some other message","trace_id":"t"}`)
	if _, err := CheckError(r, ErrorWant{HTTP: 400, Code: 40001, MessageAnyOf: msgs}); err == nil {
		t.Error("⑱ non-registered message should error")
	}
}

func TestCheckNoStore(t *testing.T) {
	r := resp(200, "{}")
	r.Header.Set("Cache-Control", "no-store")
	if err := CheckNoStore(r); err != nil {
		t.Errorf("no-store: %v", err)
	}
	r2 := resp(200, "{}")
	if err := CheckNoStore(r2); err == nil {
		t.Error("missing no-store should error")
	}
}

func TestCheckDecimalEqual(t *testing.T) {
	if err := CheckDecimalEqual("1.10", "1.1"); err != nil {
		t.Errorf("1.10==1.1: %v", err)
	}
	if err := CheckDecimalEqual("100.00", "100"); err != nil {
		t.Errorf("100.00==100: %v", err)
	}
	if err := CheckDecimalEqual("0.1", "0.2"); err == nil {
		t.Error("0.1!=0.2 should error")
	}
	// 精确十进制：0.1+0.2 类浮点误差不影响（big.Rat）。
	if err := CheckDecimalEqual("0.30", "0.3"); err != nil {
		t.Errorf("0.30==0.3: %v", err)
	}
}

// TestCheckRatioEqual 比率字段（discount_rate 为 DECIMAL(4,3)）的提交值与读回值小数位可以不同：按数值比较；
// 非纯十进制（科学计数、分数、负号、非数字）与数值不等均拒绝。
func TestCheckRatioEqual(t *testing.T) {
	for _, ok := range [][2]string{{"0.200", "0.20"}, {"0.100", "0.1"}, {"1.000", "1"}, {"0.050", "0.05"}} {
		if err := CheckRatioEqual(ok[0], ok[1]); err != nil {
			t.Errorf("%s==%s: %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{
		{"0.100", "0.20"}, {"abc", "0.2"}, {"2e-1", "0.2"}, {"1/5", "0.2"}, {"-0.2", "0.2"}, {"0.200", ""},
	} {
		if err := CheckRatioEqual(bad[0], bad[1]); err == nil {
			t.Errorf("%q vs %q 应报错", bad[0], bad[1])
		}
	}
}

func TestCheckISO8601UTC(t *testing.T) {
	if err := CheckISO8601UTC("2026-12-14T08:30:00Z"); err != nil {
		t.Errorf("valid UTC: %v", err)
	}
	if err := CheckISO8601UTC("2026-12-14T08:30:00.123Z"); err != nil {
		t.Errorf("valid UTC millis: %v", err)
	}
	for _, bad := range []string{"2026-12-14 08:30:00", "2026-12-14T08:30:00+08:00", "not-a-time"} {
		if err := CheckISO8601UTC(bad); err == nil {
			t.Errorf("%q should error (须 ISO8601 UTC)", bad)
		}
	}
}

func TestCheckUTCFields(t *testing.T) {
	m := map[string]any{
		"created_at": "2026-12-14T08:30:00Z", "signed_at": "2026-12-14T08:30:00.123Z",
		"voided_at": nil, "count": 3,
	}
	if err := CheckUTCFields(m, "created_at", "signed_at", "voided_at"); err != nil {
		t.Errorf("合法 UTC 与 null 应通过: %v", err)
	}
	// 可为 null 的键也必须存在：缺键不是 null。
	if err := CheckUTCFields(m, "created_at", "cancelled_at"); err == nil {
		t.Error("缺时间键应报错")
	}
	// 未列出的键不参与核对：封闭清单响应须把全部时间列传进来。
	if err := CheckUTCFields(m, "created_at"); err != nil {
		t.Errorf("只核对列出的键: %v", err)
	}
	m["voided_at"] = "2026-12-14T16:30:00+08:00"
	if err := CheckUTCFields(m, "voided_at"); err == nil {
		t.Error("带偏移的时间应报错")
	}
	m["voided_at"] = 1764107400
	if err := CheckUTCFields(m, "voided_at"); err == nil {
		t.Error("非字符串时间应报错")
	}
	if err := CheckUTCFields(m, "count"); err == nil {
		t.Error("数值列不得被当成合法时间")
	}
}

func TestCheckExactKeys(t *testing.T) {
	m := map[string]any{"a": 1, "b": 2}
	if err := CheckExactKeys(m, "a", "b"); err != nil {
		t.Errorf("exact keys: %v", err)
	}
	if err := CheckExactKeys(m, "a"); err == nil {
		t.Error("extra key b should error")
	}
	if err := CheckExactKeys(m, "a", "b", "c"); err == nil {
		t.Error("missing key c should error")
	}
}

func TestCheckOffsetPage(t *testing.T) {
	m := map[string]any{"total": float64(42), "page": float64(1), "page_size": float64(20), "items": []any{}}
	if err := CheckOffsetPage(m, 42, 1, 20); err != nil {
		t.Errorf("offset page: %v", err)
	}
	if err := CheckOffsetPage(m, 43, 1, 20); err == nil {
		t.Error("wrong total should error")
	}
}

func TestCheckCursorPage(t *testing.T) {
	m := map[string]any{"items": []any{}, "next_cursor": "abc"}
	if err := CheckCursorPage(m); err != nil {
		t.Errorf("cursor page: %v", err)
	}
	m2 := map[string]any{"items": []any{}} // next_cursor 缺省=无更多，合法
	if err := CheckCursorPage(m2); err != nil {
		t.Errorf("cursor no next: %v", err)
	}
	m3 := map[string]any{"next_cursor": "abc"} // 缺 items
	if err := CheckCursorPage(m3); err == nil {
		t.Error("missing items should error")
	}
	m4 := map[string]any{"items": []any{}, "next_cursor": float64(7)} // next_cursor 非字符串
	if err := CheckCursorPage(m4); err == nil {
		t.Error("non-string next_cursor should error")
	}
	m5 := map[string]any{"items": []any{}, "next_cursor": ""} // 空串=无更多，合法
	if err := CheckCursorPage(m5); err != nil {
		t.Errorf("empty next_cursor should pass: %v", err)
	}
}

func TestCheckError_RejectsMalformedEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want ErrorWant
	}{
		{"extra field", `{"code":40100,"message":"m","trace_id":"t","unexpected":true}`, ErrorWant{HTTP: 401, Code: 40100}},
		{"fractional code", `{"code":40100.5,"message":"m","trace_id":"t"}`, ErrorWant{HTTP: 401, Code: 40100}},
		{"price mismatch missing details", `{"code":40002,"message":"m","trace_id":"t"}`, ErrorWant{HTTP: 400, Code: 40002}},
		{"price mismatch empty details", `{"code":40002,"message":"m","trace_id":"t","details":[]}`, ErrorWant{HTTP: 400, Code: 40002}},
		{"price mismatch non-array details", `{"code":40002,"message":"m","trace_id":"t","details":{}}`, ErrorWant{HTTP: 400, Code: 40002}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.want.HTTP
			r := resp(status, tc.body)
			if _, err := CheckError(r, tc.want); err == nil {
				t.Errorf("畸形错误 envelope 应被拒绝: %s", tc.body)
			}
		})
	}
}

func TestCheckError_FailureMessagesAreRedacted(t *testing.T) {
	r := resp(500, `{"access_token":"CANARY-STATUS-TOKEN"}`)
	if err := CheckStatus(r, 200); err == nil || strings.Contains(err.Error(), "CANARY-STATUS-TOKEN") {
		t.Errorf("状态断言错误不得泄漏 token: %v", err)
	}
	if err := CheckNoBody(resp(204, `{"refresh_token":"CANARY-NOBODY-TOKEN"}`)); err == nil || strings.Contains(err.Error(), "CANARY-NOBODY-TOKEN") {
		t.Errorf("无体断言错误不得泄漏 token: %v", err)
	}
	_, err := CheckError(resp(401, `{"access_token":"CANARY-ERROR-TOKEN"}`), ErrorWant{HTTP: 401, Code: 40100})
	if err == nil || strings.Contains(err.Error(), "CANARY-ERROR-TOKEN") {
		t.Errorf("错误 envelope 断言不得泄漏 token: %v", err)
	}
	_, err = CheckError(resp(401, `{"code":40100,"message":"CANARY-ERROR-MESSAGE","trace_id":"t"}`), ErrorWant{
		HTTP: 401, Code: 40100, Message: "authorization token required",
	})
	if err == nil || strings.Contains(err.Error(), "CANARY-ERROR-MESSAGE") {
		t.Errorf("错误 message 断言不得泄漏服务端原文: %v", err)
	}
	_, err = CheckError(resp(401, `{"code":"CANARY-CODE","message":"m","trace_id":"t"}`), ErrorWant{HTTP: 401, Code: 40100})
	if err == nil || strings.Contains(err.Error(), "CANARY-CODE") {
		t.Errorf("错误 code 断言不得泄漏原始值: %v", err)
	}
}

func TestCheckDecimalEqualRejectsNonCanonicalDecimal(t *testing.T) {
	for _, got := range []string{"1/2", "1e2", "+1", "01.00", "-1.00", "1.234"} {
		if err := CheckDecimalEqual(got, "1.00"); err == nil {
			t.Errorf("非 GC26 十进制金额 %q 应被拒绝", got)
		}
	}
}

// TestCheckDecimalString 只验 GC26 规范形：给无可独立比对期望值的金额字段用，不得拿值自比。
func TestCheckDecimalString(t *testing.T) {
	for _, ok := range []string{"0", "100", "0.5", "1.10", "1234.56", "1234567890.99"} {
		if err := CheckDecimalString(ok); err != nil {
			t.Errorf("规范十进制 %q 应通过: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "01.00", "1.234", "12.", ".5", "+1", "-1.00", "1e2", "1,200.00", "12345678901.00", " 1"} {
		if err := CheckDecimalString(bad); err == nil {
			t.Errorf("非 GC26 规范十进制 %q 应被拒绝", bad)
		}
	}
}

func TestCheckOffsetPageRejectsFractionalValues(t *testing.T) {
	m := map[string]any{"total": 42.0, "page": 1.5, "page_size": 20.0}
	if err := CheckOffsetPage(m, 42, 1, 20); err == nil {
		t.Error("小数 page 应被拒绝")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}
