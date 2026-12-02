package dashboard

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/cfac120/ganfanon/services/gateway/internal/auth"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// L18 gateway 组的兜底审计 action（GW16⑤ / E11）。
const (
	ActionStatsFallback = "stats_fallback"
	ResultFailed        = "failed"
	auditResourceNone   = "-"
	auditUserAnonymous  = "-"
)

// statsMarshaler 保留 proto 字段全集与零值：UseProtoNames 输出 snake_case（与 §九 /
// 前端契约同名），EmitUnpopulated 让缺省维度也出现，前端不必区分「零」与「缺失」。
var statsMarshaler = protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}

// Aggregator 持有五路 Stats 长连接与共享出站 REST 客户端。
// 不读 env、不另建页面总预算：全部主动取数沿用调用方传入的 ctx（GW9 / GC43）。
type Aggregator struct {
	stats *StatsClients
	rest  RESTFetcher
}

// NewAggregator 校验依赖齐备，缺失即装配期 error 供 cmd fail-fast。
func NewAggregator(stats *StatsClients, rest RESTFetcher) (*Aggregator, error) {
	if stats == nil {
		return nil, errors.New("dashboard: NewAggregator 需要 StatsClients")
	}
	if rest == nil {
		return nil, errors.New("dashboard: NewAggregator 需要 RESTFetcher")
	}
	return &Aggregator{stats: stats, rest: rest}, nil
}

// cardResult 是单路的私有结果槽：五个 goroutine 各写互不重叠的切片元素，无需加锁。
type cardResult struct {
	raw json.RawMessage
	err *CardError
}

// Aggregate 并行调五个 Get*Stats，按卡片独立降级（GW6 / GW8）。
//
// 用**零值** errgroup.Group：closure 各自收错并返回 nil，首错不得取消其余四路
// （errgroup.WithContext 会让一个服务故障拖垮整页，正是 GW8 禁止的形态）。
// 五路一律透传终端用户 JWT 并标记 grpcx.WithRetryable；重试只经公共链，此处不手写。
func (a *Aggregator) Aggregate(ctx context.Context, bearer string, q Query) CardSet {
	callCtx := grpcx.WithRetryable(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+bearer))
	tr, op := q.timeRange(), q.options()
	results := make([]cardResult, 5)

	var g errgroup.Group
	g.Go(func() error {
		results[0] = collectCard(callCtx, func(c context.Context) (proto.Message, error) {
			return a.stats.Order.GetOrderStats(c, &orderv1.GetOrderStatsRequest{TimeRange: tr, Options: op})
		})
		return nil
	})
	g.Go(func() error {
		results[1] = collectCard(callCtx, func(c context.Context) (proto.Message, error) {
			return a.stats.User.GetUserStats(c, &userv1.GetUserStatsRequest{TimeRange: tr, Options: op})
		})
		return nil
	})
	g.Go(func() error {
		results[2] = collectCard(callCtx, func(c context.Context) (proto.Message, error) {
			return a.stats.Product.GetProductStats(c, &productv1.GetProductStatsRequest{TimeRange: tr, Options: op})
		})
		return nil
	})
	g.Go(func() error {
		results[3] = collectCard(callCtx, func(c context.Context) (proto.Message, error) {
			return a.stats.Payment.GetPaymentStats(c, &paymentv1.GetPaymentStatsRequest{TimeRange: tr, Options: op})
		})
		return nil
	})
	g.Go(func() error {
		results[4] = collectCard(callCtx, func(c context.Context) (proto.Message, error) {
			return a.stats.Sourcing.GetSourcingStats(c, &sourcingv1.GetSourcingStatsRequest{TimeRange: tr, Options: op})
		})
		return nil
	})
	_ = g.Wait() // closure 恒返回 nil，Wait 只用于汇合

	return CardSet{
		Order: results[0].raw, OrderError: results[0].err,
		User: results[1].raw, UserError: results[1].err,
		Product: results[2].raw, ProductError: results[2].err,
		Payment: results[3].raw, PaymentError: results[3].err,
		Sourcing: results[4].raw, SourcingError: results[4].err,
	}
}

// collectCard 执行单路调用并归一为「原始 JSON 卡片」或「同键 _error」。
// 每个错误都经 apperr.FromGRPCErrorWithFallback；fellBack=true 才落 stats_fallback
// WARN 审计并附原始 error（已登记码不写兜底审计，避免刷屏）。
func collectCard(ctx context.Context, call func(context.Context) (proto.Message, error)) cardResult {
	resp, err := call(ctx)
	if err != nil {
		appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
		if fellBack {
			logger.AuditFailureWithFields(logger.LFromContext(ctx),
				auth.ActorFromCtx(ctx), ActionStatsFallback, auditResourceNone, ResultFailed,
				zap.Error(err))
		}
		return cardResult{err: &CardError{Code: appErr.Code, Message: appErr.Message}}
	}
	raw, marshalErr := statsMarshaler.Marshal(resp)
	if marshalErr != nil {
		// 序列化失败属服务端内部问题，不得伪装成上游业务错误。
		logger.LFromContext(ctx).Warn("dashboard: marshal stats card failed", zap.Error(marshalErr))
		return cardResult{err: &CardError{Code: apperr.ErrInternal.Code, Message: apperr.ErrInternal.Message}}
	}
	return cardResult{raw: raw}
}
