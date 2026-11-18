package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestParseAmount — GC26 严格十进制规范形（整数位 ≤10、无前导零、小数位 ≤2）+ 数值 >0（S6）：
// 规范形返回原串；越界 / 非规范 / 零值 / 负值一律拒绝。
func TestParseAmount(t *testing.T) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{name: "两位小数规范形", in: "12.34", ok: true},
		{name: "一位小数", in: "0.50", ok: true},
		{name: "整数", in: "100", ok: true},
		{name: "整数位恰 10 位", in: "1234567890.99", ok: true},
		{name: "0.01 最小正值", in: "0.01", ok: true},
		{name: "零值拒绝", in: "0.00", ok: false},
		{name: "零整数位拒绝", in: "0", ok: false},
		{name: "负值拒绝", in: "-1.00", ok: false},
		{name: "前导零拒绝", in: "05.00", ok: false},
		{name: "整数位 11 位拒绝", in: "12345678901.00", ok: false},
		{name: "三位小数拒绝", in: "1.001", ok: false},
		{name: "空串拒绝", in: "", ok: false},
		{name: "非数字拒绝", in: "abc", ok: false},
		{name: "科学计数拒绝", in: "1e3", ok: false},
		{name: "前后杂字符拒绝", in: " 1.00", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAmount(tc.in)
			if tc.ok {
				assert.NoError(t, err)
			} else {
				assert.Error(t, err)
			}
		})
	}
}
