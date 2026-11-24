package client

import (
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	paymentv1 "github.com/cfac120/ganfanon/proto/gen/go/payment/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClientChainOpts — §一弹性表 + G14：四条链各构造一次，Downstream 为下游全名
// （重试/熔断指标 service 标签，不得互换或写简称）；payment 仅 Create/Confirm=5s
// 其余 3s；仅 ca 配独立熔断（5 次 / 30s）；MaxRetries 一律 2；CallerService=order-svc。
func TestClientChainOpts(t *testing.T) {
	t.Run("payment 链", func(t *testing.T) {
		opt := paymentChainOpt()
		assert.Equal(t, "order-svc", opt.CallerService)
		assert.Equal(t, "payment-svc", opt.Downstream)
		assert.Equal(t, 3*time.Second, opt.Timeout)
		assert.Equal(t, 2, opt.MaxRetries)
		assert.Nil(t, opt.Breaker, "payment 不设熔断（下单必经）")
		require.Len(t, opt.MethodTimeouts, 2)
		assert.Equal(t, 5*time.Second, opt.MethodTimeouts[paymentv1.PaymentService_CreatePayment_FullMethodName])
		assert.Equal(t, 5*time.Second, opt.MethodTimeouts[paymentv1.PaymentService_ConfirmPay_FullMethodName])
	})
	t.Run("product 链", func(t *testing.T) {
		opt := productChainOpt()
		assert.Equal(t, "order-svc", opt.CallerService)
		assert.Equal(t, "product-svc", opt.Downstream)
		assert.Equal(t, 3*time.Second, opt.Timeout)
		assert.Equal(t, 2, opt.MaxRetries)
		assert.Nil(t, opt.Breaker, "product 不设熔断（下单必经）")
		assert.Empty(t, opt.MethodTimeouts)
	})
	t.Run("ca 链（唯一独立熔断）", func(t *testing.T) {
		opt := caChainOpt()
		assert.Equal(t, "order-svc", opt.CallerService)
		assert.Equal(t, "ca-svc", opt.Downstream)
		assert.Equal(t, 5*time.Second, opt.Timeout)
		assert.Equal(t, 2, opt.MaxRetries)
		require.NotNil(t, opt.Breaker, "仅 ca 配独立熔断实例")
		assert.Empty(t, opt.MethodTimeouts)
	})
	t.Run("user 链", func(t *testing.T) {
		opt := userChainOpt()
		assert.Equal(t, "order-svc", opt.CallerService)
		assert.Equal(t, "user-svc", opt.Downstream)
		assert.Equal(t, 3*time.Second, opt.Timeout)
		assert.Equal(t, 2, opt.MaxRetries)
		assert.Nil(t, opt.Breaker, "user 不设熔断（下单必经）")
		assert.Empty(t, opt.MethodTimeouts)
	})
	t.Run("四链构造不 panic 且 Downstream 空值构造期 panic（G14）", func(t *testing.T) {
		for _, opt := range []grpcx.ClientChainOpt{paymentChainOpt(), productChainOpt(), caChainOpt(), userChainOpt()} {
			require.NotPanics(t, func() { grpcx.NewClientUnaryInterceptors(opt) })
		}
		require.Panics(t, func() {
			grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{CallerService: "order-svc", Timeout: time.Second, MaxRetries: 2})
		}, "Downstream 空值必须构造期 fail-fast")
	})
}
