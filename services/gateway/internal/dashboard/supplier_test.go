package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// supplierREST 按路径与查询参数返回 total，模拟 sourcing-svc / order-svc 列表端点。
func supplierREST(t *testing.T, failService string) *fakeREST {
	t.Helper()
	return &fakeREST{fn: func(_ context.Context, service, method, path, _ string, q url.Values) (*http.Response, error) {
		if method != http.MethodGet {
			return nil, errors.New("supplier 取数必须是 GET")
		}
		if service == failService {
			return nil, apperr.ErrUpstreamUnavailable
		}
		switch {
		case service == "sourcing-svc" && path == "/api/v1/sourcing" && q.Get("status") == "OPEN":
			return jsonResponse(http.StatusOK, `{"total":7,"page":1,"page_size":20,"items":[]}`), nil
		case service == "sourcing-svc" && path == "/api/v1/sourcing" && q.Get("status") == "SUPPLIER_SELECTED":
			return jsonResponse(http.StatusOK, `{"total":3,"page":1,"page_size":20,"items":[]}`), nil
		case service == "order-svc" && path == "/api/v1/orders":
			return jsonResponse(http.StatusOK, `{"total":5,"page":1,"page_size":1,"items":[]}`), nil
		default:
			return nil, errors.New("unexpected call " + service + path + "?" + q.Encode())
		}
	}}
}

func TestSupplier_BothGroups(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := supplierREST(t, "")
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()

	view := a.Supplier(ctx, "supplier-token")
	assert.Equal(t, int64(7), view.PendingQuotes, "SP4 = status=OPEN&bid_submitted=false 的 total")
	assert.Equal(t, int64(3), view.WonAuctions, "SP5 = status=SUPPLIER_SELECTED&win=true 的 total")
	assert.Equal(t, int64(5), view.ActiveOrders, "SP6 = 三状态合计 total")
	assert.Nil(t, view.SourcingError)
	assert.Nil(t, view.OrderError)

	calls := rest.recorded()
	require.Len(t, calls, 3)
	byKey := make(map[string]restCall)
	for _, c := range calls {
		byKey[c.service+"?"+c.query.Encode()] = c
		assert.True(t, c.deadline, "全部 REST 必须共享同一页面 ctx 预算")
		assert.Equal(t, "supplier-token", c.bearer)
		assert.NoError(t, c.ctxErr)
	}
	assert.Contains(t, byKey, "sourcing-svc?bid_submitted=false&page_size=1&status=OPEN")
	assert.Contains(t, byKey, "sourcing-svc?page_size=1&status=SUPPLIER_SELECTED&win=true")
	assert.Contains(t, byKey, "order-svc?page_size=1&status=IN_PRODUCTION&status=QC_PASSED&status=SHIPPED")
}

func TestSupplier_SourcingGroupFailureIsolated(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := supplierREST(t, "sourcing-svc")
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()

	view := a.Supplier(ctx, "tok")
	require.NotNil(t, view.SourcingError)
	assert.Equal(t, 50200, view.SourcingError.Code)
	assert.Nil(t, view.OrderError, "另一组照常")
	assert.Equal(t, int64(5), view.ActiveOrders)
}

func TestSupplier_OrderGroupFailureIsolated(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := supplierREST(t, "order-svc")
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()

	view := a.Supplier(ctx, "tok")
	require.NotNil(t, view.OrderError)
	assert.Nil(t, view.SourcingError)
	assert.Equal(t, int64(7), view.PendingQuotes)
	assert.Equal(t, int64(3), view.WonAuctions)
}

func TestSupplier_BusinessEnvelopePreserved(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := &fakeREST{fn: func(_ context.Context, service, _, _, _ string, _ url.Values) (*http.Response, error) {
		if service == "order-svc" {
			return jsonResponse(http.StatusForbidden, `{"code":40300,"message":"role not allowed","trace_id":"t"}`), nil
		}
		return jsonResponse(http.StatusOK, `{"total":1}`), nil
	}}
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), defaultPageBudget)
	defer cancel()
	view := a.Supplier(ctx, "tok")
	require.NotNil(t, view.OrderError)
	assert.Equal(t, 40300, view.OrderError.Code, "业务 envelope 的 code 不得伪装成网络错误")
	assert.Equal(t, "role not allowed", view.OrderError.Message)
	assert.Nil(t, view.SourcingError)
}

// TestSupplier_GroupsRunInParallel 用 synctest 假时钟驱动 barrier（GR106）：
// time.After(3s) 与 10s ctx deadline 都在假时钟下判定，不消耗真实时间。
func TestSupplier_GroupsRunInParallel(t *testing.T) {
	synctest.Test(t, supplierGroupsRunInParallel)
}

func supplierGroupsRunInParallel(t *testing.T) {
	testutil.ObserverLogger(t)
	var mu sync.Mutex
	started := make([]string, 0, 3)
	release := make(chan struct{})
	rest := &fakeREST{fn: func(_ context.Context, service, _, _, _ string, _ url.Values) (*http.Response, error) {
		mu.Lock()
		started = append(started, service)
		n := len(started)
		mu.Unlock()
		if n == 3 {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(3 * time.Second):
			return nil, errors.New("barrier timeout: 两组被串行化")
		}
		return jsonResponse(http.StatusOK, `{"total":2}`), nil
	}}
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	view := a.Supplier(ctx, "tok")
	assert.Nil(t, view.SourcingError)
	assert.Nil(t, view.OrderError)
	assert.Equal(t, int64(2), view.PendingQuotes)
	assert.Equal(t, int64(2), view.ActiveOrders)
}

func TestSupplier_DeadlineExceededIs50400(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := &fakeREST{fn: func(context.Context, string, string, string, string, url.Values) (*http.Response, error) {
		return nil, apperr.ErrStatusGatewayTimeout
	}}
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	view := a.Supplier(context.Background(), "tok")
	require.NotNil(t, view.SourcingError)
	assert.Equal(t, 50400, view.SourcingError.Code)
	require.NotNil(t, view.OrderError)
	assert.Equal(t, 50400, view.OrderError.Code)
}

type errReadCloser struct{ err error }

func (e errReadCloser) Read([]byte) (int, error) { return 0, e.err }
func (e errReadCloser) Close() error             { return nil }

func TestSupplier_BodyReadTimeoutIs50400AndPointerAppError(t *testing.T) {
	testutil.ObserverLogger(t)
	rest := &fakeREST{fn: func(_ context.Context, service, _, _, _ string, _ url.Values) (*http.Response, error) {
		if service == "order-svc" {
			return &http.Response{StatusCode: http.StatusOK, Body: errReadCloser{err: context.DeadlineExceeded}}, nil
		}
		return nil, apperr.ErrInvalidParam.WithMessage("bad upstream")
	}}
	a, err := NewAggregator(mustStats(), rest)
	require.NoError(t, err)
	view := a.Supplier(context.Background(), "tok")
	require.NotNil(t, view.OrderError)
	assert.Equal(t, 50400, view.OrderError.Code, "body 读取超时必须映射 50400")
	require.NotNil(t, view.SourcingError)
	assert.Equal(t, 40001, view.SourcingError.Code, "*apperr.AppError 指针错误不得回退 50000")
	assert.Equal(t, "bad upstream", view.SourcingError.Message)
}
