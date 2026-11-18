package service

import (
	"sort"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// MatchSuppliers S4 匹配三判据纯函数（② 账号 active 已由 store 查询过滤，
// 本函数只判 ①③）：
//   - ① 材质全量覆盖——订单材质集合 ⊆ 供应商标签材质集合，缺一种即整体不匹配
//     （不得降为单 category 精确匹配）；
//   - ③ 质量等级覆盖——供应商在订单所涉材质行上的最低 quality_standard ≥ 寻源要求
//     （数值比较 0 NONE < … < 5 LFGB；任一所涉材质不达标即整体不匹配）。
//
// 无标签供应商不被匹配。返回按 supplier_id 升序的命中集合（邀约写入与 #7 接收人顺序稳定）。
func MatchSuppliers(caps []model.SupplierCapability, categories []string, required int) []string {
	matched := make([]string, 0, len(caps))
	for _, c := range caps {
		best := make(map[string]int, len(c.Tags))
		for _, t := range c.Tags {
			best[t.Category] = t.QualityStandard
		}
		if len(best) == 0 {
			continue // 无标签供应商不被匹配（S4）
		}
		ok := true
		minQuality := model.QualityLFGB + 1
		for _, cat := range categories {
			q, has := best[cat]
			if !has {
				ok = false // ① 材质未全量覆盖
				break
			}
			if q < minQuality {
				minQuality = q
			}
		}
		if !ok {
			continue
		}
		if minQuality < required {
			continue // ③ 所涉材质最低质量不达标
		}
		matched = append(matched, c.SupplierID)
	}
	sort.Strings(matched)
	return matched
}
