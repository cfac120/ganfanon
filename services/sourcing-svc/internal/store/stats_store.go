package store

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// AggregateDashboardStats ①—③ 聚合（S20）：时间窗只按 sourcing_requests.created_at 过滤
// （有效区间两端均含），报价 / 邀约经 JOIN ON 内嵌同窗条件——不得用 bids / invitations
// 各自时间列过滤。两比率在 store 算好（分母为 0 取 0，禁 NaN / ±Inf）；
// ④ 分布由 ListSupplierDistribution 独立提供（始终当前 active 快照，不受时间窗影响）。
func (s *mysqlStore) AggregateDashboardStats(ctx context.Context, filter model.StatsFilter) (model.DashboardStats, error) {
	var stats model.DashboardStats

	windowConds, windowArgs := createdWindow("sr.created_at", filter.Start, filter.End)
	statusQuery := `SELECT COALESCE(SUM(sr.status IN ('OPEN','UNDER_REVIEW')), 0) AS active, ` +
		`COALESCE(SUM(sr.status = 'UNDER_REVIEW'), 0) AS awaiting, ` +
		`COALESCE(SUM(sr.status IN ('SUPPLIER_SELECTED','CANCELLED')), 0) AS completed, ` +
		`COALESCE(SUM(sr.status = 'SUPPLIER_SELECTED'), 0) AS selected, COUNT(*) AS total FROM sourcing_requests sr`
	row := &dashboardRow{}
	if err := s.db.QueryRowContext(ctx, statusQuery+windowConds, windowArgs...).
		Scan(&row.Active, &row.Awaiting, &row.Completed, &row.Selected, &row.Total); err != nil {
		return stats, fmt.Errorf("store: dashboard status aggregate: %w", err)
	}
	stats.ActiveAuctions = row.Active
	stats.AwaitingSelection = row.Awaiting
	stats.CompletedAuctions = row.Completed
	stats.TotalAuctions = row.Total

	// 有效报价数（S9 口径：剔除价格 ≤0 / 交期 ≤0）与邀约快照数——同基集（同一寻源单时间窗，
	// 窗条件放 JOIN ON 内：放 WHERE 会把 LEFT JOIN 语义改成内连接、破坏同基集口径）。
	joinConds, joinArgs := joinWindow("sr.created_at", filter.Start, filter.End)
	var bidsCount int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) AS cnt FROM bids b JOIN sourcing_requests sr ON sr.id = b.sourcing_id`+joinConds+` WHERE b.quote_amount > 0 AND b.quote_lead_days > 0`, joinArgs...), &bidsCount); err != nil {
		return stats, fmt.Errorf("store: dashboard active bids: %w", err)
	}
	var invitationCount int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) AS cnt FROM sourcing_invitations i JOIN sourcing_requests sr ON sr.id = i.sourcing_id`+joinConds, joinArgs...), &invitationCount); err != nil {
		return stats, fmt.Errorf("store: dashboard invitations: %w", err)
	}
	stats.ActiveBids = bidsCount
	if invitationCount > 0 {
		stats.AvgBidRate = float64(bidsCount) / float64(invitationCount)
	}
	if stats.TotalAuctions > 0 {
		stats.SelectionRate = float64(row.Selected) / float64(stats.TotalAuctions)
	}
	return stats, nil
}

// ListSupplierDistribution ④ 供应商材质分布（S20）：仅 L1 材质维度、无 region 维度；
// 只计 suppliers.status='active'；count DESC, category ASC 稳定排序（top_n 截断由 service 应用）。
func (s *mysqlStore) ListSupplierDistribution(ctx context.Context) ([]model.CategoryCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.category, COUNT(DISTINCT t.supplier_id) AS cnt FROM supplier_tags t `+
			`JOIN suppliers s ON s.supplier_id = t.supplier_id AND s.status = 'active' `+
			`GROUP BY t.category ORDER BY COUNT(DISTINCT t.supplier_id) DESC, t.category ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list supplier distribution: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rowPtrs []*distributionRow
	if err := db.ScanRows(rows, &rowPtrs); err != nil {
		return nil, err
	}
	out := make([]model.CategoryCount, 0, len(rowPtrs))
	for _, r := range rowPtrs {
		out = append(out, model.CategoryCount{Category: r.Category, Count: r.Count})
	}
	return out, nil
}

// ListSupplierBidStats S21 供应商竞标成功率：基集 = 每个供应商在 [time_from, time_to]
// （按 bids.created_at 含边界）内的有效报价（S9 口径）；wins 与 total 同基集；
// 副本全行保留零行、supplier_id ASC；逆序区间不执行聚合、直接返回副本全零行
// （WARN 由 service 记录）。
func (s *mysqlStore) ListSupplierBidStats(ctx context.Context, filter model.SupplierStatsFilter) ([]model.SupplierBidStats, error) {
	supplierCond, supplierArgs := "", []any{}
	if filter.SupplierID != nil {
		supplierCond = " WHERE s.supplier_id = ?"
		supplierArgs = append(supplierArgs, *filter.SupplierID)
	}

	// 逆序区间：全零行（不产生普通统计，S21 / §9.4）。
	if filter.TimeFrom != nil && filter.TimeTo != nil && filter.TimeFrom.After(*filter.TimeTo) {
		return s.listZeroSupplierStats(ctx, supplierCond, supplierArgs)
	}

	// 窗条件与有效性过滤一律在 bids 的 JOIN ON 内——放在 WHERE 会把 LEFT JOIN 改成内连接、
	// 无有效报价的副本供应商零行会被错误剔除（S21 行集合 = suppliers 副本）。
	bidJoinConds, windowArgs := joinWindow("b.created_at", filter.TimeFrom, filter.TimeTo)
	query := `SELECT s.supplier_id, s.name, COUNT(b.id) AS total_bids, COUNT(sr.id) AS wins FROM suppliers s` +
		` LEFT JOIN bids b ON b.supplier_id = s.supplier_id` + bidJoinConds +
		` AND b.quote_amount > 0 AND b.quote_lead_days > 0` +
		` LEFT JOIN sourcing_requests sr ON sr.id = b.sourcing_id AND sr.status = 'SUPPLIER_SELECTED' AND sr.supplier_id = s.supplier_id` +
		supplierCond +
		` GROUP BY s.supplier_id, s.name ORDER BY s.supplier_id ASC`
	args := append(windowArgs, supplierArgs...)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list supplier bid stats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rowPtrs []*supplierBidStatsRow
	if err := db.ScanRows(rows, &rowPtrs); err != nil {
		return nil, err
	}
	out := make([]model.SupplierBidStats, 0, len(rowPtrs))
	for _, r := range rowPtrs {
		out = append(out, *r.toStats())
	}
	return out, nil
}

func (s *mysqlStore) listZeroSupplierStats(ctx context.Context, supplierCond string, supplierArgs []any) ([]model.SupplierBidStats, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.supplier_id, s.name, 0 AS total_bids, 0 AS wins FROM suppliers s`+supplierCond+` ORDER BY s.supplier_id ASC`, supplierArgs...)
	if err != nil {
		return nil, fmt.Errorf("store: list supplier bid stats (inverted): %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rowPtrs []*supplierBidStatsRow
	if err := db.ScanRows(rows, &rowPtrs); err != nil {
		return nil, err
	}
	out := make([]model.SupplierBidStats, 0, len(rowPtrs))
	for _, r := range rowPtrs {
		out = append(out, *r.toStats())
	}
	return out, nil
}

// createdWindow 生成 WHERE 形式的时间窗条件：` WHERE col >= ?` / ` AND col <= ?`
// （两侧均 nil → 空串；单侧缺省 = 该侧不限；有效区间两端均含，S20 / S21）。
func createdWindow(col string, from, to *time.Time) (string, []any) {
	conds := ""
	var args []any
	if from != nil {
		conds += " WHERE " + col + " >= ?"
		args = append(args, *from)
	}
	if to != nil {
		if conds == "" {
			conds += " WHERE "
		} else {
			conds += " AND "
		}
		conds += col + " <= ?"
		args = append(args, *to)
	}
	return conds, args
}

// joinWindow 生成 JOIN ON 形式的时间窗条件片段：` AND col >= ?` / ` AND col <= ?`
// （两侧均 nil → 空串）。放 ON 内保证 LEFT JOIN 的零行保留语义（S20 / S21 同基集）。
func joinWindow(col string, from, to *time.Time) (string, []any) {
	conds := ""
	var args []any
	if from != nil {
		conds += " AND " + col + " >= ?"
		args = append(args, *from)
	}
	if to != nil {
		conds += " AND " + col + " <= ?"
		args = append(args, *to)
	}
	return conds, args
}

// CountOrphanBids 无法关联 suppliers 副本的报价脏行数（S21 / §9.4：service 据此 WARN 跳过；
// 与统计同窗同有效性口径——窗与金额/交期有效性在 JOIN ON 内，脏行即右表全 NULL）。
func (s *mysqlStore) CountOrphanBids(ctx context.Context, from, to *time.Time) (int64, error) {
	joinConds, windowArgs := joinWindow("b.created_at", from, to)
	var cnt int64
	if err := db.ScanValue(s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM bids b LEFT JOIN suppliers s ON s.supplier_id = b.supplier_id `+
			`WHERE s.supplier_id IS NULL`+joinConds+` AND b.quote_amount > 0 AND b.quote_lead_days > 0`, windowArgs...), &cnt); err != nil {
		return 0, fmt.Errorf("store: count orphan bids: %w", err)
	}
	return cnt, nil
}
