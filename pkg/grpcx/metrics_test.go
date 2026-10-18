package grpcx_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	pkgtestutil "github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMetrics_CBStateGaugeOnTransition(t *testing.T) {
	pkgtestutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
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
		cb.RecordFailure(t.Context())
		cb.RecordFailure(t.Context())
		assert.False(t, cb.Allow(t.Context()))
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))
		assert.Equal(t, float64(1),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))

		// 冷却到期后探测：Open → HalfOpen。
		time.Sleep(100 * time.Millisecond)
		assert.True(t, cb.Allow(t.Context()))
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
		assert.Equal(t, float64(1),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))

		// 探测成功：HalfOpen → Closed。
		cb.RecordSuccess(t.Context())
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "half_open")))
		assert.Equal(t, float64(1),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "closed")))
		assert.Equal(t, float64(0),
			testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues(svc, "open")))
	})
}

// 重试计数走真实退避路径：bubble 内假时钟零等待；exhausted WARN 需 logger，
// 用 BubbleSafeLogger 的 nop（bubble 内禁文件日志，见其 doc）。
func TestMetrics_RetryAttemptsCounter(t *testing.T) {
	pkgtestutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		invoker := func(ctx context.Context,
			method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
		) error {
			return status.Error(codes.Unavailable, "transient")
		}

		initial := testutil.ToFloat64(
			grpcx.RetryAttemptsTotal.WithLabelValues("payment-svc", "/payment.PaymentService/Pay"),
		)

		retry := grpcx.RetryInterceptor("payment-svc", 2)
		ctx := grpcx.WithRetryable(context.Background())
		err := retry(ctx, "/payment.PaymentService/Pay", nil, nil, nil, invoker)
		assert.Error(t, err)

		assert.Equal(t, initial+2,
			testutil.ToFloat64(grpcx.RetryAttemptsTotal.WithLabelValues("payment-svc", "/payment.PaymentService/Pay")),
		)
	})
}

// TestServerMetricsInterceptor 锁通用指标 grpc_server_handled_total{method,code}：
// handler 成功与失败各递增一次，code 标签取 status.Code(err)。
func TestServerMetricsInterceptor(t *testing.T) {
	const method = "/ceramic_trade.user.v1.UserService/GetUser"

	t.Run("成功 OK", func(t *testing.T) {
		before := testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "OK"))
		_, herr := grpcx.ServerMetricsInterceptor()(t.Context(), nil,
			&grpc.UnaryServerInfo{FullMethod: method},
			func(ctx context.Context, req any) (any, error) { return "resp", nil })
		require.NoError(t, herr)
		assert.Equal(t, before+1,
			testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "OK")))
	})

	t.Run("失败按码计数", func(t *testing.T) {
		before := testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "InvalidArgument"))
		_, herr := grpcx.ServerMetricsInterceptor()(t.Context(), nil,
			&grpc.UnaryServerInfo{FullMethod: method},
			func(ctx context.Context, req any) (any, error) {
				return nil, status.Error(codes.InvalidArgument, "bad input")
			})
		require.Error(t, herr)
		assert.Equal(t, before+1,
			testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "InvalidArgument")))
	})

	// panic 路径：仍须计一次（recovery 的默认转换码为 Unknown），且 panic 原样重抛。
	// 不记则客户端收到 Unknown、指标里查无此调用，与按码统计口径不符。
	t.Run("handler panic 记 Unknown 并重抛", func(t *testing.T) {
		before := testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "Unknown"))
		require.Panics(t, func() {
			_, _ = grpcx.ServerMetricsInterceptor()(t.Context(), nil,
				&grpc.UnaryServerInfo{FullMethod: method},
				func(ctx context.Context, req any) (any, error) {
					panic("boom")
				})
		}, "metrics 层不得吞掉 panic")
		assert.Equal(t, before+1,
			testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "Unknown")))
	})
}

// TestServerMetricsStreamInterceptor 锁流式对等层：按「流」计一次，口径同一元。
func TestServerMetricsStreamInterceptor(t *testing.T) {
	const method = "/ceramic_trade.product.v1.ProductService/StreamProducts"
	info := &grpc.StreamServerInfo{FullMethod: method}

	t.Run("成功 OK", func(t *testing.T) {
		before := testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "OK"))
		err := grpcx.ServerMetricsStreamInterceptor()(nil, nil, info,
			func(srv any, stream grpc.ServerStream) error { return nil })
		require.NoError(t, err)
		assert.Equal(t, before+1,
			testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "OK")))
	})

	t.Run("handler panic 记 Unknown 并重抛", func(t *testing.T) {
		before := testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "Unknown"))
		require.Panics(t, func() {
			_ = grpcx.ServerMetricsStreamInterceptor()(nil, nil, info,
				func(srv any, stream grpc.ServerStream) error { panic("boom") })
		})
		assert.Equal(t, before+1,
			testutil.ToFloat64(grpcx.ServerHandledTotal.WithLabelValues(method, "Unknown")))
	})
}

// TestValidateRegistration 锁注册校验：注册正常时通过、幂等；同名冲突收集器
// 顶替时报错并点名指标名（本包计数器采集端不可见的场景）。
func TestValidateRegistration(t *testing.T) {
	t.Run("正常注册通过", func(t *testing.T) {
		require.NoError(t, grpcx.ValidateRegistration())
		require.NoError(t, grpcx.ValidateRegistration(), "重复调用应幂等")
	})

	t.Run("同名冲突收集器报错", func(t *testing.T) {
		// 模拟「同签名收集器」占位（如依赖图里另一份注册同指标的库）：
		// client_golang 按 fqName 的 dimHash（标签名+Help）做一致性校验，
		// 且 dimHashesByName 在 Unregister 后不清——占位收集器必须与本包
		// 同标签同 Help 才能注册成功并走到 AlreadyRegisteredError 静默路径；
		// 不同标签/Help 的生态库注册会直接报硬错误（其 init 自身即炸）。
		require.True(t, prometheus.Unregister(grpcx.ServerHandledTotal))
		conflicting := prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name: "grpc_server_handled_total",
				Help: "Total number of gRPC server-side RPCs handled, partitioned by method and status code.",
			},
			[]string{"method", "code"},
		)
		require.NoError(t, prometheus.Register(conflicting))
		t.Cleanup(func() {
			prometheus.Unregister(conflicting)
			require.NoError(t, prometheus.Register(grpcx.ServerHandledTotal))
		})

		err := grpcx.ValidateRegistration()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "grpc_server_handled_total")
	})
}
