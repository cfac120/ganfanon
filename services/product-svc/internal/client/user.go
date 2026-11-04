// Package client 承载出站 gRPC 客户端（user-svc 只读调用）。
package client

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cfac120/ganfanon/pkg/apperr"
	"github.com/cfac120/ganfanon/pkg/grpcx"
	userv1 "github.com/cfac120/ganfanon/proto/gen/go/user/v1"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// NewUserConn 创建到 user-svc 的长连接（组件⑨ main 装配）。
// opts 为调用方追加项，后置生效（可覆盖默认拦截器链）；G14 装配点：
// Timeout 3s / MaxRetries 2 / Breaker 不填 = 不设熔断（§一 弹性表 user-svc←product-svc 行）。
func NewUserConn(addr string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	defaults := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(
			grpcx.NewClientUnaryInterceptors(grpcx.ClientChainOpt{
				CallerService: "product-svc",
				Downstream:    "user-svc",
				Timeout:       3 * time.Second,
				MaxRetries:    2,
			})...,
		),
	}
	conn, err := grpc.NewClient(addr, append(defaults, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("user client: dial: %w", err)
	}
	return conn, nil
}

// UserClient 是 user-svc 只读调用客户端（GetUser / ListUserIDsByRole / ListUsersByIDs）。
type UserClient struct {
	client userv1.UserServiceClient
}

// NewUserClient 由连接构造生产客户端。
func NewUserClient(conn *grpc.ClientConn) *UserClient {
	return newUserClient(userv1.NewUserServiceClient(conn))
}

// newUserClient 是窄构造点（供测试注入假客户端）。
func newUserClient(c userv1.UserServiceClient) *UserClient {
	return &UserClient{client: c}
}

// fallbackError 包裹「未登记 gRPC code 兜底为 ErrInternal」的映射结果，保留 E9 / E11 的
// fellBack 信号。映射点在本包（出站唯一出口），但 WARN 审计需业务 `action` / `resource`
// 上下文（L18 / L20），故由 service 层调用点经 FellBack 判定后落审计。
type fallbackError struct {
	mapped   error
	original error
}

func (e *fallbackError) Error() string {
	return fmt.Sprintf("%s; original gRPC error: %v", e.mapped, e.original)
}
func (e *fallbackError) Unwrap() []error { return []error{e.mapped, e.original} }

// FellBack 报告 err 是否为 E9 的兜底结果（未登记 code → ErrInternal）。
// 为 true 时调用方**必须**输出携带原始 error 的 WARN 审计（E11：单条落盘、随审计分流
// 与 365 天保留策略归档，不再拆成「审计 + 配对业务 WARN」两条，照 user-svc 同款）。
func FellBack(err error) bool {
	var fe *fallbackError
	return errors.As(err, &fe)
}

// call 统一只读调用口径：WithRetryable 标记（§一 弹性表 user-svc←product-svc 行：
// 三方法均可重试 2 次）+ E11 错误映射（兜底信号经 fallbackError 上抛给 service 层落审计）。
func (c *UserClient) call(ctx context.Context, fn func(context.Context) error) error {
	ctx = grpcx.WithRetryable(ctx)
	err := fn(ctx)
	if err == nil {
		return nil
	}
	appErr, fellBack := apperr.FromGRPCErrorWithFallback(err)
	if fellBack {
		return &fallbackError{mapped: appErr, original: err}
	}
	return appErr
}

// GetUser 按 ID 查用户（PR15 归属校验数据源）。
func (c *UserClient) GetUser(ctx context.Context, userID string) (*userv1.User, error) {
	var resp *userv1.GetUserResponse
	err := c.call(ctx, func(ctx context.Context) error {
		var err error
		resp, err = c.client.GetUser(ctx, &userv1.GetUserRequest{UserId: userID})
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp.User, nil
}

// ListUserIDsByRole 按角色取 active 用户 ID 清单（PR14 ①③ 接收人解析）。
func (c *UserClient) ListUserIDsByRole(ctx context.Context, role string, regionID int8) ([]string, error) {
	req := &userv1.ListUserIDsByRoleRequest{Role: role}
	if regionID > 0 {
		req.RegionId = uint32(regionID)
	}
	var resp *userv1.ListUserIDsByRoleResponse
	err := c.call(ctx, func(ctx context.Context) error {
		var err error
		resp, err = c.client.ListUserIDsByRole(ctx, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp.UserIds, nil
}

// ListUsersByIDs 批量取联系人信息（PR3 语言取数 / SV104 定向清单校验；未命中省略）。
func (c *UserClient) ListUsersByIDs(ctx context.Context, ids []string) ([]*userv1.UserContact, error) {
	var resp *userv1.ListUsersByIDsResponse
	err := c.call(ctx, func(ctx context.Context) error {
		var err error
		resp, err = c.client.ListUsersByIDs(ctx, &userv1.ListUsersByIDsRequest{UserIds: ids})
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp.Users, nil
}
