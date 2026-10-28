package contract

import (
	"fmt"
	"math/big"
	"regexp"

	ca "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
)

// 金额运算一律精确十进制（math/big.Rat）+ half-up 到分（GC26 / CT2）：
// 禁浮点、禁「分」int64；全仓无 decimal 类第三方库，math/big 为该口径下唯一可选手段。

// amountPattern 与 common.v1.Money.amount 的 protovalidate pattern 同口径（GC26：非负十进制、
// ≤ 2 位小数、整数部分无前导零）。parseAmount 自身收口值域，不依赖入口校验：
// big.Rat.SetString 除十进制外还接受 "1/3" / "0x10" / "1e3" 等形态，负值经 formatMoney
// 会渲染出 "-50.-33" 这类畸形串——金额一旦从非 protovalidate 源（库内回读 / 内部重放）
// 流入，无守卫即静默产出错值而不报错。
var amountPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})([.][0-9]{1,2})?$`)

// parseAmount 解析十进制金额字符串为 big.Rat。
// 不符 amountPattern（负值 / 科学计数 / 分数 / 十六进制 / 前导零）即报错，不做归一化尝试。
func parseAmount(s string) (*big.Rat, error) {
	if !amountPattern.MatchString(s) {
		return nil, fmt.Errorf("contract: parse amount %q: not a plain non-negative decimal (max 2 fraction digits)", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("contract: parse amount %q: invalid decimal", s)
	}
	return r, nil
}

// parsedLine 是一行明细的已解析金额——渲染视图与 Σ subtotal 共用的唯一解析结果。
type parsedLine struct {
	unit *big.Rat
	sub  *big.Rat
}

// parseContractLines 单次遍历渲染明细：解析行单价 / 小计并累计 Σ subtotal。
// 行金额只解一遍（原先 discount 与视图各解一遍，同一输入两套错误分支）。
// 解析失败为防御分支（protovalidate 金额 pattern 后不可达），调用方按依赖故障处置。
func parseContractLines(items []*ca.ContractProductLine) ([]parsedLine, *big.Rat, error) {
	lines := make([]parsedLine, len(items))
	sum := new(big.Rat)
	for i, it := range items {
		unit, err := parseAmount(it.GetUnitPrice().GetAmount())
		if err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", i, err)
		}
		sub, err := parseAmount(it.GetSubtotal().GetAmount())
		if err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", i, err)
		}
		lines[i] = parsedLine{unit: unit, sub: sub}
		sum.Add(sum, sub)
	}
	return lines, sum, nil
}

// discountAmount 派生优惠减免 = Σ subtotal − total_amount（CT2 唯一源：
// ContractRenderRequest 无 coupon_amount 字段，减免由服务端派生）。
// 负值即金额链不自洽 → ErrAmountInconsistent（不得钳为零值放行，GC26 金额非负）。
func discountAmount(sum, total *big.Rat) (*big.Rat, error) {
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
