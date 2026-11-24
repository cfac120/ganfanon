package store

import (
	"context"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var queryTS = time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)

// orderRowValues orders 32 列行值（与 orderColumns 顺序一致；NULL 列置 nil）。
func orderRowValues() []driver.Value {
	return []driver.Value{
		"o1", "ORD-20261120-1", "PENDING", 1, 0, "c", "s", "a", "k",
		nil, nil, nil, "u1", 1, "USD", "100.00", nil, "0.00",
		"s1", nil, nil, nil, queryTS,
		nil, nil, nil, nil, nil, nil, nil, nil, nil,
	}
}

func orderRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"id", "order_no", "status", "quality_standard", "version", "customer_name", "sales_name",
		"delivery_address", "idempotency_key", "prepared_at", "contract_signed_at", "cancel_requested_at",
		"customer_id", "region_id", "currency_code", "total_amount", "coupon_id", "coupon_amount",
		"sales_id", "supplier_id", "inspector_id", "supplier_lead_days", "created_at",
		"confirmed_at", "sourcing_at", "sourcing_review_at", "supplier_selected_at", "production_at",
		"qc_passed_at", "shipped_at", "completed_at", "cancelled_at",
	}).AddRow(orderRowValues()...)
}

const listOrderSuffix = ` ORDER BY created_at DESC, id ASC LIMIT ? OFFSET ?`

// expectList 列表双查询期望（行查询 + COUNT 镜像同一 WHERE）。
func expectList(mock sqlmock.Sqlmock, where string, rowArgs, countArgs []driver.Value, limit, offset int, total int64) {
	args := append(append([]driver.Value{}, rowArgs...), limit, offset)
	mock.ExpectQuery(anchored(`SELECT ` + orderColumns + ` FROM orders` + where + listOrderSuffix)).
		WithArgs(args...).WillReturnRows(orderRows())
	mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM orders` + where)).
		WithArgs(countArgs...).WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(total))
}

// TestStore_ListOrdersOwnership — OR11 归属过滤恒在参数之上：C 本人 / S sales_id /
// I inspector_id / SUP supplier_id（状态已达 SUPPLIER_SELECTED 或 supplier_selected_at
// 非空——曾选定后取消仍可见）/ A·SA 全量；稳定排序 created_at DESC, id ASC。
func TestStore_ListOrdersOwnership(t *testing.T) {
	supplierWhere := ` WHERE (supplier_id = ? AND (status IN ('SUPPLIER_SELECTED','IN_PRODUCTION','QC_PASSED','SHIPPED','COMPLETED') OR supplier_selected_at IS NOT NULL))`
	cases := []struct {
		name  string
		actor model.Actor
		where string
		args  []driver.Value
	}{
		{"customer 本人", model.Actor{UserID: "u1", Role: "customer"}, ` WHERE customer_id = ?`, []driver.Value{"u1"}},
		{"sales 绑定", model.Actor{UserID: "s1", Role: "sales"}, ` WHERE sales_id = ?`, []driver.Value{"s1"}},
		{"inspector 指派", model.Actor{UserID: "i1", Role: "inspector"}, ` WHERE inspector_id = ?`, []driver.Value{"i1"}},
		{"supplier 中标含取消后可见", model.Actor{UserID: "sup1", Role: "supplier"}, supplierWhere, []driver.Value{"sup1"}},
		{"admin 全量", model.Actor{UserID: "a1", Role: "admin"}, ``, nil},
		{"senior_admin 全量", model.Actor{UserID: "a2", Role: "senior_admin"}, ``, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, mock, _ := newMockStore(t)
			expectList(mock, c.where, c.args, c.args, 20, 0, 1)
			items, total, err := s.ListOrders(context.Background(), model.OrderListFilter{Actor: c.actor})
			require.NoError(t, err)
			require.Len(t, items, 1)
			assert.Equal(t, int64(1), total)
			assert.Equal(t, "o1", items[0].ID)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestStore_ListOrdersParamsNarrow — 参数只能收窄：status 多值 OR / 时间含边界 /
// customer_id 参数与归属 AND 叠加；分页 LIMIT/OFFSET；pageSize>100 报错（GC23）。
func TestStore_ListOrdersParamsNarrow(t *testing.T) {
	from := queryTS.Add(-48 * time.Hour)
	to := queryTS
	t.Run("sales + status 多值 + 时间窗 + customer_id", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		where := ` WHERE sales_id = ? AND status IN (?,?) AND created_at >= ? AND created_at <= ? AND customer_id = ?`
		rowArgs := []driver.Value{"s1", "SOURCING", "SHIPPED", from, to, "c1"}
		expectList(mock, where, rowArgs, rowArgs, 20, 0, 1)
		_, _, err := s.ListOrders(context.Background(), model.OrderListFilter{
			Actor:       model.Actor{UserID: "s1", Role: "sales"},
			Statuses:    []model.Status{model.StatusSourcing, model.StatusShipped},
			CreatedFrom: &from, CreatedTo: &to, CustomerID: "c1",
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("supplier 归属之上 status 收窄", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		where := ` WHERE (supplier_id = ? AND (status IN ('SUPPLIER_SELECTED','IN_PRODUCTION','QC_PASSED','SHIPPED','COMPLETED') OR supplier_selected_at IS NOT NULL)) AND status IN (?)`
		rowArgs := []driver.Value{"sup1", "IN_PRODUCTION"}
		expectList(mock, where, rowArgs, rowArgs, 20, 0, 1)
		_, _, err := s.ListOrders(context.Background(), model.OrderListFilter{
			Actor:    model.Actor{UserID: "sup1", Role: "supplier"},
			Statuses: []model.Status{model.StatusInProduction},
		})
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("page=2 pageSize=10", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		expectList(mock, ``, nil, nil, 10, 10, 30)
		_, total, err := s.ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "a1", Role: "admin"}, Page: 2, PageSize: 10,
		})
		require.NoError(t, err)
		assert.Equal(t, int64(30), total)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("pageSize 超上限报错不发 SQL", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		_, _, err := s.ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "a1", Role: "admin"}, PageSize: 101,
		})
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("空结果返回空列表与 0", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		mock.ExpectQuery(anchored(`SELECT `+orderColumns+` FROM orders WHERE customer_id = ?`+listOrderSuffix)).
			WithArgs("u1", 20, 0).WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(anchored(`SELECT COUNT(*) FROM orders WHERE customer_id = ?`)).
			WithArgs("u1").WillReturnRows(sqlmock.NewRows([]string{"cnt"}).AddRow(0))
		items, total, err := s.ListOrders(context.Background(), model.OrderListFilter{
			Actor: model.Actor{UserID: "u1", Role: "customer"},
		})
		require.NoError(t, err)
		assert.Empty(t, items)
		assert.Equal(t, int64(0), total)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// statsWhere 构造统计查询的 WHERE（scope + 时间含边界；空 = 全量）。
func statsWhereClause(scope string) string {
	if scope == "" {
		return ""
	}
	return " WHERE " + scope
}

// expectStats 六查询期望（total / status / region / sales / supplier / category）。
func expectStats(mock sqlmock.Sqlmock, where string, args []driver.Value, supplierWhere string, supplierArgs []driver.Value, salesRows *sqlmock.Rows) {
	mock.ExpectQuery(anchored(`SELECT COUNT(*) AS cnt, COALESCE(SUM(o.total_amount), 0) AS total_revenue FROM orders o` + where)).
		WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"cnt", "total_revenue"}).AddRow(2, "200.00"))
	mock.ExpectQuery(anchored(`SELECT o.status, COUNT(*) AS cnt FROM orders o` + where + ` GROUP BY o.status`)).
		WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"status", "cnt"}).AddRow("PENDING", 1).AddRow("CANCELLED", 1))
	mock.ExpectQuery(anchored(`SELECT o.region_id, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id` + where + ` GROUP BY o.region_id ORDER BY order_count DESC, o.region_id ASC`)).
		WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"region_id", "order_count", "total_amount"}).AddRow(1, 2, "200.00"))
	mock.ExpectQuery(anchored(`SELECT o.sales_id, MAX(o.sales_name) AS sales_name, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id` + where + ` GROUP BY o.sales_id ORDER BY order_count DESC, o.sales_id ASC`)).
		WithArgs(args...).WillReturnRows(salesRows)
	mock.ExpectQuery(anchored(`SELECT o.supplier_id, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id` + supplierWhere + ` GROUP BY o.supplier_id ORDER BY order_count DESC, o.supplier_id ASC`)).
		WithArgs(supplierArgs...).WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "order_count", "total_amount"}).AddRow("sup1", 1, "100.00"))
	mock.ExpectQuery(anchored(`SELECT oi.category, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id` + where + ` GROUP BY oi.category ORDER BY order_count DESC, oi.category ASC`)).
		WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"category", "order_count", "total_amount"}).AddRow("porcelain", 2, "200.00"))
}

// defaultSalesRows 非 NULL by_sales 行（既有统计用例共用）。
func defaultSalesRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"sales_id", "sales_name", "order_count", "total_amount"}).AddRow("s1", "销售一", 2, "200.00")
}

// TestStore_AggregateOrderStats — OR10：total_revenue=Σ orders.total_amount（已扣券）、
// 维度金额=行原价 Σ original_price×qty（两者不互校）；by_category COUNT(DISTINCT order_id)；
// by_supplier 排除 NULL；sales 范围过滤 + 时间按 orders.created_at 含边界；
// 四维度截断前按 order_count DESC + 身份键 ASC 稳定排序（top_n 截断在 service）。
func TestStore_AggregateOrderStats(t *testing.T) {
	t.Run("全量无筛选", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		expectStats(mock, "", nil, " WHERE o.supplier_id IS NOT NULL", nil, defaultSalesRows())
		stats, err := s.AggregateOrderStats(context.Background(), model.StatsFilter{})
		require.NoError(t, err)
		assert.Equal(t, int64(2), stats.TotalOrders)
		assert.Equal(t, "200.00", stats.TotalRevenue)
		assert.Equal(t, map[model.Status]int64{model.StatusPending: 1, model.StatusCancelled: 1}, stats.StatusCounts)
		require.Len(t, stats.ByRegion, 1)
		assert.Equal(t, 1, stats.ByRegion[0].RegionID)
		require.Len(t, stats.BySales, 1)
		assert.Equal(t, "销售一", stats.BySales[0].SalesName)
		require.Len(t, stats.BySupplier, 1)
		assert.Equal(t, "sup1", stats.BySupplier[0].SupplierID)
		require.Len(t, stats.ByCategory, 1)
		assert.Equal(t, int64(2), stats.ByCategory[0].OrderCount)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("by_sales NULL 组不崩溃（GR100）", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		nullRows := sqlmock.NewRows([]string{"sales_id", "sales_name", "order_count", "total_amount"}).
			AddRow(nil, "销售", 1, "100.00").AddRow("s1", "销售一", 2, "200.00")
		expectStats(mock, "", nil, " WHERE o.supplier_id IS NOT NULL", nil, nullRows)
		stats, err := s.AggregateOrderStats(context.Background(), model.StatsFilter{})
		require.NoError(t, err, "NULL sales_id 不得让整条聚合扫描崩溃")
		require.Len(t, stats.BySales, 2)
		assert.Equal(t, "", stats.BySales[0].SalesID, "NULL 组以空串承接（sqlmock 按 AddRow 序返回）")
		assert.Equal(t, "s1", stats.BySales[1].SalesID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("sales 范围 + 时间窗含边界", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		from := queryTS.Add(-24 * time.Hour)
		to := queryTS
		where := statsWhereClause("o.sales_id = ? AND o.created_at >= ? AND o.created_at <= ?")
		args := []driver.Value{"s1", from, to}
		expectStats(mock, where, args, " WHERE o.sales_id = ? AND o.created_at >= ? AND o.created_at <= ? AND o.supplier_id IS NOT NULL", args, defaultSalesRows())
		salesID := "s1"
		stats, err := s.AggregateOrderStats(context.Background(), model.StatsFilter{
			SalesID: &salesID, CreatedFrom: &from, CreatedTo: &to,
		})
		require.NoError(t, err)
		assert.Equal(t, int64(2), stats.TotalOrders)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("空库零值 COALESCE", func(t *testing.T) {
		s, mock, _ := newMockStore(t)
		mock.ExpectQuery(anchored(`SELECT COUNT(*) AS cnt, COALESCE(SUM(o.total_amount), 0) AS total_revenue FROM orders o`)).
			WillReturnRows(sqlmock.NewRows([]string{"cnt", "total_revenue"}).AddRow(0, "0"))
		mock.ExpectQuery(anchored(`SELECT o.status, COUNT(*) AS cnt FROM orders o GROUP BY o.status`)).
			WillReturnRows(sqlmock.NewRows([]string{"status", "cnt"}))
		mock.ExpectQuery(anchored(`SELECT o.region_id, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id GROUP BY o.region_id ORDER BY order_count DESC, o.region_id ASC`)).
			WillReturnRows(sqlmock.NewRows([]string{"region_id", "order_count", "total_amount"}))
		mock.ExpectQuery(anchored(`SELECT o.sales_id, MAX(o.sales_name) AS sales_name, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id GROUP BY o.sales_id ORDER BY order_count DESC, o.sales_id ASC`)).
			WillReturnRows(sqlmock.NewRows([]string{"sales_id", "sales_name", "order_count", "total_amount"}))
		mock.ExpectQuery(anchored(`SELECT o.supplier_id, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id WHERE o.supplier_id IS NOT NULL GROUP BY o.supplier_id ORDER BY order_count DESC, o.supplier_id ASC`)).
			WillReturnRows(sqlmock.NewRows([]string{"supplier_id", "order_count", "total_amount"}))
		mock.ExpectQuery(anchored(`SELECT oi.category, COUNT(DISTINCT o.id) AS order_count, COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount FROM orders o JOIN order_items oi ON oi.order_id = o.id GROUP BY oi.category ORDER BY order_count DESC, oi.category ASC`)).
			WillReturnRows(sqlmock.NewRows([]string{"category", "order_count", "total_amount"}))
		stats, err := s.AggregateOrderStats(context.Background(), model.StatsFilter{})
		require.NoError(t, err)
		assert.Equal(t, int64(0), stats.TotalOrders)
		assert.Equal(t, "0", stats.TotalRevenue)
		assert.Empty(t, stats.StatusCounts)
		assert.Empty(t, stats.ByRegion)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
