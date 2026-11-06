package service

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMoney_ParseAndEqual — 金额解析与数值语义等价（GC26）："1000" 与 "1000.00" 相等；
// 拒绝负值、超两位小数、非十进制与超 DECIMAL(12,2) 整数位宽。
func TestMoney_ParseAndEqual(t *testing.T) {
	valid := []struct {
		in    string
		equal string
	}{
		{"1000", "1000.00"},
		{"1000.00", "1000"},
		{"0.05", "0.05"},
		{"1000000000.00", "1000000000.00"},
		{"0", "0.00"},
	}
	for _, tc := range valid {
		_, err := parseAmount(tc.in)
		require.NoErrorf(t, err, "parse %q", tc.in)
		assert.Truef(t, amountEqual(tc.in, tc.equal), "amountEqual(%q, %q)", tc.in, tc.equal)
	}
	assert.False(t, amountEqual("1000", "1000.01"))

	invalid := []string{"", "abc", "1.2.3", "-5", "1.234", "1/2", "1e3", "10000000000", " 100", "+1"}
	for _, in := range invalid {
		_, err := parseAmount(in)
		assert.Errorf(t, err, "parse %q 应失败", in)
	}
}

// TestMoney_FormatAmount2 — 两位 half-up 渲染：只经 big.Rat 整数运算，不出现 float64 / 分 int64。
// 入参直接以 Rat 构造（三位小数的中间精度是 Rat 的合法值，parseAmount 按 DECIMAL(12,2) 拒绝）。
func TestMoney_FormatAmount2(t *testing.T) {
	cases := []struct {
		num, den int64
		want     string
	}{
		{1000, 1, "1000.00"},
		{5, 1000, "0.01"}, // 0.005 half-up 进位
		{4, 1000, "0.00"},
		{1005, 1000, "1.01"},
		{5, 100, "0.05"},
		{0, 1, "0.00"},
	}
	for _, tc := range cases {
		got, err := formatAmount2(big.NewRat(tc.num, tc.den))
		require.NoError(t, err)
		assert.Equalf(t, tc.want, got, "formatAmount2(%d/%d)", tc.num, tc.den)
	}

	// 负值不得渲染（金额恒非负）
	_, err := formatAmount2(big.NewRat(-5, 100))
	assert.Error(t, err)
}

// TestMoney_ZeroMoney — 统计零值口径：四个 Money 无数据时统一 "0" + USD（PAY15）。
func TestMoney_ZeroMoney(t *testing.T) {
	amount, code := zeroMoney()
	assert.Equal(t, "0", amount)
	assert.Equal(t, "USD", code)
}
