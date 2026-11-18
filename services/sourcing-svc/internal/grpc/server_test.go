package grpc

import (
	"context"
	"errors"
	"math"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const testJWTSecret = "sourcing-test-secret"

// fakeStats 记录调用并返回预设统计（组件⑨注入组件④ Service.GetSourcingStats 的同款窄端口）。
type fakeStats struct {
	calls int
	last  model.StatsFilter
	stats model.DashboardStats
	err   error
}

func (f *fakeStats) GetSourcingStats(_ context.Context, filter model.StatsFilter) (model.DashboardStats, error) {
	f.calls++
	f.last = filter
	return f.stats, f.err
}

func newTestServer(t *testing.T, fake *fakeStats) sourcingv1.SourcingServiceClient {
	t.Helper()
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv, cleanup := NewServer(ServerDeps{Stats: fake, Validator: validator, JWTSecret: testJWTSecret})
	t.Cleanup(cleanup)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return sourcingv1.NewSourcingServiceClient(conn)
}

// callerCtx 附加白名单调用方身份（§2.5 / 4.6 被调方注：恰 [gateway]）与可选终端用户 JWT。
func callerCtx(ctx context.Context, token string) context.Context {
	ctx = metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "gateway")
	if token != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyAuthorization, "Bearer "+token)
	}
	return ctx
}

func token(t *testing.T, role string) string {
	t.Helper()
	tok, err := jwtx.GenerateAccessToken("u1", role, 1, testJWTSecret)
	require.NoError(t, err)
	return tok
}

// TestGetSourcingStats_Auth — 鉴权优先级（G16 / GW6）：无 JWT / 坏 JWT / customer 角色一律
// PermissionDenied 且 fake Stats 零调用（不降级返回部分聚合）；四个内部角色放行。
func TestGetSourcingStats_Auth(t *testing.T) {
	cases := []struct {
		name    string
		token   string
		want    codes.Code
		callCtx func(ctx context.Context) context.Context
	}{
		{name: "无 JWT → PermissionDenied", want: codes.PermissionDenied, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, "") }},
		{name: "坏 JWT → PermissionDenied", want: codes.PermissionDenied, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, "garbage.token.value") }},
		{name: "customer 角色 → PermissionDenied", want: codes.PermissionDenied, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, jwtx.RoleCustomer)) }},
		{name: "sales 角色放行", want: codes.OK, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, jwtx.RoleSales)) }},
		{name: "inspector 角色放行", want: codes.OK, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, jwtx.RoleInspector)) }},
		{name: "admin 角色放行", want: codes.OK, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, jwtx.RoleAdmin)) }},
		{name: "senior_admin 角色放行", want: codes.OK, callCtx: func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, jwtx.RoleSeniorAdmin)) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStats{stats: model.DashboardStats{TotalAuctions: 7}}
			client := newTestServer(t, fake)

			_, err := client.GetSourcingStats(tc.callCtx(t.Context()), &sourcingv1.GetSourcingStatsRequest{})
			if tc.want == codes.OK {
				require.NoError(t, err)
				require.Equal(t, 1, fake.calls)
			} else {
				require.Error(t, err)
				assert.Equal(t, tc.want, status.Code(err))
				assert.Zero(t, fake.calls, "鉴权失败不得触达业务实现")
			}
		})
	}
}

// TestGetSourcingStats_InvalidTopN — top_n 负值 → InvalidArgument（protovalidate，S20）。
func TestGetSourcingStats_InvalidTopN(t *testing.T) {
	fake := &fakeStats{stats: model.DashboardStats{TotalAuctions: 7}}
	client := newTestServer(t, fake)

	_, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleAdmin)), &sourcingv1.GetSourcingStatsRequest{
		Options: &commonv1.StatsOptions{TopN: -1},
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Zero(t, fake.calls, "protovalidate 拦截后不得触达业务实现")
}

// TestGetSourcingStats_Mapping — 请求映射（TimeRange 两侧独立可空 + top_n）与响应八字段映射
// （含分布逐项透传；S20 恒等式由 service 保证、本层只透传）。
func TestGetSourcingStats_Mapping(t *testing.T) {
	fake := &fakeStats{stats: model.DashboardStats{
		ActiveAuctions:       2,
		AwaitingSelection:    1,
		CompletedAuctions:    1,
		ActiveBids:           4,
		AvgBidRate:           0.5,
		SelectionRate:        1.0 / 3.0,
		TotalAuctions:        3,
		SupplierDistribution: []model.CategoryCount{{Category: model.MaterialPorcelain, Count: 3}, {Category: model.MaterialGlass, Count: 1}},
	}}
	client := newTestServer(t, fake)

	start, end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	resp, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleSales)), &sourcingv1.GetSourcingStatsRequest{
		TimeRange: &commonv1.TimeRange{StartTime: timestamppb.New(start), EndTime: timestamppb.New(end)},
		Options:   &commonv1.StatsOptions{TopN: 5},
	})
	require.NoError(t, err)
	assert.EqualValues(t, 2, resp.ActiveAuctions)
	assert.EqualValues(t, 1, resp.AwaitingSelection)
	assert.EqualValues(t, 1, resp.CompletedAuctions)
	assert.EqualValues(t, 4, resp.ActiveBids)
	assert.InDelta(t, 0.5, resp.AvgBidRate, 1e-9)
	assert.InDelta(t, 1.0/3.0, resp.SelectionRate, 1e-9)
	assert.EqualValues(t, 3, resp.TotalAuctions)
	require.Len(t, resp.SupplierDistribution, 2)
	assert.Equal(t, model.MaterialPorcelain, resp.SupplierDistribution[0].Category)
	assert.EqualValues(t, 3, resp.SupplierDistribution[0].Count)

	require.NotNil(t, fake.last.Start)
	require.NotNil(t, fake.last.End)
	assert.Equal(t, start, *fake.last.Start)
	assert.Equal(t, end, *fake.last.End)
	assert.EqualValues(t, 5, fake.last.TopN)
}

// TestGetSourcingStats_NilSidesAndOptions — TimeRange / options 全空 = 全量（各自缺省该侧不限），
// 不 panic（S20）。
func TestGetSourcingStats_NilSidesAndOptions(t *testing.T) {
	fake := &fakeStats{stats: model.DashboardStats{TotalAuctions: 1}}
	client := newTestServer(t, fake)

	_, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleAdmin)), &sourcingv1.GetSourcingStatsRequest{})
	require.NoError(t, err)
	assert.Nil(t, fake.last.Start)
	assert.Nil(t, fake.last.End)
	assert.Zero(t, fake.last.TopN)
}

// TestGetSourcingStats_NonFiniteRatesClamped — service 实现回归产生 NaN / ±Inf 时不得外泄
// （protojson 会序列化为 "NaN"、encoding/json 直接报错，S20：一律按 0 下发）。
func TestGetSourcingStats_NonFiniteRatesClamped(t *testing.T) {
	fake := &fakeStats{stats: model.DashboardStats{
		TotalAuctions: 1,
		AvgBidRate:    math.NaN(),
		SelectionRate: math.Inf(1),
	}}
	client := newTestServer(t, fake)

	resp, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleAdmin)), &sourcingv1.GetSourcingStatsRequest{})
	require.NoError(t, err)
	assert.Zero(t, resp.AvgBidRate, "NaN 必须钳制为 0")
	assert.Zero(t, resp.SelectionRate, "±Inf 必须钳制为 0")
}

// TestGetSourcingStats_ServiceError — 已带 status 的错误按原码透传；
// 裸错误（store 故障经 service 包装）→ Unavailable。
func TestGetSourcingStats_ServiceError(t *testing.T) {
	t.Run("已带 status 的错误按原码透传", func(t *testing.T) {
		fake := &fakeStats{err: status.Error(codes.Internal, "boom")}
		client := newTestServer(t, fake)

		_, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleAdmin)), &sourcingv1.GetSourcingStatsRequest{})
		require.Error(t, err)
		assert.Equal(t, codes.Internal, status.Code(err), "已带 status 的错误按原码透传")
	})

	t.Run("裸错误 → Unavailable", func(t *testing.T) {
		fake := &fakeStats{err: errors.New("db down")}
		client := newTestServer(t, fake)

		_, err := client.GetSourcingStats(callerCtx(t.Context(), token(t, jwtx.RoleAdmin)), &sourcingv1.GetSourcingStatsRequest{})
		require.Error(t, err)
		assert.Equal(t, codes.Unavailable, status.Code(err), "非 status 错误一律 Unavailable")
	})
}

// TestNewServer_PanicsOnRegistrationConflict — grpcx 指标被同名冲突收集器顶替时
// NewServer 必须装配期 fail-fast（G15），不得带病启动；成功路径不 panic（其余用例共用构造）。
func TestNewServer_PanicsOnRegistrationConflict(t *testing.T) {
	// 先卸载 grpcx 原始收集器，再注册「同名同标签面」的另一个收集器实例
	// （对应两个生态库各建同名 CounterVec 的场景，G15；同面才能过 prometheus 注册、落到顶替判定）。
	prometheus.Unregister(grpcx.ServerHandledTotal)
	conflict := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "grpc_server_handled_total",
		Help: "Total number of gRPC server-side RPCs handled, partitioned by method and status code.",
	}, []string{"method", "code"})
	require.NoError(t, prometheus.Register(conflict))
	t.Cleanup(func() {
		prometheus.Unregister(conflict)
		require.NoError(t, prometheus.Register(grpcx.ServerHandledTotal))
	})

	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	require.Panics(t, func() {
		NewServer(ServerDeps{Stats: &fakeStats{}, Validator: validator, JWTSecret: testJWTSecret})
	})
}
