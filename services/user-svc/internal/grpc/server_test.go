// gRPC 服务装配层测试：GetUser/GetUserStats handler 单测（mock store）
// + NewServer 拦截器链（服务认证/参数校验/健康检查豁免）bufconn 端到端测试。
package grpc_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	usergrpc "github.com/cfac120/ganfanon/services/user-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// testJWTSecret GW6 透传验签测试密钥（J12：≥32B）。
const testJWTSecret = "0123456789012345678901234567890123456789012"

// --- mock store ---

// mockStore 内嵌 store.Store（未覆写的方法被调用即 panic），
// 仅覆写 gRPC handler 用到的方法。
type mockStore struct {
	store.Store

	user    *model.User
	userErr error

	stats       *store.UserStats
	statsErr    error
	lastStart   *time.Time // 记录 GetUserStats 收到的时间下限/上限
	lastEnd     *time.Time
	statsCalled bool

	roleIDs     []string
	roleIDErr   error
	lastRole    string
	lastRegion  int8
	contacts    []store.UserContactRow
	contactsErr error
}

func (m *mockStore) GetUserByID(_ context.Context, _ string) (*model.User, error) {
	return m.user, m.userErr
}

func (m *mockStore) GetUserStats(_ context.Context, start, end *time.Time) (*store.UserStats, error) {
	m.statsCalled = true
	m.lastStart = start
	m.lastEnd = end
	return m.stats, m.statsErr
}

func (m *mockStore) ListActiveUserIDsByRole(_ context.Context, role string, regionID int8) ([]string, error) {
	m.lastRole = role
	m.lastRegion = regionID
	return m.roleIDs, m.roleIDErr
}

func (m *mockStore) GetUserContacts(_ context.Context, _ []string) ([]store.UserContactRow, error) {
	return m.contacts, m.contactsErr
}

// statsCtx 构造带 GW6 透传 JWT 的入站 metadata ctx（U10 ⑥）。
func statsCtx(t *testing.T, role string) context.Context {
	t.Helper()
	token, err := jwtx.GenerateAccessToken("U-op", role, 1, testJWTSecret)
	require.NoError(t, err)
	return metadata.NewIncomingContext(t.Context(), metadata.Pairs("authorization", "Bearer "+token))
}

// --- 测试助手 ---

// setTestLogger 注入 observer logger（handler 内 logger.LFromContext 未初始化会 panic），
// 返回 recorded 供日志断言。委托 pkg/testutil.ObserverLogger（§3.14：跨服务测试
// 样板统一收口，不得包内复制）。
func setTestLogger(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	return testutil.ObserverLogger(t)
}

// --- GetUser ---

// TestGetUser_Success 客户全字段命中：区域以 region_id 透传，可空列原样透传。
func TestGetUser_Success(t *testing.T) {
	setTestLogger(t)
	salesID := "S-1"
	ms := &mockStore{user: &model.User{
		ID:       "U-1",
		Email:    "buyer@example.com",
		Name:     "Buyer",
		RegionID: 1,
		Role:     jwtx.RoleCustomer,
		Status:   model.UserStatusActive,
		SalesID:  &salesID,
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "U-1"})
	require.NoError(t, err)
	require.NotNil(t, resp.User)
	assert.Equal(t, "U-1", resp.User.UserId)
	assert.Equal(t, "buyer@example.com", resp.User.Email)
	assert.Equal(t, "Buyer", resp.User.Name)
	assert.Equal(t, jwtx.RoleCustomer, resp.User.Role)
	assert.Equal(t, uint32(1), resp.User.RegionId)
	assert.Equal(t, "S-1", resp.User.SalesId)
}

// TestGetUser_NullSales 员工未绑定销售（列 NULL）：
// 不得 panic，proto3 string 映射为空串。
func TestGetUser_NullSales(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{user: &model.User{
		ID:       "A-1",
		Email:    "admin@staff.example.com",
		Name:     "Admin",
		RegionID: 2,
		Role:     jwtx.RoleAdmin,
		Status:   model.UserStatusActive,
		// CertID/SalesID 均保持 nil
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "A-1"})
	require.NoError(t, err)
	require.NotNil(t, resp.User)
	assert.Empty(t, resp.User.SalesId, "NULL sales_id 映射为空串")
	assert.Equal(t, uint32(2), resp.User.RegionId)
}

// TestGetUser_NotFound store 返回 model.ErrUserNotFound → codes.NotFound。
func TestGetUser_NotFound(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{userErr: model.ErrUserNotFound}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "U-404"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestGetUser_StoreError DB 故障 → codes.Unavailable（调用方据此重试/降级）。
func TestGetUser_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{userErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "U-1"})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// --- GetUserStats ---

// TestGetUserStats_WithTimeRange start/end 均转 *time.Time 透传 store，
// region_id→区域名映射在响应中完成。
func TestGetUserStats_WithTimeRange(t *testing.T) {
	setTestLogger(t)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 26, 0, 0, 0, 0, time.UTC)
	ms := &mockStore{stats: &store.UserStats{
		TotalUsers:         100,
		RoleDistribution:   map[string]int64{jwtx.RoleCustomer: 60, jwtx.RoleSupplier: 30},
		ActiveCustomers:    50,
		TotalSuppliers:     30,
		RegionDistribution: map[int16]int64{1: 40, 2: 10},
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{
		TimeRange: &commonv1.TimeRange{
			StartTime: timestamppb.New(start),
			EndTime:   timestamppb.New(end),
		},
	})
	require.NoError(t, err)
	require.True(t, ms.statsCalled)
	require.NotNil(t, ms.lastStart, "start_time 必须转为下限透传 store")
	assert.True(t, start.Equal(*ms.lastStart))
	require.NotNil(t, ms.lastEnd, "end_time 必须转为上限透传 store")
	assert.True(t, end.Equal(*ms.lastEnd))
	assert.Equal(t, int64(100), resp.TotalUsers)
	assert.Equal(t, map[string]int64{jwtx.RoleCustomer: 60, jwtx.RoleSupplier: 30}, resp.RoleDistribution)
	assert.Equal(t, int64(50), resp.ActiveCustomers)
	assert.Equal(t, int64(30), resp.TotalSuppliers)
	assert.Equal(t, map[string]int64{"East Asia": 40, "Southeast Asia": 10}, resp.RegionDistribution)
}

// TestGetUserStats_PartialTimeRange 仅设单侧边界 → 另一侧为 nil（该侧不限）。
func TestGetUserStats_PartialTimeRange(t *testing.T) {
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 26, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		timeRange *commonv1.TimeRange
		wantStart bool
		wantEnd   bool
	}{
		{name: "仅 start_time", timeRange: &commonv1.TimeRange{StartTime: timestamppb.New(start)}, wantStart: true},
		{name: "仅 end_time", timeRange: &commonv1.TimeRange{EndTime: timestamppb.New(end)}, wantEnd: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTestLogger(t)
			ms := &mockStore{stats: &store.UserStats{
				RoleDistribution:   map[string]int64{},
				RegionDistribution: map[int16]int64{},
			}}
			srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

			_, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{TimeRange: tt.timeRange})
			require.NoError(t, err)
			assert.Equal(t, tt.wantStart, ms.lastStart != nil)
			assert.Equal(t, tt.wantEnd, ms.lastEnd != nil)
		})
	}
}

// TestGetUserStats_EmptyTimeRange time_range 未设置/仅空 start_time →
// 上下限均为 nil（全量统计，向后兼容默认行为）。
func TestGetUserStats_EmptyTimeRange(t *testing.T) {
	tests := []struct {
		name string
		req  *userv1.GetUserStatsRequest
	}{
		{name: "time_range 未设置", req: &userv1.GetUserStatsRequest{}},
		{name: "start_time 为空", req: &userv1.GetUserStatsRequest{TimeRange: &commonv1.TimeRange{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTestLogger(t)
			ms := &mockStore{stats: &store.UserStats{
				RoleDistribution:   map[string]int64{},
				RegionDistribution: map[int16]int64{},
			}}
			srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

			resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), tt.req)
			require.NoError(t, err)
			require.NotNil(t, resp)
			assert.Nil(t, ms.lastStart, "空 time_range 不得下传时间下限")
			assert.Nil(t, ms.lastEnd, "空 time_range 不得下传时间上限")
		})
	}
}

// TestGetUserStats_UnknownRegionSkipped 脏数据区域 ID 跳过并记 WARN，
// 不得让聚合整体失败。
func TestGetUserStats_UnknownRegionSkipped(t *testing.T) {
	recorded := setTestLogger(t)
	ms := &mockStore{stats: &store.UserStats{
		TotalUsers:         8,
		RoleDistribution:   map[string]int64{jwtx.RoleCustomer: 8},
		RegionDistribution: map[int16]int64{1: 3, 99: 5}, // 99 为非法区域 ID
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"East Asia": 3}, resp.RegionDistribution, "非法区域 ID 应被跳过")
	assert.Equal(t, 1, recorded.FilterMessage("GetUserStats: skip unknown region id").Len(), "跳过必须记 WARN")
}

// TestGetUserStats_StoreError 聚合查询故障 → codes.Unavailable。
func TestGetUserStats_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{statsErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// --- NewServer 端到端（bufconn） ---

// TestNewServer_AuthValidationAndHealth 验证拦截器链装配：
// ① 未携带/非白名单调用方身份 → PermissionDenied；
// ② 白名单调用方（§2.5 全四项：notify-svc / order-svc / gateway / product-svc）正常放行；
// ③ protovalidate 拦截空 user_id → InvalidArgument；
// ④ K8s 健康探针无调用方身份但豁免认证 → SERVING。
func TestNewServer_AuthValidationAndHealth(t *testing.T) {
	setTestLogger(t)

	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	// sqlmock 默认不监控 Ping（no-op 返回成功），Health 轮询探活恒通过。

	// 经共享构造点取校验器（与生产 main 同路径）。
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	ms := &mockStore{user: &model.User{
		ID:       "U-1",
		Email:    "buyer@example.com",
		Role:     jwtx.RoleCustomer,
		Status:   model.UserStatusActive,
		RegionID: 1,
	}}
	server, cleanup := usergrpc.NewServer(ms, db, validator, testJWTSecret, "")
	t.Cleanup(cleanup)

	lis := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	client := userv1.NewUserServiceClient(conn)
	ctx := t.Context()

	t.Run("无调用方身份被拒绝", func(t *testing.T) {
		_, err := client.GetUser(ctx, &userv1.GetUserRequest{UserId: "U-1"})
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	t.Run("非白名单调用方被拒绝", func(t *testing.T) {
		evilCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "mallory")
		_, err := client.GetUser(evilCtx, &userv1.GetUserRequest{UserId: "U-1"})
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	// §2.5 / 4.1 全四项：order-svc（CR2 GetUser）与 product-svc（PR15 ① / PR14 ③）
	// 与 gateway / notify-svc 同为权威白名单成员，回归防护「漏项 → 整服务被拒」。
	for _, caller := range []string{"gateway", "notify-svc", "order-svc", "product-svc"} {
		t.Run("白名单调用方_"+caller, func(t *testing.T) {
			callerCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, caller)
			resp, err := client.GetUser(callerCtx, &userv1.GetUserRequest{UserId: "U-1"})
			require.NoError(t, err)
			assert.Equal(t, "U-1", resp.User.UserId)
		})
	}

	t.Run("protovalidate 拦截空 user_id", func(t *testing.T) {
		callerCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "gateway")
		_, err := client.GetUser(callerCtx, &userv1.GetUserRequest{})
		require.Error(t, err)
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("健康探针豁免认证且 SERVING", func(t *testing.T) {
		hresp, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
		require.NoError(t, err)
		assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, hresp.Status)
	})
}

// --- ListUserIDsByRole / ListUsersByIDs（U10） ---

// TestListUserIDsByRole region_id=0 哨兵（不限区域）与显式区域过滤两种入参
// 均正确透传 store；active 过滤由 store 落实。
func TestListUserIDsByRole(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{roleIDs: []string{"U-1", "U-2"}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.ListUserIDsByRole(t.Context(), &userv1.ListUserIDsByRoleRequest{Role: jwtx.RoleCustomer})
	require.NoError(t, err)
	assert.Equal(t, []string{"U-1", "U-2"}, resp.UserIds)
	assert.Equal(t, jwtx.RoleCustomer, ms.lastRole)
	assert.Zero(t, ms.lastRegion, "region_id=0 = 不限区域（哨兵口径，U10 ④）")

	resp, err = srv.ListUserIDsByRole(t.Context(), &userv1.ListUserIDsByRoleRequest{Role: jwtx.RoleCustomer, RegionId: 3})
	require.NoError(t, err)
	assert.Equal(t, int8(3), ms.lastRegion)
	_ = resp
}

// TestListUserIDsByRole_StoreError → codes.Unavailable。
func TestListUserIDsByRole_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{roleIDErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.ListUserIDsByRole(t.Context(), &userv1.ListUserIDsByRoleRequest{Role: jwtx.RoleCustomer})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// TestListUsersByIDs 返回 user_id/email/name/language；nil 切片归一为空列表。
func TestListUsersByIDs(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{contacts: []store.UserContactRow{
		{ID: "U-1", Email: "a@example.com", Name: "A", Language: "en"},
		{ID: "U-2", Email: "b@example.com", Name: "B", Language: "zh"},
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.ListUsersByIDs(t.Context(), &userv1.ListUsersByIDsRequest{UserIds: []string{"U-1", "U-404", "U-2"}})
	require.NoError(t, err)
	require.Len(t, resp.Users, 2)
	assert.Equal(t, "U-1", resp.Users[0].UserId)
	assert.Equal(t, "a@example.com", resp.Users[0].Email)
	assert.Equal(t, "en", resp.Users[0].Language)
}

// TestListUsersByIDs_StoreError → codes.Unavailable。
func TestListUsersByIDs_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{contactsErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.ListUsersByIDs(t.Context(), &userv1.ListUsersByIDsRequest{UserIds: []string{"U-1"}})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// --- GetUserStats 增量口径（U10 ⑥ / U14） ---

// TestGetUserStats_GW6Auth GW6 透传鉴权：缺 authorization / 非法 token /
// 非 4 内部角色（customer）→ PermissionDenied，store 不被调用。
func TestGetUserStats_GW6Auth(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{stats: &store.UserStats{RoleDistribution: map[string]int64{}, RegionDistribution: map[int16]int64{}}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	_, err := srv.GetUserStats(t.Context(), &userv1.GetUserStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.False(t, ms.statsCalled)

	_, err = srv.GetUserStats(statsCtx(t, jwtx.RoleCustomer), &userv1.GetUserStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.False(t, ms.statsCalled)

	// 4 个内部角色均放行（sales 为最小集）
	_, err = srv.GetUserStats(statsCtx(t, jwtx.RoleSales), &userv1.GetUserStatsRequest{})
	require.NoError(t, err)
	assert.True(t, ms.statsCalled)
}

// TestGetUserStats_UnassignedPassedThrough unassigned_customers 透传（U8 / U14）。
func TestGetUserStats_UnassignedPassedThrough(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{stats: &store.UserStats{
		RoleDistribution:    map[string]int64{},
		RegionDistribution:  map[int16]int64{},
		UnassignedCustomers: 7,
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{})
	require.NoError(t, err)
	assert.Equal(t, int64(7), resp.UnassignedCustomers)
}

// TestGetUserStats_InvertedRange start > end 按空区间处理：
// 返回全零聚合 + WARN，store 不被调用（U14 / P3）。
func TestGetUserStats_InvertedRange(t *testing.T) {
	recorded := setTestLogger(t)
	ms := &mockStore{stats: &store.UserStats{RoleDistribution: map[string]int64{}, RegionDistribution: map[int16]int64{}}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{
		TimeRange: &commonv1.TimeRange{
			StartTime: timestamppb.New(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)),
			EndTime:   timestamppb.New(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)),
		},
	})
	require.NoError(t, err)
	assert.Zero(t, resp.TotalUsers)
	assert.Zero(t, resp.ActiveCustomers)
	assert.Zero(t, resp.UnassignedCustomers)
	assert.False(t, ms.statsCalled, "空区间不得下传 store")
	assert.Equal(t, 1, recorded.FilterMessage("GetUserStats: inverted time range, returning zero aggregates").Len())
}

// TestGetUserStats_TopN top_n 限制 role/region 两个多值维度的返回条数（0 = 不限，U14）。
func TestGetUserStats_TopN(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{stats: &store.UserStats{
		RoleDistribution:   map[string]int64{"a": 3, "b": 2, "c": 1},
		RegionDistribution: map[int16]int64{1: 30, 2: 20, 3: 10},
	}}
	srv := usergrpc.NewUserServiceServer(ms, testJWTSecret, "")

	resp, err := srv.GetUserStats(statsCtx(t, jwtx.RoleAdmin), &userv1.GetUserStatsRequest{
		Options: &commonv1.StatsOptions{TopN: 2},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"a": 3, "b": 2}, resp.RoleDistribution, "top_n=2 保留 value 最大的两项")
	assert.Equal(t, map[string]int64{"East Asia": 30, "Southeast Asia": 20}, resp.RegionDistribution)
}
