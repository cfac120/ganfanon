package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	sourcingv1 "github.com/cfac120/ganfanon/proto/gen/go/sourcing/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"google.golang.org/grpc"
)

// 五个 typed fake：只实现窄端口的唯一方法，签名与生成接口逐字一致。
type fakeOrder struct {
	fn func(context.Context, *orderv1.GetOrderStatsRequest, ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error)
}

func (f fakeOrder) GetOrderStats(ctx context.Context, r *orderv1.GetOrderStatsRequest, o ...grpc.CallOption) (*orderv1.GetOrderStatsResponse, error) {
	return f.fn(ctx, r, o...)
}

type fakeUser struct {
	fn func(context.Context, *userv1.GetUserStatsRequest, ...grpc.CallOption) (*userv1.GetUserStatsResponse, error)
}

func (f fakeUser) GetUserStats(ctx context.Context, r *userv1.GetUserStatsRequest, o ...grpc.CallOption) (*userv1.GetUserStatsResponse, error) {
	return f.fn(ctx, r, o...)
}

type fakeProduct struct {
	fn func(context.Context, *productv1.GetProductStatsRequest, ...grpc.CallOption) (*productv1.GetProductStatsResponse, error)
}

func (f fakeProduct) GetProductStats(ctx context.Context, r *productv1.GetProductStatsRequest, o ...grpc.CallOption) (*productv1.GetProductStatsResponse, error) {
	return f.fn(ctx, r, o...)
}

type fakePayment struct {
	fn func(context.Context, *paymentv1.GetPaymentStatsRequest, ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error)
}

func (f fakePayment) GetPaymentStats(ctx context.Context, r *paymentv1.GetPaymentStatsRequest, o ...grpc.CallOption) (*paymentv1.GetPaymentStatsResponse, error) {
	return f.fn(ctx, r, o...)
}

type fakeSourcing struct {
	fn func(context.Context, *sourcingv1.GetSourcingStatsRequest, ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error)
}

func (f fakeSourcing) GetSourcingStats(ctx context.Context, r *sourcingv1.GetSourcingStatsRequest, o ...grpc.CallOption) (*sourcingv1.GetSourcingStatsResponse, error) {
	return f.fn(ctx, r, o...)
}

// mustStats 只取五路全成功的 StatsClients（不关心调用记录时用）。
func mustStats() *StatsClients {
	stats, _, _ := okStats()
	return stats
}

// restCall 记录一次出站 REST 的要素，供参数与共享 deadline 断言。
type restCall struct {
	service, method, path, bearer string
	query                         url.Values
	deadline                      bool
	ctxErr                        error
}

// fakeREST 是 RESTFetcher 的可控替身，记录全部调用。
type fakeREST struct {
	mu    sync.Mutex
	calls []restCall
	fn    func(ctx context.Context, service, method, path, bearer string, query url.Values) (*http.Response, error)
}

func (f *fakeREST) Fetch(ctx context.Context, service, method, path, bearer string, query url.Values) (*http.Response, error) {
	_, hasDeadline := ctx.Deadline()
	f.mu.Lock()
	f.calls = append(f.calls, restCall{
		service: service, method: method, path: path, bearer: bearer,
		query: cloneValues(query), deadline: hasDeadline, ctxErr: ctx.Err(),
	})
	f.mu.Unlock()
	return f.fn(ctx, service, method, path, bearer, query)
}

func (f *fakeREST) recorded() []restCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]restCall(nil), f.calls...)
}

// cloneValues 浅拷贝查询参数，避免记录被调用方后续修改影响。
func cloneValues(v url.Values) url.Values {
	out := make(url.Values, len(v))
	for k, vv := range v {
		out[k] = append([]string(nil), vv...)
	}
	return out
}

// jsonResponse 构造一个上游 JSON 响应（body 关闭责任归调用方）。
func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}