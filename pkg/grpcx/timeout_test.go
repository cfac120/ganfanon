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

func TestTimeoutInterceptor_NoDeadline(t *testing.T) {
	ctx := context.Background()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	var capturedCtx context.Context
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ctx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)
	d, ok := capturedCtx.Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_ExistingShorterDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	var capturedCtx context.Context
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ctx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)
	d, ok := capturedCtx.Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(1*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_ExistingLongerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	var capturedCtx context.Context
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ctx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)
	d, ok := capturedCtx.Deadline()
	assert.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), d, 100*time.Millisecond)
}

func TestTimeoutInterceptor_AlreadyExpired(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), -1*time.Second)
	defer cancel()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	var capturedCtx context.Context
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ctx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)
	assert.ErrorIs(t, capturedCtx.Err(), context.DeadlineExceeded)
}

func TestTimeoutInterceptor_CancelCalled(t *testing.T) {
	ctx := context.Background()
	interceptor := grpcx.TimeoutInterceptor(3 * time.Second)
	var capturedCtx context.Context
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, iopts ...grpc.CallOption) error {
		capturedCtx = ctx
		return nil
	}
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	err = interceptor(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)
	assert.ErrorIs(t, capturedCtx.Err(), context.Canceled, "defer cancel() must be called to prevent goroutine leak")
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
