package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
)

// salesCountRow 按销售 COUNT 聚合行（两个 Count*BySales 方法共用）。
type salesCountRow struct {
	SalesID string `db:"sales_id"`
	Cnt     int64  `db:"cnt"`
}

// scanSalesCounts 执行按销售分组的 COUNT 聚合查询并转为 map（label 仅用于错误上下文）。
func (s *mysqlStore) scanSalesCounts(ctx context.Context, label, query string, args ...any) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", label, err)
	}
	defer func() { _ = rows.Close() }()

	var scanned []*salesCountRow
	if err := db.ScanRows(rows, &scanned); err != nil {
		return nil, fmt.Errorf("store: %s: scan: %w", label, err)
	}
	counts := make(map[string]int64, len(scanned))
	for _, r := range scanned {
		counts[r.SalesID] = r.Cnt
	}
	return counts, nil
}

// CountCustomersBySales 按销售分组统计当前绑定的 active 客户数（U8 负载因子）。
func (s *mysqlStore) CountCustomersBySales(ctx context.Context) (map[string]int64, error) {
	return s.scanSalesCounts(ctx, "count customers by sales",
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND status = 'active' AND sales_id IS NOT NULL GROUP BY sales_id")
}

// CountNewCustomersBySalesSince 按销售分组统计 since 之后新绑定的客户数
// （U8 业绩因子，近 90 天；聚合依据 sales_bound_at——绑定时刻，U1 / U3 / U17）。
func (s *mysqlStore) CountNewCustomersBySalesSince(ctx context.Context, since time.Time) (map[string]int64, error) {
	return s.scanSalesCounts(ctx, "count new customers by sales",
		"SELECT sales_id, COUNT(*) AS cnt FROM users WHERE role = 'customer' AND sales_id IS NOT NULL AND sales_bound_at >= ? GROUP BY sales_id",
		since)
}

// CountUnassignedCustomers 无绑定销售客户数（U8 / U14：账号全量计数，
// 仅叠加 role=customer + sales_id IS NULL，不加 status 过滤）。
func (s *mysqlStore) CountUnassignedCustomers(ctx context.Context, start, end *time.Time) (int64, error) {
	query, args := timeFilter("SELECT COUNT(*) FROM users WHERE role = 'customer' AND sales_id IS NULL", true, start, end)
	var n int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx, query, args...), &n); err != nil {
		return 0, fmt.Errorf("store: count unassigned customers: %w", err)
	}
	return n, nil
}

// GetUserStats 聚合 Dashboard 统计（GetUserStats gRPC 数据源，U14）。
// start/end 对应 TimeRange 含下限/含上限，非 nil 时全部维度按
// users.created_at 过滤（nil = 该侧不限）。各维度 status 口径见 U14：
// 仅 active_customers 叠加 status='active'，其余（含 unassigned）为账号全量计数。
func (s *mysqlStore) GetUserStats(ctx context.Context, start, end *time.Time) (*UserStats, error) {
	stats := &UserStats{
		RoleDistribution:   make(map[string]int64),
		RegionDistribution: make(map[int16]int64),
	}

	// 1. 总用户数
	if err := s.scanCount(ctx, "SELECT COUNT(*) FROM users", false, start, end, &stats.TotalUsers); err != nil {
		return nil, err
	}

	// 2. 角色分布
	roleDist, err := s.roleDistribution(ctx, start, end)
	if err != nil {
		return nil, err
	}
	stats.RoleDistribution = roleDist

	// 3. 活跃客户数（role=customer 且 status=active——唯一叠加 status 的维度）
	if err := s.scanCount(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'customer' AND status = 'active'",
		true, start, end, &stats.ActiveCustomers); err != nil {
		return nil, err
	}

	// 4. 供应商总数
	if err := s.scanCount(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'supplier'",
		true, start, end, &stats.TotalSuppliers); err != nil {
		return nil, err
	}

	// 5. 区域分布（customer 角色按 region_id 分组，名称映射由 grpc 层完成）
	regionDist, err := s.regionDistribution(ctx, start, end)
	if err != nil {
		return nil, err
	}
	stats.RegionDistribution = regionDist

	// 6. 无绑定销售客户数（U8 / U14）
	unassigned, err := s.CountUnassignedCustomers(ctx, start, end)
	if err != nil {
		return nil, err
	}
	stats.UnassignedCustomers = unassigned

	return stats, nil
}

// roleDistribution 角色分布聚合（GetUserStats 维度 2）：created_at 区间由 timeFilter 拼接。
func (s *mysqlStore) roleDistribution(ctx context.Context, start, end *time.Time) (map[string]int64, error) {
	query, args := timeFilter("SELECT role, COUNT(*) AS cnt FROM users", false, start, end)
	query += " GROUP BY role"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: %w", err)
	}
	type roleCount struct {
		RoleName string `db:"role"`
		Cnt      int64  `db:"cnt"`
	}
	var counts []*roleCount
	scanErr := db.ScanRows(rows, &counts)
	closeErr := rows.Close()
	if scanErr != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: scan: %w", scanErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("store: get user stats: role distribution: close: %w", closeErr)
	}
	out := make(map[string]int64, len(counts))
	for _, c := range counts {
		out[c.RoleName] = c.Cnt
	}
	return out, nil
}

// regionDistribution 区域分布聚合（GetUserStats 维度 5）：仅 customer 角色；
// 名称映射与脏 region_id 跳过由 grpc 层完成，此处原样返回库中值。
func (s *mysqlStore) regionDistribution(ctx context.Context, start, end *time.Time) (map[int16]int64, error) {
	query, args := timeFilter("SELECT region_id, COUNT(*) AS cnt FROM users WHERE role = 'customer'", true, start, end)
	query += " GROUP BY region_id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: %w", err)
	}
	type regionCount struct {
		RegionID int16 `db:"region_id"`
		Cnt      int64 `db:"cnt"`
	}
	var counts []*regionCount
	scanErr := db.ScanRows(rows, &counts)
	closeErr := rows.Close()
	if scanErr != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: scan: %w", scanErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("store: get user stats: region distribution: close: %w", closeErr)
	}
	out := make(map[int16]int64, len(counts))
	for _, c := range counts {
		out[c.RegionID] = c.Cnt
	}
	return out, nil
}

// scanCount 执行单值 COUNT 查询（含 TimeRange 时间过滤，同 GetUserStats）。
// hasWhere=true 时时间条件用 AND 追加（已有 WHERE），否则用 WHERE。
func (s *mysqlStore) scanCount(ctx context.Context, sqlBase string, hasWhere bool, start, end *time.Time, dest *int64) error {
	query, args := timeFilter(sqlBase, hasWhere, start, end)
	if err := db.ScanValue(s.db.QueryRowContext(ctx, query, args...), dest); err != nil {
		return fmt.Errorf("store: get user stats: count: %w", err)
	}
	return nil
}

// timeFilter 拼接 users.created_at 时间区间过滤片段与参数：
// start/end 均含边界（TimeRange 口径），nil = 该侧不限；
// hasWhere 决定首个条件用 WHERE 还是 AND（GROUP BY 等子句由调用方在返回后追加）。
func timeFilter(base string, hasWhere bool, start, end *time.Time) (string, []any) {
	conds := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if start != nil {
		conds = append(conds, "created_at >= ?")
		args = append(args, *start)
	}
	if end != nil {
		conds = append(conds, "created_at <= ?")
		args = append(args, *end)
	}
	if len(conds) == 0 {
		return base, args
	}
	sep := " WHERE "
	if hasWhere {
		sep = " AND "
	}
	return base + sep + strings.Join(conds, " AND "), args
}
