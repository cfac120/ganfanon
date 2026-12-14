package store

import (
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

var productTestCols = []string{"id", "category_id", "name", "description", "pattern", "status", "featured", "created_at", "updated_at"}
var skuTestCols = []string{"id", "product_id", "shape_code", "size_label", "specs", "base_price", "moq", "created_at", "updated_at"}
var mediaTestCols = []string{"object_key", "bucket", "product_id", "kind", "presigned_by", "thumbnail_object_key", "detail_object_key", "usable", "judged_at", "cleanup_claimed_at", "created_at"}

// TestCreateProductTx_InsertsProductThenSkus 锁同事务顺序：先 products 后逐行 skus。
func TestCreateProductTx_InsertsProductThenSkus(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	p := model.Product{ID: "p-1", CategoryID: "c-1", Name: "n", Pattern: "pat", Status: model.StatusOnSale, UpdatedAt: time.Now()}
	skus := []model.Sku{{ID: "s-1", ProductID: "p-1", ShapeCode: "plates", SizeLabel: "10.5\"", BasePrice: "5.00", Moq: 100, UpdatedAt: time.Now()}}

	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO products")).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO skus")).WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, s.CreateProductTx(t.Context(), tx, p, skus))
}

// TestUpdateProductTx_FullReplace 锁 PR2 全量覆盖：UPDATE SPU → DELETE 旧 skus → INSERT 新 skus。
func TestUpdateProductTx_FullReplace(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	p := model.Product{ID: "p-1", CategoryID: "c-1", Name: "n", Pattern: "pat", Status: model.StatusOffShelf, UpdatedAt: time.Now()}
	skus := []model.Sku{{ID: "s-2", ProductID: "p-1", ShapeCode: "set", SizeLabel: "16头", BasePrice: "99.00", Moq: 10, UpdatedAt: time.Now()}}

	mock.ExpectExec(regexp.QuoteMeta("UPDATE products SET category_id = ?, name = ?, description = ?, pattern = ?, status = ?, featured = ?, updated_at = ? WHERE id = ?")).
		WithArgs("c-1", "n", nil, "pat", "off_shelf", false, p.UpdatedAt, "p-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM skus WHERE product_id = ?")).WithArgs("p-1").WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO skus")).WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, s.UpdateProductTx(t.Context(), tx, p, skus))
}

// TestDeleteProductTx_Cascade 锁 PR2 级联顺序：skus → media → products。
func TestDeleteProductTx_Cascade(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM skus WHERE product_id = ?")).WithArgs("p-1").WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM media WHERE product_id = ?")).WithArgs("p-1").WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM products WHERE id = ?")).WithArgs("p-1").WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, s.DeleteProductTx(t.Context(), tx, "p-1"))
}

// TestGetProduct_NotFound 锁未命中哨兵。
func TestGetProduct_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE id = ?")).
		WithArgs("p-x").
		WillReturnRows(sqlmock.NewRows(productTestCols))

	_, err := s.GetProduct(t.Context(), "p-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestGetSku_NotFound 锁 SKU 未命中哨兵。
func TestGetSku_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE id = ?")).
		WithArgs("s-x").
		WillReturnRows(sqlmock.NewRows(skuTestCols))

	_, err := s.GetSku(t.Context(), "s-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestListSkusByProduct_Order 锁详情 SKU 矩阵排序确定性。
func TestListSkusByProduct_Order(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE product_id = ? ORDER BY created_at ASC, id ASC")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows(skuTestCols))

	got, err := s.ListSkusByProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestListCategories_Order 锁分类列表按 code 排序。
func TestListCategories_Order(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, code, name_i18n, parent_id FROM categories ORDER BY code ASC")).
		WillReturnRows(sqlmock.NewRows([]string{"id", "code", "name_i18n", "parent_id"}))

	got, err := s.ListCategories(t.Context())
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestGetCategoryByCode_NotFound 锁分类未命中哨兵。
func TestGetCategoryByCode_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, code, name_i18n, parent_id FROM categories WHERE code = ?")).
		WithArgs("nope").
		WillReturnRows(sqlmock.NewRows([]string{"id", "code", "name_i18n", "parent_id"}))

	_, err := s.GetCategoryByCode(t.Context(), "nope")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestGetCoefficients_Scan 锁系数表 DECIMAL → 十进制字符串映射（GC26 禁浮点）。
func TestGetCoefficients_Scan(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT region_id, coefficient FROM region_coefficients")).
		WillReturnRows(sqlmock.NewRows([]string{"region_id", "coefficient"}).AddRow(1, "1.00").AddRow(2, "1.05"))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT quality_standard, coefficient FROM quality_coefficients")).
		WillReturnRows(sqlmock.NewRows([]string{"quality_standard", "coefficient"}).AddRow(1, "1.00"))

	r, err := s.GetRegionCoefficients(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[int8]string{1: "1.00", 2: "1.05"}, r)

	q, err := s.GetQualityCoefficients(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[int8]string{1: "1.00"}, q)
}

// TestGetMediaByObjectKey_NotFound 锁媒体未命中哨兵（回流入口快速返回判据）。
func TestGetMediaByObjectKey_NotFound(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE object_key = ?")).
		WithArgs("k-x").
		WillReturnRows(sqlmock.NewRows(mediaTestCols))

	_, err := s.GetMediaByObjectKey(t.Context(), "k-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestListMediaByProductAll_IncludesUnusable 锁删除/覆盖用全量枚举（含 unusable 行）。
func TestListMediaByProductAll_IncludesUnusable(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id = ?")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows(mediaTestCols))

	got, err := s.ListMediaByProductAll(t.Context(), "p-1")
	require.NoError(t, err)
	require.Empty(t, got)
}
