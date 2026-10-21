package contract

import (
	"errors"
	"math/big"
	"testing"

	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseAmount(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string // 期望的规范化小数（经 big.Rat 解析后与 SetString 结果比对）
	}{
		{"零", "0", "0"},
		{"两位小数", "199.99", "199.99"},
		{"不足一元", "0.05", "0.05"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAmount(tt.in)
			require.NoError(t, err)
			want, ok := new(big.Rat).SetString(tt.want)
			require.True(t, ok)
			assert.Equal(t, 0, got.Cmp(want))
		})
	}

	t.Run("非法十进制字符串 → 防御分支报错", func(t *testing.T) {
		_, err := parseAmount("not-a-number")
		require.Error(t, err)
	})
}

func money(amount string) *commonv1.Money {
	// currency_code 经 protovalidate in:[USD] 校验（MVP 单币种 USD，GC26）；
	// 服务层单测绕过拦截器故不校验，但 bufconn 用例走完整链必须合法。
	return &commonv1.Money{Amount: amount, CurrencyCode: "USD"}
}

func TestDiscountAmount(t *testing.T) {
	t.Run("无券：Σ subtotal = total → 0", func(t *testing.T) {
		items := []*ca.ContractProductLine{
			{Subtotal: money("60.00")},
			{Subtotal: money("40.00")},
		}
		total, _ := parseAmount("100.00")
		discount, err := discountAmount(items, total)
		require.NoError(t, err)
		assert.Equal(t, 0, discount.Cmp(new(big.Rat)))
	})

	t.Run("有券：Σ subtotal > total → 正差额", func(t *testing.T) {
		items := []*ca.ContractProductLine{
			{Subtotal: money("60.00")},
			{Subtotal: money("50.00")},
		}
		total, _ := parseAmount("100.00")
		discount, err := discountAmount(items, total)
		require.NoError(t, err)
		assert.Equal(t, "10.00", formatMoney(discount))
	})

	t.Run("Σ subtotal < total → ErrAmountInconsistent", func(t *testing.T) {
		items := []*ca.ContractProductLine{
			{Subtotal: money("90.00")},
		}
		total, _ := parseAmount("100.00")
		_, err := discountAmount(items, total)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrAmountInconsistent))
	})
}

func TestDepositAndBalance(t *testing.T) {
	total, err := parseAmount("99.99")
	require.NoError(t, err)

	deposit, balance := depositAndBalance(total)
	// 99.99 × 30% = 29.997 → half-up 到分 = 30.00
	assert.Equal(t, "30.00", formatMoney(deposit))
	// 尾款 = 总额 − 定金（精确减法）
	assert.Equal(t, "69.99", formatMoney(balance))

	// 减法自洽：deposit + balance == total
	sum := new(big.Rat).Add(deposit, balance)
	assert.Equal(t, 0, sum.Cmp(total))
}

func TestFormatMoney(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"零", "0", "0.00"},
		{"千位金额", "1234.56", "1234.56"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := parseAmount(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, formatMoney(r))
		})
	}
}
