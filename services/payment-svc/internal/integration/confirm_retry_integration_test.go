//go:build integration

package integration

import (
	"sync"
	"testing"

	"github.com/cfac120/ganfanon/pkg/testutil"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_ConfirmFailedRetryIsIdempotent(t *testing.T) {
	decisions := []bool{false, false, true}
	var mu sync.Mutex
	calls := 0
	decide := func() (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if calls >= len(decisions) {
			return true, nil
		}
		v := decisions[calls]
		calls++
		return v, nil
	}
	f := newITService(t, decide)
	logs := testutil.ObserverLogger(t)
	ctx := t.Context()
	created, err := f.createRPC(ctx, createReq("o1-DEPOSIT-1", 1))
	require.NoError(t, err)
	rec, err := f.st.FindByBizNo(ctx, "o1-DEPOSIT-1")
	require.NoError(t, err)
	require.NotNil(t, rec)

	wantStatuses := []paymentv1.TransactionStatus{
		paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED,
		paymentv1.TransactionStatus_TRANSACTION_STATUS_FAILED,
		paymentv1.TransactionStatus_TRANSACTION_STATUS_SUCCESS,
	}
	for i, want := range wantStatuses {
		req := f.confirmReq(t, ctx, created.PaymentNo)
		resp, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), req)
		require.NoError(t, err, "第 %d 次 ConfirmPay", i+1)
		assert.Equal(t, want, resp.Status, "第 %d 次 ConfirmPay", i+1)
	}
	require.Equal(t, 3, calls, "决策器应恰好调用 3 次")
	assert.Equal(t, model.StatusSuccess, f.txStatus(t, "o1-DEPOSIT-1"))
	assert.Equal(t, 1, f.pub.countByType(service.EventTypeSucceeded))

	failedAudits := 0
	for _, entry := range logs.All() {
		m := entry.ContextMap()
		if m["action"] != "confirm_payment" {
			continue
		}
		assert.NotEqual(t, "rejected", m["result"], "FAILED 同单重试不得落 rejected 审计")
		if m["result"] == "failed" {
			failedAudits++
		}
	}
	assert.Equal(t, 2, failedAudits, "前两次 FAILED 各落一条 result=failed 审计")
}
