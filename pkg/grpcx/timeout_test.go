package grpcx_test

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// invokeWithConn 用捕获 ctx 的假 invoker 跑一次 interceptor，返回被 invoker
// 收到的 ctx；conn 仅为满足签名而构造，不被触达（收敛 5 处重复的
// invoker + NewClient + Close 样板）。
func invokeWithConn(t *testing.T, interceptor grpc.UnaryClientInterceptor, ctx context.Context) context.Context {
	t.Helper()
	return invokeMethodWithConn(t, interceptor, ctx, "")
}

func invokeMethodWithConn(t *testing.T, interceptor grpc.UnaryClientInterceptor, ctx context.Context, method string) context.Context {
	t.Helper()
	var capturedCtx context.Context
	invoker := func(ictx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ictx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, interceptor(ctx, method, nil, nil, conn, invoker))
	return capturedCtx
}

func TestTimeoutInterceptor_NoDeadline(t *testing.T) {
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	d, ok := invokeWithConn(t, interceptor, context.Background()).Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_ExistingShorterDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	d, ok := invokeWithConn(t, interceptor, ctx).Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(1*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_ExistingLongerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	d, ok := invokeWithConn(t, interceptor, ctx).Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_AlreadyExpired(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), -1*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	assert.ErrorIs(t, invokeWithConn(t, interceptor, ctx).Err(), context.DeadlineExceeded)
}

func TestTimeoutInterceptor_CancelCalled(t *testing.T) {
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	assert.ErrorIs(t, invokeWithConn(t, interceptor, context.Background()).Err(), context.Canceled, "defer cancel() must be called to prevent goroutine leak")
}

// TestTimeoutInterceptor_ZeroTimeout 验证 defaultTimeout <= 0 时 panic。
// 零或负超时无意义，构造期 fail-fast 比运行期行为异常更易诊断。
func TestTimeoutInterceptor_ZeroTimeout(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.TimeoutInterceptor(0)
	}, "defaultTimeout=0 应 panic")

	assert.Panics(t, func() {
		grpcx.TimeoutInterceptor(-1 * time.Second)
	}, "defaultTimeout<0 应 panic")
}

func TestTimeoutInterceptorWithMethodOverrides(t *testing.T) {
	const createMethod = "/ceramic_trade.payment.v1.PaymentService/CreatePayment"
	const queryMethod = "/ceramic_trade.payment.v1.PaymentService/QueryPayment"
	interceptor := grpcx.TimeoutInterceptorWithMethodOverrides(3*time.Second, map[string]time.Duration{
		createMethod: 5 * time.Second,
	})

	createDeadline, ok := invokeMethodWithConn(t, interceptor, context.Background(), createMethod).Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(5*time.Second), createDeadline, 100*time.Millisecond)
	queryDeadline, ok := invokeMethodWithConn(t, interceptor, context.Background(), queryMethod).Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), queryDeadline, 100*time.Millisecond)

	parent, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	inheritedDeadline, ok := invokeMethodWithConn(t, interceptor, parent, createMethod).Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(4*time.Second), inheritedDeadline, 100*time.Millisecond, "覆盖值仍须服从父 deadline 的 min 语义")
}

func TestTimeoutInterceptorWithMethodOverrides_Guards(t *testing.T) {
	assert.Panics(t, func() {
		grpcx.TimeoutInterceptorWithMethodOverrides(3*time.Second, map[string]time.Duration{"": time.Second})
	})
	assert.Panics(t, func() {
		grpcx.TimeoutInterceptorWithMethodOverrides(3*time.Second, map[string]time.Duration{"/svc/method": 0})
	})
}
