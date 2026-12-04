package integration

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/gateway/internal/dashboard"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// statsSeen 记录服务端看到的 caller 与终端 JWT。
type statsSeen struct {
	mu     sync.Mutex
	caller []string
	auth   []string
}

func (s *statsSeen) record(ctx context.Context) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.caller = append(s.caller, strings.Join(md.Get("x-caller-service"), ","))
	s.auth = append(s.auth, strings.Join(md.Get("authorization"), ","))
}

type orderStatsServer struct {
	orderv1.UnimplementedOrderServiceServer
	seen *statsSeen
	err  error
}

func (s *orderStatsServer) GetOrderStats(ctx context.Context, _ *orderv1.GetOrderStatsRequest) (*orderv1.GetOrderStatsResponse, error) {
	s.seen.record(ctx)
	if s.err != nil {
		return nil, s.err
	}
	return &orderv1.GetOrderStatsResponse{TotalOrders: 12}, nil
}

type userStatsServer struct {
	userv1.UnimplementedUserServiceServer
	seen *statsSeen
}

func (s *userStatsServer) GetUserStats(ctx context.Context, _ *userv1.GetUserStatsRequest) (*userv1.GetUserStatsResponse, error) {
	s.seen.record(ctx)
	return &userv1.GetUserStatsResponse{TotalUsers: 30}, nil
}

type productStatsServer struct {
	productv1.UnimplementedProductServiceServer
	seen *statsSeen
}

func (s *productStatsServer) GetProductStats(ctx context.Context, _ *productv1.GetProductStatsRequest) (*productv1.GetProductStatsResponse, error) {
	s.seen.record(ctx)
	return &productv1.GetProductStatsResponse{TotalProducts: 8}, nil
}

type paymentStatsServer struct {
	paymentv1.UnimplementedPaymentServiceServer
	seen *statsSeen
	err  error
}

func (s *paymentStatsServer) GetPaymentStats(ctx context.Context, _ *paymentv1.GetPaymentStatsRequest) (*paymentv1.GetPaymentStatsResponse, error) {
	s.seen.record(ctx)
	if s.err != nil {
		return nil, s.err
	}
	return &paymentv1.GetPaymentStatsResponse{TotalTransactions: 4}, nil
}

type sourcingStatsServer struct {
	sourcingv1.UnimplementedSourcingServiceServer
	seen *statsSeen
}

func (s *sourcingStatsServer) GetSourcingStats(ctx context.Context, _ *sourcingv1.GetSourcingStatsRequest) (*sourcingv1.GetSourcingStatsResponse, error) {
	s.seen.record(ctx)
	return &sourcingv1.GetSourcingStatsResponse{TotalAuctions: 6}, nil
}

// newBufconnStats 起五个进程内 gRPC server，装**真实** grpcx 标准 server 链与白名单。
func newBufconnStats(t *testing.T, allowedCallers []string, paymentErr error) (map[dashboard.StatsService]string, grpc.DialOption, *statsSeen) {
	t.Helper()
	seen := &statsSeen{}
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)

	targets := map[dashboard.StatsService]string{}
	var dialers []func(context.Context, string) (net.Conn, error)
	register := func(svc dashboard.StatsService, reg func(*grpc.Server)) {
		lis := bufconn.Listen(1 << 20)
		srv := grpc.NewServer(grpc.ChainUnaryInterceptor(grpcx.NewServerUnaryInterceptors(allowedCallers, validator)...))
		reg(srv)
		go func() { _ = srv.Serve(lis) }()
		t.Cleanup(func() { srv.Stop(); _ = lis.Close() })
		targets[svc] = "passthrough:///bufnet-" + string(svc)
		dialers = append(dialers, func(context.Context, string) (net.Conn, error) { return lis.Dial() })
	}
	register(dashboard.StatsOrder, func(s *grpc.Server) {
		orderv1.RegisterOrderServiceServer(s, &orderStatsServer{seen: seen})
	})
	register(dashboard.StatsUser, func(s *grpc.Server) { userv1.RegisterUserServiceServer(s, &userStatsServer{seen: seen}) })
	register(dashboard.StatsProduct, func(s *grpc.Server) {
		productv1.RegisterProductServiceServer(s, &productStatsServer{seen: seen})
	})
	register(dashboard.StatsPayment, func(s *grpc.Server) {
		paymentv1.RegisterPaymentServiceServer(s, &paymentStatsServer{seen: seen, err: paymentErr})
	})
	register(dashboard.StatsSourcing, func(s *grpc.Server) {
		sourcingv1.RegisterSourcingServiceServer(s, &sourcingStatsServer{seen: seen})
	})

	// 五个 bufconn listener 各自独立：按目标名分派到对应 listener。
	byName := map[string]func(context.Context, string) (net.Conn, error){}
	i := 0
	for _, svc := range []dashboard.StatsService{dashboard.StatsOrder, dashboard.StatsUser, dashboard.StatsProduct, dashboard.StatsPayment, dashboard.StatsSourcing} {
		byName["bufnet-"+string(svc)] = dialers[i]
		i++
	}
	dial := grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
		name := strings.TrimPrefix(addr, "passthrough:///")
		if fn, ok := byName[name]; ok {
			return fn(ctx, addr)
		}
		return nil, status.Error(codes.Unavailable, "unknown bufconn target "+addr)
	})
	return targets, dial, seen
}

// TestDashboardPartialFailure 必测⑧：一个 Stats 服务 Unavailable，其余正常，整页 200。
func TestDashboardPartialFailure(t *testing.T) {
	targets, dial, _ := newBufconnStats(t, []string{"gateway"}, status.Error(codes.Unavailable, "payment down"))
	opt := defaultOptions()
	opt.statsTargets, opt.statsDialer = targets, dial
	g := newTestGateway(t, opt)

	tok := token(t, "sales-1", jwtx.RoleSales)
	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/dashboard"), tok))
	require.Equal(t, http.StatusOK, w.Code, "单服务失败不拖垮整页")
	body := jsonBody(t, w.Body.Bytes())
	assert.Nil(t, body["payment"], "失败卡必须是 null 而非 {}")
	for _, k := range []string{"order", "user", "product", "sourcing"} {
		assert.NotNil(t, body[k], "%s 卡片仍有数据", k)
	}
	perr, ok := body["payment_error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(50300), perr["code"])

	// HTML 表示对应卡显示 "—"。
	req := withBearer(request(http.MethodGet, "/api/v1/dashboard"), tok)
	req.Header.Set("Accept", "text/html")
	w = g.do(t, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `data-card="payment"`)
	assert.Contains(t, w.Body.String(), "—")
}

// TestStatsIdentityAndWhitelist 必测⑨：真实 NewStatsClients + bufconn + 真实标准 server 链。
func TestStatsIdentityAndWhitelist(t *testing.T) {
	targets, dial, seen := newBufconnStats(t, []string{"gateway"}, nil)
	opt := defaultOptions()
	opt.statsTargets, opt.statsDialer = targets, dial
	g := newTestGateway(t, opt)

	tok := token(t, "sales-identity", jwtx.RoleSales)
	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/dashboard"), tok))
	require.Equal(t, http.StatusOK, w.Code)

	seen.mu.Lock()
	defer seen.mu.Unlock()
	require.Len(t, seen.caller, 5, "五路都到达服务端")
	for _, c := range seen.caller {
		assert.Equal(t, "gateway", c, "x-caller-service 必须是 gateway")
	}
	for _, a := range seen.auth {
		assert.Equal(t, "Bearer "+tok, a, "五路透传同一终端 JWT（销售 token 不被替换）")
	}
}

// TestStatsWhitelistRejectsOtherCaller 非白名单 caller 被真实 server 链拒绝。
func TestStatsWhitelistRejectsOtherCaller(t *testing.T) {
	targets, dial, _ := newBufconnStats(t, []string{"gateway"}, nil)
	clients, err := dashboard.NewStatsClients(targets, dial)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clients.Close() })

	// 用不带 x-caller-service 的裸连接调用：标准链的 ServiceAuthInterceptor 必拒。
	raw, err := grpc.NewClient(targets[dashboard.StatsOrder],
		grpc.WithTransportCredentials(insecure.NewCredentials()), dial)
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	_, err = orderv1.NewOrderServiceClient(raw).GetOrderStats(context.Background(), &orderv1.GetOrderStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

// TestStatsRolesRejected customer/supplier token 不得取统计（G16 StatsViewerRoles）。
func TestStatsRolesRejected(t *testing.T) {
	targets, dial, _ := newBufconnStats(t, []string{"gateway"}, nil)
	opt := defaultOptions()
	opt.statsTargets, opt.statsDialer = targets, dial
	g := newTestGateway(t, opt)

	// gateway 本层 M5 先拒（dashboard 角色集为 S/I/A/SA）。
	tok := token(t, "cust-1", jwtx.RoleCustomer)
	w := g.do(t, withBearer(request(http.MethodGet, "/api/v1/dashboard"), tok))
	require.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, w.Body.String(), `"code":40300`)
}
