// Package store 定义产品域持久化接口（GC25：store 纯持久化，业务判据在 service）。
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

// ErrNotFound 未命中哨兵（GetProduct / GetSku / GetMediaByObjectKey 等）。
var ErrNotFound = errors.New("product store: not found")

// ProductQuery 是产品列表查询条件（组件②定义，PR8 谓词 + PR22 sort/limit）。
type ProductQuery struct {
	Keyword      string // name LIKE ? OR description LIKE ?（参数化；限长 100 由 handler binding 承担）
	CategoryCode string // 仅 L1 材质 code → category_id = (SELECT id FROM categories WHERE code=?)
	Page         int    // GC23 分页
	PageSize     int
	Sort         string // 仅 "newest"；均按 featured DESC, created_at DESC（PR22 人工置顶）
	Limit        int    // PR22 首页 limit ≤20（等价 page_size=N&page=1，与分页同传时以分页为准）
}

// ProductStats 是 GetProductStats 的聚合结果（PR9 响应字段清单）。
type ProductStats struct {
	TotalProducts        int64
	OnSaleProducts       int64
	OffShelfProducts     int64
	CategoryDistribution map[string]int64 // key = L1 材质 code
}

// Store 是产品域持久化接口（单库单服务聚合接口，ST10 ① 不拆大接口）。
type Store interface {
	// 产品
	CreateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error
	UpdateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error    // skus[] 全量覆盖（PR2）
	DeleteProductTx(ctx context.Context, tx *sql.Tx, productID string) error                     // 级联删 skus+media 行（PR2）
	GetProduct(ctx context.Context, productID string) (*model.Product, error)                    // 未命中 → ErrNotFound
	GetProductsByIDs(ctx context.Context, productIDs []string) (map[string]model.Product, error) // 批量反查，未命中由 service 判定
	ListProducts(ctx context.Context, q ProductQuery) ([]model.Product, int64, error)
	ListAdminProducts(ctx context.Context, q ProductQuery) ([]model.Product, int64, error) // 全状态
	GetSku(ctx context.Context, skuID string) (*model.Sku, error)
	GetSkusByIDs(ctx context.Context, skuIDs []string) (map[string]model.Sku, error)
	ListSkusByProduct(ctx context.Context, productID string) ([]model.Sku, error)
	ListSkusByProducts(ctx context.Context, productIDs []string) (map[string][]model.Sku, error)
	// 分类与系数
	ListCategories(ctx context.Context) ([]model.Category, error)
	GetCategoryByCode(ctx context.Context, code string) (*model.Category, error)
	GetRegionCoefficients(ctx context.Context) (map[int8]string, error)
	GetQualityCoefficients(ctx context.Context) (map[int8]string, error)
	// 媒体
	InsertMediaTx(ctx context.Context, tx *sql.Tx, m model.Media) error
	GetMediaByObjectKey(ctx context.Context, objectKey string) (*model.Media, error)                                 // 回流入口的无锁读（仅用于 judged_at 已非空的快速返回）
	GetDetailMediaForUpdateTx(ctx context.Context, tx *sql.Tx, productID, newObjectKey string) (*model.Media, error) // 锁旧 detail 行（排除本次新登记键），无则 nil
	DeleteMediaTx(ctx context.Context, tx *sql.Tx, objectKey string) error                                           // 覆盖/清理时删除单行
	LockProductTx(ctx context.Context, tx *sql.Tx, productID string) error                                           // SELECT ... FOR UPDATE 锁 SPU 行（PR7 detail 覆盖前置）
	ListMediaByProductAll(ctx context.Context, productID string) ([]model.Media, error)                              // 删除/覆盖用全量枚举（含 unusable）
	ListUsableMediaByProduct(ctx context.Context, productID string) ([]model.Media, error)                           // usable=1 ORDER BY judged_at ASC
	ListUsableMediaByProducts(ctx context.Context, productIDs []string) (map[string][]model.Media, error)            // 列表批量取图
	ListPromotionCards(ctx context.Context, limit int) ([]model.Media, error)                                        // usable=1 AND bucket='promotion-media' AND kind='gallery' ORDER BY judged_at DESC
	UpdateMediaJudgedTx(ctx context.Context, tx *sql.Tx, m model.Media, now time.Time) (bool, error)                 // CAS judged_at IS NULL AND cleanup_claimed_at IS NULL → affected>0 = 首次判定；成功路径置 usable=1 + 派生键（PR1 / GC29a）
	UpdateMediaRejectedTx(ctx context.Context, tx *sql.Tx, objectKey string, now time.Time) (bool, error)            // CAS 同款；失败路径置 usable=0 失败判定行（GC29a / GC39：不得进入展示）
	ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.Media, error)                               // 24h 未回流清理候选（PR5 任务 C / §9.2）；与 ClaimMediaCleanupTx 同谓词
	ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, objectKey string) (bool, error)                            // 清理 CAS 认领（usable=0 + 未判定 + 超 24h + 认领超 5min 可重认）；认领后禁止回流
	ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, objectKey string) error                               // 对象删除失败时清空本次认领待下轮重试
	// 统计（PR9）
	GetProductStats(ctx context.Context, start, end *time.Time, topN int) (ProductStats, error)
}

// NewMySQLStore 创建 MySQL 实现（*sql.DB 由组件⑨ 注入）。
func NewMySQLStore(db *sql.DB) Store {
	return &mysqlStore{db: db}
}
