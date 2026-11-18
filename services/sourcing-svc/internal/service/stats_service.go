package service

import (
	"context"
	"fmt"

	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"go.uber.org/zap"
)

// GetSourcingStats Dashboard 聚合（S20，组件③ StatsService 的实现）：
// 逆序区间 → 全零标量 + 空分布 + WARN（不得仍返回当前分布）；
// ①—③ 时间窗只按 sourcing_requests.created_at（store 落实）；
// ④ 分布始终为当前 active 副本快照，按 store 稳定排序后应用 top_n（0=不限）。
func (s *Service) GetSourcingStats(ctx context.Context, filter model.StatsFilter) (model.DashboardStats, error) {
	if filter.Start != nil && filter.End != nil && filter.Start.After(*filter.End) {
		logger.LFromContext(ctx).Warn("sourcing: stats inverted time range, returning zeros",
			zap.Time("start", *filter.Start), zap.Time("end", *filter.End))
		return model.DashboardStats{}, nil
	}

	stats, err := s.store.AggregateDashboardStats(ctx, filter)
	if err != nil {
		return stats, fmt.Errorf("service: aggregate dashboard stats: %w", err)
	}
	dist, err := s.store.ListSupplierDistribution(ctx)
	if err != nil {
		return stats, fmt.Errorf("service: list supplier distribution: %w", err)
	}
	if filter.TopN > 0 && int32(len(dist)) > filter.TopN {
		dist = dist[:filter.TopN]
	}
	stats.SupplierDistribution = dist
	return stats, nil
}

// GetSupplierBidStats S21 供应商竞标成功率：基集 / 同基集 / 逆序区间由 store 落实；
// service 只补观测——孤儿报价（无法关联副本）WARN 跳过、逆序区间 WARN。
func (s *Service) GetSupplierBidStats(ctx context.Context, q model.SupplierStatsQuery) (*model.SupplierStatsPage, error) {
	filter := model.SupplierStatsFilter(q) // 字段同构直接转换
	if q.TimeFrom != nil && q.TimeTo != nil && q.TimeFrom.After(*q.TimeTo) {
		logger.LFromContext(ctx).Warn("sourcing: supplier stats inverted time range, zero rows",
			zap.Time("from", *q.TimeFrom), zap.Time("to", *q.TimeTo))
	}
	items, err := s.store.ListSupplierBidStats(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("service: list supplier bid stats: %w", err)
	}
	orphans, err := s.store.CountOrphanBids(ctx, q.TimeFrom, q.TimeTo)
	if err != nil {
		return nil, fmt.Errorf("service: count orphan bids: %w", err)
	}
	if orphans > 0 {
		logger.LFromContext(ctx).Warn("sourcing: orphan bids skipped (supplier copy missing)",
			zap.Int64("count", orphans))
	}
	return &model.SupplierStatsPage{Items: items}, nil
}
