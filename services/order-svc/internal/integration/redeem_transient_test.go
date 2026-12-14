//go:build integration

package integration

import (
	"context"
	"testing"

	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	productv1 "github.com/cfac120/ganfanon/proto/gen/go/product/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/order"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRedeemTransient_QueryAndRetry(t *testing.T) {
	SkipIfShort(t)
	ctx := context.Background()
	couponID := "44444444-4444-4444-8444-444444444444"
	newCouponOrder := func(t *testing.T) (*testApp, string) {
		app := newTestApp(t, DB(t), Redis(t))
		app.couponF.validateFn = func(_ context.Context, _ *productv1.ValidateCouponRequest) (*productv1.ValidateCouponResponse, error) {
			return &productv1.ValidateCouponResponse{Valid: true, CouponAmount: &commonv1.Money{Amount: "10.00", CurrencyCode: "USD"}}, nil
		}
		app.paymentF.queryFn = func(_ context.Context, req *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
			return &paymentv1.QueryPaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, PaymentNo: req.GetPaymentNo()}, nil
		}
		in := validInput(newKey())
		in.CouponID = &couponID
		res, err := app.orders.CreateOrder(ctx, in)
		require.NoError(t, err)
		id := res.Order.Order.ID
		_, err = app.db.ExecContext(ctx, `UPDATE order_payments SET status = 'SUCCESS' WHERE order_id = ?`, id)
		require.NoError(t, err)
		return app, id
	}

	t.Run("Aborted 后查询已核销 → 推进", func(t *testing.T) {
		app, id := newCouponOrder(t)
		app.couponF.redeemFn = func(_ context.Context, _ *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
			return nil, status.Error(codes.Aborted, "redeem in flight")
		}
		app.couponF.queryFn = func(_ context.Context, _ *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
			return &productv1.QueryCouponOperationResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}, nil
		}
		_, err := app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
			CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
			Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
		})
		require.NoError(t, err)
		assert.Equal(t, "SOURCING", orderStatus(t, app, id))
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderConfirmed'`, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCancelled'`, id))
	})

	t.Run("超时且未核销 → 不退款取消，后续重试推进", func(t *testing.T) {
		app, id := newCouponOrder(t)
		app.couponF.redeemFn = func(_ context.Context, _ *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
			return nil, status.Error(codes.Unavailable, "redeem timeout")
		}
		app.couponF.queryFn = func(_ context.Context, _ *productv1.QueryCouponOperationRequest) (*productv1.QueryCouponOperationResponse, error) {
			return &productv1.QueryCouponOperationResponse{Result: productv1.RedeemResult_REDEEM_RESULT_UNSPECIFIED}, nil
		}
		_, err := app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
			CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
			Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
		})
		require.Error(t, err)
		assert.Equal(t, "PENDING", orderStatus(t, app, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type IN ('OrderConfirmed','OrderCancelled')`, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM saga_compensations WHERE order_id = ?`, id))

		app.couponF.redeemFn = func(_ context.Context, _ *productv1.RedeemCouponRequest) (*productv1.RedeemCouponResponse, error) {
			return &productv1.RedeemCouponResponse{Result: productv1.RedeemResult_REDEEM_RESULT_SUCCESS}, nil
		}
		_, err = app.orders.SubmitSignature(ctx, id, "u1", order.SignatureInput{
			CertID: "cert1", DocumentHash: "abababababababababababababababababababababababababababababababab",
			Signature: "c2lnbmF0dXJl", ClientIP: "203.0.113.7",
		})
		require.NoError(t, err)
		assert.Equal(t, "SOURCING", orderStatus(t, app, id))
		assert.Equal(t, int64(1), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderConfirmed'`, id))
		assert.Equal(t, int64(0), countRows(t, app.db, `SELECT COUNT(*) FROM outbox WHERE aggregate_id = ? AND event_type = 'OrderCancelled'`, id))
	})
}

func orderStatus(t *testing.T, app *testApp, id string) string {
	t.Helper()
	var status string
	require.NoError(t, app.db.QueryRowContext(context.Background(), `SELECT status FROM orders WHERE id = ?`, id).Scan(&status))
	return status
}
