package order

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
)

// 金额精确有理数运算（GC26：禁浮点、禁分 int64；移植 payment-svc internal/service/money.go
// 的已验证实现——ST2 禁跨服务 internal 引用，故本服务自持一份同口径实现）。

// amountPattern GC26 十进制金额合法形态：最多 10 位整数（DECIMAL(12,2) 位宽）、
// 最多 2 位小数、非负。显式锚定全串，拒绝 big.Rat.SetString 会接受的 "1/2"、"1e3"。
var amountPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,2})?$`)

// maxAmount DECIMAL(12,2) 可表达上界（整数位 ≤10，GC26 / common.v1.Money 同范围）。
var maxAmount = new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(10), nil))

// parseAmount 金额串 → *big.Rat。
func parseAmount(s string) (*big.Rat, error) {
	if !amountPattern.MatchString(s) {
		return nil, fmt.Errorf("order: invalid amount %q", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("order: invalid amount %q", s)
	}
	return r, nil
}

// amountEqual 数值语义等价比较（"1000" 与 "1000.00" 相等）；任一侧非法返回 false。
func amountEqual(a, b string) bool {
	ra, err := parseAmount(a)
	if err != nil {
		return false
	}
	rb, err := parseAmount(b)
	if err != nil {
		return false
	}
	return ra.Cmp(rb) == 0
}

// formatAmount2 非负 *big.Rat → 两位小数规范串（half-up 到分，全程整数运算）。
func formatAmount2(r *big.Rat) (string, error) {
	if r == nil || r.Sign() < 0 {
		return "", errors.New("order: amount must be non-negative")
	}
	scaled := new(big.Rat).Mul(r, big.NewRat(100, 1))
	num, den := scaled.Num(), scaled.Denom()
	q := new(big.Int).Quo(num, den)
	rem := new(big.Int).Rem(num, den)
	if rem.Sign() > 0 && new(big.Int).Lsh(rem, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	yuan := new(big.Int).Quo(q, big.NewInt(100))
	fen := new(big.Int).Rem(q, big.NewInt(100))
	return fmt.Sprintf("%s.%02s", yuan.String(), fen.String()), nil
}

// checkAmountRange 溢出守卫（CR2：行小计 / Σ原价 / 券额 / 净额四项均须校验，
// 高折扣多行订单券额可单独溢出——禁止只校验净额）。
func checkAmountRange(r *big.Rat) error {
	if r == nil || r.Sign() < 0 || r.Cmp(maxAmount) >= 0 {
		return errors.New("order: amount exceeds DECIMAL(12,2) range")
	}
	return nil
}

// lineSubtotal 行小计 = original_price × qty（精确乘，渲染合同与 Σ原价共用）。
func lineSubtotal(price string, qty int) (*big.Rat, error) {
	p, err := parseAmount(price)
	if err != nil {
		return nil, err
	}
	return new(big.Rat).Mul(p, new(big.Rat).SetInt64(int64(qty))), nil
}

// depositAmount 定金 = ROUND(total × 0.30, 2)（PAY18 / CR4 ⑤）。
func depositAmount(total string) (string, error) {
	t, err := parseAmount(total)
	if err != nil {
		return "", err
	}
	return formatAmount2(new(big.Rat).Mul(t, big.NewRat(30, 100)))
}

// balanceAmount 尾款 = total − deposit（减法消除舍入差，PAY18 / FF9）。
func balanceAmount(total, deposit string) (string, error) {
	t, err := parseAmount(total)
	if err != nil {
		return "", err
	}
	d, err := parseAmount(deposit)
	if err != nil {
		return "", err
	}
	return formatAmount2(new(big.Rat).Sub(t, d))
}
