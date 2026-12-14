package store

import (
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

// 命中路径与错误路径补齐（锁扫描与透传语义）。

func TestInsertMediaTx(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	m := model.Media{ObjectKey: "k-1", Bucket: model.BucketProductMedia, Kind: model.KindGallery, CreatedAt: time.Now()}
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO media")).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, s.InsertMediaTx(t.Context(), tx, m))
}

func TestDeleteMediaTx(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM media WHERE object_key = ?")).WithArgs("k-1").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, s.DeleteMediaTx(t.Context(), tx, "k-1"))
}

func TestGetProduct_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE id = ?")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows(productTestCols).AddRow("p-1", "c-1", "n", "desc", "pat", "on_sale", true, now, now))
	got, err := s.GetProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Equal(t, "p-1", got.ID)
	require.Equal(t, "pat", got.Pattern)
	require.Equal(t, model.StatusOnSale, got.Status)
	require.True(t, got.Featured)
}

func TestGetProduct_QueryError(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE id = ?")).
		WillReturnError(errors.New("db down"))
	_, err := s.GetProduct(t.Context(), "p-1")
	require.ErrorContains(t, err, "db down")
}

func TestGetSku_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE id = ?")).
		WithArgs("s-1").
		WillReturnRows(sqlmock.NewRows(skuTestCols).AddRow("s-1", "p-1", "plates", "10.5\"", nil, "5.00", 100, now, now))
	got, err := s.GetSku(t.Context(), "s-1")
	require.NoError(t, err)
	require.Equal(t, "s-1", got.ID)
	require.Equal(t, "5.00", got.BasePrice)
	require.Equal(t, uint32(100), got.Moq)
}

func TestListSkusByProduct_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, product_id, shape_code, size_label, specs, base_price, moq, created_at, updated_at FROM skus WHERE product_id = ? ORDER BY created_at ASC, id ASC")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows(skuTestCols).AddRow("s-1", "p-1", "set", "16头", nil, "99.00", 10, now, now))
	got, err := s.ListSkusByProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestListCategories_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, code, name_i18n, parent_id FROM categories ORDER BY code ASC")).
		WillReturnRows(sqlmock.NewRows([]string{"id", "code", "name_i18n", "parent_id"}).
			AddRow("c-1", "bone-china", `{"en":"Bone China","zh":"骨瓷"}`, nil))
	got, err := s.ListCategories(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "bone-china", got[0].Code)
}

func TestGetCategoryByCode_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, code, name_i18n, parent_id FROM categories WHERE code = ?")).
		WithArgs("glass").
		WillReturnRows(sqlmock.NewRows([]string{"id", "code", "name_i18n", "parent_id"}).AddRow("c-5", "glass", `{}`, nil))
	got, err := s.GetCategoryByCode(t.Context(), "glass")
	require.NoError(t, err)
	require.Equal(t, "c-5", got.ID)
}

func TestGetMediaByObjectKey_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE object_key = ?")).
		WithArgs("k-1").
		WillReturnRows(sqlmock.NewRows(mediaTestCols).AddRow("k-1", "product-media", "p-1", "gallery", nil, nil, nil, true, &now, nil, now))
	got, err := s.GetMediaByObjectKey(t.Context(), "k-1")
	require.NoError(t, err)
	require.True(t, got.Usable)
}

func TestListMediaByProductAll_Hit(t *testing.T) {
	s, _, mock := newTestStore(t)
	now := time.Now()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id = ?")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows(mediaTestCols).AddRow("k-1", "product-media", "p-1", "gallery", nil, nil, nil, false, nil, nil, now))
	got, err := s.ListMediaByProductAll(t.Context(), "p-1")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.False(t, got[0].Usable)
}

func TestGetProductStats_RangeAndTopN(t *testing.T) {
	s, _, mock := newTestStore(t)
	start, end := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ? AND created_at <= ?")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ? AND created_at <= ? AND status = 'on_sale'")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ? AND created_at <= ? AND status = 'off_shelf'")).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT c.code, COUNT(p.id) FROM products p JOIN categories c ON p.category_id = c.id WHERE p.created_at >= ? AND p.created_at <= ? GROUP BY c.code ORDER BY COUNT(p.id) DESC LIMIT ?")).
		WithArgs(start, end, 3).
		WillReturnRows(sqlmock.NewRows([]string{"code", "COUNT(p.id)"}).AddRow("bone-china", 1))

	stats, err := s.GetProductStats(t.Context(), &start, &end, 3)
	require.NoError(t, err)
	require.Equal(t, int64(1), stats.TotalProducts)
	require.Equal(t, map[string]int64{"bone-china": 1}, stats.CategoryDistribution)
}

// TestGetProductStats_NoRangeStatusPredicates 锁空区间回归：status 计数以 WHERE 开头（防 "FROM products AND" 语法错误）。
func TestGetProductStats_NoRangeStatusPredicates(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE status = 'on_sale'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE status = 'off_shelf'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(0))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT c.code, COUNT(p.id) FROM products p JOIN categories c ON p.category_id = c.id GROUP BY c.code")).
		WillReturnRows(sqlmock.NewRows([]string{"code", "COUNT(p.id)"}))

	stats, err := s.GetProductStats(t.Context(), nil, nil, 0)
	require.NoError(t, err)
	require.Equal(t, int64(1), stats.TotalProducts)
}

// TestUpdateMediaRejectedTx_CAS 锁失败判定行 SQL：usable=0 且 judged_at IS NULL 守卫。
func TestUpdateMediaRejectedTx_CAS(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	q := regexp.QuoteMeta("UPDATE media SET usable = 0, judged_at = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL")

	mock.ExpectExec(q).WithArgs(now, "k-1").WillReturnResult(sqlmock.NewResult(0, 1))
	first, err := s.UpdateMediaRejectedTx(t.Context(), tx, "k-1", now)
	require.NoError(t, err)
	require.True(t, first)

	mock.ExpectExec(q).WithArgs(now, "k-1").WillReturnResult(sqlmock.NewResult(0, 0))
	first, err = s.UpdateMediaRejectedTx(t.Context(), tx, "k-1", now)
	require.NoError(t, err)
	require.False(t, first, "重复回流不再判定（GC29a）")
}
