//go:build integration

package integration

import (
	"testing"

	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_ConfirmSuccessReplay(t *testing.T) {
	f := newITService(t, mustDecide(true))
	ctx := t.Context()
	created, err := f.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)

	req := f.confirmReq(t, ctx, created.PaymentNo)
	first, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), req)
	require.NoError(t, err)
	require.Equal(t, paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS, first.Status)
	require.NotEmpty(t, first.TradeNo)

	replay, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), req)
	require.NoError(t, err)
	assert.Equal(t, first.Status, replay.Status)
	assert.Equal(t, first.TradeNo, replay.TradeNo)
	assert.Equal(t, 1, f.pub.countByType(service.EventTypeSucceeded))
}
