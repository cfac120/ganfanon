package client

import (
	"context"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// userChainOpt §一弹性表 user-svc 行（G14）：Timeout 3s、MaxRetries 2、
// 不设熔断（下单必经）。
func userChainOpt() grpcx.ClientChainOpt {
	return grpcx.ClientChainOpt{
		CallerService: "order-svc",
		Downstream:    "user-svc",
		Timeout:       3 * time.Second,
		MaxRetries:    2,
	}
}

// NewUserConn 创建到 user-svc 的独立物理连接（组件⑨装配，四条之一）。
func NewUserConn(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(grpcx.NewClientUnaryInterceptors(userChainOpt())...),
	}
	conn, err := grpc.NewClient(addr, append(defaults, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("user client: dial: %w", err)
	}
	return conn, nil
}

// UserClient user-svc 只读窄端口（CR2 ① 客户与销售快照 / OR15 指派角色校验 /
// OR11 列表 customer_id 参数级归属）。
type UserClient struct {
	client userv1.UserServiceClient
}

// NewUserClient 由连接构造生产客户端。
func NewUserClient(conn *grpc.ClientConn) *UserClient {
	return newUserClient(userv1.NewUserServiceClient(conn))
}

func newUserClient(c userv1.UserServiceClient) *UserClient {
	return &UserClient{client: c}
}

// GetUser 按 ID 查用户（name / sales_id / region_id / role；NotFound 语义保留）。
func (c *UserClient) GetUser(ctx context.Context, req *userv1.GetUserRequest) (*userv1.GetUserResponse, error) {
	return call(ctx, true, func(ctx context.Context) (*userv1.GetUserResponse, error) {
		return c.client.GetUser(ctx, req)
	})
}
