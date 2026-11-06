//go:build integration

// 集成测试：真实 MySQL Store + 真实 Redis Idempotency + 真实容器三 checker，
// fake Metrics / Publisher（业务断言焦点在 DB / Redis 竞态与 RPC 契约，
// 不测 Sarama 自身；Kafka 侧 readiness 用真实 sarama.Client，H5）。
package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IBM/sarama"
	dbpkg "github.com/cfac120/ganfanon/pkg/db"
	"github.com/cfac120/ganfanon/pkg/db/dbtest"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/health"
	"github.com/cfac120/ganfanon/pkg/health/kafkacheck"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	paymentgrpc "github.com/cfac120/ganfanon/services/payment-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/store"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// --- 测试 fakes / helpers（本包自持，不跨包共享 _test 文件）---

const testJWTSecret = "0123456789012345678901234567890123456789012"

var testHMACKey = []byte("0123456789abcdef0123456789abcdef")

func testNow() time.Time { return time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC) }

var errBoom = errors.New("boom")

func mustDecide(ok bool) service.DecisionFunc {
	return func() (bool, error) { return ok, nil }
}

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

func (f *fakePublisher) eventsCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakePublisher) countByType(eventType string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.events {
		if e.EventType == eventType {
			n++
		}
	}
	return n
}

type fakeMetrics struct {
	mu               sync.Mutex
	reopenExhausted  map[string]int
	redisWriteFailed map[string]int
}

func newFakeMetrics() *fakeMetrics {
	return &fakeMetrics{reopenExhausted: map[string]int{}, redisWriteFailed: map[string]int{}}
}

func (f *fakeMetrics) IncReopenExhausted(t string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reopenExhausted[t]++
}

func (f *fakeMetrics) IncRedisWriteFailed(op string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redisWriteFailed[op]++
}

// createReq 是便捷构造 CreateInput 的测试辅助。
func createReq(bizNo string, seq uint32) service.CreateInput {
	return service.CreateInput{
		BizNo: bizNo, OrderID: "o1", Amount: "100.00", CurrencyCode: "USD",
		PaymentType: model.PaymentTypeDeposit, PaymentMethod: model.PaymentMethodAlipay,
		TimeoutMinutes: 30, Seq: seq,
	}
}

// createReqFor 按指定 orderID 构造（跨订单场景避免 seq 冲突）。
func createReqFor(orderID, bizNo string, seq uint32) service.CreateInput {
	in := createReq(bizNo, seq)
	in.OrderID = orderID
	return in
}

func createProtoReq(in service.CreateInput) *paymentv1.CreatePaymentRequest {
	return &paymentv1.CreatePaymentRequest{
		BizNo: in.BizNo, OrderId: in.OrderID,
		Amount:         &commonv1.Money{Amount: in.Amount, CurrencyCode: in.CurrencyCode},
		PaymentType:    enumOf(in.PaymentType),
		PaymentMethod:  methodEnumOf(in.PaymentMethod),
		TimeoutMinutes: in.TimeoutMinutes, Seq: in.Seq,
	}
}

func enumOf(s string) paymentv1.PaymentType {
	if s == model.PaymentTypeBalance {
		return paymentv1.PaymentType_PAYMENT_TYPE_BALANCE
	}
	return paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT
}

func methodEnumOf(s string) paymentv1.PaymentMethod {
	switch s {
	case model.PaymentMethodPaypal:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_PAYPAL
	case model.PaymentMethodTT:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_T_T
	default:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_ALIPAY
	}
}

// confirmReq 经 QueryPayment 取服务端重算的 pay_token 构造确认请求
// （收银台真实路径：token 不落库、由服务按库内回读值下发，PAY2 / PAY11）。
// 查询失败由 require 报告而非 panic：panic 会让子 goroutine 直接终止测试进程、
// 且不写入 confirmErr，令主 goroutine 挂死到 go test 全局超时（GR103）。
func (f *itSvc) confirmReq(t *testing.T, ctx context.Context, paymentNo string) *paymentv1.ConfirmPayRequest {
	t.Helper()
	q, err := f.client.QueryPayment(callerCtx(ctx, "order-svc"), &paymentv1.QueryPaymentRequest{
		PaymentNo: &paymentNo,
	})
	require.NoError(t, err, "integration: confirmReq query failed")
	return &paymentv1.ConfirmPayRequest{PaymentNo: paymentNo, PayToken: q.PayToken}
}

func refundReq(refundNo, bizNo string, amount *commonv1.Money) *paymentv1.RefundRequest {
	return &paymentv1.RefundRequest{RefundNo: refundNo, BizNo: bizNo, Amount: amount}
}

// itSvc 装配真实 MySQL / Redis 与 bufconn 完整标准链的测试服务。
type itSvc struct {
	s      *service.Service
	st     store.Store
	db     *sql.DB
	rdb    *redis.Client
	pub    *fakePublisher
	m      *fakeMetrics
	now    *atomic.Int64 // UnixNano（UTC）；GR105：主 goroutine 写 / server goroutine 读经 atomic 保护
	client paymentv1.PaymentServiceClient
}

func newITService(t *testing.T, decide service.DecisionFunc) *itSvc {
	t.Helper()
	SkipIfShort(t)
	testutil.ObserverLogger(t)

	db := DB(t, "../../migrations/000001_create_payment_tables.up.sql")
	rdb := Redis(t)
	st := store.NewMySQLStore(db)
	idem := service.NewRedisIdempotency(rdb)
	pub := &fakePublisher{}
	m := newFakeMetrics()
	clock := &atomic.Int64{}
	clock.Store(testNow().UnixNano())
	auth := grpcx.NewStatsAuthenticator("payment-svc", testJWTSecret, "", grpcx.StatsViewerRoles()...)

	svc, err := service.NewService(service.Deps{
		Store: st, Idem: idem, Publisher: pub, Metrics: m,
		HMACKey: testHMACKey, Decide: decide,
		Now: func() time.Time { return time.Unix(0, clock.Load()).UTC() },
		Tx: func(ctx context.Context, fn func(*sql.Tx) error) error {
			return dbpkg.WithTx(ctx, db, fn)
		},
	})
	require.NoError(t, err)

	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(
		grpcx.NewServerUnaryInterceptors([]string{"order-svc", "gateway"}, validator)...,
	))
	paymentv1.RegisterPaymentServiceServer(srv, paymentgrpc.NewPaymentServer(svc, auth))
	_, hclean := health.RegisterGRPCHealth(srv)
	t.Cleanup(hclean)

	conn := serveBufconn(t, srv, "bufnet")
	return &itSvc{
		s: svc, st: st, db: db, rdb: rdb, pub: pub, m: m, now: clock,
		client: paymentv1.NewPaymentServiceClient(conn),
	}
}

// serveBufconn 在 bufconn 上启动 srv 并返回直连客户端；Serve / Stop / Close 均由 cleanup 收尾。
func serveBufconn(t *testing.T, srv *grpc.Server, target string) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///"+target,
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// createRPC 走 bufconn 完整链创建（caller=order-svc）。
func (f *itSvc) createRPC(ctx context.Context, in service.CreateInput) (*paymentv1.CreatePaymentResponse, error) {
	return f.client.CreatePayment(callerCtx(ctx, "order-svc"), createProtoReq(in))
}

func (f *itSvc) txStatus(t *testing.T, bizNo string) string {
	t.Helper()
	var st string
	require.NoError(t, f.db.QueryRowContext(t.Context(),
		"SELECT status FROM transactions WHERE biz_no = ?", bizNo).Scan(&st))
	return st
}

func (f *itSvc) txCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM transactions").Scan(&n))
	return n
}

func (f *itSvc) refundCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM refunds").Scan(&n))
	return n
}

// callerCtx 注入服务间调用方标识（x-caller-service）。
func callerCtx(ctx context.Context, caller string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, caller)
}

// outgoingStatsCtx 构造带 GW6 透传 JWT 的出站 metadata ctx（bufconn 客户端调用用）。
func outgoingStatsCtx(t *testing.T, role, secret string) context.Context {
	t.Helper()
	token, err := jwtx.GenerateAccessToken("U-op", role, 1, secret)
	require.NoError(t, err)
	return metadata.AppendToOutgoingContext(t.Context(), grpcx.MDKeyAuthorization, "Bearer "+token)
}

// TestIntegration_SchemaStructAlignment VerifyColumns 两表 missing / extra 均为空（D14），
// 且库内恰为 transactions / refunds 两表（无 outbox 或其他额外表）。
func TestIntegration_SchemaStructAlignment(t *testing.T) {
	f := newITService(t, mustDecide(true))

	missing, extra, err := dbtest.VerifyColumns[model.Transaction](f.db, "transactions")
	require.NoError(t, err)
	assert.Empty(t, missing, "Transaction 缺列")
	assert.Empty(t, extra, "Transaction 多余列")

	missing, extra, err = dbtest.VerifyColumns[model.Refund](f.db, "refunds")
	require.NoError(t, err)
	assert.Empty(t, missing, "Refund 缺列")
	assert.Empty(t, extra, "Refund 多余列")

	rows, err := f.db.QueryContext(t.Context(), "SHOW TABLES")
	require.NoError(t, err)
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, rows.Err())
	assert.ElementsMatch(t, []string{"refunds", "transactions"}, tables, "无 outbox 或其他额外表")
}

// TestIntegration_IdempotentCreate 幂等不派生新单（PAY5 / PAY17）：
// 顺序重放、FAILED / CLOSED 后重放均只有一行、payment_no 不变；占位在飞 → Aborted；
// 并发同 biz_no 一成一落败（Aborted 或原行重放），绝不派生第二行。
func TestIntegration_IdempotentCreate(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	in := createReq("o1-DEPOSIT-1", 1)

	first, err := f.createRPC(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, 1, f.txCount(t))

	second, err := f.createRPC(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, first.PaymentNo, second.PaymentNo, "重放必须回原行 payment_no")
	assert.False(t, second.ReopenRejected, "重放 reopen_rejected=false（PAY2 限定）")
	assert.Equal(t, 1, f.txCount(t), "重放不得派生新单")
	assert.Zero(t, f.pub.eventsCount())

	for _, st := range []string{model.StatusFailed, model.StatusClosed} {
		_, err := f.db.ExecContext(ctx, "UPDATE transactions SET status = ? WHERE biz_no = ?", st, in.BizNo)
		require.NoError(t, err)
		resp, err := f.createRPC(ctx, in)
		require.NoError(t, err)
		assert.Equal(t, first.PaymentNo, resp.PaymentNo)
		assert.Equal(t, 1, f.txCount(t))
	}

	// 占位在飞：落败方 Aborted（PAY5 ①），不查历史、不落新单
	require.NoError(t, f.rdb.Set(ctx, "pay:idem:o1-DEPOSIT-2:CREATE", "PENDING:other", 60*time.Second).Err())
	_, err = f.createRPC(ctx, createReq("o1-DEPOSIT-2", 2))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err), "落败方必须 Aborted")
	require.NoError(t, f.rdb.Del(ctx, "pay:idem:o1-DEPOSIT-2:CREATE").Err())

	// 并发同 biz_no（不同三元组先占）：一对同 biz_no 同时创建
	var wg sync.WaitGroup
	results := make([]error, 2)
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := f.createRPC(ctx, createReq("o1-DEPOSIT-3", 2))
			results[i] = err
		}()
	}
	close(start)
	wg.Wait()
	okCount, aborted := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			okCount++
		case status.Code(err) == codes.Aborted:
			aborted++
		}
	}
	assert.GreaterOrEqual(t, okCount, 1, "至少一方成功")
	assert.Equal(t, 2-okCount, aborted, "落败方只能是 Aborted（占位在飞）或同 biz_no 原行重放")
	var n int
	require.NoError(t, f.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM transactions WHERE biz_no = 'o1-DEPOSIT-3'").Scan(&n))
	assert.Equal(t, 1, n, "同 biz_no 永不派生第二行")
}

// TestIntegration_SeqConflict 不同 biz_no 相同三元组并发：一成一 Aborted、仅一行
// （PAY17 并发组合唯一冲突：不得置 reopen_rejected=true 返回另一 biz_no 的支付单）。
func TestIntegration_SeqConflict(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()

	_, err := f.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	// 种子行置 CLOSED：让并发双方都走到组合 seq 冲突判定，避免活动 INIT 准入拒绝抢先
	_, err = f.db.ExecContext(ctx, "UPDATE transactions SET status = 'CLOSED' WHERE biz_no = 'o1-DEPOSIT-1'")
	require.NoError(t, err)

	var wg sync.WaitGroup
	results := make([]error, 2)
	resps := make([]*paymentv1.CreatePaymentResponse, 2)
	start := make(chan struct{})
	bizNos := []string{"o1-DEPOSIT-A", "o1-DEPOSIT-B"}
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, err := f.createRPC(ctx, createReq(bizNos[i], 2))
			results[i], resps[i] = err, r
		}()
	}
	close(start)
	wg.Wait()
	okCount, aborted, rejectedReplay := 0, 0, 0
	for i := range 2 {
		switch {
		case results[i] == nil && !resps[i].ReopenRejected:
			okCount++
		case status.Code(results[i]) == codes.Aborted:
			aborted++
		case results[i] == nil && resps[i].ReopenRejected:
			rejectedReplay++
		}
	}
	assert.Equal(t, 1, okCount, "恰一方真正落库")
	assert.Equal(t, 1, aborted, "落败方必须 Aborted（PAY17 并发组合唯一冲突）")
	assert.Zero(t, rejectedReplay, "不得以 reopen_rejected=true 返回另一 biz_no 的支付单（PAY17）")
	assert.Equal(t, 2, f.txCount(t), "三元组并发只落一行")
}

// TestIntegration_CloseConfirmRace 关单与付款竞态（GC32 / PAY12 / PAY6）：
// 阻塞决策器令 Confirm 持 PENDING → Close Aborted；放行后 Close 不得覆盖 SUCCESS、
// 只有 succeeded 事件；Close 先胜时 Confirm FailedPrecondition、只有 closed 事件。
func TestIntegration_CloseConfirmRace(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	// 任一前置断言提前 FailNow 也须放行决策器，避免 Confirm goroutine 永久阻塞（GR103）。
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	ctx := t.Context()
	blocking := func() (bool, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	f := newITService(t, blocking)
	in := createReq("o1-DEPOSIT-1", 1)
	created, err := f.createRPC(ctx, in)
	require.NoError(t, err)

	rec, err := f.st.FindByBizNo(ctx, in.BizNo)
	require.NoError(t, err)
	require.NotNil(t, rec)
	// confirmReq 在主 goroutine 构造：require.NoError 不得在子 goroutine 调用（GR103）。
	confirmRequest := f.confirmReq(t, ctx, rec.PaymentNo)
	confirmErr := make(chan error, 1)
	go func() {
		_, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), confirmRequest)
		confirmErr <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("阻塞决策器未在期限内进入 Confirm")
	}
	// 等占位 PENDING 出现
	require.Eventually(t, func() bool {
		val, err := f.rdb.Get(ctx, "pay:idem:o1-DEPOSIT-1:CONFIRM").Result()
		return err == nil && len(val) >= len("PENDING:")
	}, 5*time.Second, 20*time.Millisecond)

	_, err = f.client.ClosePayment(callerCtx(ctx, "order-svc"),
		&paymentv1.ClosePaymentRequest{PaymentNo: created.PaymentNo})
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err), "Confirm 在飞时 Close 必须 Aborted")

	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-confirmErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ConfirmPay 未在期限内返回")
	}
	assert.Equal(t, model.StatusSuccess, f.txStatus(t, in.BizNo))

	_, err = f.client.ClosePayment(callerCtx(ctx, "order-svc"),
		&paymentv1.ClosePaymentRequest{PaymentNo: created.PaymentNo})
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "禁止覆盖 SUCCESS")
	assert.Equal(t, model.StatusSuccess, f.txStatus(t, in.BizNo))
	require.Equal(t, 1, f.pub.eventsCount())
	assert.Equal(t, service.EventTypeSucceeded, f.pub.events[0].EventType)

	// 对照组：Close 先胜 → Confirm FailedPrecondition、只有 closed 事件
	f2 := newITService(t, mustDecide(true))
	created2, err := f2.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	rec2, err := f2.st.FindByBizNo(ctx, in.BizNo)
	require.NoError(t, err)
	_, err = f2.client.ClosePayment(callerCtx(ctx, "order-svc"),
		&paymentv1.ClosePaymentRequest{PaymentNo: created2.PaymentNo})
	require.NoError(t, err)
	_, err = f2.client.ConfirmPay(callerCtx(ctx, "order-svc"), f2.confirmReq(t, ctx, rec2.PaymentNo))
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Equal(t, 1, f2.pub.eventsCount())
	assert.Equal(t, service.EventTypeClosed, f2.pub.events[0].EventType)
}

// TestIntegration_RefundDoublePath 退款双路径去重（PAY7）：
// 占位在飞 → Aborted；确定性 refund_no 成功一次；跨 refund_no 第二道防线回既有单号；
// 并发同 refund_no 一成一落败（Aborted 或既有行重放）；refunds 仅一行、事件只发一次。
func TestIntegration_RefundDoublePath(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	in := createReq("o1-DEPOSIT-1", 1)
	_, err := f.createRPC(ctx, in)
	require.NoError(t, err)
	rec, err := f.st.FindByBizNo(ctx, in.BizNo)
	require.NoError(t, err)
	_, err = f.client.ConfirmPay(callerCtx(ctx, "order-svc"), f.confirmReq(t, ctx, rec.PaymentNo))
	require.NoError(t, err)

	// 在飞占位 → Aborted
	require.NoError(t, f.rdb.Set(ctx, "pay:idem:o1-DEPOSIT-1:REFUND", "PENDING:other", 60*time.Second).Err())
	_, err = f.client.Refund(callerCtx(ctx, "order-svc"), refundReq("o1-DEPOSIT-1-REFUND-CANCEL", in.BizNo, nil))
	require.Error(t, err)
	assert.Equal(t, codes.Aborted, status.Code(err), "REFUND 占位在飞落败方 Aborted")
	require.NoError(t, f.rdb.Del(ctx, "pay:idem:o1-DEPOSIT-1:REFUND").Err())

	// 取消路径退款
	resp, err := f.client.Refund(callerCtx(ctx, "order-svc"), refundReq("o1-DEPOSIT-1-REFUND-CANCEL", in.BizNo, nil))
	require.NoError(t, err)
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp.RefundNo)
	assert.Equal(t, model.StatusRefunded, f.txStatus(t, in.BizNo))
	assert.Equal(t, 1, f.refundCount(t))
	assert.Equal(t, 1, f.pub.countByType(service.EventTypeRefunded), "payment.refunded 恰一次（payment.succeeded 属确认路径）")

	// 跨 refund_no 第二道防线：回既有行单号、不写第二行
	resp2, err := f.client.Refund(callerCtx(ctx, "order-svc"), refundReq("o1-DEPOSIT-1-REFUND-2", in.BizNo, nil))
	require.NoError(t, err)
	assert.Equal(t, "o1-DEPOSIT-1-REFUND-CANCEL", resp2.RefundNo, "必须回既有行 refund_no")
	assert.Equal(t, 1, f.refundCount(t))
	assert.Equal(t, 1, f.pub.countByType(service.EventTypeRefunded), "不重复发 payment.refunded")

	// 并发同 refund_no（新支付单）：一成一落败
	_, err = f.createRPC(ctx, createReqFor("o2", "o2-DEPOSIT-1", 1))
	require.NoError(t, err)
	rec2, err := f.st.FindByBizNo(ctx, "o2-DEPOSIT-1")
	require.NoError(t, err)
	_, err = f.client.ConfirmPay(callerCtx(ctx, "order-svc"), f.confirmReq(t, ctx, rec2.PaymentNo))
	require.NoError(t, err)

	var wg sync.WaitGroup
	results := make([]*paymentv1.RefundResponse, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, err := f.client.Refund(callerCtx(ctx, "order-svc"), refundReq("o2-DEPOSIT-1-REFUND-CANCEL", "o2-DEPOSIT-1", nil))
			results[i], errs[i] = r, err
		}()
	}
	close(start)
	wg.Wait()
	success, aborted := 0, 0
	for i := range 2 {
		switch {
		case errs[i] == nil:
			success++
		case status.Code(errs[i]) == codes.Aborted:
			aborted++
		}
	}
	assert.GreaterOrEqual(t, success, 1, "至少一方执行退款（另一方可能为第二道防线重放）")
	assert.Equal(t, 2-success, aborted, "落败方只能是 Aborted 或既有行重放（两者响应不可区分）")
	var n int
	require.NoError(t, f.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM refunds WHERE biz_no = 'o2-DEPOSIT-1'").Scan(&n))
	assert.Equal(t, 1, n, "并发退款不得写第二行")
	assert.Equal(t, 2, f.pub.countByType(service.EventTypeRefunded), "两个 biz_no 各发一次 refunded")
}

// TestIntegration_ReopenAfterFailure 失败后重开（GC32 / PAY17 / PAY6）：
// FAILED 后可落新单；旧单 Confirm 因非最新 seq FailedPrecondition；5 张上限 → FailedPrecondition
// 且 reopen 指标只增一次；同 biz_no 重放不受上限影响。
func TestIntegration_ReopenAfterFailure(t *testing.T) {
	f := newITService(t, mustDecide(false))
	ctx := t.Context()

	created, err := f.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	rec, err := f.st.FindByBizNo(ctx, "o1-DEPOSIT-1")
	require.NoError(t, err)
	_, err = f.client.ConfirmPay(callerCtx(ctx, "order-svc"), f.confirmReq(t, ctx, rec.PaymentNo))
	require.NoError(t, err)
	assert.Equal(t, model.StatusFailed, f.txStatus(t, "o1-DEPOSIT-1"))

	_, err = f.createRPC(ctx, createReq("o1-DEPOSIT-2", 2))
	require.NoError(t, err)
	assert.Equal(t, model.StatusInit, f.txStatus(t, "o1-DEPOSIT-2"))

	_, err = f.client.ConfirmPay(callerCtx(ctx, "order-svc"), f.confirmReq(t, ctx, rec.PaymentNo))
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "重开后旧单不可再付款（PAY6）")

	// 后续每张创建后置 CLOSED（否则下一张会被「活动 INIT」准入拒绝重放而非落新单）
	for seq := uint32(2); seq <= 5; seq++ {
		biz := "o1-DEPOSIT-" + string(rune('0'+seq))
		_, err = f.createRPC(ctx, createReq(biz, seq))
		require.NoError(t, err)
		_, err = f.db.ExecContext(ctx, "UPDATE transactions SET status = 'CLOSED' WHERE biz_no = ?", biz)
		require.NoError(t, err)
	}
	_, err = f.createRPC(ctx, createReq("o1-DEPOSIT-6", 6))
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "第 6 张累计上限拒绝")
	assert.Equal(t, 1, f.m.reopenExhausted[model.PaymentTypeDeposit], "reopen 指标只增一次")

	// 同 biz_no 重放不受上限影响
	resp, err := f.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	assert.Equal(t, created.PaymentNo, resp.PaymentNo)
	assert.Equal(t, 1, f.m.reopenExhausted[model.PaymentTypeDeposit])
}

// TestIntegration_LazyClose Query 惰性关单（PAY11 ③）：过期 INIT 第一次 Query 关单并只发一次事件、
// 重复 Query 无副作用；CONFIRM 在飞 → IN_PROGRESS 不关单，清占位后可关单。
func TestIntegration_LazyClose(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	in := createReq("o1-DEPOSIT-1", 1)
	created, err := f.createRPC(ctx, in)
	require.NoError(t, err)

	f.now.Store(testNow().Add(31 * time.Minute).UnixNano())
	q := &paymentv1.QueryPaymentRequest{PaymentNo: &created.PaymentNo}
	resp, err := f.client.QueryPayment(callerCtx(ctx, "order-svc"), q)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	require.Equal(t, 1, f.pub.eventsCount())
	assert.Equal(t, service.EventTypeClosed, f.pub.events[0].EventType)

	resp, err = f.client.QueryPayment(callerCtx(ctx, "order-svc"), q)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	assert.Equal(t, 1, f.pub.eventsCount(), "重复查询不重复发事件")

	// 在飞 → IN_PROGRESS 不关单
	f.now.Store(testNow().UnixNano())
	created2, err := f.createRPC(ctx, createReqFor("o2", "o2-DEPOSIT-1", 1))
	require.NoError(t, err)
	f.now.Store(testNow().Add(31 * time.Minute).UnixNano())
	require.NoError(t, f.rdb.Set(ctx, "pay:idem:o2-DEPOSIT-1:CONFIRM", "PENDING:other", 60*time.Second).Err())
	q2 := &paymentv1.QueryPaymentRequest{PaymentNo: &created2.PaymentNo}
	resp, err = f.client.QueryPayment(callerCtx(ctx, "order-svc"), q2)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS, resp.Status)
	assert.Equal(t, model.StatusInit, f.txStatus(t, "o2-DEPOSIT-1"), "在飞时不得关单")

	require.NoError(t, f.rdb.Del(ctx, "pay:idem:o2-DEPOSIT-1:CONFIRM").Err())
	resp, err = f.client.QueryPayment(callerCtx(ctx, "order-svc"), q2)
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED, resp.Status)
	assert.Equal(t, 2, f.pub.eventsCount())
}

// TestIntegration_PublishFailure Kafka 发布失败仍按 DB 成功返回（PAY13）：
// Confirm / Close / Refund 的 DB 状态照常落库、RPC 不变为 Unavailable；HMAC 失败后
// 合法请求不被残留占位挡住。
func TestIntegration_PublishFailure(t *testing.T) {
	f := newITService(t, mustDecide(true))
	recorded := testutil.ObserverLogger(t)
	f.pub.err = errBoom
	ctx := t.Context()
	in := createReq("o1-DEPOSIT-1", 1)

	_, err := f.createRPC(ctx, in)
	require.NoError(t, err)
	rec, err := f.st.FindByBizNo(ctx, in.BizNo)
	require.NoError(t, err)

	// 非法 token → InvalidArgument，占位释放，后续合法请求不被挡住
	bad := f.confirmReq(t, ctx, rec.PaymentNo)
	bad.PayToken = "deadbeef"
	_, err = f.client.ConfirmPay(callerCtx(ctx, "order-svc"), bad)
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	resp, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), f.confirmReq(t, ctx, rec.PaymentNo))
	require.NoError(t, err)
	assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, resp.Status)
	assert.Equal(t, model.StatusSuccess, f.txStatus(t, in.BizNo))

	_, err = f.client.Refund(callerCtx(ctx, "order-svc"), refundReq(in.BizNo+"-REFUND-CANCEL", in.BizNo, nil))
	require.NoError(t, err)
	assert.Equal(t, model.StatusRefunded, f.txStatus(t, in.BizNo))
	assert.Equal(t, 1, f.refundCount(t))

	assert.GreaterOrEqual(t, recorded.FilterMessage("payment: publish event failed").Len(), 1, "发布失败须 WARN 留痕")
}

// TestIntegration_Stats 统计与鉴权（PAY15 / GW6）：真实行混合聚合、含边界时间、
// 逆序全零、非 nil 零 Money、成功率；四内部角色可调、缺 JWT / customer / top_n<0 被拒。
func TestIntegration_Stats(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	// DEPOSIT SUCCESS 100.00 / BALANCE SUCCESS 50.00 / FAILED 30.00 / DEPOSIT REFUNDED 20.00 + 退款行
	insert := func(biz, typ, st, amount string, createdAt time.Time) {
		_, err := f.db.ExecContext(ctx, `INSERT INTO transactions
			(biz_no, seq, payment_no, order_id, amount, currency_code, payment_type, payment_method, status, expire_at, created_at)
			VALUES (?, ?, ?, ?, ?, 'USD', ?, 'ALIPAY', ?, ?, ?)`,
			biz, 1, "PAY2026110400000000"+biz[len(biz)-2:], biz, amount, typ, st, createdAt.Add(30*time.Minute), createdAt)
		require.NoError(t, err)
	}
	base := testNow().Add(-24 * time.Hour)
	insert("s1", model.PaymentTypeDeposit, model.StatusSuccess, "100.00", base)
	insert("s2", model.PaymentTypeBalance, model.StatusSuccess, "50.00", base)
	insert("s3", model.PaymentTypeDeposit, model.StatusFailed, "30.00", base)
	insert("s4", model.PaymentTypeDeposit, model.StatusRefunded, "20.00", base)
	_, err := f.db.ExecContext(ctx, `INSERT INTO refunds (refund_no, biz_no, amount, created_at) VALUES ('s4-REFUND-1', 's4', '20.00', ?)`, base)
	require.NoError(t, err)

	adminCtx := callerCtx(outgoingStatsCtx(t, jwtx.RoleAdmin, testJWTSecret), "gateway")
	resp, err := f.client.GetPaymentStats(adminCtx, &paymentv1.GetPaymentStatsRequest{})
	require.NoError(t, err)
	assert.Equal(t, int64(3), resp.TotalTransactions, "REFUNDED 行排除")
	assert.Equal(t, int64(2), resp.SuccessCount)
	assert.Equal(t, int64(1), resp.FailedCount)
	assert.Equal(t, int64(1), resp.RefundedCount)
	assert.Equal(t, "150.00", resp.TotalAmount.Amount)
	assert.Equal(t, "100.00", resp.DepositAmount.Amount)
	assert.Equal(t, "50.00", resp.BalanceAmount.Amount)
	assert.Equal(t, "20.00", resp.RefundedAmount.Amount)
	assert.InDelta(t, 2.0/3.0, resp.SuccessRate, 1e-9)

	// 含边界时间：两侧边界各滤
	after := base.Add(time.Second)
	before := base.Add(-time.Second)
	resp, err = f.client.GetPaymentStats(adminCtx, &paymentv1.GetPaymentStatsRequest{
		TimeRange: &commonv1.TimeRange{StartTime: timestamppbNew(after)},
	})
	require.NoError(t, err)
	assert.Zero(t, resp.TotalTransactions)
	resp, err = f.client.GetPaymentStats(adminCtx, &paymentv1.GetPaymentStatsRequest{
		TimeRange: &commonv1.TimeRange{EndTime: timestamppbNew(before)},
	})
	require.NoError(t, err)
	assert.Zero(t, resp.TotalTransactions)

	// 逆序 → 全零 + 非 nil 零 Money
	resp, err = f.client.GetPaymentStats(adminCtx, &paymentv1.GetPaymentStatsRequest{
		TimeRange: &commonv1.TimeRange{StartTime: timestamppbNew(after), EndTime: timestamppbNew(before)},
	})
	require.NoError(t, err)
	assert.Zero(t, resp.TotalTransactions)
	require.NotNil(t, resp.TotalAmount)
	assert.Equal(t, "0", resp.TotalAmount.Amount)
	assert.Equal(t, "USD", resp.TotalAmount.CurrencyCode)

	// 鉴权：缺 JWT / customer / top_n<0
	_, err = f.client.GetPaymentStats(callerCtx(ctx, "gateway"), &paymentv1.GetPaymentStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.client.GetPaymentStats(callerCtx(outgoingStatsCtx(t, jwtx.RoleCustomer, testJWTSecret), "gateway"), &paymentv1.GetPaymentStatsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.client.GetPaymentStats(adminCtx, &paymentv1.GetPaymentStatsRequest{
		Options: &commonv1.StatsOptions{TopN: -1},
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func timestamppbNew(t time.Time) *timestamppb.Timestamp { return timestamppb.New(t) }

// waitHealthServing 轮询 ready 状态直到 SERVING 或超时（30s：-race 下 Kafka 冷启动
// 元数据与 producer 建连可能超过 10s）。
func waitHealthServing(t *testing.T, ctx context.Context, hc grpc_health_v1.HealthClient) bool {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		r, err := hc.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "ready"})
		if err == nil && r.Status == grpc_health_v1.HealthCheckResponse_SERVING {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// TestIntegration_HealthReadiness 真实三 checker（H5 / H6）：
// liveness 恒 SERVING；三依赖健康 → ready SERVING；停 Kafka 容器 → 下一 tick NOT_SERVING
// 且 WARN 保留底层原因；恢复 → SERVING；mysql / redis 替身各自切换；白名单不被健康豁免扩大。
func TestIntegration_HealthReadiness(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	recorded := testutil.ObserverLogger(t)

	kafkaHandle := InitKafka(t)
	kafkaAddr := KafkaAddr(t)

	kafkaClient, producer := startKafkaProbe(t, kafkaAddr)

	hc := startHealthServer(t, "bufnet", 300*time.Millisecond,
		health.NewMySQLChecker(f.db),
		health.NewRedisChecker(f.rdb),
		kafkacheck.NewChecker(kafkaClient),
	)

	// liveness 无 caller 恒 SERVING
	lresp, err := hc.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, lresp.Status)

	// 探针消息强制 producer 建连（sarama 无消息不建连，连接生命周期不定）
	require.Eventually(t, func() bool { return sendProbe(producer) == nil },
		60*time.Second, 500*time.Millisecond, "producer 连接 broker")
	requireReadyServing(t, ctx, hc, recorded)

	// 停 Kafka 容器 → NOT_SERVING 且保留底层原因
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	require.NoError(t, kafkaHandle.Stop(stopCtx, nil))
	cancel()
	// docker-proxy 吞 TCP keepalive：须由失败流量断开连接（生产中由事件发布驱动），
	// 同时让 Connected() 携带底层原因（H5）
	_ = sendProbe(producer)
	assertReadyNotServing(t, ctx, hc, recorded)

	// 恢复容器 → SERVING：sarama 无流量不重连，由 producer 探针消息触发
	// （生产中由下一次事件发布自然驱动，测试侧等价构造）
	startCtx, cancel2 := context.WithTimeout(context.Background(), 60*time.Second)
	require.NoError(t, kafkaHandle.Start(startCtx))
	cancel2()
	require.Eventually(t, func() bool { return sendProbe(producer) == nil },
		60*time.Second, 500*time.Millisecond, "broker 恢复后 producer 重连成功")
	require.Eventually(t, func() bool {
		r, err := hc.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "ready"})
		return err == nil && r.Status == grpc_health_v1.HealthCheckResponse_SERVING
	}, 60*time.Second, 500*time.Millisecond, "容器恢复后 ready 回 SERVING")

	// mysql / redis 替身各自切换
	fakeCheck := func(name string, healthy bool) health.NamedChecker {
		return namedCheckFunc{name: name, fn: func(context.Context) error {
			if healthy {
				return nil
			}
			return errors.New(name + " down")
		}}
	}
	hc2 := startHealthServer(t, "bufnet2", 200*time.Millisecond,
		fakeCheck("mysql", false), fakeCheck("redis", true))
	require.Eventually(t, func() bool {
		r, err := hc2.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "ready"})
		return err == nil && r.Status == grpc_health_v1.HealthCheckResponse_NOT_SERVING
	}, 5*time.Second, 100*time.Millisecond, "mysql 替身失败 → NOT_SERVING")
}

// startKafkaProbe 建真实 broker 连接与保活 producer：同一 client 供 checker 复用，
// producer 保活连接，否则 sarama 在 metadata 后关闭空闲连接、Connected() 恒 false（H5 / 组件⑥）。
func startKafkaProbe(t *testing.T, addr string) (sarama.Client, sarama.SyncProducer) {
	t.Helper()
	kafkaCfg := sarama.NewConfig()
	kafkaCfg.ClientID = "payment-it-health"
	kafkaCfg.Producer.Return.Successes = true // SyncProducer 必需
	// TCP keepalive：容器停止后无流量则死连接不被察觉（H5 的 readiness 切换义务）
	kafkaCfg.Net.KeepAlive = 2 * time.Second
	kafkaClient, err := sarama.NewClient([]string{addr}, kafkaCfg)
	require.NoError(t, err, "connect real Kafka broker")
	t.Cleanup(func() { _ = kafkaClient.Close() })

	producer, err := sarama.NewSyncProducerFromClient(kafkaClient)
	require.NoError(t, err, "create sync producer to keep broker connection alive")
	t.Cleanup(func() { _ = producer.Close() })
	return kafkaClient, producer
}

// sendProbe 发一条探针消息，强制 sarama 建连 / 重连。
func sendProbe(producer sarama.SyncProducer) error {
	_, _, err := producer.SendMessage(&sarama.ProducerMessage{
		Topic: "health-probe", Value: sarama.StringEncoder("probe"),
	})
	return err
}

// startHealthServer 按给定周期与 checker 启动 bufconn 健康服务并返回 client。
func startHealthServer(t *testing.T, target string, interval time.Duration, checkers ...health.NamedChecker) grpc_health_v1.HealthClient {
	t.Helper()
	srv := grpc.NewServer()
	_, hclean := health.RegisterGRPCHealthInterval(srv, interval, checkers...)
	t.Cleanup(hclean)
	return grpc_health_v1.NewHealthClient(serveBufconn(t, srv, target))
}

// requireReadyServing 等待 ready 进入 SERVING；超时先输出 dependency WARN 再失败。
func requireReadyServing(t *testing.T, ctx context.Context, hc grpc_health_v1.HealthClient, recorded *observer.ObservedLogs) {
	t.Helper()
	if waitHealthServing(t, ctx, hc) {
		return
	}
	for _, e := range recorded.FilterMessage("grpc health: dependency check failed").All() {
		t.Logf("HEALTH-WARN: dependency=%v err=%v", e.ContextMap()["dependency"], e.ContextMap()["error"])
	}
	t.Fatal("三依赖健康时 ready 应为 SERVING")
}

// assertReadyNotServing 等待 ready 翻 NOT_SERVING，并断言 WARN 保留 kafka 底层原因。
func assertReadyNotServing(t *testing.T, ctx context.Context, hc grpc_health_v1.HealthClient, recorded *observer.ObservedLogs) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	flipped := false
	for time.Now().Before(deadline) {
		r, err := hc.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "ready"})
		if err != nil {
			t.Logf("POLL-ERR: %v", err)
		} else {
			t.Logf("POLL-STATUS: %v", r.Status)
			if r.Status == grpc_health_v1.HealthCheckResponse_NOT_SERVING {
				flipped = true
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	require.True(t, flipped, "broker 不可达后 ready 翻 NOT_SERVING")
	failEntries := recorded.FilterMessage("grpc health: dependency check failed")
	require.GreaterOrEqual(t, failEntries.Len(), 1)
	// 最后一条是连接断开后的稳定态（首条可能早于失败发送标记 connErr）
	reason := fmt.Sprint(failEntries.All()[failEntries.Len()-1].ContextMap()["error"])
	t.Logf("HEALTH-REASON: %s", reason)
	assert.Contains(t, reason, "kafka", "保留底层原因（H5）")
}

type namedCheckFunc struct {
	name string
	fn   func(ctx context.Context) error
}

func (n namedCheckFunc) Name() string                    { return n.name }
func (n namedCheckFunc) Check(ctx context.Context) error { return n.fn(ctx) }

// TestIntegration_RefundDuplicateReadVisibility 固化 GR104 的根因证据：两个并发活跃
// 事务按「同 refund_no」序列交错时，事务内首个一致性读先建立 REPEATABLE READ
// read view，INSERT 撞 uk_refunds_refund_no（当前读）后，同一事务内的普通 SELECT
// （FindRefundByNoTx）依旧看不到对手已提交的行。因此 refund.go 的冲突分支必须
// 回滚后改走事务外新查询，不能依赖本方法转读。
func TestIntegration_RefundDuplicateReadVisibility(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	const sharedRefundNo = "o1-DEPOSIT-1-REFUND-CANCEL"

	tx1, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx1.Rollback() })
	tx2, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx2.Rollback() })

	// ① tx2 先做一致性读，建立早于对手提交的 read view。
	before, err := f.st.FindRefundByNoTx(ctx, tx2, sharedRefundNo)
	require.NoError(t, err)
	require.Nil(t, before)

	// ② tx1 插入同 refund_no 并提交（对应并发对手先落库）。
	err = f.st.InsertRefund(ctx, tx1, &model.Refund{
		RefundNo: sharedRefundNo, BizNo: "o1-DEPOSIT-1",
		Amount: "100.00", CreatedAt: testNow(),
	})
	require.NoError(t, err)
	require.NoError(t, tx1.Commit())

	// ③ tx2 插入同一 refund_no → 1062（对应 refund.go:128 的冲突分支）。
	err = f.st.InsertRefund(ctx, tx2, &model.Refund{
		RefundNo: sharedRefundNo, BizNo: "o2-DEPOSIT-1",
		Amount: "100.00", CreatedAt: testNow(),
	})
	require.ErrorIs(t, err, store.ErrDuplicateRefundNo)

	// ④ 根因断言：事务内快照读恒看不到对手已提交的行。
	after, err := f.st.FindRefundByNoTx(ctx, tx2, sharedRefundNo)
	require.NoError(t, err)
	assert.Nil(t, after,
		"RR 下 read view 早于对手提交时，事务内快照读看不到既有行（GR104 根因）")
	t.Log("GR104 根因证据：冲突后事务内快照读为 nil；冲突分支已改为回滚后走事务外新查询")

	// ⑤ 对照：事务外新查询（新 read view）必能读到，正是修复后的转读路径。
	visible, err := f.st.FindRefundByNo(ctx, sharedRefundNo)
	require.NoError(t, err)
	require.NotNil(t, visible)
	assert.Equal(t, sharedRefundNo, visible.RefundNo)
	var n int
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM refunds").Scan(&n))
	assert.Equal(t, 1, n, "并发同 refund_no 不得写第二行")
}

// TestIntegration_RefundConcurrentSameRefundNo 端到端回归 GR104：不同 biz_no 使
// pay:idem:{biz_no}:REFUND 占位不互斥，把两个事务都推到 InsertRefund 冲突分支；
// 落败方必须幂等重放（codes.OK + 既有 refund_no + REFUNDED），不得返回 Unavailable。
func TestIntegration_RefundConcurrentSameRefundNo(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	const sharedRefundNo = "o1-DEPOSIT-1-REFUND-CANCEL"
	bizNos := []string{"o1-DEPOSIT-1", "o2-DEPOSIT-1"}

	for _, biz := range bizNos {
		_, err := f.db.ExecContext(ctx, `INSERT INTO transactions
			(biz_no, seq, payment_no, order_id, amount, currency_code, payment_type, payment_method, status, expire_at, created_at)
			VALUES (?, 1, ?, ?, '100.00', 'USD', 'DEPOSIT', 'ALIPAY', 'SUCCESS', ?, ?)`,
			biz, "PAY-"+biz, biz, testNow().Add(time.Hour), testNow())
		require.NoError(t, err)
	}

	var wg sync.WaitGroup
	resps := make([]*paymentv1.RefundResponse, len(bizNos))
	errs := make([]error, len(bizNos))
	start := make(chan struct{})
	for i, biz := range bizNos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resps[i], errs[i] = f.s.Refund(ctx, service.RefundInput{RefundNo: sharedRefundNo, BizNo: biz})
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		t.Logf("GR104 回归：biz=%s → code=%s err=%v", bizNos[i], status.Code(err), err)
		require.NoErrorf(t, err, "落败方须幂等重放，不得返回 %s", status.Code(err))
		require.NotNil(t, resps[i])
		assert.Equal(t, sharedRefundNo, resps[i].RefundNo, "须回既有行 refund_no 原值")
		assert.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED, resps[i].Status)
	}
	var n int
	require.NoError(t, f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM refunds").Scan(&n))
	assert.Equal(t, 1, n, "并发同 refund_no 只落一行")
	assert.Equal(t, 1, f.pub.countByType(service.EventTypeRefunded), "退款事件只发一次")
}
