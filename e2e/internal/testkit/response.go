package testkit

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ErrorWant 描述期望的错误 envelope（E5/E10）。Message 精确锁；MessageAnyOf 接受同义文案（⑱）；
// 均空则不锁 message（⑯ 只断言 code）。40002/40003 必须携带非空 details，其余错误仅三字段。
type ErrorWant struct {
	HTTP         int
	Code         int
	Message      string
	MessageAnyOf []string
}

// CheckStatus 断言 HTTP 状态码。
func CheckStatus(resp *RawResponse, want int) error {
	if resp.Status != want {
		return fmt.Errorf("HTTP status = %d, want %d (body=%s)", resp.Status, want, truncateBody(resp.Body))
	}
	return nil
}

// CheckNoBody 断言无响应体（204 / 413 空体例外，GC53）。
func CheckNoBody(resp *RawResponse) error {
	if len(resp.Body) != 0 {
		return fmt.Errorf("期望无响应体，实得 %s", truncateBody(resp.Body))
	}
	return nil
}

// CheckError 断言错误 envelope：HTTP + code + trace_id 非空 + message（可选）+ details 排他边界（E5/FE7）。
// 返回解码 map 供进一步断言。40002/40003 必须带非空 details 差异行，其余错误仅允许三字段。
func CheckError(resp *RawResponse, want ErrorWant) (map[string]any, error) {
	if err := CheckStatus(resp, want.HTTP); err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(resp.Body, &m); err != nil {
		return nil, fmt.Errorf("错误体非 JSON envelope: %w (body=%s)", err, truncateBody(resp.Body))
	}
	codeF, ok := m["code"].(float64)
	if !ok || codeF != float64(want.Code) {
		return nil, fmt.Errorf("错误 code 类型或数值不符，want %d", want.Code)
	}
	if tid, _ := m["trace_id"].(string); tid == "" {
		return nil, fmt.Errorf("错误体 trace_id 为空（须非空）")
	}
	// E5：错误体恒为 code/message/trace_id 三字段；⑯ 只断言 code 时 message 仍须存在且非空。
	msg, _ := m["message"].(string)
	if msg == "" {
		return nil, fmt.Errorf("错误体 message 为空（E5：错误体恒为 code/message/trace_id 三字段）")
	}
	if want.Message != "" && msg != want.Message {
		return nil, fmt.Errorf("错误 message 与登记文案不符（实际长度=%d，期望长度=%d）", len(msg), len(want.Message))
	}
	if len(want.MessageAnyOf) > 0 {
		matched := false
		for _, alt := range want.MessageAnyOf {
			if msg == alt {
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("错误 message 不在登记同义文案集（实际长度=%d）", len(msg))
		}
	}
	keys := []string{"code", "message", "trace_id"}
	if want.Code == 40002 || want.Code == 40003 {
		keys = append(keys, "details")
	}
	if err := CheckExactKeys(m, keys...); err != nil {
		return nil, fmt.Errorf("错误 envelope 字段集不符: %w", err)
	}
	if want.Code == 40002 || want.Code == 40003 {
		details, ok := m["details"].([]any)
		if !ok || len(details) == 0 {
			return nil, fmt.Errorf("code %d 须含非空 details 差异行", want.Code)
		}
	}
	return m, nil
}

// CheckNoStore 断言 Cache-Control: no-store（三个 GET 例外，C.5⑧）。
func CheckNoStore(resp *RawResponse) error {
	cc := resp.Header.Get("Cache-Control")
	if !strings.Contains(strings.ToLower(cc), "no-store") {
		return fmt.Errorf("Cache-Control = %q, want no-store", cc)
	}
	return nil
}

var decimalStringRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,2})?$`)

// CheckDecimalString 断言金额字段是 GC26 规范十进制字符串（整数位<=10、无前导零、小数<=2 位、非负）。
// 只验形态不比值：列表项金额没有可独立比对的期望值时用它（如公开列表的 price_from），不得拿值自比。
func CheckDecimalString(got string) error {
	if !decimalStringRe.MatchString(got) {
		return fmt.Errorf("金额 %q 非 GC26 规范十进制字符串", got)
	}
	return nil
}

// CheckDecimalEqual 以精确十进制（big.Rat）比较金额字符串，禁 float64（GC26）。
func CheckDecimalEqual(got, want string) error {
	if !decimalStringRe.MatchString(got) {
		return fmt.Errorf("金额 %q 非 GC26 规范十进制字符串", got)
	}
	if !decimalStringRe.MatchString(want) {
		return fmt.Errorf("期望金额 %q 非 GC26 规范十进制字符串", want)
	}
	g, ok := new(big.Rat).SetString(got)
	if !ok {
		return fmt.Errorf("金额 %q 非合法十进制", got)
	}
	w, ok := new(big.Rat).SetString(want)
	if !ok {
		return fmt.Errorf("期望金额 %q 非合法十进制", want)
	}
	if g.Cmp(w) != 0 {
		return fmt.Errorf("金额 %s != %s（精确十进制）", got, want)
	}
	return nil
}

var ratioStringRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// CheckRatioEqual 以精确十进制（big.Rat）比较比率字符串（如 discount_rate 的 DECIMAL(4,3)）：提交 "0.20"、
// 读回 "0.200" 是同一个值，禁 float64（GC26 精神）。只接受无符号纯十进制，小数位形态不在此校验。
func CheckRatioEqual(got, want string) error {
	if !ratioStringRe.MatchString(got) {
		return fmt.Errorf("比率 %q 非纯十进制字符串", got)
	}
	if !ratioStringRe.MatchString(want) {
		return fmt.Errorf("期望比率 %q 非纯十进制字符串", want)
	}
	g, ok := new(big.Rat).SetString(got)
	if !ok {
		return fmt.Errorf("比率 %q 非合法十进制", got)
	}
	w, ok := new(big.Rat).SetString(want)
	if !ok {
		return fmt.Errorf("期望比率 %q 非合法十进制", want)
	}
	if g.Cmp(w) != 0 {
		return fmt.Errorf("比率 %s != %s（精确十进制）", got, want)
	}
	return nil
}

// ExpectRatioEqual 断言比率字符串与期望值数值相等。
func ExpectRatioEqual(t *testing.T, got, want string) {
	t.Helper()
	if err := CheckRatioEqual(got, want); err != nil {
		t.Fatal(err)
	}
}

// CheckISO8601UTC 断言时间为 ISO 8601 UTC（Z 后缀，GC56/FE11）。
func CheckISO8601UTC(s string) error {
	if !strings.HasSuffix(s, "Z") {
		return fmt.Errorf("时间 %q 须 ISO8601 UTC（Z 后缀）", s)
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
		return fmt.Errorf("时间 %q 非合法 ISO8601: %w", s, err)
	}
	return nil
}

// CheckExactKeys 断言原始 map 的精确键集合（封闭清单字段集；缺键/多键均失败）。
func CheckExactKeys(m map[string]any, keys ...string) error {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	for k := range m {
		if !want[k] {
			return fmt.Errorf("多余键 %q（封闭清单精确键集合）", k)
		}
	}
	for k := range want {
		if _, ok := m[k]; !ok {
			return fmt.Errorf("缺键 %q（封闭清单精确键集合）", k)
		}
	}
	return nil
}

// CheckOffsetPage 断言 offset 分页响应 total/page/page_size（C.5②）。
// total 由调用方传入（通常取自同一响应）：只验存在且为整数形态，不与 items 条数做独立比对；
// page / page_size 为回显值与期望值的真断言。
func CheckOffsetPage(m map[string]any, total, page, pageSize int) error {
	for _, f := range []struct {
		key  string
		want int
	}{{"total", total}, {"page", page}, {"page_size", pageSize}} {
		v, ok := m[f.key].(float64)
		if !ok {
			return fmt.Errorf("分页缺 %s 字段", f.key)
		}
		if v != float64(f.want) {
			return fmt.Errorf("分页 %s = %v, want %d（须为整数）", f.key, v, f.want)
		}
	}
	return nil
}

// CheckCursorPage 断言游标分页响应 items[]，并验 next_cursor 形态（缺省=无更多，合法；
// 存在则须为字符串）（C.5②）。
func CheckCursorPage(m map[string]any) error {
	if _, ok := m["items"].([]any); !ok {
		return fmt.Errorf("游标分页缺 items[] 字段")
	}
	if v, ok := m["next_cursor"]; ok {
		if _, isStr := v.(string); !isStr {
			return fmt.Errorf("游标分页 next_cursor 须为字符串，实得 %T", v)
		}
	}
	return nil
}

// TruncateBody 返回脱敏且截断的响应体副本（GC46：经 redactBody，禁入值不入错误输出）。
// 供各套件在自建断言失败时安全地附带响应体定位问题。
func TruncateBody(b []byte) string { return truncateBody(b) }

func truncateBody(b []byte) string {
	const max = 256
	redacted := redactBody(b)
	if len(redacted) > max {
		return redacted[:max] + "…"
	}
	return redacted
}

// ---- Expect* 薄包装（失败即 t.Fatal）----

func ExpectStatus(t *testing.T, resp *RawResponse, want int) {
	t.Helper()
	if err := CheckStatus(resp, want); err != nil {
		t.Fatal(err)
	}
}

func ExpectNoBody(t *testing.T, resp *RawResponse) {
	t.Helper()
	if err := CheckNoBody(resp); err != nil {
		t.Fatal(err)
	}
}

func ExpectError(t *testing.T, resp *RawResponse, want ErrorWant) map[string]any {
	t.Helper()
	m, err := CheckError(resp, want)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ExpectNoStore(t *testing.T, resp *RawResponse) {
	t.Helper()
	if err := CheckNoStore(resp); err != nil {
		t.Fatal(err)
	}
}

func ExpectDecimalEqual(t *testing.T, got, want string) {
	t.Helper()
	if err := CheckDecimalEqual(got, want); err != nil {
		t.Fatal(err)
	}
}

func ExpectDecimalString(t *testing.T, got string) {
	t.Helper()
	if err := CheckDecimalString(got); err != nil {
		t.Fatal(err)
	}
}

func ExpectISO8601UTC(t *testing.T, s string) {
	t.Helper()
	if err := CheckISO8601UTC(s); err != nil {
		t.Fatal(err)
	}
}

// CheckUTCFields 逐键核对响应里的时间列：键必须存在、非 null 时须为 ISO 8601 UTC 字符串
// （可为 null 的时间列在事件未发生时为 null，跳过）。封闭清单响应须把全部时间列传进来——
// 只挑其中一两个核对，其余列退化为本地时区或带偏移时不会被发现（纪律 4 / GC56）。
func CheckUTCFields(m map[string]any, keys ...string) error {
	for _, k := range keys {
		v, ok := m[k]
		if !ok {
			return fmt.Errorf("缺时间键 %q", k)
		}
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("时间键 %q 非字符串: %T", k, v)
		}
		if err := CheckISO8601UTC(s); err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
	}
	return nil
}

// ExpectUTCFields 是 CheckUTCFields 的 Fatal 版。
func ExpectUTCFields(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	if err := CheckUTCFields(m, keys...); err != nil {
		t.Fatal(err)
	}
}

func ExpectExactKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	if err := CheckExactKeys(m, keys...); err != nil {
		t.Fatal(err)
	}
}

// DecodeJSON 解码响应体到 dst（失败 t.Fatal）。
func DecodeJSON(t *testing.T, resp *RawResponse, dst any) {
	t.Helper()
	if err := json.Unmarshal(resp.Body, dst); err != nil {
		t.Fatalf("解码响应 JSON: %v (body=%s)", err, truncateBody(resp.Body))
	}
}
