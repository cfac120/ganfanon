package grpc

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/stretchr/testify/require"
)

// grpc 包测试自带的紧凑 fakes（user-svc 惯例：各包测试持有自己的 mock，
// 不跨包共享 _test 文件）。只覆盖六方法经薄壳触达的路径。

const testJWTSecret = "0123456789012345678901234567890123456789012"

var testHMACKey = []byte("0123456789abcdef0123456789abcdef")

func testNow() time.Time { return time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC) }

func mustDecide(ok bool) service.DecisionFunc {
	return func() (bool, error) { return ok, nil }
}

// fakeStore 内嵌 store.Store（未覆写方法调用即 panic），仅覆写链测试触达的子集。
type fakeStore struct {
	store.Store
	mu          sync.Mutex
	txs         map[string]*model.Transaction
	statsCalled bool
	stats       model.PaymentStats
}

func newFakeStore() *fakeStore {
	return &fakeStore{txs: map[string]*model.Transaction{}}
}

func (f *fakeStore) FindByBizNo(_ context.Context, bizNo string) (*model.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.txs[bizNo]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) FindByPaymentNo(context.Context, string) (*model.Transaction, error) {
	return nil, nil
}

func (f *fakeStore) FindLatestByOrderType(context.Context, string, string) (*model.Transaction, error) {
	return nil, nil
}

func (f *fakeStore) FindByBizNoForUpdate(_ context.Context, _ *sql.Tx, bizNo string) (*model.Transaction, error) {
	return f.FindByBizNo(context.Background(), bizNo)
}

func (f *fakeStore) FindLatestForUpdate(context.Context, *sql.Tx, string, string) (*model.Transaction, error) {
	return nil, nil
}

func (f *fakeStore) CountByOrderTypeTx(context.Context, *sql.Tx, string, string) (int, error) {
	return 0, nil
}

func (f *fakeStore) InsertTransaction(_ context.Context, _ *sql.Tx, record *model.Transaction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *record
	f.txs[record.BizNo] = &cp
	return nil
}

func (f *fakeStore) FindRefundByNo(context.Context, string) (*model.Refund, error) {
	return nil, nil
}

func (f *fakeStore) FindRefundByNoTx(context.Context, *sql.Tx, string) (*model.Refund, error) {
	return nil, nil
}

func (f *fakeStore) FindRefundByBizNo(context.Context, string) (*model.Refund, error) {
	return nil, nil
}

func (f *fakeStore) FindRefundByBizNoTx(context.Context, *sql.Tx, string) (*model.Refund, error) {
	return nil, nil
}

func (f *fakeStore) AggregateStats(_ context.Context, _ model.StatsFilter) (model.PaymentStats, error) {
	f.statsCalled = true
	return f.stats, nil
}

type fakeIdem struct {
	acquireErr error
	results    map[string]service.AcquireResult
	pendingErr error
	pending    map[string]bool
	released   []string
}

func newFakeIdem() *fakeIdem {
	return &fakeIdem{results: map[string]service.AcquireResult{}, pending: map[string]bool{}}
}

func (f *fakeIdem) Acquire(_ context.Context, bizNo, op, holderID string) (service.AcquireResult, error) {
	if f.acquireErr != nil {
		return service.AcquireResult{}, f.acquireErr
	}
	if r, ok := f.results[bizNo+"|"+op]; ok {
		return r, nil
	}
	return service.AcquireResult{State: service.AcquireHeld, HolderID: holderID}, nil
}

func (f *fakeIdem) Pending(_ context.Context, bizNo, op string) (bool, error) {
	if f.pendingErr != nil {
		return false, f.pendingErr
	}
	return f.pending[bizNo+"|"+op], nil
}

func (f *fakeIdem) Complete(_ context.Context, _, _, _ string) error { return nil }

func (f *fakeIdem) Release(_ context.Context, bizNo, op, _ string) error {
	f.released = append(f.released, bizNo+"|"+op)
	return nil
}

type fakePublisher struct{ events int }

func (f *fakePublisher) Publish(context.Context, string, string, any) error {
	f.events++
	return nil
}

type fakeMetrics struct {
	reopen map[string]int
	redis  map[string]int
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{reopen: map[string]int{}, redis: map[string]int{}}
}
func (f *fakeMetrics) IncReopenExhausted(t string)   { f.reopen[t]++ }
func (f *fakeMetrics) IncRedisWriteFailed(op string) { f.redis[op]++ }

func runInMemoryTx(_ context.Context, fn func(*sql.Tx) error) error { return fn(nil) }

// newTestSvc 组装带全 fake 依赖的 service.Service。
func newTestSvc(t *testing.T, st *fakeStore, idem *fakeIdem) *service.Service {
	t.Helper()
	testutil.ObserverLogger(t)
	svc, err := service.NewService(service.Deps{
		Store:     st,
		Idem:      idem,
		Publisher: &fakePublisher{},
		Metrics:   newFakeMetrics(),
		HMACKey:   testHMACKey,
		Decide:    mustDecide(true),
		Now:       testNow,
		Tx:        runInMemoryTx,
	})
	require.NoError(t, err)
	return svc
}
