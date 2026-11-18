package service

import (
	"fmt"
	"math/big"
	"regexp"
)

// amountPattern 严格十进制规范形（GC26 REST 金额入参口径：整数位 ≤10、
// 无多余前导零、小数位 ≤2；全串锚定——规范形匹配为包含语义，漏锚会放行前后杂字符）。
var amountPattern = regexp.MustCompile(`^([1-9][0-9]{0,9}|0)(\.[0-9]{1,2})?$`)

// ParseAmount 校验报价金额：严格十进制规范形 + 数值 > 0（S6：0 值同样拒绝；
// 违反 → apperr.ErrInvalidParam 由调用方包装）。通过时返回原串（规范形不变形）。
// 金额一律十进制字符串、禁浮点、禁转「分」（GC26）。
func ParseAmount(s string) (string, error) {
	if !amountPattern.MatchString(s) {
		return "", fmt.Errorf("service: amount %q not canonical decimal", s)
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", fmt.Errorf("service: amount %q not parseable", s)
	}
	if rat.Sign() <= 0 {
		return "", fmt.Errorf("service: amount %q must be positive", s)
	}
	return s, nil
}
