package product

import (
	"encoding/json"
	"time"
)

// 本文件承载 §9.2 产品域请求 / 响应 DTO（字段名即 JSON 键，金额一律十进制字符串，
// 日期 ISO 8601 UTC——E5 / GC26 / FE1）。类型定义属组件④ 清单、组件③ 入站端口引用。

// ListProductsQuery 是产品列表查询入参（PR8 谓词 + PR22 sort/limit）。
type ListProductsQuery struct {
	Keyword         string
	CategoryCode    string
	Page            int
	PageSize        int
	Sort            string // 仅 "newest"
	Limit           int    // 首页 ≤20（PR22）
	QualityStandard *uint32
	RegionID        int8 // 0 = 未登录（按 DEFAULT_REGION_ID 计价，PR4）
}

// ProductListItem 是产品列表项（SPU 花色系列，PR1）。
type ProductListItem struct {
	ProductID    string  `json:"product_id"`
	Name         string  `json:"name"`
	Pattern      string  `json:"pattern"`
	Category     string  `json:"category"`
	ThumbnailURL *string `json:"thumbnail_url"` // 无图 null（PR22）
	PriceFrom    string  `json:"price_from"`    // 全 SKU 展示价最小值（PR4）
}

// ProductListResp 是产品列表响应（GC23 结构）。
type ProductListResp struct {
	Items    []ProductListItem `json:"items"`
	Total    int64             `json:"total"`
	Page     int               `json:"page"`
	PageSize int               `json:"page_size"`
}

// AdminProductListItem 是管理端列表项（同构另增 status/description/featured）。
type AdminProductListItem struct {
	ProductID    string  `json:"product_id"`
	Name         string  `json:"name"`
	Pattern      string  `json:"pattern"`
	Category     string  `json:"category"`
	Status       string  `json:"status"`
	Description  *string `json:"description"`
	Featured     bool    `json:"featured"`
	ThumbnailURL *string `json:"thumbnail_url"`
	PriceFrom    string  `json:"price_from"`
}

// AdminProductListResp 是管理端产品列表响应（全状态）。
type AdminProductListResp struct {
	Items    []AdminProductListItem `json:"items"`
	Total    int64                  `json:"total"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"page_size"`
}

// DetailSkuItem 是详情页 SKU 矩阵行（价格随详情一次性下发，PR4）。
type DetailSkuItem struct {
	SKUID     string          `json:"sku_id"`
	ShapeCode string          `json:"shape_code"`
	SizeLabel string          `json:"size_label"`
	Specs     json.RawMessage `json:"specs"`
	Moq       uint32          `json:"moq"`
	Price     string          `json:"price"`                // 该访问者区域展示价（十进制字符串）
	BasePrice string          `json:"base_price,omitempty"` // 仅管理端编辑表单回填（AdminProductDetailResp）
}

// ProductDetailResp 是公开详情响应（CL13）。
// SPU 字段集以 §9.2 `GET /api/v1/products/{id}` 行为唯一源：
// product_id / name / pattern / category / description / **featured**。
type ProductDetailResp struct {
	ProductID            string          `json:"product_id"`
	Name                 string          `json:"name"`
	Pattern              string          `json:"pattern"`
	Category             string          `json:"category"`
	Description          *string         `json:"description"`
	Featured             bool            `json:"featured"`       // 人工置顶（PR22；§9.2 详情行字段集含本字段）
	GalleryImages        []GalleryImage  `json:"gallery_images"` // judged_at 升序，首项即列表卡图
	DetailImageURL       *string         `json:"detail_image_url"`
	AvailableCouponCount *int            `json:"available_coupon_count"` // 仅 customer 登录态；匿名/非 customer 为 null（§9.2 口径）
	Skus                 []DetailSkuItem `json:"skus"`
}

// GalleryImage 是轮播 / 列表 card 图项。
type GalleryImage struct {
	ThumbnailURL string `json:"thumbnail_url"`
}

// AdminProductDetailResp = ProductDetailResp + status（PR9 管理端读不受在售约束）。
// `featured` 已在 ProductDetailResp 内（§9.2 公开详情与管理端详情同字段集），不另设重复字段。
type AdminProductDetailResp struct {
	ProductDetailResp
	Status string `json:"status"`
}

// SkuSnapshot 是 GetSku 的响应快照（PR9 出参契约；order-svc 落 order_items 快照）。
type SkuSnapshot struct {
	SKUID       string
	ProductID   string
	Category    string
	ProductName string
	Spec        string
	Moq         uint32
	Pattern     string
}

// ProductStatsResp 是 Dashboard 统计响应（PR9 字段清单）。
type ProductStatsResp struct {
	TotalProducts        int64            `json:"total_products"`
	OnSaleProducts       int64            `json:"on_sale_products"`
	OffShelfProducts     int64            `json:"off_shelf_products"`
	CategoryDistribution map[string]int64 `json:"category_distribution"`
}

// CategoryItem 是分类响应项（PR3：id 仅作关联，code 为材质标识）。
type CategoryItem struct {
	ID   string `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

// PromotionItem 是首页宣传位项（PR22）。
type PromotionItem struct {
	ObjectKey string `json:"object_key"`
	PublicURL string `json:"public_url"`
}

// CreateProductReq 是产品创建 / 编辑请求体（PR2 / §9.2）。
type CreateProductReq struct {
	Name        string     `json:"name"`
	Description *string    `json:"description"`
	Category    string     `json:"category"` // L1 材质 code（PR3 提交口径）
	Pattern     string     `json:"pattern"`
	Featured    bool       `json:"featured"`
	Skus        []SkuInput `json:"skus"` // 至少 1 行（PR2 空数组 400）
}

// SkuInput 是 SKU 行请求体。
type SkuInput struct {
	ShapeCode string          `json:"shape_code"`
	SizeLabel string          `json:"size_label"`
	Specs     json.RawMessage `json:"specs"`
	BasePrice string          `json:"base_price"` // > 0（PR1 binding 拒绝 0 与负值）
	Moq       uint32          `json:"moq"`
}

// PresignMediaReq 是预签名请求体（PR5 / §9.2）。
type PresignMediaReq struct {
	Bucket      string `json:"bucket"` // product-media / promotion-media
	ProductID   string `json:"product_id"`
	Kind        string `json:"kind"` // gallery / detail
	ContentType string `json:"content_type"`
}

// PresignMediaResp 是预签名响应。
type PresignMediaResp struct {
	ObjectKey string    `json:"object_key"`
	UploadURL string    `json:"upload_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// SubmitMediaReq 是媒体回流请求体（§9.2）。
type SubmitMediaReq struct {
	ObjectKey string `json:"object_key"`
	Bucket    string `json:"bucket"`
	ProductID string `json:"product_id"`
	Kind      string `json:"kind"`
}

// SubmitMediaResp 按 kind 二选一（§9.2）：gallery / detail。
type SubmitMediaResp struct {
	ObjectKey          string  `json:"object_key"`
	ThumbnailObjectKey *string `json:"thumbnail_object_key,omitempty"`
	ThumbnailURL       *string `json:"thumbnail_url,omitempty"`
	DetailObjectKey    *string `json:"detail_object_key,omitempty"`
	DetailURL          *string `json:"detail_url,omitempty"`
	Usable             bool    `json:"usable"`
}
