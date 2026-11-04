package grpcx_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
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

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	chain := grpcx.ChainUnaryClient(timeCeptor, retryCeptor, CBCeptor)
	err = chain(t.Context(), "", nil, nil, conn, invoker)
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
	setFileLogger(t)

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
	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	chain := grpcx.ChainUnaryClient(timeCeptor, retryCeptor, CBCeptor)
	ctx := grpcx.WithRetryable(t.Context())
	err = chain(ctx, "", nil, nil, conn, invoker)
	require.NoError(t, err)

	assert.Equal(t, 2, callNum)
	assert.True(t, cb.Allow(t.Context()), "Closed 状态下 Allow 应返回 true")
}

func TestChainUnaryClient_Empty(t *testing.T) {
	invokerCalled := false
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		invokerCalled = true
		return nil
	}

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	chain := grpcx.ChainUnaryClient()
	err = chain(t.Context(), "", nil, nil, conn, invoker)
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

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	chain := grpcx.ChainUnaryClient(ceptor)
	err = chain(t.Context(), "", nil, nil, conn, invoker)
	require.NoError(t, err)
	assert.True(t, intercepted, "单拦截器应被执行")
}

// TestNewClientUnaryInterceptors_Guards 锁装配点的合法性守卫与层数：
// 缺身份 / 缺下游 / 超时非正 / 重试为负均属装配错误（构造期 panic）；
// 可选层按语义跳过（MaxRetries=0 无重试层、Breaker=nil 无熔断层）。
func TestNewClientUnaryInterceptors_Guards(t *testing.T) {
	valid := grpcx.ClientChainOpt{
		CallerService: "user-svc",
		Downstream:    "ca-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
	}

	t.Run("全量四层", func(t *testing.T) {
		opt := valid
		opt.Breaker = grpcx.NewCircuitBreaker("ca-svc-chain-full", 5, time.Minute)
		ics := grpcx.NewClientUnaryInterceptors(opt)
		require.Len(t, ics, 4, "身份 + 超时 + 重试 + 熔断")
		for i, ic := range ics {
			require.NotNil(t, ic, "interceptor[%d] 不得为 nil", i)
		}
	})

	t.Run("可选层跳过", func(t *testing.T) {
		opt := valid
		opt.MaxRetries = 0
		require.Len(t, grpcx.NewClientUnaryInterceptors(opt), 2, "无重试层且无熔断层")
	})

	t.Run("非法装配 panic", func(t *testing.T) {
		bad := map[string]grpcx.ClientChainOpt{
			"缺CallerService": {Downstream: "ca-svc", Timeout: time.Second},
			"缺Downstream":    {CallerService: "user-svc", Timeout: time.Second},
			"超时非正":           {CallerService: "user-svc", Downstream: "ca-svc"},
			"重试为负":           {CallerService: "user-svc", Downstream: "ca-svc", Timeout: time.Second, MaxRetries: -1},
		}
		for name, opt := range bad {
			t.Run(name, func(t *testing.T) {
				require.Panics(t, func() { grpcx.NewClientUnaryInterceptors(opt) })
			})
		}
	})
}

// TestNewClientUnaryInterceptors_Behavior 端到端断言标准客户端链的四项行为契约：
// 身份注入、超时、标记后重试、熔断拒绝不入下游。
// 层间顺序由 ChainUnaryClient 的洋葱模型承载（见 TestChainUnaryClient_Order），
// 本测试关注装配点是否把各层参数接到位、短路是否符合口径。
func TestNewClientUnaryInterceptors_Behavior(t *testing.T) {
	setFileLogger(t)

	conn, err := grpc.NewClient("test", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	opt := grpcx.ClientChainOpt{
		CallerService: "user-svc",
		Downstream:    "ca-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
	}

	t.Run("注入身份与超时", func(t *testing.T) {
		var gotCaller string
		var gotDeadline time.Time
		var hasDeadline bool
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			if md, ok := metadata.FromOutgoingContext(ctx); ok {
				if vals := md.Get(grpcx.MDKeyCallerService); len(vals) > 0 {
					gotCaller = vals[0]
				}
			}
			gotDeadline, hasDeadline = ctx.Deadline()
			return nil
		}

		chain := grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(opt)...)
		require.NoError(t, chain(t.Context(), "/ceramic_trade.ca.v1.CertificateService/GetCertificate",
			nil, nil, conn, invoker))

		assert.Equal(t, "user-svc", gotCaller, "须注入 x-caller-service（§2.5）")
		require.True(t, hasDeadline, "Timeout 层须注入 deadline")
		assert.WithinDuration(t, time.Now().Add(3*time.Second), gotDeadline, 100*time.Millisecond)
	})

	t.Run("标记WithRetryable后瞬态错误重试", func(t *testing.T) {
		calls := 0
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			calls++
			if calls == 1 {
				return status.Error(codes.Unavailable, "transient")
			}
			return nil
		}

		chain := grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(opt)...)
		require.NoError(t, chain(grpcx.WithRetryable(t.Context()), "", nil, nil, conn, invoker))
		assert.Equal(t, 2, calls, "瞬态错误 + WithRetryable 须重试（G8 / G12）")
	})

	t.Run("未标记则不重试", func(t *testing.T) {
		calls := 0
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			calls++
			return status.Error(codes.Unavailable, "transient")
		}

		chain := grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(opt)...)
		require.Error(t, chain(t.Context(), "", nil, nil, conn, invoker))
		assert.Equal(t, 1, calls, "未标记不受重试层影响（G12）")
	})

	t.Run("熔断打开后拒绝且不入下游", func(t *testing.T) {
		cbOpt := opt
		cbOpt.Breaker = grpcx.NewCircuitBreaker("ca-svc-chain-open", 1, time.Minute)
		cbOpt.Breaker.RecordFailure(t.Context())
		require.False(t, cbOpt.Breaker.Allow(t.Context()), "连续 1 次失败即 Open（G4）")

		calls := 0
		invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
			calls++
			return nil
		}

		chain := grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(cbOpt)...)
		err := chain(grpcx.WithRetryable(t.Context()), "", nil, nil, conn, invoker)
		require.Error(t, err)
		assert.ErrorIs(t, err, grpcx.ErrCircuitOpen)
		assert.Equal(t, 0, calls, "熔断拒绝期间请求不入下游（G4），且 ErrCircuitOpen 不重试")
	})
}

// TestClientChain_ConcurrentUse 锁客户端标准链的并发安全前提：
// 本链是全部 gRPC 出站调用的最外层（各下游唯一接线口即为
// NewClientUnaryInterceptors），其返回的闭包被所有并发请求共享。
//
// 两个易被重构改坏的点在本用例中被覆盖：
//  1. ChainUnaryClient 的reduce 闭包只读捕获——并发调用不得互相串层；
//  2. CallerServiceClientInterceptor **每次调用都改写传入的 ctx**
//     （AppendToOutgoingContext），若改成写入包级共享变量，并发下会互相覆盖；
//     断言「每次调用的 outgoing md里x-caller-service 恰好 1 个值且为本服务」
//     可捕获身份丢失/串号。
//
// 三种调用形态混跑并各自断言错误分类：成功 / 调用方错误（非瞬态，不重试）/
// 已取消 ctx（经RetryInterceptor 的 contextStatusError 保留 Canceled 码）。
// 熔断阈值调高使其恒处Closed，专测 Allow 热路径而不引入熔断转移。
func TestClientChain_ConcurrentUse(t *testing.T) {
	setFileLogger(t)
	const callerSvc = "user-svc"
	cb := grpcx.NewCircuitBreaker("ca-svc-concurrent", 1<<30, time.Minute)

	chain := grpcx.ChainUnaryClient(grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
		CallerService: callerSvc,
		Downstream:    "ca-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
		Breaker:       cb,
	})...)
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()

	// invoker 校验身份注入结果后按 method 返回预置结果
	invoker := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, opts ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		vals := md.Get(grpcx.MDKeyCallerService)
		if len(vals) != 1 || vals[0] != callerSvc {
			return status.Errorf(codes.Internal, "x-caller-service 应恰好 1 个值且为 %s，实际 %v", callerSvc, vals)
		}
		switch method {
		case "/test/Ok":
			return nil
		case "/test/CallerError":
			// 调用方错误（非瞬态）：既不重试也不计入熔断
			return status.Error(codes.InvalidArgument, "bad input")
		default: // "/test/Cancelled"
			return ctx.Err()
		}
	}

	const (
		workers = 8
		perWkr  = 100
	)
	var wg sync.WaitGroup
	for w := range workers {
		// Go 1.25+ 的 WaitGroup.Go 取代 Add(1)+go+defer Done() 三件套
		wg.Go(func() {
			for i := range perWkr {
				method := "/test/Ok"
				switch (w + i) % 3 {
				case 1:
					method = "/test/CallerError"
				case 2:
					method = "/test/Cancelled"
				}
				ctx, cancel := context.WithCancel(context.Background())
				if method == "/test/Cancelled" {
					cancel() // 调用前即已终止
				}
				err := chain(ctx, method, nil, nil, conn, invoker)
				cancel()

				switch method {
				case "/test/Ok":
					assert.NoError(t, err, "worker %d: 成功调用不应出错", w)
				case "/test/CallerError":
					assert.Equal(t, codes.InvalidArgument, status.Code(err),
						"worker %d: 调用方错误须原样返回且不重试", w)
				default:
					assert.ErrorIs(t, err, context.Canceled,
						"worker %d: 已取消 ctx 须保留 Canceled 语义（contextStatusError）", w)
				}
			}
		})
	}
	wg.Wait()

	// 熔断全程处Closed（阈值 1<<30 未达）→ 指标应恒为 closed=1
	assert.Equal(t, float64(1),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues("ca-svc-concurrent", "closed")))
	assert.Equal(t, float64(0),
		testutil.ToFloat64(grpcx.CircuitBreakerState.WithLabelValues("ca-svc-concurrent", "open")))
}
