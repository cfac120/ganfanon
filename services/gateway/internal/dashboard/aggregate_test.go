package dashboard

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// seenCall 记录单次 Stats 调用收到的 ctx 与请求。
type seenCall struct {
	md        metadata.MD
	retryable bool
	timeRange *commonv1.TimeRange
	options   *commonv1.StatsOptions
}

// okStats 构造五路全部成功的 StatsClients，并记录每路收到的 ctx / 请求。
func okStats() (*StatsClients, *[]seenCall, *sync.Mutex) {
	var mu sync.Mutex
	seen := make([]seenCall, 0, 5)
	record := func(ctx context.Context, tr *commonv1.TimeRange, op *commonv1.StatsOptions) {
		md, _ := metadata.FromOutgoingContext(ctx)
		mu.Lock()
		seen = append(seen, seenCall{md: md, retryable: grpcx.IsRetryable(ctx), timeRange: tr, options: op})
		mu.Unlock()
	}
	return &StatsClients{
		Order: fakeOrder{func(ctx context.Context, r *orderv1.GetOrderStatsRequest, _ ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
			record(ctx, r.GetTimeRange(), r.GetOptions())
			return &orderv1.GetOrderStatsResponse{TotalOrders: 12}, nil
		}},
		User: fakeUser{func(ctx context.Context, r *userv1.GetUserStatsRequest, _ ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
			record(ctx, r.GetTimeRange(), r.GetOptions())
			return &userv1.GetUserStatsResponse{TotalUsers: 30}, nil
		}},
		Product: fakeProduct{func(ctx context.Context, r *productv1.GetProductStatsRequest, _ ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
			record(ctx, r.GetTimeRange(), r.GetOptions())
			return &productv1.GetProductStatsResponse{TotalProducts: 8}, nil
		}},
		Payment: fakePayment{func(ctx context.Context, r *paymentv1.GetPaymentStatsRequest, _ ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
			record(ctx, r.GetTimeRange(), r.GetOptions())
			return &paymentv1.GetPaymentStatsResponse{TotalTransactions: 4}, nil
		}},
		Sourcing: fakeSourcing{func(ctx context.Context, r *sourcingv1.GetSourcingStatsRequest, _ ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error) {
			record(ctx, r.GetTimeRange(), r.GetOptions())
			return &sourcingv1.GetSourcingStatsResponse{TotalAuctions: 6}, nil
		}},
	}, &seen, &mu
}

func TestNewAggregator_RequiresDeps(t *testing.T) {
	_, err := NewAggregator(nil, &fakeREST{})
	assert.Error(t, err)
	stats, _, _ := okStats()
	_, err = NewAggregator(stats, nil)
	assert.Error(t, err)
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)
	require.NotNil(t, a)
}

func TestAggregate_AllSuccess(t *testing.T) {
	testutil.ObserverLogger(t)
	stats, seen, mu := okStats()
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)

	q, appErr := ParseQuery(map[string][]string{
		"start_time": {"2026-01-01T00:00:00Z"},
		"end_time":   {"2026-02-01T00:00:00Z"},
		"top_n":      {"7"},
	})
	require.Nil(t, appErr)
	cards := a.Aggregate(context.Background(), "terminal-token", q)

	for name, raw := range map[string]json.RawMessage{
		"order": cards.Order, "user": cards.User, "product": cards.Product,
		"payment": cards.Payment, "sourcing": cards.Sourcing,
	} {
		require.NotNil(t, raw, "%s 卡片不得为 null", name)
		var obj map[string]any
		require.NoError(t, json.Unmarshal(raw, &obj))
		assert.NotEmpty(t, obj)
	}
	// protojson UseProtoNames：snake_case 字段名；EmitUnpopulated：零值字段也出现。
	var order map[string]any
	require.NoError(t, json.Unmarshal(cards.Order, &order))
	assert.Equal(t, "12", order["total_orders"], "int64 经 protojson 为字符串")
	assert.Contains(t, order, "status_distribution")
	assert.Contains(t, order, "by_region")
	assert.Contains(t, order, "total_revenue")

	assert.Nil(t, cards.OrderError)
	assert.Nil(t, cards.PaymentError)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, *seen, 5)
	for _, s := range *seen {
		assert.Equal(t, []string{"Bearer terminal-token"}, s.md.Get("authorization"), "必须透传终端用户 JWT")
		assert.True(t, s.retryable, "五路均标记 grpcx.WithRetryable")
		require.NotNil(t, s.timeRange)
		assert.Equal(t, int64(1767225600), s.timeRange.GetStartTime().AsTime().Unix())
		assert.Equal(t, int64(1769904000), s.timeRange.GetEndTime().AsTime().Unix())
		assert.Equal(t, int32(7), s.options.GetTopN())
	}
}

// TestAggregate_ParallelStart 用 synctest 假时钟驱动 barrier：
// 用例内 time.After(3s) 守护在假时钟下瞬时判定，不消耗真实时间（GR106）。
func TestAggregate_ParallelStart(t *testing.T) {
	synctest.Test(t, aggregateParallelStart)
}

func aggregateParallelStart(t *testing.T) {
	testutil.ObserverLogger(t)
	const n = 5
	started := make(chan struct{}, n)
	release := make(chan struct{})
	hit := func(ctx context.Context) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-time.After(3 * time.Second):
			return status.Error(codes.DeadlineExceeded, "barrier timeout: 调用被串行化")
		}
	}
	stats := &StatsClients{
		Order: fakeOrder{func(ctx context.Context, _ *orderv1.GetOrderStatsRequest, _ ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
			if err := hit(ctx); err != nil {
				return nil, err
			}
			return &orderv1.GetOrderStatsResponse{TotalOrders: 1}, nil
		}},
		User: fakeUser{func(ctx context.Context, _ *userv1.GetUserStatsRequest, _ ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
			if err := hit(ctx); err != nil {
				return nil, err
			}
			return &userv1.GetUserStatsResponse{TotalUsers: 1}, nil
		}},
		Product: fakeProduct{func(ctx context.Context, _ *productv1.GetProductStatsRequest, _ ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
			if err := hit(ctx); err != nil {
				return nil, err
			}
			return &productv1.GetProductStatsResponse{TotalProducts: 1}, nil
		}},
		Payment: fakePayment{func(ctx context.Context, _ *paymentv1.GetPaymentStatsRequest, _ ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
			if err := hit(ctx); err != nil {
				return nil, err
			}
			return &paymentv1.GetPaymentStatsResponse{TotalTransactions: 1}, nil
		}},
		Sourcing: fakeSourcing{func(ctx context.Context, _ *sourcingv1.GetSourcingStatsRequest, _ ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error) {
			if err := hit(ctx); err != nil {
				return nil, err
			}
			return &sourcingv1.GetSourcingStatsResponse{TotalAuctions: 1}, nil
		}},
	}
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)

	done := make(chan CardSet, 1)
	go func() { done <- a.Aggregate(context.Background(), "tok", Query{}) }()
	for range n {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("五路未同时开始：Aggregate 被串行化")
		}
	}
	close(release)
	cards := <-done
	assert.NotNil(t, cards.Order)
	assert.NotNil(t, cards.Sourcing)
}

// TestAggregate_SingleFailureDoesNotCancelOthers 同样用假时钟推进 80ms 慢调用，
// 避免 -race 下靠墙上时钟判定「payment 首错不取消其余四路」（GR106）。
func TestAggregate_SingleFailureDoesNotCancelOthers(t *testing.T) {
	synctest.Test(t, aggregateSingleFailureDoesNotCancelOthers)
}

func aggregateSingleFailureDoesNotCancelOthers(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	// 其余四路刻意观察 ctx：若用 errgroup.WithContext，payment 首错会取消它们，
	// 四卡随之变 null——这正是 GW8 禁止的「一个服务故障拖垮整页」。
	slow := func(ctx context.Context) error {
		select {
		case <-time.After(80 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	stats := &StatsClients{
		Order: fakeOrder{func(ctx context.Context, _ *orderv1.GetOrderStatsRequest, _ ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
			if err := slow(ctx); err != nil {
				return nil, err
			}
			return &orderv1.GetOrderStatsResponse{TotalOrders: 1}, nil
		}},
		User: fakeUser{func(ctx context.Context, _ *userv1.GetUserStatsRequest, _ ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
			if err := slow(ctx); err != nil {
				return nil, err
			}
			return &userv1.GetUserStatsResponse{TotalUsers: 1}, nil
		}},
		Product: fakeProduct{func(ctx context.Context, _ *productv1.GetProductStatsRequest, _ ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
			if err := slow(ctx); err != nil {
				return nil, err
			}
			return &productv1.GetProductStatsResponse{TotalProducts: 1}, nil
		}},
		Payment: fakePayment{func(context.Context, *paymentv1.GetPaymentStatsRequest, ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
			return nil, status.Error(codes.Unavailable, "payment down")
		}},
		Sourcing: fakeSourcing{func(ctx context.Context, _ *sourcingv1.GetSourcingStatsRequest, _ ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error) {
			if err := slow(ctx); err != nil {
				return nil, err
			}
			return &sourcingv1.GetSourcingStatsResponse{TotalAuctions: 1}, nil
		}},
	}
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)
	cards := a.Aggregate(context.Background(), "tok", Query{})

	assert.Nil(t, cards.Payment, "失败卡必须是 JSON null 而非 {}")
	require.NotNil(t, cards.PaymentError)
	assert.Equal(t, 50300, cards.PaymentError.Code)
	assert.Equal(t, "service unavailable", cards.PaymentError.Message)
	for name, raw := range map[string]json.RawMessage{
		"order": cards.Order, "user": cards.User, "product": cards.Product, "sourcing": cards.Sourcing,
	} {
		assert.NotNil(t, raw, "%s 不得被 payment 失败取消", name)
	}
	assert.Empty(t, obs.FilterField(zap.String("action", "stats_fallback")).All(),
		"Unavailable 是已登记码，fellBack=false 不落兜底审计")

	// JSON 形态：null 而非 {}，_error 只含 code/message。
	raw, err := json.Marshal(cards)
	require.NoError(t, err)
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &envelope))
	assert.Equal(t, "null", string(envelope["payment"]))
	var cardErr map[string]any
	require.NoError(t, json.Unmarshal(envelope["payment_error"], &cardErr))
	assert.Len(t, cardErr, 2)
	assert.Contains(t, cardErr, "code")
	assert.Contains(t, cardErr, "message")
	assert.NotContains(t, envelope, "order_error")
}

func TestAggregate_ErrorMappingAndFallbackAudit(t *testing.T) {
	tests := []struct {
		name         string
		code         codes.Code
		wantCode     int
		wantFallback bool
	}{
		{name: "PermissionDenied", code: codes.PermissionDenied, wantCode: 40300},
		{name: "Unauthenticated", code: codes.Unauthenticated, wantCode: 40100},
		{name: "DeadlineExceeded", code: codes.DeadlineExceeded, wantCode: 50400},
		{name: "Unavailable", code: codes.Unavailable, wantCode: 50300},
		{name: "InvalidArgument", code: codes.InvalidArgument, wantCode: 40001},
		{name: "Internal", code: codes.Internal, wantCode: 50000},
		{name: "Unknown 兜底", code: codes.Unknown, wantCode: 50000, wantFallback: true},
		// Unimplemented 已登记于 grpcCodeToHTTPDirect（无哨兵），fellBack=false，不落兜底审计。
		{name: "Unimplemented 已登记不兜底", code: codes.Unimplemented, wantCode: 50000},
		{name: "AlreadyExists 未登记兜底", code: codes.AlreadyExists, wantCode: 50000, wantFallback: true},
		{name: "Canceled 未登记兜底", code: codes.Canceled, wantCode: 50000, wantFallback: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := testutil.ObserverLogger(t)
			stats, _, _ := okStats()
			stats.Order = fakeOrder{func(context.Context, *orderv1.GetOrderStatsRequest, ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
				return nil, status.Error(tt.code, "boom")
			}}
			a, err := NewAggregator(stats, &fakeREST{})
			require.NoError(t, err)
			cards := a.Aggregate(context.Background(), "tok", Query{})

			assert.Nil(t, cards.Order)
			require.NotNil(t, cards.OrderError)
			assert.Equal(t, tt.wantCode, cards.OrderError.Code)
			entries := obs.FilterField(zap.String("action", "stats_fallback")).All()
			if tt.wantFallback {
				require.Len(t, entries, 1)
				assert.Equal(t, "failed", testutil.AuditField(entries[0], "result"))
				assert.Equal(t, "-", testutil.AuditField(entries[0], "resource"))
				assert.Equal(t, "-", testutil.AuditField(entries[0], "user_id"))
				assert.NotEmpty(t, entries[0].ContextMap()["error"], "必须附原始 error")
			} else {
				assert.Empty(t, entries)
			}
			// 其余四卡不受影响，整页仍可 200 渲染。
			assert.NotNil(t, cards.User)
			assert.NotNil(t, cards.Payment)
		})
	}
}

func TestAggregate_AllFailStillReturnsCardSet(t *testing.T) {
	testutil.ObserverLogger(t)
	failing := status.Error(codes.Unavailable, "all down")
	stats := &StatsClients{
		Order: fakeOrder{func(context.Context, *orderv1.GetOrderStatsRequest, ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
			return nil, failing
		}},
		User: fakeUser{func(context.Context, *userv1.GetUserStatsRequest, ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
			return nil, failing
		}},
		Product: fakeProduct{func(context.Context, *productv1.GetProductStatsRequest, ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
			return nil, failing
		}},
		Payment: fakePayment{func(context.Context, *paymentv1.GetPaymentStatsRequest, ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
			return nil, failing
		}},
		Sourcing: fakeSourcing{func(context.Context, *sourcingv1.GetSourcingStatsRequest, ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error) {
			return nil, failing
		}},
	}
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)
	cards := a.Aggregate(context.Background(), "tok", Query{})
	raw, err := json.Marshal(cards)
	require.NoError(t, err)
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &envelope))
	for _, k := range []string{"order", "user", "product", "payment", "sourcing"} {
		assert.Equal(t, "null", string(envelope[k]), k)
		assert.Contains(t, envelope, k+"_error")
	}
}

func TestAggregate_CanceledContext(t *testing.T) {
	testutil.ObserverLogger(t)
	stats, _, _ := okStats()
	stats.Order = fakeOrder{func(ctx context.Context, _ *orderv1.GetOrderStatsRequest, _ ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
		return nil, ctx.Err()
	}}
	a, err := NewAggregator(stats, &fakeREST{})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cards := a.Aggregate(ctx, "tok", Query{})
	assert.Nil(t, cards.Order)
	require.NotNil(t, cards.OrderError)
}
