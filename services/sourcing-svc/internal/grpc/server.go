// Package grpc 是 sourcing-svc 的被调 gRPC 面（GC25：入站薄壳，只做鉴权、映射与错误转换）。
// 唯一 RPC = GetSourcingStats（S20），被调白名单恰为 [gateway]（§2.5 / 4.6 被调方注）；
// 本服务无出站业务 gRPC client（S18 / S22）。
package grpc

import (
	"context"
	"math"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

// StatsService 统计窄端口——组件④ Service.GetSourcingStats 实现、组件⑨注入 ServerDeps.Stats。
type StatsService interface {
	GetSourcingStats(ctx context.Context, filter model.StatsFilter) (model.DashboardStats, error)
}

// ServerDeps 装配依赖（JWT 双密钥由组件⑨从 config 注入，供 StatsAuthenticator 验签轮换密钥）。
type ServerDeps struct {
	Stats         StatsService
	Validator     protovalidate.Validator
	JWTSecret     string
	JWTSecretPrev string
}

// server 嵌入 Unimplemented 底座（proto 演进时新增 RPC 不至于静默断开编译契约）并持有
// stats 与 statsAuth；GetSourcingStats 入口第一行调用 statsAuth.Authenticate（G16 / GW6）。
type server struct {
	sourcingv1.UnimplementedSourcingServiceServer
	stats     StatsService
	statsAuth *grpcx.StatsAuthenticator
}

// NewServer 装配 gRPC server：标准一元拦截器链（recovery → metrics → ServiceAuth（白名单
// [gateway]）→ protovalidate）+ otelgrpc + 1MB 接收上限 + Keepalive 硬化（GC53）。
// 混合端口（:8084 REST + h2c）使用 HTTP 探针，不注册 gRPC health——cleanup 为 no-op。
// 装配期 grpcx.ValidateRegistration 失败一律 panic（G15 fail-fast，logger 就绪后由组件⑨调用链保证）。
func NewServer(d ServerDeps) (*grpc.Server, func()) {
	if err := grpcx.ValidateRegistration(); err != nil {
		panic("sourcing-svc: grpcx metrics registration: " + err.Error())
	}
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		// 与 user-svc / ca-svc 同口径：入站消息上限 1MB + Keepalive Time 30s / Timeout 10s / MinTime 5s。
		grpc.MaxRecvMsgSize(1024*1024),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: 5 * time.Second,
		}),
		grpc.ChainUnaryInterceptor(
			grpcx.NewServerUnaryInterceptors([]string{"gateway"}, d.Validator)...,
		),
		grpc.ChainStreamInterceptor(
			grpcx.NewServerStreamInterceptors([]string{"gateway"}, d.Validator)...,
		),
	)
	sourcingv1.RegisterSourcingServiceServer(s, &server{
		stats:     d.Stats,
		statsAuth: grpcx.NewStatsAuthenticator("sourcing-svc", d.JWTSecret, d.JWTSecretPrev, grpcx.StatsViewerRoles()...),
	})
	return s, func() {}
}

// GetSourcingStats Dashboard 聚合（S20）。鉴权失败直接返回 PermissionDenied（fail-closed）；
// 时间筛选只作用①—③、按 sourcing_requests.created_at（service 层落实）；top_n 负值由
// protovalidate 拦为 InvalidArgument（common.v1.StatsOptions 注解为唯一定义源）。
func (s *server) GetSourcingStats(ctx context.Context, req *sourcingv1.GetSourcingStatsRequest) (*sourcingv1.GetSourcingStatsResponse, error) {
	if _, err := s.statsAuth.Authenticate(ctx); err != nil {
		return nil, err
	}

	filter := model.StatsFilter{TopN: req.GetOptions().GetTopN()}
	if tr := req.GetTimeRange(); tr != nil {
		if st := tr.GetStartTime(); st != nil {
			t := st.AsTime()
			filter.Start = &t
		}
		if et := tr.GetEndTime(); et != nil {
			t := et.AsTime()
			filter.End = &t
		}
	}

	stats, err := s.stats.GetSourcingStats(ctx, filter)
	if err != nil {
		if status.Code(err) != codes.Unknown {
			return nil, err
		}
		return nil, status.Error(codes.Unavailable, "sourcing stats unavailable")
	}

	// 非有限比率不得外泄（S20：protojson 会把 NaN 序列化为 "NaN"、encoding/json 直接报错；
	// service 已保证 0 分母取 0，本守卫只防实现回归）。
	avgRate, selectionRate := stats.AvgBidRate, stats.SelectionRate
	if math.IsNaN(avgRate) || math.IsInf(avgRate, 0) {
		avgRate = 0
	}
	if math.IsNaN(selectionRate) || math.IsInf(selectionRate, 0) {
		selectionRate = 0
	}

	resp := &sourcingv1.GetSourcingStatsResponse{
		ActiveAuctions:       stats.ActiveAuctions,
		AwaitingSelection:    stats.AwaitingSelection,
		CompletedAuctions:    stats.CompletedAuctions,
		ActiveBids:           stats.ActiveBids,
		AvgBidRate:           avgRate,
		SelectionRate:        selectionRate,
		TotalAuctions:        stats.TotalAuctions,
		SupplierDistribution: make([]*sourcingv1.SupplierDistribution, 0, len(stats.SupplierDistribution)),
	}
	for _, d := range stats.SupplierDistribution {
		resp.SupplierDistribution = append(resp.SupplierDistribution, &sourcingv1.SupplierDistribution{
			Category: d.Category,
			Count:    d.Count,
		})
	}
	return resp, nil
}
