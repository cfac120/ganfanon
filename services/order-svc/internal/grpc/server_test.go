package grpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const testJWTSecret = "order-test-secret"

// fakeStats 记录调用并返回预设聚合（组件⑨注入组件④ Stats 服务的同款窄端口）。
type fakeStats struct {
	calls int
	last  model.StatsFilter
	stats model.OrderStats
	err   error
}

func (f *fakeStats) GetOrderStats(_ context.Context, filter model.StatsFilter) (model.OrderStats, error) {
	f.calls++
	f.last = filter
	return f.stats, f.err
}

func newTestServer(t *testing.T, fake *fakeStats) (orderv1.OrderServiceClient, *grpc.Server) {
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
	return orderv1.NewOrderServiceClient(conn), srv
}

// callerCtx 附加白名单调用方身份（§2.5：恰 [gateway]）与可选终端用户 JWT。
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

// TestGetOrderStats_Auth — 鉴权两道闸门之①（G16 / GW6 / OR10）：无 JWT / 坏 JWT /
// customer / supplier 一律 PermissionDenied 且 fake Stats 零调用（不降级返回部分聚合）；
// 四个内部角色放行。
func TestGetOrderStats_Auth(t *testing.T) {
	cases := []struct {
		name     string
		ctx      func(ctx context.Context) context.Context
		want     codes.Code
		wantCall bool
	}{
		{"无 JWT", func(ctx context.Context) context.Context { return callerCtx(ctx, "") }, codes.PermissionDenied, false},
		{"坏 JWT", func(ctx context.Context) context.Context { return callerCtx(ctx, "not-a-jwt") }, codes.PermissionDenied, false},
		{"customer 拒绝", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "customer")) }, codes.PermissionDenied, false},
		{"supplier 拒绝", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "supplier")) }, codes.PermissionDenied, false},
		{"sales 放行", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "sales")) }, codes.OK, true},
		{"inspector 放行", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "inspector")) }, codes.OK, true},
		{"admin 放行", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "admin")) }, codes.OK, true},
		{"senior_admin 放行", func(ctx context.Context) context.Context { return callerCtx(ctx, token(t, "senior_admin")) }, codes.OK, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeStats{stats: model.OrderStats{TotalRevenue: "0"}}
			client, _ := newTestServer(t, fake)
			_, err := client.GetOrderStats(c.ctx(context.Background()), &orderv1.GetOrderStatsRequest{})
			assert.Equal(t, c.want, status.Code(err))
			if c.wantCall {
				assert.Equal(t, 1, fake.calls)
			} else {
				assert.Equal(t, 0, fake.calls, "鉴权失败 Stats 必须零调用")
			}
		})
	}
}

// TestGetOrderStats_SalesScope — 闸门②（OR10 / AD9）：role=sales 只统计本人
// sales_id；inspector / admin / senior_admin 全量（不得以②代替①）。
func TestGetOrderStats_SalesScope(t *testing.T) {
	for _, role := range []string{"sales", "inspector", "admin", "senior_admin"} {
		t.Run(role, func(t *testing.T) {
			fake := &fakeStats{stats: model.OrderStats{TotalRevenue: "0"}}
			client, _ := newTestServer(t, fake)
			_, err := client.GetOrderStats(callerCtx(context.Background(), token(t, role)), &orderv1.GetOrderStatsRequest{})
			require.NoError(t, err)
			if role == "sales" {
				require.NotNil(t, fake.last.SalesID)
				assert.Equal(t, "u1", *fake.last.SalesID)
			} else {
				assert.Nil(t, fake.last.SalesID, "内部角色全量")
			}
		})
	}
}

// TestGetOrderStats_CallerWhitelist — 一元装配落点：非 gateway 调用方被标准链
// ServiceAuth 拒绝（白名单恰 [gateway]，§2.5），先于业务鉴权。
func TestGetOrderStats_CallerWhitelist(t *testing.T) {
	fake := &fakeStats{}
	client, _ := newTestServer(t, fake)
	ctx := metadata.AppendToOutgoingContext(context.Background(), grpcx.MDKeyCallerService, "product-svc")
	ctx = metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyAuthorization, "Bearer "+token(t, "admin"))
	_, err := client.GetOrderStats(ctx, &orderv1.GetOrderStatsRequest{})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Equal(t, 0, fake.calls)
}

// TestNewServer_StreamChainWhitelist — 流式装配落点（G13：当前 proto 全一元也不得
// 漏挂流式链）：在返回的 server 上注册测试专用流探针，非 gateway 调用方被流式链
// ServiceAuth 拒绝、gateway 到达 handler——只核装配落点，不测 pkg/grpcx 自身。
func TestNewServer_StreamChainWhitelist(t *testing.T) {
	// 独立构造（不经 newTestServer）：RegisterService 必须先于 Serve。
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv, cleanup := NewServer(ServerDeps{Stats: &fakeStats{}, Validator: validator, JWTSecret: testJWTSecret})
	t.Cleanup(cleanup)
	t.Cleanup(srv.Stop)

	reached := make(chan struct{}, 1)
	probeDesc := grpc.ServiceDesc{
		ServiceName: "order.test.StreamProbe",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName: "Probe",
			Handler: func(_ any, _ grpc.ServerStream) error {
				reached <- struct{}{}
				return nil
			},
			ServerStreams: true,
		}},
	}
	srv.RegisterService(&probeDesc, struct{}{})

	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = lis.Close() })
	dial := func() *grpc.ClientConn {
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	method := "/order.test.StreamProbe/Probe"
	sd := &grpc.StreamDesc{StreamName: "Probe", ServerStreams: true}

	t.Run("非 gateway 流式调用拒绝", func(t *testing.T) {
		conn := dial()
		ctx := metadata.AppendToOutgoingContext(context.Background(), grpcx.MDKeyCallerService, "notify-svc")
		stream, err := conn.NewStream(ctx, sd, method)
		if err == nil {
			err = stream.RecvMsg(nil)
		}
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Empty(t, reached)
	})
	t.Run("gateway 流式调用到达 handler", func(t *testing.T) {
		conn := dial()
		ctx := metadata.AppendToOutgoingContext(context.Background(), grpcx.MDKeyCallerService, "gateway")
		stream, err := conn.NewStream(ctx, sd, method)
		require.NoError(t, err)
		require.NoError(t, stream.CloseSend())
		select {
		case <-reached:
		case <-time.After(3 * time.Second):
			t.Fatal("gateway 流式调用未到达 handler——流式链装配缺失")
		}
	})
}

// TestGetOrderStats_NegativeTopN — top_n 负值 → InvalidArgument（common.v1.StatsOptions
// 注解为唯一定义源，protovalidate 拦截；适配器另设防御守卫）。
func TestGetOrderStats_NegativeTopN(t *testing.T) {
	fake := &fakeStats{}
	client, _ := newTestServer(t, fake)
	_, err := client.GetOrderStats(callerCtx(context.Background(), token(t, "admin")),
		&orderv1.GetOrderStatsRequest{Options: &commonv1.StatsOptions{TopN: -1}})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Equal(t, 0, fake.calls)
}

// TestGetOrderStats_Mapping — OR10 响应契约：外部六态固定 6 行含零（内部细分态
// 合并、不外泄）；Money 零值 "0"/"USD" 不 nil；top_n 截断前排序由 store/service
// 保证、适配器按序截断；时间窗透传（按 orders.created_at 含边界在 store 落实）。
func TestGetOrderStats_Mapping(t *testing.T) {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	fake := &fakeStats{stats: model.OrderStats{
		TotalOrders:  5,
		TotalRevenue: "500.00",
		StatusCounts: map[model.Status]int64{
			model.StatusPending: 1, model.StatusSourcing: 2,
			model.StatusQcPassed: 1, model.StatusCancelled: 1,
		},
		ByRegion: []model.RegionStat{
			{RegionID: 1, OrderCount: 3, TotalAmount: "300.00"},
			{RegionID: 2, OrderCount: 2, TotalAmount: "200.00"},
		},
		BySales:    []model.SalesStat{{SalesID: "s1", SalesName: "销售一", OrderCount: 5, TotalAmount: "500.00"}},
		BySupplier: []model.SupplierStat{{SupplierID: "sup1", OrderCount: 2, TotalAmount: "200.00"}},
		ByCategory: []model.CategoryStat{{Category: "porcelain", OrderCount: 4, TotalAmount: "400.00"}},
	}}
	client, _ := newTestServer(t, fake)
	resp, err := client.GetOrderStats(callerCtx(context.Background(), token(t, "admin")),
		&orderv1.GetOrderStatsRequest{
			TimeRange: &commonv1.TimeRange{StartTime: timestamppb.New(from), EndTime: timestamppb.New(to)},
			Options:   &commonv1.StatsOptions{TopN: 1},
		})
	require.NoError(t, err)
	require.NotNil(t, fake.last.CreatedFrom)
	assert.True(t, fake.last.CreatedFrom.Equal(from))
	require.NotNil(t, fake.last.CreatedTo)
	assert.True(t, fake.last.CreatedTo.Equal(to))

	assert.Equal(t, int64(5), resp.TotalOrders)
	require.NotNil(t, resp.TotalRevenue)
	assert.Equal(t, "500.00", resp.TotalRevenue.Amount)
	assert.Equal(t, "USD", resp.TotalRevenue.CurrencyCode)

	// 固定 6 行按枚举值号顺序；SOURCING×2 合并入 CONFIRMED、QC_PASSED 入 IN_PRODUCTION。
	require.Len(t, resp.StatusDistribution, 6)
	wantCounts := []int64{1, 2, 1, 0, 0, 1} // PENDING / CONFIRMED / IN_PRODUCTION / SHIPPED / COMPLETED / CANCELLED
	for i, row := range resp.StatusDistribution {
		assert.Equal(t, orderv1.OrderExternalStatus(i+1), row.Status)
		assert.Equal(t, wantCounts[i], row.Count, "row %d", i)
	}

	// top_n=1 按序截断第一行。
	require.Len(t, resp.ByRegion, 1)
	assert.Equal(t, uint32(1), resp.ByRegion[0].RegionId)
	assert.Equal(t, "300.00", resp.ByRegion[0].TotalAmount.Amount)
	require.Len(t, resp.BySales, 1)
	assert.Equal(t, "销售一", resp.BySales[0].SalesName)
	require.Len(t, resp.BySupplier, 1)
	require.Len(t, resp.ByCategory, 1)
	assert.Equal(t, int64(4), resp.ByCategory[0].OrderCount)
}

// TestGetOrderStats_ZeroMoney — 空库零值口径（OR10）：5 个 Money 一律 "0"/"USD" 不 nil。
func TestGetOrderStats_ZeroMoney(t *testing.T) {
	fake := &fakeStats{stats: model.OrderStats{TotalRevenue: ""}}
	client, _ := newTestServer(t, fake)
	resp, err := client.GetOrderStats(callerCtx(context.Background(), token(t, "admin")), &orderv1.GetOrderStatsRequest{})
	require.NoError(t, err)
	require.NotNil(t, resp.TotalRevenue)
	assert.Equal(t, "0", resp.TotalRevenue.Amount)
	assert.Equal(t, "USD", resp.TotalRevenue.CurrencyCode)
	require.Len(t, resp.StatusDistribution, 6)
	for _, row := range resp.StatusDistribution {
		assert.Zero(t, row.Count)
	}
	assert.Empty(t, resp.ByRegion)
	assert.Empty(t, resp.BySales)
	assert.Empty(t, resp.BySupplier)
	assert.Empty(t, resp.ByCategory)
}

func TestGetOrderStats_ReversedTimeRange(t *testing.T) {
	recorded := testutil.ObserverLogger(t)
	fake := &fakeStats{stats: model.OrderStats{TotalOrders: 9, TotalRevenue: "99.00"}}
	client, _ := newTestServer(t, fake)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(-time.Hour)
	resp, err := client.GetOrderStats(callerCtx(context.Background(), token(t, "admin")),
		&orderv1.GetOrderStatsRequest{TimeRange: &commonv1.TimeRange{
			StartTime: timestamppb.New(from), EndTime: timestamppb.New(to),
		}})
	require.NoError(t, err)
	assert.Zero(t, fake.calls, "反向时间窗不得查询聚合服务")
	assert.Zero(t, resp.TotalOrders)
	require.NotNil(t, resp.TotalRevenue)
	assert.Equal(t, "0", resp.TotalRevenue.Amount)
	assert.Equal(t, "USD", resp.TotalRevenue.CurrencyCode)
	require.Len(t, resp.StatusDistribution, 6)
	for _, row := range resp.StatusDistribution {
		assert.Zero(t, row.Count)
	}
	assert.Empty(t, resp.ByRegion)
	assert.Empty(t, resp.BySales)
	assert.Empty(t, resp.BySupplier)
	assert.Empty(t, resp.ByCategory)
	// OR10（2026-11-21 登记）：逆序区间与「真实无数据」同形、不触发告警。
	for _, entry := range recorded.All() {
		assert.NotEqual(t, zapcore.WarnLevel, entry.Level, "逆序区间不得触发告警级日志")
	}
}

// TestNewServer_KeepaliveMinTime — GC53 Keepalive EnforcementPolicy.MinTime=5s 的
// 行为断言：raw HTTP/2 客户端连发 PING（间隔远小于 5s）→ 服务端 GOAWAY
// ENHANCE_YOUR_CALM。Time=30s / Timeout=10s 为服务端主动 ping 参数，行为验证需
// 40s 级等待、超出单元层预算，以命名常量钉住登记值（见 server.go keepalive*）。
func TestNewServer_KeepaliveMinTime(t *testing.T) {
	fake := &fakeStats{}
	_, srv := newTestServer(t, fake)
	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = lis.Close() })

	conn, err := lis.Dial()
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))

	if _, err := conn.Write([]byte(http2.ClientPreface)); err != nil {
		t.Fatal(err)
	}
	f := http2.NewFramer(conn, conn)
	require.NoError(t, f.WriteSettings())
	// 读服务端 SETTINGS 并 ACK（握手完成前服务端不处理 PING）。
	for {
		fr, err := f.ReadFrame()
		require.NoError(t, err)
		if _, ok := fr.(*http2.SettingsFrame); ok && !fr.Header().Flags.Has(http2.FlagSettingsAck) {
			break
		}
	}
	require.NoError(t, f.WriteSettingsAck())
	// 连发 4 个 PING：首个记录时刻，后续 3 个各计一次 strike，>2 即 GOAWAY。
	for i := range 4 {
		require.NoError(t, f.WritePing(false, [8]byte{byte(i)}))
	}
	for {
		fr, err := f.ReadFrame()
		require.NoError(t, err, "未收到 GOAWAY——MinTime 装配缺失")
		if ga, ok := fr.(*http2.GoAwayFrame); ok {
			assert.Equal(t, http2.ErrCodeEnhanceYourCalm, ga.ErrCode)
			return
		}
	}
}

// TestNewServer_FailFast — 装配期 fail-fast（G15）：空 JWT secret 不得带病启动。
func TestNewServer_FailFast(t *testing.T) {
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	require.Panics(t, func() {
		_, _ = NewServer(ServerDeps{Stats: &fakeStats{}, Validator: validator, JWTSecret: ""})
	})
}

// TestGetOrderStats_DBErrorLogged — GR104：聚合失败压成 Unavailable 时
// 原始错误须落日志，不得静默丢弃。
func TestGetOrderStats_DBErrorLogged(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	fake := &fakeStats{err: errors.New("db down")}
	client, _ := newTestServer(t, fake)
	_, err := client.GetOrderStats(callerCtx(context.Background(), token(t, "sales")), &orderv1.GetOrderStatsRequest{})
	require.Equal(t, codes.Unavailable, status.Code(err))
	logs := obs.FilterMessage("order: get order stats failed").All()
	require.Len(t, logs, 1)
	assert.Equal(t, zapcore.ErrorLevel, logs[0].Level)
}
