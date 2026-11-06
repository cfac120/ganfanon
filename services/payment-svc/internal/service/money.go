package service

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
)

// amountPattern 是 GC26 十进制金额的合法形态：最多 10 位整数（DECIMAL(12,2) 位宽）、
// 最多 2 位小数、非负。显式锚定全串，拒绝 big.Rat.SetString 会接受的 "1/2"、"1e3" 等表达。
var amountPattern = regexp.MustCompile(`^[0-9]{1,10}(\.[0-9]{1,2})?$`)

// parseAmount 把金额串解析为 *big.Rat（禁浮点、禁分 int64，GC26）。
func parseAmount(s string) (*big.Rat, error) {
	if !amountPattern.MatchString(s) {
		return nil, fmt.Errorf("payment: invalid amount %q", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("payment: invalid amount %q", s)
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

// formatAmount2 把非负 *big.Rat 渲染为两位小数规范串（half-up 到分）。
// 全程整数运算，不出现 float64 / 分 int64（GC26 / PAY18）。
func formatAmount2(r *big.Rat) (string, error) {
	if r == nil || r.Sign() < 0 {
		return "", errors.New("payment: amount must be non-negative")
	}
	// cents = round_half_up(r × 100)：scaled = num/den，q + (2*rem >= den)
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

// zeroMoney 统计零值口径（PAY15）：四个 Money 无数据时一律 "0" + USD，不得返回 nil。
func zeroMoney() (amount, currencyCode string) {
	return "0", "USD"
}
