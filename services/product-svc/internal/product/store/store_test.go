package store

import (
	"database/sql"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/cfac120/ganfanon/services/product-svc/internal/product/model"
)

func newTestStore(t *testing.T) (Store, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return NewMySQLStore(sqlDB), sqlDB, mock
}

func mustBegin(t *testing.T, mock sqlmock.Sqlmock, sqlDB *sql.DB) *sql.Tx {
	t.Helper()
	mock.ExpectBegin()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

// TestUpdateMediaJudgedTx_CAS 锁「首次判定 CAS」语义（PR1 / GC29a）：WithArgs 必须含
// judged_at IS NULL 守卫，affected=1 为首次、affected=0 为重复回流已判定。
func TestUpdateMediaJudgedTx_CAS(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	now := time.Now()
	th := "card.webp"
	dt := "detail.webp"
	m := model.Media{ObjectKey: "k-1", ThumbnailObjectKey: &th, DetailObjectKey: &dt}
	q := regexp.QuoteMeta("UPDATE media SET usable = 1, judged_at = ?, thumbnail_object_key = ?, detail_object_key = ? WHERE object_key = ? AND judged_at IS NULL AND cleanup_claimed_at IS NULL")

	mock.ExpectExec(q).
		WithArgs(now, "card.webp", "detail.webp", "k-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	first, err := s.UpdateMediaJudgedTx(t.Context(), tx, m, now)
	require.NoError(t, err)
	require.True(t, first)

	mock.ExpectExec(q).
		WithArgs(now, "card.webp", "detail.webp", "k-1").
		WillReturnResult(sqlmock.NewResult(0, 0))
	first, err = s.UpdateMediaJudgedTx(t.Context(), tx, m, now)
	require.NoError(t, err)
	require.False(t, first)
}

// TestListProducts_Predicate 锁浏览侧谓词：status='on_sale' + 默认排序 + 分页 LIMIT/OFFSET。
func TestListProducts_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	q := ProductQuery{Page: 2, PageSize: 10}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE status = 'on_sale'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(25))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE status = 'on_sale' ORDER BY featured DESC, created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(10, 10).
		WillReturnRows(sqlmock.NewRows([]string{"id", "category_id", "name", "description", "pattern", "status", "featured", "created_at", "updated_at"}))

	got, total, err := s.ListProducts(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, int64(25), total)
	require.Empty(t, got)
}

// TestListProducts_KeywordAndCategory 锁 PR8 谓词参数化拼接：keyword LIKE 双列 + 分类子查询。
func TestListProducts_KeywordAndCategory(t *testing.T) {
	s, _, mock := newTestStore(t)
	q := ProductQuery{Keyword: "牡丹", CategoryCode: "bone-china", Page: 1, PageSize: 20}

	where := "WHERE status = 'on_sale' AND (name LIKE ? OR description LIKE ?) AND category_id = (SELECT id FROM categories WHERE code = ?)"
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products "+where)).
		WithArgs("%牡丹%", "%牡丹%", "bone-china").
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(1))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products "+where+" ORDER BY featured DESC, created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs("%牡丹%", "%牡丹%", "bone-china", 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, total, err := s.ListProducts(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
}

// TestListProducts_SortNewest 锁 PR22 sort=newest 排序切换（首页取前 N 条在售）。
func TestListProducts_SortNewest(t *testing.T) {
	s, _, mock := newTestStore(t)
	q := ProductQuery{Sort: "newest", Limit: 6}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE status = 'on_sale'")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(9))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products WHERE status = 'on_sale' ORDER BY featured DESC, created_at DESC, id DESC LIMIT ?")).
		WithArgs(6).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	got, total, err := s.ListProducts(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, int64(9), total)
	require.Empty(t, got)
}

// TestListAdminProducts_AllStatuses 锁管理端读全状态（无 on_sale 谓词，PR9 在售约束不适用）。
func TestListAdminProducts_AllStatuses(t *testing.T) {
	s, _, mock := newTestStore(t)
	q := ProductQuery{Page: 1, PageSize: 20}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products")).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(3))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, category_id, name, description, pattern, status, featured, created_at, updated_at FROM products ORDER BY featured DESC, created_at DESC, id DESC LIMIT ? OFFSET ?")).
		WithArgs(20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	_, total, err := s.ListAdminProducts(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, int64(3), total)
}

// TestListPromotionCards_Predicate 锁 PR22 宣传位谓词：usable + bucket + kind + judged_at 倒序 + limit。
func TestListPromotionCards_Predicate(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE bucket = 'promotion-media' AND kind = 'gallery' AND usable = 1 ORDER BY judged_at DESC LIMIT ?")).
		WithArgs(5).
		WillReturnRows(sqlmock.NewRows([]string{"object_key", "bucket", "product_id", "kind", "presigned_by", "thumbnail_object_key", "detail_object_key", "usable", "judged_at", "cleanup_claimed_at", "created_at"}))

	got, err := s.ListPromotionCards(t.Context(), 5)
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestLockProductTx_ForUpdate 锁 PR7 detail 覆盖前置的 SPU 行锁；未命中 → ErrNotFound。
func TestLockProductTx_ForUpdate(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM products WHERE id = ? FOR UPDATE")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("p-1"))

	require.NoError(t, s.LockProductTx(t.Context(), tx, "p-1"))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM products WHERE id = ? FOR UPDATE")).
		WithArgs("p-x").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	err := s.LockProductTx(t.Context(), tx, "p-x")
	require.ErrorIs(t, err, ErrNotFound)
}

// TestGetDetailMediaForUpdateTx_ExcludesNewKey 锁 detail 覆盖查询：锁旧行且排除本次新登记键；无旧行 → nil,nil。
func TestGetDetailMediaForUpdateTx_ExcludesNewKey(t *testing.T) {
	s, sqlDB, mock := newTestStore(t)
	tx := mustBegin(t, mock, sqlDB)
	cols := []string{"object_key", "bucket", "product_id", "kind", "presigned_by", "thumbnail_object_key", "detail_object_key", "usable", "judged_at", "cleanup_claimed_at", "created_at"}
	q := regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id = ? AND kind = 'detail' AND usable = 1 AND object_key <> ? FOR UPDATE")

	mock.ExpectQuery(q).WithArgs("p-1", "k-new").
		WillReturnRows(sqlmock.NewRows(cols).AddRow("k-old", "product-media", "p-1", "detail", nil, nil, "d.webp", true, time.Now(), nil, time.Now()))
	got, err := s.GetDetailMediaForUpdateTx(t.Context(), tx, "p-1", "k-new")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "k-old", got.ObjectKey)

	mock.ExpectQuery(q).WithArgs("p-1", "k-new").
		WillReturnRows(sqlmock.NewRows(cols))
	got, err = s.GetDetailMediaForUpdateTx(t.Context(), tx, "p-1", "k-new")
	require.NoError(t, err)
	require.Nil(t, got)
}

// TestListUsableMediaByProduct_Order 锁 §9.2 唯一登记规则：usable=1 按 judged_at 升序（首张即列表卡图）。
func TestListUsableMediaByProduct_Order(t *testing.T) {
	s, _, mock := newTestStore(t)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT object_key, bucket, product_id, kind, presigned_by, thumbnail_object_key, detail_object_key, usable, judged_at, cleanup_claimed_at, created_at FROM media WHERE product_id = ? AND usable = 1 ORDER BY judged_at ASC")).
		WithArgs("p-1").
		WillReturnRows(sqlmock.NewRows([]string{"object_key"}))

	got, err := s.ListUsableMediaByProduct(t.Context(), "p-1")
	require.NoError(t, err)
	require.Empty(t, got)
}

// TestGetProductStats_Query 锁 PR9 统计聚合：三个计数 + 按材质分布（topN=0 不截断）。
func TestGetProductStats_Query(t *testing.T) {
	s, _, mock := newTestStore(t)
	start := time.Now().Add(-time.Hour)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ?")).
		WithArgs(start).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(10))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ? AND status = 'on_sale'")).
		WithArgs(start).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(7))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM products WHERE created_at >= ? AND status = 'off_shelf'")).
		WithArgs(start).
		WillReturnRows(sqlmock.NewRows([]string{"COUNT(*)"}).AddRow(2))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT c.code, COUNT(p.id) FROM products p JOIN categories c ON p.category_id = c.id WHERE p.created_at >= ? GROUP BY c.code")).
		WithArgs(start).
		WillReturnRows(sqlmock.NewRows([]string{"code", "COUNT(p.id)"}).AddRow("bone-china", 7).AddRow("glass", 3))

	stats, err := s.GetProductStats(t.Context(), &start, nil, 0)
	require.NoError(t, err)
	require.Equal(t, int64(10), stats.TotalProducts)
	require.Equal(t, int64(7), stats.OnSaleProducts)
	require.Equal(t, int64(2), stats.OffShelfProducts)
	require.Equal(t, map[string]int64{"bone-china": 7, "glass": 3}, stats.CategoryDistribution)
}
