package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cfac120/ganfanon/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/emptypb"
)

type blockingServer interface {
	Block(context.Context, *emptypb.Empty) (*emptypb.Empty, error)
}

type blockingSvc struct {
	started chan struct{}
}

func (s *blockingSvc) Block(ctx context.Context, _ *emptypb.Empty) (*emptypb.Empty, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func blockHandler(srv any, ctx context.Context, dec func(any) error,
	interceptor grpc.UnaryServerInterceptor,
) (any, error) {
	in := new(emptypb.Empty)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(blockingServer).Block(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/test.Blocking/Block"}
	handler := func(ctx context.Context, req any) (any, error) {
		return srv.(blockingServer).Block(ctx, req.(*emptypb.Empty))
	}
	return interceptor(ctx, in, info, handler)
}

var blockingServiceDesc = grpc.ServiceDesc{
	ServiceName: "test.Blocking",
	HandlerType: (*blockingServer)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Block",
		Handler:    blockHandler,
	}},
	Streams:  []grpc.StreamDesc{},
	Metadata: "test.proto",
}

// TestGracefulStop_NoInflightReturnsZero 无进行中请求时预算内完成（GC53 ②）。
func TestGracefulStop_NoInflightReturnsZero(t *testing.T) {
	server := grpc.NewServer()
	timedOut := gracefulStop(server, zap.NewNop(), time.Second)
	assert.False(t, timedOut, "无进行中请求时必须在预算内完成优雅关停")
}

// TestGracefulStop_TimeoutReturnsNonZero 排空预算耗尽 → 强制 Stop 并返回 true，
// 供 main 使用非零退出码（GC53 ⑦）。
func TestGracefulStop_TimeoutReturnsNonZero(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	server := grpc.NewServer()
	svc := &blockingSvc{started: make(chan struct{}, 1)}
	server.RegisterService(&blockingServiceDesc, svc)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	conn, err := grpc.NewClient("passthrough:///"+listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)

	callErr := make(chan error, 1)
	go func() {
		callErr <- conn.Invoke(context.Background(), "/test.Blocking/Block",
			&emptypb.Empty{}, &emptypb.Empty{})
	}()
	select {
	case <-svc.started:
	case <-time.After(3 * time.Second):
		t.Fatal("阻塞 RPC 未在期限内进入 handler")
	}

	timedOut := gracefulStop(server, zap.NewNop(), 50*time.Millisecond)
	assert.True(t, timedOut, "排空预算耗尽必须反馈超时，供 main 使用非零退出码")

	select {
	case <-callErr:
	case <-time.After(3 * time.Second):
		t.Fatal("强制 Stop 后遗留 RPC 未返回")
	}

	_ = conn.Close()
	server.Stop()
	select {
	case <-serveErr:
	case <-time.After(time.Second):
	}
}

// TestNewRedisClient_DoesNotPingAtConstruction 构造客户端不得拨号或 PING
// （Redis 故障不得阻断启动；ACL 账号名透传，GC17 附表 B）。
func TestNewRedisClient_DoesNotPingAtConstruction(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	tcpListener := listener.(*net.TCPListener)
	require.NoError(t, tcpListener.SetDeadline(time.Now().Add(200*time.Millisecond)))

	cfg := config.RedisConfig{
		Addr:     listener.Addr().String(),
		Password: "secret",
		Username: "payment",
	}
	client := newRedisClient(cfg)
	defer func() { _ = client.Close() }()

	_, err = listener.Accept()
	var netErr net.Error
	require.ErrorAs(t, err, &netErr)
	assert.True(t, netErr.Timeout(),
		"构造客户端不得拨号或 PING；否则 Redis 故障会阻断 payment-svc 启动")
	opts := client.Options()
	assert.Equal(t, cfg.Addr, opts.Addr)
	assert.Equal(t, cfg.Username, opts.Username)
	assert.Equal(t, cfg.Password, opts.Password)
}
