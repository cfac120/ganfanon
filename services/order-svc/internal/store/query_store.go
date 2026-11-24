package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
)

// supplierVisibility 供应商可见口径（OR11）：当前 supplier_id 匹配且状态已达
// SUPPLIER_SELECTED 及之后，或 supplier_selected_at 非空（曾选定后取消仍可见——
// 供应商曾收 #10 / #30，不得因取消而从其列表消失，含 EV2 取消后补写历史的情形）。
const supplierVisibility = `(supplier_id = ? AND (status IN ('SUPPLIER_SELECTED','IN_PRODUCTION','QC_PASSED','SHIPPED','COMPLETED') OR supplier_selected_at IS NOT NULL))`

// ListOrders OR11 列表：归属过滤恒在参数之上（参数只能收窄不能放宽），
// 稳定排序 created_at DESC, id ASC，分页 GC23（db.Paginate 默认 20 / 上限 100）。
func (s *mysqlStore) ListOrders(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error) {
	limit, offset, err := db.Paginate(f.Page, f.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list orders: %w", err)
	}
	var conds []string
	var args []any
	switch f.Actor.Role {
	case jwtx.RoleCustomer:
		conds = append(conds, `customer_id = ?`)
		args = append(args, f.Actor.UserID)
	case jwtx.RoleSales:
		conds = append(conds, `sales_id = ?`)
		args = append(args, f.Actor.UserID)
	case jwtx.RoleInspector:
		conds = append(conds, `inspector_id = ?`)
		args = append(args, f.Actor.UserID)
	case jwtx.RoleSupplier:
		conds = append(conds, supplierVisibility)
		args = append(args, f.Actor.UserID)
	case jwtx.RoleAdmin, jwtx.RoleSeniorAdmin:
		// 全量，无归属子句。
	default:
		return nil, 0, fmt.Errorf("store: list orders: unknown role %q", f.Actor.Role)
	}
	if len(f.Statuses) > 0 {
		vals := make([]any, len(f.Statuses))
		for i, st := range f.Statuses {
			vals[i] = st
		}
		clause, inArgs, err := db.InClause("status", vals)
		if err != nil {
			return nil, 0, fmt.Errorf("store: list orders status: %w", err)
		}
		conds = append(conds, clause)
		args = append(args, inArgs...)
	}
	if f.CreatedFrom != nil {
		conds = append(conds, `created_at >= ?`)
		args = append(args, *f.CreatedFrom)
	}
	if f.CreatedTo != nil {
		conds = append(conds, `created_at <= ?`)
		args = append(args, *f.CreatedTo)
	}
	if f.CustomerID != "" {
		conds = append(conds, `customer_id = ?`)
		args = append(args, f.CustomerID)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}

	queryArgs := make([]any, 0, len(args)+2)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, limit, offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+orderColumns+` FROM orders`+where+` ORDER BY created_at DESC, id ASC LIMIT ? OFFSET ?`,
		queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list orders: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*orderRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, 0, fmt.Errorf("store: list orders scan: %w", err)
	}
	items := make([]model.Order, 0, len(list))
	for _, r := range list {
		items = append(items, r.toModel())
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM orders`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: list orders count: %w", err)
	}
	return items, total, nil
}

// statsWhere 统计筛选（OR10：sales 范围 + orders.created_at 含边界；空 = 全量）。
// 六查询统一别名 o，维度查询 JOIN order_items 行原价口径。
func statsWhere(f model.StatsFilter) (string, []any) {
	var conds []string
	var args []any
	if f.SalesID != nil {
		conds = append(conds, `o.sales_id = ?`)
		args = append(args, *f.SalesID)
	}
	if f.CreatedFrom != nil {
		conds = append(conds, `o.created_at >= ?`)
		args = append(args, *f.CreatedFrom)
	}
	if f.CreatedTo != nil {
		conds = append(conds, `o.created_at <= ?`)
		args = append(args, *f.CreatedTo)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// AggregateOrderStats OR10 Dashboard 聚合（仅查本库、零跨服务调用）：
// total_revenue = Σ orders.total_amount（已扣券）；四维度金额 = 行原价
// Σ original_price×qty（不含券分摊，两者不要求相等、禁止互相校验）；
// by_category COUNT(DISTINCT order_id)；by_supplier 排除 NULL；
// 四维度截断前按 order_count DESC + 身份键 ASC 稳定排序（top_n 截断在 service）；
// StatusCounts 返回内部十态计数，外部六态映射与固定补零在 service。
func (s *mysqlStore) AggregateOrderStats(ctx context.Context, f model.StatsFilter) (model.OrderStats, error) {
	where, args := statsWhere(f)
	var out model.OrderStats

	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) AS cnt, COALESCE(SUM(o.total_amount), 0) AS total_revenue FROM orders o`+where, args...).
		Scan(&out.TotalOrders, &out.TotalRevenue); err != nil {
		return out, fmt.Errorf("store: stats total: %w", err)
	}

	statusRows, err := s.db.QueryContext(ctx, `SELECT o.status, COUNT(*) AS cnt FROM orders o`+where+` GROUP BY o.status`, args...)
	if err != nil {
		return out, fmt.Errorf("store: stats status: %w", err)
	}
	defer func() { _ = statusRows.Close() }()
	var statusList []*statusCountRow
	if err := db.ScanRows(statusRows, &statusList); err != nil {
		return out, fmt.Errorf("store: stats status scan: %w", err)
	}
	out.StatusCounts = make(map[model.Status]int64, len(statusList))
	for _, r := range statusList {
		out.StatusCounts[model.Status(r.Status)] = r.Cnt
	}

	byRegion, err := s.statsByRegion(ctx, where, args)
	if err != nil {
		return out, err
	}
	out.ByRegion = byRegion
	bySales, err := s.statsBySales(ctx, where, args)
	if err != nil {
		return out, err
	}
	out.BySales = bySales
	bySupplier, err := s.statsBySupplier(ctx, where, args)
	if err != nil {
		return out, err
	}
	out.BySupplier = bySupplier
	byCategory, err := s.statsByCategory(ctx, where, args)
	if err != nil {
		return out, err
	}
	out.ByCategory = byCategory
	return out, nil
}

// statsJoinFrom / statsAmountExpr 四维度聚合共用的 FROM 与金额表达式（行原价口径）。
const statsJoinFrom = ` FROM orders o JOIN order_items oi ON oi.order_id = o.id`
const statsAmountExpr = `COALESCE(SUM(oi.original_price * oi.qty), 0) AS total_amount`

// statsByRegion by_region 维度聚合（order_count DESC, region_id ASC）。
func (s *mysqlStore) statsByRegion(ctx context.Context, where string, args []any) ([]model.RegionStat, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT o.region_id, COUNT(DISTINCT o.id) AS order_count, `+statsAmountExpr+statsJoinFrom+where+` GROUP BY o.region_id ORDER BY order_count DESC, o.region_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: stats region: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*regionStatRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: stats region scan: %w", err)
	}
	var items []model.RegionStat
	for _, r := range list {
		items = append(items, model.RegionStat{RegionID: r.RegionID, OrderCount: r.OrderCount, TotalAmount: r.TotalAmount})
	}
	return items, nil
}

// statsBySales by_sales 维度聚合（order_count DESC, sales_id ASC）。
func (s *mysqlStore) statsBySales(ctx context.Context, where string, args []any) ([]model.SalesStat, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT o.sales_id, MAX(o.sales_name) AS sales_name, COUNT(DISTINCT o.id) AS order_count, `+statsAmountExpr+statsJoinFrom+where+` GROUP BY o.sales_id ORDER BY order_count DESC, o.sales_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: stats sales: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*salesStatRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: stats sales scan: %w", err)
	}
	var items []model.SalesStat
	for _, r := range list {
		// NULL 组（无绑定销售）以空串承接，不得让整条聚合扫描崩溃（GR100）。
		sid := ""
		if r.SalesID != nil {
			sid = *r.SalesID
		}
		items = append(items, model.SalesStat{SalesID: sid, SalesName: r.SalesName, OrderCount: r.OrderCount, TotalAmount: r.TotalAmount})
	}
	return items, nil
}

// statsBySupplier by_supplier 维度聚合（排除 supplier_id 为 NULL；order_count DESC, supplier_id ASC）。
func (s *mysqlStore) statsBySupplier(ctx context.Context, where string, args []any) ([]model.SupplierStat, error) {
	supplierWhere := where + ` AND o.supplier_id IS NOT NULL`
	if where == "" {
		supplierWhere = ` WHERE o.supplier_id IS NOT NULL`
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT o.supplier_id, COUNT(DISTINCT o.id) AS order_count, `+statsAmountExpr+statsJoinFrom+supplierWhere+` GROUP BY o.supplier_id ORDER BY order_count DESC, o.supplier_id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: stats supplier: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*supplierStatRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: stats supplier scan: %w", err)
	}
	var items []model.SupplierStat
	for _, r := range list {
		items = append(items, model.SupplierStat{SupplierID: r.SupplierID, OrderCount: r.OrderCount, TotalAmount: r.TotalAmount})
	}
	return items, nil
}

// statsByCategory by_category 维度聚合（COUNT(DISTINCT order_id)；order_count DESC, category ASC）。
func (s *mysqlStore) statsByCategory(ctx context.Context, where string, args []any) ([]model.CategoryStat, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT oi.category, COUNT(DISTINCT o.id) AS order_count, `+statsAmountExpr+statsJoinFrom+where+` GROUP BY oi.category ORDER BY order_count DESC, oi.category ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: stats category: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []*categoryStatRow
	if err := db.ScanRows(rows, &list); err != nil {
		return nil, fmt.Errorf("store: stats category scan: %w", err)
	}
	var items []model.CategoryStat
	for _, r := range list {
		items = append(items, model.CategoryStat{Category: r.Category, OrderCount: r.OrderCount, TotalAmount: r.TotalAmount})
	}
	return items, nil
}
