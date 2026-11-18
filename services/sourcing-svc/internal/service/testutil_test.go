package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/model"
	"github.com/cfac120/ganfanon/services/sourcing-svc/internal/store"
	"github.com/stretchr/testify/require"
)

// mockStore 内嵌 store.Store（编译期契约锁定；未覆写的方法被调用即 panic——
// 走 nil 嵌入接口分发，测试必须显式覆写被测路径）。
type mockStore struct {
	store.Store

	// 生成路径
	hasCancelled    bool
	hasCancelledErr error
	insertErr       error
	caps            []model.SupplierCapability
	capsErr         error
	invitationsErr  error

	// 记录
	insertedSourcing    *model.SourcingRequest
	insertQuoteWindow   time.Duration
	invitationSourcing  string
	invitationSuppliers []string

	// 报价路径
	invited           bool
	invitedErr        error
	windowOpen        bool
	windowErr         error
	existingBid       *model.Bid
	existingBidErr    error
	upsertBidInserted bool
	upsertBidErr      error
	savedBid          *model.Bid
	savedBidErr       error
	getBidCalls       int
	upsertedBid       *model.Bid

	// 截止路径
	reminderCandidates []model.SourcingRequest
	reminderErr        error
	markNotified       bool
	markErr            error
	dueIDs             []string
	dueErr             error
	listDueCalls       int
	listDueGate        chan struct{} // 非 nil 时 ListDueSourcing 阻塞至 ctx 取消（synctest 失锁取消场景）
	listDueEntered     chan struct{} // 首次 ListDueSourcing 调用时关闭（任务已启动信号）
	lockedSourcing     map[string]*model.SourcingRequest
	updatedSourcing    map[string]*model.SourcingRequest
	getByOrderErr      error
	getByIDCalls       map[string]int
	bidsBySourcing     []model.Bid
	bidsErr            error
	saveReviewOK       bool
	saveReviewErr      error
	reviewCalls        []reviewCall
	markCalls          []string
	callOrder          []string
	saveReviewErrByID  map[string]error

	// 选定 / 取消路径
	saveSelectionOK  bool
	saveSelectionErr error
	saveCancelOK     bool
	saveCancelErr    error
	activeSupplier   *model.Supplier
	activeErr        error

	// 查询 / 统计 / 死信路径
	listItems   []model.SourcingListItem
	listTotal   int64
	listErr     error
	dashStats   model.DashboardStats
	dashErr     error
	dist        []model.CategoryCount
	distErr     error
	bidStats    []model.SupplierBidStats
	bidStatsErr error
	orphanCnt   int64
	orphanErr   error
	deadLetters []model.DeadLetterItem
	deadTotal   int64
	deadErr     error
	pubDead     *model.DeadLetterItem
	pubDeadErr  error
	conDead     *model.DeadLetterItem
	conDeadErr  error

	// 副本路径
	upsertSupplierCalls []model.Supplier
	upsertTagCalls      []model.SupplierTag
	upsertTagsCalls     [][]model.SupplierTag
	deleteTagCalls      [][2]string
	deleteAllCalls      []string
}

func (m *mockStore) HasCancelledOrderTx(_ context.Context, _ *sql.Tx, _ string) (bool, error) {
	return m.hasCancelled, m.hasCancelledErr
}

func (m *mockStore) InsertSourcingTx(_ context.Context, _ *sql.Tx, row *model.SourcingRequest, quoteWindow time.Duration) error {
	m.insertedSourcing = row
	m.insertQuoteWindow = quoteWindow
	return m.insertErr
}

func (m *mockStore) GetSourcingByOrderIDTx(_ context.Context, _ *sql.Tx, orderID string, _ bool) (*model.SourcingRequest, error) {
	if m.getByOrderErr != nil {
		return nil, m.getByOrderErr
	}
	if m.lockedSourcing != nil {
		return m.lockedSourcing[orderID], nil
	}
	return nil, nil
}

func (m *mockStore) ListActiveSupplierCapabilitiesTx(_ context.Context, _ *sql.Tx) ([]model.SupplierCapability, error) {
	return m.caps, m.capsErr
}

func (m *mockStore) InsertInvitationsTx(_ context.Context, _ *sql.Tx, sourcingID string, supplierIDs []string, _ time.Time) error {
	m.invitationSourcing = sourcingID
	m.invitationSuppliers = supplierIDs
	return m.invitationsErr
}

func (m *mockStore) IsInvited(_ context.Context, _, _ string) (bool, error) {
	return m.invited, m.invitedErr
}

func (m *mockStore) IsInvitedOrSelected(_ context.Context, _, _ string) (bool, error) {
	return m.invited, m.invitedErr
}

func (m *mockStore) IsBidWindowOpenTx(_ context.Context, _ *sql.Tx, _ string) (bool, error) {
	return m.windowOpen, m.windowErr
}

func (m *mockStore) GetBidTx(_ context.Context, _ *sql.Tx, _, _ string, _ bool) (*model.Bid, error) {
	m.getBidCalls++
	if m.getBidCalls == 1 {
		return m.existingBid, m.existingBidErr // 第一次 = 锁内既有报价判定
	}
	return m.savedBid, m.savedBidErr // 第二次 = upsert 后回读
}

func (m *mockStore) UpsertBidTx(_ context.Context, _ *sql.Tx, b *model.Bid) (bool, error) {
	m.upsertedBid = b
	return m.upsertBidInserted, m.upsertBidErr
}

func sourcingRequestPage(items []model.SourcingRequest, afterDeadline time.Time, afterID string, limit int) []model.SourcingRequest {
	if limit <= 0 {
		return nil
	}
	page := make([]model.SourcingRequest, 0, min(len(items), limit))
	for _, item := range items {
		if afterID != "" && (item.Deadline.Before(afterDeadline) || (item.Deadline.Equal(afterDeadline) && item.ID <= afterID)) {
			continue
		}
		page = append(page, item)
		if len(page) == limit {
			break
		}
	}
	return page
}

func (m *mockStore) ListDeadlineReminderCandidates(_ context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error) {
	if m.reminderErr != nil {
		return nil, m.reminderErr
	}
	return sourcingRequestPage(m.reminderCandidates, afterDeadline, afterID, limit), nil
}

func (m *mockStore) MarkQuoteDeadlineNotifiedTx(_ context.Context, _ *sql.Tx, id string) (bool, error) {
	m.markCalls = append(m.markCalls, id)
	m.callOrder = append(m.callOrder, "mark:"+id)
	return m.markNotified, m.markErr
}

func (m *mockStore) ListDueSourcing(ctx context.Context, afterDeadline time.Time, afterID string, limit int) ([]model.SourcingRequest, error) {
	m.listDueCalls++
	if m.listDueEntered != nil {
		close(m.listDueEntered)
		m.listDueEntered = nil
	}
	if m.listDueGate != nil {
		<-ctx.Done() // 阻塞至失锁取消：验证 cancelTask 确实取消在途任务
		return nil, ctx.Err()
	}
	if m.dueErr != nil {
		return nil, m.dueErr
	}
	items := make([]model.SourcingRequest, 0, len(m.dueIDs))
	for _, id := range m.dueIDs {
		item := model.SourcingRequest{ID: id, Deadline: testNow}
		if sr := m.lockedSourcing[id]; sr != nil {
			item.Deadline = sr.Deadline
		}
		items = append(items, item)
	}
	return sourcingRequestPage(items, afterDeadline, afterID, limit), nil
}

func (m *mockStore) GetSourcingByIDTx(_ context.Context, _ *sql.Tx, id string, _ bool) (*model.SourcingRequest, error) {
	// 按 ID 计数：同 ID 首次 = 锁内前态、再次 = 更新后回读；
	// 不同 ID（截止循环逐单）互不影响。
	if m.getByIDCalls == nil {
		m.getByIDCalls = map[string]int{}
	}
	m.getByIDCalls[id]++
	if m.getByIDCalls[id] == 1 {
		if m.lockedSourcing != nil {
			return m.lockedSourcing[id], nil
		}
		return nil, nil
	}
	if m.updatedSourcing != nil {
		return m.updatedSourcing[id], nil
	}
	return nil, nil
}

func (m *mockStore) ListBidsBySourcingTx(_ context.Context, _ *sql.Tx, _ string) ([]model.Bid, error) {
	return m.bidsBySourcing, m.bidsErr
}

func (m *mockStore) SaveReviewResultTx(_ context.Context, _ *sql.Tx, id string, count int, top3 []model.RankedBid) (bool, error) {
	m.reviewCalls = append(m.reviewCalls, reviewCall{id: id, count: count, top3: top3})
	m.callOrder = append(m.callOrder, "review:"+id)
	if m.saveReviewErrByID != nil {
		if err, ok := m.saveReviewErrByID[id]; ok {
			return false, err
		}
	}
	return m.saveReviewOK, m.saveReviewErr
}

func (m *mockStore) SaveSelectionTx(_ context.Context, _ *sql.Tx, _, _, _ string) (bool, error) {
	m.callOrder = append(m.callOrder, "select")
	return m.saveSelectionOK, m.saveSelectionErr
}

func (m *mockStore) SaveCancellationTx(_ context.Context, _ *sql.Tx, id string) (bool, error) {
	m.callOrder = append(m.callOrder, "cancel:"+id)
	return m.saveCancelOK, m.saveCancelErr
}

func (m *mockStore) GetActiveSupplierByIDTx(_ context.Context, _ *sql.Tx, _ string) (*model.Supplier, error) {
	return m.activeSupplier, m.activeErr
}

func (m *mockStore) ListInvitationSupplierIDs(_ context.Context, _ string) ([]string, error) {
	return m.invitationSuppliers, nil
}

func (m *mockStore) InsertCancelledOrderTx(_ context.Context, _ *sql.Tx, orderID string, _ time.Time) error {
	m.callOrder = append(m.callOrder, "tombstone:"+orderID)
	return nil
}

func (m *mockStore) UpsertSupplierTx(_ context.Context, _ *sql.Tx, s model.Supplier) error {
	m.upsertSupplierCalls = append(m.upsertSupplierCalls, s)
	return nil
}

func (m *mockStore) UpsertSupplierTagTx(_ context.Context, _ *sql.Tx, t model.SupplierTag) error {
	m.upsertTagCalls = append(m.upsertTagCalls, t)
	return nil
}

func (m *mockStore) UpsertSupplierTagsTx(_ context.Context, _ *sql.Tx, tags []model.SupplierTag) error {
	m.upsertTagsCalls = append(m.upsertTagsCalls, tags)
	return nil
}

func (m *mockStore) DeleteSupplierTagTx(_ context.Context, _ *sql.Tx, supplierID, category string) error {
	m.deleteTagCalls = append(m.deleteTagCalls, [2]string{supplierID, category})
	return nil
}

func (m *mockStore) DeleteAllSupplierTagsTx(_ context.Context, _ *sql.Tx, supplierID string) error {
	m.deleteAllCalls = append(m.deleteAllCalls, supplierID)
	return nil
}

func (m *mockStore) ListSourcing(_ context.Context, _ model.SourcingListFilter) ([]model.SourcingListItem, int64, error) {
	return m.listItems, m.listTotal, m.listErr
}

func (m *mockStore) AggregateDashboardStats(_ context.Context, _ model.StatsFilter) (model.DashboardStats, error) {
	return m.dashStats, m.dashErr
}

func (m *mockStore) ListSupplierDistribution(_ context.Context) ([]model.CategoryCount, error) {
	return m.dist, m.distErr
}

func (m *mockStore) ListSupplierBidStats(_ context.Context, _ model.SupplierStatsFilter) ([]model.SupplierBidStats, error) {
	return m.bidStats, m.bidStatsErr
}

func (m *mockStore) CountOrphanBids(_ context.Context, _, _ *time.Time) (int64, error) {
	return m.orphanCnt, m.orphanErr
}

func (m *mockStore) ListDeadLetters(_ context.Context, _, _ int) ([]model.DeadLetterItem, int64, error) {
	return m.deadLetters, m.deadTotal, m.deadErr
}

func (m *mockStore) GetPublishDeadLetter(_ context.Context, _ string) (*model.DeadLetterItem, error) {
	return m.pubDead, m.pubDeadErr
}

func (m *mockStore) GetConsumeDeadLetter(_ context.Context, _ string) (*model.DeadLetterItem, error) {
	return m.conDead, m.conDeadErr
}

// fakeClaimer 内存认领器（ProcessedClaimer 窄端口实现）。
type fakeClaimer struct {
	first map[string]bool
	calls []string
}

func (f *fakeClaimer) ClaimProcessed(_ context.Context, _ *sql.Tx, eventID, eventType string) (bool, error) {
	f.calls = append(f.calls, eventID+"/"+eventType)
	first, ok := f.first[eventID+"/"+eventType]
	if !ok {
		return true, nil
	}
	return first, nil
}

// fakeClock 固定时钟。
type fakeClock struct{ t time.Time }

func (f fakeClock) Now() time.Time { return f.t }

// newTestService 组装测试 Service：sqlmock 承载真实 Outbox INSERT，mock store / claimer / clock 注入。
func newTestService(t *testing.T, ms *mockStore, claimer *fakeClaimer, now time.Time) (*Service, sqlmock.Sqlmock, *sql.Tx) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)

	svc := New(Deps{
		Store: ms, Processed: claimer, Clock: fakeClock{t: now},
		QuoteWindow: 72 * time.Hour,
		Tx:          func(_ context.Context, fn func(tx *sql.Tx) error) error { return fn(tx) },
		Metrics:     NewMetrics(),
	})
	return svc, mock, tx
}

func confirmedEvent(orderID string, quality int) model.OrderConfirmedEvent {
	return model.OrderConfirmedEvent{
		EventID:         "evt-" + orderID,
		OrderID:         orderID,
		SalesID:         strPtr("sales-1"),
		Categories:      []string{model.MaterialPorcelain},
		QualityStandard: intPtr(quality),
		Items: []model.ConfirmedItem{
			{ProductName: "杯子", Spec: "350ml", Qty: intPtr(100)},
		},
	}
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

// reviewCall SaveReviewResultTx 的记录（测试断言 count / top3 分支）。
type reviewCall struct {
	id    string
	count int
	top3  []model.RankedBid
}
