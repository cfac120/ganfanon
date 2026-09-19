package grpcx_test

import (
	"context"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/cfac120/ganfanon/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestChainUnaryClient_Order(t *testing.T) {
	order := make([]string, 0, 7)
	timeCeptor := func(ctx context.Context,
		method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		order = append(order, "timeout:before")
		defer func() {
			order = append(order, "timeout:after")
		}()
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	retryCeptor := func(ctx context.Context,
		method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		order = append(order, "retry:before")
		defer func() {
			order = append(order, "retry:after")
		}()
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	CBCeptor := func(ctx context.Context,
		method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		order = append(order, "cb:before")
		defer func() {
			order = append(order, "cb:after")
		}()
		return invoker(ctx, method, req, reply, cc, opts...)
	}

	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
	) error {
		order = append(order, "invoker")
		return nil
	}

	conn, _ := grpc.NewClient("test")
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}

	chain := grpcx.ChainUnaryClient(timeCeptor, retryCeptor, CBCeptor)
	err := chain(t.Context(), "", nil, nil, conn, invoker)
	require.NoError(t, err)
	tests := []struct {
		want   string
		actual string
	}{
		{want: "timeout:before", actual: order[0]},
		{want: "retry:before", actual: order[1]},
		{want: "cb:before", actual: order[2]},
		{want: "invoker", actual: order[3]},
		{want: "cb:after", actual: order[4]},
		{want: "retry:after", actual: order[5]},
		{want: "timeout:after", actual: order[6]},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.actual)
	}

}

func TestChainUnaryClient_Integration(t *testing.T) {
	logger.Reset()
	cleanup := logger.MustNew(logger.WithMode("development"), logger.WithLogDir(t.TempDir()))
	defer cleanup()

	svc := "test"
	timeCeptor := grpcx.TimeoutInterceptor(3 * time.Second)
	retryCeptor := grpcx.RetryInterceptor(svc, 2)
	cb := grpcx.NewCircuitBreaker(svc, 3, 100*time.Millisecond)
	CBCeptor := grpcx.CircuitBreakerInterceptor(cb)

	callNum := 0
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption,
	) error {
		callNum++
		if callNum == 1 {
			return status.Error(codes.Unavailable, "")
		}
		return nil
	}
	conn, _ := grpc.NewClient("test")
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}

	chain := grpcx.ChainUnaryClient(timeCeptor, retryCeptor, CBCeptor)
	ctx := grpcx.WithRetryable(t.Context())
	err := chain(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)

	assert.Equal(t, 2, callNum)
	assert.True(t, cb.Allow(), "Closed 状态下 Allow 应返回 true")
}

func TestChainUnaryClient_Empty(t *testing.T) {
	invokerCalled := false
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokerCalled = true
		return nil
	}

	conn, _ := grpc.NewClient("test")
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}

	chain := grpcx.ChainUnaryClient()
	err := chain(t.Context(), "", nil, nil, conn, invoker)
	require.NoError(t, err)
	assert.True(t, invokerCalled, "空链应直接调用 invoker")
}

func TestChainUnaryClient_Single(t *testing.T) {
	intercepted := false
	ceptor := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		intercepted = true
		return invoker(ctx, method, req, reply, cc, opts...)
	}
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		return nil
	}

	conn, _ := grpc.NewClient("test")
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}

	chain := grpcx.ChainUnaryClient(ceptor)
	err := chain(t.Context(), "", nil, nil, conn, invoker)
	require.NoError(t, err)
	assert.True(t, intercepted, "单拦截器应被执行")
}
