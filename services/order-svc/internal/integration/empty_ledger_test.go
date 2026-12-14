//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	commonv1 "github.com/cfac120/ganfanon/proto/gen/go/common/v1"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/order-svc/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestEmptyLedger_ReconcileAllEntrypoints(t *testing.T) {
	SkipIfShort(t)
	for _, tc := range []struct {
		name         string
		status       paymentv1.TransactionStatus
		wantFinal    string
		wantRefunds  int
		wantCloseCnt int
	}{
		{name: "上游已付款", status: paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, wantFinal: "REFUNDED", wantRefunds: 1},
		{name: "上游已受理未付款", status: paymentv1.TransactionStatus_TRANSACTION_STATUS_INIT, wantFinal: "CLOSED", wantCloseCnt: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newTestApp(t, DB(t), Redis(t))
			ctx := context.Background()
			id := app.createTestOrder(t)
			_, err := app.db.ExecContext(ctx, `UPDATE order_payments SET payment_no = NULL, status = 'INIT' WHERE order_id = ?`, id)
			require.NoError(t, err)
			app.paymentF.queryFn = func(_ context.Context, _ *paymentv1.QueryPaymentRequest) (*paymentv1.QueryPaymentResponse, error) {
				return &paymentv1.QueryPaymentResponse{
					PaymentNo: "PAY-EMPTY", Status: tc.status, PayToken: "tok-empty",
					Amount:   &commonv1.Money{Amount: "30.00", CurrencyCode: "USD"},
					ExpireAt: timestamppb.New(time.Now().Add(30 * time.Minute)),
					OrderId:  id, PaymentType: paymentv1.PaymentType_PAYMENT_TYPE_DEPOSIT,
				}, nil
			}
			closeCalls := 0
			app.paymentF.closeFn = func(_ context.Context, _ *paymentv1.ClosePaymentRequest) (*paymentv1.ClosePaymentResponse, error) {
				closeCalls++
				return &paymentv1.ClosePaymentResponse{Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_CLOSED}, nil
			}
			refundCalls := 0
			app.paymentF.refundFn = func(_ context.Context, req *paymentv1.RefundRequest) (*paymentv1.RefundResponse, error) {
				refundCalls++
				return &paymentv1.RefundResponse{RefundNo: req.GetRefundNo(), Status: paymentv1.TransactionStatus_TRANSACTION_STATUS_REFUNDED}, nil
			}
			actor := model.Actor{UserID: "u1", Role: "customer"}

			_, err = app.pay.QueryAndReconcile(ctx, id, model.PaymentDeposit)
			require.NoError(t, err)
			latest, err := app.pay.LatestPayment(ctx, id, model.PaymentDeposit, actor)
			require.NoError(t, err)
			assert.Equal(t, "PAY-EMPTY", latest.PaymentNo)
			cashier, err := app.pay.GetPaymentByNo(ctx, "PAY-EMPTY", actor)
			require.NoError(t, err)
			assert.Equal(t, "tok-empty", cashier.PayToken)

			_, err = app.orders.CancelOrder(ctx, id, actor)
			require.NoError(t, err)
			assert.Equal(t, "CANCELLED", orderStatus(t, app, id))
			assert.Equal(t, tc.wantFinal, paymentStatus(t, app, id, model.PaymentDeposit))
			assert.Equal(t, tc.wantRefunds, refundCalls)
			assert.Equal(t, tc.wantCloseCnt, closeCalls)
			var paymentNo *string
			require.NoError(t, app.db.QueryRowContext(ctx, `SELECT payment_no FROM order_payments WHERE order_id = ?`, id).Scan(&paymentNo))
			require.NotNil(t, paymentNo)
			assert.Equal(t, "PAY-EMPTY", *paymentNo)
		})
	}
}
