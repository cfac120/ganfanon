package model

import "time"

// 供应商能力标签品类：product-svc 品类树 L1 材质 code，固定 5 值（requirements.md U9/PR3）。
// 打标粒度即 L1——供应商能做某材质即视为能做该材质下所有器型；与 product-svc
// categories 种子数据同步维护，变更须两侧同步（漂移后果为打标/寻源匹配口径偏差）。
const (
	CategoryBoneChina   = "bone-china"  // 骨瓷
	CategoryPorcelain   = "porcelain"   // 瓷（含白瓷/新骨瓷/强化瓷）
	CategoryStoneware   = "stoneware"   // 炻器
	CategoryEarthenware = "earthenware" // 陶
	CategoryGlass       = "glass"       // 玻璃
)

// validCategories L1 材质白名单（与角色/语言白名单同口径，大小写敏感）。
var validCategories = map[string]struct{}{
	CategoryBoneChina:   {},
	CategoryPorcelain:   {},
	CategoryStoneware:   {},
	CategoryEarthenware: {},
	CategoryGlass:       {},
}

// ValidCategory 校验品类是否在固定 5 值 L1 材质白名单内。
func ValidCategory(category string) bool {
	_, ok := validCategories[category]
	return ok
}

// 供应商能力标签质量等级：可比较大小的 6 值枚举（requirements.md U9）。
// sourcing-svc 亦定义同款 6 值常量用于入参校验与 ≥ 匹配，两服务枚举变更须同步
// （漂移后果仅为匹配口径偏差）。
const (
	QualityStandardNone    = 0 // NONE 常规品质（无特定认证）
	QualityStandardSGS     = 1 // SGS 第三方检验/验厂
	QualityStandardISO9001 = 2 // ISO9001 质量管理体系
	QualityStandardCE      = 3 // CE 欧盟合规
	QualityStandardFDA     = 4 // FDA 美国食品接触
	QualityStandardLFGB    = 5 // LFGB 德国食品接触（最严）
)

// ValidQualityStandard 校验质量等级是否在 6 值枚举范围内。
func ValidQualityStandard(v int) bool {
	return v >= QualityStandardNone && v <= QualityStandardLFGB
}

// QualityStandardName 返回枚举展示名（审计/日志用）。
func QualityStandardName(v int) string {
	switch v {
	case QualityStandardNone:
		return "NONE"
	case QualityStandardSGS:
		return "SGS"
	case QualityStandardISO9001:
		return "ISO9001"
	case QualityStandardCE:
		return "CE"
	case QualityStandardFDA:
		return "FDA"
	case QualityStandardLFGB:
		return "LFGB"
	default:
		return "UNKNOWN"
	}
}

// SupplierTag 对应 supplier_tags 表。
// 自然键 (supplier_id, category)：每供应商每品类一行，upsert 语义（U9）。
// Category 为 L1 材质 code（ValidCategory 白名单）。
// SupplierTag 供应商能力标签。json tag 即 REST 响应契约（U9 标签端点）。
type SupplierTag struct {
	ID              string    `db:"id" json:"id"`
	SupplierID      string    `db:"supplier_id" json:"supplier_id"`
	Category        string    `db:"category" json:"category"`
	QualityStandard int       `db:"quality_standard" json:"quality_standard"`
	CreatedAt       time.Time `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time `db:"updated_at" json:"updated_at"`
}
