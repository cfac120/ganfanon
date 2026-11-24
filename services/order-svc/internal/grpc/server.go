// Package grpc 是 order-svc 的被调 gRPC 面（GC25：入站薄壳，只做鉴权、映射与错误转换）。
// 唯一 RPC = GetOrderStats（OR10），被调白名单恰为 [gateway]（§2.5）；
// REST 与 gRPC 同 :8083 h2c 混合端口，探针走 HTTP，不注册 gRPC health（GC1）。
package grpc

import (
	"context"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

// GC53 Keepalive 硬化三参数（与 user-svc / ca-svc / sourcing-svc 同口径）。
const (
	keepaliveTime    = 30 * time.Second
	keepaliveTimeout = 10 * time.Second
	keepaliveMinTime = 5 * time.Second
	maxRecvMsgSize   = 1024 * 1024
)

// StatsService 统计窄端口——组件④ OrderService.GetOrderStats 实现、组件⑨注入。
// 聚合 / 脏 region 跳过 / 外部六态计数源在 service；本层只做鉴权、范围过滤与 proto 映射。
type StatsService interface {
	GetOrderStats(ctx context.Context, filter model.StatsFilter) (model.OrderStats, error)
}

// ServerDeps 装配依赖（JWT 双密钥由组件⑨从 config 注入，供 StatsAuthenticator 验签轮换密钥）。
type ServerDeps struct {
	Stats         StatsService
	Validator     protovalidate.Validator
	JWTSecret     string
	JWTSecretPrev string
}

// server 嵌入 Unimplemented 底座并持有 stats 与 statsAuth；
// GetOrderStats 入口第一行 Authenticate（G16 / GW6，fail-closed）。
type server struct {
	orderv1.UnimplementedOrderServiceServer
	stats     StatsService
	statsAuth *grpcx.StatsAuthenticator
}

// NewServer 装配 gRPC server：标准一元 + 流式拦截器链（recovery → metrics →
// ServiceAuth（白名单 [gateway]）→ protovalidate）+ otelgrpc + 1MB 接收上限 +
// Keepalive 硬化（GC53）。混合端口使用 HTTP 探针，不注册 gRPC health——cleanup 为 no-op。
// 装配期 grpcx.ValidateRegistration 失败一律 panic（G15 fail-fast）。
func NewServer(d ServerDeps) (*grpc.Server, func()) {
	if err := grpcx.ValidateRegistration(); err != nil {
		panic("order-svc: grpcx metrics registration: " + err.Error())
	}
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.MaxRecvMsgSize(maxRecvMsgSize),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    keepaliveTime,
			Timeout: keepaliveTimeout,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: keepaliveMinTime,
		}),
		grpc.ChainUnaryInterceptor(
			grpcx.NewServerUnaryInterceptors([]string{"gateway"}, d.Validator)...,
		),
		grpc.ChainStreamInterceptor(
			grpcx.NewServerStreamInterceptors([]string{"gateway"}, d.Validator)...,
		),
	)
	orderv1.RegisterOrderServiceServer(s, &server{
		stats:     d.Stats,
		statsAuth: grpcx.NewStatsAuthenticator("order-svc", d.JWTSecret, d.JWTSecretPrev, grpcx.StatsViewerRoles()...),
	})
	return s, func() {}
}

// GetOrderStats Dashboard 聚合（OR10）。两道独立闸门不得互相代替：
// ① StatsAuthenticator 角色门禁（失败 PermissionDenied、Stats 零调用）；
// ② role=sales 只统计本人 sales_id，inspector / admin / senior_admin 全量。
// top_n 负值由 protovalidate 拦为 InvalidArgument（StatsOptions 注解唯一定义源），
// 本层另设防御守卫；截断前四维度已由 store 按 order_count DESC + 身份键 ASC 排序。
func (s *server) GetOrderStats(ctx context.Context, req *orderv1.GetOrderStatsRequest) (*orderv1.GetOrderStatsResponse, error) {
	claims, err := s.statsAuth.Authenticate(ctx)
	if err != nil {
		return nil, err
	}
	topN := req.GetOptions().GetTopN()
	if topN < 0 {
		return nil, status.Error(codes.InvalidArgument, "top_n must not be negative")
	}

	filter := model.StatsFilter{}
	if claims.Role == jwtx.RoleSales {
		salesID := claims.Subject
		filter.SalesID = &salesID
	}
	if tr := req.GetTimeRange(); tr != nil {
		if st := tr.GetStartTime(); st != nil {
			t := st.AsTime()
			filter.CreatedFrom = &t
		}
		if et := tr.GetEndTime(); et != nil {
			t := et.AsTime()
			filter.CreatedTo = &t
		}
	}
	if filter.CreatedFrom != nil && filter.CreatedTo != nil && filter.CreatedFrom.After(*filter.CreatedTo) {
		return &orderv1.GetOrderStatsResponse{
			StatusDistribution: externalDistribution(nil), TotalRevenue: money("0"),
		}, nil
	}

	stats, err := s.stats.GetOrderStats(ctx, filter)
	if err != nil {
		logger.LFromContext(ctx).Error("order: get order stats failed", zap.Error(err))
		if status.Code(err) != codes.Unknown {
			return nil, err
		}
		return nil, status.Error(codes.Unavailable, "order stats unavailable")
	}

	resp := &orderv1.GetOrderStatsResponse{
		TotalOrders:        stats.TotalOrders,
		StatusDistribution: externalDistribution(stats.StatusCounts),
		TotalRevenue:       money(stats.TotalRevenue),
	}
	for _, r := range truncate(stats.ByRegion, topN) {
		resp.ByRegion = append(resp.ByRegion, &orderv1.RegionStats{
			RegionId: uint32(r.RegionID), OrderCount: r.OrderCount, TotalAmount: money(r.TotalAmount),
		})
	}
	for _, r := range truncate(stats.BySales, topN) {
		resp.BySales = append(resp.BySales, &orderv1.SalesStats{
			SalesId: r.SalesID, SalesName: r.SalesName, OrderCount: r.OrderCount, TotalAmount: money(r.TotalAmount),
		})
	}
	for _, r := range truncate(stats.BySupplier, topN) {
		resp.BySupplier = append(resp.BySupplier, &orderv1.SupplierStats{
			SupplierId: r.SupplierID, OrderCount: r.OrderCount, TotalAmount: money(r.TotalAmount),
		})
	}
	for _, r := range truncate(stats.ByCategory, topN) {
		resp.ByCategory = append(resp.ByCategory, &orderv1.CategoryStats{
			Category: r.Category, OrderCount: r.OrderCount, TotalAmount: money(r.TotalAmount),
		})
	}
	return resp, nil
}

// externalStatusProto 外部六态 → proto 枚举（值号固定 1–6，OR10；新增只能追加）。
var externalStatusProto = map[model.ExternalStatus]orderv1.OrderExternalStatus{
	model.ExternalPending:      orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_PENDING,
	model.ExternalConfirmed:    orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_CONFIRMED,
	model.ExternalInProduction: orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_IN_PRODUCTION,
	model.ExternalShipped:      orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_SHIPPED,
	model.ExternalCompleted:    orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_COMPLETED,
	model.ExternalCancelled:    orderv1.OrderExternalStatus_ORDER_EXTERNAL_STATUS_CANCELLED,
}

// externalDistribution 内部十态计数 → 外部六态固定 6 行含零（OR10：内部细分态
// 不得外泄；缺失状态 count=0，不得只返回非零态）。未知内部态跳过（防御）。
func externalDistribution(counts map[model.Status]int64) []*orderv1.OrderExternalStatusCount {
	sums := make(map[model.ExternalStatus]int64, len(model.ExternalStatusOrder))
	for st, c := range counts {
		if ext := model.ToExternalStatus(st); ext != "" {
			sums[ext] += c
		}
	}
	out := make([]*orderv1.OrderExternalStatusCount, 0, len(model.ExternalStatusOrder))
	for _, ext := range model.ExternalStatusOrder {
		out = append(out, &orderv1.OrderExternalStatusCount{
			Status: externalStatusProto[ext],
			Count:  sums[ext],
		})
	}
	return out
}

// money 十进制字符串 → common.v1.Money；零值一律 "0"/"USD" 不 nil（OR10 / PAY15 同款）。
func money(amount string) *commonv1.Money {
	if amount == "" {
		amount = "0"
	}
	return &commonv1.Money{Amount: amount, CurrencyCode: "USD"}
}

// truncate top_n 截断（0 = 不限；排序已由 store 保证，截断保序）。
func truncate[T any](rows []T, n int32) []T {
	if n <= 0 || int(n) >= len(rows) {
		return rows
	}
	return rows[:n]
}
