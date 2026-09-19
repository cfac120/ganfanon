package grpcx_test

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestMetrics_CBStateGaugeOnTransition(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	defer cleanup()

	svc := "payment"

	// 创建后初始状态应为 closed=1，其余为 0。
	cb := grpcx.NewCircuitBreaker(svc, 2, 100*time.Millisecond)
	assert.Equal(t, float64(1),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))

	// 触发熔断：Closed → Open。
	cb.RecordFailure()
	cb.RecordFailure()
	assert.False(t, cb.Allow())
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))
	assert.Equal(t, float64(1),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))

	// 冷却到期后探测：Open → HalfOpen。
	time.Sleep(100 * time.Millisecond)
	assert.True(t, cb.Allow())
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
	assert.Equal(t, float64(1),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))

	// 探测成功：HalfOpen → Closed。
	cb.RecordSuccess()
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))
	assert.Equal(t, float64(1),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
}
func TestMetrics_RetryAttemptsCounter(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	defer cleanup()

	invoker := func(ctx context.Context,
		method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
	) error {
		return status.Error(codes.Unavailable, "transient")
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	initial := testutil.ToFloat64(
		grpcx.RetryAttemptsTotal.WithLabelValues("payment-svc", "/payment.PaymentService/Pay"),
	)

	retry := grpcx.RetryInterceptor("payment-svc", 2)
	ctx := grpcx.WithRetryable(t.Context())
	err = retry(ctx, "/payment.PaymentService/Pay", nil, nil, conn, invoker)
	assert.Error(t, err)

	assert.Equal(t, initial+2,
		testutil.ToFloat64(grpcx.RetryAttemptsTotal.WithLabelValues("payment-svc", "/payment.PaymentService/Pay")),
	)

}
