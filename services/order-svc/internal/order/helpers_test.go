package order

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/testutil"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
)

// callLog 记录跨 fake 的调用顺序（断言编排顺序不可颠倒：CR2 前置于落库、
// Redis 取号在事务外、④⑤⑥ 顺序）。
type callLog struct {
	mu sync.Mutex
	ns []string
}

func (l *callLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ns = append(l.ns, name)
}

func (l *callLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.ns...)
}

// fakeStore 嵌入聚合接口、按用例覆写；未覆写方法返回零值默认（查询 nil 未命中 /
// CAS true），不 panic——漏桩须靠用例断言暴露（GR106：与 fulfillment 包 fake
// 未覆写即 panic 的语义不同，注释如实描述）。
type fakeStore struct {
	store.Store
	log *callLog

	getOrder                func(ctx context.Context, id string) (*model.Order, error)
	getOrderTx              func(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error)
	getByKey                func(ctx context.Context, key string) (*model.Order, error)
	insertOrder             func(ctx context.Context, tx *sql.Tx, o *model.Order, items []model.OrderItem) error
	getDetail               func(ctx context.Context, id string) (*model.OrderDetail, error)
	listOrders              func(ctx context.Context, f model.OrderListFilter) ([]model.Order, int64, error)
	markPrepared            func(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	insertPayment           func(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error
	updatePayment           func(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error
	deletePending           func(ctx context.Context, tx *sql.Tx, orderID string, kind model.PaymentType, seq int) error
	listPayments            func(ctx context.Context, orderID string, kind model.PaymentType) ([]model.PaymentRef, error)
	advance                 func(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, atColumn string) (bool, error)
	writeSigned             func(ctx context.Context, tx *sql.Tx, id string, version int, at time.Time) (bool, error)
	declareCancel           func(ctx context.Context, tx *sql.Tx, id string, version int, action model.SagaAction) (bool, error)
	finalizeCancel          func(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	clearSigned             func(ctx context.Context, tx *sql.Tx, id string) error
	getSaga                 func(ctx context.Context, tx *sql.Tx, orderID string, action model.SagaAction, bizNo string) (*model.SagaCompensation, error)
	getSagaByID             func(ctx context.Context, id string) (*model.SagaCompensation, error)
	upsertSaga              func(ctx context.Context, tx *sql.Tx, row model.SagaCompensation) error
	markAttempt             func(ctx context.Context, tx *sql.Tx, id string, attempts int, delay time.Duration, reason string, at time.Time) error
	markTerminal            func(ctx context.Context, tx *sql.Tx, id string, status model.SagaStatus, reason string, at time.Time) error
	replaySaga              func(ctx context.Context, tx *sql.Tx, id string, at time.Time) (bool, error)
	listDueSaga             func(ctx context.Context) ([]model.SagaCompensation, error)
	getMedia                func(ctx context.Context, objectKey string) (*model.OrderMedia, error)
	insertMedia             func(ctx context.Context, tx *sql.Tx, row model.OrderMedia) error
	judgeMedia              func(ctx context.Context, tx *sql.Tx, objectKey string, usable bool, at time.Time) (bool, error)
	latestQC                func(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error)
	insertQC                func(ctx context.Context, tx *sql.Tx, row model.QCReport) error
	insertProgress          func(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error
	insertShipping          func(ctx context.Context, tx *sql.Tx, row model.Shipping) error
	getShipping             func(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error)
	updateBL                func(ctx context.Context, tx *sql.Tx, orderID, blKey string) error
	assign                  func(ctx context.Context, tx *sql.Tx, id string, version int, inspectorID string) (bool, error)
	finishStuck             func(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	listMediaCleanup        func(ctx context.Context, limit int) ([]model.OrderMedia, error)
	claimCleanup            func(ctx context.Context, tx *sql.Tx, key string) (bool, error)
	deleteMedia             func(ctx context.Context, tx *sql.Tx, key string) error
	clearClaim              func(ctx context.Context, tx *sql.Tx, key string) error
	getPubDL                func(ctx context.Context, id string) (*model.DeadLetterItem, error)
	getConsDL               func(ctx context.Context, id string) (*model.DeadLetterItem, error)
	aggregateStats          func(ctx context.Context, f model.StatsFilter) (model.OrderStats, error)
	listSagaOps             func(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error)
	listReopen              func(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error)
	listStuckPaged          func(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error)
	listDL                  func(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error)
	saveSelection           func(ctx context.Context, tx *sql.Tx, id string, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error)
	persistSelection        func(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error)
	advanceSourcingSelected func(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error)
	nextDBSeq               func(ctx context.Context, tx *sql.Tx, day string) (uint64, error)
	listStuck               func(ctx context.Context, quoteWindow time.Duration) ([]model.StuckOrder, error)
}

func (f *fakeStore) GetOrder(ctx context.Context, id string) (*model.Order, error) {
	f.log.add("GetOrder")
	if f.getOrder != nil {
		return f.getOrder(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) GetOrderTx(ctx context.Context, tx *sql.Tx, id string, lock bool) (*model.Order, error) {
	f.log.add("GetOrderTx")
	if f.getOrderTx != nil {
		return f.getOrderTx(ctx, tx, id, lock)
	}
	return nil, nil
}
func (f *fakeStore) GetOrderByIdempotencyKey(ctx context.Context, key string) (*model.Order, error) {
	f.log.add("GetOrderByIdempotencyKey")
	if f.getByKey != nil {
		return f.getByKey(ctx, key)
	}
	return nil, nil
}
func (f *fakeStore) InsertOrderWithItemsTx(ctx context.Context, tx *sql.Tx, o *model.Order, items []model.OrderItem) error {
	f.log.add("InsertOrderWithItemsTx")
	if f.insertOrder != nil {
		return f.insertOrder(ctx, tx, o, items)
	}
	return nil
}
func (f *fakeStore) GetOrderDetail(ctx context.Context, id string) (*model.OrderDetail, error) {
	f.log.add("GetOrderDetail")
	if f.getDetail != nil {
		return f.getDetail(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) ListOrders(ctx context.Context, fl model.OrderListFilter) ([]model.Order, int64, error) {
	f.log.add("ListOrders")
	if f.listOrders != nil {
		return f.listOrders(ctx, fl)
	}
	return nil, 0, nil
}
func (f *fakeStore) MarkPreparedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	f.log.add("MarkPreparedTx")
	if f.markPrepared != nil {
		return f.markPrepared(ctx, tx, id, version)
	}
	return true, nil
}
func (f *fakeStore) InsertPaymentTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error {
	f.log.add("InsertPaymentTx")
	if f.insertPayment != nil {
		return f.insertPayment(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) UpdatePaymentByBizNoTx(ctx context.Context, tx *sql.Tx, row model.PaymentRef) error {
	f.log.add("UpdatePaymentByBizNoTx")
	if f.updatePayment != nil {
		return f.updatePayment(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) MarkPaymentRefundedReportedTx(ctx context.Context, tx *sql.Tx, orderID, bizNo string) (bool, error) {
	f.log.add("UpdatePaymentByBizNoTx")
	if f.updatePayment != nil {
		if err := f.updatePayment(ctx, tx, model.PaymentRef{OrderID: orderID, BizNo: bizNo, Status: model.PaymentRefunded}); err != nil {
			return false, err
		}
	}
	return true, nil
}
func (f *fakeStore) DeletePendingPaymentTx(ctx context.Context, tx *sql.Tx, orderID string, kind model.PaymentType, seq int) error {
	f.log.add("DeletePendingPaymentTx")
	if f.deletePending != nil {
		return f.deletePending(ctx, tx, orderID, kind, seq)
	}
	return nil
}
func (f *fakeStore) ListPayments(ctx context.Context, orderID string, kind model.PaymentType) ([]model.PaymentRef, error) {
	f.log.add("ListPayments")
	if f.listPayments != nil {
		return f.listPayments(ctx, orderID, kind)
	}
	return nil, nil
}
func (f *fakeStore) AdvanceOrderTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, atColumn string) (bool, error) {
	f.log.add("AdvanceOrderTx:" + atColumn)
	if f.advance != nil {
		return f.advance(ctx, tx, id, from, version, atColumn)
	}
	return true, nil
}
func (f *fakeStore) WriteContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string, version int, at time.Time) (bool, error) {
	f.log.add("WriteContractSignedAtTx")
	if f.writeSigned != nil {
		return f.writeSigned(ctx, tx, id, version, at)
	}
	return true, nil
}
func (f *fakeStore) DeclareCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int, action model.SagaAction) (bool, error) {
	f.log.add("DeclareCancellationTx")
	if f.declareCancel != nil {
		return f.declareCancel(ctx, tx, id, version, action)
	}
	return true, nil
}
func (f *fakeStore) FinalizeCancellationTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	f.log.add("FinalizeCancellationTx")
	if f.finalizeCancel != nil {
		return f.finalizeCancel(ctx, tx, id, version)
	}
	return true, nil
}
func (f *fakeStore) ClearContractSignedAtTx(ctx context.Context, tx *sql.Tx, id string) error {
	f.log.add("ClearContractSignedAtTx")
	if f.clearSigned != nil {
		return f.clearSigned(ctx, tx, id)
	}
	return nil
}
func (f *fakeStore) GetSagaByOrderActionTx(ctx context.Context, tx *sql.Tx, orderID string, action model.SagaAction, bizNo string) (*model.SagaCompensation, error) {
	f.log.add("GetSagaByOrderActionTx")
	if f.getSaga != nil {
		return f.getSaga(ctx, tx, orderID, action, bizNo)
	}
	return nil, nil
}
func (f *fakeStore) GetSagaByID(ctx context.Context, id string) (*model.SagaCompensation, error) {
	f.log.add("GetSagaByID")
	if f.getSagaByID != nil {
		return f.getSagaByID(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) UpsertSagaTx(ctx context.Context, tx *sql.Tx, row model.SagaCompensation) error {
	f.log.add("UpsertSagaTx")
	if f.upsertSaga != nil {
		return f.upsertSaga(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) MarkSagaAttemptTx(ctx context.Context, tx *sql.Tx, id string, attempts int, delay time.Duration, reason string, at time.Time) error {
	f.log.add("MarkSagaAttemptTx")
	if f.markAttempt != nil {
		return f.markAttempt(ctx, tx, id, attempts, delay, reason, at)
	}
	return nil
}
func (f *fakeStore) MarkSagaTerminalTx(ctx context.Context, tx *sql.Tx, id string, status model.SagaStatus, reason string, at time.Time) error {
	f.log.add("MarkSagaTerminalTx")
	if f.markTerminal != nil {
		return f.markTerminal(ctx, tx, id, status, reason, at)
	}
	return nil
}
func (f *fakeStore) ReplaySagaTx(ctx context.Context, tx *sql.Tx, id string, at time.Time) (bool, error) {
	f.log.add("ReplaySagaTx")
	if f.replaySaga != nil {
		return f.replaySaga(ctx, tx, id, at)
	}
	return true, nil
}
func (f *fakeStore) ListDueSaga(ctx context.Context) ([]model.SagaCompensation, error) {
	f.log.add("ListDueSaga")
	if f.listDueSaga != nil {
		return f.listDueSaga(ctx)
	}
	return nil, nil
}
func (f *fakeStore) GetMedia(ctx context.Context, objectKey string) (*model.OrderMedia, error) {
	f.log.add("GetMedia")
	if f.getMedia != nil {
		return f.getMedia(ctx, objectKey)
	}
	return nil, nil
}
func (f *fakeStore) InsertMediaTx(ctx context.Context, tx *sql.Tx, row model.OrderMedia) error {
	f.log.add("InsertMediaTx")
	if f.insertMedia != nil {
		return f.insertMedia(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) JudgeMediaTx(ctx context.Context, tx *sql.Tx, objectKey string, usable bool, at time.Time) (bool, error) {
	f.log.add("JudgeMediaTx")
	if f.judgeMedia != nil {
		return f.judgeMedia(ctx, tx, objectKey, usable, at)
	}
	return true, nil
}
func (f *fakeStore) GetLatestQCReportTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.QCReport, error) {
	f.log.add("GetLatestQCReportTx")
	if f.latestQC != nil {
		return f.latestQC(ctx, tx, orderID)
	}
	return nil, nil
}
func (f *fakeStore) InsertQCReportTx(ctx context.Context, tx *sql.Tx, row model.QCReport) error {
	f.log.add("InsertQCReportTx")
	if f.insertQC != nil {
		return f.insertQC(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) InsertProgressTx(ctx context.Context, tx *sql.Tx, row model.FulfillmentProgress) error {
	f.log.add("InsertProgressTx")
	if f.insertProgress != nil {
		return f.insertProgress(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) InsertShippingTx(ctx context.Context, tx *sql.Tx, row model.Shipping) error {
	f.log.add("InsertShippingTx")
	if f.insertShipping != nil {
		return f.insertShipping(ctx, tx, row)
	}
	return nil
}
func (f *fakeStore) GetShippingTx(ctx context.Context, tx *sql.Tx, orderID string) (*model.Shipping, error) {
	f.log.add("GetShippingTx")
	if f.getShipping != nil {
		return f.getShipping(ctx, tx, orderID)
	}
	return nil, nil
}
func (f *fakeStore) UpdateShippingBLTx(ctx context.Context, tx *sql.Tx, orderID, blKey string) error {
	f.log.add("UpdateShippingBLTx")
	if f.updateBL != nil {
		return f.updateBL(ctx, tx, orderID, blKey)
	}
	return nil
}
func (f *fakeStore) AssignInspectorTx(ctx context.Context, tx *sql.Tx, id string, version int, inspectorID string) (bool, error) {
	f.log.add("AssignInspectorTx")
	if f.assign != nil {
		return f.assign(ctx, tx, id, version, inspectorID)
	}
	return true, nil
}
func (f *fakeStore) FinishStuckOrderTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	f.log.add("FinishStuckOrderTx")
	if f.finishStuck != nil {
		return f.finishStuck(ctx, tx, id, version)
	}
	return true, nil
}
func (f *fakeStore) ListMediaCleanupCandidates(ctx context.Context, limit int) ([]model.OrderMedia, error) {
	f.log.add("ListMediaCleanupCandidates")
	if f.listMediaCleanup != nil {
		return f.listMediaCleanup(ctx, limit)
	}
	return nil, nil
}
func (f *fakeStore) ClaimMediaCleanupTx(ctx context.Context, tx *sql.Tx, key string) (bool, error) {
	f.log.add("ClaimMediaCleanupTx")
	if f.claimCleanup != nil {
		return f.claimCleanup(ctx, tx, key)
	}
	return true, nil
}
func (f *fakeStore) DeleteMediaTx(ctx context.Context, tx *sql.Tx, key string) error {
	f.log.add("DeleteMediaTx")
	if f.deleteMedia != nil {
		return f.deleteMedia(ctx, tx, key)
	}
	return nil
}
func (f *fakeStore) ClearMediaCleanupClaimTx(ctx context.Context, tx *sql.Tx, key string) error {
	f.log.add("ClearMediaCleanupClaimTx")
	if f.clearClaim != nil {
		return f.clearClaim(ctx, tx, key)
	}
	return nil
}

func (f *fakeStore) GetPublishDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	f.log.add("GetPublishDeadLetter")
	if f.getPubDL != nil {
		return f.getPubDL(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) GetConsumeDeadLetter(ctx context.Context, id string) (*model.DeadLetterItem, error) {
	f.log.add("GetConsumeDeadLetter")
	if f.getConsDL != nil {
		return f.getConsDL(ctx, id)
	}
	return nil, nil
}
func (f *fakeStore) AggregateOrderStats(ctx context.Context, fl model.StatsFilter) (model.OrderStats, error) {
	f.log.add("AggregateOrderStats")
	if f.aggregateStats != nil {
		return f.aggregateStats(ctx, fl)
	}
	return model.OrderStats{}, nil
}
func (f *fakeStore) ListSagaOps(ctx context.Context, page, pageSize int, status string) ([]model.SagaOpsItem, int64, error) {
	f.log.add("ListSagaOps")
	if f.listSagaOps != nil {
		return f.listSagaOps(ctx, page, pageSize, status)
	}
	return nil, 0, nil
}
func (f *fakeStore) ListReopenExhausted(ctx context.Context, page, pageSize int) ([]model.ReopenExhaustedItem, int64, error) {
	f.log.add("ListReopenExhausted")
	if f.listReopen != nil {
		return f.listReopen(ctx, page, pageSize)
	}
	return nil, 0, nil
}
func (f *fakeStore) ListStuckOrdersPaged(ctx context.Context, page, pageSize int) ([]model.StuckOrder, int64, error) {
	f.log.add("ListStuckOrdersPaged")
	if f.listStuckPaged != nil {
		return f.listStuckPaged(ctx, page, pageSize)
	}
	return nil, 0, nil
}
func (f *fakeStore) ListDeadLetters(ctx context.Context, page, pageSize int) ([]model.DeadLetterItem, int64, error) {
	f.log.add("ListDeadLetters")
	if f.listDL != nil {
		return f.listDL(ctx, page, pageSize)
	}
	return nil, 0, nil
}

func (f *fakeStore) SaveSupplierSelectionTx(ctx context.Context, tx *sql.Tx, id string, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error) {
	f.log.add("SaveSupplierSelectionTx")
	if f.saveSelection != nil {
		return f.saveSelection(ctx, tx, id, version, supplierID, leadDays, selectedAt)
	}
	return true, nil
}
func (f *fakeStore) PersistSelectionFactsTx(ctx context.Context, tx *sql.Tx, id string, from model.Status, version int, supplierID string, leadDays *int, selectedAt time.Time) (bool, error) {
	f.log.add("PersistSelectionFactsTx:" + string(from))
	if f.persistSelection != nil {
		return f.persistSelection(ctx, tx, id, from, version, supplierID, leadDays, selectedAt)
	}
	return true, nil
}
func (f *fakeStore) AdvanceSourcingToSelectedTx(ctx context.Context, tx *sql.Tx, id string, version int) (bool, error) {
	f.log.add("AdvanceSourcingToSelectedTx")
	if f.advanceSourcingSelected != nil {
		return f.advanceSourcingSelected(ctx, tx, id, version)
	}
	return true, nil
}
func (f *fakeStore) NextDBSequenceTx(ctx context.Context, tx *sql.Tx, day string) (uint64, error) {
	f.log.add("NextDBSequenceTx")
	if f.nextDBSeq != nil {
		return f.nextDBSeq(ctx, tx, day)
	}
	return 1, nil
}
func (f *fakeStore) ListStuckOrders(ctx context.Context, quoteWindow time.Duration) ([]model.StuckOrder, error) {
	f.log.add("ListStuckOrders")
	if f.listStuck != nil {
		return f.listStuck(ctx, quoteWindow)
	}
	return nil, nil
}

// —— 下游 fake（记录请求、返回预设响应）——

type fakeUsers struct {
	log   *callLog
	resp  map[string]*userv1.GetUserResponse
	err   map[string]error
	mu    sync.Mutex
	calls []string
}

func (f *fakeUsers) GetUser(ctx context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	f.log.add("GetUser:" + req.GetUserId())
	f.mu.Lock()
	f.calls = append(f.calls, req.GetUserId())
	f.mu.Unlock()
	if e := f.err[req.GetUserId()]; e != nil {
		return nil, mapGRPC(e)
	}
	if r := f.resp[req.GetUserId()]; r != nil {
		return r, nil
	}
	return &userv1.GetUserResponse{User: &userv1.User{UserId: req.GetUserId(), Name: "name-" + req.GetUserId(), Role: "customer", RegionId: 1, SalesId: "s1"}}, nil
}

type fakeCatalog struct {
	log      *callLog
	sku      map[string]*productv1.GetSkuResponse
	skuErr   map[string]error
	price    map[string]*productv1.GetProductPriceResponse
	priceErr map[string]error
	mu       sync.Mutex
	priceReq []*productv1.GetProductPriceRequest
}

func (f *fakeCatalog) GetSku(ctx context.Context, req *productv1.GetSkuRequest) (*productv1.GetSkuResponse, error) {
	f.log.add("GetSku:" + req.GetSkuId())
	if e := f.skuErr[req.GetSkuId()]; e != nil {
		return nil, mapGRPC(e)
	}
	if r := f.sku[req.GetSkuId()]; r != nil {
		return r, nil
	}
	return &productv1.GetSkuResponse{
		SkuId: req.GetSkuId(), ProductId: "p-" + req.GetSkuId(), ProductName: "产品",
		Spec: "规格", Category: "porcelain", Pattern: "花色", Moq: 1,
	}, nil
}
func (f *fakeCatalog) GetProductPrice(ctx context.Context, req *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
	f.log.add("GetProductPrice:" + req.GetSkuId())
	f.mu.Lock()
	f.priceReq = append(f.priceReq, req)
	f.mu.Unlock()
	if e := f.priceErr[req.GetSkuId()]; e != nil {
		return nil, mapGRPC(e)
	}
	if r := f.price[req.GetSkuId()]; r != nil {
		return r, nil
	}
	return &productv1.GetProductPriceResponse{Price: money("10.00")}, nil
}

type fakeCoupons struct {
	log         *callLog
	validate    *productv1.ValidateCouponResponse
	valErr      error
	valReq      *productv1.ValidateCouponRequest
	redeem      *productv1.RedeemCouponResponse
	redeemErr   error
	redeemReq   *productv1.RedeemCouponRequest
	rollback    *productv1.RollbackCouponResponse
	rollErr     error
	rollbackReq *productv1.RollbackCouponRequest
	queryOp     *productv1.QueryCouponOperationResponse
	queryErr    error
}

func (f *fakeCoupons) ValidateCoupon(ctx context.Context, req *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
	f.log.add("ValidateCoupon")
	f.valReq = req
	if f.valErr != nil {
		return nil, mapGRPC(f.valErr)
	}
	if f.validate != nil {
		return f.validate, nil
	}
	return &productv1.ValidateCouponResponse{Valid: true, CouponAmount: money("0.00")}, nil
}
func (f *fakeCoupons) RedeemCoupon(ctx context.Context, req *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
	f.log.add("RedeemCoupon")
	f.redeemReq = req
	if f.redeemErr != nil {
		return nil, mapGRPC(f.redeemErr)
	}
	if f.redeem != nil {
		return f.redeem, nil
	}
	return &productv1.RedeemCouponResponse{}, nil
}
func (f *fakeCoupons) RollbackCoupon(ctx context.Context, req *productv1.RollbackCouponRequest) (*productv1.RollbackCouponResponse, error) {
	f.log.add("RollbackCoupon")
	f.rollbackReq = req
	if f.rollErr != nil {
		return nil, mapGRPC(f.rollErr)
	}
	if f.rollback != nil {
		return f.rollback, nil
	}
	return &productv1.RollbackCouponResponse{Result: productv1.RollbackResult_ROLLBACK_RESULT_ROLLED_BACK}, nil
}
func (f *fakeCoupons) QueryCouponOperation(ctx context.Context, _ *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
	f.log.add("QueryCouponOperation")
	if f.queryErr != nil {
		return nil, mapGRPC(f.queryErr)
	}
	if f.queryOp != nil {
		return f.queryOp, nil
	}
	return &productv1.QueryCouponOperationResponse{}, nil
}

type fakeContracts struct {
	log       *callLog
	render    *cav1.ContractRenderResponse
	renderErr error
	renderReq *cav1.ContractRenderRequest
	submit    *cav1.SubmitSignatureResponse
	submitErr error
	submitReq *cav1.SubmitSignatureRequest
	voidErr   error
	voidCalls int
	status    *cav1.GetContractStatusResponse
	statusErr error
}

func (f *fakeContracts) ContractRender(ctx context.Context, req *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error) {
	f.log.add("ContractRender")
	f.renderReq = req
	if f.renderErr != nil {
		return nil, mapGRPC(f.renderErr)
	}
	if f.render != nil {
		return f.render, nil
	}
	return &cav1.ContractRenderResponse{ContractId: "ct1", HtmlContent: "<html>contract</html>", DocumentHash: "hash"}, nil
}
func (f *fakeContracts) SubmitSignature(ctx context.Context, req *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error) {
	f.log.add("SubmitSignature")
	f.submitReq = req
	if f.submitErr != nil {
		return nil, mapGRPC(f.submitErr)
	}
	if f.submit != nil {
		return f.submit, nil
	}
	return &cav1.SubmitSignatureResponse{Verified: true}, nil
}
func (f *fakeContracts) VoidContract(ctx context.Context, _ *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error) {
	f.log.add("VoidContract")
	f.voidCalls++
	if f.voidErr != nil {
		return nil, mapGRPC(f.voidErr)
	}
	return &cav1.VoidContractResponse{}, nil
}
func (f *fakeContracts) GetContractStatus(ctx context.Context, _ *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error) {
	f.log.add("GetContractStatus")
	if f.statusErr != nil {
		return nil, mapGRPC(f.statusErr)
	}
	if f.status != nil {
		return f.status, nil
	}
	return &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_GENERATED}, nil
}

type fakePayments struct {
	mu         sync.Mutex
	log        *callLog
	create     *paymentv1.CreatePaymentResponse
	createErr  error
	createReq  *paymentv1.CreatePaymentRequest
	query      *paymentv1.QueryPaymentResponse
	queryErr   error
	queryCalls int
	confirm    *paymentv1.ConfirmPayResponse
	confirmErr error
	closeResp  *paymentv1.ClosePaymentResponse
	closeErr   error
	refund     *paymentv1.RefundResponse
	refundErr  error
	refundReq  []*paymentv1.RefundRequest
}

func (f *fakePayments) CreatePayment(ctx context.Context, req *paymentv1.CreatePaymentRequest) (*paymentv1.CreatePaymentResponse, error) {
	f.log.add("CreatePayment")
	f.createReq = req
	if f.createErr != nil {
		return nil, mapGRPC(f.createErr)
	}
	if f.create != nil {
		return f.create, nil
	}
	return &paymentv1.CreatePaymentResponse{
		PaymentNo: "PAY-1", PayToken: "token-1", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT,
		BizNo: req.GetBizNo(), Seq: req.GetSeq(),
	}, nil
}
func (f *fakePayments) ConfirmPay(ctx context.Context, _ *paymentv1.ConfirmPayRequest) (*paymentv1.ConfirmPayResponse, error) {
	f.log.add("ConfirmPay")
	if f.confirmErr != nil {
		return nil, mapGRPC(f.confirmErr)
	}
	if f.confirm != nil {
		return f.confirm, nil
	}
	return &paymentv1.ConfirmPayResponse{}, nil
}
func (f *fakePayments) Refund(ctx context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
	f.log.add("Refund")
	f.mu.Lock()
	f.refundReq = append(f.refundReq, req)
	f.mu.Unlock()
	if f.refundErr != nil {
		return nil, mapGRPC(f.refundErr)
	}
	if f.refund != nil {
		return f.refund, nil
	}
	return &paymentv1.RefundResponse{}, nil
}
func (f *fakePayments) ClosePayment(ctx context.Context, _ *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
	f.log.add("ClosePayment")
	if f.closeErr != nil {
		return nil, mapGRPC(f.closeErr)
	}
	if f.closeResp != nil {
		return f.closeResp, nil
	}
	return &paymentv1.ClosePaymentResponse{}, nil
}
func (f *fakePayments) QueryPayment(ctx context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
	f.log.add("QueryPayment")
	f.queryCalls++
	if f.queryErr != nil {
		return nil, mapGRPC(f.queryErr)
	}
	if f.query != nil {
		return f.query, nil
	}
	return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT}, nil
}

// fakeSeq 取号器（记录调用与 tx  presence：Redis 路径不接 tx、DB 路径必须复用调用方 tx）。
type fakeSeq struct {
	log      *callLog
	redisNo  string
	redisErr error
	dbNo     string
	dbErr    error
	dbCalls  int
	dbTxNil  []bool
	redisCnt int
}

func (f *fakeSeq) NextRedisOrderNo(ctx context.Context) (string, error) {
	f.log.add("NextRedisOrderNo")
	f.redisCnt++
	if f.redisErr != nil {
		return "", f.redisErr
	}
	if f.redisNo != "" {
		return f.redisNo, nil
	}
	return "ORD-20261121-1", nil
}
func (f *fakeSeq) NextDBOrderNo(ctx context.Context, tx *sql.Tx) (string, error) {
	f.log.add("NextDBOrderNo")
	f.dbCalls++
	f.dbTxNil = append(f.dbTxNil, tx == nil)
	if f.dbErr != nil {
		return "", f.dbErr
	}
	if f.dbNo != "" {
		return f.dbNo, nil
	}
	return "ORD-20261121-2", nil
}

type fakeClock struct{ t time.Time }

func (f fakeClock) Now() time.Time { return f.t }

type fakeMetrics struct {
	mu     sync.Mutex
	counts map[string]int
}

func newFakeMetrics() *fakeMetrics { return &fakeMetrics{counts: map[string]int{}} }
func (m *fakeMetrics) inc(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[key]++
}
func (m *fakeMetrics) get(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts[key]
}
func (m *fakeMetrics) IncSagaCompensationFailure(action string) { m.inc("saga_failure:" + action) }
func (m *fakeMetrics) IncPaymentSucceededAfterCancel()          { m.inc("after_cancel") }
func (m *fakeMetrics) IncPaymentSucceededAfterCompleted()       { m.inc("after_completed") }
func (m *fakeMetrics) SetStuckCount(status string, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts["stuck:"+status] = count
}
func (m *fakeMetrics) IncUploadRejected(reason string)        { m.inc("upload_rejected:" + reason) }
func (m *fakeMetrics) IncUploadPresignRejected(reason string) { m.inc("presign_rejected:" + reason) }
func (m *fakeMetrics) IncRedisWriteFailed(op string)          { m.inc("redis_failed:" + op) }

type fakeClaimer struct {
	first bool
	err   error
	log   *callLog
	calls int
}

func (f *fakeClaimer) ClaimProcessed(ctx context.Context, tx *sql.Tx, eventID, eventType string) (bool, error) {
	if f.log != nil {
		f.log.add("ClaimProcessed:" + eventType)
	}
	f.calls++
	return f.first, f.err
}

// fakeTx 事务入口（fake store 不校验 tx；记录事务边界供顺序断言）。
func fakeTx(t *testing.T, log *callLog) store.TxFunc {
	return func(ctx context.Context, fn func(tx *sql.Tx) error) error {
		log.add("TxBegin")
		db, mock, err := sqlmock.New()
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		mock.ExpectBegin()
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			mock.ExpectRollback()
			_ = tx.Rollback()
			log.add("TxEnd")
			require.NoError(t, mock.ExpectationsWereMet(), "事务回滚期望须全部满足")
			return err
		}
		mock.ExpectCommit()
		_ = tx.Commit()
		log.add("TxEnd")
		require.NoError(t, mock.ExpectationsWereMet(), "事务提交期望须全部满足")
		return nil
	}
}

// mapGRPC 模拟组件③适配器的错误包装（apperr 映射 + 原始 gRPC error 双 Unwrap），
// 使 fake 端口返回的错误形态与生产一致。
func mapGRPC(err error) error {
	if err == nil {
		return nil
	}
	appErr, _ := apperr.FromGRPCErrorWithFallback(err)
	return fmt.Errorf("%w: %w", appErr, err)
}

// testDeps 构造标准测试依赖（happy path 预设；用例按需覆写）。
func testDeps(t *testing.T) (Deps, *fakeStore, *fakeUsers, *fakeCatalog, *fakeCoupons, *fakeContracts, *fakePayments, *fakeSeq, *callLog) {
	d, fs, fu, fc, fcp, fct, fp, fseq, log, _ := testDepsWithObs(t)
	return d, fs, fu, fc, fcp, fct, fp, fseq, log
}

func testDepsWithObs(t *testing.T) (Deps, *fakeStore, *fakeUsers, *fakeCatalog, *fakeCoupons, *fakeContracts, *fakePayments, *fakeSeq, *callLog, *observer.ObservedLogs) {
	t.Helper()
	obs := testutil.ObserverLogger(t)
	log := &callLog{}
	fs := &fakeStore{log: log}
	fu := &fakeUsers{log: log, resp: map[string]*userv1.GetUserResponse{}, err: map[string]error{}}
	fc := &fakeCatalog{log: log, sku: map[string]*productv1.GetSkuResponse{}, skuErr: map[string]error{}, price: map[string]*productv1.GetProductPriceResponse{}, priceErr: map[string]error{}}
	fcp := &fakeCoupons{log: log}
	fct := &fakeContracts{log: log}
	fp := &fakePayments{log: log}
	fseq := &fakeSeq{log: log}
	d := Deps{
		Store: fs, Tx: fakeTx(t, log),
		Users: fu, Catalog: fc, Coupons: fcp, Contracts: fct, Payments: fp,
		Seq: fseq, Claimer: &fakeClaimer{first: true, log: log},
		Clock:   fakeClock{t: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)},
		Metrics: newFakeMetrics(), QuoteWindow: 72 * time.Hour,
	}
	return d, fs, fu, fc, fcp, fct, fp, fseq, log, obs
}

// money 测试用 common.v1.Money 构造。
func money(amount string) *commonv1.Money {
	return &commonv1.Money{Amount: amount, CurrencyCode: "USD"}
}

// fakeMedia S3 媒体窄端口 fake（HeadObject 预设 / PresignGet URL）。
type fakeMedia struct {
	log      *callLog
	headSize int64
	headMIME string
	headErr  error
	putURL   string
	getURL   string
	delErr   error
	delCalls int
}

func (f *fakeMedia) PresignPut(ctx context.Context, bucket, key, contentType string, ttl time.Duration) (string, time.Time, error) {
	if f.log != nil {
		f.log.add("PresignPut")
	}
	u := f.putURL
	if u == "" {
		u = "http://public/upload"
	}
	return u, time.Now().UTC().Add(ttl), nil
}
func (f *fakeMedia) PresignGet(ctx context.Context, bucket, key string, ttl time.Duration) (string, time.Time, error) {
	if f.log != nil {
		f.log.add("PresignGet")
	}
	u := f.getURL
	if u == "" {
		u = "http://public/download"
	}
	return u, time.Now().UTC().Add(ttl), nil
}
func (f *fakeMedia) HeadObject(ctx context.Context, bucket, key string) (int64, string, error) {
	if f.log != nil {
		f.log.add("HeadObject")
	}
	if f.headErr != nil {
		return 0, "", f.headErr
	}
	return f.headSize, f.headMIME, nil
}
func (f *fakeMedia) DeleteObject(ctx context.Context, bucket, key string) error {
	if f.log != nil {
		f.log.add("DeleteObject")
	}
	f.delCalls++
	return f.delErr
}
