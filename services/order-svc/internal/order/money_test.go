package order

import (
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFormatAmount2_HalfUp — GR107：half-up 到分边界（全程整数运算，禁浮点）。
func TestFormatAmount2_HalfUp(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"0", "0.00"},
		{"3.015", "3.02"},   // 半分进位
		{"3.0149", "3.01"},  // 不足半分舍去
		{"0.005", "0.01"},
		{"2.675", "2.68"},
		{"9999999999.99", "9999999999.99"},
	}
	for _, c := range cases {
		r, ok := new(big.Rat).SetString(c.in)
		require.True(t, ok, "parse %s", c.in)
		got, err := formatAmount2(r)
		require.NoError(t, err, "format %s", c.in)
		assert.Equal(t, c.want, got, "format %s", c.in)
	}
	t.Run("负值拒绝", func(t *testing.T) {
		_, err := formatAmount2(big.NewRat(-1, 100))
		require.Error(t, err)
	})
	t.Run("nil 拒绝", func(t *testing.T) {
		_, err := formatAmount2(nil)
		require.Error(t, err)
	})
}

// TestAmountEqual_NumericSemantics — GR107：数值语义等价（"1000" == "1000.00"），
// 任一侧非法返回 false。
func TestAmountEqual_NumericSemantics(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"1000", "1000.00", true},
		{"0", "0.00", true},
		{"10.00", "10.01", false},
		{"10.00", "10.0", true},
		{"1/2", "0.50", false},
		{"1e3", "1000", false},
		{"", "0", false},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, amountEqual(c.a, c.b), "amountEqual(%q,%q)", c.a, c.b)
	}
}

// TestCheckAmountRange_Boundary — GR107：DECIMAL(12,2) 上界（< 10^10）与非负守卫。
func TestCheckAmountRange_Boundary(t *testing.T) {
	ok, _ := new(big.Rat).SetString("9999999999.99")
	require.NoError(t, checkAmountRange(ok), "上界内合法")
	over, _ := new(big.Rat).SetString("10000000000.00")
	require.Error(t, checkAmountRange(over), "达 10^10 拒绝")
	require.Error(t, checkAmountRange(big.NewRat(-1, 1)), "负值拒绝")
	require.Error(t, checkAmountRange(nil), "nil 拒绝")
}

// TestDepositBalance_Rounding — GR107：定金 30% half-up、尾款减法消除舍入差。
func TestDepositBalance_Rounding(t *testing.T) {
	d, err := depositAmount("10.05")
	require.NoError(t, err)
	assert.Equal(t, "3.02", d, "10.05×0.30=3.015 → half-up 3.02")
	b, err := balanceAmount("10.05", d)
	require.NoError(t, err)
	assert.Equal(t, "7.03", b, "尾款 = total − deposit")
}