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
		want string // 期望的规范化小数（big.Rat 相等即过）
	}{
		{"零", "0", "0"},
		{"两位小数", "199.99", "199.99"},
		{"不足一元", "0.05", "0.05"},
		{"整千", "1000", "1000"},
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

	// 值域守卫：big.Rat.SetString 本身进程内宽容，下列形态必须被 parseAmount 自身拒接
	// （负值经 formatMoney 会渲染出 "-50.-33" 这类畸形串，分数 / 科学计数则静默丢精度）。
	rejects := []struct{ name, in string }{
		{"非法十进制", "not-a-number"},
		{"负值", "-50.33"},
		{"分数形态", "1/3"},
		{"十六进制形态", "0x10"},
		{"科学计数形态", "1e3"},
		{"前导零", "007.00"},
		{"三位小数", "1.234"},
		{"空串", ""},
	}
	for _, tt := range rejects {
		t.Run("拒收 "+tt.name, func(t *testing.T) {
			_, err := parseAmount(tt.in)
			require.Error(t, err)
		})
	}
}

func money(amount string) *commonv1.Money {
	// currency_code 经 protovalidate in:[USD] 校验（MVP 单币种 USD，GC26）；
	// 服务层单测绕过拦截器故不校验，但 bufconn 用例走完整链必须合法。
	return &commonv1.Money{Amount: amount, CurrencyCode: "USD"}
}

// TestParseContractLines 覆盖「行金额只解一遍」：行视图与 Σ subtotal 出自同一遍历。
func TestParseContractLines(t *testing.T) {
	t.Run("多行解析与累计", func(t *testing.T) {
		items := []*ca.ContractProductLine{
			{UnitPrice: money("60.00"), Subtotal: money("60.00")},
			{UnitPrice: money("3.00"), Subtotal: money("150.00")},
		}
		lines, sum, err := parseContractLines(items)
		require.NoError(t, err)
		require.Len(t, lines, 2)
		assert.Equal(t, "3.00", formatMoney(lines[1].unit))
		assert.Equal(t, "150.00", formatMoney(lines[1].sub))
		assert.Equal(t, "210.00", formatMoney(sum))
	})

	t.Run("行小计非法 → 报错并带上行号", func(t *testing.T) {
		_, _, err := parseContractLines([]*ca.ContractProductLine{
			{UnitPrice: money("1.00"), Subtotal: money("xyz")},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "line 0")
	})

	t.Run("行单价非法 → 报错", func(t *testing.T) {
		_, _, err := parseContractLines([]*ca.ContractProductLine{
			{UnitPrice: money("abc"), Subtotal: money("1.00")},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "line 0")
	})

	t.Run("空明细 → sum 为零值、不报错", func(t *testing.T) {
		lines, sum, err := parseContractLines(nil)
		require.NoError(t, err)
		assert.Empty(t, lines)
		assert.Equal(t, 0, sum.Sign())
	})
}

// TestDiscountAmount 取 Σ subtotal 作入参（行解析由 parseContractLines 负责，本函数只做减法与负值守卫）。
func TestDiscountAmount(t *testing.T) {
	// sumOf 解析一批小计并返回 Σ（行单价在本函数无关，取同值以过 parseContractLines 的全字段校验）。
	sumOf := func(t *testing.T, subtotals ...string) *big.Rat {
		t.Helper()
		items := make([]*ca.ContractProductLine, len(subtotals))
		for i, s := range subtotals {
			items[i] = &ca.ContractProductLine{UnitPrice: money(s), Subtotal: money(s)}
		}
		_, sum, err := parseContractLines(items)
		require.NoError(t, err)
		return sum
	}

	t.Run("无券：Σ subtotal = total → 0", func(t *testing.T) {
		sum := sumOf(t, "60.00", "40.00")
		total, _ := parseAmount("100.00")
		discount, err := discountAmount(sum, total)
		require.NoError(t, err)
		assert.Equal(t, 0, discount.Cmp(new(big.Rat)))
	})

	t.Run("有券：Σ subtotal > total → 正差额", func(t *testing.T) {
		sum := sumOf(t, "60.00", "50.00")
		total, _ := parseAmount("100.00")
		discount, err := discountAmount(sum, total)
		require.NoError(t, err)
		assert.Equal(t, "10.00", formatMoney(discount))
	})

	t.Run("Σ subtotal < total → ErrAmountInconsistent", func(t *testing.T) {
		sum := sumOf(t, "90.00")
		total, _ := parseAmount("100.00")
		_, err := discountAmount(sum, total)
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
