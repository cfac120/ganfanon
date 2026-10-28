package grpc

import (
	"context"
	"database/sql"
	"errors"
	"github.com/cfac120/ganfanon/pkg/locale"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/logger"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/cfac120/ganfanon/services/user-svc/internal/model"
	"github.com/cfac120/ganfanon/services/user-svc/internal/store"
)

// statsViewerRoles GetUserStats 的 GW6 透传鉴权角色集（4 个内部角色，U10 ⑥）。
var statsViewerRoles = map[string]struct{}{
	jwtx.RoleSales:       {},
	jwtx.RoleInspector:   {},
	jwtx.RoleAdmin:       {},
	jwtx.RoleSeniorAdmin: {},
}

type userServiceServer struct {
	userv1.UnimplementedUserServiceServer
	store         store.Store
	jwtSecret     string
	jwtSecretPrev string
}

func NewUserServiceServer(store store.Store, jwtSecret, jwtSecretPrev string) *userServiceServer {
	return &userServiceServer{store: store, jwtSecret: jwtSecret, jwtSecretPrev: jwtSecretPrev}
}

// GetUser 按 ID 查用户（notify-svc WebSocket 连接时查客户绑定销售）。
// store 未命中返回 model.ErrUserNotFound → codes.NotFound（不计入熔断，§一）；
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
		log.Error("GetUser: find user failed", zap.String("user_id", in.UserId), zap.Error(err))
		return nil, status.Error(codes.Unavailable, "user-svc: find user failed")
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

// ListUserIDsByRole 按角色列 active 用户 ID（U10：notify-svc 解析 target_roles（N21）
// 与 product-svc 发券客户清单（PR14 ①②③）；role 必填、region_id 可选——
// 0 / 未设置 = 不限区域（哨兵口径，U10 ④），传入时仅返回该区域 active 用户）。
// B2B 客户量级为数百，MVP 不分页、全量返回（U10 / PR14 ③）。
func (s *userServiceServer) ListUserIDsByRole(ctx context.Context, in *userv1.ListUserIDsByRoleRequest) (*userv1.ListUserIDsByRoleResponse, error) {
	ids, err := s.store.ListActiveUserIDsByRole(ctx, in.GetRole(), int8(in.GetRegionId()))
	if err != nil {
		logger.LFromContext(ctx).Error("ListUserIDsByRole: store query failed",
			zap.String("role", in.GetRole()), zap.Int8("region_id", int8(in.GetRegionId())), zap.Error(err))
		return nil, status.Error(codes.Unavailable, "user-svc: list user ids by role failed")
	}
	if ids == nil {
		ids = []string{}
	}
	return &userv1.ListUserIDsByRoleResponse{UserIds: ids}, nil
}

// ListUsersByIDs 按 ID 批量取联系信息（U10 ②：notify-svc 邮件投递（N19）与 inbox
// 渲染（N32）批量解析 target_user_ids）。返回 user_id/email/name/language；
// 未命中的 id 一律省略不报错——调用方按 UserContact.user_id 归并，不得依赖返回
// 顺序与请求同序（N32 幂等键 {event_id, target_user_id} 据此取值）。
func (s *userServiceServer) ListUsersByIDs(ctx context.Context, in *userv1.ListUsersByIDsRequest) (*userv1.ListUsersByIDsResponse, error) {
	contacts, err := s.store.GetUserContacts(ctx, in.GetUserIds())
	if err != nil {
		logger.LFromContext(ctx).Error("ListUsersByIDs: store query failed", zap.Error(err))
		return nil, status.Error(codes.Unavailable, "user-svc: list users by ids failed")
	}
	users := make([]*userv1.UserContact, 0, len(contacts))
	for _, c := range contacts {
		users = append(users, &userv1.UserContact{
			UserId:   c.ID,
			Email:    c.Email,
			Name:     c.Name,
			Language: c.Language,
		})
	}
	return &userv1.ListUsersByIDsResponse{Users: users}, nil
}

// GetUserStats Dashboard 聚合统计（GW6）。鉴权（U10 ⑥ / GC50 透传口径）：gateway
// 经 metadata `authorization` 透传终端用户 JWT，服务端一律以 pkg/jwtx 验签并
// RequireRole（4 个内部角色），验签失败或角色不符 → PermissionDenied。
// time_range 可选，空 = 全量；start/end 均含边界，各自缺省 = 该侧不限；
// top_n 限制各多值维度（role_distribution / region_distribution）返回条数，
// 0 = 不限（MVP 默认）、负值 → InvalidArgument（protovalidate 已拦，此处防御性复查）；
// start_time > end_time 按空区间处理：返回全零聚合 + WARN，proto 层不拦（U14 / P3）。
// 各计数维度的 status 口径见 U14：仅 active_customers 叠加 status='active'，
// 其余（含 unassigned_customers）为账号全量计数。
func (s *userServiceServer) GetUserStats(ctx context.Context, in *userv1.GetUserStatsRequest) (*userv1.GetUserStatsResponse, error) {
	log := logger.LFromContext(ctx)

	if err := s.requireStatsViewer(ctx); err != nil {
		return nil, err
	}

	var start, end *time.Time
	if st := in.GetTimeRange().GetStartTime(); st != nil {
		t := st.AsTime()
		start = &t
	}
	if et := in.GetTimeRange().GetEndTime(); et != nil {
		t := et.AsTime()
		end = &t
	}
	// U14 / P3：start_time > end_time 按空区间处理——服务层判定、返回全零聚合 + WARN
	if start != nil && end != nil && start.After(*end) {
		log.Warn("GetUserStats: inverted time range, returning zero aggregates",
			zap.Time("start_time", *start), zap.Time("end_time", *end))
		return &userv1.GetUserStatsResponse{
			RoleDistribution:   map[string]int64{},
			RegionDistribution: map[string]int64{},
		}, nil
	}

	topN := int(in.GetOptions().GetTopN())
	if topN < 0 {
		return nil, status.Errorf(codes.InvalidArgument, "user-svc: top_n must not be negative")
	}

	stats, err := s.store.GetUserStats(ctx, start, end)
	if err != nil {
		log.Error("GetUserStats: store query failed", zap.Error(err))
		return nil, status.Error(codes.Unavailable, "user-svc: get user stats failed")
	}

	regionDistribution := make(map[string]int64, len(stats.RegionDistribution))
	for id, cnt := range stats.RegionDistribution {
		if id < 1 || id > 9 {
			log.Warn("GetUserStats: skip unknown region id", zap.Int16("region_id", id))
			continue
		}
		name, rerr := locale.RegionName(int8(id))
		if rerr != nil {
			// 脏数据区域 ID WARN 跳过不致聚合失败（U14）
			log.Warn("GetUserStats: skip unknown region id",
				zap.Int16("region_id", id),
			)
			continue
		}
		regionDistribution[name] = cnt
	}

	// top_n 限制多值维度条数（0 = 不限，U14）
	if topN > 0 {
		regionDistribution = topNMap(regionDistribution, topN)
		roleDistribution := topNMap(stats.RoleDistribution, topN)
		stats.RoleDistribution = roleDistribution
	}

	return &userv1.GetUserStatsResponse{
		TotalUsers:          stats.TotalUsers,
		RoleDistribution:    stats.RoleDistribution,
		ActiveCustomers:     stats.ActiveCustomers,
		TotalSuppliers:      stats.TotalSuppliers,
		RegionDistribution:  regionDistribution,
		UnassignedCustomers: stats.UnassignedCustomers,
	}, nil
}

// requireStatsViewer GW6 透传鉴权：读 metadata `authorization`（Bearer 形式）、
// jwtx 验签（先当前后 prev，J12）、RequireRole（4 个内部角色，U10 ⑥）。
func (s *userServiceServer) requireStatsViewer(ctx context.Context) error {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Errorf(codes.PermissionDenied, "user-svc: missing authorization metadata")
	}
	values := md.Get("authorization")
	if len(values) == 0 || values[0] == "" {
		return status.Errorf(codes.PermissionDenied, "user-svc: missing authorization metadata")
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	var prev []string
	if s.jwtSecretPrev != "" {
		prev = append(prev, s.jwtSecretPrev)
	}
	claims, err := jwtx.ValidateAccessToken(token, s.jwtSecret, prev...)
	if err != nil {
		return status.Errorf(codes.PermissionDenied, "user-svc: invalid access token")
	}
	if _, ok := statsViewerRoles[claims.Role]; !ok {
		return status.Errorf(codes.PermissionDenied, "user-svc: role not permitted for stats")
	}
	return nil
}

// topNMap 取 map 中 value 最大的前 n 项（并列取键序，保证确定性截断）。
func topNMap(m map[string]int64, n int) map[string]int64 {
	if n <= 0 || len(m) <= n {
		return m
	}
	type kv struct {
		k string
		v int64
	}
	items := make([]kv, 0, len(m))
	for k, v := range m {
		items = append(items, kv{k, v})
	}
	// 稳定排序：value 降序，同 value 按键升序
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].v > items[i].v || (items[j].v == items[i].v && items[j].k < items[i].k) {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
	out := make(map[string]int64, n)
	for _, it := range items[:n] {
		out[it.k] = it.v
	}
	return out
}

// NewServer 装配 gRPC server（拦截器链 + UserService + Health 探针）。
// 返回的 cleanup 由调用方在进程退出前 defer 调用——它等待 Health 轮询协程退出；
// 不得在本函数内 defer（会在返回时立即终止 MySQL 依赖轮询，探针恒为启动瞬间的快照）。
// jwtSecret / jwtSecretPrev 供 GetUserStats 的 GW6 透传验签（U10 ⑥）。
func NewServer(store store.Store, db *sql.DB, validator protovalidate.Validator, jwtSecret, jwtSecretPrev string) (*grpc.Server, func()) {
	// 装配期指标注册校验（grpcx G15）：同名收集器顶替时本包计数器采集端
	// 不可见，与 grpcx 构造器守卫同风格 fail-fast。
	if err := grpcx.ValidateRegistration(); err != nil {
		panic("user-svc: grpcx metrics registration: " + err.Error())
	}
	s := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
		// GC53 gRPC 侧硬化（与 ca-svc 同口径）：入站消息上限 1MB + Keepalive
		// Time 30s / Timeout 10s / MinTime 5s。本服务为 :8081 REST+gRPC 混合端口，
		// 装配层的 http.MaxBytesReader 只覆盖 HTTP/1.1（h2c 上的 gRPC 帧不经该限制），
		// 故 gRPC 侧必须自行设上限，否则落到 grpc-go 默认的 4MB。
		grpc.MaxRecvMsgSize(1024*1024),
		grpc.KeepaliveParams(keepalive.ServerParameters{
			Time:    30 * time.Second,
			Timeout: 10 * time.Second,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime: 5 * time.Second,
		}),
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
	userv1.RegisterUserServiceServer(s, NewUserServiceServer(store, jwtSecret, jwtSecretPrev))

	_, healthCleanup := health.RegisterGRPCHealth(s, health.NewMySQLChecker(db))
	return s, healthCleanup
}
