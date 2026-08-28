// gRPC 服务装配层测试：GetUser/GetUserStats handler 单测（mock store）
// + NewServer 拦截器链（服务认证/参数校验/健康检查豁免）bufconn 端到端测试。
package grpc_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	usergrpc "github.com/cfac120/ganfanon/services/user-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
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

// --- mock store ---

// mockStore 内嵌 store.Store（未覆写的方法被调用即 panic），
// 仅覆写 gRPC handler 用到的 2 个方法。
type mockStore struct {
	store.Store

	user    *model.User
	userErr error

	stats       *store.UserStats
	statsErr    error
	lastStart   *time.Time // 记录 GetUserStats 收到的时间下限/上限
	lastEnd     *time.Time
	statsCalled bool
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

// --- 测试助手 ---

// setTestLogger 注入 observer logger（handler 内 logger.LFromContext 未初始化会 panic），
// 返回 recorded 供日志断言；cleanup 时复位。
func setTestLogger(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, recorded := observer.New(zapcore.DebugLevel)
	logger.SetTestLogger(zap.New(core))
	t.Cleanup(logger.Reset)
	return recorded
}

// --- GetUser ---

// TestGetUser_Success 客户全字段命中：区域 ID 映射为区域名，可空列原样透传。
func TestGetUser_Success(t *testing.T) {
	setTestLogger(t)
	certID, salesID := "CERT-1", "S-1"
	ms := &mockStore{user: &model.User{
		ID:       "U-1",
		Email:    "buyer@example.com",
		Name:     "Buyer",
		RegionID: 1,
		Country:  "CN",
		Role:     model.RoleCustomer,
		Status:   model.UserStatusActive,
		CertID:   &certID,
		SalesID:  &salesID,
	}}
	srv := usergrpc.NewUserServiceServer(ms)

	resp, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "U-1"})
	require.NoError(t, err)
	require.NotNil(t, resp.User)
	assert.Equal(t, "U-1", resp.User.UserId)
	assert.Equal(t, "buyer@example.com", resp.User.Email)
	assert.Equal(t, "Buyer", resp.User.Name)
	assert.Equal(t, model.RoleCustomer, resp.User.Role)
	assert.Equal(t, "CN", resp.User.Country)
	assert.Equal(t, "East Asia", resp.User.Region)
	assert.Equal(t, model.UserStatusActive, resp.User.Status)
	assert.Equal(t, "CERT-1", resp.User.CertId)
	assert.Equal(t, "S-1", resp.User.SalesId)
}

// TestGetUser_NullCertAndSales 员工无证书、未绑定销售（列均 NULL）：
// 不得 panic，proto3 string 映射为空串。
func TestGetUser_NullCertAndSales(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{user: &model.User{
		ID:       "A-1",
		Email:    "admin@staff.example.com",
		Name:     "Admin",
		RegionID: 2,
		Role:     model.RoleAdmin,
		Status:   model.UserStatusActive,
		// CertID/SalesID 均保持 nil
	}}
	srv := usergrpc.NewUserServiceServer(ms)

	resp, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "A-1"})
	require.NoError(t, err)
	require.NotNil(t, resp.User)
	assert.Empty(t, resp.User.CertId, "NULL cert_id 映射为空串")
	assert.Empty(t, resp.User.SalesId, "NULL sales_id 映射为空串")
	assert.Equal(t, "Southeast Asia", resp.User.Region)
}

// TestGetUser_NotFound store 返回 model.ErrUserNotFound → codes.NotFound。
func TestGetUser_NotFound(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{userErr: model.ErrUserNotFound}
	srv := usergrpc.NewUserServiceServer(ms)

	_, err := srv.GetUser(t.Context(), &userv1.GetUserRequest{UserId: "U-404"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))
}

// TestGetUser_StoreError DB 故障 → codes.Unavailable（调用方据此重试/降级）。
func TestGetUser_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{userErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms)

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
		RoleDistribution:   map[string]int64{model.RoleCustomer: 60, model.RoleSupplier: 30},
		ActiveCustomers:    50,
		TotalSuppliers:     30,
		RegionDistribution: map[int8]int64{1: 40, 2: 10},
	}}
	srv := usergrpc.NewUserServiceServer(ms)

	resp, err := srv.GetUserStats(t.Context(), &userv1.GetUserStatsRequest{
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
	assert.Equal(t, map[string]int64{model.RoleCustomer: 60, model.RoleSupplier: 30}, resp.RoleDistribution)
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
				RegionDistribution: map[int8]int64{},
			}}
			srv := usergrpc.NewUserServiceServer(ms)

			_, err := srv.GetUserStats(t.Context(), &userv1.GetUserStatsRequest{TimeRange: tt.timeRange})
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
				RegionDistribution: map[int8]int64{},
			}}
			srv := usergrpc.NewUserServiceServer(ms)

			resp, err := srv.GetUserStats(t.Context(), tt.req)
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
		RoleDistribution:   map[string]int64{model.RoleCustomer: 8},
		RegionDistribution: map[int8]int64{1: 3, 99: 5}, // 99 为非法区域 ID
	}}
	srv := usergrpc.NewUserServiceServer(ms)

	resp, err := srv.GetUserStats(t.Context(), &userv1.GetUserStatsRequest{})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"East Asia": 3}, resp.RegionDistribution, "非法区域 ID 应被跳过")
	assert.Equal(t, 1, recorded.FilterMessage("GetUserStats: skip unknown region id").Len(), "跳过必须记 WARN")
}

// TestGetUserStats_StoreError 聚合查询故障 → codes.Unavailable。
func TestGetUserStats_StoreError(t *testing.T) {
	setTestLogger(t)
	ms := &mockStore{statsErr: errors.New("db down")}
	srv := usergrpc.NewUserServiceServer(ms)

	_, err := srv.GetUserStats(t.Context(), &userv1.GetUserStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
}

// --- NewServer 端到端（bufconn） ---

// TestNewServer_AuthValidationAndHealth 验证拦截器链装配：
// ① 未携带/非白名单调用方身份 → PermissionDenied；
// ② 白名单调用方（gateway/notify-svc）正常放行；
// ③ protovalidate 拦截空 user_id → InvalidArgument；
// ④ K8s 健康探针无调用方身份但豁免认证 → SERVING。
func TestNewServer_AuthValidationAndHealth(t *testing.T) {
	setTestLogger(t)

	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	// sqlmock 默认不监控 Ping（no-op 返回成功），Health 轮询探活恒通过。

	validator, err := protovalidate.New()
	require.NoError(t, err)

	ms := &mockStore{user: &model.User{
		ID:       "U-1",
		Email:    "buyer@example.com",
		Role:     model.RoleCustomer,
		Status:   model.UserStatusActive,
		RegionID: 1,
	}}
	server, cleanup := usergrpc.NewServer(ms, db, validator)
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
		evilCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "order-svc")
		_, err := client.GetUser(evilCtx, &userv1.GetUserRequest{UserId: "U-1"})
		require.Error(t, err)
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})

	for _, caller := range []string{"gateway", "notify-svc"} {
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
