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

	// 区域一律以 region_id 表达（U1 / CR2 ②），不再在 grpc 层做区域名映射。
	userRecord := userv1.User{
		UserId:   u.ID,
		Email:    u.Email,
		Name:     u.Name,
		Role:     u.Role,
		RegionId: uint32(u.RegionID),
		// sales_id 可空列（客户可能未绑定销售），proto3 string 无 NULL 语义，nil → 空串。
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
	// 装配期指标注册校验（grpcx GR101）：同名收集器顶替时本包计数器采集端
	// 不可见，与 grpcx 构造器守卫同风格 fail-fast。
	if err := grpcx.ValidateRegistration(); err != nil {
		panic("user-svc: grpcx metrics registration: " + err.Error())
	}
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(
			// 白名单取 §2.5 拓扑表 / 4.1「gRPC 被调方」权威口径：四个调用方各自有
			// 明确调用路径（notify-svc WebSocket 查绑定销售；order-svc CR2 GetUser
			// 与 OR15 inspector；product-svc PR15 ① / PR14 ③；gateway 路由聚合），
			// 漏一项即让该调用方全部 PermissionDenied。为拓扑契约（安全边界），
			// 保持代码内声明、不进 env。
			grpcx.NewServerUnaryInterceptors(
				[]string{"notify-svc", "order-svc", "gateway", "product-svc"}, validator)...,
		),
	)
	userv1.RegisterUserServiceServer(s, NewUserServiceServer(store))

	_, healthCleanup := health.RegisterGRPCHealth(s, health.NewMySQLChecker(db))
	return s, healthCleanup
}
