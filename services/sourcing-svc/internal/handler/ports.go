// Package handler 是 sourcing-svc 的 REST 入站薄壳（GC25）：binding、actor 构造、
// DTO 映射、视图装配与 respondError；业务判定一律在 service 层。
// 端点集 = §9.4 恰 9 行（REST 唯一定义处）。
package handler

import (
	"context"

	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
)

// SourcingService 寻源单消费面窄端口（组件④ Service 满足；测试注入 mock）。
type SourcingService interface {
	ListSourcing(ctx context.Context, actor model.Actor, q model.SourcingListQuery) (*model.SourcingPage, error)
	GetSourcingDetail(ctx context.Context, actor model.Actor, id string) (*model.SourcingDetail, error)
	SubmitBid(ctx context.Context, supplierID, sourcingID string, in model.BidInput) (*model.Bid, error)
	SelectSupplier(ctx context.Context, operatorID, sourcingID string, in model.SelectInput) (*model.SourcingDetail, error)
}

// SupplierService 供应商侧消费面窄端口（我的报价 / active 名录 / 竞标统计）。
type SupplierService interface {
	ListMyBids(ctx context.Context, supplierID string, q model.MyBidsQuery) (*model.MyBidsPage, error)
	ListActiveSuppliers(ctx context.Context, page, pageSize int) (*model.SupplierPage, error)
	GetSupplierBidStats(ctx context.Context, q model.SupplierStatsQuery) (*model.SupplierStatsPage, error)
}

// OpsService 双死信运维消费面窄端口（OR20 ④ / §9.4）。
type OpsService interface {
	ListDeadLetters(ctx context.Context, page, pageSize int) (*model.DeadLetterPage, error)
	ReplayDeadLetter(ctx context.Context, operatorID, id string) (*model.ReplayResult, error)
}
