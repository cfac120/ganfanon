// Package dashboard 承载管理后台五路 Stats 聚合与供应商 Dashboard 的 REST 聚合
// （GW6 / GW7 / GW8 / AD3–AD9 / SP4–SP7）。本文件只做出站 gRPC 连接装配。
package dashboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// StatsService 是五个 Get*Stats 下游的服务名（§2.5 拓扑表）。
// 无 ca-svc：gateway 不发起任何 ca-svc gRPC 调用。
type StatsService string

// 五个 Stats 下游常量。取值与 grpcx 指标标签、下游白名单声明逐字一致。
const (
	StatsOrder    StatsService = "order-svc"
	StatsUser     StatsService = "user-svc"
	StatsProduct  StatsService = "product-svc"
	StatsPayment  StatsService = "payment-svc"
	StatsSourcing StatsService = "sourcing-svc"
)

// statsDialOrder 固定 dial 顺序：部分构造失败时「已打开的前 N 条」才可确定性断言。
var statsDialOrder = []StatsService{StatsOrder, StatsUser, StatsProduct, StatsPayment, StatsSourcing}

// §一弹性汇总表 gateway→5 个 Get*Stats 行：每下游独立熔断实例，
// 连续失败 5 次 → 熔断 30s；单次 3s、最多重试 2 次（五方法均为只读幂等）。
const (
	statsCallTimeout    = 3 * time.Second
	statsMaxRetries     = 2
	statsBreakerFails   = 5
	statsBreakerOpenDur = 30 * time.Second
)

// StatsClients 五个 typed client 与五条独立长连接。
// 字段为窄端口（只暴露 Get*Stats），使聚合层无法误调下游其他方法，
// 同时让组件 05 的单元测试可注入 fake 而不必实现整个生成接口。
type StatsClients struct {
	Order interface {
		GetOrderStats(context.Context, *orderv1.GetOrderStatsRequest, ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error)
	}
	User interface {
		GetUserStats(context.Context, *userv1.GetUserStatsRequest, ...grpc.CallOption) (*userv1.GetUserStatsResponse, error)
	}
	Product interface {
		GetProductStats(context.Context, *productv1.GetProductStatsRequest, ...grpc.CallOption) (*productv1.GetProductStatsResponse, error)
	}
	Payment interface {
		GetPaymentStats(context.Context, *paymentv1.GetPaymentStatsRequest, ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error)
	}
	Sourcing interface {
		GetSourcingStats(context.Context, *sourcingv1.GetSourcingStatsRequest, ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error)
	}

	conns     []*grpc.ClientConn
	closeOnce sync.Once
	closeErr  error
}

// dialStatsConn 是包内 dial 接缝：生产恒为「明文 credentials + otelgrpc + grpcx 标准链」
// 的 grpc.NewClient；单元测试替换它以记录每下游的链参数与长连接、或注入构造失败。
// 真实 client/server 联测（bufconn + 白名单 + JWT metadata）归组件 10。
var dialStatsConn = func(svc StatsService, addr string, opt grpcx.ClientChainOpt, extra ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		// 集群内明文：TLS 只在 Ingress 终止（DP1b / GC40），东西向不配证书。
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(opt)...),
	}
	return grpc.NewClient(addr, append(defaults, extra...)...)
}

// statsChainOpt 单个下游的标准链参数。Breaker 每次调用新建实例——
// 五个下游必须各自独立计数，共享一个实例会让任一下游故障熔断全部五路。
func statsChainOpt(svc StatsService) grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "gateway",
		Downstream:    string(svc),
		Timeout:       statsCallTimeout,
		MaxRetries:    statsMaxRetries,
		Breaker:       grpcx.NewCircuitBreaker(string(svc), statsBreakerFails, statsBreakerOpenDur),
	}
}

// NewStatsClients 装配五条独立长连接与五个 typed client。
// targets 必须恰含五个 StatsService 键；extraDialOpts 仅供测试注入 bufconn context dialer，
// 生产路径始终自行附带明文 credentials 与标准拦截器链。
// 任一下游构造失败即关闭已打开的全部连接后返回错误，不留半装配状态。
func NewStatsClients(targets map[StatsService]string, extraDialOpts ...grpc.DialOption) (*StatsClients, error) {
	for _, svc := range statsDialOrder {
		addr, ok := targets[svc]
		if !ok {
			return nil, fmt.Errorf("stats clients: missing target for %s", svc)
		}
		if strings.TrimSpace(addr) == "" {
			return nil, fmt.Errorf("stats clients: empty target for %s", svc)
		}
	}
	for svc := range targets {
		if !slices.Contains(statsDialOrder, svc) {
			return nil, fmt.Errorf("stats clients: unknown target %q (gateway 只调用五个 Get*Stats 下游)", svc)
		}
	}

	c := &StatsClients{conns: make([]*grpc.ClientConn, 0, len(statsDialOrder))}
	for _, svc := range statsDialOrder {
		conn, err := dialStatsConn(svc, targets[svc], statsChainOpt(svc), extraDialOpts...)
		if err != nil {
			dialErr := fmt.Errorf("stats clients: dial %s: %w", svc, err)
			return nil, errors.Join(dialErr, c.Close())
		}
		c.conns = append(c.conns, conn)
		switch svc {
		case StatsOrder:
			c.Order = orderv1.NewOrderServiceClient(conn)
		case StatsUser:
			c.User = userv1.NewUserServiceClient(conn)
		case StatsProduct:
			c.Product = productv1.NewProductServiceClient(conn)
		case StatsPayment:
			c.Payment = paymentv1.NewPaymentServiceClient(conn)
		case StatsSourcing:
			c.Sourcing = sourcingv1.NewSourcingServiceClient(conn)
		}
	}
	return c, nil
}

// Close 关闭五条长连接，幂等：重复调用返回首次的结果，不再触碰已关闭的连接。
// 关停顺序由 cmd 负责（HTTP 排空 → cancel 根 ctx → 关闭本连接组 → Redis → OTel）。
func (c *StatsClients) Close() error {
	c.closeOnce.Do(func() {
		errs := make([]error, 0, len(c.conns))
		for _, conn := range c.conns {
			if err := conn.Close(); err != nil {
				errs = append(errs, fmt.Errorf("stats clients: close %s: %w", conn.Target(), err))
			}
		}
		c.closeErr = errors.Join(errs...)
	})
	return c.closeErr
}