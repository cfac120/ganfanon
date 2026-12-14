// Package model 定义产品域（SPU / SKU / 分类 / 媒体 / 系数）的领域结构。
// 纯领域零 I/O（GC25）：只承载常量与数据形状，持久化 SQL 一律在 store 层。
package model

import "time"

// SPU 状态（products.status 枚举字面值，PR1 为唯一源）。
const (
	StatusOnSale   = "on_sale"
	StatusDraft    = "draft"
	StatusOffShelf = "off_shelf"
)

// 器型白名单（PR1 skus.shape_code 固定枚举；slug 直传，免映射）。
var shapeCodes = map[string]bool{
	"plates": true, "bowls": true, "cups-mugs": true, "serving": true, "set": true,
}

// L1 材质分类白名单（PR3 五类；slug 直传，客户端与服务端以 code 为材质标识）。
var categoryCodes = map[string]bool{
	"bone-china": true, "porcelain": true, "stoneware": true, "earthenware": true, "glass": true,
}

// ShapeDisplay 是器型 code → 展示名（PR9 登记 5 值）；键集必须与 shapeCodes 一致，
// 故与本白名单相邻声明：新增器型时两处同改，避免 skuSpec 静默产出空展示名。
var ShapeDisplay = map[string]string{
	"plates": "Plates", "bowls": "Bowls", "cups-mugs": "Cups & Mugs", "serving": "Serving", "set": "Set",
}

// ValidShapeCode 判定器型 code 是否在白名单内（PR1）。
func ValidShapeCode(s string) bool { return shapeCodes[s] }

// ValidCategoryCode 判定 L1 材质 code 是否在白名单内（PR3）。
func ValidCategoryCode(s string) bool { return categoryCodes[s] }

// ShapeCodes 返回器型白名单副本（REST binding / gRPC 校验共用的取值源）。
func ShapeCodes() []string {
	out := make([]string, 0, len(shapeCodes))
	for c := range shapeCodes {
		out = append(out, c)
	}
	return out
}

// 媒体桶与种类字面值（PR1 media 表；PR5 三桶中本服务持前两桶）。
const (
	BucketProductMedia   = "product-media"
	BucketPromotionMedia = "promotion-media"
	KindGallery          = "gallery"
	KindDetail           = "detail"
)

// Product 是花色系列（SPU：材质 × 花色 = 一行）。db tag 与迁移逐字段一致
// （dbtest.VerifyColumns 校验依据）。
type Product struct {
	ID          string    `db:"id"`
	CategoryID  string    `db:"category_id"`
	Name        string    `db:"name"`
	Description *string   `db:"description"`
	Pattern     string    `db:"pattern"`
	Status      string    `db:"status"`
	Featured    bool      `db:"featured"`
	CreatedAt   time.Time `db:"created_at"`
	UpdatedAt   time.Time `db:"updated_at"`
}

// Sku 是 SPU 下的选购变体（器型 × 尺寸 = 一行，即货号）。
// BasePrice 为十进制字符串（GC26 禁浮点）；Specs 为 JSON 原文的字符串承载。
type Sku struct {
	ID        string    `db:"id"`
	ProductID string    `db:"product_id"`
	ShapeCode string    `db:"shape_code"`
	SizeLabel string    `db:"size_label"`
	Specs     *string   `db:"specs"`
	BasePrice string    `db:"base_price"`
	Moq       uint32    `db:"moq"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

// Category 是 L1 材质分类节点（PR3：仅单层，parent_id 结构预留）。
// NameI18N 为 JSON 原文（en + zh 两语言种子）。
type Category struct {
	ID       string  `db:"id"`
	Code     string  `db:"code"`
	NameI18N string  `db:"name_i18n"`
	ParentID *string `db:"parent_id"`
}

// Media 是媒体登记行（预签名时 usable=0，回流判定后置 1，PR1 / GC29a）。
// PresignedBy = 预签发人（GC29a 的 `upload:presign_pend:{user_id}` 记账方）：回流首次判定后的
// DECR 必须打在同一键上，否则预签名与回流由不同 admin 完成时该账号并发额度只能等 30min TTL 兜底。
type Media struct {
	ObjectKey          string     `db:"object_key"`
	Bucket             string     `db:"bucket"`
	ProductID          *string    `db:"product_id"`
	Kind               string     `db:"kind"`
	PresignedBy        *string    `db:"presigned_by"`
	ThumbnailObjectKey *string    `db:"thumbnail_object_key"`
	DetailObjectKey    *string    `db:"detail_object_key"`
	Usable             bool       `db:"usable"`
	JudgedAt           *time.Time `db:"judged_at"`
	CleanupClaimedAt   *time.Time `db:"cleanup_claimed_at"`
	CreatedAt          time.Time  `db:"created_at"`
}
