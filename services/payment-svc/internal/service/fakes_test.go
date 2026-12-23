package service

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/stretchr/testify/require"
)

// --- fake store.Store（内存实现，CAS 按真实语义）---

type fakeStore struct {
	txs              map[string]*model.Transaction // by biz_no
	byNo             map[string]*model.Transaction // by payment_no
	byID             map[uint64]*model.Transaction
	refunds          map[string]*model.Refund // by refund_no
	refundList       []*model.Refund          // by biz_no 查询用
	nextID           uint64
	insertTxnErr     error // 非 nil 时 InsertTransaction 返回（覆盖一次后清空）
	insertTxnErrOnce bool
	// insertRefundErr / beforeInsertRefund 用于覆盖「事务内重放」分支：先在事务外两道防线
	// 返回空，再在插入前模拟并发对手落库并撞 refunds.refund_no UNIQUE（PAY7 第二道防线）。
	insertRefundErr    error
	beforeInsertRefund func()
	casFail            bool   // true 时 Mark*/Close 一律返回 false 且不改状态（模拟竞争落败）
	closeHook          func() // ClosePayment 的 CAS 前钩子：模拟「占位读取后、CAS 前」的竞态窗口
	txErr              error  // 非 nil 时 FindLatestForUpdate 返回（模拟事务内 InnoDB 锁冲突）
	stats              model.PaymentStats
	statsErr           error
	statsCalled        bool
	queryCalls         int // GR100：Query 路径的 store 访问计数（双 nil 反向断言用）
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		txs:     map[string]*model.Transaction{},
		byNo:    map[string]*model.Transaction{},
		byID:    map[uint64]*model.Transaction{},
		refunds: map[string]*model.Refund{},
	}
}

func (f *fakeStore) put(t *model.Transaction) {
	f.nextID++
	t.ID = f.nextID
	cp := *t
	f.txs[t.BizNo] = &cp
	f.byNo[t.PaymentNo] = &cp
	f.byID[t.ID] = &cp
}

func (f *fakeStore) putRefund(r *model.Refund) {
	cp := *r
	f.refunds[r.RefundNo] = &cp
	f.refundList = append(f.refundList, &cp)
}

func (f *fakeStore) FindByBizNo(_ context.Context, bizNo string) (*model.Transaction, error) {
	f.queryCalls++
	if t, ok := f.txs[bizNo]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) FindByPaymentNo(_ context.Context, paymentNo string) (*model.Transaction, error) {
	f.queryCalls++
	if t, ok := f.byNo[paymentNo]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) FindLatestByOrderType(_ context.Context, orderID, paymentType string) (*model.Transaction, error) {
	return latestOf(f.txs, orderID, paymentType), nil
}

func (f *fakeStore) FindByBizNoForUpdate(_ context.Context, _ *sql.Tx, bizNo string) (*model.Transaction, error) {
	return f.FindByBizNo(context.Background(), bizNo)
}

func (f *fakeStore) FindByPaymentNoForUpdate(ctx context.Context, _ *sql.Tx, paymentNo string) (*model.Transaction, error) {
	return f.FindByPaymentNo(ctx, paymentNo)
}

func (f *fakeStore) FindLatestForUpdate(_ context.Context, _ *sql.Tx, orderID, paymentType string) (*model.Transaction, error) {
	if f.txErr != nil {
		return nil, f.txErr
	}
	return f.FindLatestByOrderType(context.Background(), orderID, paymentType)
}

func (f *fakeStore) CountByOrderTypeTx(_ context.Context, _ *sql.Tx, orderID, paymentType string) (int, error) {
	n := 0
	for _, t := range f.txs {
		if t.OrderID == orderID && t.PaymentType == paymentType {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) InsertTransaction(_ context.Context, _ *sql.Tx, record *model.Transaction) error {
	if f.insertTxnErr != nil {
		err := f.insertTxnErr
		if f.insertTxnErrOnce {
			f.insertTxnErr = nil
		}
		return err
	}
	if _, dup := f.txs[record.BizNo]; dup {
		return store.ErrDuplicateBizNo
	}
	if _, dup := f.byNo[record.PaymentNo]; dup {
		return store.ErrDuplicatePaymentNo
	}
	for _, t := range f.txs {
		if t.OrderID == record.OrderID && t.PaymentType == record.PaymentType && t.Seq == record.Seq {
			return store.ErrDuplicateSeq
		}
	}
	f.put(record)
	return nil
}

func (f *fakeStore) MarkPaymentSuccessTx(_ context.Context, _ *sql.Tx, paymentNo, tradeNo string) (bool, error) {
	if f.casFail {
		return false, nil
	}
	t, ok := f.byNo[paymentNo]
	if !ok || (t.Status != model.StatusInit && t.Status != model.StatusFailed) {
		return false, nil
	}
	t.Status = model.StatusSuccess
	t.TradeNo = &tradeNo
	return true, nil
}

func (f *fakeStore) MarkPaymentFailedTx(_ context.Context, _ *sql.Tx, paymentNo string) (bool, error) {
	if f.casFail {
		return false, nil
	}
	t, ok := f.byNo[paymentNo]
	if !ok || (t.Status != model.StatusInit && t.Status != model.StatusFailed) {
		return false, nil
	}
	// 对齐 MySQL affected rows 语义（未开 CLIENT_FOUND_ROWS）：列值未变化时 affected=0，
	// 与「CAS 落败」同回 false —— service 层须自行区分（PAY16 幂等重入）。
	unchanged := t.Status == model.StatusFailed
	t.Status = model.StatusFailed
	return !unchanged, nil
}

func (f *fakeStore) ClosePayment(_ context.Context, paymentNo string) (bool, error) {
	if f.closeHook != nil {
		f.closeHook()
	}
	if f.casFail {
		return false, nil
	}
	t, ok := f.byNo[paymentNo]
	if !ok || t.Status != model.StatusInit {
		return false, nil
	}
	t.Status = model.StatusClosed
	return true, nil
}

func (f *fakeStore) FindRefundByNo(_ context.Context, refundNo string) (*model.Refund, error) {
	if r, ok := f.refunds[refundNo]; ok {
		cp := *r
		return &cp, nil
	}
	return nil, nil
}

func (f *fakeStore) FindRefundByNoTx(_ context.Context, _ *sql.Tx, refundNo string) (*model.Refund, error) {
	return f.FindRefundByNo(context.Background(), refundNo)
}

func (f *fakeStore) FindRefundByBizNo(_ context.Context, bizNo string) (*model.Refund, error) {
	for _, r := range f.refundList {
		if r.BizNo == bizNo {
			cp := *r
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeStore) FindRefundByBizNoTx(_ context.Context, _ *sql.Tx, bizNo string) (*model.Refund, error) {
	return f.FindRefundByBizNo(context.Background(), bizNo)
}

func (f *fakeStore) InsertRefund(_ context.Context, _ *sql.Tx, record *model.Refund) error {
	if f.beforeInsertRefund != nil {
		f.beforeInsertRefund()
	}
	if f.insertRefundErr != nil {
		return f.insertRefundErr
	}
	if _, dup := f.refunds[record.RefundNo]; dup {
		return store.ErrDuplicateRefundNo
	}
	f.putRefund(record)
	return nil
}

func (f *fakeStore) MarkRefundedTx(_ context.Context, _ *sql.Tx, transactionID uint64) (bool, error) {
	t, ok := f.byID[transactionID]
	if !ok || t.Status != model.StatusSuccess {
		return false, nil
	}
	t.Status = model.StatusRefunded
	return true, nil
}

func (f *fakeStore) AggregateStats(_ context.Context, _ model.StatsFilter) (model.PaymentStats, error) {
	f.statsCalled = true
	if f.statsErr != nil {
		return model.PaymentStats{}, f.statsErr
	}
	return f.stats, nil
}

func latestOf(txs map[string]*model.Transaction, orderID, paymentType string) *model.Transaction {
	var best *model.Transaction
	for _, t := range txs {
		if t.OrderID != orderID || t.PaymentType != paymentType {
			continue
		}
		if best == nil || t.Seq > best.Seq {
			best = t
		}
	}
	if best == nil {
		return nil
	}
	cp := *best
	return &cp
}

// --- fake Idempotency ---

type fakeIdem struct {
	results     map[string]AcquireResult // key = bizNo|op
	acquireErr  error
	pending     map[string]bool
	pendingErr  error
	complete    map[string]string
	completeErr error
	released    []string // key
	releaseErr  error
}

func newFakeIdem() *fakeIdem {
	return &fakeIdem{
		results:  map[string]AcquireResult{},
		pending:  map[string]bool{},
		complete: map[string]string{},
	}
}

func (f *fakeIdem) Acquire(_ context.Context, bizNo, op, holderID string) (AcquireResult, error) {
	if f.acquireErr != nil {
		return AcquireResult{}, f.acquireErr
	}
	key := bizNo + "|" + op
	if r, ok := f.results[key]; ok {
		return r, nil
	}
	return AcquireResult{State: AcquireHeld, HolderID: holderID}, nil
}

func (f *fakeIdem) Pending(_ context.Context, bizNo, op string) (bool, error) {
	if f.pendingErr != nil {
		return false, f.pendingErr
	}
	return f.pending[bizNo+"|"+op], nil
}

func (f *fakeIdem) Complete(_ context.Context, bizNo, op, terminal string) error {
	if f.completeErr != nil {
		return f.completeErr
	}
	f.complete[bizNo+"|"+op] = terminal
	return nil
}

func (f *fakeIdem) Release(_ context.Context, bizNo, op, _ string) error {
	if f.releaseErr != nil {
		return f.releaseErr
	}
	f.released = append(f.released, bizNo+"|"+op)
	return nil
}

// --- fake Publisher ---

type publishedEvent struct {
	EventType string
	Key       string
	Payload   any
}

type fakePublisher struct {
	mu     sync.Mutex
	events []publishedEvent
	err    error
}

func (f *fakePublisher) Publish(_ context.Context, eventType, key string, payload any) error {
	if f.err != nil {
		return f.err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, publishedEvent{EventType: eventType, Key: key, Payload: payload})
	return nil
}

// --- fake Metrics ---

type fakeMetrics struct {
	reopenExhausted  map[string]int
	redisWriteFailed map[string]int
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{reopenExhausted: map[string]int{}, redisWriteFailed: map[string]int{}}
}

func (f *fakeMetrics) IncReopenExhausted(paymentType string) {
	f.reopenExhausted[paymentType]++
}

func (f *fakeMetrics) IncRedisWriteFailed(op string) {
	f.redisWriteFailed[op]++
}

// --- fake Tx ---

// runInMemoryTx 直接执行 fn（单测无真实 DB，store fake 忽略 tx）。
func runInMemoryTx(_ context.Context, fn func(*sql.Tx) error) error {
	return fn(nil)
}

// --- 通用构造 ---

var errBoom = errors.New("boom")

// testNow 固定时钟基准。
func testNow() time.Time {
	return time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
}

// newTestService 组装带全 fake 依赖的 Service（决策器强制成功）。
func newTestService(t *testing.T, st *fakeStore, idem Idempotency, pub EventPublisher, m Metrics, decide DecisionFunc) *Service {
	t.Helper()
	// 业务路径会写审计（logger.LFromContext），统一安装 observer logger 防 panic。
	testutil.ObserverLogger(t)
	s, err := NewService(Deps{
		Store:     st,
		Idem:      idem,
		Publisher: pub,
		Metrics:   m,
		HMACKey:   testHMACKey,
		Decide:    decide,
		Now:       testNow,
		Tx:        runInMemoryTx,
	})
	require.NoError(t, err)
	return s
}
