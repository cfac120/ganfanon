package contract

import (
	"fmt"
	"math/big"

	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
)

// 金额运算一律精确十进制（math/big.Rat）+ half-up 到分（GC26 / CT2）：
// 禁浮点、禁「分」int64；全仓无 decimal 类第三方库，math/big 为该口径下唯一可选手段。

// parseAmount 解析十进制金额字符串为 big.Rat。
// 输入经 proto pattern 校验（Money.amount 只含合法十进制），解析失败为防御分支。
func parseAmount(s string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("contract: parse amount %q: invalid decimal", s)
	}
	return r, nil
}

// discountAmount 派生优惠减免 = Σ items[].subtotal − total_amount（CT2 唯一源：
// ContractRenderRequest 无 coupon_amount 字段，减免由服务端派生）。
// 负值即金额链不自洽 → ErrAmountInconsistent（不得钳为零值放行，GC26 金额非负）。
func discountAmount(items []*ca.ContractProductLine, total *big.Rat) (*big.Rat, error) {
	sum := new(big.Rat)
	for _, it := range items {
		sub, err := parseAmount(it.GetSubtotal().GetAmount())
		if err != nil {
			return nil, err
		}
		sum.Add(sum, sub)
	}
	discount := new(big.Rat).Sub(sum, total)
	if discount.Sign() < 0 {
		return nil, ErrAmountInconsistent
	}
	return discount, nil
}

// depositAndBalance 计算定金与尾款（GC26 / 方案 §5.4）：定金 = half-up 到分(total × 30%)，
// 尾款 = total − deposit 的精确减法（禁止行小计与总额各取一套基数）。
// 入参为非负金额（discount 已守卫），故 half-up 实现按非负处理。
func depositAndBalance(total *big.Rat) (deposit, balance *big.Rat) {
	thirtyPct := new(big.Rat).Mul(total, big.NewRat(30, 100))
	deposit = roundHalfUpCents(thirtyPct)
	balance = new(big.Rat).Sub(total, deposit)
	return deposit, balance
}

// roundHalfUpCents 将金额 half-up 四舍五入到分（GC26「四舍五入到分」）。
// 非负输入下 big.Int 除法向零截断与 floor 同义：余数翻倍 ≥ 除数则进 1。
func roundHalfUpCents(r *big.Rat) *big.Rat {
	scaled := new(big.Rat).Mul(r, big.NewRat(100, 1))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	if new(big.Int).Lsh(rem, 1).CmpAbs(scaled.Denom()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	return new(big.Rat).SetFrac(q, big.NewInt(100))
}

// formatMoney 渲染为固定两位小数、无千分位（CT2 已登记口径）。
// 入参均为已到分的非负金额（discount<0 已被 ErrAmountInconsistent 守卫），
// 负数截断语义不作额外处理（YAGNI：渲染路径不可达）。
func formatMoney(r *big.Rat) string {
	if r == nil {
		return "0.00"
	}
	scaled := new(big.Rat).Mul(r, big.NewRat(100, 1))
	cents := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	whole := new(big.Int).Quo(cents, big.NewInt(100))
	rem := new(big.Int).Rem(cents, big.NewInt(100))
	return fmt.Sprintf("%d.%02d", whole, rem)
}
