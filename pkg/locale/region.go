package locale

import "fmt"

// regionNames 固定 9 区域 ID→名称映射（1-9）。
// user-svc 为区域定义（ID↔名称）权威源（U1 regions 表，迁移 000004），
// 本常量映射与表种子数据同源同步（变更须同时改两处）；注册/员工创建的
// region_id 校验走常量（O(1)，表供展示/查询）。product-svc 不建 regions 表，
// region_prices 仅作 region→价格系数映射（PR4/PR13），直接引用本词汇。
var regionNames = [10]string{
	1: "East Asia",
	2: "Southeast Asia",
	3: "Middle East",
	4: "Western Europe",
	5: "Central Eastern Europe",
	6: "North America",
	7: "South America",
	8: "Africa",
	9: "Oceania",
}

// ValidRegionID 校验 region_id 是否在固定 9 区域范围内。
func ValidRegionID(id int8) bool { return id >= 1 && id <= 9 }

// ValidRegionIDInt 校验 int 入参形式的 region_id（JSON/env 来源值域不受控）。
// 必须先按 int 值域校验再收窄为 int8 落库——直接 int8() 位截断存在绕过：
// 任何 ≡1..9 (mod 256) 的值（如 264、-248）截断后都会命中某合法区域。
func ValidRegionIDInt(id int) bool { return id >= 1 && id <= 9 }

// RegionName 返回 region_id 对应的区域名称，非法 id 返回错误。
func RegionName(id int8) (string, error) {
	if !ValidRegionID(id) {
		return "", fmt.Errorf("locale: invalid region id %d", id)
	}
	return regionNames[id], nil
}
