package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

const (
	productCols  = "id, category_id, name, description, pattern, status, featured, created_at, updated_at"
	skuCols      = "id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at"
	categoryCols = "id, code, name_i18n, parent_id"
	mediaCols    = "object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at"
)

type mysqlStore struct {
	db *sql.DB
}

// --- 产品 ---

func (s *mysqlStore) CreateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error {
	if _, err := db.InsertRow(ctx, tx, "products", &p); err != nil {
		return fmt.Errorf("product store: insert product: %w", err)
	}
	for i := range skus {
		if _, err := db.InsertRow(ctx, tx, "skus", &skus[i]); err != nil {
			return fmt.Errorf("product store: insert sku: %w", err)
		}
	}
	return nil
}

func (s *mysqlStore) UpdateProductTx(ctx context.Context, tx *sql.Tx, p model.Product, skus []model.Sku) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE products SET category_id = ?, name = ?, description = ?, pattern = ?, status = ?, featured = ?, updated_at = ? WHERE id = ?`,
		p.CategoryID, p.Name, p.Description, p.Pattern, p.Status, p.Featured, p.UpdatedAt, p.ID); err != nil {
		return fmt.Errorf("product store: update product: %w", err)
	}
	// skus[] 全量覆盖（PR2）：删旧行 + 插入新行，同事务。
	if _, err := tx.ExecContext(ctx, "DELETE FROM skus WHERE product_id = ?", p.ID); err != nil {
		return fmt.Errorf("product store: delete skus: %w", err)
	}
	for i := range skus {
		if _, err := db.InsertRow(ctx, tx, "skus", &skus[i]); err != nil {
			return fmt.Errorf("product store: insert sku: %w", err)
		}
	}
	return nil
}

func (s *mysqlStore) DeleteProductTx(ctx context.Context, tx *sql.Tx, productID string) error {
	// 级联删行（PR2）：skus + media 行同事务；RustFS 对象由 service 在提交后 best-effort 清理。
	for _, q := range []string{
		"DELETE FROM skus WHERE product_id = ?",
		"DELETE FROM media WHERE product_id = ?",
		"DELETE FROM products WHERE id = ?",
	} {
		if _, err := tx.ExecContext(ctx, q, productID); err != nil {
			return fmt.Errorf("product store: cascade delete: %w", err)
		}
	}
	return nil
}

func (s *mysqlStore) GetProduct(ctx context.Context, productID string) (*model.Product, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+productCols+" FROM products WHERE id = ?", productID)
	if err != nil {
		return nil, fmt.Errorf("product store: get product: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Product
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan product: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) ListProducts(ctx context.Context, q ProductQuery) ([]model.Product, int64, error) {
	return s.listProducts(ctx, q, false)
}

func (s *mysqlStore) ListAdminProducts(ctx context.Context, q ProductQuery) ([]model.Product, int64, error) {
	return s.listProducts(ctx, q, true)
}

func (s *mysqlStore) listProducts(ctx context.Context, q ProductQuery, admin bool) ([]model.Product, int64, error) {
	where, args := productWhere(q, admin)
	// newest 仍叠加 featured 人工置顶（PR22 / CL7），再按创建时间倒序。
	order := " ORDER BY featured DESC, created_at DESC, id DESC"

	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("product store: count products: %w", err)
	}

	// PR22 limit 口径：仅未传分页参数时以 limit 作 page_size（等价 page_size=N&page=1）。
	query := "SELECT " + productCols + " FROM products" + where + order
	if q.Limit > 0 && q.Page <= 0 && q.PageSize <= 0 {
		query += " LIMIT ?"
		args = append(args, q.Limit)
	} else {
		limit, offset, err := db.Paginate(q.Page, q.PageSize)
		if err != nil {
			return nil, 0, err
		}
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("product store: list products: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Product
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, 0, fmt.Errorf("product store: scan products: %w", err)
	}
	return derefAll(out), total, nil
}

// productWhere 拼装 PR8 谓词（参数化）：浏览侧固定 status='on_sale'，keyword 双列 LIKE，
// category_code 经分类子查询换算 category_id（仅 L1）。
func productWhere(q ProductQuery, admin bool) (string, []any) {
	conds := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if !admin {
		conds = append(conds, "status = 'on_sale'")
	}
	if q.Keyword != "" {
		conds = append(conds, "(name LIKE ? OR description LIKE ?)")
		kw := "%" + q.Keyword + "%"
		args = append(args, kw, kw)
	}
	if q.CategoryCode != "" {
		conds = append(conds, "category_id = (SELECT id FROM categories WHERE code = ?)")
		args = append(args, q.CategoryCode)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (s *mysqlStore) GetSku(ctx context.Context, skuID string) (*model.Sku, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+skuCols+" FROM skus WHERE id = ?", skuID)
	if err != nil {
		return nil, fmt.Errorf("product store: get sku: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Sku
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan sku: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) ListSkusByProduct(ctx context.Context, productID string) ([]model.Sku, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+skuCols+" FROM skus WHERE product_id = ? ORDER BY created_at ASC, id ASC", productID)
	if err != nil {
		return nil, fmt.Errorf("product store: list skus: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Sku
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan skus: %w", err)
	}
	return derefAll(out), nil
}

// --- 分类与系数 ---

func (s *mysqlStore) ListCategories(ctx context.Context) ([]model.Category, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+categoryCols+" FROM categories ORDER BY code ASC")
	if err != nil {
		return nil, fmt.Errorf("product store: list categories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Category
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan categories: %w", err)
	}
	return derefAll(out), nil
}

func (s *mysqlStore) GetCategoryByCode(ctx context.Context, code string) (*model.Category, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+categoryCols+" FROM categories WHERE code = ?", code)
	if err != nil {
		return nil, fmt.Errorf("product store: get category: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Category
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan category: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) GetRegionCoefficients(ctx context.Context) (map[int8]string, error) {
	return s.coefficientMap(ctx, "region_coefficients", "region_id", "coefficient")
}

func (s *mysqlStore) GetQualityCoefficients(ctx context.Context) (map[int8]string, error) {
	return s.coefficientMap(ctx, "quality_coefficients", "quality_standard", "coefficient")
}

// coefficientMap 通用读取系数表（表名 / 列名均为本包常量，非外部输入）。
// coefficient 为 DECIMAL → 驱动返回 []byte → 扫入 string 保持十进制原文（GC26）。
func (s *mysqlStore) coefficientMap(ctx context.Context, table, idCol, valCol string) (map[int8]string, error) {
	rows, err := s.db.QueryContext(ctx,
		fmt.Sprintf("SELECT %s, %s FROM %s", idCol, valCol, table))
	if err != nil {
		return nil, fmt.Errorf("product store: list %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int8]string)
	for rows.Next() {
		var id int8
		var val string
		if err := rows.Scan(&id, &val); err != nil {
			return nil, fmt.Errorf("product store: scan %s: %w", table, err)
		}
		out[id] = val
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("product store: iterate %s: %w", table, err)
	}
	return out, nil
}

// --- 媒体 ---

func (s *mysqlStore) InsertMediaTx(ctx context.Context, tx *sql.Tx, m model.Media) error {
	if _, err := db.InsertRow(ctx, tx, "media", &m); err != nil {
		return fmt.Errorf("product store: insert media: %w", err)
	}
	return nil
}

func (s *mysqlStore) GetMediaByObjectKey(ctx context.Context, objectKey string) (*model.Media, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+mediaCols+" FROM media WHERE object_key = ?", objectKey)
	if err != nil {
		return nil, fmt.Errorf("product store: get media: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan media: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out[0], nil
}

func (s *mysqlStore) GetDetailMediaForUpdateTx(ctx context.Context, tx *sql.Tx, productID, newObjectKey string) (*model.Media, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT "+mediaCols+" FROM media WHERE product_id = ? AND kind = 'detail' AND usable = 1 AND object_key <> ? FOR UPDATE",
		productID, newObjectKey)
	if err != nil {
		return nil, fmt.Errorf("product store: get detail media for update: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan detail media: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out[0], nil
}

func (s *mysqlStore) DeleteMediaTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM media WHERE object_key = ?", objectKey); err != nil {
		return fmt.Errorf("product store: delete media: %w", err)
	}
	return nil
}

func (s *mysqlStore) LockProductTx(ctx context.Context, tx *sql.Tx, productID string) error {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT id FROM products WHERE id = ? FOR UPDATE", productID).Scan(&id)
	if err == sql.ErrNoRows {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("product store: lock product: %w", err)
	}
	return nil
}

func (s *mysqlStore) ListMediaByProductAll(ctx context.Context, productID string) ([]model.Media, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+mediaCols+" FROM media WHERE product_id = ?", productID)
	if err != nil {
		return nil, fmt.Errorf("product store: list media all: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan media all: %w", err)
	}
	return derefAll(out), nil
}

func (s *mysqlStore) ListUsableMediaByProduct(ctx context.Context, productID string) ([]model.Media, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+mediaCols+" FROM media WHERE product_id = ? AND usable = 1 ORDER BY judged_at ASC", productID)
	if err != nil {
		return nil, fmt.Errorf("product store: list usable media: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan usable media: %w", err)
	}
	return derefAll(out), nil
}

func (s *mysqlStore) ListPromotionCards(ctx context.Context, limit int) ([]model.Media, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+mediaCols+" FROM media WHERE bucket = 'promotion-media' AND kind = 'gallery' AND usable = 1 ORDER BY judged_at DESC LIMIT ?",
		limit)
	if err != nil {
		return nil, fmt.Errorf("product store: list promotion cards: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan promotion cards: %w", err)
	}
	return derefAll(out), nil
}

// UpdateMediaRejectedTx 失败判定行 CAS：usable=0 + judged_at=now（只写判定时刻，不写派生键）。
// 与 UpdateMediaJudgedTx 同款 judged_at IS NULL 守卫——重复回流不再判定（GC29a 幂等）；
// **cleanup_claimed_at IS NULL 守卫**：已被 24h 未回流清理认领的行禁止回流（§9.2 该行）。
func (s *mysqlStore) UpdateMediaRejectedTx(ctx context.Context, tx *sql.Tx, objectKey string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE media SET usable = 0, judged_at = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL",
		now, objectKey)
	if err != nil {
		return false, fmt.Errorf("product store: update media rejected: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("product store: update media rejected rows: %w", err)
	}
	return n > 0, nil
}

func (s *mysqlStore) UpdateMediaJudgedTx(ctx context.Context, tx *sql.Tx, m model.Media, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE media SET usable = 1, judged_at = ?, thumbnail_object_key = ?, detail_object_key = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL",
		now, m.ThumbnailObjectKey, m.DetailObjectKey, m.ObjectKey)
	if err != nil {
		return false, fmt.Errorf("product store: update media judged: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("product store: update media judged rows: %w", err)
	}
	return n > 0, nil
}

// ListMediaCleanupCandidates 24h 未回流清理候选（PR5 任务 C / §9.2 该行）：
// usable=0 且从未判定且登记超 24h；崩溃认领超 5min 可重认——与 ClaimMediaCleanupTx 同谓词。
// 已判定行（judged_at 非空，含失败判定 usable=0）保留不清理，供 GC29a 重复回流幂等与审计追溯。
func (s *mysqlStore) ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.Media, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+mediaCols+" FROM media WHERE usable = 0 AND judged_at IS NULL"+
			" AND created_at < NOW(3) - INTERVAL 24 HOUR"+
			" AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)"+
			" ORDER BY created_at ASC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("product store: media cleanup candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*model.Media
	if err := db.ScanRows(rows, &out); err != nil {
		return nil, fmt.Errorf("product store: scan media cleanup candidates: %w", err)
	}
	return derefAll(out), nil
}

// ClaimMediaCleanupTx 24h 未回流清理的 CAS 认领（PR5 任务 C / §9.2 该行）：
// usable=0 且从未判定且登记超 24h；崩溃认领超 5min 可被下轮重认（避免多副本重复删除）。
// 认领后回流必须拒绝（UpdateMediaJudgedTx / UpdateMediaRejectedTx 的 cleanup_claimed_at IS NULL 守卫）。
func (s *mysqlStore) ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, objectKey string) (bool, error) {
	res, err := tx.ExecContext(ctx,
		"UPDATE media SET cleanup_claimed_at = NOW(3) WHERE object_key = ? AND usable = 0 AND judged_at IS NULL"+
			" AND created_at < NOW(3) - INTERVAL 24 HOUR"+
			" AND (cleanup_claimed_at IS NULL OR cleanup_claimed_at < NOW(3) - INTERVAL 5 MINUTE)",
		objectKey)
	if err != nil {
		return false, fmt.Errorf("product store: claim media cleanup: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("product store: claim media cleanup rows: %w", err)
	}
	return n > 0, nil
}

// ClearMediaCleanupClaimTx 对象删除失败时保留登记行并清空本次认领（待下轮重试）。
func (s *mysqlStore) ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, objectKey string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE media SET cleanup_claimed_at = NULL WHERE object_key = ?", objectKey); err != nil {
		return fmt.Errorf("product store: clear media cleanup claim: %w", err)
	}
	return nil
}

// --- 统计（PR9） ---

func (s *mysqlStore) GetProductStats(ctx context.Context, start, end *time.Time, topN int) (ProductStats, error) {
	var stats ProductStats
	where, args := statsRangeWhere(start, end, "")

	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products"+where, args...).Scan(&stats.TotalProducts); err != nil {
		return stats, fmt.Errorf("product store: count total: %w", err)
	}
	// 状态谓词并入 where（空区间时 where 为空串，直接 AND 会产出 "FROM products AND status=..." 语法错误）。
	onSaleWhere, onSaleArgs := appendCond(where, args, "status = 'on_sale'")
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products"+onSaleWhere, onSaleArgs...).Scan(&stats.OnSaleProducts); err != nil {
		return stats, fmt.Errorf("product store: count on sale: %w", err)
	}
	offWhere, offArgs := appendCond(where, args, "status = 'off_shelf'")
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM products"+offWhere, offArgs...).Scan(&stats.OffShelfProducts); err != nil {
		return stats, fmt.Errorf("product store: count off shelf: %w", err)
	}

	// JOIN 查询对时间列加表限定（categories 无 created_at，限定避免列名歧义）。
	distWhere, distArgs := statsRangeWhere(start, end, "p.")
	distQuery := "SELECT c.code, COUNT(p.id) FROM products p JOIN categories c ON p.category_id = c.id" + distWhere + " GROUP BY c.code"
	if topN > 0 {
		distQuery += " ORDER BY COUNT(p.id) DESC LIMIT ?"
		distArgs = append(distArgs, topN)
	}
	rows, err := s.db.QueryContext(ctx, distQuery, distArgs...)
	if err != nil {
		return stats, fmt.Errorf("product store: category distribution: %w", err)
	}
	defer func() { _ = rows.Close() }()
	stats.CategoryDistribution = make(map[string]int64)
	for rows.Next() {
		var code string
		var n int64
		if err := rows.Scan(&code, &n); err != nil {
			return stats, fmt.Errorf("product store: scan distribution: %w", err)
		}
		stats.CategoryDistribution[code] = n
	}
	if err := rows.Err(); err != nil {
		return stats, fmt.Errorf("product store: iterate distribution: %w", err)
	}
	return stats, nil
}

// appendCond 把条件并入既有 where（既有为空时以 WHERE 开头）。
func appendCond(where string, args []any, cond string) (string, []any) {
	if where == "" {
		return " WHERE " + cond, append([]any{}, args...)
	}
	return where + " AND " + cond, append([]any{}, args...)
}

// statsRangeWhere 按 products.created_at 筛选（PR9 时间口径）；无筛选返回空 where。
// qualifier 供 JOIN 查询加表前缀（如 "p."）。
func statsRangeWhere(start, end *time.Time, qualifier string) (string, []any) {
	var conds []string
	var args []any
	if start != nil {
		conds = append(conds, qualifier+"created_at >= ?")
		args = append(args, *start)
	}
	if end != nil {
		conds = append(conds, qualifier+"created_at <= ?")
		args = append(args, *end)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// derefAll []*T → []T（ScanRows 出指针切片，接口契约要值切片）。
func derefAll[T any](in []*T) []T {
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = *v
	}
	return out
}
