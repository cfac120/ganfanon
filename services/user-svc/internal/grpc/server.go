package grpc

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	validateInterceptor "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/protovalidate"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

type userServiceServer struct {
	userv1.UnimplementedUserServiceServer
	store store.Store
}

func NewUserServiceServer(store store.Store) *userServiceServer {
	return &userServiceServer{store: store}
}

// GetUser 按 ID 查用户（notify-svc WebSocket 连接时查客户绑定销售）。
// store 未命中返回 model.ErrUserNotFound → codes.NotFound；
// 其余故障 → codes.Unavailable（调用方据此重试/降级）。
func (s *userServiceServer) GetUser(ctx context.Context, in *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	log := logger.LFromContext(ctx)
	u, err := s.store.GetUserByID(ctx, in.UserId)
	if errors.Is(err, model.ErrUserNotFound) {
		log.Info("GetUser: user not found",
			zap.String("user_id", in.UserId),
		)
		return nil, status.Errorf(codes.NotFound, "user-svc: user %s not found", in.UserId)
	}
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "user-svc: find user failed: %s", err.Error())
	}

	// 非法 region_id 属数据异常：与 GetUserStats 同口径记 WARN 后降级空串，不得静默吞掉
	region, rerr := model.RegionName(u.RegionID)
	if rerr != nil {
		log.Warn("GetUser: unknown region id",
			zap.String("user_id", u.ID),
			zap.Int8("region_id", u.RegionID),
		)
	}

	userRecord := userv1.User{
		UserId:  u.ID,
		Email:   u.Email,
		Name:    u.Name,
		Role:    u.Role,
		Country: u.Country,
		Region:  region,
		Status:  u.Status,
		// cert_id/sales_id 可空列（员工无证书、客户可能未绑定销售），
		// proto3 string 无 NULL 语义，nil → 空串。
		CertId:  stringOrEmpty(u.CertID),
		SalesId: stringOrEmpty(u.SalesID),
	}

	return &userv1.GetUserResponse{
		User: &userRecord,
	}, nil
}

// stringOrEmpty 可空字符串列安全解引用：nil → ""。
func stringOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// GetUserStats Dashboard 聚合统计（GW6）。
// time_range 可选，空 = 全量；start/end 均含边界，各自缺省 = 该侧不限。
// store 返回 region_id→count，区域名称映射在此完成（model.RegionName）。
func (s *userServiceServer) GetUserStats(ctx context.Context, in *userv1.GetUserStatsRequest) (*userv1.GetUserStatsResponse, error) {
	log := logger.LFromContext(ctx)

	var start, end *time.Time
	if st := in.GetTimeRange().GetStartTime(); st != nil {
		t := st.AsTime()
		start = &t
	}
	if et := in.GetTimeRange().GetEndTime(); et != nil {
		t := et.AsTime()
		end = &t
	}

	stats, err := s.store.GetUserStats(ctx, start, end)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "user-svc: get user stats failed: %s", err.Error())
	}

	regionDistribution := make(map[string]int64, len(stats.RegionDistribution))
	for id, cnt := range stats.RegionDistribution {
		name, rerr := model.RegionName(id)
		if rerr != nil {
			log.Warn("GetUserStats: skip unknown region id",
				zap.Int8("region_id", id),
			)
			continue
		}
		regionDistribution[name] = cnt
	}

	return &userv1.GetUserStatsResponse{
		TotalUsers:         stats.TotalUsers,
		RoleDistribution:   stats.RoleDistribution,
		ActiveCustomers:    stats.ActiveCustomers,
		TotalSuppliers:     stats.TotalSuppliers,
		RegionDistribution: regionDistribution,
	}, nil
}

// NewServer 装配 gRPC server（拦截器链 + UserService + Health 探针）。
// 返回的 cleanup 由调用方在进程退出前 defer 调用——它等待 Health 轮询协程退出；
// 不得在本函数内 defer（会在返回时立即终止 MySQL 依赖轮询，探针恒为启动瞬间的快照）。
func NewServer(store store.Store, db *sql.DB, validator protovalidate.Validator) (*grpc.Server, func()) {
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(
			recovery.UnaryServerInterceptor(),
			grpcx.ServiceAuthInterceptor([]string{"notify-svc", "gateway"}),
			validateInterceptor.UnaryServerInterceptor(validator),
		),
	)
	userv1.RegisterUserServiceServer(s, NewUserServiceServer(store))

	_, healthCleanup := health.RegisterGRPCHealth(s, health.NewMySQLChecker(db))
	return s, healthCleanup
}
