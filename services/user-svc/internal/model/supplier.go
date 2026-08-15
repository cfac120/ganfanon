package model

import "time"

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
type SupplierTag struct {
	ID              string    `db:"id"`
	SupplierID      string    `db:"supplier_id"`
	Category        string    `db:"category"`
	QualityStandard int       `db:"quality_standard"`
	CreatedAt       time.Time `db:"created_at"`
	UpdatedAt       time.Time `db:"updated_at"`
}
