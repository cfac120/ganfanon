package grpcx_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// ① Closed → Open：连续失败计数达到阈值后断路器打开。
// 验证：3 次 RecordFailure 后第 4 次 Allow 返回 false。
func TestCircuitBreaker_ClosedToOpen(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)

	// 连续 3 次失败，每步 Allow 都应放行。
	for range 3 {
		assert.True(t, cb.Allow(t.Context()), "Closed 状态下 Allow 应返回 true")
		cb.RecordFailure(t.Context())
	}
	// 第 4 次：断路器已 Open。
	assert.False(t, cb.Allow(t.Context()), "达到 failThreshold 后 Allow 应返回 false")
}

// ② Open → HalfOpen：熔断冷却时间后自动进入 HalfOpen 探测状态。
// 验证：Open 超时后第一个 Allow 返回 true（探测），第二个返回 false（单探测闸门）。
func TestCircuitBreaker_OpenToHalfOpen(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		// Open 状态。
		assert.False(t, cb.Allow(t.Context()))
		// 等待冷却（openDuration=100ms，sleep 120ms 留余量）。
		time.Sleep(120 * time.Millisecond)
		// 冷却到期，第一个 Allow 成为探测。
		assert.True(t, cb.Allow(t.Context()), "冷却后应进入 HalfOpen 探测")
		// 第二个 Allow 被 inProbe 闸门挡住。
		assert.False(t, cb.Allow(t.Context()), "已有探测进行中，第二个请求应被拒绝")
	})
}

// ③ HalfOpen → Closed：探测成功后断路器关闭，failCount 重置。
// 验证：HalfOpen 下 RecordSuccess 后 Allow 持续放行 + 重新需要累积阈值才能 Open。
func TestCircuitBreaker_HalfOpenToClosed(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		// Open → 冷却 → HalfOpen。
		assert.False(t, cb.Allow(t.Context()))
		time.Sleep(120 * time.Millisecond)
		// 进入 HalfOpen 成为探测。
		require.True(t, cb.Allow(t.Context()), "冷却后应进入 HalfOpen")
		// 探测成功 → Closed。
		cb.RecordSuccess(t.Context())
		// 恢复 Closed：Allow 必须放行。
		assert.True(t, cb.Allow(t.Context()), "RecordSuccess 后应回到 Closed")

		// 行为验证：failCount 已重置，需重新累积 3 次失败才会再次 Open。
		cb.RecordFailure(t.Context()) // failCount=1
		assert.True(t, cb.Allow(t.Context()))
		cb.RecordFailure(t.Context()) // failCount=2
		assert.True(t, cb.Allow(t.Context()), "failCount 重置后第 2 次失败应仍放行")
		cb.RecordFailure(t.Context()) // failCount=3 → Open
		assert.False(t, cb.Allow(t.Context()), "failCount 重置后第 3 次失败应触发 Open")
	})
}

// ④ HalfOpen → Open：探测失败立即回到 Open，重新计时冷却。
// 验证：HalfOpen 下 RecordFailure 后 Allow 立即返回 false，冷却期内持续拒绝。
func TestCircuitBreaker_HalfOpenToOpen(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		assert.False(t, cb.Allow(t.Context()))
		time.Sleep(120 * time.Millisecond)
		// 进入 HalfOpen 探测。
		require.True(t, cb.Allow(t.Context()))
		// 探测失败。
		cb.RecordFailure(t.Context())
		// 立即回 Open，Allow 返回 false。
		assert.False(t, cb.Allow(t.Context()), "探测失败应立即回 Open")
		// 进一步验证：冷却未过期间仍被拒绝（证明是重新计时的 Open，不是其他状态）。
		assert.False(t, cb.Allow(t.Context()), "重新 Open 后冷却期内应拒绝")
	})
}

// ⑤ HalfOpen 单探测闸门：inProbe 标记保证同时仅 1 个请求作为探测。
// 验证：主 goroutine 拿到探测后，并发 goroutine 的 Allow 返回 false。
func TestCircuitBreaker_HalfOpenOnlyOneProbe(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		assert.False(t, cb.Allow(t.Context()))
		time.Sleep(120 * time.Millisecond)
		// 主 goroutine 拿到探测。
		require.True(t, cb.Allow(t.Context()), "主 goroutine 应成为探测请求")

		// 并发 goroutine 试图 Allow，应在 inProbe 闸门处失败。
		probe2 := make(chan bool, 1)
		go func() {
			probe2 <- cb.Allow(t.Context())
		}()
		assert.False(t, <-probe2, "inProbe 已被占用，并发请求应被拒绝")
	})
}

// ⑥ Reset 的用例见同包 internal test（circuitbreaker_internal_test.go）：
// reset 是非导出方法（状态机不含人工干预入口，见其注释），外部测试包无法调用。

// ⑦ ErrCircuitOpen sentinel — 实现 GRPCStatus 返回 codes.Unavailable。
func TestErrCircuitOpen_IsSentinel(t *testing.T) {
	sta, ok := status.FromError(grpcx.ErrCircuitOpen)
	require.True(t, ok, "ErrCircuitOpen 必须实现 GRPCStatus")
	assert.Equal(t, codes.Unavailable, sta.Code())
}

// ⑧ 探测失败后 inProbe 释放：验证 RecordFailure 在 HalfOpen 分支正确清零
// inProbe 标记，否则再次冷却后无法进入 HalfOpen（熔断器被永久卡死）。
// 与 ④ 的区别：④ 验证"立即回 Open"，⑧ 验证"可以再次进入 HalfOpen"。
func TestCircuitBreaker_HalfOpenProbeFailure(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		// Open → 冷却 → HalfOpen。
		assert.False(t, cb.Allow(t.Context()))
		time.Sleep(120 * time.Millisecond)
		require.True(t, cb.Allow(t.Context()), "应进入 HalfOpen")
		// 探测失败，应回 Open 并释放 inProbe。
		cb.RecordFailure(t.Context())
		// 再等一次冷却，应能再次进入 HalfOpen（证明 inProbe 已被释放）。
		time.Sleep(120 * time.Millisecond)
		assert.True(t, cb.Allow(t.Context()), "inProbe 释放后应能再次进入 HalfOpen")
	})
}

// ⑨ 并发安全：10 goroutine × 20 次 Allow+RecordFailure，无断言，靠
// go test -race 检测 data race。
func TestCircuitBreaker_Concurrent(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 20 {
				cb.Allow(t.Context())
				cb.RecordFailure(t.Context())
			}
		})
	}
	wg.Wait()
}

// ⑩ RecordNonTransientFailure：Closed 下 noop（不增 failCount 不重置），
// HalfOpen 下非瞬态响应视为下游可达→探测成功转 Closed（非瞬态不计入熔断）。
func TestCircuitBreaker_RecordNonTransientFailure(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)

		// — 场景 A：Closed 下 noop —
		cb.RecordNonTransientFailure(t.Context())
		cb.RecordNonTransientFailure(t.Context())
		assert.True(t, cb.Allow(t.Context()), "Closed 下 RecordNonTransientFailure 应是 noop")

		// failCount 未被清零：再 3 次正常失败仍可触发 Open。
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		assert.False(t, cb.Allow(t.Context()), "RecordNonTransientFailure 不应重置 failCount")

		// — 场景 B：HalfOpen 下非瞬态响应视为可达 → Closed —
		time.Sleep(120 * time.Millisecond)
		require.True(t, cb.Allow(t.Context()), "应进入 HalfOpen")
		cb.RecordNonTransientFailure(t.Context())
		assert.True(t, cb.Allow(t.Context()), "HalfOpen 下非瞬态响应应判可达转 Closed")
	})
}

// TestState_String 验证 State.String() 返回可读名称。
func TestState_String(t *testing.T) {
	assert.Equal(t, "closed", grpcx.Closed.String())
	assert.Equal(t, "open", grpcx.Open.String())
	assert.Equal(t, "half_open", grpcx.HalfOpen.String())
	// 未知状态零值。
	assert.Equal(t, "unknown", grpcx.State(99).String())
}

// TestSentinelError_Error 验证哨兵错误的 Error() 方法。
func TestSentinelError_Error(t *testing.T) {
	assert.Equal(t, "circuit breaker open", grpcx.ErrCircuitOpen.Error())
}

// TestNewCircuitBreaker_Validation 验证构造函数的参数校验。
func TestNewCircuitBreaker_Validation(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.NewCircuitBreaker("test", 0, 100*time.Millisecond)
	}, "failThreshold=0 应 panic")

	assert.Panics(t, func() {
		grpcx.NewCircuitBreaker("test", -1, 100*time.Millisecond)
	}, "failThreshold<0 应 panic")

	assert.Panics(t, func() {
		grpcx.NewCircuitBreaker("test", 3, 0)
	}, "openDuration=0 应 panic")
}

// TestCircuitBreakerInterceptor_NilCB 验证传入 nil CircuitBreaker 时 panic。
func TestCircuitBreakerInterceptor_NilCB(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.CircuitBreakerInterceptor(nil)
	}, "nil cb 应 panic")
}

// ⑪ Per-service isolation：不同 service 的 CB 实例完全独立，互不影响。
func TestCB_PerServiceIsolation(t *testing.T) {
	setFileLogger(t)
	cbPayment := grpcx.NewCircuitBreaker("payment-svc", 3, 100*time.Millisecond)
	cbProduct := grpcx.NewCircuitBreaker("product-svc", 3, 100*time.Millisecond)

	// 将 payment-svc 的 CB 熔断。
	for range 3 {
		assert.True(t, cbPayment.Allow(t.Context()))
		cbPayment.RecordFailure(t.Context())
	}
	assert.False(t, cbPayment.Allow(t.Context()), "payment-svc 应已熔断")

	// product-svc 的 CB 完全独立，仍应放行。
	assert.True(t, cbProduct.Allow(t.Context()), "product-svc 独立实例不应受 payment-svc 熔断影响")
}

// ⑫ State change logging：状态变更日志调用不 panic，且含 service 标识。
func TestCB_StateChangeLogs(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("inventory-svc", 3, 100*time.Millisecond)

		// Closed → Open（RecordFailure 触发 WARN: "circuit breaker opened"）。
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		assert.False(t, cb.Allow(t.Context()))

		// Open → HalfOpen（Allow 触发 WARN: "circuit breaker half-open (probe)"）。
		time.Sleep(120 * time.Millisecond)
		require.True(t, cb.Allow(t.Context()), "冷却后应进入 HalfOpen")

		// HalfOpen → Closed（RecordSuccess 触发 WARN: "circuit breaker closed (probe succeeded)"）。
		cb.RecordSuccess(t.Context())
		assert.True(t, cb.Allow(t.Context()), "探测成功后应回到 Closed")

		// 再次触发 Closed → Open，然后 HalfOpen → Open（RecordFailure 触发 WARN: "circuit breaker opened (probe failed)"）。
		for range 3 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		time.Sleep(120 * time.Millisecond)
		require.True(t, cb.Allow(t.Context()), "冷却后应进入 HalfOpen")
		cb.RecordFailure(t.Context())
		assert.False(t, cb.Allow(t.Context()), "探测失败应回 Open")
	})
}

func TestCBInterceptor_RecordsTransient(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 4, 100*time.Millisecond)
	interceptor := grpcx.CircuitBreakerInterceptor(cb)

	testCases := []struct {
		invoker grpc.UnaryInvoker
		errcode codes.Code
	}{
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.Unavailable, "")
			},
			errcode: codes.Unavailable,
		},
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.DeadlineExceeded, "")
			},
			errcode: codes.DeadlineExceeded,
		},
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.ResourceExhausted, "")
			},
			errcode: codes.ResourceExhausted,
		},
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.Aborted, "")
			},
			errcode: codes.Aborted,
		},
	}
	for i, tc := range testCases {
		conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		err = interceptor(t.Context(), "", nil, nil, conn, tc.invoker)
		require.Error(t, err)
		assert.Equal(t, tc.errcode, status.Code(err))
		if i < len(testCases)-1 {
			assert.True(t, cb.Allow(t.Context()), tc.errcode.String()+" should still allow after failCount < threshold")
		} else {
			assert.False(t, cb.Allow(t.Context()), tc.errcode.String()+" should trip circuit after failCount reaches threshold")
		}
		_ = conn.Close()
	}
}

func TestCBInterceptor_IgnoresCallerError(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 3, 100*time.Millisecond)
	interceptor := grpcx.CircuitBreakerInterceptor(cb)

	testCases := []struct {
		invoker grpc.UnaryInvoker
		errcode codes.Code
	}{
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.InvalidArgument, "")
			},
			errcode: codes.InvalidArgument,
		},
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.NotFound, "")
			},
			errcode: codes.NotFound,
		},
		{
			invoker: func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
				return status.Error(codes.PermissionDenied, "")
			},
			errcode: codes.PermissionDenied,
		},
	}
	for _, tc := range testCases {
		conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		err = interceptor(t.Context(), "", nil, nil, conn, tc.invoker)
		require.Error(t, err)
		assert.Equal(t, tc.errcode, status.Code(err))
		assert.True(t, cb.Allow(t.Context()), tc.errcode.String()+" not transient error, should allow ")
		_ = conn.Close()
	}
	assert.True(t, cb.Allow(t.Context()))
}

func TestCBInterceptor_OpenCircuit(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 1, 100*time.Millisecond)
	cb.RecordFailure(t.Context())
	cb.RecordFailure(t.Context())
	interceptor := grpcx.CircuitBreakerInterceptor(cb)
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(t.Context(), "", nil, nil, conn, invoker)
	require.Error(t, err)
	assert.ErrorIs(t, err, grpcx.ErrCircuitOpen)
}

func TestCBInterceptor_NoCBPropagation(t *testing.T) {
	setFileLogger(t)
	cb := grpcx.NewCircuitBreaker("test", 1, 100*time.Millisecond)
	interceptor := grpcx.CircuitBreakerInterceptor(cb)
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		return grpcx.ErrCircuitOpen
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(t.Context(), "", nil, nil, conn, invoker)
	assert.ErrorIs(t, err, grpcx.ErrCircuitOpen)
	assert.True(t, cb.Allow(t.Context()), "out circuit breaker should allow")
}

// ⑬ 拦截器成功路径：HalfOpen 探测 + invoker 成功 → 回 Closed，且 failCount
// 清零需重新累积阈值（删掉 invokeAndRecord 里的 RecordSuccess 调用时本用例必须变红）。
func TestCBInterceptor_SuccessRecordsSuccess(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 2, 100*time.Millisecond)
		interceptor := grpcx.CircuitBreakerInterceptor(cb)
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			return nil
		}

		// Closed → Open。
		for range 2 {
			assert.True(t, cb.Allow(t.Context()))
			cb.RecordFailure(t.Context())
		}
		assert.False(t, cb.Allow(t.Context()))

		// 冷却 → 探测：拦截器内 invoker 成功 → RecordSuccess → Closed。
		time.Sleep(120 * time.Millisecond)
		require.NoError(t, interceptor(context.Background(), "", nil, nil, nil, invoker))
		assert.True(t, cb.Allow(t.Context()), "探测成功后应回 Closed")

		// failCount 已清零：需重新累积 2 次失败才再 Open。
		cb.RecordFailure(t.Context())
		assert.True(t, cb.Allow(t.Context()))
		cb.RecordFailure(t.Context())
		assert.False(t, cb.Allow(t.Context()), "RecordSuccess 应清零 failCount，需重新累积阈值")
	})
}

// ⑭ 探测路径 panic 兜底：invoker panic 时 Record* 不会被调用，inProbe 将永久
// 占用卡死 HalfOpen。拦截器须把 panic 按瞬态失败回写（回 Open 重新冷却）后
// 原样重抛——既不吞 panic，也不留死闸门。
func TestCBInterceptor_PanicProbeFallback(t *testing.T) {
	testutil.BubbleSafeLogger(t)

	synctest.Test(t, func(t *testing.T) {
		cb := grpcx.NewCircuitBreaker("test", 1, 100*time.Millisecond)
		interceptor := grpcx.CircuitBreakerInterceptor(cb)
		panicky := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			panic("boom")
		}

		// Closed → Open（threshold=1）。
		assert.True(t, cb.Allow(t.Context()))
		cb.RecordFailure(t.Context())
		assert.False(t, cb.Allow(t.Context()))

		// 冷却 → 探测：invoker panic 须原样上抛。
		time.Sleep(120 * time.Millisecond)
		assert.Panics(t, func() {
			_ = interceptor(context.Background(), "", nil, nil, nil, panicky)
		}, "invoker panic 应原样上抛，不得吞掉")

		// 兜底按瞬态失败回写：立即回 Open；且探测闸门已释放，再冷却后可重新探测。
		assert.False(t, cb.Allow(t.Context()), "panic 应按瞬态失败处理回 Open")
		time.Sleep(120 * time.Millisecond)
		assert.True(t, cb.Allow(t.Context()), "兜底须释放探测闸门，冷却后应能再次进入 HalfOpen")
	})
}
