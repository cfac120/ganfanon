//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/jwtx"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	orderv1 "github.com/cfac120/ganfanon/proto/gen/go/order/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/order-svc/internal/event"
	ordergrpc "github.com/cfac120/ganfanon/services/order-svc/internal/grpc"
	"github.com/cfac120/ganfanon/services/order-svc/internal/handler"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/cfac120/ganfanon/services/order-svc/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// runConsumerLoop 消费循环（rebalance 瞬态错误重启，ctx 取消退出）。
func runConsumerLoop(ctx context.Context, c interface{ Run(context.Context) error }) {
	for {
		err := c.Run(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitUntil 轮询直至条件成立或超时（消费 / 投递异步收敛）。
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not met within timeout")
}

// TestOutbox_Publish — OB1 / EV6 / OB4：worker 投递 order-events，dot.case 映射 +
// key=order_id + payload event_id=outbox id + categories 去重 + items 快照。
func TestOutbox_Publish(t *testing.T) {
	SkipIfShort(t)
	addr := Kafka(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	topic := uniqueTopic("order-events")
	w, err := event.NewOutboxWorker(app.db, topic, []string{addr}, 100*time.Millisecond, 50)
	require.NoError(t, err)
	stop := w.Start(ctx)
	t.Cleanup(func() { stop(5 * time.Second) })

	id := app.createTestOrder(t)
	// 权威侧与台账一致：定金已 SUCCESS（payment.succeeded 已消费；CR5 补推进经
	// QueryPayment 确认时权威侧必须与台账自洽）。
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X"}, nil
	}
	_, err = app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
	require.NoError(t, err)
	_, err = app.orders.SubmitSignature(ctx, id, "u1", signInput())
	require.NoError(t, err)

	read, closeFn := newGroupReader(t, addr, topic)
	t.Cleanup(func() { _ = closeFn() })
	msgs := read(ctx, 15*time.Second)
	require.NotEmpty(t, msgs)
	var confirmed map[string]any
	for _, m := range msgs {
		assert.Equal(t, id, string(m.Key), "分区键 = order_id")
		et := ""
		for _, h := range m.Headers {
			if string(h.Key) == "event_type" {
				et = string(h.Value)
			}
		}
		var payload map[string]any
		require.NoError(t, json.Unmarshal(m.Value, &payload))
		assert.NotEmpty(t, payload["event_id"])
		if et == "order.confirmed" {
			confirmed = payload
		}
	}
	require.NotNil(t, confirmed, "order.confirmed 必须投递")
	assert.Equal(t, id, confirmed["order_id"])
	cats := confirmed["categories"].([]any)
	assert.Len(t, cats, 1, "categories 去重（单品类）")
	assert.Equal(t, "porcelain", cats[0])
	items := confirmed["items"].([]any)
	require.Len(t, items, 1)
	assert.Equal(t, "产品", items[0].(map[string]any)["product_name"])
	assert.Equal(t, "规格", items[0].(map[string]any)["spec"])
}

// TestConsume_SourcingEvents — EV1 / EV2：乱序 selected 先落事实、review 后到直跳；
// 重复消费幂等。
func TestConsume_SourcingEvents(t *testing.T) {
	SkipIfShort(t)
	addr := Kafka(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	topic := uniqueTopic("sourcing-events")
	c, err := consumer.NewSourcingConsumer([]string{addr}, topic, app.pe, consumer.SourcingHandlers{
		ReviewStarted:    app.orders.HandleSourcingReviewStarted,
		SupplierSelected: app.orders.HandleSourcingSupplierSelected,
	})
	require.NoError(t, err)
	go runConsumerLoop(ctx, c)
	t.Cleanup(func() { _ = c.Close() })

	id := app.createTestOrder(t)
	_, err = app.db.ExecContext(ctx, `UPDATE orders SET status = 'SOURCING', sourcing_at = NOW(3) WHERE id = ?`, id)
	require.NoError(t, err)
	selAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	// selected 先到（SOURCING 下先落事实）。
	produce(t, addr, topic, id, "sourcing.supplier.selected", mustJSON(t, map[string]any{
		"event_id": "ev-sel-" + id, "order_id": id, "supplier_id": "sup1", "selected_at": selAt, "quote_lead_days": 15,
	}))
	waitUntil(t, 15*time.Second, func() bool {
		var sup *string
		_ = app.db.QueryRowContext(ctx, `SELECT supplier_id FROM orders WHERE id = ?`, id).Scan(&sup)
		return sup != nil && *sup == "sup1"
	})
	var status string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "SOURCING", status, "selected 先到保持 SOURCING")
	// review 后到 → 直跳 SUPPLIER_SELECTED。
	produce(t, addr, topic, id, "sourcing.review.started", mustJSON(t, map[string]any{
		"event_id": "ev-rev-" + id, "order_id": id,
	}))
	waitUntil(t, 15*time.Second, func() bool {
		var st string
		_ = app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&st)
		return st == "SUPPLIER_SELECTED"
	})
	var lead *int
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT supplier_lead_days FROM orders WHERE id = ?`, id).Scan(&lead))
	require.NotNil(t, lead)
	assert.Equal(t, 15, *lead)
	// 重复 selected → 幂等不覆盖。
	produce(t, addr, topic, id, "sourcing.supplier.selected", mustJSON(t, map[string]any{
		"event_id": "ev-sel2-" + id, "order_id": id, "supplier_id": "sup2", "selected_at": selAt,
	}))
	time.Sleep(1 * time.Second)
	var sup string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT supplier_id FROM orders WHERE id = ?`, id).Scan(&sup))
	assert.Equal(t, "sup1", sup, "已有选定事实不覆盖")
}

// TestConsume_PaymentAndDeadLetter — PAY13 消费推进 + 业务非法五次死信 + 重放。
func TestConsume_PaymentAndDeadLetter(t *testing.T) {
	SkipIfShort(t)
	addr := Kafka(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	topic := uniqueTopic("payment-events")
	id := app.createTestOrder(t)
	_, err := app.orders.SubmitSignature(ctx, id, "u1", signInput())
	require.NoError(t, err)
	// 先投递（确保 topic 存在），再启消费者（OffsetOldest 从头读）。
	produce(t, addr, topic, id, "payment.succeeded", mustJSON(t, map[string]any{
		"event_id": "ev-pay-" + id, "order_id": id, "biz_no": id + "-DEPOSIT-1", "payment_no": "PAY-X",
		"payment_type": "DEPOSIT", "amount": "30.00", "currency_code": "USD",
	}))
	c, err := consumer.NewPaymentConsumer([]string{addr}, topic, app.pe, app.pay.HandlePaymentEvent)
	require.NoError(t, err)
	go runConsumerLoop(ctx, c)
	t.Cleanup(func() { _ = c.Close() })
	waitUntil(t, 30*time.Second, func() bool {
		var st string
		_ = app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&st)
		return st == "SOURCING"
	})

	// 同一 event_id 重投：processed_events 去重，订单与通知副作用仍各恰一次。
	produce(t, addr, topic, id, "payment.succeeded", mustJSON(t, map[string]any{
		"event_id": "ev-pay-" + id, "order_id": id, "biz_no": id + "-DEPOSIT-1", "payment_no": "PAY-X",
		"payment_type": "DEPOSIT", "amount": "30.00", "currency_code": "USD",
	}))
	idBarrier := app.createTestOrder(t)
	_, err = app.orders.SubmitSignature(ctx, idBarrier, "u1", signInput())
	require.NoError(t, err)
	barrierEventID := "ev-pay-barrier-" + id
	produce(t, addr, topic, idBarrier, "payment.succeeded", mustJSON(t, map[string]any{
		"event_id": barrierEventID, "order_id": idBarrier, "biz_no": idBarrier + "-DEPOSIT-1", "payment_no": "PAY-BARRIER",
		"payment_type": "DEPOSIT", "amount": "30.00", "currency_code": "USD",
	}))
	waitUntil(t, 30*time.Second, func() bool {
		return countRows(t, app.db, `SELECT COUNT(*) FROM processed_events WHERE event_id = ?`, barrierEventID) == 1
	})
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM processed_events WHERE event_id = ?`, "ev-pay-"+id))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderDepositPaid'`, id))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderConfirmed'`, id))

	// 业务非法（order_id 不存在）→ 五次重试耗尽落 consumer_dead_letter。
	produce(t, addr, topic, "ghost", "payment.succeeded", mustJSON(t, map[string]any{
		"event_id": "ev-bad-" + id, "order_id": "ghost-order", "biz_no": "ghost-DEPOSIT-1", "payment_no": "PAY-G",
		"payment_type": "DEPOSIT", "amount": "30.00", "currency_code": "USD",
	}))
	waitUntil(t, 30*time.Second, func() bool {
		return countRows(t, app.db, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = ?`, "ev-bad-"+id) == 1
	})

	// 原死信仍保留时再次重放，重复 event_id 不得把再次耗尽伪装成 replayed=true。
	var dlqID string
	require.NoError(t, app.db.QueryRowContext(ctx,
		`SELECT id FROM consumer_dead_letter WHERE event_id = ?`, "ev-bad-"+id).Scan(&dlqID))
	replayDeps := app.deps
	replayRouter := &consumer.ReplayRouter{
		PE: app.pe, Payment: app.pay.HandlePaymentEvent, PaymentTopic: topic,
	}
	replayDeps.ReplayConsumeHandler = replayRouter.Replay
	_, err = order.NewOrderService(replayDeps).ReplayDeadLetter(ctx, "order-svc", dlqID, model.Actor{UserID: "a1"})
	require.ErrorContains(t, err, "consumer: replay retries exhausted")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM consumer_dead_letter WHERE event_id = ?`, "ev-bad-"+id))
}

// TestREST_RealAttribution — §9.3 真实归属：sales customer_id 403/404/空页；
// 探针 /health /ready /metrics；GetOrderStats gRPC 鉴权 + 外部六态。
func TestREST_RealAttribution(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	require.NotEmpty(t, id, "创建订单须返回 ID")

	r := handler.NewRouter(handler.Deps{
		ServiceName: "order-svc", DB: app.db, JWTSecret: "itest-secret", Revocation: store.NewRevocationStore(app.rdb),
		Orders: app.orders, Payments: app.pay, Fulfillment: app.ful, Media: app.media,
		Ops: &opsAdapter{orders: app.orders, saga: app.saga},
	})

	do := func(method, path, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if role != "" {
			tok, _ := jwtx.GenerateAccessToken("s1", role, 1, "itest-secret")
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	t.Run("探针", func(t *testing.T) {
		assert.Equal(t, http.StatusOK, do("GET", "/health", "").Code)
		assert.Equal(t, http.StatusOK, do("GET", "/ready", "").Code)
		assert.Equal(t, http.StatusOK, do("GET", "/metrics", "").Code)
	})
	t.Run("sales 列表本人可见", func(t *testing.T) {
		w := do("GET", "/api/v1/orders", "sales")
		assert.Equal(t, http.StatusOK, w.Code)
	})
	t.Run("sales 传非本人客户 → 403", func(t *testing.T) {
		w := do("GET", "/api/v1/orders?customer_id=u2", "sales")
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
	t.Run("customer 列表仅本人", func(t *testing.T) {
		tok, _ := jwtx.GenerateAccessToken("u1", "customer", 1, "itest-secret")
		req := httptest.NewRequest("GET", "/api/v1/orders", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.GreaterOrEqual(t, body["total"].(float64), float64(1))
	})

	// GetOrderStats gRPC（bufconn）：sales 范围 + 外部六态含零。
	validator, err := grpcx.NewValidator()
	require.NoError(t, err)
	srv, cleanup := ordergrpc.NewServer(ordergrpc.ServerDeps{Stats: app.orders, Validator: validator, JWTSecret: "itest-secret"})
	t.Cleanup(cleanup)
	lis := bufconn.Listen(1 << 20)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := orderv1.NewOrderServiceClient(conn)

	t.Run("无 JWT → PermissionDenied", func(t *testing.T) {
		mdCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "gateway")
		_, err := client.GetOrderStats(mdCtx, &orderv1.GetOrderStatsRequest{})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
	})
	t.Run("sales 外部六态含零", func(t *testing.T) {
		tok, _ := jwtx.GenerateAccessToken("s1", "sales", 1, "itest-secret")
		mdCtx := metadata.AppendToOutgoingContext(ctx, grpcx.MDKeyCallerService, "gateway", grpcx.MDKeyAuthorization, "Bearer "+tok)
		resp, err := client.GetOrderStats(mdCtx, &orderv1.GetOrderStatsRequest{Options: &commonv1.StatsOptions{TopN: 0}})
		require.NoError(t, err)
		require.Len(t, resp.StatusDistribution, 6)
		require.NotNil(t, resp.TotalRevenue)
		assert.Equal(t, "USD", resp.TotalRevenue.CurrencyCode)
	})
}

// opsAdapter 组合 OpsPort（OrderService 运维列表与死信重放 / SagaService 重放）。
type opsAdapter struct {
	orders *order.OrderService
	saga   *order.SagaService
}

func (a *opsAdapter) ListSagaOps(ctx context.Context, p, ps int, st string) ([]model.SagaOpsItem, int64, error) {
	return a.orders.ListSagaOps(ctx, p, ps, st)
}
func (a *opsAdapter) ReplaySaga(ctx context.Context, id, actorID string) error {
	return a.saga.ReplaySaga(ctx, id, actorID)
}
func (a *opsAdapter) ListReopenExhausted(ctx context.Context, p, ps int) ([]model.ReopenExhaustedItem, int64, error) {
	return a.orders.ListReopenExhausted(ctx, p, ps)
}
func (a *opsAdapter) ListStuckOrders(ctx context.Context, p, ps int) ([]model.StuckOrder, int64, error) {
	return a.orders.ListStuckOrders(ctx, p, ps)
}
func (a *opsAdapter) ListDeadLetters(ctx context.Context, p, ps int) ([]model.DeadLetterItem, int64, error) {
	return a.orders.ListDeadLetters(ctx, p, ps)
}
func (a *opsAdapter) ReplayDeadLetter(ctx context.Context, svc, id string, actor model.Actor) (*order.ReplayResult, error) {
	return a.orders.ReplayDeadLetter(ctx, svc, id, actor)
}
