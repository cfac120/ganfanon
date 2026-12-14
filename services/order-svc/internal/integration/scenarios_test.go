//go:build integration

package integration

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	cav1 "github.com/cfac120/ganfanon/proto/gen/go/ca/v1"
	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func validInput(key string) order.CreateOrderInput {
	return order.CreateOrderInput{
		Actor:           model.Actor{UserID: "u1", Role: "customer"},
		IdempotencyKey:  key,
		Items:           []order.CreateOrderItem{{SkuID: "22222222-2222-4222-8222-222222222222", Qty: 10, SnapshotPrice: "10.00"}},
		DeliveryAddress: "收货地址",
	}
}

// newKey 生成并发唯一的幂等键（UUIDv4，OR16 合法 UUID）。曾用 time.Now().UnixNano()%1e12，
// CI 粗时钟下并发碰撞 → 幂等命中返回首单 → TestOrderSequence_Concurrent 误判重号。
func newKey() string {
	return uuid.NewString()
}

// TestNewKey_UniqueUnderConcurrency 锁定根因：newKey 是幂等键，必须并发唯一。
// 旧实现用 time.Now().UnixNano()%1e12，CI 粗时钟下并发 goroutine 取到同一纳秒 → 同键 →
// 第二单走幂等命中返回首单 OrderNo → TestOrderSequence_Concurrent 误判「重号」。
func TestNewKey_UniqueUnderConcurrency(t *testing.T) {
	const n = 500
	keys := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) { defer wg.Done(); keys[i] = newKey() }(i)
	}
	wg.Wait()
	seen := make(map[string]bool, n)
	for _, k := range keys {
		require.False(t, seen[k], "newKey 并发碰撞（幂等键须唯一）: %s", k)
		seen[k] = true
	}
}

// TestOrderCreate_FullChain — CR1–CR4：完整下单链路 + ContractRender 逐字段（CT2）。
func TestOrderCreate_FullChain(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	var renderReq *cav1.ContractRenderRequest
	app.caF.renderFn = func(_ context.Context, req *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error) {
		renderReq = req
		return &cav1.ContractRenderResponse{ContractId: "ct1", HtmlContent: "<html>", DocumentHash: "ab"}, nil
	}
	res, err := app.orders.CreateOrder(context.Background(), validInput(newKey()))
	require.NoError(t, err)
	assert.Equal(t, model.StatusPending, res.Order.Order.Status)
	require.NotNil(t, res.Order.Order.PreparedAt)
	assert.Equal(t, "100.00", res.Order.Order.TotalAmount)
	assert.NotEmpty(t, res.PaymentNo)
	assert.NotEmpty(t, res.PayToken)

	// CT2 逐字段。
	require.NotNil(t, renderReq)
	assert.Equal(t, res.Order.Order.ID, renderReq.OrderId)
	assert.Equal(t, "u1", renderReq.CustomerId)
	assert.Equal(t, "客户", renderReq.Buyer.GetName())
	assert.Equal(t, "收货地址", renderReq.Buyer.GetAddress())
	assert.Equal(t, "销售", renderReq.SalesName)
	require.Len(t, renderReq.Items, 1)
	assert.Equal(t, "10.00", renderReq.Items[0].UnitPrice.Amount)
	assert.Equal(t, "100.00", renderReq.Items[0].Subtotal.Amount)
	assert.Equal(t, int32(10), renderReq.Items[0].Quantity)
	assert.Equal(t, "100.00", renderReq.TotalAmount.Amount)
	assert.Equal(t, uint32(1), renderReq.QualityStandard)
	// contract_date = created_at 的 Asia/Shanghai 自然日 UTC 零点。
	cd := renderReq.ContractDate.AsTime()
	assert.Equal(t, 0, cd.Hour())
	assert.Equal(t, 0, cd.Minute())

	// 台账 DEPOSIT seq=1 已受理。
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ? AND payment_type = 'DEPOSIT' AND seq = 1 AND payment_no IS NOT NULL`, res.Order.Order.ID))
}

// TestOrderCreate_ReadonlyGuards — 质量切换旧价不落单 / 金额溢出无行 / 幂等分支。
func TestOrderCreate_ReadonlyGuards(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()

	t.Run("质量切换旧价 → 409 不落单", func(t *testing.T) {
		app.productF.priceFn = func(_ context.Context, req *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
			if req.GetQualityStandard() == 0 {
				return &productv1.GetProductPriceResponse{Price: &commonv1.Money{Amount: "9.50", CurrencyCode: "USD"}}, nil
			}
			return &productv1.GetProductPriceResponse{Price: &commonv1.Money{Amount: "10.00", CurrencyCode: "USD"}}, nil
		}
		in := validInput(newKey())
		q := 0
		in.QualityStandard = &q
		_, err := app.orders.CreateOrder(ctx, in)
		require.ErrorIs(t, err, apperr.ErrPriceMismatch)
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM orders WHERE idempotency_key = ?`, in.IdempotencyKey))
		app.productF.priceFn = nil
	})
	t.Run("金额溢出 → 400 无行", func(t *testing.T) {
		app.productF.priceFn = func(_ context.Context, _ *productv1.GetProductPriceRequest) (*productv1.GetProductPriceResponse, error) {
			return &productv1.GetProductPriceResponse{Price: &commonv1.Money{Amount: "9999999999.99", CurrencyCode: "USD"}}, nil
		}
		in := validInput(newKey())
		in.Items[0].Qty = 2
		in.Items[0].SnapshotPrice = "9999999999.99"
		_, err := app.orders.CreateOrder(ctx, in)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM orders WHERE idempotency_key = ?`, in.IdempotencyKey))
		app.productF.priceFn = nil
	})
	t.Run("同键同体重放 → 同订单不取号", func(t *testing.T) {
		key := newKey()
		r1, err := app.orders.CreateOrder(ctx, validInput(key))
		require.NoError(t, err)
		r2, err := app.orders.CreateOrder(ctx, validInput(key))
		require.NoError(t, err)
		assert.Equal(t, r1.Order.Order.ID, r2.Order.Order.ID)
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM orders WHERE idempotency_key = ?`, key))
	})
	t.Run("同键异体 → 400", func(t *testing.T) {
		key := newKey()
		_, err := app.orders.CreateOrder(ctx, validInput(key))
		require.NoError(t, err)
		in := validInput(key)
		in.Items[0].Qty = 99
		_, err = app.orders.CreateOrder(ctx, in)
		require.ErrorIs(t, err, apperr.ErrInvalidParam)
	})
}

// TestOrderSequence_Concurrent — OR18：并发同日订单不重号（Redis INCR 原子）。
func TestOrderSequence_Concurrent(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	const n = 8
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := app.orders.CreateOrder(context.Background(), validInput(newKey()))
			if err != nil {
				errs[i] = err
				return
			}
			ids[i] = res.Order.Order.OrderNo
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range n {
		require.NoError(t, errs[i])
		assert.False(t, seen[ids[i]], "重号 %s", ids[i])
		seen[ids[i]] = true
	}
}

// TestOrderSequence_RedisFallback — Redis 故障 → DB 降级取号（真实 MySQL order_seq）。
func TestOrderSequence_RedisFallback(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	badRdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = badRdb.Close() })
	deps := app.deps
	deps.Seq = order.NewRedisSequenceAllocator(badRdb, app.st, order.RealClock{})
	svc := order.NewOrderService(deps)
	res, err := svc.CreateOrder(context.Background(), validInput(newKey()))
	require.NoError(t, err)
	assert.Contains(t, res.Order.Order.OrderNo, "ORD-")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM order_seq`))
}

// TestSignature_SelfHeal — CR5：CA 已签本地 NULL → 补列严格等于 resp.Timestamp + #6 一条。
func TestSignature_SelfHeal(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	caTime := time.Date(2026, 11, 20, 7, 0, 0, 0, time.UTC)
	app.caF.statusFn = func(_ context.Context, _ *cav1.GetContractStatusRequest) (*cav1.GetContractStatusResponse, error) {
		return &cav1.GetContractStatusResponse{Status: cav1.ContractStatus_CONTRACT_STATUS_SIGNED}, nil
	}
	app.caF.submitFn = func(_ context.Context, _ *cav1.SubmitSignatureRequest) (*cav1.SubmitSignatureResponse, error) {
		return &cav1.SubmitSignatureResponse{Verified: true, SignatureId: "sig1", Timestamp: timestamppb.New(caTime)}, nil
	}
	res, err := app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
		CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
		Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
	})
	require.NoError(t, err)
	assert.True(t, res.Verified)
	var signedAt time.Time
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT contract_signed_at FROM orders WHERE id = ?`, id).Scan(&signedAt))
	assert.True(t, signedAt.Equal(caTime), "自愈时间严格等于 CA timestamp，非本地当前值")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'ContractSigned'`, id))
	// 重复提交不重发 #6。
	_, err = app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
		CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
		Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'ContractSigned'`, id))
}

// TestSignature_PayFirstSignLater — 先付款后签章 → 补推进至 SOURCING（#4 + order.confirmed）。
func TestSignature_PayFirstSignLater(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	// 定金已 SUCCESS（台账 + 权威一致：payment.succeeded 已消费，CR5 补推进经
	// QueryPayment 确认时权威侧必须与台账自洽——生产上事件由 payment-svc 成功后发布，
	// 不存在「台账 SUCCESS 而权威 INIT」）。
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X"}, nil
	}
	_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ? AND payment_type = 'DEPOSIT'`, id)
	require.NoError(t, err)
	_, err = app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
		CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
		Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
	})
	require.NoError(t, err)
	var status string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "SOURCING", status)
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderDepositPaid'`, id))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderConfirmed'`, id))
}

// TestSignature_PayFirstSignLater_EventLost — CR5 补推进触发点（SC100 回归）：
// 定金在 payment-svc 已 SUCCESS 但 payment.succeeded 事件丢失、本地台账仍 INIT 时，
// 签章后须经 QueryPayment 确认 SUCCESS 再推进至 SOURCING——不得只以本地台账裁决，
// 否则订单滞留 PENDING 直至 EV8 48h 自动取消。
func TestSignature_PayFirstSignLater_EventLost(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	id := app.createTestOrder(t)
	// 权威侧定金已 SUCCESS；本地台账保持 INIT（模拟事件丢失，不写库）。
	app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{
			PaymentNo: "PAY-LATE", Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS,
			Amount:   &commonv1.Money{Amount: "30.00", CurrencyCode: "USD"},
			ExpireAt: timestamppb.New(time.Now().Add(30 * time.Minute)),
			OrderId:  id, PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
		}, nil
	}
	var ledger string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM order_payments WHERE order_id = ? AND payment_type = 'DEPOSIT'`, id).Scan(&ledger))
	require.Equal(t, "INIT", ledger, "前置：本地台账仍 INIT")

	_, err := app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
		CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
		Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
	})
	require.NoError(t, err)

	var status string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
	assert.Equal(t, "SOURCING", status, "QueryPayment 确认 SUCCESS 后补推进至 SOURCING")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderDepositPaid'`, id))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderConfirmed'`, id))
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM order_payments WHERE order_id = ? AND payment_type = 'DEPOSIT'`, id).Scan(&ledger))
	assert.Equal(t, "SUCCESS", ledger, "台账按权威回写 SUCCESS")
}

// TestCancel_PaymentRace — OR7 / OR13③：CANCELLED 后 SUCCESS 自动退款；IN_PROGRESS 拒绝。
func TestCancel_PaymentRace(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()

	t.Run("取消后迟到 SUCCESS → 确定性退款", func(t *testing.T) {
		id := app.createTestOrder(t)
		_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
		require.NoError(t, err)
		var status string
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
		assert.Equal(t, "CANCELLED", status)
		// 迟到定金成功事件 → 退款。
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: "PAY-X", OrderId: id}, nil
		}
		var refundNo string
		app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
			refundNo = req.GetRefundNo()
			return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
		}
		require.NoError(t, app.pay.HandlePaymentEvent(ctx, model.PaymentEvent{
			EventID: "ev-late", OrderID: id, BizNo: id + "-DEPOSIT-1", PaymentNo: "PAY-X",
			PaymentType: model.PaymentDeposit, Amount: "30.00", CurrencyCode: "USD",
		}, "payment.succeeded"))
		assert.Equal(t, id+"-DEPOSIT-1-REFUND-CANCEL", refundNo)
	})
	t.Run("IN_PROGRESS → 409 拒绝取消", func(t *testing.T) {
		id := app.createTestOrder(t)
		app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_IN_PROGRESS}, nil
		}
		_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
		require.ErrorIs(t, err, apperr.ErrFailedPrecondition)
		var ae *apperr.AppError
		require.ErrorAs(t, err, &ae)
		require.Equal(t, "payment is being processed, please try again later", ae.Message, "E10⑩ 契约文案")
		var status string
		require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
		assert.Equal(t, "PENDING", status, "IN_PROGRESS 不写终态")
	})
}

// TestCancel_ContractRenderInFlight — 取消与 ContractRender 在飞竞态：返回后 Void 新合同不建支付单。
func TestCancel_ContractRenderInFlight(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	key := newKey()
	renderStarted := make(chan struct{})
	renderRelease := make(chan struct{})
	var voidCalls int
	app.caF.renderFn = func(_ context.Context, _ *cav1.ContractRenderRequest) (*cav1.ContractRenderResponse, error) {
		close(renderStarted)
		<-renderRelease
		return &cav1.ContractRenderResponse{ContractId: "ct1", HtmlContent: "<html>", DocumentHash: "ab"}, nil
	}
	app.caF.voidFn = func(_ context.Context, _ *cav1.VoidContractRequest) (*cav1.VoidContractResponse, error) {
		voidCalls++
		return &cav1.VoidContractResponse{}, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := app.orders.CreateOrder(ctx, validInput(key))
		done <- err
	}()
	<-renderStarted
	// 渲染在飞时取消（需先有订单行——CR3 已落库）。
	var id string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT id FROM orders WHERE idempotency_key = ?`, key).Scan(&id))
	_, err := app.orders.CancelOrder(ctx, id, model.Actor{UserID: "u1", Role: "customer"})
	require.NoError(t, err)
	close(renderRelease)
	require.ErrorIs(t, <-done, apperr.ErrFailedPrecondition)
	assert.GreaterOrEqual(t, voidCalls, 1, "新合同必须作废（取消编排与渲染后复核均幂等 Void）")
	assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM order_payments WHERE order_id = ?`, id), "不得创建支付单")
}

// TestCoupon_ConcurrentSnatch — 券并发抢用：只一单到 SOURCING，失败方完整补偿。
func TestCoupon_ConcurrentSnatch(t *testing.T) {
	SkipIfShort(t)
	app := newTestApp(t, DB(t), Redis(t))
	ctx := context.Background()
	couponID := "44444444-4444-4444-8444-444444444444"
	app.couponF.validateFn = func(_ context.Context, _ *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
		return &productv1.ValidateCouponResponse{Valid: true, CouponAmount: &commonv1.Money{Amount: "10.00", CurrencyCode: "USD"}}, nil
	}
	var redeemCount int
	var mu sync.Mutex
	app.paymentF.queryFn = func(_ context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
		return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: req.GetPaymentNo()}, nil
	}
	app.couponF.redeemFn = func(_ context.Context, _ *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		redeemCount++
		if redeemCount == 1 {
			return &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}, nil
		}
		return &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_ALREADY_USED}, nil
	}
	mkOrder := func() string {
		in := validInput(newKey())
		in.CouponID = &couponID
		res, err := app.orders.CreateOrder(ctx, in)
		require.NoError(t, err)
		return res.Order.Order.ID
	}
	id1, id2 := mkOrder(), mkOrder()
	// 两单定金均 SUCCESS，触发核销推进。
	for _, id := range []string{id1, id2} {
		_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
		require.NoError(t, err)
		_, err = app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
			CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
			Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
		})
		require.NoError(t, err)
	}
	var s1, s2 string
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id1).Scan(&s1))
	require.NoError(t, app.db.QueryRowContext(ctx, `SELECT status FROM orders WHERE id = ?`, id2).Scan(&s2))
	assert.Equal(t, "SOURCING", s1, "先核销成功方推进")
	assert.Equal(t, "CANCELLED", s2, "抢用失败方取消")
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCancelled'`, id2))
	assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCancelledNotified'`, id2))
}
