package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"
)

const categoriesBody = `[{"id":"1","code":"porcelain","name":"Porcelain"},{"id":"2","code":"stoneware","name":"Stoneware"}]`

// enrichStats 构造带区域/品类维度的 order 与 product 卡片。
func enrichStats(regionIDs []uint32) *StatsClients {
	stats, _, _ := okStats()
	byRegion := make([]*orderv1.RegionStats, 0, len(regionIDs))
	for _, id := range regionIDs {
		byRegion = append(byRegion, &orderv1.RegionStats{
			RegionId: id, OrderCount: 3,
			TotalAmount: &commonv1.Money{Amount: "100.00", CurrencyCode: "USD"},
		})
	}
	stats.Order = fakeOrder{func(context.Context, *orderv1.GetOrderStatsRequest, ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
		return &orderv1.GetOrderStatsResponse{
			TotalOrders: 9,
			ByRegion:    byRegion,
			ByCategory: []*orderv1.CategoryStats{
				{Category: "porcelain", OrderCount: 4, TotalAmount: &commonv1.Money{Amount: "40.00", CurrencyCode: "USD"}},
				{Category: "unknown-code", OrderCount: 5},
			},
			TotalRevenue: &commonv1.Money{Amount: "90.00", CurrencyCode: "USD"},
		}, nil
	}}
	stats.Product = fakeProduct{func(context.Context, *productv1.GetProductStatsRequest, ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
		return &productv1.GetProductStatsResponse{
			TotalProducts:        2,
			CategoryDistribution: map[string]int64{"porcelain": 1, "unknown-code": 1},
		}, nil
	}}
	return stats
}

func categoriesREST(body string, err error) *fakeREST {
	return &fakeREST{fn: func(_ context.Context, service, method, path, _ string, _ url.Values) (*http.Response, error) {
		if service != "product-svc" || path != "/api/v1/categories" || method != http.MethodGet {
			return nil, errors.New("unexpected REST call: " + service + " " + method + " " + path)
		}
		if err != nil {
			return nil, err
		}
		return jsonResponse(http.StatusOK, body), nil
	}}
}

func TestEnrichForSSR_RegionNames(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	a, err := NewAggregator(enrichStats([]uint32{1, 9}), categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	cards := a.Aggregate(ctx, "tok", Query{})
	view := a.EnrichForSSR(ctx, "tok", cards)

	require.Len(t, view.Regions, 2)
	assert.Equal(t, uint32(1), view.Regions[0].RegionID)
	assert.NotEmpty(t, view.Regions[0].RegionName)
	assert.Equal(t, "100.00", view.Regions[0].TotalAmount)
	assert.Equal(t, "USD", view.Regions[0].CurrencyCode)
	assert.Empty(t, obs.FilterLevelExact(zapcore.WarnLevel).All(), "合法区域不得 WARN")
}

func TestEnrichForSSR_DirtyRegionSkipped(t *testing.T) {
	obs := testutil.ObserverLogger(t)
	// 0 / 10 / 264 均为脏值：264 若先窄化 int8 会变成 8 而蒙混过关（LO1）。
	a, err := NewAggregator(enrichStats([]uint32{0, 10, 264, 2}), categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	view := a.EnrichForSSR(ctx, "tok", a.Aggregate(ctx, "tok", Query{}))

	require.Len(t, view.Regions, 1, "脏值行必须跳过，只留 region_id=2")
	assert.Equal(t, uint32(2), view.Regions[0].RegionID)
	assert.Len(t, obs.FilterLevelExact(zapcore.WarnLevel).All(), 3, "每个脏值各一条 WARN")
	assert.NotNil(t, view.Cards.Order, "脏值不得把整卡置失败")
}

func TestEnrichForSSR_CategoryNames(t *testing.T) {
	testutil.ObserverLogger(t)
	a, err := NewAggregator(enrichStats([]uint32{1}), categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	view := a.EnrichForSSR(ctx, "tok", a.Aggregate(ctx, "tok", Query{}))

	byCode := make(map[string]CategoryRow)
	for _, r := range view.OrderCategories {
		byCode[r.Code] = r
	}
	require.Len(t, byCode, 2)
	assert.Equal(t, "Porcelain", byCode["porcelain"].Name)
	assert.Equal(t, "unknown-code", byCode["unknown-code"].Name, "名录缺项回退 code")
	assert.Equal(t, int64(4), byCode["porcelain"].OrderCount)

	prodByCode := make(map[string]CategoryCount)
	for _, r := range view.ProductCategories {
		prodByCode[r.Code] = r
	}
	assert.Equal(t, "Porcelain", prodByCode["porcelain"].Name)
	assert.Equal(t, int64(1), prodByCode["porcelain"].Count)
}

func TestEnrichForSSR_CategoryFetchFailureFallsBackToCode(t *testing.T) {
	testutil.ObserverLogger(t)
	a, err := NewAggregator(enrichStats([]uint32{1}), categoriesREST("", apperr.ErrUpstreamUnavailable))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	cards := a.Aggregate(ctx, "tok", Query{})
	view := a.EnrichForSSR(ctx, "tok", cards)

	require.NotEmpty(t, view.OrderCategories)
	for _, r := range view.OrderCategories {
		assert.Equal(t, r.Code, r.Name, "取数失败只回退 code")
	}
	assert.NotNil(t, view.Cards.Product, "品类取数失败不得把整卡置失败")
	assert.False(t, view.Degraded["product"])
}

func TestEnrichForSSR_DoesNotMutateRawCards(t *testing.T) {
	testutil.ObserverLogger(t)
	a, err := NewAggregator(enrichStats([]uint32{1}), categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	cards := a.Aggregate(ctx, "tok", Query{})
	before := string(cards.Order)
	view := a.EnrichForSSR(ctx, "tok", cards)

	assert.Equal(t, before, string(view.Cards.Order), "原始 JSON 卡片不得被改写")
	assert.NotContains(t, before, "region_name", "原始卡片不得出现额外 region_name 字段")
	assert.Equal(t, before, string(cards.Order))
}

func TestEnrichForSSR_SharesPageDeadline(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := categoriesREST(categoriesBody, nil)
	a, err := NewAggregator(enrichStats([]uint32{1}), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	a.EnrichForSSR(ctx, "tok", a.Aggregate(ctx, "tok", Query{}))

	calls := rest.recorded()
	require.Len(t, calls, 1)
	assert.True(t, calls[0].deadline, "品类取数必须沿用调用方传入的页面 ctx 预算")
	assert.Equal(t, "tok", calls[0].bearer, "以终端用户 JWT 调用")
	assert.NoError(t, calls[0].ctxErr)
}

func TestEnrichForSSR_UserRegionDistributionNotRemapped(t *testing.T) {
	testutil.ObserverLogger(t)
	stats := enrichStats([]uint32{1})
	stats.User = fakeUser{func(context.Context, *userv1.GetUserStatsRequest, ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
		return &userv1.GetUserStatsResponse{RegionDistribution: map[string]int64{"East Asia": 4}}, nil
	}}
	a, err := NewAggregator(stats, categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	cards := a.Aggregate(ctx, "tok", Query{})
	view := a.EnrichForSSR(ctx, "tok", cards)
	assert.Equal(t, string(cards.User), string(view.Cards.User), "已按区域名返回，不二次映射")
	assert.Contains(t, string(view.Cards.User), "East Asia")
}

func TestEnrichForSSR_DegradedCards(t *testing.T) {
	testutil.ObserverLogger(t)
	stats := enrichStats([]uint32{1})
	stats.Payment = fakePayment{func(context.Context, *paymentv1.GetPaymentStatsRequest, ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
		return nil, errors.New("down")
	}}
	a, err := NewAggregator(stats, categoriesREST(categoriesBody, nil))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	view := a.EnrichForSSR(ctx, "tok", a.Aggregate(ctx, "tok", Query{}))
	assert.True(t, view.Degraded["payment"])
	assert.False(t, view.Degraded["order"])
	assert.Nil(t, view.Cards.Payment)
}

// defaultPageBudget 是测试用页面预算（生产由 cmd 以 UPSTREAM_TIMEOUT 派生）。
const defaultPageBudget = 25 * time.Second
