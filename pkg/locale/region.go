package locale

import (
	"errors"
	"fmt"
)

// regionNames 固定 9 区域 ID↔名称映射（1-9），全项目唯一权威源。
// DB 不存任何区域表，users.region_id 不建外键参照，合法性一律由本文件的
// ValidRegionID* 保证；注册 / 员工创建的 region_id 校验走本表（O(1) 数组查表），
// 区域名对外输出经 RegionName* 取、不经数据库。product-svc 区域系数表
// region_coefficients 的 region_id 取值域（1–9）与本表对齐，迁移种子只落 ID、不落名称。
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

// validRegionIndex 是区域合法性判据的唯一实现（纯函数，接收名称表切片）：
// 仅「表界内且该槽位有名称映射」者合法，避免「值域」与「名称表」两处边界漂移；
// 若某区域被移出 regionNames，本判据随之拒绝，RegionName* 不会静默返回空名。
//
// 抽成纯函数便于测试用局部表覆盖「槽位留空」这一生产不可达状态，无需改写全局 regionNames。
func validRegionIndex(names []string, id int) bool {
	return id >= 1 && id < len(names) && names[id] != ""
}

// ValidRegionID 校验 int8 入参形式的 region_id，判据与 ValidRegionIDInt 同源
// （本函数即其 int8 特例，int8 值域是 int 的真子集，故直接委托）。
func ValidRegionID(id int8) bool {
	return validRegionIndex(regionNames[:], int(id))
}

// ValidRegionIDInt 校验 int 入参形式的 region_id（JSON/env 来源值域不受控）。
// 必须先按 int 值域校验再收窄为 int8 落库——直接 int8() 位截断存在绕过：任何
// ≡1..9 (mod 256) 的值（如 264、-248）截断后都会命中某合法区域。
func ValidRegionIDInt(id int) bool {
	return validRegionIndex(regionNames[:], id)
}

// ErrInvalidRegionID 表示非法 region_id，调用方可用 errors.Is 判别
// （对齐 pkg/apperr 哨兵值化口径，不做字符串匹配）。
var ErrInvalidRegionID = errors.New("locale: invalid region id")

// RegionNameInt 返回 region_id 对应的区域名称，非法 id 返回 ErrInvalidRegionID
// （消息带原始 id，便于调用方直接日志留证而不必自行拼串）。
//
// **int 来源的 region_id 须用本函数**：它按 int 值域判定，天然拦住 int8 位截断
// 绕过（264 / -248 这类 ≡1..9 (mod 256) 的值会被拒，而不会被截断成某个合法区域）。
func RegionNameInt(id int) (string, error) {
	if !ValidRegionIDInt(id) {
		return "", fmt.Errorf("%w: %d", ErrInvalidRegionID, id)
	}
	return regionNames[id], nil
}

// RegionName 返回 region_id 对应的区域名称，非法 id 返回 ErrInvalidRegionID。
//
// 入参已收窄为 int8，**不防截断**：若上游持有的是未校验的 int，必须先用
// RegionNameInt 或 ValidRegionIDInt 判定，不得写 RegionName(int8(raw))
// （那样 264 会静默返回 8 号区域名）。本函数是 RegionNameInt 的 int8 特例。
func RegionName(id int8) (string, error) {
	return RegionNameInt(int(id))
}
