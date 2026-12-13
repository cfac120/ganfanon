//go:build integration

package integration

import (
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/services/payment-svc/internal/model"
	"github.com/cfac120/ganfanon/services/payment-svc/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIntegration_ConfirmCreateLinearization(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	ctx := t.Context()
	blocking := func() (bool, error) {
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	f := newITService(t, blocking)
	in := createReq("o1-DEPOSIT-1", 1)
	created, err := f.createRPC(ctx, in)
	require.NoError(t, err)
	_, err = f.db.ExecContext(ctx, "UPDATE transactions SET status = 'FAILED' WHERE biz_no = ?", in.BizNo)
	require.NoError(t, err)
	confirmRequest := f.confirmReq(t, ctx, created.PaymentNo)
	confirmErr := make(chan error, 1)
	go func() {
		_, err := f.client.ConfirmPay(callerCtx(ctx, "order-svc"), confirmRequest)
		confirmErr <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("旧单 Confirm 未进入决策阻塞点")
	}

	_, err = f.createRPC(ctx, createReq("o1-DEPOSIT-2", 2))
	require.NoError(t, err, "旧单已过最新 seq 前置后允许并发重开")
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-confirmErr:
		require.Error(t, err)
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "重开先提交后旧单不得再成功")
	case <-time.After(5 * time.Second):
		t.Fatal("旧单 Confirm 未在期限内返回")
	}
	assert.Equal(t, model.StatusFailed, f.txStatus(t, "o1-DEPOSIT-1"))
	assert.Equal(t, model.StatusInit, f.txStatus(t, "o1-DEPOSIT-2"))
	assert.Equal(t, 0, f.pub.countByType(service.EventTypeSucceeded), "不得出现旧单 SUCCESS 事件")
}
